package moderation

import (
	"context"
	"errors"
	"math"

	"dimacron/internal/billing"
	"dimacron/internal/core"
	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

var errChargeIngestFailed = errors.New("moderation charge ingest failed")

func charge(id, customer string, tokens int, tracked bool) bson.M {
	const rate = 0.042
	usd := float64(tokens) * rate / 1_000_000
	credits := math.Ceil(math.Round(usd*100*1e8) / 1e8 * 1000)
	status := "none"
	if credits > 0 || tracked {
		status = "pending"
	}
	return bson.M{"billableCostUSD": doc.NumberValue(usd), "credits": doc.NumberValue(credits),
		"pricingVersion": "span-lite-jev-equivalent-v1", "usdPerMillionInputTokens": rate,
		"status": status, "externalID": "moderation:" + id, "customerID": customer}
}

func usage(d any) billing.Usage {
	charged := doc.Float(d, "charge.credits") > 0
	// Paid reviews use the fixed equivalent token price. The receipt always
	// carries the actual provider spend. Included reviews only report spend.
	cost := doc.Float(d, "cost")
	if charged {
		cost = doc.Float(d, "charge.billableCostUSD")
	}
	tokens := int(doc.Int(d, "inputTokens"))
	actor := map[string]any{"id": doc.String(d, "userID"), "login": doc.String(d, "userLogin"), "name": doc.String(d, "username")}
	var actual any
	if numeric(doc.Get(d, "cost")) {
		actual = doc.Float(d, "cost")
	}
	return billing.Usage{
		CustomerID: doc.String(d, "charge.customerID"), ChannelID: doc.String(d, "channelID"), ExternalID: doc.String(d, "charge.externalID"),
		Cost: cost, NoCharge: !charged, Reason: "contextual_moderation", Mode: "cache",
		// Decided when the review ran; credits and billableCostUSD stay at list.
		Discount: billing.ApplyDiscount(charged && doc.Bool(d, "charge.brandBannerEligible")),
		LLM:      &billing.LLM{Model: doc.String(d, "model"), PromptTokens: tokens, TotalTokens: tokens},
		Usage: map[string]any{"requestId": doc.String(d, "_id"), "operation": "contextual_moderation", "category": "other", "source": "moderation", "provider": "openrouter",
			"resourceType": "llm_generation", "resourceId": doc.String(d, "messageID"), "receipt": map[string]any{"actor": actor, "costUsd": actual}},
	}
}

func pendingCharges() bson.M {
	return bson.M{"charge.status": "pending", "$or": bson.A{
		bson.M{"charge.credits": bson.M{"$lte": 0}},
		bson.M{"consequence.status": bson.M{"$in": []string{"allowed", "allowed_fallback", "scheduled", "executed"}}},
	}}
}

// A failed enqueue leaves the same external ID pending for the next sweep.
// Replays after an ambiguous acknowledgement use billing's debit fence.
func (c *Client) record(ctx context.Context, rows []bson.D, mark func(string) error) error {
	_, _, err := c.recordCounts(ctx, rows, mark)
	return err
}

func (c *Client) recordCounts(ctx context.Context, rows []bson.D, mark func(string) error) (int, int, error) {
	recorded, failed := 0, 0
	for _, row := range rows {
		if err := ctx.Err(); err != nil {
			return recorded, failed, err
		}
		if _, err := c.billing.Ingest(ctx, usage(row)); err != nil {
			core.WorkerRetry(c.env)
			failed++
			continue
		}
		if err := mark(doc.String(row, "_id")); err != nil {
			return recorded, failed, err
		}
		recorded++
	}
	return recorded, failed, nil
}

func (c *Client) Maintain(ctx context.Context) error {
	endPass := core.BeginWorkerPass(c.env)
	expired, err := c.expireCount(ctx, c.decisions(), []string{"pending", "processing"}, bson.M{"state": "completed", "verdict": "uncertain", "status": "timeout", "consequence.status": "allowed_fallback"})
	if err != nil {
		endPass(0, err)
		return err
	}
	cursor, err := c.decisions().Find(ctx, pendingCharges(), options.Find().SetSort(bson.D{{Key: "createdAt", Value: 1}}).SetLimit(10))
	if err != nil {
		endPass(0, err)
		return err
	}
	var rows []bson.D
	if err = cursor.All(ctx, &rows); err != nil {
		endPass(0, err)
		return err
	}
	recorded, failed, err := c.recordCounts(ctx, rows, func(id string) error {
		_, err := c.decisions().UpdateOne(ctx, bson.M{"_id": id, "charge.status": "pending"}, bson.M{"$set": bson.M{"charge.status": "recorded"}})
		return err
	})
	if err != nil {
		endPass(0, err)
		return err
	}
	if failed > 0 {
		endPass(0, errChargeIngestFailed)
	} else {
		endPass(int(expired)+recorded, nil)
	}
	return nil
}
