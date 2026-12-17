package redis

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"dimacron/internal/platform"

	"github.com/redis/go-redis/v9"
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

type observedSpan struct {
	trace  platform.Trace
	hasCtx bool
	event  platform.SpanEvent
}

type fakeMetrics struct {
	mu           sync.Mutex
	observations []observation
	spans        []observedSpan
}

func (m *fakeMetrics) Observe(kind, name string, value float64, outcome, channel string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.observations = append(m.observations, observation{kind: kind, name: name, value: value, outcome: outcome, channel: channel})
}

func (m *fakeMetrics) RecordSpan(ctx context.Context, event platform.SpanEvent) {
	trace, ok := platform.TraceFromContext(ctx)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.spans = append(m.spans, observedSpan{trace: trace, hasCtx: ok, event: event})
}

func (m *fakeMetrics) spanSnapshot() []observedSpan {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]observedSpan(nil), m.spans...)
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

type fakeRedisClient struct {
	redis.UniversalClient

	mu         sync.Mutex
	hooks      []redis.Hook
	pingCalls  int
	pingErr    error
	pingFn     func(context.Context) error
	closeCalls int
	closeErr   error
}

func (f *fakeRedisClient) AddHook(hook redis.Hook) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hooks = append(f.hooks, hook)
}

func (f *fakeRedisClient) Ping(ctx context.Context) *redis.StatusCmd {
	f.mu.Lock()
	f.pingCalls++
	fn := f.pingFn
	err := f.pingErr
	f.mu.Unlock()
	if fn != nil {
		err = fn(ctx)
	}
	cmd := redis.NewStatusCmd(ctx, "ping")
	if err != nil {
		cmd.SetErr(err)
		return cmd
	}
	cmd.SetVal("PONG")
	return cmd
}

func (f *fakeRedisClient) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closeCalls++
	return f.closeErr
}

func (f *fakeRedisClient) stats() (int, int, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.pingCalls, f.closeCalls, len(f.hooks)
}

func TestCacheOptionsMatchesBaselineRules(t *testing.T) {
	optionsFor := func(vars platform.MapVars) *redis.Options {
		t.Helper()
		opts, err := cacheOptions(&platform.Env{Vars: vars})
		if err != nil {
			t.Fatalf("cacheOptions(%v) error: %v", vars, err)
		}
		return opts
	}

	if got := optionsFor(platform.MapVars{"DRAGONFLY_HOST": "dragonfly", "DRAGONFLY_PORT": "6379"}); got.Addr != "dragonfly:6379" || got.Username != "" || got.Password != "" || got.OnConnect != nil {
		t.Fatalf("no creds options = %+v", got)
	}
	if got := optionsFor(platform.MapVars{"DRAGONFLY_HOST": "10.10.0.23", "DRAGONFLY_PORT": "6379", "DRAGONFLY_USERNAME": "", "DRAGONFLY_PASSWORD": ""}); got.Addr != "10.10.0.23:6379" {
		t.Fatalf("empty credentials addr = %q", got.Addr)
	}
	if got := optionsFor(platform.MapVars{"DRAGONFLY_HOST": " redis ", "DRAGONFLY_PORT": " "}); got.Addr != "redis:6379" {
		t.Fatalf("blank port addr = %q", got.Addr)
	}
	if got := optionsFor(platform.MapVars{"DRAGONFLY_HOST": "fd00::23"}); got.Addr != "[fd00::23]:6379" {
		t.Fatalf("ipv6 addr = %q", got.Addr)
	}
	if got := optionsFor(platform.MapVars{"DRAGONFLY_HOST": "[fd00::23]"}); got.Addr != "[fd00::23]:6379" {
		t.Fatalf("bracketed ipv6 addr = %q", got.Addr)
	}

	passwordOnly := optionsFor(platform.MapVars{"DRAGONFLY_HOST": "h", "DRAGONFLY_PORT": "6379", "DRAGONFLY_PASSWORD": "p@ss:w/rd%"})
	if passwordOnly.Addr != "h:6379" || passwordOnly.Username != "default" || passwordOnly.Password != "p@ss:w/rd%" || passwordOnly.OnConnect != nil {
		t.Fatalf("password only options = %+v", passwordOnly)
	}
	acl := optionsFor(platform.MapVars{"DRAGONFLY_HOST": "h", "DRAGONFLY_USERNAME": "dimabot", "DRAGONFLY_PASSWORD": "secret"})
	if acl.Addr != "h:6379" || acl.Username != "dimabot" || acl.Password != "secret" || acl.OnConnect != nil {
		t.Fatalf("acl options = %+v", acl)
	}
	userOnly := optionsFor(platform.MapVars{"DRAGONFLY_HOST": "h", "DRAGONFLY_USERNAME": "nopass-user"})
	if userOnly.Addr != "h:6379" || userOnly.Username != "nopass-user" || userOnly.Password != "" || userOnly.OnConnect == nil {
		t.Fatalf("username only options = %+v", userOnly)
	}
	utf8 := optionsFor(platform.MapVars{"DRAGONFLY_HOST": "h", "DRAGONFLY_USERNAME": "пользователь", "DRAGONFLY_PASSWORD": "пароль😀"})
	if utf8.Username != "пользователь" || utf8.Password != "пароль😀" {
		t.Fatalf("utf8 credentials altered: %+v", utf8)
	}

	for _, vars := range []platform.MapVars{{}, {"DRAGONFLY_HOST": "  "}} {
		if _, err := cacheOptions(&platform.Env{Vars: vars}); err == nil || !strings.Contains(err.Error(), "DRAGONFLY_HOST is not set") {
			t.Fatalf("missing host error = %v for %v", err, vars)
		}
	}
	for _, port := range []string{"0", "65536", "63a", "-1", "6379.5", "undefined"} {
		_, err := cacheOptions(&platform.Env{Vars: platform.MapVars{"DRAGONFLY_HOST": "h", "DRAGONFLY_PORT": port}})
		if err == nil || !strings.Contains(err.Error(), "DRAGONFLY_PORT") {
			t.Fatalf("port %q error = %v", port, err)
		}
	}
	for _, host := range []string{"redis://10.10.0.23", "10.10.0.23:6379", "user@10.10.0.23", "cache host", "10.10.0.23/0"} {
		_, err := cacheOptions(&platform.Env{Vars: platform.MapVars{"DRAGONFLY_HOST": host}})
		if err == nil || !strings.Contains(err.Error(), "bare host name") {
			t.Fatalf("host %q error = %v", host, err)
		}
	}
	if cacheConfigured(platform.MapVars{}) {
		t.Fatal("empty vars reported configured")
	}
	if cacheConfigured(platform.MapVars{"DRAGONFLY_HOST": "  "}) {
		t.Fatal("blank host reported configured")
	}
	if !cacheConfigured(platform.MapVars{"DRAGONFLY_HOST": "redis"}) {
		t.Fatal("redis host not reported configured")
	}
}

func TestCacheOptionsUseProcessEnvWhenVarsNil(t *testing.T) {
	t.Setenv("DRAGONFLY_HOST", " process-cache ")
	t.Setenv("DRAGONFLY_PORT", "6380")
	t.Setenv("DRAGONFLY_USERNAME", "")
	t.Setenv("DRAGONFLY_PASSWORD", "")
	for label, env := range map[string]*platform.Env{"nil env": nil, "empty vars": {}} {
		opts, err := cacheOptions(env)
		if err != nil {
			t.Fatalf("%s cacheOptions error: %v", label, err)
		}
		if opts.Addr != "process-cache:6380" || opts.Username != "" || opts.Password != "" || opts.OnConnect != nil {
			t.Fatalf("%s options = %+v, want process env endpoint without credentials", label, opts)
		}
	}
}

func TestNewIsLazy(t *testing.T) {
	c := New(&platform.Env{Vars: platform.MapVars{"DRAGONFLY_HOST": "redis"}})
	var builds int
	c.build = func(opts *redis.Options) redis.UniversalClient {
		builds++
		return &fakeRedisClient{}
	}
	if c.client != nil || c.connecting != nil || builds != 0 {
		t.Fatalf("New performed connection work: client=%v connecting=%v builds=%d", c.client, c.connecting, builds)
	}
}

func TestClientSuccessCachesAndLogsCaller(t *testing.T) {
	logs := &fakeLogger{}
	metrics := &fakeMetrics{}
	env := &platform.Env{
		Name: "test-worker",
		Vars: platform.MapVars{
			"DRAGONFLY_HOST":     "cache.internal",
			"DRAGONFLY_PORT":     "6380",
			"DRAGONFLY_USERNAME": "dimabot",
			"DRAGONFLY_PASSWORD": "secret",
		},
		Log:     logs,
		Metrics: metrics,
	}
	c := New(env)
	fake := &fakeRedisClient{}
	var opts *redis.Options
	var builds int
	c.build = func(got *redis.Options) redis.UniversalClient {
		builds++
		opts = got
		return fake
	}

	client, err := c.Client(context.Background(), "CacheWorker")
	if err != nil {
		t.Fatalf("Client error: %v", err)
	}
	if client == nil {
		t.Fatal("Client returned nil")
	}
	if builds != 1 || opts == nil || opts.Addr != "cache.internal:6380" || opts.Username != "dimabot" || opts.Password != "secret" {
		t.Fatalf("options/builds unexpected: builds=%d opts=%+v", builds, opts)
	}
	pings, closes, hooks := fake.stats()
	if pings != 1 || closes != 0 || hooks != 1 {
		t.Fatalf("pings=%d closes=%d hooks=%d, want 1/0/1", pings, closes, hooks)
	}

	second, err := c.Client(context.Background(), "OtherWorker")
	if err != nil {
		t.Fatalf("second Client error: %v", err)
	}
	if second != client || builds != 1 {
		t.Fatalf("client not cached: same=%v builds=%d", second == client, builds)
	}
	entries := logs.snapshot()
	if len(entries) != 1 || entries[0].level != platform.LogLevelInfo || !strings.Contains(entries[0].message, "Connected to the cache server (Valkey) from CacheWorker") {
		t.Fatalf("unexpected logs: %+v", entries)
	}
	if entries[0].opt.Destination != platform.LogDestinationConsole {
		t.Fatalf("log destination = %q", entries[0].opt.Destination)
	}
	if obs := metrics.snapshot(); len(obs) != 0 {
		t.Fatalf("ping must not be instrumented: %+v", obs)
	}

	if err := c.Close(context.Background()); err != nil {
		t.Fatalf("Close error: %v", err)
	}
	pings, closes, _ = fake.stats()
	if closes != 1 {
		t.Fatalf("closes = %d, want 1", closes)
	}
	if err := c.Close(context.Background()); err != nil {
		t.Fatalf("second Close error: %v", err)
	}
	_, closes, _ = fake.stats()
	if closes != 1 {
		t.Fatalf("second Close closed again: %d", closes)
	}
}

func TestClientPingFailureForgotten(t *testing.T) {
	logs := &fakeLogger{}
	env := &platform.Env{
		Name: "test-worker",
		Vars: platform.MapVars{"DRAGONFLY_HOST": "redis", "OBSERVABILITY_DISABLED": "true"},
		Log:  logs,
	}
	c := New(env)
	var builds int
	var built []*fakeRedisClient
	c.build = func(opts *redis.Options) redis.UniversalClient {
		builds++
		fake := &fakeRedisClient{}
		if builds == 1 {
			fake.pingErr = errors.New("connection refused")
		}
		built = append(built, fake)
		return fake
	}

	if _, err := c.Client(context.Background(), "FailWorker"); err == nil {
		t.Fatal("expected ping failure")
	}
	if builds != 1 {
		t.Fatalf("builds = %d, want 1", builds)
	}
	if pings, closes, _ := built[0].stats(); pings != 1 || closes != 1 {
		t.Fatalf("failed client pings=%d closes=%d, want 1/1", pings, closes)
	}
	if _, err := c.Client(context.Background(), "RetryWorker"); err != nil {
		t.Fatalf("retry failed: %v", err)
	}
	if builds != 2 {
		t.Fatalf("builds = %d, want 2", builds)
	}
	entries := logs.snapshot()
	if len(entries) != 2 {
		t.Fatalf("logs = %d, want 2", len(entries))
	}
	if entries[0].level != platform.LogLevelError || !strings.Contains(entries[0].message, "Error connecting to the cache server (Valkey) from FailWorker") {
		t.Fatalf("unexpected first log: %+v", entries[0])
	}
	if entries[1].level != platform.LogLevelInfo || !strings.Contains(entries[1].message, "Connected to the cache server (Valkey) from RetryWorker") {
		t.Fatalf("unexpected second log: %+v", entries[1])
	}
}

func TestClientConfigErrorIsRetried(t *testing.T) {
	logs := &fakeLogger{}
	vars := platform.MapVars{}
	env := &platform.Env{Name: "w", Vars: vars, Log: logs}
	c := New(env)
	var builds int
	c.build = func(opts *redis.Options) redis.UniversalClient {
		builds++
		return &fakeRedisClient{}
	}
	if _, err := c.Client(context.Background(), "ConfigWorker"); err == nil || !strings.Contains(err.Error(), "DRAGONFLY_HOST is not set") {
		t.Fatalf("expected missing host error, got %v", err)
	}
	if builds != 0 {
		t.Fatalf("build called with invalid config: %d", builds)
	}
	entries := logs.snapshot()
	if len(entries) != 1 || entries[0].level != platform.LogLevelError || !strings.Contains(entries[0].message, "Error connecting to the cache server (Valkey) from ConfigWorker") {
		t.Fatalf("unexpected log: %+v", entries)
	}
	vars["DRAGONFLY_HOST"] = "redis"
	if _, err := c.Client(context.Background(), "ConfigWorker"); err != nil {
		t.Fatalf("retry after config fix failed: %v", err)
	}
	if builds != 1 {
		t.Fatalf("builds = %d, want 1", builds)
	}
}

func TestClientCanceledContextDoesNotBuild(t *testing.T) {
	logs := &fakeLogger{}
	env := &platform.Env{Name: "w", Vars: platform.MapVars{"DRAGONFLY_HOST": "redis"}, Log: logs}
	c := New(env)
	var builds int
	c.build = func(opts *redis.Options) redis.UniversalClient {
		builds++
		return &fakeRedisClient{}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.Client(ctx, "CanceledWorker"); !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context canceled", err)
	}
	if builds != 0 {
		t.Fatalf("build called after cancellation: %d", builds)
	}
}

func TestClientConcurrentCallsShareOneConnection(t *testing.T) {
	env := &platform.Env{Name: "w", Vars: platform.MapVars{"DRAGONFLY_HOST": "redis"}}
	c := New(env)
	entered := make(chan struct{})
	release := make(chan struct{})
	var builds atomic.Int32
	var once sync.Once
	c.build = func(opts *redis.Options) redis.UniversalClient {
		builds.Add(1)
		fake := &fakeRedisClient{}
		fake.pingFn = func(ctx context.Context) error {
			once.Do(func() { close(entered) })
			<-release
			return nil
		}
		return fake
	}
	const workers = 4
	errs := make(chan error, workers)
	results := make(chan redis.UniversalClient, workers)
	for i := 0; i < workers; i++ {
		go func() {
			client, err := c.Client(context.Background(), "ConcurrentWorker")
			if err != nil {
				errs <- err
				return
			}
			results <- client
			errs <- nil
		}()
	}
	<-entered
	close(release)
	var first redis.UniversalClient
	for i := 0; i < workers; i++ {
		if err := <-errs; err != nil {
			t.Fatalf("concurrent Client error: %v", err)
		}
		client := <-results
		if first == nil {
			first = client
		} else if client != first {
			t.Fatal("concurrent callers received different clients")
		}
	}
	if got := builds.Load(); got != 1 {
		t.Fatalf("builds = %d, want 1", got)
	}
}

func TestClientCloseErrorAndFreshClose(t *testing.T) {
	c := New(&platform.Env{Vars: platform.MapVars{"DRAGONFLY_HOST": "redis"}})
	fake := &fakeRedisClient{}
	var builds int
	c.build = func(opts *redis.Options) redis.UniversalClient {
		builds++
		return fake
	}
	if err := c.Close(context.Background()); err != nil {
		t.Fatalf("fresh Close error: %v", err)
	}
	if builds != 0 {
		t.Fatalf("fresh Close built a client: %d", builds)
	}
	if _, err := c.Client(context.Background(), "w"); err != nil {
		t.Fatalf("Client error: %v", err)
	}
	fake.closeErr = errors.New("close failed")
	if err := c.Close(context.Background()); err == nil {
		t.Fatal("expected Close error")
	}
	if c.client != nil {
		t.Fatal("Close must forget the client even on error")
	}
	fake.closeErr = nil
	if _, err := c.Client(context.Background(), "w"); err != nil {
		t.Fatalf("Client after Close error: %v", err)
	}
	if builds != 2 {
		t.Fatalf("builds = %d, want 2", builds)
	}
}

func TestCacheInstrumentHook(t *testing.T) {
	metrics := &fakeMetrics{}
	hook := &cacheInstrumentHook{metrics: metrics}
	process := hook.ProcessHook

	// get hit
	getHit := redis.NewStatusCmd(context.Background(), "get", "k")
	err := process(func(ctx context.Context, cmd redis.Cmder) error {
		cmd.(*redis.StatusCmd).SetVal("value")
		return nil
	})(context.Background(), getHit)
	if err != nil {
		t.Fatalf("get hit error: %v", err)
	}
	obs := metrics.snapshot()
	if len(obs) != 2 {
		t.Fatalf("get hit observations = %+v, want 2", obs)
	}
	if obs[0].kind != "cache" || obs[0].name != "get" || obs[0].outcome != "ok" || obs[0].value < 0 {
		t.Fatalf("unexpected cache observation: %+v", obs[0])
	}
	if obs[1].kind != "cache_lookup" || obs[1].name != "get" || obs[1].outcome != "hit" || obs[1].value != 0 {
		t.Fatalf("unexpected lookup observation: %+v", obs[1])
	}

	// get miss (go-redis reports nil as redis.Nil)
	metrics.observations = nil
	missCmd := redis.NewStatusCmd(context.Background(), "get", "missing")
	missErr := process(func(ctx context.Context, cmd redis.Cmder) error {
		return redis.Nil
	})(context.Background(), missCmd)
	if !errors.Is(missErr, redis.Nil) {
		t.Fatalf("miss error = %v, want redis.Nil", missErr)
	}
	obs = metrics.snapshot()
	if len(obs) != 2 || obs[0].outcome != "ok" || obs[1].kind != "cache_lookup" || obs[1].outcome != "miss" {
		t.Fatalf("miss observations = %+v", obs)
	}

	// hGet miss and hit use camelCase names.
	metrics.observations = nil
	hgetCmd := redis.NewStatusCmd(context.Background(), "hget", "h", "field")
	_ = process(func(ctx context.Context, cmd redis.Cmder) error { return redis.Nil })(context.Background(), hgetCmd)
	obs = metrics.snapshot()
	if len(obs) != 2 || obs[0].name != "hGet" || obs[1].name != "hGet" || obs[1].outcome != "miss" {
		t.Fatalf("hget observations = %+v", obs)
	}

	// error outcome: no cache_lookup
	metrics.observations = nil
	boom := errors.New("io error")
	failCmd := redis.NewStatusCmd(context.Background(), "set", "k", "v")
	if err := process(func(ctx context.Context, cmd redis.Cmder) error { return boom })(context.Background(), failCmd); !errors.Is(err, boom) {
		t.Fatalf("error = %v, want boom", err)
	}
	obs = metrics.snapshot()
	if len(obs) != 1 || obs[0].name != "set" || obs[0].outcome != "error" {
		t.Fatalf("set error observations = %+v", obs)
	}

	// command name mapping and no lookup for non-get commands
	metrics.observations = nil
	hgetall := redis.NewStatusCmd(context.Background(), "hgetall", "h")
	if err := process(func(ctx context.Context, cmd redis.Cmder) error { return nil })(context.Background(), hgetall); err != nil {
		t.Fatal(err)
	}
	obs = metrics.snapshot()
	if len(obs) != 1 || obs[0].name != "hGetAll" || obs[0].kind != "cache" {
		t.Fatalf("hgetall observations = %+v", obs)
	}

	// lPop nil is a null result, not an error in the TS client.
	metrics.observations = nil
	lpop := redis.NewStatusCmd(context.Background(), "lpop", "list")
	if err := process(func(ctx context.Context, cmd redis.Cmder) error { return redis.Nil })(context.Background(), lpop); !errors.Is(err, redis.Nil) {
		t.Fatal("lpop nil must pass through")
	}
	obs = metrics.snapshot()
	if len(obs) != 1 || obs[0].name != "lPop" || obs[0].outcome != "ok" {
		t.Fatalf("lpop observations = %+v", obs)
	}

	// Unknown commands are passed through untouched.
	metrics.observations = nil
	pingCalled := false
	ping := redis.NewStatusCmd(context.Background(), "ping")
	if err := process(func(ctx context.Context, cmd redis.Cmder) error { pingCalled = true; return nil })(context.Background(), ping); err != nil {
		t.Fatal(err)
	}
	if !pingCalled || len(metrics.observations) != 0 {
		t.Fatalf("ping passed=%v observations=%+v", pingCalled, metrics.observations)
	}

	// Pipeline hook passes through.
	pipeCalled := false
	_ = hook.ProcessPipelineHook(func(ctx context.Context, cmds []redis.Cmder) error { pipeCalled = true; return nil })(context.Background(), nil)
	if !pipeCalled {
		t.Fatal("pipeline hook did not call next")
	}
	// Nil metrics and nil commands are safe.
	var nilHook *cacheInstrumentHook
	if err := nilHook.ProcessHook(func(ctx context.Context, cmd redis.Cmder) error { return nil })(context.Background(), getHit); err != nil {
		t.Fatalf("nil hook error: %v", err)
	}
}

func TestCacheHookPropagatesChannelTraceAndSkipsOnlyTelemetryOrigin(t *testing.T) {
	metrics := &fakeMetrics{}
	hook := &cacheInstrumentHook{metrics: metrics}
	process := hook.ProcessHook

	traceCtx := platform.WithChannel(
		platform.WithTrace(context.Background(), platform.Trace{
			TraceID: strings.Repeat("a", 32),
			SpanID:  strings.Repeat("b", 16),
			Sampled: true,
		}),
		"Streamer_1",
	)
	hit := redis.NewStatusCmd(traceCtx, "get", "key")
	if err := process(func(ctx context.Context, cmd redis.Cmder) error {
		cmd.(*redis.StatusCmd).SetVal("value")
		return nil
	})(traceCtx, hit); err != nil {
		t.Fatalf("normal command error: %v", err)
	}
	obs := metrics.snapshot()
	if len(obs) != 2 || obs[0].channel != "Streamer_1" || obs[1].channel != "Streamer_1" {
		t.Fatalf("normal command channel propagation wrong: %+v", obs)
	}
	spans := metrics.spanSnapshot()
	if len(spans) != 1 {
		t.Fatalf("normal command spans = %+v, want 1", spans)
	}
	if spans[0].event.Kind != "cache" || spans[0].event.Name != "get" || spans[0].event.Outcome != "ok" ||
		spans[0].event.Channel != "Streamer_1" || !spans[0].hasCtx ||
		spans[0].trace.TraceID != strings.Repeat("a", 32) || spans[0].trace.SpanID != strings.Repeat("b", 16) {
		t.Fatalf("cache span context wrong: %+v", spans[0])
	}

	// The telemetry flush's own cache command carries a telemetry-origin
	// context. It must skip instrumentation without suppressing later or
	// concurrent normal commands, which keep their own context and channel.
	originCtx := platform.WithTelemetryOrigin(platform.WithChannel(traceCtx, "Streamer_1"))
	originCmd := redis.NewStatusCmd(originCtx, "set", "telemetry:key", "payload")
	nextCalled := false
	if err := process(func(ctx context.Context, cmd redis.Cmder) error {
		nextCalled = true
		return nil
	})(originCtx, originCmd); err != nil {
		t.Fatalf("origin command error: %v", err)
	}
	if !nextCalled {
		t.Fatal("telemetry-origin command did not reach next hook")
	}
	if len(metrics.snapshot()) != 2 || len(metrics.spanSnapshot()) != 1 {
		t.Fatalf("telemetry-origin command was instrumented: obs=%+v spans=%+v", metrics.snapshot(), metrics.spanSnapshot())
	}

	plainCtx := platform.WithChannel(context.Background(), "Streamer_2")
	plainMiss := redis.NewStatusCmd(plainCtx, "hget", "hash", "field")
	if err := process(func(ctx context.Context, cmd redis.Cmder) error {
		return redis.Nil
	})(plainCtx, plainMiss); !errors.Is(err, redis.Nil) {
		t.Fatalf("plain miss error = %v, want redis.Nil", err)
	}
	obs = metrics.snapshot()
	if len(obs) != 4 || obs[2].kind != "cache" || obs[2].channel != "Streamer_2" ||
		obs[3].kind != "cache_lookup" || obs[3].outcome != "miss" || obs[3].channel != "Streamer_2" {
		t.Fatalf("post-origin normal command wrong: %+v", obs)
	}
	spans = metrics.spanSnapshot()
	if len(spans) != 2 || spans[1].event.Name != "hGet" || spans[1].event.Channel != "Streamer_2" || spans[1].hasCtx {
		t.Fatalf("post-origin span wrong: %+v", spans)
	}
}

func TestTelemetryOriginDoesNotSuppressConcurrentCacheObservation(t *testing.T) {
	metrics := &fakeMetrics{}
	hook := &cacheInstrumentHook{metrics: metrics}
	process := hook.ProcessHook

	originCtx := platform.WithTelemetryOrigin(context.Background())
	originEntered := make(chan struct{})
	releaseOrigin := make(chan struct{})
	originDone := make(chan error, 1)
	go func() {
		cmd := redis.NewStatusCmd(originCtx, "eval", "script", 0)
		originDone <- process(func(ctx context.Context, cmd redis.Cmder) error {
			close(originEntered)
			<-releaseOrigin
			return nil
		})(originCtx, cmd)
	}()
	<-originEntered

	// A real cache observation owned by another goroutine keeps its own
	// context and must not be dropped while the telemetry flush is in flight.
	normalCtx := platform.WithChannel(
		platform.WithTrace(context.Background(), platform.Trace{
			TraceID: strings.Repeat("c", 32),
			SpanID:  strings.Repeat("d", 16),
			Sampled: true,
		}),
		"Streamer_3",
	)
	normal := redis.NewStatusCmd(normalCtx, "get", "key")
	if err := process(func(ctx context.Context, cmd redis.Cmder) error {
		cmd.(*redis.StatusCmd).SetVal("value")
		return nil
	})(normalCtx, normal); err != nil {
		close(releaseOrigin)
		t.Fatalf("concurrent normal command error: %v", err)
	}
	obs := metrics.snapshot()
	spans := metrics.spanSnapshot()
	if len(obs) != 2 || obs[0].channel != "Streamer_3" || obs[1].channel != "Streamer_3" {
		close(releaseOrigin)
		t.Fatalf("concurrent normal observations = %+v, want 2 with Streamer_3", obs)
	}
	if len(spans) != 1 || spans[0].event.Name != "get" || spans[0].event.Channel != "Streamer_3" ||
		spans[0].trace.TraceID != strings.Repeat("c", 32) {
		close(releaseOrigin)
		t.Fatalf("concurrent normal span = %+v", spans)
	}

	close(releaseOrigin)
	if err := <-originDone; err != nil {
		t.Fatalf("origin command error: %v", err)
	}
	if len(metrics.snapshot()) != 2 || len(metrics.spanSnapshot()) != 1 {
		t.Fatalf("origin flush command was instrumented: obs=%+v spans=%+v", metrics.snapshot(), metrics.spanSnapshot())
	}
}

func TestTelemetryOriginConnectionIsSilent(t *testing.T) {
	logs := &fakeLogger{}
	env := &platform.Env{Name: "w", Vars: platform.MapVars{}, Log: logs}
	c := New(env)
	if _, err := c.Client(platform.WithTelemetryOrigin(context.Background()), "observability"); err == nil {
		t.Fatal("expected missing host error")
	}
	if entries := logs.snapshot(); len(entries) != 0 {
		t.Fatalf("telemetry-origin connection logged: %+v", entries)
	}
	if _, err := c.Client(context.Background(), "observability"); err == nil {
		t.Fatal("expected missing host error")
	}
	entries := logs.snapshot()
	if len(entries) != 1 || !strings.Contains(entries[0].message, "from observability") {
		t.Fatalf("normal connection log missing: %+v", entries)
	}
}
