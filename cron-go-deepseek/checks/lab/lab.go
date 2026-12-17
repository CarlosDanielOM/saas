package lab

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/readpref"
)

// WorkerFailure identifies one failed worker test.
type WorkerFailure struct {
	Worker string
	Err    error
}

func (f *WorkerFailure) Error() string { return fmt.Sprintf("%s: %v", f.Worker, f.Err) }
func (f *WorkerFailure) Unwrap() error { return f.Err }

type testFunc func(context.Context, *Suite) error

type registry struct {
	mu       sync.Mutex
	tests    map[string]testFunc
	problems []string
	running  bool
}

var defaultRegistry = &registry{tests: make(map[string]testFunc)}

// Register registers exactly one black-box test for an expected worker name.
// All 31 expected workers must be registered once before Run is called.
func Register(worker string, test func(context.Context, *Suite) error) {
	defaultRegistry.register(worker, test)
}

func (r *registry) register(worker string, test func(context.Context, *Suite) error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.running {
		r.problems = append(r.problems, fmt.Sprintf("register(%q) called while Run is active", worker))
		return
	}
	if !isKnownWorker(worker) {
		r.problems = append(r.problems, fmt.Sprintf("unknown worker %q", worker))
		return
	}
	if test == nil {
		r.problems = append(r.problems, fmt.Sprintf("nil test for worker %q", worker))
		return
	}
	if _, exists := r.tests[worker]; exists {
		r.problems = append(r.problems, fmt.Sprintf("duplicate registration for worker %q", worker))
		return
	}
	r.tests[worker] = testFunc(test)
}

func (r *registry) beginRun() (map[string]testFunc, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.running {
		return nil, fmt.Errorf("lab.Run is already running")
	}
	var problems []string
	problems = append(problems, r.problems...)
	var missing []string
	for _, worker := range expectedWorkers {
		if _, ok := r.tests[worker]; !ok {
			missing = append(missing, worker)
		}
	}
	if len(missing) > 0 {
		problems = append(problems, "missing registered workers: "+strings.Join(missing, ", "))
	}
	if len(problems) > 0 {
		return nil, fmt.Errorf("invalid worker registration: %s", strings.Join(problems, "; "))
	}
	if len(r.tests) != len(expectedWorkers) {
		return nil, fmt.Errorf("invalid worker registration: expected %d workers, got %d", len(expectedWorkers), len(r.tests))
	}
	snapshot := make(map[string]testFunc, len(r.tests))
	for worker, test := range r.tests {
		snapshot[worker] = test
	}
	r.running = true
	return snapshot, nil
}

func (r *registry) endRun() {
	r.mu.Lock()
	r.running = false
	r.mu.Unlock()
}

// Run validates registration and fixture environment, then runs every expected
// worker test sequentially in canonical order with isolated Mongo/Redis state
// and reports one success/error line per worker.
func Run(ctx context.Context) error {
	return RunWithOutput(ctx, os.Stdout)
}

// RunWithOutput is Run with an explicit report writer (nil discards reports).
func RunWithOutput(ctx context.Context, w io.Writer) (retErr error) {
	if ctx == nil {
		return fmt.Errorf("nil context")
	}
	if w == nil {
		w = io.Discard
	}
	tests, err := defaultRegistry.beginRun()
	if err != nil {
		return err
	}
	defer defaultRegistry.endRun()

	if err := validateRunnerProxyEnv(os.Environ()); err != nil {
		return fmt.Errorf("fixture environment: %w", err)
	}
	cfg, err := loadFixtureConfig(os.LookupEnv)
	if err != nil {
		return fmt.Errorf("fixture environment: %w", err)
	}
	mongoClient, redisClient, err := connectFixture(ctx, cfg)
	if err != nil {
		return err
	}
	defer func() {
		var errs []error
		if retErr != nil {
			errs = append(errs, retErr)
		}
		if err := redisClient.Close(); err != nil {
			errs = append(errs, fmt.Errorf("close redis: %w", err))
		}
		dctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		if err := mongoClient.Disconnect(dctx); err != nil {
			errs = append(errs, fmt.Errorf("disconnect mongodb: %w", err))
		}
		cancel()
		retErr = errors.Join(errs...)
	}()

	var failures []*WorkerFailure
	passed, failed := 0, 0
	for index, worker := range expectedWorkers {
		workerStart := time.Now()
		if err := ctx.Err(); err != nil {
			for _, skipped := range expectedWorkers[index:] {
				writeWorkerLine(w, skipped, 0, err, nil)
				failures = append(failures, &WorkerFailure{Worker: skipped, Err: sanitizeWorkerError(err, nil)})
				failed++
			}
			break
		}
		test := tests[worker]
		dbName := testDatabaseName(worker)
		db := mongoClient.Database(dbName)
		suite, setupErr := prepareSuite(ctx, cfg, mongoClient, redisClient, worker)
		var testErr error
		if setupErr != nil {
			testErr = fmt.Errorf("fixture isolation setup: %w", setupErr)
			if cleanupErr := cleanupIsolation(ctx, db, redisClient, dbName); cleanupErr != nil {
				testErr = errors.Join(testErr, fmt.Errorf("fixture isolation cleanup: %w", cleanupErr))
			}
		} else {
			testErr = invokeTest(ctx, worker, test, suite)
			if cleanupErr := cleanupIsolation(ctx, db, redisClient, dbName); cleanupErr != nil {
				if testErr == nil {
					testErr = fmt.Errorf("fixture isolation cleanup: %w", cleanupErr)
				} else {
					testErr = errors.Join(testErr, fmt.Errorf("fixture isolation cleanup: %w", cleanupErr))
				}
			}
		}
		secrets := suite.secretValues()
		testErr = sanitizeWorkerError(testErr, secrets)
		duration := time.Since(workerStart).Round(time.Millisecond)
		if testErr == nil {
			passed++
			writeWorkerLine(w, worker, duration, nil, nil)
		} else {
			failed++
			failures = append(failures, &WorkerFailure{Worker: worker, Err: testErr})
			writeWorkerLine(w, worker, duration, testErr, secrets)
		}
	}
	writeSummaryLine(w, passed, failed)

	errs := make([]error, 0, len(failures)+1)
	for _, failure := range failures {
		errs = append(errs, failure)
	}
	if len(errs) > 0 {
		retErr = errors.Join(errs...)
	} else {
		retErr = nil
	}
	return retErr
}

func invokeTest(ctx context.Context, worker string, test testFunc, suite *Suite) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("panic in worker test %s: %v\n%s", worker, recovered, debug.Stack())
		}
	}()
	if err = test(ctx, suite); err != nil {
		return err
	}
	total, runOnce := suite.executionAttempts()
	if runOnce == 0 {
		if total > 0 {
			return fmt.Errorf("worker %s test only attempted --dry-run; requires a real %s --worker %s --once execution (supplemental in-process checks are not binary coverage)", worker, BinaryPath, worker)
		}
		return fmt.Errorf("worker %s test did not execute real %s --worker %s --once; supplemental in-process checks are not binary coverage", worker, BinaryPath, worker)
	}
	return nil
}

func connectFixture(ctx context.Context, cfg fixtureConfig) (*mongo.Client, *redis.Client, error) {
	mctx, mcancel := context.WithTimeout(ctx, 10*time.Second)
	defer mcancel()
	mongoClient, err := mongo.Connect(options.Client().
		ApplyURI(cfg.mongoURI.String()).
		SetAppName("cron-go-lab").
		SetConnectTimeout(10 * time.Second).
		SetServerSelectionTimeout(10 * time.Second))
	if err != nil {
		return nil, nil, fmt.Errorf("connect mongodb: %w", err)
	}
	if err := mongoClient.Ping(mctx, readpref.Primary()); err != nil {
		dctx, dcancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = mongoClient.Disconnect(dctx)
		dcancel()
		return nil, nil, fmt.Errorf("ping mongodb: %w", err)
	}
	rctx, rcancel := context.WithTimeout(ctx, 10*time.Second)
	defer rcancel()
	redisClient := redis.NewClient(&redis.Options{
		Addr:         cfg.redisAddr,
		DialTimeout:  10 * time.Second,
		ReadTimeout:  10 * time.Second,
		WriteTimeout: 10 * time.Second,
		MaxRetries:   1,
	})
	if err := redisClient.Ping(rctx).Err(); err != nil {
		_ = redisClient.Close()
		dctx, dcancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = mongoClient.Disconnect(dctx)
		dcancel()
		return nil, nil, fmt.Errorf("ping redis: %w", err)
	}
	return mongoClient, redisClient, nil
}

func prepareSuite(ctx context.Context, cfg fixtureConfig, mongoClient *mongo.Client, redisClient *redis.Client, worker string) (*Suite, error) {
	dbName := testDatabaseName(worker)
	if err := validateTestDBName(dbName); err != nil {
		return nil, err
	}
	mongoURI, err := buildMongoURI(cfg.mongoURI, dbName)
	if err != nil {
		return nil, err
	}
	db := mongoClient.Database(dbName)
	suite := &Suite{
		Worker:        worker,
		DB:            db,
		Redis:         redisClient,
		mongoURI:      mongoURI,
		dragonflyHost: cfg.dragonflyHost,
	}
	if err := resetIsolation(ctx, db, redisClient, dbName); err != nil {
		return nil, err
	}
	return suite, nil
}

func resetIsolation(ctx context.Context, db *mongo.Database, cache *redis.Client, dbName string) error {
	if err := validateTestDBName(dbName); err != nil {
		return err
	}
	tctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := db.Drop(tctx); err != nil {
		return fmt.Errorf("drop test database %s: %w", dbName, err)
	}
	if err := cache.FlushDB(tctx).Err(); err != nil {
		return fmt.Errorf("flush disposable redis db: %w", err)
	}
	return nil
}

func cleanupIsolation(ctx context.Context, db *mongo.Database, cache *redis.Client, dbName string) error {
	if err := validateTestDBName(dbName); err != nil {
		return err
	}
	base := context.WithoutCancel(ctx)
	tctx, cancel := context.WithTimeout(base, 20*time.Second)
	defer cancel()
	var errs []error
	if err := db.Drop(tctx); err != nil {
		errs = append(errs, fmt.Errorf("drop test database %s: %w", dbName, err))
	}
	if err := cache.FlushDB(tctx).Err(); err != nil {
		errs = append(errs, fmt.Errorf("flush disposable redis db: %w", err))
	}
	return errors.Join(errs...)
}
