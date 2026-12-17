package ttsusage

import (
	"context"
	"errors"
	"strings"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/tts"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

type pendingStore struct {
	coll  *mongo.Collection
	clock core.Clock
}

func (s pendingStore) claim(ctx context.Context, now time.Time) (*tts.Pending, error) {
	var row tts.Pending
	err := s.coll.FindOneAndUpdate(ctx,
		bson.M{"nextAttemptAt": bson.M{"$lte": now}},
		bson.M{"$set": bson.M{"nextAttemptAt": now.Add(2 * time.Minute), "updated_at": now}, "$inc": bson.M{"attempts": 1}},
		options.FindOneAndUpdate().SetSort(bson.D{{Key: "nextAttemptAt", Value: 1}}).SetReturnDocument(options.After),
	).Decode(&row)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	// Do not let billing generate a new external ID on each replay of a damaged row.
	if strings.TrimSpace(row.EntryID) == "" || row.ChannelID == "" {
		return nil, errors.New("pending voice usage lacks an entry or channel ID")
	}
	return &row, nil
}

// Match this specific lease. A stalled worker cannot acknowledge a later claim.
func lease(p *tts.Pending) bson.M {
	return bson.M{"_id": p.ID, "attempts": p.Attempts, "nextAttemptAt": p.NextAttemptAt}
}

func (s pendingStore) retry(ctx context.Context, p *tts.Pending, at time.Time, message string, queued bool) error {
	set := bson.M{"nextAttemptAt": at, "lastError": nil, "updated_at": s.clock.Now()}
	if message != "" {
		set["lastError"] = message
	}
	if queued {
		set["queued"] = true
	}
	_, err := s.coll.UpdateOne(ctx, lease(p), bson.M{"$set": set})
	return err
}

func (s pendingStore) remove(ctx context.Context, p *tts.Pending) error {
	_, err := s.coll.DeleteOne(ctx, lease(p))
	return err
}

func (s pendingStore) health(ctx context.Context) (core.Health, error) {
	backlog, err := s.coll.EstimatedDocumentCount(ctx)
	if err != nil {
		return nil, err
	}
	queued, err := s.coll.CountDocuments(ctx, bson.M{"queued": true})
	if err != nil {
		return nil, err
	}
	var oldest tts.Pending
	err = s.coll.FindOne(ctx, bson.M{}, options.FindOne().SetProjection(bson.M{"occurredAt": 1}).SetSort(bson.D{{Key: "occurredAt", Value: 1}})).Decode(&oldest)
	var age any
	if err == nil {
		age = s.clock.Now().UnixMilli() - oldest.OccurredAt.UnixMilli()
	} else if !errors.Is(err, mongo.ErrNoDocuments) {
		return nil, err
	}
	return core.Health{"backlog_lines": backlog, "queued_lines": queued, "oldest_age_ms": age}, nil
}
