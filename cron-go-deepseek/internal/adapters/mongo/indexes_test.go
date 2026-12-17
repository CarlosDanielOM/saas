package mongo

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"dimacron/internal/mongoindexes"
	"dimacron/internal/platform"

	"go.mongodb.org/mongo-driver/v2/event"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

func testMongoClient(t *testing.T, callerHook func(context.Context, *mongo.Database, mongoindexes.Scope) error) (*Client, *int32, *int32) {
	t.Helper()
	env := &platform.Env{
		Name: "test-worker",
		Vars: platform.MapVars{"MONGO_URI": "mongodb://mongo:27017/app"},
	}
	client := New(env)
	var dials, indexCalls int32
	client.runtime = mongoRuntime{
		dial: func(ctx context.Context, uri string, monitor *event.CommandMonitor) (*mongo.Client, error) {
			atomic.AddInt32(&dials, 1)
			return &mongo.Client{}, nil
		},
		ping: func(ctx context.Context, c *mongo.Client) error { return nil },
		disconnect: func(ctx context.Context, c *mongo.Client) error {
			return nil
		},
		createIndexes: func(ctx context.Context, db *mongo.Database, scope mongoindexes.Scope) error {
			atomic.AddInt32(&indexCalls, 1)
			if callerHook != nil {
				return callerHook(ctx, db, scope)
			}
			return nil
		},
	}
	return client, &dials, &indexCalls
}

func TestDatabaseLazilyEnsuresCallerIndexesOnce(t *testing.T) {
	var checked atomic.Bool
	var gotCaller string
	client, dials, calls := testMongoClient(t, func(ctx context.Context, db *mongo.Database, scope mongoindexes.Scope) error {
		checked.Store(true)
		gotCaller = scope.Caller
		if !scope.Empty() {
			for _, coll := range scope.Collections {
				if coll.Name == "creditgifts" {
					return errors.New("raid scope must not include creditgifts")
				}
			}
		}
		if db == nil || db.Name() != "app" {
			return errors.New("unexpected database in index setup")
		}
		if _, ok := ctx.Deadline(); !ok {
			return errors.New("index setup context has no deadline")
		}
		return nil
	})
	db, err := client.Database(context.Background(), "raid-analytics")
	if err != nil {
		t.Fatalf("Database error: %v", err)
	}
	if db.Name() != "app" {
		t.Fatalf("database name = %q", db.Name())
	}
	if !checked.Load() || gotCaller != "raid-analytics" || atomic.LoadInt32(calls) != 1 || atomic.LoadInt32(dials) != 1 {
		t.Fatalf("setup not executed exactly once: checked=%v caller=%q calls=%d dials=%d", checked.Load(), gotCaller, *calls, *dials)
	}
	if _, err := client.Database(context.Background(), "raid-analytics"); err != nil {
		t.Fatalf("second Database error: %v", err)
	}
	if got := atomic.LoadInt32(calls); got != 1 {
		t.Fatalf("cached caller re-ran index setup: calls=%d", got)
	}
	if got := atomic.LoadInt32(dials); got != 1 {
		t.Fatalf("connection not reused: dials=%d", got)
	}
	// Another caller has its own scoped setup.
	otherCalls := int32(0)
	client.runtime.createIndexes = func(ctx context.Context, db *mongo.Database, scope mongoindexes.Scope) error {
		atomic.AddInt32(&otherCalls, 1)
		if scope.Caller != "credit-gifts" {
			return errors.New("wrong caller scope")
		}
		return nil
	}
	if _, err := client.Database(context.Background(), "credit-gifts"); err != nil {
		t.Fatalf("other caller Database error: %v", err)
	}
	if got := atomic.LoadInt32(&otherCalls); got != 1 {
		t.Fatalf("other caller setup calls=%d, want 1", got)
	}
}

func TestDatabaseUnknownCallerSkipsIndexSetup(t *testing.T) {
	client, dials, calls := testMongoClient(t, nil)
	if _, err := client.Database(context.Background(), "MyWorker"); err != nil {
		t.Fatalf("Database error: %v", err)
	}
	if atomic.LoadInt32(calls) != 0 {
		t.Fatalf("unknown caller ran index setup: calls=%d", *calls)
	}
	if atomic.LoadInt32(dials) != 1 {
		t.Fatalf("dials=%d, want 1", *dials)
	}
}

func TestDatabaseIndexSetupErrorRetriesNextCall(t *testing.T) {
	var attempts int32
	var firstScope mongoindexes.Scope
	client, dials, calls := testMongoClient(t, func(ctx context.Context, db *mongo.Database, scope mongoindexes.Scope) error {
		if atomic.AddInt32(&attempts, 1) == 1 {
			firstScope = scope
			return errors.New("conflicting index")
		}
		return nil
	})
	if _, err := client.Database(context.Background(), "raid-analytics"); err == nil || !strings.Contains(err.Error(), "conflicting index") {
		t.Fatalf("first Database error = %v, want conflicting index", err)
	}
	if firstScope.Caller != "raid-analytics" || firstScope.Empty() {
		t.Fatalf("first scope = %+v", firstScope)
	}
	if _, err := client.Database(context.Background(), "raid-analytics"); err != nil {
		t.Fatalf("retry Database error: %v", err)
	}
	if _, err := client.Database(context.Background(), "raid-analytics"); err != nil {
		t.Fatalf("third Database error: %v", err)
	}
	if got := atomic.LoadInt32(calls); got != 2 {
		t.Fatalf("index setup calls=%d, want 2 (failure + retry)", got)
	}
	if got := atomic.LoadInt32(dials); got != 1 {
		t.Fatalf("connection retried unnecessarily: dials=%d", got)
	}
}

func TestDatabaseCoalescesConcurrentIndexSetup(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var hookCalls int32
	client, _, _ := testMongoClient(t, func(ctx context.Context, db *mongo.Database, scope mongoindexes.Scope) error {
		if atomic.AddInt32(&hookCalls, 1) == 1 {
			close(entered)
		}
		<-release
		return nil
	})
	const workers = 4
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for index := 0; index < workers; index++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := client.Database(context.Background(), "raid-analytics")
			errs <- err
		}()
	}
	<-entered
	close(release)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent Database error: %v", err)
		}
	}
	if got := atomic.LoadInt32(&hookCalls); got != 1 {
		t.Fatalf("concurrent setup calls=%d, want 1", got)
	}
}

func TestDatabaseIndexSetupWaiterHonorsCancellation(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var hookCalls int32
	client, _, _ := testMongoClient(t, func(ctx context.Context, db *mongo.Database, scope mongoindexes.Scope) error {
		atomic.AddInt32(&hookCalls, 1)
		close(entered)
		<-release
		return nil
	})
	done := make(chan error, 1)
	go func() {
		_, err := client.Database(context.Background(), "raid-analytics")
		done <- err
	}()
	<-entered
	waiterCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := client.Database(waiterCtx, "raid-analytics"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled waiter error = %v, want context canceled", err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatalf("in-flight setup failed after waiter cancellation: %v", err)
	}
	if got := atomic.LoadInt32(&hookCalls); got != 1 {
		t.Fatalf("waiter started duplicate setup: calls=%d", got)
	}
}

func TestDatabaseDryRunIsInert(t *testing.T) {
	env := &platform.Env{
		Name: "test-worker",
		Args: []string{"--once", "--dry-run"},
		Vars: platform.MapVars{"MONGO_URI": "mongodb://mongo:27017/app"},
	}
	client := New(env)
	var dials, indexCalls int32
	client.runtime = mongoRuntime{
		dial: func(ctx context.Context, uri string, monitor *event.CommandMonitor) (*mongo.Client, error) {
			atomic.AddInt32(&dials, 1)
			return &mongo.Client{}, nil
		},
		ping: func(ctx context.Context, c *mongo.Client) error { return nil },
		disconnect: func(ctx context.Context, c *mongo.Client) error {
			return nil
		},
		createIndexes: func(ctx context.Context, db *mongo.Database, scope mongoindexes.Scope) error {
			atomic.AddInt32(&indexCalls, 1)
			return nil
		},
	}
	if _, err := client.Database(context.Background(), "raid-analytics"); err == nil || !strings.Contains(err.Error(), "dry-run") {
		t.Fatalf("dry-run Database error = %v, want dry-run error", err)
	}
	if got := atomic.LoadInt32(&dials); got != 0 {
		t.Fatalf("dry-run dialed Mongo: dials=%d", got)
	}
	if got := atomic.LoadInt32(&indexCalls); got != 0 {
		t.Fatalf("dry-run created indexes: calls=%d", got)
	}
	if client.connection != nil || client.connecting != nil {
		t.Fatal("dry-run left connection state")
	}
}

func TestDefaultRuntimeInstallsIndexSetup(t *testing.T) {
	client := New(&platform.Env{Vars: platform.MapVars{"MONGO_URI": "mongodb://mongo:27017/app"}})
	if client.runtime.createIndexes == nil {
		t.Fatal("default runtime must install index setup")
	}
	if indexSetupTimeout <= 0 || indexSetupTimeout > 30*time.Second {
		t.Fatalf("index setup timeout = %v", indexSetupTimeout)
	}
}
