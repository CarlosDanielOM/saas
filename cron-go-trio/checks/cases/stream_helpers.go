package main

import (
	"context"
	"fmt"
	"reflect"
	"time"

	"dimacron/checks/lab"
	"dimacron/internal/core"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

// Override wall time only. Watchdogs and cancellation still use live timers.
type streamClock struct {
	core.Clock
	at time.Time
}

func (c streamClock) Now() time.Time { return c.at }

func streamAt(at time.Time) func(*core.Env) {
	return func(e *core.Env) { e.Clock = streamClock{e.Clock, at} }
}

func streamCount(ctx context.Context, col *mongo.Collection, filter bson.M, want int64, what string) error {
	n, err := col.CountDocuments(ctx, filter)
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	if n != want {
		return fmt.Errorf("%s: %s has %d matches, want %d", what, col.Name(), n, want)
	}
	return nil
}

func streamType(t string) bson.M { return bson.M{"$type": t} }

func streamTTL(ctx context.Context, s *lab.Suite, key string, want time.Duration) error {
	ttl, err := s.Redis.PTTL(ctx, key).Result()
	if err != nil {
		return err
	}
	if ttl <= 0 || ttl > want || ttl < want-30*time.Second {
		return fmt.Errorf("unexpected TTL for %s: %v, want near %v", key, ttl, want)
	}
	return nil
}

type streamIndex struct {
	Name   string
	Key    bson.D
	Sparse bool
	Unique bool
	Filter bson.D `bson:"partialFilterExpression"`
	Expiry *int32 `bson:"expireAfterSeconds"`
}

func streamIndexes(ctx context.Context, col *mongo.Collection, want map[string]streamIndex) error {
	cur, err := col.Indexes().List(ctx)
	if err != nil {
		return err
	}
	defer cur.Close(ctx)
	var indexes []streamIndex
	if err := cur.All(ctx, &indexes); err != nil {
		return err
	}
	for _, idx := range indexes {
		spec, ok := want[idx.Name]
		if !ok {
			continue
		}
		if !reflect.DeepEqual(idx.Key, spec.Key) || idx.Sparse != spec.Sparse || idx.Unique != spec.Unique ||
			!reflect.DeepEqual(idx.Expiry, spec.Expiry) || !reflect.DeepEqual(idx.Filter, spec.Filter) {
			return fmt.Errorf("wrong index definition %s.%s", col.Name(), idx.Name)
		}
		delete(want, idx.Name)
	}
	for name := range want {
		return fmt.Errorf("missing index %s.%s", col.Name(), name)
	}
	return nil
}

func streamKeys(names ...string) bson.D {
	var keys bson.D
	for _, name := range names {
		keys = append(keys, bson.E{Key: name, Value: int32(1)})
	}
	return keys
}
