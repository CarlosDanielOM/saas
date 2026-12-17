package widgets

import (
	"bytes"
	"context"
	"errors"
	"regexp"

	"dimacron/internal/billing"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/writeconcern"
)

var channelID = regexp.MustCompile("^[0-9]{1,30}$")
var invalidChannel = errors.New("Invalid channel ID")

type store interface {
	read(ctx context.Context, filter, projection bson.M) (bson.M, error)
	insert(context.Context, bson.M) error
	premium(context.Context, string) (bool, error)
	update(ctx context.Context, filter, update bson.M) (bool, error)
}

type mongoStore struct {
	channels, users *mongo.Collection
}

func newStore(db *mongo.Database, journal bool) mongoStore {
	opts := options.Collection()
	if journal {
		opts.SetWriteConcern(&writeconcern.WriteConcern{W: 1, Journal: &journal})
	}
	return mongoStore{db.Collection("widget_channels", opts), db.Collection("users")}
}

func (s mongoStore) read(ctx context.Context, filter, projection bson.M) (bson.M, error) {
	raw, err := s.channels.FindOne(ctx, filter, options.FindOne().SetProjection(projection)).Raw()
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return decodeChannel(raw)
}

// Mutating a map converted from an ordered BSON document would only
// modify the copy. Decode nested documents as maps all the way down.
func decodeChannel(raw bson.Raw) (bson.M, error) {
	var row bson.M
	dec := bson.NewDecoder(bson.NewDocumentReader(bytes.NewReader(raw)))
	dec.DefaultDocumentM()
	err := dec.Decode(&row)
	return row, err
}

func (s mongoStore) insert(ctx context.Context, row bson.M) error {
	_, err := s.channels.InsertOne(ctx, row)
	if mongo.IsDuplicateKeyError(err) {
		return nil
	}
	return err
}

// The widget entitlement is the current users.plan_tier for the same
// embedded Twitch account, independent of chat activation or cached credits.
func (s mongoStore) premium(ctx context.Context, id string) (bool, error) {
	filter := bson.M{"accounts": bson.M{"$elemMatch": bson.M{"type": "twitch", "id": id}}, "plan_tier": bson.M{"$in": bson.A{billing.Premium, billing.Pro}}}
	err := s.users.FindOne(ctx, filter, options.FindOne().SetProjection(bson.M{"_id": 1})).Err()
	if errors.Is(err, mongo.ErrNoDocuments) {
		return false, nil
	}
	return err == nil, err
}

func (s mongoStore) update(ctx context.Context, filter, update bson.M) (bool, error) {
	res, err := s.channels.UpdateOne(ctx, filter, update)
	if err != nil {
		return false, err
	}
	return res.ModifiedCount != 0, nil
}

func revisionUpdate(set bson.M) bson.M {
	return bson.M{"$set": set, "$inc": bson.M{"revision": 1}}
}

func load(ctx context.Context, s store, id string) (bson.M, error) {
	if !channelID.MatchString(id) {
		return nil, invalidChannel
	}
	read := func() (bson.M, error) {
		return s.read(ctx, bson.M{"_id": id}, bson.M{"overlayToken": 0, "tokenHash": 0})
	}
	row, err := read()
	if err != nil {
		return nil, err
	}
	if row == nil {
		if err = s.insert(ctx, bson.M{"_id": id, "revision": 0, "state": initial(), "tokenHash": nil, "dueAt": nil, "receipts": bson.A{}, "eventReceipts": bson.A{}}); err != nil {
			return nil, err
		}
		row, err = read()
		if err != nil {
			return nil, err
		}
	}
	state, _ := row["state"].(bson.M)
	return row, normalize(state)
}
