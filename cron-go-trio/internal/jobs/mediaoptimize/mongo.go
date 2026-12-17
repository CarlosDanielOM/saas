package mediaoptimize

import (
	"context"
	"errors"
	"time"

	"dimacron/internal/doc"
	"dimacron/internal/media"
	"dimacron/internal/shared"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const mongoTimeout = 5 * time.Second

type mongoStore struct {
	assets, budget *mongo.Collection
	limit          int64
}

func newStore(ctx context.Context, db *mongo.Database, limit int64) (*mongoStore, error) {
	s := &mongoStore{assets: db.Collection("mediaassets"), limit: limit}
	if limit > 0 {
		s.budget = db.Collection("media_optimize_worker_state")
		ctx, cancel := context.WithTimeout(ctx, mongoTimeout)
		defer cancel()
		_, err := s.budget.UpdateOne(ctx, bson.M{"_id": "backfill"}, bson.M{"$setOnInsert": bson.M{"used": 0}}, options.UpdateOne().SetUpsert(true))
		if err != nil {
			return nil, err
		}
	}
	return s, nil
}

func queueFilter(q queue, now time.Time) bson.M {
	filter := bson.M{"deletedAt": nil, "scope": bson.M{"$ne": "system"}, "s3Key": bson.M{"$not": bson.Regex{Pattern: "^library/thumbnails/"}}}
	switch q {
	case backfill:
		filter["optimize"] = nil
	case exhausted:
		filter["optimize.status"] = "running"
		filter["optimize.leaseUntil"] = bson.M{"$lte": now}
		filter["optimize.attempts"] = bson.M{"$gte": maxAttempts}
	case fresh:
		filter["$or"] = bson.A{
			bson.M{"optimize.status": "pending", "$or": shared.DueOrUnset("optimize.nextAttemptAt", now)},
			bson.M{"optimize.status": "running", "optimize.leaseUntil": bson.M{"$lte": now}, "optimize.attempts": bson.M{"$lt": maxAttempts}},
		}
	}
	return filter
}

func claimUpdate(q queue, token string, now time.Time) mongo.Pipeline {
	increment := 1
	if q == exhausted {
		increment = 0
	}
	// Preserve pendingKeys on lease recovery, even when the previous process
	// died between sending the upload and recording its response.
	merged := bson.M{"$mergeObjects": bson.A{
		bson.M{"version": media.MediaOptimizeVersion, "reasons": bson.A{}, "pendingKeys": bson.A{}, "failedKinds": bson.A{}},
		"$optimize",
		bson.M{"status": "running", "claim": token, "leaseUntil": now.Add(lease), "updatedAt": now,
			"attempts": bson.M{"$add": bson.A{bson.M{"$ifNull": bson.A{"$optimize.attempts", 0}}, increment}}},
	}}
	return mongo.Pipeline{bson.D{{Key: "$set", Value: bson.M{"optimize": merged}}}}
}

func updateOne(ctx context.Context, collection *mongo.Collection, filter, update bson.M) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, mongoTimeout)
	defer cancel()
	result, err := collection.UpdateOne(ctx, filter, update)
	if err != nil {
		return false, err
	}
	return result.MatchedCount == 1, nil
}

func (s *mongoStore) find(ctx context.Context, filter, projection bson.M) (bson.M, error) {
	ctx, cancel := context.WithTimeout(ctx, mongoTimeout)
	defer cancel()
	var row bson.M
	err := s.assets.FindOne(ctx, filter, options.FindOne().SetProjection(projection)).Decode(&row)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	return row, err
}

type claimBackend interface {
	find(context.Context, bson.M, bson.M) (bson.M, error)
	adjustBudget(context.Context, int) (bool, error)
	take(context.Context, bson.M, mongo.Pipeline) (*asset, error)
}

func (s *mongoStore) adjustBudget(ctx context.Context, change int) (bool, error) {
	filter := bson.M{"_id": "backfill"}
	if change > 0 {
		filter["used"] = bson.M{"$lt": doc.NumberValue(float64(s.limit))}
	}
	return updateOne(ctx, s.budget, filter, bson.M{"$inc": bson.M{"used": change}})
}

func (s *mongoStore) take(ctx context.Context, filter bson.M, update mongo.Pipeline) (*asset, error) {
	op, cancel := context.WithTimeout(ctx, mongoTimeout)
	defer cancel()
	var job asset
	opts := options.FindOneAndUpdate().SetSort(bson.D{{Key: "createdAt", Value: -1}}).SetReturnDocument(options.After)
	err := s.assets.FindOneAndUpdate(op, filter, update, opts).Decode(&job)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &job, nil
}

func (s *mongoStore) claim(ctx context.Context, q queue, token string, now time.Time) (*asset, error) {
	return claimAsset(ctx, s, s.limit, q, token, now)
}

func claimAsset(ctx context.Context, s claimBackend, limit int64, q queue, token string, now time.Time) (*asset, error) {
	if q == backfill && limit == 0 {
		return nil, nil
	}
	filter := queueFilter(q, now)
	limited := q == backfill && limit > 0
	if limited {
		row, err := s.find(ctx, filter, bson.M{"_id": 1})
		if err != nil || row == nil {
			return nil, err
		}
		reserved, err := s.adjustBudget(ctx, 1)
		if err != nil || !reserved {
			return nil, err
		}
	}
	job, err := s.take(ctx, filter, claimUpdate(q, token, now))
	// A definite miss can give the reservation back. A dropped reply cannot.
	if limited && job == nil && err == nil {
		_, err = s.adjustBudget(ctx, -1)
	}
	return job, err
}

func ownership(a *asset, now time.Time) bson.M {
	return bson.M{"_id": a.ID, "s3Key": a.Key, "deletedAt": nil, "optimize.status": "running", "optimize.claim": a.State.Token, "optimize.leaseUntil": bson.M{"$gt": now}}
}
func (s *mongoStore) heartbeat(ctx context.Context, a *asset, now time.Time) (bool, error) {
	return updateOne(ctx, s.assets, ownership(a, now), bson.M{"$set": bson.M{"optimize.leaseUntil": now.Add(lease), "optimize.updatedAt": now}})
}
func (s *mongoStore) track(ctx context.Context, a *asset, key string, now time.Time) (bool, error) {
	return updateOne(ctx, s.assets, ownership(a, now), bson.M{"$addToSet": bson.M{"optimize.pendingKeys": key}})
}
func (s *mongoStore) finish(ctx context.Context, a *asset, now time.Time, set bson.M) (bool, error) {
	return updateOne(ctx, s.assets, ownership(a, now), bson.M{"$set": set})
}
