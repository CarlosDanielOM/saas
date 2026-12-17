// Package raids shares raid journal handling, attribution and moderation fences
// between the two scheduled workers and the defense and history consumers.
package raids

import (
	"context"
	"errors"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/writeconcern"
)

type M = bson.M
type A = bson.A

var epoch = time.UnixMilli(0).UTC()

func journal(db *mongo.Database, name string) *mongo.Collection {
	j := true
	return db.Collection(name, options.Collection().SetWriteConcern(&writeconcern.WriteConcern{W: 1, Journal: &j}))
}

func one(r *mongo.SingleResult) (M, error) {
	var row M
	err := r.Decode(&row)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	return row, err
}

func exists(ctx context.Context, c *mongo.Collection, q M) (bool, error) {
	err := c.FindOne(ctx, q, options.FindOne().SetProjection(M{"_id": 1})).Err()
	if errors.Is(err, mongo.ErrNoDocuments) {
		return false, nil
	}
	return err == nil, err
}

func rows(ctx context.Context, c *mongo.Collection, filter M, sort bson.D, limit int64) ([]M, error) {
	cursor, err := c.Find(ctx, filter, options.Find().SetSort(sort).SetLimit(limit))
	if err != nil {
		return nil, err
	}
	var result []M
	err = cursor.All(ctx, &result)
	return result, err
}

func set(ctx context.Context, c *mongo.Collection, filter, values M) error {
	_, err := c.UpdateOne(ctx, filter, M{"$set": values})
	return err
}

func insert(ctx context.Context, c *mongo.Collection, id string, values M) error {
	_, err := c.UpdateOne(ctx, M{"_id": id}, M{"$setOnInsert": values}, options.UpdateOne().SetUpsert(true))
	return err
}

// On an insert race reapply the monotone or scheduling update, leaving the
// winner's initialized fields and any existing lease untouched.
func upsert(ctx context.Context, c *mongo.Collection, id string, update M) error {
	_, err := c.UpdateOne(ctx, M{"_id": id}, update, options.UpdateOne().SetUpsert(true))
	if mongo.IsDuplicateKeyError(err) {
		_, err = c.UpdateOne(ctx, M{"_id": id}, update)
	}
	return err
}

func dateValue(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return bson.NewDateTimeFromTime(t)
}

func activeAt(t time.Time) M { return M{"$gt": t} }
func dueAt(t time.Time) M    { return M{"$lte": t} }
