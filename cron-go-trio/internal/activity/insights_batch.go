package activity

import (
	"context"
	"errors"
	"slices"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"golang.org/x/sync/errgroup"
)

// One concurrent wave keeps the slowest read inside the pass watchdog.
const maxInsightBatch = 4

func dueInsights(now time.Time) bson.D {
	return bson.D{
		{Key: "nextRefreshAt", Value: bson.D{{Key: "$lte", Value: now}}},
		{Key: "leaseUntil", Value: bson.D{{Key: "$lte", Value: now}}},
		{Key: "expiresAt", Value: bson.D{{Key: "$gt", Value: now}}},
	}
}

// The nextRefreshAt/leaseUntil index supplies due order. One extra ID
// distinguishes a full batch from a backlog without claiming the next row.
func scanDueInsights(ctx context.Context, db *mongo.Database, now time.Time, limit int) ([]string, bool, error) {
	limit = min(maxInsightBatch, max(1, limit))
	ids, err := insightIDs(ctx, db.Collection(CollInsights), dueInsights(now),
		options.Find().SetSort(bson.D{{Key: "nextRefreshAt", Value: 1}}).SetLimit(int64(limit+1)))
	if len(ids) > limit {
		return ids[:limit], true, nil
	}
	return ids, false, err
}

func insightIDs(ctx context.Context, c *mongo.Collection, filter bson.D, opts *options.FindOptionsBuilder) ([]string, error) {
	ctx, cancel := withMax(ctx, 2*time.Second)
	defer cancel()
	cur, err := c.Find(ctx, filter, opts.SetProjection(bson.D{{Key: "_id", Value: 1}}))
	if err != nil {
		return nil, err
	}
	defer cur.Close(context.WithoutCancel(ctx))
	ids := make([]string, 0, cur.RemainingBatchLength())
	for cur.Next(ctx) {
		var row struct {
			ID string `bson:"_id"`
		}
		if err := cur.Decode(&row); err != nil {
			return nil, err
		}
		ids = append(ids, row.ID)
	}
	if err := cur.Err(); err != nil {
		return nil, err
	}
	return ids, nil
}

func insightLease(ids []string, owner string) bson.D {
	return bson.D{{Key: "_id", Value: bson.D{{Key: "$in", Value: ids}}}, {Key: "owner", Value: owner}}
}

func liveInsightLease(now time.Time) bson.E {
	return bson.E{Key: "leaseUntil", Value: bson.D{{Key: "$gt", Value: now}}}
}

func claimInsights(ctx context.Context, c *mongo.Collection, ids []string, owner string, now time.Time) ([]string, error) {
	filter := append(dueInsights(now), bson.E{Key: "_id", Value: bson.D{{Key: "$in", Value: ids}}})
	res, err := c.UpdateMany(ctx, filter, bson.D{{Key: "$set", Value: bson.D{
		{Key: "owner", Value: owner}, {Key: "leaseUntil", Value: now.Add(projectionLease)},
	}}})
	if err != nil || res.MatchedCount == 0 {
		return nil, err
	}
	if res.MatchedCount == int64(len(ids)) {
		return ids, nil
	}
	// A competing worker won some claims. Recover only our IDs in scan order.
	owned, err := insightIDs(ctx, c, append(insightLease(ids, owner), liveInsightLease(now)), options.Find())
	if err != nil {
		return nil, err
	}
	claimed := make([]string, 0, len(owned))
	for _, id := range ids {
		if slices.Contains(owned, id) {
			claimed = append(claimed, id)
		}
	}
	return claimed, nil
}

type insightResult struct {
	payload bson.D
	err     error
}

func refreshDueInsightsBatch(ctx context.Context, env *core.Env, db *mongo.Database, now time.Time, ids []string, more bool) (int, bool, error) {
	if len(ids) == 0 {
		return 0, more, nil
	}
	if len(ids) > maxInsightBatch {
		ids, more = ids[:maxInsightBatch], true
	}
	c, owner := db.Collection(CollInsights), doc.NewUUID()
	claimed, err := claimInsights(ctx, c, ids, owner, now)
	if err != nil {
		// UpdateMany can fail after modifying a subset of the documents.
		releaseInsights(ctx, c, ids, owner)
		return 0, false, err
	}
	if len(claimed) == 0 {
		return 0, more, nil
	}
	results := make([]insightResult, len(claimed))
	var wg errgroup.Group
	for i, id := range claimed {
		wg.Go(func() error {
			results[i].payload, results[i].err = computeInsightsPayload(ctx, db, id, now)
			return nil
		})
	}
	_ = wg.Wait()
	n, err := publishInsights(ctx, env, c, claimed, owner, now, results)
	return n, more && err == nil, err
}

func releaseInsights(ctx context.Context, c *mongo.Collection, ids []string, owner string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_, _ = c.UpdateMany(ctx, insightLease(ids, owner), bson.D{{Key: "$set", Value: bson.D{{Key: "leaseUntil", Value: epoch}}}})
}

// Publishing releases each successful lease in the same write. Only rows with
// a remaining live lease can receive the retry deadline after partial failure.
func publishInsights(ctx context.Context, env *core.Env, c *mongo.Collection, ids []string, owner string, sampledAt time.Time, results []insightResult) (int, error) {
	now := Millis(env.Clock.Now())
	writes := make([]mongo.WriteModel, 0, len(ids))
	var failures []error
	for i, r := range results {
		if r.err != nil {
			failures = append(failures, r.err)
			continue
		}
		filter := bson.D{{Key: "_id", Value: ids[i]}, {Key: "owner", Value: owner}, liveInsightLease(now)}
		set := bson.D{{Key: "payload", Value: r.payload}, {Key: "updatedAt", Value: sampledAt}, {Key: "error", Value: false},
			{Key: "nextRefreshAt", Value: now.Add(5 * time.Minute)}, {Key: "leaseUntil", Value: epoch}}
		writes = append(writes, mongo.NewUpdateOneModel().SetFilter(filter).SetUpdate(bson.D{{Key: "$set", Value: set}}))
	}

	published := 0
	if len(writes) > 0 {
		res, err := c.BulkWrite(ctx, writes, options.BulkWrite().SetOrdered(false))
		if res != nil {
			published = int(res.MatchedCount)
		}
		if err != nil {
			failures = append(failures, err)
		} else if published < len(writes) {
			failures = append(failures, errInsightsLease)
		}
	}
	if len(failures) == 0 {
		return published, nil
	}
	if ctx.Err() != nil {
		releaseInsights(ctx, c, ids, owner)
		return published, ctx.Err()
	}
	retryCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	now = Millis(env.Clock.Now())
	res, err := c.UpdateMany(retryCtx, append(insightLease(ids, owner), liveInsightLease(now)),
		bson.D{{Key: "$set", Value: bson.D{{Key: "error", Value: true}, {Key: "nextRefreshAt", Value: now.Add(30 * time.Second)}, {Key: "leaseUntil", Value: epoch}}}})
	if err != nil || int(res.MatchedCount)+published < len(ids) {
		releaseInsights(ctx, c, ids, owner)
		if err != nil {
			failures = append(failures, err)
		}
	}
	return published, errors.Join(failures...)
}
