package duels

import (
	"context"
	"errors"
	"regexp"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

type channel struct {
	ID        string   `bson:"_id"`
	DueAt     *float64 `bson:"dueAt"`
	Lease     float64  `bson:"leaseUntil"`
	Challenge *struct {
		ID      string  `bson:"id"`
		Expires float64 `bson:"expiresAt"`
	} `bson:"challenge"`
	Run *battle `bson:"run"`
}

type restore struct {
	ID      string  `bson:"_id"`
	Channel string  `bson:"channel"`
	User    string  `bson:"userId"`
	DueAt   float64 `bson:"dueAt"`
	Lease   float64 `bson:"leaseUntil"`
}

type store interface {
	due(context.Context, float64) ([]channel, error)
	claim(context.Context, string, float64) (*channel, error)
	update(context.Context, bson.M, bson.M, bson.M) (bool, error)
	record(context.Context, string, *battle) error
	enabled(context.Context, string) (bool, error)
	insert(context.Context, restore) error
	reschedule(context.Context, string, float64) error
	restores(context.Context, float64) ([]restore, error)
	lock(context.Context, restore, float64) (bool, error)
	ack(context.Context, restore) error
	retry(context.Context, restore, float64) error
}

type mongoStore struct{ channels, results, roles *mongo.Collection }

func dueFilter(now float64) bson.M {
	return bson.M{"dueAt": bson.M{"$ne": nil, "$lte": now}, "leaseUntil": bson.M{"$lte": now}}
}

func (m mongoStore) due(ctx context.Context, now float64) ([]channel, error) {
	cur, err := m.channels.Find(ctx, dueFilter(now), options.Find().SetSort(bson.D{{Key: "dueAt", Value: 1}}).SetLimit(10).SetProjection(bson.M{"_id": 1}))
	if err != nil {
		return nil, err
	}
	var rows []channel
	err = cur.All(ctx, &rows)
	return rows, err
}

func (m mongoStore) claim(ctx context.Context, id string, now float64) (*channel, error) {
	filter := dueFilter(now)
	filter["_id"] = id
	var row channel
	err := m.channels.FindOneAndUpdate(ctx, filter, bson.M{"$set": bson.M{"leaseUntil": now + 30000}}, options.FindOneAndUpdate().SetReturnDocument(options.After)).Decode(&row)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	return &row, err
}

func (m mongoStore) update(ctx context.Context, filter, set, inc bson.M) (bool, error) {
	change := bson.M{"$set": set}
	if inc != nil {
		change["$inc"] = inc
	}
	res, err := m.channels.UpdateOne(ctx, filter, change)
	return err == nil && res.ModifiedCount > 0, err
}

func (m mongoStore) record(ctx context.Context, id string, b *battle) error {
	w, l := b.players()
	var streamer any
	if b.Enraged == "left" {
		streamer = b.Challenger
	} else if b.Enraged == "right" {
		streamer = b.Opponent
	}
	_, err := m.results.InsertOne(ctx, bson.M{"_id": b.ID, "channel": id, "winner": w, "loser": l, "streamer": streamer, "at": b.EndsAt})
	if mongo.IsDuplicateKeyError(err) {
		return nil
	}
	return err
}

var channelID = regexp.MustCompile("^[0-9]{1,30}$")

func (m mongoStore) enabled(ctx context.Context, id string) (bool, error) {
	if !channelID.MatchString(id) {
		return false, errors.New("Invalid channel ID")
	}
	// Missing settings, including a removed channel, default to no timeout.
	err := m.channels.FindOne(ctx, bson.M{"_id": id, "settings.timeoutEnabled": true}, options.FindOne().SetProjection(bson.M{"_id": 1})).Err()
	if errors.Is(err, mongo.ErrNoDocuments) {
		return false, nil
	}
	return err == nil, err
}

func (m mongoStore) insert(ctx context.Context, r restore) error {
	_, err := m.roles.InsertOne(ctx, bson.M{"_id": r.ID, "channel": r.Channel, "userId": r.User, "dueAt": r.DueAt, "leaseUntil": 0})
	return err
}

func (m mongoStore) reschedule(ctx context.Context, id string, due float64) error {
	_, err := m.roles.UpdateOne(ctx, bson.M{"_id": id}, bson.M{"$set": bson.M{"dueAt": due}})
	return err
}

func (m mongoStore) restores(ctx context.Context, now float64) ([]restore, error) {
	cur, err := m.roles.Find(ctx, bson.M{"dueAt": bson.M{"$lte": now}, "leaseUntil": bson.M{"$lte": now}}, options.Find().SetLimit(10))
	if err != nil {
		return nil, err
	}
	var rows []restore
	err = cur.All(ctx, &rows)
	return rows, err
}

func (m mongoStore) lock(ctx context.Context, r restore, now float64) (bool, error) {
	result, err := m.roles.UpdateOne(ctx, bson.M{"_id": r.ID, "leaseUntil": bson.M{"$lte": now}, "dueAt": bson.M{"$lte": now}}, bson.M{"$set": bson.M{"leaseUntil": r.Lease}})
	return err == nil && result.ModifiedCount > 0, err
}

func (m mongoStore) ack(ctx context.Context, r restore) error {
	_, err := m.roles.DeleteOne(ctx, bson.M{"_id": r.ID, "leaseUntil": r.Lease})
	return err
}

func (m mongoStore) retry(ctx context.Context, r restore, due float64) error {
	_, err := m.roles.UpdateOne(ctx, bson.M{"_id": r.ID, "leaseUntil": r.Lease}, bson.M{"$set": bson.M{"dueAt": due, "leaseUntil": 0}})
	return err
}
