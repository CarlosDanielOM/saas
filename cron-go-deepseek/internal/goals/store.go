package goals

import (
	"context"
	"errors"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/writeconcern"

	"dimacron/internal/doc"
)

// Collection names preserve the baseline Mongoose models and explicit
// collection options.
const (
	ChannelGoalsCollection             = "channel_goals"
	GoalContributionsCollection        = "goal_contributions"
	GoalCustomReceiptsCollection       = "goal_custom_receipts"
	OverlayInteractionsCollection      = "overlay_interactions"
	UsersCollection                    = "users"
	FollowRelationshipLedgerCollection = "follow_relationship_ledgers"
	StreamSubscriptionLedgerCollection = "stream_subscription_ledgers"
	EventsubCollection                 = "eventsubs"
)

// ErrDuplicateKey marks a MongoDB duplicate-key (11000) outcome.
var ErrDuplicateKey = errors.New("goals: duplicate key")

// LiveStateDocument is one overlay_interactions document (Twitch goal state).
type LiveStateDocument struct {
	ID       string
	Revision int64
	State    *StoredTwitchGoals
}

// Store is the persistence boundary over the goals collections. Production
// uses the duplicate-key-aware MongoDB store; tests inject an in-memory fake.
type Store interface {
	FindUserPlan(ctx context.Context, channelID string) (plan string, found bool, err error)
	FindGoalSet(ctx context.Context, channelID string) (*GoalSet, error)
	FindGoalProgress(ctx context.Context, channelID string) (*GoalProgress, error)
	CreateGoalSet(ctx context.Context, document bson.M) error
	UpdateGoalSet(ctx context.Context, filter, update bson.M) (bool, error)
	ForEachGoalChannel(ctx context.Context, visit func(channelID string) error) error
	CountActiveFollows(ctx context.Context, channelID string) (int64, error)
	CountActiveSubscriptions(ctx context.Context, channelID string) (int64, error)
	SumContributions(ctx context.Context, match bson.M) (float64, error)
	UpsertContribution(ctx context.Context, id string, contribution Contribution) error
	FindContribution(ctx context.Context, id string) (*Contribution, error)
	DeleteContributions(ctx context.Context, channelID, goalID string) error
	FindCustomReceipt(ctx context.Context, id string) (*CustomReceipt, error)
	UpsertCustomReceipt(ctx context.Context, id, fingerprint string, receipt CustomReceipt) (*CustomReceipt, error)
	FindCanonicalBitsCreatedAt(ctx context.Context, channelID string) (createdAt string, found bool, err error)
	ReadTwitchState(ctx context.Context, id string) (*LiveStateDocument, error)
	CreateTwitchState(ctx context.Context, id string, revision int64, state StoredTwitchGoals) error
	UpdateTwitchState(ctx context.Context, id string, revision int64, state StoredTwitchGoals, nextRevision int64) (bool, error)
}

type mongoStore struct {
	db *mongo.Database
}

func newMongoStore(db *mongo.Database) *mongoStore {
	return &mongoStore{db: db}
}

func durableGoalCollection(db *mongo.Database, name string) *mongo.Collection {
	journal := true
	return db.Collection(name, options.Collection().SetWriteConcern(&writeconcern.WriteConcern{
		W: 1, Journal: &journal,
	}))
}

func (s *mongoStore) goalSetCollection() *mongo.Collection {
	return durableGoalCollection(s.db, ChannelGoalsCollection)
}

func (s *mongoStore) contributionCollection() *mongo.Collection {
	return durableGoalCollection(s.db, GoalContributionsCollection)
}

func (s *mongoStore) customReceiptCollection() *mongo.Collection {
	return durableGoalCollection(s.db, GoalCustomReceiptsCollection)
}

func (s *mongoStore) FindUserPlan(ctx context.Context, channelID string) (string, bool, error) {
	filter := bson.M{"accounts": bson.M{"$elemMatch": bson.M{"type": "twitch", "id": channelID}}}
	var raw bson.M
	err := s.db.Collection(UsersCollection).FindOne(ctx, filter,
		options.FindOne().SetProjection(bson.D{{Key: "plan_tier", Value: 1}})).Decode(&raw)
	if err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return "", false, nil
		}
		return "", false, err
	}
	plan := doc.String(raw, "plan_tier")
	return plan, true, nil
}

func (s *mongoStore) FindGoalSet(ctx context.Context, channelID string) (*GoalSet, error) {
	var raw bson.M
	err := s.goalSetCollection().FindOne(ctx, bson.M{"_id": channelID}).Decode(&raw)
	if err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil, nil
		}
		return nil, err
	}
	return decodeGoalSetDocument(raw), nil
}

func (s *mongoStore) FindGoalProgress(ctx context.Context, channelID string) (*GoalProgress, error) {
	projection := bson.D{
		{Key: "monthlyCursors", Value: 1},
		{Key: "outcomes", Value: 1},
		{Key: "twitchActions", Value: 1},
	}
	var raw bson.M
	err := s.goalSetCollection().FindOne(ctx, bson.M{"_id": channelID},
		options.FindOne().SetProjection(projection)).Decode(&raw)
	if err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil, nil
		}
		return nil, err
	}
	return decodeGoalProgress(raw), nil
}

func (s *mongoStore) CreateGoalSet(ctx context.Context, document bson.M) error {
	_, err := s.goalSetCollection().InsertOne(ctx, document)
	if err != nil {
		if mongo.IsDuplicateKeyError(err) {
			return ErrDuplicateKey
		}
		return err
	}
	return nil
}

func (s *mongoStore) UpdateGoalSet(ctx context.Context, filter, update bson.M) (bool, error) {
	result, err := s.goalSetCollection().UpdateOne(ctx, filter, update)
	if err != nil {
		return false, err
	}
	return result.ModifiedCount > 0, nil
}

func goalChannelID(raw bson.M) string {
	if id, ok := raw["_id"].(string); ok {
		return id
	}
	if oid, ok := raw["_id"].(bson.ObjectID); ok {
		return oid.Hex()
	}
	return doc.String(raw, "_id")
}

func closeGoalCursor(cursor *mongo.Cursor) {
	if cursor == nil {
		return
	}
	closeCtx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = cursor.Close(closeCtx)
}

func (s *mongoStore) ForEachGoalChannel(ctx context.Context, visit func(channelID string) error) error {
	filter := bson.M{"$or": bson.A{
		bson.M{"goals.0": bson.M{"$exists": true}},
		bson.M{"twitchActions.0": bson.M{"$exists": true}},
	}}
	cursor, err := s.goalSetCollection().Find(ctx, filter,
		options.Find().SetProjection(bson.D{{Key: "_id", Value: 1}}))
	if err != nil {
		return err
	}
	defer closeGoalCursor(cursor)
	for cursor.Next(ctx) {
		var raw bson.M
		if err := cursor.Decode(&raw); err != nil {
			return err
		}
		id := goalChannelID(raw)
		if err := visit(id); err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	if err := cursor.Err(); err != nil {
		return err
	}
	return nil
}

func (s *mongoStore) CountActiveFollows(ctx context.Context, channelID string) (int64, error) {
	filter := bson.M{"platform": "twitch", "followed_id": channelID, "status": "active"}
	return s.db.Collection(FollowRelationshipLedgerCollection).CountDocuments(ctx, filter)
}

func (s *mongoStore) CountActiveSubscriptions(ctx context.Context, channelID string) (int64, error) {
	filter := bson.M{"platform": "twitch", "streamer_id": channelID, "status": "active"}
	return s.db.Collection(StreamSubscriptionLedgerCollection).CountDocuments(ctx, filter)
}

func (s *mongoStore) SumContributions(ctx context.Context, match bson.M) (float64, error) {
	pipeline := bson.A{
		bson.M{"$match": match},
		bson.M{"$group": bson.M{"_id": nil, "total": bson.M{"$sum": "$amount"}}},
	}
	cursor, err := s.contributionCollection().Aggregate(ctx, pipeline)
	if err != nil {
		return 0, err
	}
	defer closeGoalCursor(cursor)
	if cursor.Next(ctx) {
		var raw bson.M
		if err := cursor.Decode(&raw); err != nil {
			return 0, err
		}
		return doc.Float(raw, "total"), nil
	}
	if err := cursor.Err(); err != nil {
		return 0, err
	}
	return 0, nil
}

func (s *mongoStore) UpsertContribution(ctx context.Context, id string, contribution Contribution) error {
	update := bson.M{"$setOnInsert": encodeContribution(contribution)}
	_, err := s.contributionCollection().UpdateOne(ctx,
		bson.M{"_id": id}, update, options.UpdateOne().SetUpsert(true))
	if err != nil {
		if mongo.IsDuplicateKeyError(err) {
			return ErrDuplicateKey
		}
		return err
	}
	return nil
}

func (s *mongoStore) FindContribution(ctx context.Context, id string) (*Contribution, error) {
	var raw bson.M
	err := s.contributionCollection().FindOne(ctx, bson.M{"_id": id}).Decode(&raw)
	if err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil, nil
		}
		return nil, err
	}
	return decodeContribution(raw), nil
}

func (s *mongoStore) DeleteContributions(ctx context.Context, channelID, goalID string) error {
	_, err := s.contributionCollection().DeleteMany(ctx,
		bson.M{"channel": channelID, "goal": goalID})
	return err
}

func (s *mongoStore) FindCustomReceipt(ctx context.Context, id string) (*CustomReceipt, error) {
	var raw bson.M
	err := s.customReceiptCollection().FindOne(ctx, bson.M{"_id": id}).Decode(&raw)
	if err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil, nil
		}
		return nil, err
	}
	return decodeCustomReceipt(raw), nil
}

func (s *mongoStore) UpsertCustomReceipt(ctx context.Context, id, fingerprint string, receipt CustomReceipt) (*CustomReceipt, error) {
	filter := bson.M{"_id": id, "fingerprint": fingerprint}
	update := bson.M{"$setOnInsert": encodeCustomReceipt(receipt)}
	var raw bson.M
	err := s.customReceiptCollection().FindOneAndUpdate(ctx, filter, update,
		options.FindOneAndUpdate().SetUpsert(true).SetReturnDocument(options.After)).Decode(&raw)
	if err != nil {
		if mongo.IsDuplicateKeyError(err) {
			return nil, ErrDuplicateKey
		}
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil, nil
		}
		return nil, err
	}
	return decodeCustomReceipt(raw), nil
}

func (s *mongoStore) FindCanonicalBitsCreatedAt(ctx context.Context, channelID string) (string, bool, error) {
	filter := bson.M{"channelID": channelID, "type": "channel.bits.use", "enabled": true}
	var raw bson.M
	err := s.db.Collection(EventsubCollection).FindOne(ctx, filter,
		options.FindOne().
			SetSort(bson.D{{Key: "created_at", Value: 1}}).
			SetProjection(bson.D{{Key: "created_at", Value: 1}})).Decode(&raw)
	if err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return "", false, nil
		}
		return "", false, err
	}
	if value, ok := raw["created_at"].(string); ok {
		return value, true, nil
	}
	if value, ok := raw["created_at"].(time.Time); ok {
		return value.UTC().Format(time.RFC3339Nano), true, nil
	}
	if value, ok := raw["created_at"].(bson.DateTime); ok {
		return value.Time().UTC().Format(time.RFC3339Nano), true, nil
	}
	return "", true, nil
}

func (s *mongoStore) ReadTwitchState(ctx context.Context, id string) (*LiveStateDocument, error) {
	var raw bson.M
	err := s.db.Collection(OverlayInteractionsCollection).FindOne(ctx, bson.M{"_id": id}).Decode(&raw)
	if err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil, nil
		}
		return nil, err
	}
	return &LiveStateDocument{
		ID:       id,
		Revision: rawInt64(raw, "revision"),
		State:    decodeStoredTwitchGoals(doc.Map(raw, "state")),
	}, nil
}

func (s *mongoStore) CreateTwitchState(ctx context.Context, id string, revision int64, state StoredTwitchGoals) error {
	_, err := s.db.Collection(OverlayInteractionsCollection).InsertOne(ctx, bson.M{
		"_id":      id,
		"revision": float64(revision),
		"state":    encodeStoredTwitchGoals(&state),
	})
	if err != nil {
		if mongo.IsDuplicateKeyError(err) {
			return ErrDuplicateKey
		}
		return err
	}
	return nil
}

func (s *mongoStore) UpdateTwitchState(ctx context.Context, id string, revision int64, state StoredTwitchGoals, nextRevision int64) (bool, error) {
	result, err := s.db.Collection(OverlayInteractionsCollection).UpdateOne(ctx,
		bson.M{"_id": id, "revision": float64(revision)},
		bson.M{"$set": bson.M{
			"state":    encodeStoredTwitchGoals(&state),
			"revision": float64(nextRevision),
		}})
	if err != nil {
		return false, err
	}
	return result.ModifiedCount > 0, nil
}
