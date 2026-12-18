package moderation

import (
	"context"
	"errors"
	"slices"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func (c *Client) saved(ctx context.Context, channel string, terms []string, seeds []any) (map[string]any, error) {
	ids := make([]string, len(terms))
	for i, term := range terms {
		ids[i] = VariationKey(channel, term)
	}
	cursor, err := c.cache().Find(ctx, bson.M{"_id": bson.M{"$in": ids}, "expiresAt": bson.M{"$gt": c.now()}})
	if err != nil {
		return nil, err
	}
	var cached []bson.D
	if err = cursor.All(ctx, &cached); err != nil {
		return nil, err
	}
	saved := make(map[string]any, len(terms))
	for _, row := range cached {
		saved[doc.String(row, "entry.term")] = doc.Get(row, "entry")
	}
	for _, entry := range seeds {
		saved[doc.String(entry, "term")] = entry
	}
	return saved, nil
}

// A retried job may already have cached successful earlier batches.
// Request only missing terms, then restore the original ordering.
func fillVariations(terms []string, saved map[string]any, batch func([]string) ([]Variation, error)) ([]any, error) {
	var missing []string
	for _, term := range terms {
		if saved[term] == nil {
			missing = append(missing, term)
		}
	}
	for group := range slices.Chunk(missing, 20) {
		entries, err := batch(group)
		if err != nil {
			return nil, err
		}
		for _, v := range entries {
			saved[v.Term] = v
		}
	}
	result := make([]any, len(terms))
	for i, term := range terms {
		if saved[term] == nil {
			return nil, errInvalidGeneration
		}
		result[i] = saved[term]
	}
	return result, nil
}

func (c *Client) completeVariations(ctx context.Context, job bson.D) error {
	id, channel, deadline := doc.Get(job, "_id"), doc.String(job, "channelID"), doc.Time(job, "deadline")
	owner, err := c.owner(ctx, channel)
	if err != nil {
		return err
	}
	if !Paid(doc.String(owner, "plan_tier")) {
		return errPlan
	}
	terms, err := stringsOnly(doc.Get(job, "terms"))
	if err != nil || len(terms) > 200 {
		return errInvalidGeneration
	}
	saved, err := c.saved(ctx, channel, terms, doc.Array(job, "entries"))
	if err != nil {
		return err
	}
	entries, err := fillVariations(terms, saved, func(batch []string) ([]Variation, error) {
		remaining := deadline.Sub(c.now())
		if remaining <= 0 {
			return nil, errTimeout
		}
		result, err := c.generate(ctx, batch, channel, remaining)
		if err != nil {
			return nil, err
		}
		// Platform-funded. Record actual usage even if the answer arrived late.
		_, err = c.jobs().UpdateOne(ctx, bson.M{"_id": id}, bson.M{"$push": bson.M{"providerUsage": result.usage}})
		if err != nil {
			return nil, err
		}
		if !c.now().Before(deadline) {
			return nil, errTimeout
		}
		for _, v := range result.entries {
			_, err = c.cache().UpdateOne(ctx, bson.M{"_id": VariationKey(channel, v.Term)},
				bson.M{"$set": bson.M{"channelID": channel, "entry": v, "model": result.model, "expiresAt": c.now().Add(180 * 24 * time.Hour)}},
				options.UpdateOne().SetUpsert(true))
			if err != nil {
				return nil, err
			}
		}
		return result.entries, nil
	})
	if err != nil {
		return err
	}
	_, err = c.jobs().UpdateOne(ctx, bson.M{"_id": id, "state": "processing", "deadline": bson.M{"$gt": c.now()}},
		bson.M{"$set": bson.M{"state": "completed", "entries": entries, "error": ""}})
	return err
}

func generationCode(err error) string {
	for _, known := range []error{errPlan, errTimeout, errUnavailable} {
		if errors.Is(err, known) {
			return known.Error()
		}
	}
	return "invalid_generation"
}

func (c *Client) NextVariation(ctx context.Context) error {
	if err := c.expire(ctx, c.jobs(), []string{"reserved", "pending", "processing"}, bson.M{"state": "failed", "error": "generation_timeout"}); err != nil {
		return err
	}
	job, err := c.claim(ctx, c.jobs())
	if err != nil || job == nil {
		return err
	}
	endItem := core.BeginWorkerItem(c.env, doc.Time(job, "createdAt"))
	if compErr := c.completeVariations(ctx, job); compErr != nil {
		_, err = c.jobs().UpdateOne(ctx, bson.M{"_id": doc.Get(job, "_id"), "state": "processing"},
			bson.M{"$set": bson.M{"state": "failed", "error": generationCode(compErr)}})
		endItem(compErr)
		return err
	}
	endItem(nil)
	return nil
}
