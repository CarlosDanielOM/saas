package interactions

import (
	"context"
	"errors"

	"dimacron/internal/doc"
	"dimacron/internal/platform"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

const (
	overlayInteractionsCollection = "overlay_interactions"
	mongoCallerName               = "overlay-interactions"
)

// errDuplicateKey marks a MongoDB duplicate-key insert outcome (code 11000),
// which the compare-and-swap retry loops treat as a concurrent create.
var errDuplicateKey = errors.New("interactions: duplicate key")

type storedRow struct {
	ID       string
	Revision int
	State    bson.M
}

// documentStore is the persistence boundary over overlay_interactions. Tests
// inject an in-memory implementation; production uses mongoStore.
type documentStore interface {
	Load(ctx context.Context, id string) (*storedRow, error)
	LoadRevision(ctx context.Context, id string) (*int, error)
	Create(ctx context.Context, id string, revision int, state bson.M) error
	Update(ctx context.Context, id string, expectedRevision, revision int, state bson.M) (bool, error)
	FindMany(ctx context.Context, ids []string) ([]storedRow, error)
}

type mongoStore struct {
	env *platform.Env
}

var _ documentStore = (*mongoStore)(nil)

func newMongoStore(env *platform.Env) *mongoStore {
	return &mongoStore{env: env}
}

func (s *mongoStore) collection(ctx context.Context) (*mongo.Collection, error) {
	if s == nil || s.env == nil || s.env.Mongo == nil {
		return nil, errors.New("interactions: MongoDB adapter is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	db, err := s.env.Mongo.Database(ctx, mongoCallerName)
	if err != nil {
		return nil, err
	}
	if db == nil {
		return nil, errors.New("interactions: MongoDB database is unavailable")
	}
	return db.Collection(overlayInteractionsCollection), nil
}

func (s *mongoStore) Load(ctx context.Context, id string) (*storedRow, error) {
	coll, err := s.collection(ctx)
	if err != nil {
		return nil, err
	}
	var raw bson.M
	err = coll.FindOne(ctx, bson.M{"_id": id}).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	row := &storedRow{
		ID:       id,
		Revision: int(doc.Int(raw, "revision")),
		State:    doc.Map(raw, "state"),
	}
	return row, nil
}

func (s *mongoStore) LoadRevision(ctx context.Context, id string) (*int, error) {
	coll, err := s.collection(ctx)
	if err != nil {
		return nil, err
	}
	var raw bson.M
	err = coll.FindOne(ctx, bson.M{"_id": id}).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	revision := int(doc.Int(raw, "revision"))
	return &revision, nil
}

func (s *mongoStore) Create(ctx context.Context, id string, revision int, state bson.M) error {
	coll, err := s.collection(ctx)
	if err != nil {
		return err
	}
	_, err = coll.InsertOne(ctx, bson.M{
		"_id":      id,
		"revision": revision,
		"state":    state,
	})
	if err != nil {
		if mongo.IsDuplicateKeyError(err) {
			return errDuplicateKey
		}
		return err
	}
	return nil
}

func (s *mongoStore) Update(ctx context.Context, id string, expectedRevision, revision int, state bson.M) (bool, error) {
	coll, err := s.collection(ctx)
	if err != nil {
		return false, err
	}
	result, err := coll.UpdateOne(
		ctx,
		bson.M{"_id": id, "revision": expectedRevision},
		bson.M{"$set": bson.M{"state": state, "revision": revision}},
	)
	if err != nil {
		return false, err
	}
	return result.ModifiedCount > 0, nil
}

func (s *mongoStore) FindMany(ctx context.Context, ids []string) ([]storedRow, error) {
	coll, err := s.collection(ctx)
	if err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return []storedRow{}, nil
	}
	cursor, err := coll.Find(ctx, bson.M{"_id": bson.M{"$in": ids}})
	if err != nil {
		return nil, err
	}
	defer cursor.Close(context.Background())
	rows := make([]storedRow, 0, len(ids))
	for cursor.Next(ctx) {
		var raw bson.M
		if err := cursor.Decode(&raw); err != nil {
			return nil, err
		}
		rows = append(rows, storedRow{
			ID:       doc.String(raw, "_id"),
			Revision: int(doc.Int(raw, "revision")),
			State:    doc.Map(raw, "state"),
		})
	}
	if err := cursor.Err(); err != nil {
		return nil, err
	}
	return rows, nil
}
