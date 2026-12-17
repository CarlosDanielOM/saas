package main

import (
	"context"
	"fmt"
	"time"

	"dimacron/checks/lab"
	"dimacron/internal/core"
	"go.mongodb.org/mongo-driver/v2/bson"
)

type mediaClock struct {
	core.Clock
	at time.Time
}

func (c mediaClock) Now() time.Time { return c.at }
func mediaAt(t time.Time) func(*core.Env) {
	return func(e *core.Env) { e.Clock = mediaClock{e.Clock, t} }
}

func mediaCount(ctx context.Context, s *lab.Suite, collection string, filter bson.M, want int64) error {
	n, err := s.DB.Collection(collection).CountDocuments(ctx, filter)
	if err != nil {
		return err
	}
	if n != want {
		return fmt.Errorf("%s matched %d documents, expected %d", collection, n, want)
	}
	return nil
}

func mediaTTL(ctx context.Context, s *lab.Suite, key string, want time.Duration) error {
	ttl, err := s.Redis.TTL(ctx, key).Result()
	if err != nil {
		return err
	}
	if ttl > want || ttl < want-30*time.Second {
		return fmt.Errorf("unexpected TTL for %s: %v", key, ttl)
	}
	return nil
}

const mediaIntents = "cron_job_intents"

func mediaIntent(id, status string) bson.M {
	return bson.M{"jobID": id, "status": status, "_id": bson.M{"$type": "objectId"},
		"payload.id": id, "createdAt": bson.M{"$type": "date"}, "updatedAt": bson.M{"$type": "date"},
		"dedupeUntil": bson.M{"$type": "date"}, "dueAt": bson.M{"$type": "date"}, "nextPublishAt": bson.M{"$type": "date"},
		"owner": bson.M{"$exists": false}, "token": bson.M{"$exists": false}, "leaseUntil": bson.M{"$exists": false}}
}

// The three identity indexes fence duplicate legacy payloads. Ambiguous and
// automatic acceptances must never disappear through a TTL index.
func mediaIntentIndexes(ctx context.Context, s *lab.Suite) error {
	cur, err := s.DB.Collection(mediaIntents).Indexes().List(ctx)
	if err != nil {
		return err
	}
	defer cur.Close(ctx)
	need := map[string]bool{"jobID": false, "activeKey": true, "automaticKey": true}
	recovery := map[string]bool{"nextPublishAt": true, "leaseUntil": true}
	for cur.Next(ctx) {
		var i struct {
			Key            bson.D
			Unique, Sparse bool
			TTL            any `bson:"expireAfterSeconds"`
		}
		if err := cur.Decode(&i); err != nil {
			return err
		}
		if i.TTL != nil {
			return fmt.Errorf("TTL on durable cron evidence")
		}
		if len(i.Key) == 1 && i.Unique {
			k := i.Key[0].Key
			if sparse, ok := need[k]; ok && sparse == i.Sparse {
				delete(need, k)
			}
		}
		if len(i.Key) == 4 && i.Key[0].Key == "queueKey" && i.Key[1].Key == "status" && i.Key[3].Key == "_id" {
			delete(recovery, i.Key[2].Key)
		}
	}
	if err := cur.Err(); err != nil {
		return err
	}
	if len(need)+len(recovery) > 0 {
		return fmt.Errorf("missing cron identity or recovery index")
	}
	return nil
}
