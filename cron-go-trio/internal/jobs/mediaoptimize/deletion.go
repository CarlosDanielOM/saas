package mediaoptimize

import (
	"context"
	"math"
	"slices"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/objectstore"
	"dimacron/internal/shared"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

type deletionStore interface {
	tombstones(context.Context, time.Time) ([]bson.M, error)
	find(context.Context, bson.M, bson.M) (bson.M, error)
	remove(context.Context, bson.M) error
	reschedule(context.Context, bson.M, bson.M) error
}

var deletionProjection = bson.M{"deletion": 1, "optimize.pendingKeys": 1, "variants.s3Key": 1, "s3Key": 1, "scope": 1, "thumbnailAssetID": 1}

func deletionFilter(now time.Time) bson.M {
	// Dotted Mongo predicates traverse arrays. Reject those before the batch
	// limit so malformed rows cannot continually starve later tombstones.
	return bson.M{
		"deletedAt":            bson.M{"$type": "date"},
		"deletion.requestedAt": bson.M{"$type": "date", "$lte": now.Add(-10 * time.Minute)},
		"$nor":                 bson.A{bson.M{"deletion": bson.M{"$type": "array"}}, bson.M{"deletion.requestedAt": bson.M{"$type": "array"}}},
		"$or":                  shared.DueOrUnset("deletion.nextAttemptAt", now),
	}
}
func (s *mongoStore) tombstones(ctx context.Context, now time.Time) ([]bson.M, error) {
	ctx, cancel := context.WithTimeout(ctx, mongoTimeout)
	defer cancel()
	opts := options.Find().SetProjection(deletionProjection).SetSort(bson.D{{Key: "deletion.requestedAt", Value: 1}}).SetLimit(20)
	cursor, err := s.assets.Find(ctx, deletionFilter(now), opts)
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)
	var rows []bson.M
	err = cursor.All(ctx, &rows)
	return rows, err
}

func (s *mongoStore) remove(ctx context.Context, filter bson.M) error {
	ctx, cancel := context.WithTimeout(ctx, mongoTimeout)
	defer cancel()
	_, err := s.assets.DeleteOne(ctx, filter)
	return err
}
func (s *mongoStore) reschedule(ctx context.Context, filter, set bson.M) error {
	_, err := updateOne(ctx, s.assets, filter, bson.M{"$set": set})
	return err
}

func deletionKeys(row bson.M) []string {
	var keys []string
	add := func(v any) {
		if key, ok := v.(string); ok && key != "" {
			keys = append(keys, key)
		}
	}
	add(row["s3Key"])
	for _, path := range []string{"deletion.keys", "optimize.pendingKeys"} {
		for _, v := range doc.Array(row, path) {
			add(v)
		}
	}
	for _, v := range doc.Array(row, "variants") {
		add(doc.Get(v, "s3Key"))
	}
	return keys
}

func hasOtherParent(ctx context.Context, s deletionStore, thumbnail, parent bson.ObjectID) (bool, error) {
	row, err := s.find(ctx, bson.M{"_id": bson.M{"$ne": parent}, "thumbnailAssetID": thumbnail, "deletedAt": nil}, bson.M{"_id": 1})
	return row != nil, err
}

// A shared thumbnail may be in its own tombstone and in an older parent's
// deletion snapshot. Protect its keys in both places until the last parent goes.
func (w *worker) cleanupRow(ctx context.Context, s deletionStore, row, fence bson.M, id bson.ObjectID) (retry, failed bool) {
	if row["scope"] == "system" {
		shared, err := hasOtherParent(ctx, s, id, id)
		if err != nil {
			return true, true
		}
		if shared {
			return true, false
		}
	}
	keys := deletionKeys(row)
	var unshared bson.M
	if thumbnail, ok := row["thumbnailAssetID"].(bson.ObjectID); ok {
		shared, err := hasOtherParent(ctx, s, thumbnail, id)
		if err != nil {
			return true, true
		}
		lookup := bson.M{"_id": thumbnail, "scope": "system"}
		thumb, err := s.find(ctx, lookup, deletionProjection)
		if err != nil {
			return true, true
		}
		if thumb != nil {
			if shared {
				protected := map[string]bool{}
				for _, k := range deletionKeys(thumb) {
					protected[k] = true
				}
				keys = slices.DeleteFunc(keys, func(k string) bool { return protected[k] })
			} else {
				keys = append(keys, deletionKeys(thumb)...)
				unshared = lookup
			}
		}
	}
	if len(w.deleteKeys(ctx, objectstore.UniqueKeys(keys))) != 0 {
		return true, true
	}
	// Keep the parent retry record until its system thumbnail is gone.
	if unshared != nil && s.remove(ctx, unshared) != nil {
		return true, true
	}
	if s.remove(ctx, fence) != nil {
		return true, true
	}
	return false, false
}

func deletionRetry(row bson.M, now time.Time) bson.M {
	attempts := doc.Float(row, "deletion.attempts")
	if !(attempts > 0 && attempts <= maxSafeInteger && math.Trunc(attempts) == attempts) {
		attempts = 0
	}
	delay := min(5*time.Minute<<min(int(attempts), 7), 6*time.Hour)
	return bson.M{"deletion.attempts": doc.NumberValue(attempts + 1), "deletion.nextAttemptAt": now.Add(delay)}
}

func (w *worker) sweepDeletions(ctx context.Context, s deletionStore, now time.Time) (core.Outcome, error) {
	rows, err := s.tombstones(ctx, now)
	if err != nil {
		return core.Outcome{}, err
	}
	var result core.Outcome
	malformed := 0
	for _, row := range rows {
		if w.stopping.Err() != nil {
			break
		}
		id, ok := row["_id"].(bson.ObjectID)
		requested := doc.Get(row, "deletion.requestedAt")
		switch requested.(type) {
		case bson.DateTime, time.Time:
			if t := doc.Time(row, "deletion.requestedAt").UnixMilli(); t < -8640000000000000 || t > 8640000000000000 {
				ok = false
			}
		default:
			ok = false
		}
		if !ok {
			malformed++
			continue
		}
		fence := bson.M{"_id": id, "deletedAt": bson.M{"$type": "date"}, "deletion.requestedAt": requested}
		result.Events++
		retry, failed := w.cleanupRow(ctx, s, row, fence, id)
		if !retry {
			continue
		}
		if failed {
			result.Failed = true
			w.env.Log.Warn("media-optimize: Could not complete tombstoned media cleanup", core.Fields{"id": id.Hex()})
		}
		if err := s.reschedule(ctx, fence, deletionRetry(row, now)); err != nil {
			result.Failed = true
			w.env.Log.Warn("media-optimize: Could not schedule tombstoned media retry", core.Fields{"id": id.Hex()})
		}
	}
	if malformed > 0 {
		w.env.Log.Warn("media-optimize: Skipping malformed media deletion records", core.Fields{"count": malformed})
	}
	return result, nil
}
