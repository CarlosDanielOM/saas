package commands

import (
	"context"
	"errors"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/writeconcern"
)

type accountLookup func(context.Context, []string) (map[string]bool, error)

// Check Mongo immediately before writing. A cached Twitch account may
// survive its deletion, and a pending timer can outlive that cache too.
func withAccounts(ctx context.Context, rows []bson.M, lookup accountLookup) ([]bson.M, error) {
	seen := map[string]bool{}
	var ids []string
	for _, row := range rows {
		id := doc.String(row, "channelID")
		if id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return rows, nil
	}
	known, err := lookup(ctx, ids)
	if err != nil {
		return nil, err
	}
	kept := rows[:0]
	for _, row := range rows {
		if id := doc.String(row, "channelID"); id == "" || known[id] {
			kept = append(kept, row)
		}
	}
	return kept, nil
}

func activitySink(ctx context.Context, env *core.Env, batch []bson.M) error {
	db, err := env.Mongo.Database(ctx, "ActivityLog")
	if err != nil {
		return err
	}
	rows, err := withAccounts(ctx, batch, func(ctx context.Context, ids []string) (map[string]bool, error) {
		op, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		filter := bson.M{"accounts": bson.M{"$elemMatch": bson.M{"type": "twitch", "id": bson.M{"$in": ids}}}}
		cursor, err := db.Collection("users").Find(op, filter, options.Find().SetProjection(bson.M{"accounts.id": 1, "accounts.type": 1}))
		if err != nil {
			return nil, err
		}
		defer cursor.Close(op)
		known := map[string]bool{}
		for cursor.Next(op) {
			var user bson.M
			if err := cursor.Decode(&user); err != nil {
				return nil, err
			}
			for _, account := range doc.Array(user, "accounts") {
				if doc.String(account, "type") == "twitch" {
					known[doc.String(account, "id")] = true
				}
			}
		}
		return known, cursor.Err()
	})
	if err != nil || len(rows) == 0 {
		return err
	}
	logs := db.Collection("activity_logs", options.Collection().SetWriteConcern(writeconcern.W1()))
	_, err = logs.InsertMany(ctx, rows, options.InsertMany().SetOrdered(false))
	var bulk mongo.BulkWriteException
	if errors.As(err, &bulk) && bulk.WriteConcernError == nil && len(bulk.WriteErrors) > 0 {
		for _, e := range bulk.WriteErrors {
			if e.Code != 11000 {
				return err
			}
		}
		return nil
	}
	return err
}
