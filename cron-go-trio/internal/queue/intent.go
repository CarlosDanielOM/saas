package queue

import (
	"context"
	"errors"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/writeconcern"
)

// IntentCollection is the Mongo collection of the mongoose model
// "cron_job_intent". It has no TTL: accepted automatic jobs and ambiguous
// outcomes are permanent evidence.
const IntentCollection = "cron_job_intents"

// Status is a durable intent state.
type Status string

const (
	StatusQueued         Status = "queued"
	StatusProcessing     Status = "processing"
	StatusCompleted      Status = "completed"
	StatusDead           Status = "dead"
	StatusUncertain      Status = "uncertain"
	StatusLegacyAccepted Status = "legacy_accepted"
)

// Terminal reports whether no worker may run the intent again.
func (s Status) Terminal() bool {
	return s == StatusCompleted || s == StatusDead || s == StatusLegacyAccepted
}

// Intent is one cron_job_intents document (ICronJobIntent).
type Intent struct {
	ID            bson.ObjectID `bson:"_id,omitempty"`
	JobID         string        `bson:"jobID"`
	QueueKey      string        `bson:"queueKey"`
	Payload       Job           `bson:"payload"`
	Status        Status        `bson:"status"`
	AutomaticKey  string        `bson:"automaticKey,omitempty"`
	ActiveKey     string        `bson:"activeKey,omitempty"`
	DedupeUntil   time.Time     `bson:"dedupeUntil"`
	DueAt         time.Time     `bson:"dueAt"`
	NextPublishAt time.Time     `bson:"nextPublishAt"`
	Owner         string        `bson:"owner,omitempty"`
	Token         string        `bson:"token,omitempty"`
	LeaseUntil    time.Time     `bson:"leaseUntil,omitempty"`
	Reason        string        `bson:"reason,omitempty"`
	CreatedAt     time.Time     `bson:"createdAt"`
	UpdatedAt     time.Time     `bson:"updatedAt"`
}

// ErrDuplicate is returned by IntentStore.Insert for a unique index clash
// (Mongo error 11000).
var ErrDuplicate = errors.New("queue: duplicate cron job intent")

// IntentStore is the Mongo access the durable queue needs. Filters and
// updates are Mongo query documents; FindOne returns nil when nothing
// matches. NewMongoIntentStore is the production implementation; tests use
// an in-memory store that evaluates the same documents.
type IntentStore interface {
	EnsureIndexes(ctx context.Context) error
	FindOne(ctx context.Context, filter bson.M) (*Intent, error)
	Exists(ctx context.Context, filter bson.M) (bool, error)
	Insert(ctx context.Context, intent *Intent) error
	UpdateOne(ctx context.Context, filter, update bson.M) (matched, modified int64, err error)
	// FindOneAndUpdate applies update to the first match in sort order and
	// returns the updated document, or nil.
	FindOneAndUpdate(ctx context.Context, filter, update bson.M, sort bson.D) (*Intent, error)
}

// IntentIndexes are the schema's indexes, with mongoose's default names.
func IntentIndexes() []mongo.IndexModel {
	return []mongo.IndexModel{
		{Keys: bson.D{{Key: "jobID", Value: 1}}, Options: options.Index().SetUnique(true)},
		{Keys: bson.D{{Key: "automaticKey", Value: 1}}, Options: options.Index().SetUnique(true).SetSparse(true)},
		{Keys: bson.D{{Key: "activeKey", Value: 1}}, Options: options.Index().SetUnique(true).SetSparse(true)},
		{Keys: bson.D{{Key: "queueKey", Value: 1}, {Key: "status", Value: 1}, {Key: "nextPublishAt", Value: 1}, {Key: "_id", Value: 1}}},
		{Keys: bson.D{{Key: "queueKey", Value: 1}, {Key: "status", Value: 1}, {Key: "leaseUntil", Value: 1}, {Key: "_id", Value: 1}}},
	}
}

type mongoIntents struct {
	collection *mongo.Collection
}

// NewMongoIntentStore uses cron_job_intents in database with journaled
// w:1 writes, as the TypeScript WRITE option did.
func NewMongoIntentStore(database *mongo.Database) IntentStore {
	journal := true
	concern := &writeconcern.WriteConcern{W: 1, Journal: &journal}
	return &mongoIntents{collection: database.Collection(IntentCollection, options.Collection().SetWriteConcern(concern))}
}

func (m *mongoIntents) EnsureIndexes(ctx context.Context) error {
	_, err := m.collection.Indexes().CreateMany(ctx, IntentIndexes())
	return err
}

func (m *mongoIntents) FindOne(ctx context.Context, filter bson.M) (*Intent, error) {
	var intent Intent
	err := m.collection.FindOne(ctx, filter).Decode(&intent)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &intent, nil
}

func (m *mongoIntents) Exists(ctx context.Context, filter bson.M) (bool, error) {
	err := m.collection.FindOne(ctx, filter, options.FindOne().SetProjection(bson.M{"_id": 1})).Err()
	if errors.Is(err, mongo.ErrNoDocuments) {
		return false, nil
	}
	return err == nil, err
}

func (m *mongoIntents) Insert(ctx context.Context, intent *Intent) error {
	_, err := m.collection.InsertOne(ctx, intent)
	if mongo.IsDuplicateKeyError(err) {
		return ErrDuplicate
	}
	return err
}

func (m *mongoIntents) UpdateOne(ctx context.Context, filter, update bson.M) (int64, int64, error) {
	result, err := m.collection.UpdateOne(ctx, filter, update)
	if err != nil {
		return 0, 0, err
	}
	return result.MatchedCount, result.ModifiedCount, nil
}

func (m *mongoIntents) FindOneAndUpdate(ctx context.Context, filter, update bson.M, sort bson.D) (*Intent, error) {
	opts := options.FindOneAndUpdate().SetReturnDocument(options.After)
	if len(sort) > 0 {
		opts.SetSort(sort)
	}
	var intent Intent
	err := m.collection.FindOneAndUpdate(ctx, filter, update, opts).Decode(&intent)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &intent, nil
}
