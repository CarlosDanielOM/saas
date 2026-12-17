// Package indexes mirrors Mongoose's automatic indexes at bb6f4075 for
// collections without an explicit index owner in the Go worker.
package indexes

import (
	"context"
	"fmt"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// Schema is immutable and shared across workers. Only the provider caches
// successful creation, independently for each process database.
type Schema struct {
	name   string
	models []mongo.IndexModel
}

func collection(name string, models ...mongo.IndexModel) *Schema {
	return &Schema{name, models}
}

// Ensure submits a single createIndexes command. MongoDB accepts equivalent
// existing definitions. Conflicts and duplicate data block use of the store.
func (s *Schema) Ensure(ctx context.Context, db *mongo.Database) error {
	_, err := db.Collection(s.name).Indexes().CreateMany(ctx, s.models)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// Duplicate key diagnostics can include private document values.
		return fmt.Errorf("MongoDB index initialization failed for %s", s.name)
	}
	return nil
}

// Like internal/domain, keep compound key order and prefix descending keys with '-'.
func index(fields ...string) mongo.IndexModel {
	keys := make(bson.D, 0, len(fields))
	for _, field := range fields {
		name, descending := strings.CutPrefix(field, "-")
		dir := 1
		if descending {
			dir = -1
		}
		keys = append(keys, bson.E{Key: name, Value: dir})
	}
	return mongo.IndexModel{Keys: keys}
}

func with(opts *options.IndexOptionsBuilder, fields ...string) mongo.IndexModel {
	model := index(fields...)
	model.Options = opts
	return model
}

func unique(fields ...string) mongo.IndexModel {
	return with(options.Index().SetUnique(true), fields...)
}

func ttl(field string) mongo.IndexModel {
	return with(options.Index().SetExpireAfterSeconds(0), field)
}

func active(fields ...string) mongo.IndexModel {
	return with(options.Index().SetUnique(true).SetPartialFilterExpression(bson.M{"status": "active"}), fields...)
}
