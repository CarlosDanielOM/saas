// Package memory implements the stream summary and maintenance workflows.
package memory

import (
	"context"
	"errors"
	"time"

	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const (
	personalities = "channelaipersonalities"
	memories      = "channelaimemories"
	summaries     = "channelstreamsummaries"
	sessions      = "streamsessions"
	snapshots     = "streamviewersnapshots"
)

type repository interface {
	one(context.Context, string, bson.M, bson.D) (bson.M, error)
	many(context.Context, string, bson.M, bson.D, int) ([]bson.M, error)
	count(context.Context, bson.M) (int64, error)
	save(context.Context, bson.M, bson.M, time.Time) error
	write(context.Context, bson.M, bson.M) error
}

type mongoStore struct{ db *mongo.Database }

func (s mongoStore) one(ctx context.Context, collection string, q bson.M, sort bson.D) (bson.M, error) {
	opts := options.FindOne()
	if sort != nil {
		opts.SetSort(sort)
	}
	if collection == "users" {
		opts.SetProjection(bson.M{"email": 1, "language": 1, "accounts.type": 1, "accounts.id": 1, "accounts.actived": 1, "accounts.email": 1})
	}
	var m bson.M
	err := s.db.Collection(collection).FindOne(ctx, q, opts).Decode(&m)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	return m, err
}

func (s mongoStore) many(ctx context.Context, collection string, q bson.M, sort bson.D, limit int) ([]bson.M, error) {
	opts := options.Find().SetSort(sort).SetLimit(int64(limit))
	cur, err := s.db.Collection(collection).Find(ctx, q, opts)
	if err != nil {
		return nil, err
	}
	var rows []bson.M
	err = cur.All(ctx, &rows)
	return rows, err
}

func (s mongoStore) count(ctx context.Context, q bson.M) (int64, error) {
	return s.db.Collection(memories).CountDocuments(ctx, q)
}

func (s mongoStore) save(ctx context.Context, key, fields bson.M, now time.Time) error {
	fields["updated_at"] = now
	_, err := s.db.Collection(summaries).UpdateOne(ctx, key, bson.M{
		"$set": fields, "$setOnInsert": bson.M{"created_at": now,
			"__v": 0},
	}, options.UpdateOne().SetUpsert(true))
	return err
}

// A nil predicate inserts a new memory. A nil patch deletes an existing one.
func (s mongoStore) write(ctx context.Context, key, patch bson.M) error {
	c := s.db.Collection(memories)
	switch {
	case key == nil:
		_, err := c.InsertOne(ctx, patch)
		return err
	case patch == nil:
		res, err := c.DeleteOne(ctx, key)
		if err == nil && res.DeletedCount == 0 {
			return mongo.ErrNoDocuments
		}
		return err
	default:
		res, err := c.UpdateOne(ctx, key, bson.M{"$set": patch})
		if err == nil && res.MatchedCount == 0 {
			return mongo.ErrNoDocuments
		}
		return err
	}
}

// EnsureIndexes mirrors the two Mongoose schemas written by this worker.
func EnsureIndexes(ctx context.Context, db *mongo.Database) error {
	key := func(keys ...string) mongo.IndexModel {
		d := bson.D{}
		for _, k := range keys {
			dir := 1
			if k[0] == '-' {
				dir = -1
				k = k[1:]
			}
			d = append(d, bson.E{Key: k, Value: dir})
		}
		return mongo.IndexModel{Keys: d}
	}
	unique := func(sparse bool, keys ...string) mongo.IndexModel {
		m := key(keys...)
		m.Options = options.Index().SetUnique(true)
		if sparse {
			m.Options.SetSparse(true)
		}
		return m
	}
	_, err := db.Collection(memories).Indexes().CreateMany(ctx, []mongo.IndexModel{
		key("channelID", "status", "type"),
		unique(true, "qdrantPointID"),
		unique(false, "channelID", "fingerprint"),
		key("channelID", "-updatedAt"),
		key("channelID", "subject.username", "type"),
		key("channelID", "subject.userID", "status", "type"),
	})
	if err != nil {
		return err
	}
	_, err = db.Collection(summaries).Indexes().CreateMany(ctx, []mongo.IndexModel{
		key("channelID"), key("stream_session_id"), key("started_at"), key("ended_at"), key("status"), key("source"),
		unique(false, "channelID", "stream_session_id", "source"), key("channelID", "-ended_at"), key("status", "-created_at"),
	})
	return err
}

func enabled(m bson.M, k string) bool { return m[k] == nil || doc.Bool(m, k) }
func number(m bson.M, k string, def float64) float64 {
	if m[k] == nil {
		return def
	}
	return doc.Float(m, k)
}

func first(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
