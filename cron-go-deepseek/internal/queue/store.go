package queue

import (
	"context"
	"errors"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/writeconcern"
)

type store interface {
	Init(ctx context.Context) error
	FindOne(ctx context.Context, filter bson.M) (bson.M, bool, error)
	FindByID(ctx context.Context, id any) (bson.M, bool, error)
	Exists(ctx context.Context, filter bson.M) (bool, error)
	Insert(ctx context.Context, document bson.M) error
	UpdateOne(ctx context.Context, filter bson.M, update bson.M) (matched int64, modified int64, err error)
	FindOneAndUpdate(ctx context.Context, filter bson.M, update bson.M, sort bson.D) (bson.M, bool, error)
}

func queueWriteConcern() *writeconcern.WriteConcern {
	journaled := true
	return &writeconcern.WriteConcern{W: 1, Journal: &journaled}
}

type mongoStore struct {
	coll *mongo.Collection
}

func newMongoStore(db *mongo.Database) *mongoStore {
	coll := db.Collection(CollectionName, options.Collection().SetWriteConcern(queueWriteConcern()))
	return &mongoStore{coll: coll}
}

func (s *mongoStore) Init(ctx context.Context) error {
	if s == nil || s.coll == nil {
		return errors.New("queue: Mongo collection is required")
	}
	_, err := s.coll.Indexes().CreateMany(ctx, schemaIndexModels())
	return err
}

func (s *mongoStore) FindOne(ctx context.Context, filter bson.M) (bson.M, bool, error) {
	if s == nil || s.coll == nil {
		return nil, false, errors.New("queue: Mongo collection is required")
	}
	var document bson.M
	err := s.coll.FindOne(ctx, filter).Decode(&document)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return document, true, nil
}

func (s *mongoStore) FindByID(ctx context.Context, id any) (bson.M, bool, error) {
	return s.FindOne(ctx, bson.M{"_id": id})
}

func (s *mongoStore) Exists(ctx context.Context, filter bson.M) (bool, error) {
	if s == nil || s.coll == nil {
		return false, errors.New("queue: Mongo collection is required")
	}
	count, err := s.coll.CountDocuments(ctx, filter, options.Count().SetLimit(1))
	if err != nil {
		return false, err
	}
	return count > 0, nil
}

func (s *mongoStore) Insert(ctx context.Context, document bson.M) error {
	if s == nil || s.coll == nil {
		return errors.New("queue: Mongo collection is required")
	}
	_, err := s.coll.InsertOne(ctx, document)
	return err
}

func (s *mongoStore) UpdateOne(ctx context.Context, filter bson.M, update bson.M) (int64, int64, error) {
	if s == nil || s.coll == nil {
		return 0, 0, errors.New("queue: Mongo collection is required")
	}
	result, err := s.coll.UpdateOne(ctx, filter, update)
	if err != nil {
		return 0, 0, err
	}
	return result.MatchedCount, result.ModifiedCount, nil
}

func (s *mongoStore) FindOneAndUpdate(ctx context.Context, filter bson.M, update bson.M, sort bson.D) (bson.M, bool, error) {
	if s == nil || s.coll == nil {
		return nil, false, errors.New("queue: Mongo collection is required")
	}
	builder := options.FindOneAndUpdate().SetReturnDocument(options.After)
	if sort != nil {
		builder.SetSort(sort)
	}
	var document bson.M
	err := s.coll.FindOneAndUpdate(ctx, filter, update, builder).Decode(&document)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return document, true, nil
}

func isDuplicateKeyError(err error) bool {
	if err == nil {
		return false
	}
	if mongo.IsDuplicateKeyError(err) {
		return true
	}
	var coder interface{ Code() int }
	return errors.As(err, &coder) && coder.Code() == 11000
}
