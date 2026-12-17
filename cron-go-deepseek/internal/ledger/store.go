package ledger

import (
	"context"
	"errors"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"dimacron/internal/doc"
)

// MongoStore is the thin adapter from SyncStore to the existing users and
// follow_relationship_ledgers collections.
type MongoStore struct {
	ledger *mongo.Collection
	users  *mongo.Collection
}

// NewMongoStore wraps the production Mongo database.
func NewMongoStore(db *mongo.Database) *MongoStore {
	return &MongoStore{
		ledger: db.Collection(FollowersCollection),
		users:  db.Collection(UsersCollection),
	}
}

func (s *MongoStore) ResolveStreamer(ctx context.Context, channelID string) (Streamer, error) {
	var raw bson.M
	err := s.users.FindOne(ctx,
		bson.M{"accounts": bson.M{"$elemMatch": bson.M{"id": channelID, "type": "twitch"}}},
		options.FindOne().SetProjection(bson.M{"accounts": 1}),
	).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return Streamer{}, nil
	}
	if err != nil {
		return Streamer{}, err
	}
	return StreamerFromUser(raw, channelID), nil
}

func (s *MongoStore) ListSyncChannelIDs(ctx context.Context) ([]string, error) {
	cursor, err := s.users.Find(ctx,
		bson.M{"accounts": bson.M{"$elemMatch": bson.M{
			"type":            "twitch",
			"actived":         true,
			"has_permissions": true,
		}}},
		options.Find().SetProjection(bson.M{"accounts": 1}),
	)
	if err != nil {
		return nil, err
	}
	defer cursor.Close(context.Background())
	users := make([]bson.M, 0)
	for cursor.Next(ctx) {
		var raw bson.M
		if err := cursor.Decode(&raw); err != nil {
			return nil, err
		}
		users = append(users, raw)
	}
	if err := cursor.Err(); err != nil {
		return nil, err
	}
	return ChannelIDsFromUsers(users), nil
}

func (s *MongoStore) FindReverseActivesIncoming(ctx context.Context, channelID string, followerIDs []string) ([]string, error) {
	if len(followerIDs) == 0 {
		return nil, nil
	}
	return s.findStrings(ctx,
		bson.M{
			"platform":    "twitch",
			"status":      "active",
			"follower_id": channelID,
			"followed_id": bson.M{"$in": followerIDs},
		},
		"followed_id",
	)
}

func (s *MongoStore) FindReverseActivesOutgoing(ctx context.Context, channelID string, followedIDs []string) ([]string, error) {
	if len(followedIDs) == 0 {
		return nil, nil
	}
	return s.findStrings(ctx,
		bson.M{
			"platform":    "twitch",
			"status":      "active",
			"follower_id": bson.M{"$in": followedIDs},
			"followed_id": channelID,
		},
		"follower_id",
	)
}

func (s *MongoStore) BulkWrite(ctx context.Context, ops []UpdateOp) error {
	if len(ops) == 0 {
		return nil
	}
	models := make([]mongo.WriteModel, len(ops))
	for i, op := range ops {
		models[i] = mongo.NewUpdateOneModel().
			SetFilter(op.Filter).
			SetUpdate(op.Update).
			SetUpsert(op.Upsert)
	}
	_, err := s.ledger.BulkWrite(ctx, models, options.BulkWrite().SetOrdered(false))
	return err
}

func (s *MongoStore) UpdateMany(ctx context.Context, filter, update bson.M) error {
	_, err := s.ledger.UpdateMany(ctx, filter, update)
	return err
}

func (s *MongoStore) FindActiveIncomingRows(ctx context.Context, channelID string) ([]LedgerRow, error) {
	return s.findRows(ctx,
		bson.M{"platform": "twitch", "followed_id": channelID, "status": "active"},
		bson.M{"_id": 1, "follower_id": 1, "mutual": 1},
		"follower_id",
	)
}

func (s *MongoStore) FindActiveOutgoingRows(ctx context.Context, channelID string) ([]LedgerRow, error) {
	return s.findRows(ctx,
		bson.M{"platform": "twitch", "follower_id": channelID, "status": "active"},
		bson.M{"_id": 1, "followed_id": 1, "mutual": 1},
		"followed_id",
	)
}

func (s *MongoStore) FindActiveOutgoingFollowedIDs(ctx context.Context, channelID string) ([]string, error) {
	return s.findStrings(ctx,
		bson.M{"platform": "twitch", "status": "active", "follower_id": channelID},
		"followed_id",
	)
}

func (s *MongoStore) FindActiveIncomingFollowerIDs(ctx context.Context, channelID string) ([]string, error) {
	return s.findStrings(ctx,
		bson.M{"platform": "twitch", "status": "active", "followed_id": channelID},
		"follower_id",
	)
}

func (s *MongoStore) findStrings(ctx context.Context, filter bson.M, field string) ([]string, error) {
	cursor, err := s.ledger.Find(ctx, filter, options.Find().SetProjection(bson.M{field: 1}))
	if err != nil {
		return nil, err
	}
	defer cursor.Close(context.Background())
	out := make([]string, 0)
	for cursor.Next(ctx) {
		var raw bson.M
		if err := cursor.Decode(&raw); err != nil {
			return nil, err
		}
		out = append(out, doc.String(raw, field))
	}
	if err := cursor.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *MongoStore) findRows(ctx context.Context, filter, projection bson.M, otherField string) ([]LedgerRow, error) {
	cursor, err := s.ledger.Find(ctx, filter, options.Find().SetProjection(projection))
	if err != nil {
		return nil, err
	}
	defer cursor.Close(context.Background())
	out := make([]LedgerRow, 0)
	for cursor.Next(ctx) {
		var raw bson.M
		if err := cursor.Decode(&raw); err != nil {
			return nil, err
		}
		row := LedgerRow{
			ID:     doc.Get(raw, "_id"),
			Mutual: doc.Bool(raw, "mutual"),
		}
		if otherField == "follower_id" {
			row.FollowerID = doc.String(raw, "follower_id")
		} else {
			row.FollowedID = doc.String(raw, otherField)
		}
		out = append(out, row)
	}
	if err := cursor.Err(); err != nil {
		return nil, err
	}
	return out, nil
}
