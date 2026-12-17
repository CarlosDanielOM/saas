package widgets

import (
	"context"
	"errors"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"dimacron/internal/doc"
	"dimacron/internal/platform"
)

const (
	widgetCollectionName = "widget_channels"
	usersCollectionName  = "users"
)

// Receipt is one idempotency receipt on a widget channel document.
type Receipt struct {
	Key         string `bson:"key"`
	Fingerprint string `bson:"fingerprint"`
	At          int64  `bson:"at"`
}

// EventReceipt is one applied widget event deduplication receipt.
type EventReceipt struct {
	Key string `bson:"key"`
	At  int64  `bson:"at"`
}

// EncryptedOverlayToken is the AES-CTR encrypted overlay link token stored in
// the channel document.
type EncryptedOverlayToken struct {
	IV      string
	Content string
}

// OverlayTokenDocument is the projection read by overlay token management.
type OverlayTokenDocument struct {
	TokenHash    *string
	OverlayToken *EncryptedOverlayToken
}

// Stored is one decoded widget_channels document.
type Stored struct {
	ID            string
	Revision      int
	State         State
	TokenHash     *string
	OverlayToken  *EncryptedOverlayToken
	DueAt         *int64
	Receipts      []Receipt
	EventSettings *DbdEventSettings
	EventReceipts []EventReceipt
}

// widgetStore is the local persistence boundary used by the widget service.
// Tests inject an in-memory implementation; production uses MongoStore.
type widgetStore interface {
	Load(ctx context.Context, id string) (*Stored, error)
	ExistsPremium(ctx context.Context, channelID string) (bool, error)
	ListDue(ctx context.Context, nowMs int64, limit int) ([]string, error)
	DueExists(ctx context.Context, nowMs int64) (bool, error)
	SaveExecute(ctx context.Context, id string, expectedRevision int, state *State, dueAt *int64, receipts []Receipt, eventSettings *DbdEventSettings, setEventSettings bool) (bool, error)
	SaveState(ctx context.Context, id string, expectedRevision int, state *State, dueAt *int64) (bool, error)
	SavePoll(ctx context.Context, id, runID string, patch map[string]any) error
	UpdateDueAt(ctx context.Context, id string, expectedRevision int, dueAt int64) error
	LoadActiveEvent(ctx context.Context, id string) (*Stored, error)
	SaveEvent(ctx context.Context, id string, expectedRevision int, state *State, receipts []EventReceipt) (bool, error)
	ActiveEventSettings(ctx context.Context, id string) (*DbdEventSettings, error)
	FindOverlayToken(ctx context.Context, id string) (*OverlayTokenDocument, error)
	SaveOverlayToken(ctx context.Context, id string, expectedHash *string, tokenHash string, encrypted EncryptedOverlayToken, replace bool) (bool, error)
}

// MongoStore is the thin MongoDB adapter over widget_channels and users.
type MongoStore struct {
	env *platform.Env
}

var _ widgetStore = (*MongoStore)(nil)

// NewMongoStore returns a store backed by env's shared Mongo client.
func NewMongoStore(env *platform.Env) *MongoStore {
	return &MongoStore{env: env}
}

func (s *MongoStore) database(ctx context.Context, caller string) (*mongo.Database, error) {
	if s == nil || s.env == nil || s.env.Mongo == nil {
		return nil, errors.New("widgets: MongoDB adapter is not configured")
	}
	db, err := s.env.Mongo.Database(ctx, caller)
	if err != nil {
		return nil, err
	}
	if db == nil {
		return nil, errors.New("widgets: MongoDB database is unavailable")
	}
	return db, nil
}

func (s *MongoStore) channels(ctx context.Context, caller string) (*mongo.Collection, error) {
	db, err := s.database(ctx, caller)
	if err != nil {
		return nil, err
	}
	return db.Collection(widgetCollectionName), nil
}

func defaultChannelDocument(id string) bson.M {
	return bson.M{
		"_id":           id,
		"revision":      int32(0),
		"state":         Initial(),
		"tokenHash":     nil,
		"dueAt":         nil,
		"receipts":      bson.A{},
		"eventReceipts": bson.A{},
	}
}

func (s *MongoStore) Load(ctx context.Context, id string) (*Stored, error) {
	coll, err := s.channels(ctx, "widgets")
	if err != nil {
		return nil, err
	}
	var raw bson.M
	err = coll.FindOne(ctx, bson.M{"_id": id}).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		_, insertErr := coll.InsertOne(ctx, defaultChannelDocument(id))
		if insertErr != nil && !mongo.IsDuplicateKeyError(insertErr) {
			return nil, insertErr
		}
		err = coll.FindOne(ctx, bson.M{"_id": id}).Decode(&raw)
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil, errors.New("widgets: channel document unavailable")
		}
	}
	if err != nil {
		return nil, err
	}
	return decodeStoredDocument(raw), nil
}

func (s *MongoStore) ExistsPremium(ctx context.Context, channelID string) (bool, error) {
	db, err := s.database(ctx, "widget-entitlement")
	if err != nil {
		return false, err
	}
	filter := bson.M{
		"accounts":  bson.M{"$elemMatch": bson.M{"type": "twitch", "id": channelID}},
		"plan_tier": bson.M{"$in": []string{"premium", "pro"}},
	}
	err = db.Collection(usersCollectionName).FindOne(
		ctx,
		filter,
		options.FindOne().SetProjection(bson.M{"_id": 1}),
	).Err()
	if errors.Is(err, mongo.ErrNoDocuments) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func (s *MongoStore) ListDue(ctx context.Context, nowMs int64, limit int) ([]string, error) {
	coll, err := s.channels(ctx, "widget-completion")
	if err != nil {
		return nil, err
	}
	opts := options.Find().
		SetProjection(bson.M{"_id": 1}).
		SetSort(bson.D{{Key: "dueAt", Value: 1}})
	if limit > 0 {
		opts.SetLimit(int64(limit))
	}
	cursor, err := coll.Find(ctx, bson.M{"dueAt": bson.M{"$ne": nil, "$lte": nowMs}}, opts)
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
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return ids, nil
}

func (s *MongoStore) DueExists(ctx context.Context, nowMs int64) (bool, error) {
	coll, err := s.channels(ctx, "widget-completion")
	if err != nil {
		return false, err
	}
	err = coll.FindOne(
		ctx,
		bson.M{"dueAt": bson.M{"$ne": nil, "$lte": nowMs}},
		options.FindOne().SetProjection(bson.M{"_id": 1}),
	).Err()
	if errors.Is(err, mongo.ErrNoDocuments) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func (s *MongoStore) SaveExecute(ctx context.Context, id string, expectedRevision int, state *State, dueAt *int64, receipts []Receipt, eventSettings *DbdEventSettings, setEventSettings bool) (bool, error) {
	coll, err := s.channels(ctx, "widgets")
	if err != nil {
		return false, err
	}
	set := bson.M{
		"state":    state,
		"dueAt":    nullableInt64(dueAt),
		"receipts": receipts,
	}
	if setEventSettings {
		set["eventSettings"] = eventSettings
	}
	result, err := coll.UpdateOne(
		ctx,
		bson.M{"_id": id, "revision": expectedRevision},
		bson.M{"$set": set, "$inc": bson.M{"revision": 1}},
	)
	if err != nil {
		return false, err
	}
	return result.ModifiedCount > 0, nil
}

func (s *MongoStore) SaveState(ctx context.Context, id string, expectedRevision int, state *State, dueAt *int64) (bool, error) {
	coll, err := s.channels(ctx, "widgets")
	if err != nil {
		return false, err
	}
	result, err := coll.UpdateOne(
		ctx,
		bson.M{"_id": id, "revision": expectedRevision},
		bson.M{
			"$set": bson.M{"state": state, "dueAt": nullableInt64(dueAt)},
			"$inc": bson.M{"revision": 1},
		},
	)
	if err != nil {
		return false, err
	}
	return result.ModifiedCount > 0, nil
}

func savePollUpdate(patch map[string]any) bson.M {
	return bson.M{"$set": patch, "$inc": bson.M{"revision": 1}}
}

func (s *MongoStore) SavePoll(ctx context.Context, id, runID string, patch map[string]any) error {
	coll, err := s.channels(ctx, "widgets")
	if err != nil {
		return err
	}
	filter := bson.M{"_id": id, "state.run.id": runID, "state.phase": "poll-starting"}
	_, err = coll.UpdateOne(ctx, filter, savePollUpdate(patch))
	return err
}

func (s *MongoStore) UpdateDueAt(ctx context.Context, id string, expectedRevision int, dueAt int64) error {
	coll, err := s.channels(ctx, "widgets")
	if err != nil {
		return err
	}
	_, err = coll.UpdateOne(
		ctx,
		bson.M{"_id": id, "revision": expectedRevision},
		bson.M{"$set": bson.M{"dueAt": dueAt}},
	)
	return err
}

func (s *MongoStore) LoadActiveEvent(ctx context.Context, id string) (*Stored, error) {
	coll, err := s.channels(ctx, "widget-event-effects")
	if err != nil {
		return nil, err
	}
	filter := bson.M{
		"_id":                   id,
		"eventSettings.enabled": true,
		"eventSettings.active":  true,
	}
	var raw bson.M
	err = coll.FindOne(ctx, filter).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return decodeStoredDocument(raw), nil
}

func (s *MongoStore) SaveEvent(ctx context.Context, id string, expectedRevision int, state *State, receipts []EventReceipt) (bool, error) {
	coll, err := s.channels(ctx, "widget-event-effects")
	if err != nil {
		return false, err
	}
	filter := bson.M{
		"_id":                   id,
		"revision":              expectedRevision,
		"eventSettings.enabled": true,
		"eventSettings.active":  true,
	}
	result, err := coll.UpdateOne(
		ctx,
		filter,
		bson.M{
			"$set": bson.M{"state": state, "eventReceipts": receipts},
			"$inc": bson.M{"revision": 1},
		},
	)
	if err != nil {
		return false, err
	}
	return result.ModifiedCount > 0, nil
}

func (s *MongoStore) ActiveEventSettings(ctx context.Context, id string) (*DbdEventSettings, error) {
	coll, err := s.channels(ctx, "widget-event-targets")
	if err != nil {
		return nil, err
	}
	filter := bson.M{
		"_id":                   id,
		"eventSettings.enabled": true,
		"eventSettings.active":  true,
	}
	var raw bson.M
	err = coll.FindOne(ctx, filter, options.FindOne().SetProjection(bson.M{"eventSettings": 1})).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	value, ok := raw["eventSettings"]
	if !ok || value == nil {
		return nil, nil
	}
	return eventSettingsFromMap(doc.Map(value)), nil
}

func (s *MongoStore) FindOverlayToken(ctx context.Context, id string) (*OverlayTokenDocument, error) {
	coll, err := s.channels(ctx, "widgets")
	if err != nil {
		return nil, err
	}
	var raw bson.M
	err = coll.FindOne(
		ctx,
		bson.M{"_id": id},
		options.FindOne().SetProjection(bson.M{"tokenHash": 1, "overlayToken": 1}),
	).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return decodeOverlayToken(raw), nil
}

func (s *MongoStore) SaveOverlayToken(ctx context.Context, id string, expectedHash *string, tokenHash string, encrypted EncryptedOverlayToken, replace bool) (bool, error) {
	coll, err := s.channels(ctx, "widgets")
	if err != nil {
		return false, err
	}
	set := bson.M{
		"tokenHash": tokenHash,
		"overlayToken": bson.M{
			"iv":      encrypted.IV,
			"content": encrypted.Content,
		},
	}
	update := bson.M{"$set": set}
	if replace {
		update["$inc"] = bson.M{"revision": 1}
	}
	result, err := coll.UpdateOne(
		ctx,
		bson.M{"_id": id, "tokenHash": nullableString(expectedHash)},
		update,
	)
	if err != nil {
		return false, err
	}
	return result.MatchedCount == 1, nil
}
