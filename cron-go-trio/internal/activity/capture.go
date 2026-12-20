package activity

import (
	"context"
	"errors"
	"math"
	"time"

	"dimacron/internal/core"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// Emote is one counted emote of a chat message (no message text).
type Emote struct {
	Key   string  `bson:"key"`
	Label string  `bson:"label"`
	Count float64 `bson:"count"`
}

// SessionRef pins a capture to a known session.
type SessionRef struct {
	ID        bson.ObjectID `bson:"_id"`
	StartedAt time.Time     `bson:"started_at"`
}

// CaptureInput mirrors captureStreamActivity's input. A zero OccurredAt means
// now; a nil Value means 1.
type CaptureInput struct {
	ChannelID, EventID, Kind      string
	OccurredAt                    time.Time
	Session                       *SessionRef
	Actor, ActorLabel, Key, Label string
	Value                         *float64
	Outcome                       string
	Emotes                        []Emote
}

// FindSessionAt returns the newest session covering at (started at or before
// it, not ended before it), like the timeline lookups.
func FindSessionAt(ctx context.Context, db *mongo.Database, channelID string, at time.Time, maxTime time.Duration) (*SessionRef, error) {
	ctx, cancel := withMax(ctx, maxTime)
	defer cancel()
	var row SessionRef
	err := db.Collection(CollSessions).FindOne(ctx, bson.D{
		{Key: "channelID", Value: channelID},
		{Key: "started_at", Value: bson.D{{Key: "$lte", Value: at}}},
		{Key: "$or", Value: bson.A{
			bson.D{{Key: "ended_at", Value: bson.D{{Key: "$gt", Value: at}}}},
			bson.D{{Key: "ended_at", Value: nil}},
		}},
	}, options.FindOne().SetSort(bson.D{{Key: "started_at", Value: -1}}).
		SetProjection(bson.D{{Key: "_id", Value: 1}, {Key: "started_at", Value: 1}})).Decode(&row)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

// CaptureStreamActivity writes one metadata receipt into the activity outbox.
// Its identity is sha256(channel, kind, eventID): a replay never counts twice.
func CaptureStreamActivity(ctx context.Context, env *core.Env, in CaptureInput) error {
	if in.EventID == "" || in.ChannelID == "" {
		return nil
	}
	now := env.Clock.Now()
	at := in.OccurredAt
	if at.IsZero() {
		at = now
	}
	at = Millis(at)
	if at.Before(now.Add(-activityRetention)) || at.After(now.Add(time.Minute)) {
		return nil
	}
	db, err := DB(ctx, env, "stream-activity")
	if err != nil {
		return err
	}
	session := in.Session
	if session == nil {
		if session, err = FindSessionAt(ctx, db, in.ChannelID, at, 1500*time.Millisecond); err != nil {
			return err
		}
	}
	if session == nil || at.Before(session.StartedAt) {
		return nil
	}
	value := 1.0
	if in.Value != nil {
		value = *in.Value
	}
	if !math.IsNaN(value) {
		value = math.Max(0, value)
	}
	outcome := "ok"
	if in.Outcome == "error" {
		outcome = "error"
	}
	emotes := bson.A{}
	for _, e := range in.Emotes {
		emotes = append(emotes, bson.D{{Key: "key", Value: e.Key}, {Key: "label", Value: e.Label}, {Key: "count", Value: Num(e.Count)}})
	}
	offset := float64(at.UnixMilli()-Millis(session.StartedAt).UnixMilli()) / 1000
	res, err := JournaledCollection(db, CollActivity).UpdateOne(ctx,
		bson.D{{Key: "_id", Value: Hash(in.ChannelID, in.Kind, in.EventID)}},
		bson.D{{Key: "$setOnInsert", Value: bson.D{
			{Key: "channelID", Value: in.ChannelID}, {Key: "session_id", Value: session.ID}, {Key: "occurredAt", Value: at},
			{Key: "offset", Value: Num(offset)}, {Key: "kind", Value: in.Kind},
			{Key: "actor", Value: Bounded(in.Actor, 64)}, {Key: "actorLabel", Value: Bounded(in.ActorLabel, 64)},
			{Key: "key", Value: Bounded(in.Key, 100)}, {Key: "label", Value: Bounded(in.Label, 100)},
			{Key: "value", Value: Num(value)}, {Key: "outcome", Value: outcome}, {Key: "emotes", Value: emotes},
			{Key: "processed", Value: false}, {Key: "expiresAt", Value: at.Add(activityRetention)},
			// Mongoose setDefaultsOnInsert: the dashboard projection's null marker.
			{Key: "dashboardProcessed", Value: nil},
		}}}, options.UpdateOne().SetUpsert(true))
	if err != nil {
		if isDuplicate(err) {
			return nil
		}
		return err
	}
	// Journaled and new: wake the projector. A replayed receipt changes nothing.
	if res.UpsertedCount > 0 {
		notifyStreamWake(env)
	}
	return nil
}
