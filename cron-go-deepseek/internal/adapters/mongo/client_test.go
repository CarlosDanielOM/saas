package mongo

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"dimacron/internal/platform"

	"go.mongodb.org/mongo-driver/v2/event"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

type logEntry struct {
	level   string
	worker  string
	message string
	fields  map[string]any
	opt     platform.LogOptions
}

type fakeLogger struct {
	mu      sync.Mutex
	entries []logEntry
}

func (l *fakeLogger) Log(ctx context.Context, level, worker, message string, fields map[string]any, opt platform.LogOptions) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.entries = append(l.entries, logEntry{level: level, worker: worker, message: message, fields: fields, opt: opt})
	return nil
}

func (l *fakeLogger) snapshot() []logEntry {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]logEntry(nil), l.entries...)
}

type observation struct {
	kind    string
	name    string
	value   float64
	outcome string
	channel string
}

type fakeMetrics struct {
	mu           sync.Mutex
	observations []observation
}

func (m *fakeMetrics) Observe(kind, name string, value float64, outcome, channel string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.observations = append(m.observations, observation{kind: kind, name: name, value: value, outcome: outcome, channel: channel})
}

func (m *fakeMetrics) Batch(prefix, metric string, events int, d time.Duration, ok bool, phases map[string]float64) {
}

func (m *fakeMetrics) Health(prefix string, values map[string]any, lastSuccessAge *time.Duration) {
}

func (m *fakeMetrics) Close(ctx context.Context) error { return nil }

func (m *fakeMetrics) snapshot() []observation {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]observation(nil), m.observations...)
}

func TestDatabaseName(t *testing.T) {
	tests := []struct {
		name string
		uri  string
		want string
	}{
		{"production shape", "mongodb://cdom:pass@mongodb:27017/domdimabot?authSource=admin", "domdimabot"},
		{"srv shape", "mongodb+srv://CarlosD:pass@domdimabot.example.net/DomDimaBot?retryWrites=true&w=majority", "DomDimaBot"},
		{"ipv6 host", "mongodb://[fd00::23]:27017/mydb", "mydb"},
		{"missing database defaults test", "mongodb://mongo:27017", "test"},
		{"empty path defaults test", "mongodb://mongo:27017/?authSource=admin", "test"},
		{"query only defaults test", "mongodb://mongo:27017?replicaSet=rs0", "test"},
		{"percent decoded utf8", "mongodb://mongo:27017/%E6%B5%8B%E8%AF%95%20db?retryWrites=true", "测试 db"},
		{"raw utf8 path", "mongodb://mongo:27017/канал🎯", "канал🎯"},
		{"slash in query ignored", "mongodb://mongo:27017/appdb?readPreference=secondary", "appdb"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := databaseName(tc.uri)
			if err != nil {
				t.Fatalf("databaseName(%q) error: %v", tc.uri, err)
			}
			if got != tc.want {
				t.Fatalf("databaseName(%q) = %q, want %q", tc.uri, got, tc.want)
			}
		})
	}

	if _, err := databaseName("not-a-uri"); err == nil {
		t.Fatal("expected invalid URI error")
	}
	if _, err := databaseName("mongodb://mongo:27017/%zz"); err == nil {
		t.Fatal("expected invalid escape error")
	}
}

func TestNewIsLazy(t *testing.T) {
	client := New(&platform.Env{Vars: platform.MapVars{"MONGO_URI": "mongodb://mongo:27017/app"}})
	if client.connection != nil || client.connecting != nil {
		t.Fatal("New must not open a connection")
	}
	if client.runtime.dial == nil || client.runtime.ping == nil || client.runtime.disconnect == nil {
		t.Fatal("New must install default runtime hooks")
	}
}

func TestDatabaseSuccessCachesConnectionAndLogsCaller(t *testing.T) {
	logs := &fakeLogger{}
	metrics := &fakeMetrics{}
	uri := "mongodb://user:pass@mongo:27017/domdimabot?authSource=admin"
	env := &platform.Env{
		Name:    "test-worker",
		Vars:    platform.MapVars{"MONGO_URI": uri},
		Log:     logs,
		Metrics: metrics,
	}
	client := New(env)
	var dials, pings, disconnects int
	var gotURI string
	var gotMonitor *event.CommandMonitor
	client.runtime = mongoRuntime{
		dial: func(ctx context.Context, got string, monitor *event.CommandMonitor) (*mongo.Client, error) {
			dials++
			gotURI = got
			gotMonitor = monitor
			return &mongo.Client{}, nil
		},
		ping: func(ctx context.Context, c *mongo.Client) error {
			pings++
			return nil
		},
		disconnect: func(ctx context.Context, c *mongo.Client) error {
			disconnects++
			return nil
		},
	}

	db, err := client.Database(context.Background(), "MyWorker")
	if err != nil {
		t.Fatalf("Database error: %v", err)
	}
	if db.Name() != "domdimabot" {
		t.Fatalf("database name = %q, want domdimabot", db.Name())
	}
	if gotURI != uri {
		t.Fatalf("dialed URI = %q, want %q", gotURI, uri)
	}
	if gotMonitor == nil {
		t.Fatal("expected command monitor to be configured")
	}
	if dials != 1 || pings != 1 {
		t.Fatalf("dials=%d pings=%d, want 1/1", dials, pings)
	}

	db2, err := client.Database(context.Background(), "OtherCaller")
	if err != nil {
		t.Fatalf("second Database error: %v", err)
	}
	if db2.Name() != "domdimabot" || dials != 1 || pings != 1 {
		t.Fatalf("cached connection not reused: name=%q dials=%d pings=%d", db2.Name(), dials, pings)
	}

	entries := logs.snapshot()
	if len(entries) != 1 {
		t.Fatalf("log entries = %d, want 1", len(entries))
	}
	if entries[0].level != platform.LogLevelInfo || !strings.Contains(entries[0].message, "Connected to MongoDB from MyWorker") {
		t.Fatalf("unexpected connection log: %+v", entries[0])
	}
	if entries[0].opt.Destination != platform.LogDestinationConsole {
		t.Fatalf("connection log destination = %q, want console", entries[0].opt.Destination)
	}

	if err := client.Close(context.Background()); err != nil {
		t.Fatalf("Close error: %v", err)
	}
	if disconnects != 1 {
		t.Fatalf("disconnects = %d, want 1", disconnects)
	}
	if err := client.Close(context.Background()); err != nil {
		t.Fatalf("second Close error: %v", err)
	}
	if disconnects != 1 {
		t.Fatalf("second Close disconnected again: %d", disconnects)
	}
	if obs := metrics.snapshot(); len(obs) != 0 {
		t.Fatalf("ping/connect commands must not produce database spans: %+v", obs)
	}
}

func TestDatabaseMissingURIForgotten(t *testing.T) {
	logs := &fakeLogger{}
	vars := platform.MapVars{}
	env := &platform.Env{Name: "w", Vars: vars, Log: logs}
	client := New(env)
	var dials int
	client.runtime = mongoRuntime{
		dial: func(ctx context.Context, uri string, monitor *event.CommandMonitor) (*mongo.Client, error) {
			dials++
			return &mongo.Client{}, nil
		},
		ping:       func(ctx context.Context, c *mongo.Client) error { return nil },
		disconnect: func(ctx context.Context, c *mongo.Client) error { return nil },
	}

	if _, err := client.Database(context.Background(), "MissingWorker"); err == nil || !strings.Contains(err.Error(), "MONGO_URI is not set") {
		t.Fatalf("expected MONGO_URI error, got %v", err)
	}
	if dials != 0 {
		t.Fatalf("dial called with missing URI: %d", dials)
	}
	entries := logs.snapshot()
	if len(entries) != 1 || entries[0].level != platform.LogLevelError || !strings.Contains(entries[0].message, "Error connecting to MongoDB from MissingWorker") {
		t.Fatalf("unexpected error log: %+v", entries)
	}

	vars["MONGO_URI"] = "mongodb://mongo:27017/app"
	if _, err := client.Database(context.Background(), "MissingWorker"); err != nil {
		t.Fatalf("retry after fixing URI failed: %v", err)
	}
	if dials != 1 {
		t.Fatalf("dials = %d, want 1 after retry", dials)
	}
}

func TestDatabaseDialFailureForgottenNextAttemptSucceeds(t *testing.T) {
	logs := &fakeLogger{}
	env := &platform.Env{
		Name: "w",
		Vars: platform.MapVars{"MONGO_URI": "mongodb://mongo:27017/app"},
		Log:  logs,
	}
	client := New(env)
	var calls int
	var disconnects int
	client.runtime = mongoRuntime{
		dial: func(ctx context.Context, uri string, monitor *event.CommandMonitor) (*mongo.Client, error) {
			calls++
			if calls == 1 {
				return nil, errors.New("dial failed")
			}
			return &mongo.Client{}, nil
		},
		ping: func(ctx context.Context, c *mongo.Client) error { return nil },
		disconnect: func(ctx context.Context, c *mongo.Client) error {
			disconnects++
			return nil
		},
	}

	if _, err := client.Database(context.Background(), "CallerA"); err == nil {
		t.Fatal("expected first dial failure")
	}
	if calls != 1 || disconnects != 0 {
		t.Fatalf("calls=%d disconnects=%d, want 1/0", calls, disconnects)
	}
	if _, err := client.Database(context.Background(), "CallerB"); err != nil {
		t.Fatalf("second attempt failed: %v", err)
	}
	if calls != 2 {
		t.Fatalf("calls = %d, want 2", calls)
	}
	entries := logs.snapshot()
	if len(entries) != 2 {
		t.Fatalf("log entries = %d, want 2", len(entries))
	}
	if entries[0].level != platform.LogLevelError || !strings.Contains(entries[0].message, "Error connecting to MongoDB from CallerA") {
		t.Fatalf("unexpected first log: %+v", entries[0])
	}
	if entries[1].level != platform.LogLevelInfo || !strings.Contains(entries[1].message, "Connected to MongoDB from CallerB") {
		t.Fatalf("unexpected second log: %+v", entries[1])
	}
}

func TestDatabasePingFailureDisconnectsAndRetries(t *testing.T) {
	logs := &fakeLogger{}
	env := &platform.Env{
		Name: "w",
		Vars: platform.MapVars{"MONGO_URI": "mongodb://mongo:27017/app"},
		Log:  logs,
	}
	client := New(env)
	var dials, pings, disconnects int
	var cleanupHadDeadline bool
	client.runtime = mongoRuntime{
		dial: func(ctx context.Context, uri string, monitor *event.CommandMonitor) (*mongo.Client, error) {
			dials++
			return &mongo.Client{}, nil
		},
		ping: func(ctx context.Context, c *mongo.Client) error {
			pings++
			if pings == 1 {
				return errors.New("ping failed")
			}
			return nil
		},
		disconnect: func(ctx context.Context, c *mongo.Client) error {
			disconnects++
			_, cleanupHadDeadline = ctx.Deadline()
			return nil
		},
	}

	if _, err := client.Database(context.Background(), "PingWorker"); err == nil {
		t.Fatal("expected ping failure")
	}
	if dials != 1 || pings != 1 || disconnects != 1 {
		t.Fatalf("dials=%d pings=%d disconnects=%d, want 1/1/1", dials, pings, disconnects)
	}
	if !cleanupHadDeadline {
		t.Fatal("cleanup disconnect must use a bounded context")
	}
	if _, err := client.Database(context.Background(), "PingWorker"); err != nil {
		t.Fatalf("retry after ping failure failed: %v", err)
	}
	if dials != 2 || pings != 2 {
		t.Fatalf("dials=%d pings=%d, want 2/2", dials, pings)
	}
}

func TestDatabaseCanceledContextDoesNotDial(t *testing.T) {
	logs := &fakeLogger{}
	env := &platform.Env{
		Name: "w",
		Vars: platform.MapVars{"MONGO_URI": "mongodb://mongo:27017/app"},
		Log:  logs,
	}
	client := New(env)
	var dials int
	client.runtime = mongoRuntime{
		dial: func(ctx context.Context, uri string, monitor *event.CommandMonitor) (*mongo.Client, error) {
			dials++
			return &mongo.Client{}, nil
		},
		ping:       func(ctx context.Context, c *mongo.Client) error { return nil },
		disconnect: func(ctx context.Context, c *mongo.Client) error { return nil },
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := client.Database(ctx, "CanceledWorker"); !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context canceled", err)
	}
	if dials != 0 {
		t.Fatalf("dial called after cancellation: %d", dials)
	}
}

func TestDatabaseConcurrentCallsShareOneConnection(t *testing.T) {
	env := &platform.Env{
		Name: "w",
		Vars: platform.MapVars{"MONGO_URI": "mongodb://mongo:27017/app"},
	}
	client := New(env)
	entered := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	client.runtime = mongoRuntime{
		dial: func(ctx context.Context, uri string, monitor *event.CommandMonitor) (*mongo.Client, error) {
			if calls.Add(1) == 1 {
				close(entered)
				<-release
			}
			return &mongo.Client{}, nil
		},
		ping:       func(ctx context.Context, c *mongo.Client) error { return nil },
		disconnect: func(ctx context.Context, c *mongo.Client) error { return nil },
	}

	const workers = 4
	errs := make(chan error, workers)
	names := make(chan string, workers)
	for i := 0; i < workers; i++ {
		go func() {
			db, err := client.Database(context.Background(), "ConcurrentWorker")
			if err != nil {
				errs <- err
				return
			}
			names <- db.Name()
			errs <- nil
		}()
	}
	<-entered
	close(release)
	for i := 0; i < workers; i++ {
		if err := <-errs; err != nil {
			t.Fatalf("concurrent Database error: %v", err)
		}
		if name := <-names; name != "app" {
			t.Fatalf("database name = %q, want app", name)
		}
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("dial calls = %d, want 1", got)
	}
}

func TestCloseWaitsForConnectAndClosesFreshClient(t *testing.T) {
	client := New(&platform.Env{Vars: platform.MapVars{"MONGO_URI": "mongodb://mongo:27017/app"}})
	var disconnects int
	client.runtime = mongoRuntime{
		dial: func(ctx context.Context, uri string, monitor *event.CommandMonitor) (*mongo.Client, error) {
			return &mongo.Client{}, nil
		},
		ping:       func(ctx context.Context, c *mongo.Client) error { return nil },
		disconnect: func(ctx context.Context, c *mongo.Client) error { disconnects++; return nil },
	}
	if err := client.Close(context.Background()); err != nil {
		t.Fatalf("fresh Close error: %v", err)
	}
	if disconnects != 0 {
		t.Fatalf("fresh Close disconnected %d clients", disconnects)
	}
	if _, err := client.Database(context.Background(), "CloseWorker"); err != nil {
		t.Fatalf("Database error: %v", err)
	}
	if err := client.Close(context.Background()); err != nil {
		t.Fatalf("Close error: %v", err)
	}
	if disconnects != 1 {
		t.Fatalf("disconnects = %d, want 1", disconnects)
	}
}
