package mongo

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"

	"dimacron/internal/mongoindexes"
	"dimacron/internal/platform"

	"go.mongodb.org/mongo-driver/v2/event"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const (
	defaultCallerName = "unknown"
	cleanupTimeout    = 2 * time.Second
	indexSetupTimeout = 15 * time.Second
	dryRunError       = "mongo: dry-run does not connect"
)

// mongoRuntime isolates the driver operations so offline tests can exercise
// connection lifecycle, caller logging and failure handling without a server.
type mongoRuntime struct {
	dial          func(ctx context.Context, uri string, monitor *event.CommandMonitor) (*mongo.Client, error)
	ping          func(ctx context.Context, client *mongo.Client) error
	disconnect    func(ctx context.Context, client *mongo.Client) error
	createIndexes func(ctx context.Context, db *mongo.Database, scope mongoindexes.Scope) error
}

type connection struct {
	client *mongo.Client
	dbName string
}

type indexSetupState struct {
	done  chan struct{}
	ready bool
	err   error
}

// Client implements platform.Mongo with one process-wide lazy connection.
// New performs no I/O; the first Database call connects and lazily ensures the
// caller's schema indexes. A failed connection or index setup is forgotten so
// the next call retries.
type Client struct {
	env     *platform.Env
	runtime mongoRuntime

	mu         sync.Mutex
	connection *connection
	connecting chan struct{}

	indexMu sync.Mutex
	indexes map[string]*indexSetupState
}

// New returns a lazy MongoDB client adapter for env.
func New(env *platform.Env) *Client {
	return &Client{
		env:     env,
		runtime: defaultRuntime(),
	}
}

// Database returns the database named by MONGO_URI. The caller name is kept in
// the connection success/failure logs. On the first use of a caller it lazily
// creates that caller's Mongoose schema indexes, coalescing concurrent setup
// and retrying after errors. Dry-run invocations never connect or index.
func (c *Client) Database(ctx context.Context, caller string) (*mongo.Database, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if c.env != nil && platform.HasArg(c.env.Args, "--dry-run") {
		return nil, errors.New(dryRunError)
	}
	if caller == "" {
		caller = defaultCallerName
	}
	db, err := c.database(ctx, caller)
	if err != nil {
		return nil, err
	}
	if err := c.ensureCallerIndexes(ctx, caller, db); err != nil {
		return nil, err
	}
	return db, nil
}

func (c *Client) database(ctx context.Context, caller string) (*mongo.Database, error) {
	for {
		c.mu.Lock()
		if conn := c.connection; conn != nil {
			client, dbName := conn.client, conn.dbName
			c.mu.Unlock()
			return client.Database(dbName), nil
		}
		if wait := c.connecting; wait != nil {
			c.mu.Unlock()
			select {
			case <-wait:
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		wait := make(chan struct{})
		c.connecting = wait
		c.mu.Unlock()

		conn, err := c.connect(ctx, caller)

		c.mu.Lock()
		if err == nil {
			c.connection = conn
		}
		c.connecting = nil
		close(wait)
		c.mu.Unlock()

		if err != nil {
			return nil, err
		}
		return conn.client.Database(conn.dbName), nil
	}
}

func (c *Client) ensureCallerIndexes(ctx context.Context, caller string, db *mongo.Database) error {
	scope := mongoindexes.ForCaller(caller)
	if scope.Empty() || c.runtime.createIndexes == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	for {
		c.indexMu.Lock()
		if c.indexes == nil {
			c.indexes = make(map[string]*indexSetupState)
		}
		if state, exists := c.indexes[caller]; exists {
			if state.ready {
				c.indexMu.Unlock()
				return nil
			}
			wait := state.done
			c.indexMu.Unlock()
			select {
			case <-wait:
				c.indexMu.Lock()
				ready, err := state.ready, state.err
				c.indexMu.Unlock()
				if ready {
					return nil
				}
				if err != nil {
					return err
				}
				continue
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		state := &indexSetupState{done: make(chan struct{})}
		c.indexes[caller] = state
		c.indexMu.Unlock()

		setupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), indexSetupTimeout)
		err := c.runtime.createIndexes(setupCtx, db, scope)
		cancel()

		c.indexMu.Lock()
		if err == nil {
			state.ready = true
			state.err = nil
		} else {
			state.err = err
			delete(c.indexes, caller)
		}
		close(state.done)
		c.indexMu.Unlock()

		if err != nil {
			return err
		}
		return nil
	}
}

// Close disconnects the cached client. It is safe to call before any
// connection was opened and clears the cached connection even on error.
func (c *Client) Close(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	for {
		c.mu.Lock()
		if conn := c.connection; conn != nil {
			client := conn.client
			c.connection = nil
			c.mu.Unlock()
			return c.runtime.disconnect(ctx, client)
		}
		if wait := c.connecting; wait != nil {
			c.mu.Unlock()
			select {
			case <-wait:
				continue
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		c.mu.Unlock()
		return nil
	}
}

func (c *Client) connect(ctx context.Context, caller string) (*connection, error) {
	if c.env == nil {
		err := errors.New("mongo: environment is not configured")
		platform.LogConnection(c.env, ctx, platform.LogLevelError,
			fmt.Sprintf("Error connecting to MongoDB from %s", caller), caller)
		return nil, err
	}
	uri := platform.VarsOf(c.env).Get("MONGO_URI")
	if uri == "" {
		err := errors.New("MONGO_URI is not set")
		platform.LogConnection(c.env, ctx, platform.LogLevelError,
			fmt.Sprintf("Error connecting to MongoDB from %s", caller), caller)
		return nil, err
	}
	dbName, err := databaseName(uri)
	if err != nil {
		platform.LogConnection(c.env, ctx, platform.LogLevelError,
			fmt.Sprintf("Error connecting to MongoDB from %s", caller), caller)
		return nil, err
	}

	tracker := newCommandSpanTracker(c.env.Metrics)
	monitor := newCommandMonitor(tracker)
	if err := ctx.Err(); err != nil {
		platform.LogConnection(c.env, ctx, platform.LogLevelError,
			fmt.Sprintf("Error connecting to MongoDB from %s", caller), caller)
		return nil, err
	}
	client, err := c.runtime.dial(ctx, uri, monitor)
	if err != nil {
		platform.LogConnection(c.env, ctx, platform.LogLevelError,
			fmt.Sprintf("Error connecting to MongoDB from %s", caller), caller)
		return nil, err
	}
	if client == nil {
		err = errors.New("mongo: connection returned no client")
		platform.LogConnection(c.env, ctx, platform.LogLevelError,
			fmt.Sprintf("Error connecting to MongoDB from %s", caller), caller)
		return nil, err
	}
	if err = c.runtime.ping(ctx, client); err != nil {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
		_ = c.runtime.disconnect(cleanupCtx, client)
		cancel()
		platform.LogConnection(c.env, ctx, platform.LogLevelError,
			fmt.Sprintf("Error connecting to MongoDB from %s", caller), caller)
		return nil, err
	}
	tracker.enable()
	platform.LogConnection(c.env, ctx, platform.LogLevelInfo,
		fmt.Sprintf("Connected to MongoDB from %s", caller), caller)
	return &connection{client: client, dbName: dbName}, nil
}

func defaultRuntime() mongoRuntime {
	return mongoRuntime{
		dial:          dialMongo,
		ping:          pingMongo,
		disconnect:    disconnectMongo,
		createIndexes: ensureMongoIndexes,
	}
}

func ensureMongoIndexes(ctx context.Context, db *mongo.Database, scope mongoindexes.Scope) error {
	return mongoindexes.Ensure(ctx, db, scope)
}

func dialMongo(ctx context.Context, uri string, monitor *event.CommandMonitor) (*mongo.Client, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	opts := options.Client().ApplyURI(uri)
	if monitor != nil {
		opts.SetMonitor(monitor)
	}
	return mongo.Connect(opts)
}

func pingMongo(ctx context.Context, client *mongo.Client) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return client.Ping(ctx, nil)
}

func disconnectMongo(ctx context.Context, client *mongo.Client) error {
	return client.Disconnect(ctx)
}

// databaseName mirrors mongoose/node-mongodb parsing of the database path:
// percent-decoded path after the authority, defaulting to "test" when absent.
func databaseName(uri string) (string, error) {
	idx := strings.Index(uri, "://")
	if idx < 0 {
		return "", errors.New("MONGO_URI is not a valid MongoDB connection string")
	}
	rest := uri[idx+3:]
	slash := strings.IndexByte(rest, '/')
	if slash < 0 {
		return "test", nil
	}
	path := rest[slash+1:]
	if query := strings.IndexByte(path, '?'); query >= 0 {
		path = path[:query]
	}
	if path == "" {
		return "test", nil
	}
	name, err := url.PathUnescape(path)
	if err != nil {
		return "", fmt.Errorf("invalid database name in MONGO_URI: %w", err)
	}
	if name == "" {
		return "test", nil
	}
	return name, nil
}
