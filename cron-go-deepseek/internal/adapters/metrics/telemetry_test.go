package metrics

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/redis/go-redis/v9"

	"dimacron/internal/platform"
)

type fakeVars map[string]string

func (v fakeVars) Get(key string) string { return v[key] }

func (v fakeVars) Lookup(key string) (string, bool) {
	value, ok := v[key]
	return value, ok
}

var neverTime = make(chan time.Time)

type fakeClock struct {
	mu         sync.Mutex
	now        time.Time
	nowCalls   int
	afterCalls int
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.nowCalls++
	return c.now
}

func (c *fakeClock) set(now time.Time) {
	c.mu.Lock()
	c.now = now
	c.mu.Unlock()
}

func (c *fakeClock) After(time.Duration) <-chan time.Time {
	c.mu.Lock()
	c.afterCalls++
	c.mu.Unlock()
	return neverTime
}

func (c *fakeClock) Sleep(ctx context.Context, _ time.Duration) error {
	if ctx == nil {
		return nil
	}
	return ctx.Err()
}

func (c *fakeClock) stats() (int, int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.nowCalls, c.afterCalls
}

type countingCache struct {
	mu      sync.Mutex
	calls   int
	callers []string
}

func (c *countingCache) Client(context.Context, string) (redis.UniversalClient, error) {
	c.mu.Lock()
	c.calls++
	c.callers = append(c.callers, "called")
	c.mu.Unlock()
	return nil, errors.New("offline")
}

func (c *countingCache) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}

type fakeEval struct {
	mu        sync.Mutex
	calls     int
	scripts   []string
	keys      [][]string
	payloads  []string
	contexts  []context.Context
	err       error
	onEval    func()
	onEvalCtx func(context.Context)
}

func (f *fakeEval) Eval(ctx context.Context, script string, keys []string, args ...any) error {
	f.mu.Lock()
	f.calls++
	f.scripts = append(f.scripts, script)
	copied := append([]string(nil), keys...)
	f.keys = append(f.keys, copied)
	f.contexts = append(f.contexts, ctx)
	payload := ""
	if len(args) > 0 {
		if value, ok := args[0].(string); ok {
			payload = value
		}
	}
	f.payloads = append(f.payloads, payload)
	hook := f.onEval
	hookCtx := f.onEvalCtx
	f.mu.Unlock()
	if hookCtx != nil {
		hookCtx(ctx)
	}
	if hook != nil {
		hook()
	}
	return f.err
}

func (f *fakeEval) snapshot() (int, []string, [][]string, []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls, append([]string(nil), f.scripts...), append([][]string(nil), f.keys...), append([]string(nil), f.payloads...)
}

func (f *fakeEval) evalContexts() []context.Context {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]context.Context(nil), f.contexts...)
}

func attachEval(t *telemetry, client *fakeEval) {
	t.loadClient = func(context.Context) (telemetryCache, error) {
		return client, nil
	}
}

type lateEvalClient struct {
	redis.UniversalClient
	mu       sync.Mutex
	calls    int
	keys     [][]string
	payloads []string
	origins  []bool
}

func (c *lateEvalClient) Eval(ctx context.Context, script string, keys []string, args ...interface{}) *redis.Cmd {
	cmd := redis.NewCmd(ctx, "eval", script, keys, args)
	c.mu.Lock()
	c.calls++
	c.keys = append(c.keys, append([]string(nil), keys...))
	payload := ""
	if len(args) > 0 {
		if value, ok := args[0].(string); ok {
			payload = value
		}
	}
	c.payloads = append(c.payloads, payload)
	c.origins = append(c.origins, platform.IsTelemetryOrigin(ctx))
	c.mu.Unlock()
	cmd.SetVal(int64(0))
	return cmd
}

func (c *lateEvalClient) snapshot() (int, [][]string, []string, []bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls, append([][]string(nil), c.keys...), append([]string(nil), c.payloads...), append([]bool(nil), c.origins...)
}

type lateTelemetryCacheAdapter struct {
	mu      sync.Mutex
	client  redis.UniversalClient
	callers []string
}

func (a *lateTelemetryCacheAdapter) Client(_ context.Context, caller string) (redis.UniversalClient, error) {
	a.mu.Lock()
	a.callers = append(a.callers, caller)
	client := a.client
	a.mu.Unlock()
	return client, nil
}

func (a *lateTelemetryCacheAdapter) snapshotCallers() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.callers...)
}

func enabledEnv(vars fakeVars, clock platform.Clock) *platform.Env {
	return &platform.Env{
		Name:   "raid-analytics",
		Prefix: "raid_analytics",
		Vars:   vars,
		Clock:  clock,
	}
}

func testVars() fakeVars {
	return fakeVars{"DRAGONFLY_HOST": "cache"}
}

func snapshotTelemetry(t *telemetry) ([]metricRow, []telemetryLog, uint64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	rows := make([]metricRow, 0, len(t.metrics))
	for _, row := range t.metrics {
		rows = append(rows, *row)
	}
	logs := append([]telemetryLog(nil), t.logs...)
	return rows, logs, t.dropped.Load()
}

func snapshotSpans(t *telemetry) ([]telemetrySpan, uint64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	spans := append([]telemetrySpan(nil), t.spans...)
	return spans, t.dropped.Load()
}

func findRow(rows []metricRow, kind, name, outcome string) *metricRow {
	for i := range rows {
		row := &rows[i]
		if row.Kind == kind && row.Name == name && row.Outcome == outcome {
			return row
		}
	}
	return nil
}

func findRowAt(rows []metricRow, kind, name, outcome string, at int64) *metricRow {
	for i := range rows {
		row := &rows[i]
		if row.Kind == kind && row.Name == name && row.Outcome == outcome && row.At == at {
			return row
		}
	}
	return nil
}

func TestNewIsLazyAndDisabledSwitch(t *testing.T) {
	cache := &countingCache{}
	clock := &fakeClock{now: time.UnixMilli(1793100600000)}
	env := &platform.Env{
		Name: "raid-analytics", Prefix: "raid_analytics",
		Vars: fakeVars{"DRAGONFLY_HOST": "cache"}, Clock: clock, Cache: cache,
	}
	metricSink := New(env)
	if _, ok := metricSink.(*telemetry); !ok {
		t.Fatalf("New returned %T, want *telemetry", metricSink)
	}
	if cache.count() != 0 {
		t.Fatalf("New performed cache I/O: %d calls", cache.count())
	}
	if nowCalls, afterCalls := clock.stats(); nowCalls != 0 || afterCalls != 0 {
		t.Fatalf("New touched clock: now=%d after=%d", nowCalls, afterCalls)
	}

	disabled := []fakeVars{
		{},
		{"DRAGONFLY_HOST": "   "},
		{"DRAGONFLY_HOST": "cache", "OBSERVABILITY_DISABLED": "true"},
		{"OBSERVABILITY_DISABLED": "true"},
	}
	for i, vars := range disabled {
		cache := &countingCache{}
		env := &platform.Env{
			Name: "raid-analytics", Prefix: "raid_analytics",
			Vars: vars, Clock: &fakeClock{now: time.UnixMilli(10000)}, Cache: cache,
		}
		sink := newTelemetry(env)
		if sink.enabled {
			t.Fatalf("case %d: telemetry enabled for %v", i, vars)
		}
		sink.Observe("worker", "test", 1, "ok", "")
		sink.Batch("p", "m", 1, time.Millisecond, true, nil)
		sink.Health("p", map[string]any{"a": 1}, nil)
		sink.RecordLog("error", map[string]any{"function": "x"}, "")
		if err := sink.Close(context.Background()); err != nil {
			t.Fatalf("case %d: Close: %v", i, err)
		}
		rows, logs, dropped := snapshotTelemetry(sink)
		if len(rows) != 0 || len(logs) != 0 || dropped != 0 {
			t.Fatalf("case %d: disabled telemetry retained data: rows=%d logs=%d dropped=%d", i, len(rows), len(logs), dropped)
		}
		if cache.count() != 0 {
			t.Fatalf("case %d: disabled telemetry touched cache", i)
		}
	}

	upper := newTelemetry(&platform.Env{
		Name: "raid-analytics", Prefix: "raid_analytics",
		Vars:  fakeVars{"DRAGONFLY_HOST": "cache", "OBSERVABILITY_DISABLED": "TRUE"},
		Clock: &fakeClock{now: time.UnixMilli(10000)},
	})
	client := &fakeEval{}
	attachEval(upper, client)
	upper.Observe("worker", "enabled", 1, "ok", "")
	rows, _, _ := snapshotTelemetry(upper)
	if len(rows) != 1 {
		t.Fatalf("exact lowercase true only disables: rows=%d", len(rows))
	}
	if err := upper.Close(context.Background()); err != nil {
		t.Fatalf("Close enabled: %v", err)
	}
}

func TestTelemetryResolvesCacheAttachedAfterConstruction(t *testing.T) {
	clock := &fakeClock{now: time.UnixMilli(1793100600000)}
	env := enabledEnv(testVars(), clock)
	sink := newTelemetry(env)
	client := &lateEvalClient{}
	adapter := &lateTelemetryCacheAdapter{client: client}
	// Attach the process-wide cache adapter after telemetry construction so the
	// lazy sink still resolves it at flush time.
	env.Cache = adapter

	sink.Observe("worker", "late_cache", 1, "ok", "")
	sink.Batch("late_worker", "batch_events", 2, 5*time.Millisecond, true, nil)
	if err := sink.Close(context.Background()); err != nil {
		t.Fatalf("Close late cache: %v", err)
	}
	calls, keys, payloads, origins := client.snapshot()
	if calls != 1 {
		t.Fatalf("late cache Eval calls=%d, want 1", calls)
	}
	if len(keys[0]) != 2 || keys[0][0] != telemetryInbox || keys[0][1] != telemetryOverflow {
		t.Fatalf("late cache keys=%v", keys[0])
	}
	if callers := adapter.snapshotCallers(); len(callers) != 1 || callers[0] != "observability" {
		t.Fatalf("late cache callers=%v, want [observability]", callers)
	}
	if len(origins) != 1 || !origins[0] {
		t.Fatalf("late cache Eval context origin=%v, want true", origins)
	}
	if !strings.Contains(payloads[0], `"name":"late_cache"`) || !strings.Contains(payloads[0], `"name":"late_worker.batch_events"`) {
		t.Fatalf("late cache payload missing metrics: %s", payloads[0])
	}
	rows, _, dropped := snapshotTelemetry(sink)
	if len(rows) != 0 || dropped != 0 {
		t.Fatalf("late cache flush retained/dropped rows: rows=%d dropped=%d", len(rows), dropped)
	}
}

func TestTelemetryEnabledUsesProcessEnvWhenVarsNil(t *testing.T) {
	t.Setenv("DRAGONFLY_HOST", "cache")
	t.Setenv("OBSERVABILITY_DISABLED", "")
	if sink := newTelemetry(&platform.Env{}); !sink.enabled {
		t.Fatal("nil Vars did not fall back to DRAGONFLY_HOST from the process environment")
	}
	t.Setenv("DRAGONFLY_HOST", "   ")
	if sink := newTelemetry(&platform.Env{}); sink.enabled {
		t.Fatal("blank process DRAGONFLY_HOST enabled telemetry")
	}
	t.Setenv("DRAGONFLY_HOST", "cache")
	t.Setenv("OBSERVABILITY_DISABLED", "true")
	if sink := newTelemetry(&platform.Env{}); sink.enabled {
		t.Fatal("OBSERVABILITY_DISABLED=true did not disable telemetry")
	}
}

func TestObserveAggregationBucketsBoundsAndUTF8(t *testing.T) {
	clock := &fakeClock{now: time.UnixMilli(10001)}
	sink := newTelemetry(enabledEnv(testVars(), clock))

	for _, bound := range latencyBounds {
		sink.observeAt("worker", "bounds", bound, "ok", "", 10001)
	}
	rows, _, _ := snapshotTelemetry(sink)
	row := findRow(rows, "worker", "bounds", "ok")
	if row == nil {
		t.Fatal("missing bounds row")
	}
	expectedSum := 0.0
	for _, bound := range latencyBounds {
		expectedSum += bound
	}
	if row.At != 10000 || row.Count != int64(len(latencyBounds)) || row.Sum != expectedSum || row.Max != 1e12 {
		t.Fatalf("unexpected aggregate: %+v", row)
	}
	for i := range latencyBounds {
		if row.Histogram[i] != 1 {
			t.Fatalf("histogram[%d]=%d, want 1", i, row.Histogram[i])
		}
	}
	sink.observeAt("worker", "bounds", -1, "ok", "", 19999)
	sink.observeAt("worker", "bounds", 2, "ok", "", 20000)
	rows, _, _ = snapshotTelemetry(sink)
	firstBucket := findRowAt(rows, "worker", "bounds", "ok", 10000)
	if firstBucket == nil || firstBucket.Count != int64(len(latencyBounds))+1 || firstBucket.Histogram[0] != 2 {
		t.Fatalf("same 10s bucket/negative value wrong: %+v", firstBucket)
	}
	at20000 := findRowAt(rows, "worker", "bounds", "ok", 20000)
	if at20000 == nil || at20000.Count != 1 || at20000.Sum != 2 || at20000.Max != 2 || at20000.Histogram[1] != 1 {
		t.Fatalf("new bucket wrong: %+v", at20000)
	}

	sink.observeAt("worker", "neg", -5, "ok", "", 10000)
	sink.observeAt("worker", "nan", math.NaN(), "ok", "", 10000)
	sink.observeAt("worker", "inf", math.Inf(1), "ok", "", 10000)
	sink.observeAt("work😀", "naé😀", 1, "o😀", "good_1", 10000)
	sink.observeAt("worker", "badch", 1, "ok", "bad:channel", 10000)
	longName := strings.Repeat("😀", 150)
	sink.observeAt("worker", longName, 1, "ok", "", 10000)
	rows, _, _ = snapshotTelemetry(sink)
	neg := findRow(rows, "worker", "neg", "ok")
	if neg == nil || neg.Sum != 0 || neg.Max != 0 || neg.Histogram[0] != 1 {
		t.Fatalf("negative clamp wrong: %+v", neg)
	}
	if findRow(rows, "worker", "nan", "ok") != nil || findRow(rows, "worker", "inf", "ok") != nil {
		t.Fatal("non-finite observations were recorded")
	}
	utfRow := findRow(rows, "work_", "na__", "o_")
	if utfRow == nil || utfRow.Channel != "good_1" {
		t.Fatalf("UTF-8 cleaning wrong: %+v", utfRow)
	}
	bad := findRow(rows, "worker", "badch", "ok")
	if bad == nil || bad.Channel != "" {
		t.Fatalf("invalid channel was not dropped: %+v", bad)
	}
	truncated := findRow(rows, "worker", strings.Repeat("_", 100), "ok")
	if truncated == nil || !utf8.ValidString(truncated.Name) {
		t.Fatalf("runename truncation wrong: %+v", truncated)
	}

	capacity := newTelemetry(enabledEnv(testVars(), clock))
	for i := 0; i < 2500; i++ {
		capacity.observeAt("worker", fmt.Sprintf("m%d", i), 1, "ok", "", 10000)
	}
	rows, _, dropped := snapshotTelemetry(capacity)
	if len(rows) != 2000 || dropped != 500 {
		t.Fatalf("capacity: rows=%d dropped=%d", len(rows), dropped)
	}
	capacity.observeAt("worker", "m0", 2, "ok", "", 10000)
	rows, _, dropped = snapshotTelemetry(capacity)
	if dropped != 500 {
		t.Fatalf("existing key at capacity must still aggregate: dropped=%d", dropped)
	}
	if row := findRow(rows, "worker", "m0", "ok"); row == nil || row.Count != 2 || row.Sum != 3 {
		t.Fatalf("existing key aggregation wrong: %+v", row)
	}
}

func TestBatchAndHealthMetrics(t *testing.T) {
	clock := &fakeClock{now: time.UnixMilli(10000)}
	sink := newTelemetry(enabledEnv(testVars(), clock))
	client := &fakeEval{}
	attachEval(sink, client)

	sink.Batch("raid_analytics", "batch_channels", 3, 1500*time.Microsecond, true, map[string]float64{"publishMs": 0.5, "claimMs": 2.5})
	rows, _, _ := snapshotTelemetry(sink)
	if row := findRow(rows, "worker", "raid_analytics.batch_channels", "ok"); row == nil || row.Sum != 3 || row.Max != 3 {
		t.Fatalf("batch ok worker row wrong: %+v", row)
	}
	if row := findRow(rows, "queue_run", "raid_analytics.project_batch", "ok"); row == nil || row.Sum != 1.5 {
		t.Fatalf("batch project_batch wrong: %+v", row)
	}
	if row := findRow(rows, "queue_run", "raid_analytics.phase.claimMs", "ok"); row == nil || row.Sum != 2.5 {
		t.Fatalf("phase claim wrong: %+v", row)
	}
	if row := findRow(rows, "queue_run", "raid_analytics.phase.publishMs", "ok"); row == nil || row.Sum != 0.5 {
		t.Fatalf("phase publish wrong: %+v", row)
	}

	sink.Batch("fail", "batch_receipts", 2, 2*time.Millisecond, false, map[string]float64{"x": 1})
	rows, _, _ = snapshotTelemetry(sink)
	if row := findRow(rows, "worker", "fail.batch_receipts", "error"); row == nil || row.Sum != 0 || row.Max != 0 {
		t.Fatalf("failed batch must report zero events: %+v", row)
	}
	if row := findRow(rows, "queue_run", "fail.phase.x", "error"); row == nil || row.Sum != 1 {
		t.Fatalf("failed phase wrong: %+v", row)
	}

	sink.Batch("idle", "batch_lines", 0, time.Millisecond, true, nil)
	rows, _, _ = snapshotTelemetry(sink)
	if row := findRow(rows, "worker", "idle.batch_lines", "idle"); row == nil || row.Sum != 0 {
		t.Fatalf("idle batch wrong: %+v", row)
	}

	age := 4500 * time.Millisecond
	sink.Health("raid_analytics", map[string]any{
		"backlog_channels": 6, "has_pending": true, "flag": false, "ignored": "x", "nil": nil,
	}, &age)
	rows, _, _ = snapshotTelemetry(sink)
	if row := findRow(rows, "worker", "raid_analytics.health_query", "ok"); row == nil || row.Sum != 1 {
		t.Fatalf("health_query success wrong: %+v", row)
	}
	if row := findRow(rows, "worker", "raid_analytics.backlog_channels", "ok"); row == nil || row.Sum != 6 {
		t.Fatalf("numeric health field wrong: %+v", row)
	}
	if row := findRow(rows, "worker", "raid_analytics.has_pending", "ok"); row == nil || row.Sum != 1 {
		t.Fatalf("true health field wrong: %+v", row)
	}
	if row := findRow(rows, "worker", "raid_analytics.flag", "ok"); row == nil || row.Sum != 0 {
		t.Fatalf("false health field wrong: %+v", row)
	}
	if findRow(rows, "worker", "raid_analytics.ignored", "ok") != nil || findRow(rows, "worker", "raid_analytics.nil", "ok") != nil {
		t.Fatal("non-numeric health fields were recorded")
	}
	if row := findRow(rows, "worker", "raid_analytics.last_success_age_ms", "ok"); row == nil || row.Sum != 4500 {
		t.Fatalf("last_success_age_ms wrong: %+v", row)
	}
	if findRow(rows, "worker", "raid_analytics.health_errors", "error") != nil {
		t.Fatal("health_errors emitted on success")
	}

	sink.Health("bad", nil, &age)
	rows, _, _ = snapshotTelemetry(sink)
	if row := findRow(rows, "worker", "bad.health_query", "ok"); row == nil || row.Sum != 0 {
		t.Fatalf("failed health_query wrong: %+v", row)
	}
	if row := findRow(rows, "worker", "bad.health_errors", "error"); row == nil || row.Sum != 1 {
		t.Fatalf("health_errors wrong: %+v", row)
	}
	if row := findRow(rows, "worker", "bad.last_success_age_ms", "ok"); row == nil || row.Sum != 4500 {
		t.Fatalf("failed probe should keep last_success_age_ms: %+v", row)
	}

	sink.Health("empty", map[string]any{}, nil)
	rows, _, _ = snapshotTelemetry(sink)
	if row := findRow(rows, "worker", "empty.health_query", "ok"); row == nil || row.Sum != 1 {
		t.Fatalf("empty health map must be success: %+v", row)
	}
	if findRow(rows, "worker", "empty.health_errors", "error") != nil {
		t.Fatal("empty health map emitted health_errors")
	}
	if err := sink.Close(context.Background()); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func TestTelemetryLogsAllowlistBoundedAndSecrets(t *testing.T) {
	clock := &fakeClock{now: time.UnixMilli(10000)}
	sink := newTelemetry(enabledEnv(testVars(), clock))
	client := &fakeEval{}
	attachEval(sink, client)

	sink.RecordLog("info", map[string]any{"function": "ignored"}, "a")
	if _, logs, _ := snapshotTelemetry(sink); len(logs) != 0 {
		t.Fatal("info log recorded in telemetry")
	}
	sink.RecordLog("error", map[string]any{
		"function": "test", "code": "E_TEST", "message": "private chat",
		"token": "secret-token", "error": "password secret", "headers": map[string]any{"authorization": "x"},
		"step": "😀é", "status": 503, "attempt": 2, "durationMs": 1.25,
		"operation": "op", "provider": strings.Repeat("x", 100),
	}, "owner-123")
	_, logs, _ := snapshotTelemetry(sink)
	if len(logs) != 1 {
		t.Fatalf("logs=%d, want 1", len(logs))
	}
	entry := logs[0]
	if entry.At != 10000 || entry.Level != "error" || entry.Name != "test" || entry.Channel != "owner-123" || entry.TraceID != nil {
		t.Fatalf("metadata envelope wrong: %+v", entry)
	}
	if len(entry.Fields) != 8 {
		t.Fatalf("allowlisted fields count=%d: %+v", len(entry.Fields), entry.Fields)
	}
	if entry.Fields["function"] != "test" || entry.Fields["code"] != "E_TEST" || entry.Fields["step"] != "__" {
		t.Fatalf("string fields wrong: %+v", entry.Fields)
	}
	if entry.Fields["provider"] != strings.Repeat("x", 80) {
		t.Fatalf("provider not truncated to 80: %q", entry.Fields["provider"])
	}
	for _, forbidden := range []string{"message", "token", "error", "headers"} {
		if _, ok := entry.Fields[forbidden]; ok {
			t.Fatalf("forbidden field %q exported", forbidden)
		}
	}
	payload, err := marshalTelemetryJSON(logs)
	if err != nil {
		t.Fatalf("marshal logs: %v", err)
	}
	for _, secret := range []string{"secret-token", "private chat", "password secret", "authorization"} {
		if strings.Contains(string(payload), secret) {
			t.Fatalf("telemetry log leaked %q: %s", secret, payload)
		}
	}

	sink.RecordLog("warn", map[string]any{"operation": "op😀"}, "bad:channel")
	sink.RecordLog("fatal", map[string]any{}, "")
	_, logs, _ = snapshotTelemetry(sink)
	if len(logs) != 3 || logs[1].Name != "op_" || logs[1].Channel != "" || logs[2].Name != "application" {
		t.Fatalf("fallback names/channels wrong: %+v", logs)
	}

	capacity := newTelemetry(enabledEnv(testVars(), clock))
	for i := 0; i < 105; i++ {
		capacity.RecordLog("error", map[string]any{"function": "f"}, "")
	}
	_, logs, dropped := snapshotTelemetry(capacity)
	if len(logs) != 100 || dropped != 5 {
		t.Fatalf("log buffer bounds: logs=%d dropped=%d", len(logs), dropped)
	}
	if err := capacity.Close(context.Background()); err != nil {
		t.Fatalf("Close capacity: %v", err)
	}
	if err := sink.Close(context.Background()); err != nil {
		t.Fatalf("Close sink: %v", err)
	}
}

func TestFlushEnvelopeSuccessAndIdempotentClose(t *testing.T) {
	clock := &fakeClock{now: time.UnixMilli(1793100600123)}
	sink := newTelemetry(enabledEnv(testVars(), clock))
	client := &fakeEval{}
	attachEval(sink, client)

	sink.observeAt("worker", "batch_events", 7, "ok", "", clock.now.UnixMilli())
	sink.RecordLog("warn", map[string]any{"function": "fixture.run"}, "1234")
	if err := sink.Close(context.Background()); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := sink.Close(context.Background()); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	calls, scripts, keys, payloads := client.snapshot()
	if calls != 1 {
		t.Fatalf("Eval calls=%d, want 1", calls)
	}
	if scripts[0] != enqueueScript {
		t.Fatalf("script changed: %q", scripts[0])
	}
	if len(keys[0]) != 2 || keys[0][0] != telemetryInbox || keys[0][1] != telemetryOverflow {
		t.Fatalf("keys=%v", keys[0])
	}
	var envelope map[string]any
	if err := json.Unmarshal([]byte(payloads[0]), &envelope); err != nil {
		t.Fatalf("payload not JSON: %v", err)
	}
	if envelope["version"] != float64(1) || envelope["service"] != "cron" {
		t.Fatalf("envelope header wrong: %v", envelope)
	}
	if id, ok := envelope["id"].(string); !ok || !isUUIDLike(id) {
		t.Fatalf("envelope id wrong: %v", envelope["id"])
	}
	if instance, ok := envelope["instance"].(string); !ok || !isUUIDLike(instance) {
		t.Fatalf("envelope instance wrong: %v", envelope["instance"])
	}
	if envelope["id"] == envelope["instance"] {
		t.Fatalf("envelope id must be distinct from instance: %v", envelope["id"])
	}
	if envelope["at"] != float64(clock.now.UnixMilli()) {
		t.Fatalf("envelope at=%v, want %d", envelope["at"], clock.now.UnixMilli())
	}
	if spans, ok := envelope["spans"].([]any); !ok || len(spans) != 0 {
		t.Fatalf("spans must be empty array: %#v", envelope["spans"])
	}
	metrics, ok := envelope["metrics"].([]any)
	if !ok || len(metrics) != 1 {
		t.Fatalf("metrics=%#v", envelope["metrics"])
	}
	metric := metrics[0].(map[string]any)
	if metric["at"] != float64(1793100600000) || metric["kind"] != "worker" || metric["name"] != "batch_events" ||
		metric["channel"] != "" || metric["outcome"] != "ok" || metric["count"] != float64(1) ||
		metric["sum"] != float64(7) || metric["max"] != float64(7) {
		t.Fatalf("metric row wrong: %v", metric)
	}
	if histogram, ok := metric["histogram"].([]any); !ok || len(histogram) != 16 || histogram[2] != float64(1) {
		t.Fatalf("histogram wrong: %#v", metric["histogram"])
	}
	logs, ok := envelope["logs"].([]any)
	if !ok || len(logs) != 1 {
		t.Fatalf("logs=%#v", envelope["logs"])
	}
	logRow := logs[0].(map[string]any)
	if logRow["level"] != "warn" || logRow["name"] != "fixture.run" || logRow["channel"] != "1234" {
		t.Fatalf("log row wrong: %v", logRow)
	}
	if trace, ok := logRow["traceId"]; !ok || trace != nil {
		t.Fatalf("traceId must be null: %v", logRow["traceId"])
	}
	if fields, ok := logRow["fields"].(map[string]any); !ok || fields["function"] != "fixture.run" {
		t.Fatalf("log fields wrong: %v", logRow["fields"])
	}
}

func TestFlushBatchesAndRecursionSuppression(t *testing.T) {
	clock := &fakeClock{now: time.UnixMilli(10000)}
	sink := newTelemetry(enabledEnv(testVars(), clock))
	client := &fakeEval{}
	attachEval(sink, client)

	for i := 0; i < 237; i++ {
		sink.observeAt("worker", fmt.Sprintf("m%d", i), 1, "ok", "", 10000)
	}
	for i := 0; i < 63; i++ {
		sink.RecordLog("error", map[string]any{"function": "f"}, "")
	}
	if err := sink.Close(context.Background()); err != nil {
		t.Fatalf("Close: %v", err)
	}
	calls, _, _, payloads := client.snapshot()
	if calls != 3 {
		t.Fatalf("batch calls=%d, want 3", calls)
	}
	totalMetrics, totalLogs := 0, 0
	ids := make(map[string]bool)
	instance := ""
	for _, payload := range payloads {
		var envelope map[string]any
		if err := json.Unmarshal([]byte(payload), &envelope); err != nil {
			t.Fatalf("payload decode: %v", err)
		}
		id, ok := envelope["id"].(string)
		if !ok || !isUUIDLike(id) || ids[id] {
			t.Fatalf("batch id wrong or reused: %v", envelope["id"])
		}
		ids[id] = true
		batchInstance, ok := envelope["instance"].(string)
		if !ok || !isUUIDLike(batchInstance) {
			t.Fatalf("batch instance wrong: %v", envelope["instance"])
		}
		if instance == "" {
			instance = batchInstance
		} else if batchInstance != instance {
			t.Fatalf("batch instance changed: %q != %q", batchInstance, instance)
		}
		metrics := envelope["metrics"].([]any)
		logs := envelope["logs"].([]any)
		if len(metrics) > 100 || len(logs) > 25 {
			t.Fatalf("batch slice too large: metrics=%d logs=%d", len(metrics), len(logs))
		}
		totalMetrics += len(metrics)
		totalLogs += len(logs)
	}
	if totalMetrics != 237 || totalLogs != 63 {
		t.Fatalf("batched totals metrics=%d logs=%d", totalMetrics, totalLogs)
	}

}

func TestFlushKeepsUnrelatedObservationsLogsAndSpansDuringSend(t *testing.T) {
	clock := &fakeClock{now: time.UnixMilli(10000)}
	sink := newTelemetry(enabledEnv(testVars(), clock))
	client := &fakeEval{}
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	client.onEvalCtx = func(context.Context) {
		once.Do(func() {
			close(entered)
			<-release
		})
	}
	attachEval(sink, client)
	sink.observeAt("worker", "before_flush", 1, "ok", "", 10000)

	flushDone := make(chan error, 1)
	go func() { flushDone <- sink.flushOnce(context.Background()) }()
	<-entered

	// While the first flush is in flight, unrelated records must stay buffered.
	sink.observeAt("worker", "during_flush", 2, "ok", "", 10000)
	sink.RecordLog("error", map[string]any{"function": "during_log"}, "chan")
	ctx := platform.WithTrace(context.Background(), platform.Trace{
		TraceID: strings.Repeat("a", 32), SpanID: strings.Repeat("b", 16), Sampled: true, Channel: "chan",
	})
	sink.RecordSpan(ctx, platform.SpanEvent{At: 10000, Duration: 5, Kind: "cache", Name: "get", Outcome: "ok"})

	close(release)
	if err := <-flushDone; err != nil {
		t.Fatalf("flushOnce: %v", err)
	}
	rows, logs, dropped := snapshotTelemetry(sink)
	if findRow(rows, "worker", "during_flush", "ok") == nil || len(logs) != 1 || logs[0].Name != "during_log" {
		t.Fatalf("unrelated records during flush were dropped: rows=%+v logs=%+v", rows, logs)
	}
	spans, _ := snapshotSpans(sink)
	if dropped != 0 || len(spans) != 1 || spans[0].Name != "get" {
		t.Fatalf("concurrent records wrong: dropped=%d spans=%+v", dropped, spans)
	}
	if err := sink.Close(context.Background()); err != nil {
		t.Fatalf("Close: %v", err)
	}
	calls, _, _, payloads := client.snapshot()
	if calls != 2 {
		t.Fatalf("Eval calls=%d, want 2 (initial flush plus close drain)", calls)
	}
	if !strings.Contains(payloads[0], "before_flush") || !strings.Contains(payloads[1], "during_flush") ||
		!strings.Contains(payloads[1], "during_log") || !strings.Contains(payloads[1], "\"name\":\"get\"") {
		t.Fatalf("unexpected flush payloads: first=%s second=%s", payloads[0], payloads[1])
	}
}

func TestCloseDrainsRowsRecordedDuringInFlightFlush(t *testing.T) {
	clock := &fakeClock{now: time.UnixMilli(10000)}
	sink := newTelemetry(enabledEnv(testVars(), clock))
	client := &fakeEval{}
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	client.onEval = func() {
		once.Do(func() {
			close(entered)
			<-release
		})
	}
	attachEval(sink, client)
	sink.Observe("worker", "before_exit", 1, "ok", "")

	flushDone := make(chan error, 1)
	go func() { flushDone <- sink.flushOnce(context.Background()) }()
	<-entered

	// This row is recorded after the first flush took its snapshot and before
	// process cleanup starts; Close must flush it in a follow-up envelope.
	sink.Observe("worker", "during_exit", 2, "ok", "")
	closeDone := make(chan error, 1)
	go func() { closeDone <- sink.Close(context.Background()) }()
	<-sink.closedCh
	close(release)
	if err := <-flushDone; err != nil {
		t.Fatalf("in-flight flush: %v", err)
	}
	if err := <-closeDone; err != nil {
		t.Fatalf("Close drain: %v", err)
	}
	calls, _, _, payloads := client.snapshot()
	if calls != 2 {
		t.Fatalf("Eval calls=%d, want 2", calls)
	}
	if !strings.Contains(payloads[0], "before_exit") || strings.Contains(payloads[0], "during_exit") {
		t.Fatalf("first flush payload wrong: %s", payloads[0])
	}
	if !strings.Contains(payloads[1], "during_exit") {
		t.Fatalf("close drain payload missing during_exit: %s", payloads[1])
	}
	rows, _, dropped := snapshotTelemetry(sink)
	if len(rows) != 0 || dropped != 0 {
		t.Fatalf("drained sink retained/dropped rows: rows=%d dropped=%d", len(rows), dropped)
	}
}

func TestFlushMarksTelemetryOriginContextForCacheOperations(t *testing.T) {
	clock := &fakeClock{now: time.UnixMilli(10000)}
	sink := newTelemetry(enabledEnv(testVars(), clock))
	client := &fakeEval{}
	var loadOrigin, evalOrigin bool
	sink.loadClient = func(ctx context.Context) (telemetryCache, error) {
		loadOrigin = platform.IsTelemetryOrigin(ctx)
		return client, nil
	}
	client.onEvalCtx = func(ctx context.Context) {
		evalOrigin = platform.IsTelemetryOrigin(ctx)
	}
	sink.Observe("worker", "before", 1, "ok", "")
	if err := sink.Close(context.Background()); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if !loadOrigin || !evalOrigin {
		t.Fatalf("telemetry cache ctx origin: load=%v eval=%v, want true/true", loadOrigin, evalOrigin)
	}
	contexts := client.evalContexts()
	if len(contexts) != 1 || !platform.IsTelemetryOrigin(contexts[0]) {
		t.Fatalf("Eval did not receive telemetry-origin context: %+v", contexts)
	}
	if platform.IsTelemetryOrigin(context.Background()) {
		t.Fatal("plain context reported telemetry origin")
	}
}

func TestFlushFailuresDropBufferAndCloseIsBounded(t *testing.T) {
	clock := &fakeClock{now: time.UnixMilli(10000)}
	sink := newTelemetry(enabledEnv(testVars(), clock))
	client := &fakeEval{err: errors.New("redis down")}
	attachEval(sink, client)
	sink.Observe("worker", "fail", 1, "ok", "")
	sink.Observe("worker", "fail", 1, "ok", "")
	sink.RecordLog("error", map[string]any{"function": "f"}, "")
	ctx := platform.WithTrace(context.Background(), platform.Trace{
		TraceID: strings.Repeat("c", 32), SpanID: strings.Repeat("d", 16), Sampled: true,
	})
	sink.RecordSpan(ctx, platform.SpanEvent{At: 10000, Duration: 1, Kind: "cache", Name: "get", Outcome: "ok"})
	if err := sink.Close(context.Background()); err != nil {
		t.Fatalf("Close swallowed cache failure: %v", err)
	}
	rows, logs, dropped := snapshotTelemetry(sink)
	spans, _ := snapshotSpans(sink)
	if len(rows) != 0 || len(logs) != 0 || len(spans) != 0 || dropped != 4 {
		t.Fatalf("failure accounting: rows=%d logs=%d spans=%d dropped=%d", len(rows), len(logs), len(spans), dropped)
	}
	sink.Observe("worker", "after_close", 1, "ok", "")
	_, _, droppedAfter := snapshotTelemetry(sink)
	if droppedAfter != 4 {
		t.Fatalf("observe after Close mutated buffer: dropped=%d", droppedAfter)
	}

	loadFail := newTelemetry(enabledEnv(testVars(), clock))
	loadFail.loadClient = func(context.Context) (telemetryCache, error) {
		return nil, errors.New("connect failed")
	}
	loadFail.Observe("worker", "one", 1, "ok", "")
	if err := loadFail.Close(context.Background()); err != nil {
		t.Fatalf("Close swallowed connect failure: %v", err)
	}
	rows, logs, dropped = snapshotTelemetry(loadFail)
	if len(rows) != 0 || len(logs) != 0 || dropped != 1 {
		t.Fatalf("connect failure accounting: rows=%d logs=%d dropped=%d", len(rows), len(logs), dropped)
	}

	canceled := newTelemetry(enabledEnv(testVars(), clock))
	attachEval(canceled, &fakeEval{})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := canceled.Close(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Close canceled err=%v, want context.Canceled", err)
	}
}

type fakeRuntimeStats struct {
	mu                    sync.Mutex
	rss, heap, cpuSeconds float64
}

func (f *fakeRuntimeStats) sample() (uint64, uint64, float64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return uint64(f.rss), uint64(f.heap), f.cpuSeconds
}

func (f *fakeRuntimeStats) set(rss, heap, cpu float64) {
	f.mu.Lock()
	f.rss, f.heap, f.cpuSeconds = rss, heap, cpu
	f.mu.Unlock()
}

func TestRuntimeGaugesUseWorkerProcessName(t *testing.T) {
	clock := &fakeClock{now: time.Unix(100, 0)}
	sink := newTelemetry(enabledEnv(testVars(), clock))
	source := &fakeRuntimeStats{rss: 123456, heap: 789, cpuSeconds: 1}
	sink.runtimeStats = source
	base := time.Unix(100, 0)
	sink.sampleRuntimeAt(base)
	rows, _, _ := snapshotTelemetry(sink)
	for _, spec := range []struct {
		name  string
		value float64
	}{
		{"raid_analytics.worker.rss_bytes", 123456},
		{"raid_analytics.worker.heap_bytes", 789},
		{"raid_analytics.worker.cpu_cores", 0},
		{"raid_analytics.worker.telemetry_dropped", 0},
	} {
		row := findRow(rows, "runtime", spec.name, "ok")
		if row == nil || row.Sum != spec.value {
			t.Fatalf("runtime metric %s: %+v", spec.name, row)
		}
	}
	source.set(200000, 1000, 3)
	sink.sampleRuntimeAt(base.Add(2 * time.Second))
	rows, _, _ = snapshotTelemetry(sink)
	if row := findRow(rows, "runtime", "raid_analytics.worker.cpu_cores", "ok"); row == nil || row.Count != 2 || row.Sum != 1 || row.Max != 1 {
		t.Fatalf("cpu cores delta wrong: %+v", row)
	}
	if row := findRow(rows, "runtime", "raid_analytics.worker.rss_bytes", "ok"); row == nil || row.Count != 2 || row.Sum != 323456 || row.Max != 200000 {
		t.Fatalf("rss aggregation wrong: %+v", row)
	}

	nameCases := []struct {
		env  *platform.Env
		want string
	}{
		{&platform.Env{Name: "cron_supervisor", Prefix: "cron_index"}, "cron.index"},
		{&platform.Env{Name: "cron_supervisor", Prefix: "cron_supervisor"}, "cron.index"},
		{&platform.Env{Name: "raid-analytics", Prefix: "roulette_completion"}, "roulette_completion.worker"},
		{&platform.Env{Name: "roulette-actions", Prefix: "roulette-actions"}, "roulette-actions.worker"},
		{&platform.Env{Name: "activation-reminder", Prefix: "activation-reminder"}, "activation-reminder.worker"},
		{&platform.Env{Name: "roulette-actions"}, "roulette-actions.worker"},
		{&platform.Env{Name: "activation-reminder"}, "activation-reminder.worker"},
		{&platform.Env{Name: "stream-activity"}, "stream_activity.worker"},
		{&platform.Env{Name: "raid_analytics.worker"}, "raid_analytics.worker"},
		{&platform.Env{}, "unknown.worker"},
	}
	for _, tc := range nameCases {
		if got := processName(tc.env); got != tc.want {
			t.Fatalf("processName(%+v)=%q, want %q", tc.env, got, tc.want)
		}
	}
	for _, tc := range []struct {
		name   string
		prefix string
	}{
		{"roulette-actions", "roulette-actions"},
		{"activation-reminder", "activation-reminder"},
	} {
		hyphenClock := &fakeClock{now: time.Unix(100, 0)}
		hyphenEnv := &platform.Env{
			Name: tc.name, Prefix: tc.prefix,
			Vars: testVars(), Clock: hyphenClock,
		}
		hyphenSink := newTelemetry(hyphenEnv)
		hyphenSink.runtimeStats = &fakeRuntimeStats{rss: 10, heap: 20, cpuSeconds: 1}
		hyphenSink.sampleRuntimeAt(time.Unix(100, 0))
		hyphenRows, _, _ := snapshotTelemetry(hyphenSink)
		if row := findRow(hyphenRows, "runtime", tc.prefix+".worker.rss_bytes", "ok"); row == nil || row.Sum != 10 {
			t.Fatalf("hyphen runtime gauge %s missing: %+v", tc.name, hyphenRows)
		}
	}
	if rss, ok := parseStatmRSS("100 25 0 0 0 0 0\n", 4096); !ok || rss != 25*4096 {
		t.Fatalf("parseStatmRSS=%d,%v", rss, ok)
	}
	for _, bad := range []string{"", "100", "100 x", "100 18446744073709551616"} {
		if _, ok := parseStatmRSS(bad, 4096); ok {
			t.Fatalf("parseStatmRSS accepted %q", bad)
		}
	}
}

func TestDryRunDisablesTelemetryEntirely(t *testing.T) {
	for _, args := range [][]string{{"--dry-run"}, {"--once", "--dry-run"}} {
		cache := &countingCache{}
		clock := &fakeClock{now: time.UnixMilli(10000)}
		env := &platform.Env{
			Name: "roulette-actions", Prefix: "roulette-actions",
			Args: args, Vars: testVars(), Clock: clock, Cache: cache,
		}
		sink := newTelemetry(env)
		if sink.enabled {
			t.Fatalf("telemetry enabled with args %v", args)
		}
		ctx := platform.WithTrace(context.Background(), platform.Trace{
			TraceID: strings.Repeat("a", 32), SpanID: strings.Repeat("b", 16), Sampled: true, Channel: "chan",
		})
		sink.Observe("worker", "dry", 1, "ok", "")
		sink.Batch("roulette-actions", "batch", 2, time.Millisecond, true, map[string]float64{"x": 1})
		sink.Health("roulette-actions", map[string]any{"n": 1}, nil)
		sink.RecordLog("error", map[string]any{"function": "dry"}, "")
		sink.RecordLogContext(ctx, "error", map[string]any{"function": "dry"}, "chan")
		sink.RecordSpan(ctx, platform.SpanEvent{At: 1000, Duration: 2000, Kind: "cache", Name: "get", Outcome: "error"})
		if err := sink.Close(context.Background()); err != nil {
			t.Fatalf("Close dry-run: %v", err)
		}
		rows, logs, dropped := snapshotTelemetry(sink)
		spans, _ := snapshotSpans(sink)
		if len(rows) != 0 || len(logs) != 0 || len(spans) != 0 || dropped != 0 {
			t.Fatalf("dry-run telemetry retained data: rows=%d logs=%d spans=%d dropped=%d", len(rows), len(logs), len(spans), dropped)
		}
		if cache.count() != 0 {
			t.Fatalf("dry-run telemetry touched cache: %d", cache.count())
		}
		if nowCalls, afterCalls := clock.stats(); nowCalls != 0 || afterCalls != 0 {
			t.Fatalf("dry-run telemetry touched clock: now=%d after=%d", nowCalls, afterCalls)
		}
	}
}

func TestRecordSpanSamplingSlowErrorAndFields(t *testing.T) {
	clock := &fakeClock{now: time.UnixMilli(10000)}
	sink := newTelemetry(enabledEnv(testVars(), clock))
	client := &fakeEval{}
	attachEval(sink, client)
	parentSampled := platform.WithTrace(context.Background(), platform.Trace{
		TraceID: strings.Repeat("a", 32), SpanID: strings.Repeat("b", 16), Sampled: true, Channel: "chan",
	})
	parentUnsampled := platform.WithTrace(context.Background(), platform.Trace{
		TraceID: strings.Repeat("a", 32), SpanID: strings.Repeat("b", 16), Sampled: false, Channel: "chan",
	})

	// Unsampled fast span is not forwarded.
	sink.RecordSpan(parentUnsampled, platform.SpanEvent{At: 10000, Duration: 5, Kind: "cache", Name: "fast_ok", Outcome: "ok"})
	// Sampled fast span is forwarded and keeps its parent trace/span identity.
	sink.RecordSpan(parentSampled, platform.SpanEvent{At: 1111, Duration: 5, Kind: "cache", Name: "sampled_ok", Outcome: "ok"})
	// Unsampled slow span (>= 1000 ms) is forwarded as partial.
	sink.RecordSpan(parentUnsampled, platform.SpanEvent{At: 2222, Duration: 1000, Kind: "database", Name: "mongo.find", Outcome: "ok"})
	// Unsampled error span is forwarded as partial.
	sink.RecordSpan(parentUnsampled, platform.SpanEvent{At: 3333, Duration: 1, Kind: "cache", Name: "error_span", Outcome: "error"})
	// Explicit trace identity from the HTTP client.
	sink.RecordSpan(context.Background(), platform.SpanEvent{
		Trace:    platform.Trace{TraceID: strings.Repeat("c", 32), SpanID: strings.Repeat("d", 16), Sampled: true, Channel: "Streamer_1"},
		ParentID: strings.Repeat("b", 16),
		At:       5000, Duration: 12.5, Kind: "http_client", Name: "twitch GET", Outcome: "200", Channel: "Streamer_1",
	})
	// UTF-8 labels are truncated by runes, not UTF-16 code units; invalid channel is dropped.
	sink.RecordSpan(parentSampled, platform.SpanEvent{
		At: 6000, Duration: 1, Kind: "k😀", Name: strings.Repeat("😀", 120), Outcome: "o😀", Channel: "bad:channel",
	})
	// No parent context generates a trace; a slow span is forwarded even if unsampled.
	sink.RecordSpan(context.Background(), platform.SpanEvent{At: 7000, Duration: 1001, Kind: "cache", Name: "orphan_slow", Outcome: "ok"})

	spans, dropped := snapshotSpans(sink)
	if dropped != 0 || len(spans) != 6 {
		t.Fatalf("spans=%d dropped=%d, want 6/0: %+v", len(spans), dropped, spans)
	}
	byName := make(map[string]telemetrySpan, len(spans))
	for _, span := range spans {
		byName[span.Name] = span
	}
	if _, escaped := byName["fast_ok"]; escaped {
		t.Fatal("unsampled fast span was forwarded")
	}
	sampled := byName["sampled_ok"]
	if sampled.TraceID != strings.Repeat("a", 32) || !platform.ValidSpanID(sampled.SpanID) || sampled.SpanID == strings.Repeat("b", 16) ||
		sampled.ParentID == nil || *sampled.ParentID != strings.Repeat("b", 16) || !sampled.Sampled || sampled.Partial ||
		sampled.Channel != "chan" || sampled.At != 1111 || sampled.Duration != 5 || sampled.Kind != "cache" || sampled.Outcome != "ok" {
		t.Fatalf("sampled span wrong: %+v", sampled)
	}
	slow := byName["mongo.find"]
	if slow.Sampled || !slow.Partial || slow.Outcome != "ok" || slow.ParentID == nil || *slow.ParentID != strings.Repeat("b", 16) {
		t.Fatalf("slow unsampled span wrong: %+v", slow)
	}
	errSpan := byName["error_span"]
	if errSpan.Sampled || !errSpan.Partial || errSpan.Outcome != "error" {
		t.Fatalf("error unsampled span wrong: %+v", errSpan)
	}
	explicit := byName["twitch GET"]
	if explicit.TraceID != strings.Repeat("c", 32) || explicit.SpanID != strings.Repeat("d", 16) ||
		explicit.ParentID == nil || *explicit.ParentID != strings.Repeat("b", 16) || !explicit.Sampled || explicit.Partial ||
		explicit.At != 5000 || explicit.Duration != 12.5 || explicit.Kind != "http_client" || explicit.Outcome != "200" ||
		explicit.Channel != "Streamer_1" {
		t.Fatalf("explicit HTTP span wrong: %+v", explicit)
	}
	utfName := strings.Repeat("_", 100)
	utfSpan := byName[utfName]
	if !utf8.ValidString(utfSpan.Name) || utfSpan.Kind != "k_" || utfSpan.Outcome != "o_" || utfSpan.Channel != "" || len([]rune(utfSpan.Name)) != 100 {
		t.Fatalf("UTF-8 span cleaning wrong: %+v", utfSpan)
	}
	orphan := byName["orphan_slow"]
	if orphan.ParentID != nil || !platform.ValidTraceID(orphan.TraceID) || !platform.ValidSpanID(orphan.SpanID) ||
		orphan.Partial != !orphan.Sampled || orphan.Channel != "" {
		t.Fatalf("orphan span trace wrong: %+v", orphan)
	}
	if err := sink.Close(context.Background()); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func TestSpanEnvelopeBoundsBatchesAndTraceIDLogs(t *testing.T) {
	clock := &fakeClock{now: time.UnixMilli(1793100600123)}
	sink := newTelemetry(enabledEnv(testVars(), clock))
	client := &fakeEval{}
	attachEval(sink, client)
	ctx := platform.WithTrace(context.Background(), platform.Trace{
		TraceID: strings.Repeat("a", 32), SpanID: strings.Repeat("b", 16), Sampled: true, Channel: "chan_1",
	})
	for i := 0; i < 305; i++ {
		sink.RecordSpan(ctx, platform.SpanEvent{At: 1793100600000, Duration: 1, Kind: "cache", Name: fmt.Sprintf("s%d", i), Outcome: "ok"})
	}
	spans, dropped := snapshotSpans(sink)
	if len(spans) != 300 || dropped != 5 {
		t.Fatalf("span bounds spans=%d dropped=%d, want 300/5", len(spans), dropped)
	}
	sink.RecordLogContext(ctx, "error", map[string]any{
		"function": "test", "code": "E_TEST", "message": "private chat", "token": "secret-token",
	}, "")
	invalidCtx := platform.WithTrace(context.Background(), platform.Trace{
		TraceID: "user-secret-text", SpanID: strings.Repeat("b", 16), Sampled: true,
	})
	sink.RecordLogContext(invalidCtx, "warn", map[string]any{"function": "bad_trace"}, "explicit")
	sink.RecordLogContext(context.Background(), "fatal", map[string]any{"function": "plain"}, "")
	if err := sink.Close(context.Background()); err != nil {
		t.Fatalf("Close: %v", err)
	}
	calls, _, _, payloads := client.snapshot()
	if calls != 6 {
		t.Fatalf("Eval calls=%d, want 6 span batches", calls)
	}
	totalSpans := 0
	for _, payload := range payloads {
		for _, secret := range []string{"private chat", "secret-token", "user-secret-text"} {
			if strings.Contains(payload, secret) {
				t.Fatalf("telemetry payload leaked %q: %s", secret, payload)
			}
		}
		var envelope map[string]any
		if err := json.Unmarshal([]byte(payload), &envelope); err != nil {
			t.Fatalf("payload decode: %v", err)
		}
		spanRows, ok := envelope["spans"].([]any)
		if !ok || len(spanRows) > 50 {
			t.Fatalf("spans batch wrong: %#v", envelope["spans"])
		}
		totalSpans += len(spanRows)
	}
	if totalSpans != 300 {
		t.Fatalf("batched spans=%d, want 300", totalSpans)
	}

	// One focused envelope verifies span field names/types and log traceId.
	focus := newTelemetry(enabledEnv(testVars(), clock))
	focusClient := &fakeEval{}
	attachEval(focus, focusClient)
	focus.RecordSpan(ctx, platform.SpanEvent{At: 1793100600000, Duration: 12.5, Kind: "http_client", Name: "twitch GET", Outcome: "200"})
	focus.RecordLogContext(ctx, "error", map[string]any{"function": "test", "code": "E_TEST", "message": "private chat", "token": "secret-token"}, "")
	focus.RecordLogContext(invalidCtx, "warn", map[string]any{"function": "bad_trace"}, "explicit")
	focus.RecordLogContext(context.Background(), "fatal", map[string]any{"function": "plain"}, "")
	if err := focus.Close(context.Background()); err != nil {
		t.Fatalf("Close focus: %v", err)
	}
	_, _, _, focusPayloads := focusClient.snapshot()
	var envelope map[string]any
	if err := json.Unmarshal([]byte(focusPayloads[0]), &envelope); err != nil {
		t.Fatalf("focus payload decode: %v", err)
	}
	spanRows := envelope["spans"].([]any)
	if len(spanRows) != 1 {
		t.Fatalf("focus spans=%#v", spanRows)
	}
	spanRow := spanRows[0].(map[string]any)
	if spanRow["traceId"] != strings.Repeat("a", 32) || spanRow["sampled"] != true || spanRow["channel"] != "chan_1" ||
		spanRow["at"] != float64(1793100600000) || spanRow["duration"] != 12.5 || spanRow["kind"] != "http_client" ||
		spanRow["name"] != "twitch GET" || spanRow["outcome"] != "200" || spanRow["partial"] != false {
		t.Fatalf("span JSON fields wrong: %v", spanRow)
	}
	if !platform.ValidSpanID(spanRow["spanId"].(string)) || spanRow["spanId"] == strings.Repeat("b", 16) {
		t.Fatalf("span spanId wrong: %v", spanRow["spanId"])
	}
	if spanRow["parentId"] != strings.Repeat("b", 16) {
		t.Fatalf("span parentId wrong: %v", spanRow["parentId"])
	}
	logRows := envelope["logs"].([]any)
	if len(logRows) != 3 {
		t.Fatalf("focus logs=%#v", logRows)
	}
	firstLog := logRows[0].(map[string]any)
	if firstLog["traceId"] != strings.Repeat("a", 32) || firstLog["channel"] != "chan_1" {
		t.Fatalf("trace log wrong: %v", firstLog)
	}
	fields := firstLog["fields"].(map[string]any)
	if fields["function"] != "test" || fields["code"] != "E_TEST" || len(fields) != 2 {
		t.Fatalf("trace log fields wrong: %v", fields)
	}
	secondLog := logRows[1].(map[string]any)
	if trace, ok := secondLog["traceId"]; !ok || trace != nil || secondLog["channel"] != "explicit" {
		t.Fatalf("invalid traceId must stay null: %v", secondLog)
	}
	thirdLog := logRows[2].(map[string]any)
	if trace, ok := thirdLog["traceId"]; !ok || trace != nil {
		t.Fatalf("plain log traceId must be null: %v", thirdLog)
	}
}
