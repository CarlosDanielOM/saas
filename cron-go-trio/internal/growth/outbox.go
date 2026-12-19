package growth

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"time"

	"dimacron/internal/core"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const queueName = "growth_outbox"
const preferences = "growth_delivery_preferences"

var never = time.UnixMilli(8640000000000000)

func initialize(ctx context.Context, db *mongo.Database) error {
	var indexes []mongo.IndexModel
	for _, field := range []string{"next_at", "next_at_expiry", "lease", "creator_ref", "anon_ref", "expires_at_ttl"} {
		opts := options.Index().SetName(field)
		keys := bson.D{{Key: field, Value: 1}}
		switch field {
		case "next_at_expiry":
			keys = bson.D{{Key: "next_at", Value: 1}, {Key: "expires_at", Value: 1}}
		case "creator_ref", "anon_ref":
			opts.SetSparse(true)
		case "expires_at_ttl":
			keys[0].Key = "expires_at"
			opts.SetExpireAfterSeconds(0)
		}
		indexes = append(indexes, mongo.IndexModel{Keys: keys, Options: opts})
	}
	if _, err := db.Collection(queueName).Indexes().CreateMany(ctx, indexes); err != nil {
		return err
	}
	_, err := db.Collection(preferences).Indexes().CreateOne(ctx, mongo.IndexModel{Keys: bson.D{{Key: "expires_at", Value: 1}}, Options: options.Index().SetExpireAfterSeconds(0)})
	return err
}

type row struct {
	ID       string `bson:"_id"`
	Body     string `bson:"body"`
	Attempts int    `bson:"attempts"`
}

func enqueue(ctx context.Context, q *mongo.Collection, event M, at time.Time) (string, error) {
	if !in(text(event["type"]), "feature_configured module_used module_metric stream_ended stream_observed") {
		return "", invalidEvent
	}
	body, err := serialize(event)
	if err != nil {
		return "", err
	}
	id := M{"_id": event["event_id"]}
	record := M{"body": body, "attempts": 0, "next_at": at, "expires_at": at.Add(7 * 24 * time.Hour), "lease": nil, "creator_ref": event["creator_ref"]}
	for range 3 {
		write, cancel := context.WithTimeout(ctx, 3*time.Second)
		result, err := q.UpdateOne(write, id, M{"$setOnInsert": record}, options.UpdateOne().SetUpsert(true))
		cancel()
		if err == nil && result.UpsertedCount == 1 {
			return "queued", nil
		}
		if err != nil && !mongo.IsDuplicateKeyError(err) {
			return "", err
		}
		var prev row
		err = q.FindOne(ctx, id, options.FindOne().SetProjection(M{"body": 1})).Decode(&prev)
		if errors.Is(err, mongo.ErrNoDocuments) {
			continue
		}
		if err != nil {
			return "", err
		}
		if prev.Body != body {
			return "conflict", nil
		}
		return "duplicate", nil
	}
	return "duplicate", nil
}

func due(at time.Time) M { return M{"next_at": M{"$lte": at}, "expires_at": M{"$gt": at}} }

type queueStore interface {
	claim(context.Context, string, time.Time) ([]row, error)
	settle(context.Context, string, []string, M) (int64, error)
}
type mongoQueue struct{ q *mongo.Collection }

func (m mongoQueue) claim(ctx context.Context, token string, now time.Time) ([]row, error) {
	f := due(now)
	cur, err := m.q.Find(ctx, f, options.Find().SetSort(M{"next_at": 1}).SetLimit(100).SetProjection(M{"_id": 1}))
	if err != nil {
		return nil, err
	}
	var candidates []row
	if err = cur.All(ctx, &candidates); err != nil || len(candidates) == 0 {
		return nil, err
	}
	ids := make([]string, len(candidates))
	for i, d := range candidates {
		ids[i] = d.ID
	}
	f["_id"] = M{"$in": ids}
	_, err = m.q.UpdateMany(ctx, f, M{"$set": M{"lease": token, "next_at": now.Add(90 * time.Second)}, "$inc": M{"attempts": 1}})
	if err != nil {
		return nil, err
	}
	cur, err = m.q.Find(ctx, M{"lease": token})
	if err != nil {
		return nil, err
	}
	var docs []row
	err = cur.All(ctx, &docs)
	return docs, err
}

func (m mongoQueue) settle(ctx context.Context, token string, ids []string, update M) (int64, error) {
	filter := M{"_id": M{"$in": ids}, "lease": token}
	if update == nil {
		res, err := m.q.DeleteMany(ctx, filter)
		if err != nil || res == nil {
			return 0, err
		}
		return res.DeletedCount, nil
	}
	res, err := m.q.UpdateMany(ctx, filter, update)
	if err != nil || res == nil {
		return 0, err
	}
	return res.ModifiedCount, nil
}

func (m mongoQueue) health(ctx context.Context, at time.Time) (core.Health, error) {
	ctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	backlog, err := m.q.CountDocuments(ctx, due(at))
	if err != nil {
		return nil, err
	}
	dead, err := m.q.CountDocuments(ctx, M{"next_at": never})
	if err != nil {
		return nil, err
	}
	var oldest struct {
		Next time.Time `bson:"next_at"`
	}
	err = m.q.FindOne(ctx, due(at), options.FindOne().SetSort(M{"next_at": 1}).SetProjection(M{"next_at": 1})).Decode(&oldest)
	var age any
	if err == nil {
		age = at.UnixMilli() - oldest.Next.UnixMilli()
	} else if !errors.Is(err, mongo.ErrNoDocuments) {
		return nil, err
	}
	return core.Health{"backlog": backlog, "dead": dead, "oldest_due_ms": age}, nil
}

func randomToken() string {
	var token [16]byte
	rand.Read(token[:])
	return hex.EncodeToString(token[:])
}
