package core

import (
	"context"
	"sync"
	"time"

	"dimacron/internal/indexes"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

const mongoIndexTimeout = 10 * time.Second

// One bootstrap per provider, plus optional feature schemas on demand. Share
// in-flight attempts and retry failures without repeating successful builds.
type mongoIndexes struct {
	startup     lazy[struct{}]
	mu          sync.Mutex
	collections map[*indexes.Schema]*lazy[struct{}]
}

func (m *mongoIndexes) prepare(ctx context.Context, args []string, caller string, db *mongo.Database) error {
	ensure := func(ctx context.Context, schema *indexes.Schema) error { return schema.Ensure(ctx, db) }
	_, err := m.startup.get(ctx, func() (struct{}, error) {
		return struct{}{}, m.ensure(ctx, indexes.ForWorker(args, caller), ensure)
	})
	if err != nil {
		return err
	}
	return m.ensure(ctx, indexes.ForCaller(caller), ensure)
}

func (m *mongoIndexes) ensure(ctx context.Context, schemas []*indexes.Schema, create func(context.Context, *indexes.Schema) error) error {
	if len(schemas) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, mongoIndexTimeout)
	defer cancel()
	for _, schema := range schemas {
		m.mu.Lock()
		if m.collections == nil {
			m.collections = make(map[*indexes.Schema]*lazy[struct{}])
		}
		setup := m.collections[schema]
		if setup == nil {
			setup = new(lazy[struct{}])
			m.collections[schema] = setup
		}
		m.mu.Unlock()
		if _, err := setup.get(ctx, func() (struct{}, error) {
			return struct{}{}, create(ctx, schema)
		}); err != nil {
			return err
		}
	}
	return nil
}
