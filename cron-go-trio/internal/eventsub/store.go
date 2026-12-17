package eventsub

import (
	"context"
	"errors"

	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

type channels struct {
	ids   []string
	names map[string]string
}

type repository interface {
	active(context.Context) (channels, error)
	raid(context.Context, string, bool, bool) (bool, error)
	find(context.Context, bson.M) ([]bson.M, error)
	one(context.Context, bson.M) (bson.M, error)
	upsert(context.Context, bson.M) error
	set(context.Context, bson.M, bson.M, bool) error
	remove(context.Context, bson.M, bool) (int64, error)
}

type store struct {
	db   *mongo.Database
	subs *mongo.Collection
}

func (s store) active(ctx context.Context) (channels, error) {
	out := channels{ids: []string{}, names: map[string]string{}}
	query := bson.M{"accounts": bson.M{"$elemMatch": bson.M{"type": "twitch", "actived": true, "has_permissions": true}}}
	fields := bson.M{"accounts.type": 1, "accounts.id": 1, "accounts.name": 1, "accounts.actived": 1, "accounts.has_permissions": 1}
	cur, err := s.db.Collection("users").Find(ctx, query, options.Find().SetProjection(fields))
	if err != nil {
		return out, err
	}
	defer cur.Close(ctx)
	for cur.Next(ctx) {
		var user bson.M
		if err := cur.Decode(&user); err != nil {
			return out, err
		}
		for _, a := range doc.Array(user, "accounts") {
			id := doc.String(a, "id")
			if id == "" || doc.String(a, "type") != "twitch" || !doc.Bool(a, "actived") || !doc.Bool(a, "has_permissions") {
				continue
			}
			if _, exists := out.names[id]; !exists {
				out.ids = append(out.ids, id)
			}
			name := doc.String(a, "name")
			if name == "" {
				name = id
			}
			out.names[id] = name
		}
	}
	return out, cur.Err()
}

func (s store) raid(ctx context.Context, id string, outgoing, existingPair bool) (bool, error) {
	direction := "incoming"
	if outgoing {
		direction = "outgoing"
	}
	var pref bson.M
	err := s.db.Collection("raid_subscription_preferences").FindOne(ctx, bson.M{"_id": id + ":" + direction}).Decode(&pref)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return !outgoing || existingPair, nil
	}
	return err == nil && pref["deleted"] != true, err
}

func (s store) find(ctx context.Context, filter bson.M) ([]bson.M, error) {
	cur, err := s.subs.Find(ctx, filter)
	if err != nil {
		return nil, err
	}
	var rows []bson.M
	err = cur.All(ctx, &rows)
	return rows, err
}
func (s store) one(ctx context.Context, filter bson.M) (bson.M, error) {
	var row bson.M
	err := s.subs.FindOne(ctx, filter).Decode(&row)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	return row, err
}
func (s store) upsert(ctx context.Context, set bson.M) error {
	_, err := s.subs.UpdateOne(ctx, bson.M{"id": set["id"]}, UpsertFields(set), options.UpdateOne().SetUpsert(true))
	return err
}
func (s store) set(ctx context.Context, filter, set bson.M, many bool) error {
	if len(set) == 0 {
		return nil
	}
	update := bson.M{"$set": set}
	if many {
		_, err := s.subs.UpdateMany(ctx, filter, update)
		return err
	}
	_, err := s.subs.UpdateOne(ctx, filter, update)
	return err
}
func (s store) remove(ctx context.Context, filter bson.M, many bool) (int64, error) {
	var result *mongo.DeleteResult
	var err error
	if many {
		result, err = s.subs.DeleteMany(ctx, filter)
	} else {
		result, err = s.subs.DeleteOne(ctx, filter)
	}
	if err != nil {
		return 0, err
	}
	return result.DeletedCount, nil
}
