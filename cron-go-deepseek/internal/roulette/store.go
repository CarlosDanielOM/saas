package roulette

import (
	"context"
	"errors"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"dimacron/internal/doc"
	"dimacron/internal/platform"
)

const collectionName = "roulette_channels"

// ErrDuplicateChannel is returned when the default channel insert loses a
// concurrent first-write race; load() re-reads the winning document.
var ErrDuplicateChannel = errors.New("roulette: duplicate channel document")

// ChannelRecord is one decoded roulette_channels row. State and Actions keep
// their raw BSON containers so untouched fields round-trip unchanged.
type ChannelRecord struct {
	ID          string
	Revision    int64
	State       bson.M
	DueAt       any
	HasDueAt    bool
	Actions     bson.A
	ActionDueAt any
	Raw         bson.M
}

// Store is the persistence boundary used by the roulette action and completion
// logic. Tests inject an in-memory implementation; production uses MongoStore.
type Store interface {
	FindDueChannelIDs(ctx context.Context, nowMs int64, limit int) ([]string, error)
	DueChannelExists(ctx context.Context, nowMs int64) (bool, error)
	FindChannel(ctx context.Context, channelID string) (*ChannelRecord, error)
	InsertChannel(ctx context.Context, channelID string, document bson.M) error
	UpdateSettled(ctx context.Context, channelID string, revision int64, state bson.M, dueAt any) (bool, error)

	FindDueActionChannelIDs(ctx context.Context, nowMs int64, limit int) ([]string, error)
	UpdateClaimed(ctx context.Context, channelID string, revision int64, actions bson.A, actionDueAt any) (bool, error)
	FinishAction(ctx context.Context, channelID, drawID, status string, finishedAtMs int64) error
}

// MongoStore is the thin adapter over roulette_channels.
type MongoStore struct {
	coll *mongo.Collection
}

var _ Store = (*MongoStore)(nil)

// NewMongoStore wraps the roulette_channels collection in db.
func NewMongoStore(db *mongo.Database) *MongoStore {
	return &MongoStore{coll: db.Collection(collectionName)}
}

// OpenMongoStore lazily opens a caller-labelled database and ensures the two
// baseline indexes ({dueAt:1} and {actionDueAt:1}).
func OpenMongoStore(ctx context.Context, env *platform.Env, caller string) (*MongoStore, error) {
	if env == nil || env.Mongo == nil {
		return nil, errors.New("roulette: MongoDB adapter is not configured")
	}
	db, err := env.Mongo.Database(ctx, caller)
	if err != nil {
		return nil, err
	}
	if db == nil {
		return nil, errors.New("roulette: MongoDB database is unavailable")
	}
	store := NewMongoStore(db)
	if err := store.EnsureIndexes(ctx); err != nil {
		return nil, err
	}
	return store, nil
}

const (
	dueAtIndexName       = "dueAt_1"
	actionDueAtIndexName = "actionDueAt_1"
)

// channelIndexModels returns the exact Mongoose indexes on roulette_channels.
// Names are explicit so startup reconciliation always detects a key-spec
// conflict with a same-named index instead of relying on name generation.
func channelIndexModels() []mongo.IndexModel {
	return []mongo.IndexModel{
		{
			Keys:    bson.D{{Key: "dueAt", Value: 1}},
			Options: options.Index().SetName(dueAtIndexName),
		},
		{
			Keys:    bson.D{{Key: "actionDueAt", Value: 1}},
			Options: options.Index().SetName(actionDueAtIndexName),
		},
	}
}

// EnsureIndexes creates the exact Mongoose indexes on roulette_channels.
func (s *MongoStore) EnsureIndexes(ctx context.Context) error {
	_, err := s.coll.Indexes().CreateMany(ctx, channelIndexModels())
	return err
}

func recordFromDocument(raw bson.M) *ChannelRecord {
	if raw == nil {
		return nil
	}
	dueAt, hasDueAt := raw["dueAt"]
	actions := doc.Array(raw, "actions")
	if actions == nil {
		actions = bson.A{}
	}
	var actionDueAt any
	if value, ok := raw["actionDueAt"]; ok {
		actionDueAt = value
	}
	return &ChannelRecord{
		ID:          doc.String(raw, "_id"),
		Revision:    doc.Int(raw, "revision"),
		State:       doc.Map(raw, "state"),
		DueAt:       dueAt,
		HasDueAt:    hasDueAt,
		Actions:     actions,
		ActionDueAt: actionDueAt,
		Raw:         raw,
	}
}

func collectChannelIDs(ctx context.Context, cursor *mongo.Cursor, err error) ([]string, error) {
	if err != nil {
		return nil, err
	}
	defer cursor.Close(context.Background())
	ids := make([]string, 0)
	for cursor.Next(ctx) {
		var row bson.M
		if err := cursor.Decode(&row); err != nil {
			return nil, err
		}
		ids = append(ids, doc.String(row, "_id"))
	}
	if err := cursor.Err(); err != nil {
		return nil, err
	}
	return ids, nil
}

func dueFilter(nowMs int64) bson.M {
	return bson.M{"dueAt": bson.M{"$ne": nil, "$lte": nowMs}}
}

func actionDueFilter(nowMs int64) bson.M {
	return bson.M{"actionDueAt": bson.M{"$ne": nil, "$lte": nowMs}}
}

func (s *MongoStore) FindDueChannelIDs(ctx context.Context, nowMs int64, limit int) ([]string, error) {
	opts := options.Find().SetProjection(bson.M{"_id": 1})
	if limit > 0 {
		opts.SetLimit(int64(limit))
	}
	cursor, err := s.coll.Find(ctx, dueFilter(nowMs), opts)
	return collectChannelIDs(ctx, cursor, err)
}

func (s *MongoStore) DueChannelExists(ctx context.Context, nowMs int64) (bool, error) {
	err := s.coll.FindOne(ctx, dueFilter(nowMs), options.FindOne().SetProjection(bson.M{"_id": 1})).Err()
	if errors.Is(err, mongo.ErrNoDocuments) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func (s *MongoStore) FindChannel(ctx context.Context, channelID string) (*ChannelRecord, error) {
	var raw bson.M
	err := s.coll.FindOne(ctx, bson.M{"_id": channelID}).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return recordFromDocument(raw), nil
}

func (s *MongoStore) InsertChannel(ctx context.Context, channelID string, document bson.M) error {
	if document == nil {
		document = DefaultChannelDocument(channelID)
	}
	_, err := s.coll.InsertOne(ctx, document)
	if err != nil && mongo.IsDuplicateKeyError(err) {
		return ErrDuplicateChannel
	}
	return err
}

func (s *MongoStore) UpdateSettled(ctx context.Context, channelID string, revision int64, state bson.M, dueAt any) (bool, error) {
	result, err := s.coll.UpdateOne(ctx,
		bson.M{"_id": channelID, "revision": revision},
		bson.M{
			"$set": bson.M{"state": state, "dueAt": dueAt},
			"$inc": bson.M{"revision": 1},
		})
	if err != nil {
		return false, err
	}
	return result.ModifiedCount > 0, nil
}

func (s *MongoStore) FindDueActionChannelIDs(ctx context.Context, nowMs int64, limit int) ([]string, error) {
	opts := options.Find().
		SetProjection(bson.M{"_id": 1}).
		SetSort(bson.D{{Key: "actionDueAt", Value: 1}})
	if limit > 0 {
		opts.SetLimit(int64(limit))
	}
	cursor, err := s.coll.Find(ctx, actionDueFilter(nowMs), opts)
	return collectChannelIDs(ctx, cursor, err)
}

func (s *MongoStore) UpdateClaimed(ctx context.Context, channelID string, revision int64, actions bson.A, actionDueAt any) (bool, error) {
	result, err := s.coll.UpdateOne(ctx,
		bson.M{"_id": channelID, "revision": revision},
		bson.M{
			"$set": bson.M{"actions": actions, "actionDueAt": actionDueAt},
			"$inc": bson.M{"revision": 1},
		})
	if err != nil {
		return false, err
	}
	return result.ModifiedCount > 0, nil
}

func (s *MongoStore) FinishAction(ctx context.Context, channelID, drawID, status string, finishedAtMs int64) error {
	_, err := s.coll.UpdateOne(ctx,
		bson.M{
			"_id":     channelID,
			"actions": bson.M{"$elemMatch": bson.M{"drawId": drawID, "status": "running"}},
		},
		bson.M{
			"$set": bson.M{
				"actions.$.status":     status,
				"actions.$.finishedAt": jsNumberBSON(float64(finishedAtMs)),
			},
			"$inc": bson.M{"revision": 1},
		})
	return err
}
