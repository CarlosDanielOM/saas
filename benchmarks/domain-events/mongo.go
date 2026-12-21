package main

import (
	"context"
	"errors"
	"time"

	"dimacron/internal/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// Only bypass the duplicate ensure read when Drain has already loaded this
// exact receipt. The subsequent atomic claim still checks the database.
type mongoDeliveries struct{ *mongo.Collection }

func (m mongoDeliveries) FindOneAndUpdate(ctx context.Context, filter, update any, opts ...options.Lister[options.FindOneAndUpdateOptions]) *mongo.SingleResult {
	if init, ok := update.(bson.M)["$setOnInsert"].(bson.M); ok {
		if row, ok := ctx.Value(readyReceipt{}).(bson.M); ok {
			f := filter.(bson.M)
			assert(row["consumer"] == f["consumer"] && row["eventKey"] == f["eventKey"] && row["eventID"] == init["eventID"], "wrong receipt")
			return mongo.NewSingleResultFromDocument(row, nil, nil)
		}
	}
	return m.Collection.FindOneAndUpdate(ctx, filter, update, opts...)
}

func (q *nativeQueue) mongoReady(ctx context.Context, d domain.Definition, ids ...bson.ObjectID) ([]receipt, error) {
	filter := domain.BenchmarkReadyFilter(d, time.Now())
	if len(ids) > 0 {
		filter["_id"] = bson.M{"$in": ids}
	}
	cur, err := q.deliveries.Find(ctx, filter, options.Find().SetSort(bson.D{{Key: "updatedAt", Value: 1}, {Key: "_id", Value: 1}}).SetLimit(int64(q.Batch)))
	if err != nil {
		return nil, err
	}
	var rows []bson.M
	if err = cur.All(ctx, &rows); err != nil {
		return nil, err
	}
	out := make([]receipt, len(rows))
	for i, r := range rows {
		assert(r["consumer"] == d.ID && r["topic"] == d.Topic, "wrong route")
		out[i] = receipt{EventID: r["eventID"].(bson.ObjectID).Hex(), EventKey: r["eventKey"].(string), mongoRow: r}
	}
	return out, nil
}

// Standalone MongoDB uses a separate journaled checkpoint write. A crash
// between completion and checkpointing leaves history for the fallback scan.
// This benchmark has one writer per consumer and fully dispatched windows.
func (q *nativeQueue) checkpointIfEmpty(ctx context.Context, d domain.Definition, last bson.ObjectID) error {
	pending := bson.M{"consumer": d.ID, "topic": d.Topic, "status": bson.M{"$in": bson.A{"pending", "retry", "processing"}}}
	err := q.deliveries.FindOne(ctx, pending, options.FindOne().SetProjection(bson.M{"_id": 1})).Err()
	if !errors.Is(err, mongo.ErrNoDocuments) {
		return err
	}
	return q.BenchmarkAdvance(ctx, d, last)
}

func verifyMongo(db *mongo.Database, tails map[string]bson.ObjectID, defs []domain.Definition) {
	for _, d := range defs {
		check(db.Collection("domain_event_checkpoints").FindOne(ctx, bson.M{"consumer": d.ID, "topic": d.Topic, "lastEventID": tails[d.ID]}).Err())
	}
	bad := bson.M{"$or": bson.A{bson.M{"attempts": bson.M{"$ne": 1}}, bson.M{"leaseToken": bson.M{"$ne": nil}}, bson.M{"lockedUntil": bson.M{"$ne": nil}}}}
	n, err := db.Collection("domain_event_deliveries").CountDocuments(ctx, bad)
	check(err)
	assert(n == 0, "unexpected attempts or active leases")
}
