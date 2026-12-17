// Package mongoindexes holds the exact Mongoose schema indexes required by the
// native Go cron workers. The catalog is worker/caller scoped so the shared
// Mongo adapter only builds indexes for collections the caller uses.
package mongoindexes

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// Index describes one Mongoose schema index with its exact options.
type Index struct {
	Keys                    bson.D
	Name                    string
	Unique                  bool
	Sparse                  bool
	ExpireAfterSeconds      *int32
	PartialFilterExpression bson.D
}

// Collection is one MongoDB collection and its required indexes.
type Collection struct {
	Name    string
	Indexes []Index
}

// Scope is the set of collections/indexes lazily ensured for one caller.
type Scope struct {
	Caller      string
	Collections []Collection
}

// Empty reports whether the scope has no collections to ensure.
func (s Scope) Empty() bool {
	return len(s.Collections) == 0
}

// Model converts the index specification to a Mongo driver index model.
func (i Index) Model() mongo.IndexModel {
	builder := options.Index().SetName(i.Name)
	if i.Unique {
		builder.SetUnique(true)
	}
	if i.Sparse {
		builder.SetSparse(true)
	}
	if i.ExpireAfterSeconds != nil {
		builder.SetExpireAfterSeconds(*i.ExpireAfterSeconds)
	}
	if len(i.PartialFilterExpression) > 0 {
		builder.SetPartialFilterExpression(append(bson.D(nil), i.PartialFilterExpression...))
	}
	return mongo.IndexModel{
		Keys:    append(bson.D(nil), i.Keys...),
		Options: builder,
	}
}

type indexOption func(*Index)

func namedIndex(name string) indexOption {
	return func(i *Index) {
		i.Name = name
	}
}

func uniqueIndex() indexOption {
	return func(i *Index) {
		i.Unique = true
	}
}

func sparseIndex() indexOption {
	return func(i *Index) {
		i.Sparse = true
	}
}

func ttlIndex(seconds int32) indexOption {
	return func(i *Index) {
		value := seconds
		i.ExpireAfterSeconds = &value
	}
}

func partialIndex(filter bson.D) indexOption {
	return func(i *Index) {
		i.PartialFilterExpression = append(bson.D(nil), filter...)
	}
}

func makeIndex(keys bson.D, opts ...indexOption) Index {
	idx := Index{
		Keys: append(bson.D(nil), keys...),
		Name: defaultIndexName(keys),
	}
	for _, opt := range opts {
		opt(&idx)
	}
	return idx
}

func defaultIndexName(keys bson.D) string {
	name := ""
	for index, entry := range keys {
		if index > 0 {
			name += "_"
		}
		name += entry.Key + "_" + indexDirection(entry.Value)
	}
	return name
}

func indexDirection(value any) string {
	switch typed := value.(type) {
	case int:
		return strconv.Itoa(typed)
	case int32:
		return strconv.FormatInt(int64(typed), 10)
	case int64:
		return strconv.FormatInt(typed, 10)
	default:
		return fmt.Sprintf("%v", typed)
	}
}

func key(field string, direction int32) bson.E {
	return bson.E{Key: field, Value: direction}
}

func collection(name string, indexes ...Index) Collection {
	return Collection{Name: name, Indexes: append([]Index(nil), indexes...)}
}

// Ensure creates the index models for every collection in scope. createIndexes
// is idempotent in MongoDB, so repeated setup is safe.
func Ensure(ctx context.Context, db *mongo.Database, scope Scope) error {
	if db == nil {
		return errors.New("mongoindexes: database is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	for _, coll := range scope.Collections {
		if len(coll.Indexes) == 0 {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		models := make([]mongo.IndexModel, len(coll.Indexes))
		for index, spec := range coll.Indexes {
			models[index] = spec.Model()
		}
		if _, err := db.Collection(coll.Name).Indexes().CreateMany(ctx, models); err != nil {
			return fmt.Errorf("mongoindexes: %s: %w", coll.Name, err)
		}
	}
	return nil
}
