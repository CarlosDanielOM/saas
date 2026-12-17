package core

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"dimacron/internal/indexes"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

func TestMongoIndexesRetryOnlyFailedCollections(t *testing.T) {
	var cache mongoIndexes
	plan := indexes.ForWorker(nil, "raid-analytics")
	fail := errors.New("index conflict")
	calls := make(map[*indexes.Schema]int)
	create := func(ctx context.Context, schema *indexes.Schema) error {
		if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > mongoIndexTimeout {
			t.Fatal("index operation lacks a deadline")
		}
		calls[schema]++
		if schema == plan[1] && calls[schema] == 1 {
			return fail
		}
		return nil
	}
	if err := cache.ensure(t.Context(), plan, create); !errors.Is(err, fail) {
		t.Fatalf("failed initialization returned %v", err)
	}
	for range 2 {
		if err := cache.ensure(t.Context(), plan, create); err != nil {
			t.Fatal(err)
		}
	}
	if calls[plan[0]] != 1 || calls[plan[1]] != 2 {
		t.Fatalf("unexpected creates %v", calls)
	}
}

func TestMongoIndexesConcurrentFeatureUse(t *testing.T) {
	var cache mongoIndexes
	var calls atomic.Int32
	started, release := make(chan struct{}), make(chan struct{})
	create := func(ctx context.Context, _ *indexes.Schema) error {
		if calls.Add(1) == 1 {
			close(started)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-release:
			return nil
		}
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if err := cache.ensure(t.Context(), indexes.ForCaller("AST variables"), create); err != nil {
				t.Error(err)
			}
		})
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		close(release)
		wg.Wait()
		t.Fatal("index creation never started")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err := cache.ensure(ctx, indexes.ForCaller("AST variables"), create)
	close(release)
	wg.Wait()
	if !errors.Is(err, context.Canceled) || calls.Load() != 1 {
		t.Fatalf("canceled caller got %v, creates %d", err, calls.Load())
	}
}

type indexFixture struct{ opens int }

func (f *indexFixture) Database(context.Context, string) (*mongo.Database, error) {
	f.opens++
	return new(mongo.Database), nil
}

func TestIndexedMongoDryRunAndInjectedOwnership(t *testing.T) {
	source := new(indexFixture)
	env := &Env{Args: []string{"--worker=raid-analytics", "--dry-run"}}
	env.Mongo = IndexedMongo(env, source)
	if _, err := env.Mongo.Database(t.Context(), "raid-analytics"); !errors.Is(err, ErrDryRun) || source.opens != 0 {
		t.Fatalf("dry run returned %v, opens %d", err, source.opens)
	}
	// The zero driver handle has no client. Unrelated startup must neither
	// index that database nor disconnect the caller's store on close.
	env.Args = []string{"--worker=chat-log-retention"}
	for range 2 {
		if _, err := env.Mongo.Database(t.Context(), "ChatLogRetentionWorker"); err != nil {
			t.Fatal(err)
		}
	}
	if err := env.Close(t.Context()); err != nil || source.opens != 1 {
		t.Fatalf("close returned %v, opens %d", err, source.opens)
	}
}
