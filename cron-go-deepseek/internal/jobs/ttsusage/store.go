package ttsusage

import (
	"context"
	"errors"
	"fmt"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"dimacron/internal/doc"
	"dimacron/internal/platform"
	"dimacron/internal/tts"
)

type store struct {
	env           *platform.Env
	coll          *mongo.Collection
	lookupTimeout time.Duration
}

func newStore(env *platform.Env, db *mongo.Database, lookupTimeout time.Duration) *store {
	return &store{
		env:           env,
		coll:          db.Collection(pendingTable),
		lookupTimeout: lookupTimeout,
	}
}

func (s *store) Now() time.Time {
	return s.env.Clock.Now()
}

func (s *store) ClaimDue(ctx context.Context, now, leaseUntil time.Time) (*tts.PendingUsage, error) {
	result := s.coll.FindOneAndUpdate(
		ctx,
		bson.D{{Key: "nextAttemptAt", Value: bson.D{{Key: "$lte", Value: now}}}},
		bson.D{
			{Key: "$set", Value: bson.D{
				{Key: "nextAttemptAt", Value: leaseUntil},
				{Key: "updated_at", Value: now},
			}},
			{Key: "$inc", Value: bson.D{{Key: "attempts", Value: 1}}},
		},
		options.FindOneAndUpdate().
			SetSort(bson.D{{Key: "nextAttemptAt", Value: 1}}).
			SetReturnDocument(options.After),
	)
	var raw bson.M
	if err := result.Decode(&raw); err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil, nil
		}
		return nil, err
	}
	return pendingFromDoc(raw), nil
}

func (s *store) Reschedule(ctx context.Context, id string, at time.Time, lastError *string) error {
	var lastErrorValue any
	if lastError != nil {
		lastErrorValue = *lastError
	}
	_, err := s.coll.UpdateOne(ctx, idFilter(id), bson.D{{Key: "$set", Value: bson.D{
		{Key: "nextAttemptAt", Value: at},
		{Key: "lastError", Value: lastErrorValue},
		{Key: "updated_at", Value: s.Now()},
	}}})
	return err
}

func (s *store) MarkQueued(ctx context.Context, id string, at time.Time, lastError string) error {
	_, err := s.coll.UpdateOne(ctx, idFilter(id), bson.D{{Key: "$set", Value: bson.D{
		{Key: "queued", Value: true},
		{Key: "nextAttemptAt", Value: at},
		{Key: "lastError", Value: lastError},
		{Key: "updated_at", Value: s.Now()},
	}}})
	return err
}

func (s *store) Remove(ctx context.Context, id string) error {
	_, err := s.coll.DeleteOne(ctx, idFilter(id))
	return err
}

func (s *store) LookupGeneration(ctx context.Context, generationID string) (tts.GenerationLookup, error) {
	apiKey := s.env.Vars.Get("OPENROUTER_API_KEY")
	lookup := tts.LookupOpenRouterGeneration(ctx, s.env.HTTP, apiKey, generationID, s.lookupTimeout)
	if err := ctx.Err(); err != nil {
		return tts.GenerationLookup{}, err
	}
	return lookup, nil
}

func (s *store) Send(ctx context.Context, row *tts.PendingUsage, costUSD float64) DeliveryResult {
	delivery, err := tts.SendUsage(ctx, s.env.Polar, usageEvent(row), costUSD)
	if err != nil {
		return DeliveryResult{Recorded: false, Message: err.Error()}
	}
	return DeliveryResult{
		Recorded: delivery.Recorded,
		Queued:   !delivery.Recorded && delivery.Queued,
		Message:  delivery.Message,
	}
}

func (s *store) Flush(ctx context.Context, row *tts.PendingUsage) DeliveryResult {
	delivery, err := s.env.Polar.FlushAIUsage(ctx, row.ChannelID)
	if err != nil {
		return DeliveryResult{Recorded: false, Message: err.Error()}
	}
	return DeliveryResult{Recorded: delivery.Recorded, Message: delivery.Message}
}

func (s *store) Log(ctx context.Context, level, message string, details map[string]any) {
	if level == "error" {
		_ = s.env.Log.Log(ctx, level, prefix, message, details, platform.LogOptions{Destination: "both"})
		return
	}
	_ = s.env.Log.Log(ctx, level, prefix, message, details, platform.LogOptions{Destination: "console"})
}

func (s *store) Health(ctx context.Context) (HealthCounts, error) {
	backlog, err := s.coll.EstimatedDocumentCount(ctx)
	if err != nil {
		return HealthCounts{}, err
	}
	queued, err := s.coll.CountDocuments(ctx, bson.D{{Key: "queued", Value: true}})
	if err != nil {
		return HealthCounts{}, err
	}
	result := s.coll.FindOne(
		ctx,
		bson.D{},
		options.FindOne().
			SetProjection(bson.D{{Key: "occurredAt", Value: 1}}).
			SetSort(bson.D{{Key: "occurredAt", Value: 1}}),
	)
	var oldestRaw bson.M
	var counts HealthCounts
	counts.Backlog = backlog
	counts.Queued = queued
	if err := result.Decode(&oldestRaw); err != nil {
		if !errors.Is(err, mongo.ErrNoDocuments) {
			return HealthCounts{}, err
		}
		return counts, nil
	}
	oldest := doc.Time(oldestRaw, "occurredAt")
	counts.Oldest = &oldest
	return counts, nil
}

func pendingFromDoc(raw bson.M) *tts.PendingUsage {
	usage := doc.Map(raw, "usage")
	if usage == nil {
		usage = map[string]any{}
	}
	return &tts.PendingUsage{
		ID:           documentID(raw),
		EntryID:      doc.String(raw, "entryId"),
		ChannelID:    doc.String(raw, "channelID"),
		CustomerID:   doc.String(raw, "customerId"),
		Provider:     doc.String(raw, "provider"),
		Backend:      doc.String(raw, "backend"),
		GenerationID: doc.String(raw, "generationId"),
		Bytes:        int64(doc.Int(raw, "bytes")),
		Characters:   int64(doc.Int(raw, "characters")),
		Credits:      int64(doc.Int(raw, "credits")),
		Usage:        usage,
		OccurredAt:   doc.Time(raw, "occurredAt"),
		Attempts:     int64(doc.Int(raw, "attempts")),
		Queued:       doc.Bool(raw, "queued"),
	}
}

func usageEvent(row *tts.PendingUsage) tts.UsageEvent {
	return tts.UsageEvent{
		CustomerID: row.CustomerID,
		ChannelID:  row.ChannelID,
		EntryID:    row.EntryID,
		Provider:   row.Provider,
		Credits:    row.Credits,
		Characters: row.Characters,
		Usage:      row.Usage,
	}
}

func documentID(raw bson.M) string {
	switch id := doc.Get(raw, "_id").(type) {
	case bson.ObjectID:
		return id.Hex()
	case string:
		return id
	case nil:
		return ""
	default:
		return fmt.Sprint(id)
	}
}

func idFilter(id string) bson.D {
	if objectID, err := bson.ObjectIDFromHex(id); err == nil {
		return bson.D{{Key: "_id", Value: objectID}}
	}
	return bson.D{{Key: "_id", Value: id}}
}
