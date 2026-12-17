package log

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/redis/go-redis/v9"

	"dimacron/internal/platform"
)

var neverClockTime = make(chan time.Time)

type testClock struct {
	mu         sync.Mutex
	now        time.Time
	nowCalls   int
	afterCalls int
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.nowCalls++
	return c.now
}

func (c *testClock) After(time.Duration) <-chan time.Time {
	c.mu.Lock()
	c.afterCalls++
	c.mu.Unlock()
	return neverClockTime
}

func (c *testClock) Sleep(ctx context.Context, _ time.Duration) error {
	if ctx == nil {
		return nil
	}
	return ctx.Err()
}

func (c *testClock) counts() (int, int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.nowCalls, c.afterCalls
}

type countingCache struct {
	mu      sync.Mutex
	calls   int
	callers []string
}

func (c *countingCache) Client(_ context.Context, caller string) (redis.UniversalClient, error) {
	c.mu.Lock()
	c.calls++
	c.callers = append(c.callers, caller)
	c.mu.Unlock()
	return nil, errors.New("cache offline")
}

func (c *countingCache) snapshot() (int, []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls, append([]string(nil), c.callers...)
}

type cacheRecord struct {
	key   string
	value string
	ttl   time.Duration
}

type captureCache struct {
	mu      sync.Mutex
	records []cacheRecord
	err     error
}

func (c *captureCache) Store(_ context.Context, key, value string, ttl time.Duration) error {
	c.mu.Lock()
	err := c.err
	if err == nil {
		c.records = append(c.records, cacheRecord{key: key, value: value, ttl: ttl})
	}
	c.mu.Unlock()
	return err
}

func (c *captureCache) all() []cacheRecord {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]cacheRecord(nil), c.records...)
}

func useCache(l *logger, cache *captureCache) {
	l.loadCache = func(context.Context) (cacheWriter, error) {
		return cache, nil
	}
}

func newTestLogger(t *testing.T, env *platform.Env) (*logger, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	if env == nil {
		env = &platform.Env{}
	}
	if env.Clock == nil {
		env.Clock = &testClock{now: time.UnixMilli(1793100600000)}
	}
	instance, ok := New(env).(*logger)
	if !ok {
		t.Fatal("New did not return *logger")
	}
	out := &bytes.Buffer{}
	errOut := &bytes.Buffer{}
	instance.stdout = out
	instance.stderr = errOut
	return instance, out, errOut
}

type errorWriter struct {
	err error
}

func (w errorWriter) Write([]byte) (int, error) { return 0, w.err }

type recordedLog struct {
	level   string
	data    map[string]any
	channel string
}

type recordingMetrics struct {
	mu    sync.Mutex
	calls []recordedLog
}

func (r *recordingMetrics) Observe(string, string, float64, string, string) {}

func (r *recordingMetrics) Batch(string, string, int, time.Duration, bool, map[string]float64) {}

func (r *recordingMetrics) Health(string, map[string]any, *time.Duration) {}

func (r *recordingMetrics) Close(context.Context) error { return nil }

func (r *recordingMetrics) RecordLog(level string, data map[string]any, channel string) {
	r.mu.Lock()
	r.calls = append(r.calls, recordedLog{level: level, data: data, channel: channel})
	r.mu.Unlock()
}

func (r *recordingMetrics) snapshot() []recordedLog {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]recordedLog(nil), r.calls...)
}

func decodeLine(t *testing.T, line string) map[string]any {
	t.Helper()
	var value map[string]any
	if err := json.Unmarshal([]byte(line), &value); err != nil {
		t.Fatalf("invalid JSON log line %q: %v", line, err)
	}
	return value
}

type lateLogCacheClient struct {
	redis.UniversalClient
	mu      sync.Mutex
	records []cacheRecord
}

func (c *lateLogCacheClient) Set(ctx context.Context, key string, value interface{}, expiration time.Duration) *redis.StatusCmd {
	cmd := redis.NewStatusCmd(ctx, "set", key, value, expiration)
	text, ok := value.(string)
	if !ok {
		cmd.SetErr(errors.New("cache value is not a string"))
		return cmd
	}
	c.mu.Lock()
	c.records = append(c.records, cacheRecord{key: key, value: text, ttl: expiration})
	c.mu.Unlock()
	cmd.SetVal("OK")
	return cmd
}

func (c *lateLogCacheClient) all() []cacheRecord {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]cacheRecord(nil), c.records...)
}

type lateLogCacheAdapter struct {
	mu      sync.Mutex
	client  redis.UniversalClient
	callers []string
}

func (a *lateLogCacheAdapter) Client(_ context.Context, caller string) (redis.UniversalClient, error) {
	a.mu.Lock()
	a.callers = append(a.callers, caller)
	client := a.client
	a.mu.Unlock()
	return client, nil
}

func (a *lateLogCacheAdapter) snapshotCallers() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.callers...)
}

func TestLoggerResolvesCacheAttachedAfterConstruction(t *testing.T) {
	clock := &testClock{now: time.UnixMilli(1793100600000)}
	env := &platform.Env{Clock: clock}
	instance, out, errOut := newTestLogger(t, env)
	if instance.loadCache == nil {
		t.Fatal("New did not install a lazy cache loader")
	}
	if errOut.Len() != 0 || out.Len() != 0 {
		t.Fatal("New performed log I/O")
	}

	client := &lateLogCacheClient{}
	adapter := &lateLogCacheAdapter{client: client}
	// Attach the process-wide cache client only after the logger adapter was
	// constructed, matching cmd/cron wiring and TypeScript module loading order.
	env.Cache = adapter
	err := instance.Log(context.Background(), "error", "w", "fallo ñandú 😀", map[string]any{
		"function": "fixture.run", "password": "TOPSECRET", "periodToken": "2026-W51",
	}, platform.LogOptions{})
	if err != nil {
		t.Fatalf("late-bound cache log error: %v", err)
	}
	records := client.all()
	if len(records) != 1 {
		t.Fatalf("late-bound cache records=%d, want 1", len(records))
	}
	if !strings.HasPrefix(records[0].key, "logger:twitch:global:error:") || records[0].ttl != 7*24*time.Hour {
		t.Fatalf("late-bound cache key/ttl wrong: key=%q ttl=%s", records[0].key, records[0].ttl)
	}
	if strings.Contains(records[0].value, "TOPSECRET") || !strings.Contains(records[0].value, `"periodToken":"2026-W51"`) {
		t.Fatalf("late-bound cache value redaction wrong: %s", records[0].value)
	}
	if callers := adapter.snapshotCallers(); len(callers) != 1 || callers[0] != "logger" {
		t.Fatalf("late-bound cache callers=%v, want [logger]", callers)
	}
	if !utf8.ValidString(records[0].value) || !utf8.ValidString(out.String()) || !utf8.ValidString(errOut.String()) {
		t.Fatal("late-bound log output is not valid UTF-8")
	}
	if errOut.Len() == 0 || out.Len() != 0 {
		t.Fatalf("late-bound error console stream wrong: stdout=%q stderr=%q", out.String(), errOut.String())
	}
}

func TestLoggerWithoutAttachedCacheReportsCacheFailure(t *testing.T) {
	instance, out, errOut := newTestLogger(t, &platform.Env{Clock: &testClock{now: time.UnixMilli(1793100600000)}})
	err := instance.Log(context.Background(), "info", "w", "m", nil, platform.LogOptions{})
	if !errors.Is(err, errCacheSink) {
		t.Fatalf("missing cache error = %v, want errCacheSink", err)
	}
	if out.Len() == 0 || errOut.Len() != 0 {
		t.Fatalf("missing cache still wrote console wrong: stdout=%q stderr=%q", out.String(), errOut.String())
	}
}

func TestNewIsLazyAndCacheOnlyOnCacheDestination(t *testing.T) {
	cache := &countingCache{}
	clock := &testClock{now: time.UnixMilli(1793100600000)}
	env := &platform.Env{Name: "x", Prefix: "x", Clock: clock, Cache: cache}
	instance, ok := New(env).(*logger)
	if !ok {
		t.Fatal("New did not return *logger")
	}
	out := &bytes.Buffer{}
	errOut := &bytes.Buffer{}
	instance.stdout = out
	instance.stderr = errOut

	if calls, _ := cache.snapshot(); calls != 0 {
		t.Fatalf("New performed cache I/O: %d calls", calls)
	}
	if nowCalls, afterCalls := clock.counts(); nowCalls != 0 || afterCalls != 0 {
		t.Fatalf("New touched clock: now=%d after=%d", nowCalls, afterCalls)
	}

	if err := instance.Log(context.Background(), "info", "w", "m", map[string]any{"attempt": 1}, platform.LogOptions{Destination: "console"}); err != nil {
		t.Fatalf("console log: %v", err)
	}
	if calls, _ := cache.snapshot(); calls != 0 {
		t.Fatalf("console destination touched cache: %d", calls)
	}
	if out.Len() == 0 || errOut.Len() != 0 {
		t.Fatalf("console stream wrong: stdout=%q stderr=%q", out.String(), errOut.String())
	}
	if nowCalls, _ := clock.counts(); nowCalls != 1 {
		t.Fatalf("clock calls=%d, want 1", nowCalls)
	}

	err := instance.Log(context.Background(), "error", "w", "m", nil, platform.LogOptions{})
	if err == nil {
		t.Fatal("default both destination should report cache failure")
	}
	calls, callers := cache.snapshot()
	if calls != 1 || len(callers) != 1 || callers[0] != "logger" {
		t.Fatalf("cache calls=%d callers=%v", calls, callers)
	}
	if strings.Count(out.String(), "\n") != 1 || strings.Count(errOut.String(), "\n") != 1 {
		t.Fatalf("partial failure must still write console: stdout=%q stderr=%q", out.String(), errOut.String())
	}
}

func TestLevelsDestinationsKeysTTLAndTimeSemantics(t *testing.T) {
	clock := &testClock{now: time.UnixMilli(1793100600000)}
	env := &platform.Env{Clock: clock}
	instance, out, errOut := newTestLogger(t, env)
	cache := &captureCache{}
	useCache(instance, cache)

	levels := []string{"trace", "debug", "info", "warn", "error", "fatal"}
	for _, level := range levels {
		err := instance.Log(context.Background(), level, "w", "m", map[string]any{"attempt": 2, "function": "fixture.run"}, platform.LogOptions{})
		if err != nil {
			t.Fatalf("%s log: %v", level, err)
		}
	}
	records := cache.all()
	if len(records) != len(levels) {
		t.Fatalf("cache records=%d, want %d", len(records), len(levels))
	}
	keyPattern := regexp.MustCompile(`^logger:twitch:global:(trace|debug|info|warn|error|fatal):1793100600000-[0-9a-z]{4}$`)
	for i, record := range records {
		if !keyPattern.MatchString(record.key) {
			t.Fatalf("key %d wrong: %q", i, record.key)
		}
		if !strings.HasPrefix(record.key, "logger:twitch:global:"+levels[i]+":") {
			t.Fatalf("key %d level wrong: %q", i, record.key)
		}
		if record.ttl != 7*24*time.Hour {
			t.Fatalf("ttl=%v, want 7 days", record.ttl)
		}
		var entry map[string]any
		if err := json.Unmarshal([]byte(record.value), &entry); err != nil {
			t.Fatalf("cache value JSON: %v", err)
		}
		if entry["timestamp"] != "10/27/2026, 11:30:00 AM" || entry["level"] != levels[i] || entry["platform"] != "twitch" {
			t.Fatalf("cache entry wrong: %v", entry)
		}
		if _, ok := entry["channelId"]; ok {
			t.Fatalf("default channelId must be omitted: %v", entry)
		}
		data := entry["data"].(map[string]any)
		if data["worker"] != "w" || data["message"] != "m" || data["attempt"] != float64(2) || data["function"] != "fixture.run" {
			t.Fatalf("cache data wrong: %v", data)
		}
	}

	stdoutLines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	stderrLines := strings.Split(strings.TrimSuffix(errOut.String(), "\n"), "\n")
	if len(stdoutLines) != 3 || len(stderrLines) != 3 {
		t.Fatalf("console streams: stdout=%d stderr=%d", len(stdoutLines), len(stderrLines))
	}
	for i, line := range stdoutLines {
		entry := decodeLine(t, line)
		if entry["level"] != levels[i] || entry["timestamp"] != "10/27/2026, 11:30:00 AM" || entry["platform"] != "twitch" {
			t.Fatalf("stdout entry wrong: %v", entry)
		}
		if _, ok := entry["channelId"]; ok {
			t.Fatalf("console default channelId must be omitted: %v", entry)
		}
	}
	for i, line := range stderrLines {
		entry := decodeLine(t, line)
		if entry["level"] != levels[i+3] {
			t.Fatalf("stderr entry wrong: %v", entry)
		}
	}

	custom, customOut, _ := newTestLogger(t, env)
	customCache := &captureCache{}
	useCache(custom, customCache)
	if err := custom.Log(context.Background(), "info", "w", "m", nil, platform.LogOptions{Platform: "kick", ChannelID: "owner-123"}); err != nil {
		t.Fatalf("custom log: %v", err)
	}
	customRecords := customCache.all()
	if len(customRecords) != 1 || !strings.HasPrefix(customRecords[0].key, "logger:kick:owner-123:info:") {
		t.Fatalf("custom key wrong: %+v", customRecords)
	}
	var customEntry map[string]any
	if err := json.Unmarshal([]byte(customRecords[0].value), &customEntry); err != nil {
		t.Fatalf("custom entry JSON: %v", err)
	}
	if customEntry["platform"] != "kick" || customEntry["channelId"] != "owner-123" {
		t.Fatalf("custom entry fields wrong: %v", customEntry)
	}
	if line := decodeLine(t, strings.TrimSuffix(customOut.String(), "\n")); line["channelId"] != "owner-123" || line["platform"] != "kick" {
		t.Fatalf("custom console entry wrong: %v", line)
	}

	cacheOnly, cacheOut, cacheErr := newTestLogger(t, env)
	cacheOnlyCache := &captureCache{}
	useCache(cacheOnly, cacheOnlyCache)
	if err := cacheOnly.Log(context.Background(), "debug", "w", "m", nil, platform.LogOptions{Destination: "cache", ChannelID: ""}); err != nil {
		t.Fatalf("cache-only log: %v", err)
	}
	if len(cacheOnlyCache.all()) != 1 || cacheOut.Len() != 0 || cacheErr.Len() != 0 {
		t.Fatalf("cache-only wrote console or skipped cache")
	}
	cacheOnlyEntry := decodeLineFromValue(t, cacheOnlyCache.all()[0].value)
	if _, ok := cacheOnlyEntry["channelId"]; ok {
		t.Fatal("empty Go channel omitted, not included")
	}

	consoleOnly, consoleOut, _ := newTestLogger(t, env)
	consoleOnly.loadCache = func(context.Context) (cacheWriter, error) {
		t.Fatal("console-only destination touched cache")
		return nil, nil
	}
	if err := consoleOnly.Log(context.Background(), "info", "w", "m", nil, platform.LogOptions{Destination: "console"}); err != nil {
		t.Fatalf("console-only log: %v", err)
	}
	if consoleOut.Len() == 0 {
		t.Fatal("console-only wrote nothing")
	}

	timestampCases := []struct {
		millis int64
		want   string
	}{
		{-1, "12/31/1969, 11:59:59 PM"},
		{0, "1/1/1970, 12:00:00 AM"},
		{43200000, "1/1/1970, 12:00:00 PM"},
		{1709164800000, "2/29/2024, 12:00:00 AM"},
		{1709208000000, "2/29/2024, 12:00:00 PM"},
		{1767225599000, "12/31/2025, 11:59:59 PM"},
		{1793100600000, "10/27/2026, 11:30:00 AM"},
	}
	for _, tc := range timestampCases {
		if got := formatTimestamp(time.UnixMilli(tc.millis)); got != tc.want {
			t.Fatalf("formatTimestamp(%d)=%q, want %q", tc.millis, got, tc.want)
		}
	}
	idPattern := regexp.MustCompile(`^1793100600000-[0-9a-z]{4}$`)
	if id := newLogID(time.UnixMilli(1793100600000)); !idPattern.MatchString(id) {
		t.Fatalf("log id wrong: %q", id)
	}
}

func decodeLineFromValue(t *testing.T, value string) map[string]any {
	t.Helper()
	var entry map[string]any
	if err := json.Unmarshal([]byte(value), &entry); err != nil {
		t.Fatalf("invalid JSON value %q: %v", value, err)
	}
	return entry
}

func TestUTF8PreservedAndBoundedRedaction(t *testing.T) {
	clock := &testClock{now: time.UnixMilli(1793100600000)}
	instance, out, errOut := newTestLogger(t, &platform.Env{Clock: clock})
	cache := &captureCache{}
	useCache(instance, cache)

	cycle := map[string]any{}
	cycle["self"] = cycle
	longEmoji := strings.Repeat("😀", 5000)
	fields := map[string]any{
		"data":         "é😀世界",
		"step":         "😀é",
		"password":     "TOPSECRET1",
		"access_token": "TOPSECRET2",
		"headers":      map[string]any{"Authorization": "Bearer TOPSECRET3"},
		"query":        "TOPSECRET4",
		"nested":       map[string]any{"token": "TOPSECRET5", "safe": "ok"},
		"long":         longEmoji,
		"cycle":        cycle,
	}
	if err := instance.Log(context.Background(), "info", "w", "héllo 😀 世界", fields, platform.LogOptions{}); err != nil {
		t.Fatalf("Log: %v", err)
	}
	records := cache.all()
	if len(records) != 1 {
		t.Fatalf("cache records=%d", len(records))
	}
	if strings.Contains(records[0].value, "TOPSECRET") || strings.Contains(out.String(), "TOPSECRET") || strings.Contains(errOut.String(), "TOPSECRET") {
		t.Fatalf("secret leaked: %s", records[0].value)
	}
	entry := decodeLineFromValue(t, records[0].value)
	data := entry["data"].(map[string]any)
	if data["message"] != "héllo 😀 世界" || data["data"] != "é😀世界" || data["step"] != "😀é" {
		t.Fatalf("UTF-8 values changed: %v", data)
	}
	for _, key := range []string{"password", "access_token", "headers", "query"} {
		if data[key] != "[redacted]" {
			t.Fatalf("%s not redacted: %v", key, data[key])
		}
	}
	nested := data["nested"].(map[string]any)
	if nested["token"] != "[redacted]" || nested["safe"] != "ok" {
		t.Fatalf("nested redaction wrong: %v", nested)
	}
	long := data["long"].(string)
	if !utf8.ValidString(long) || utf8.RuneCountInString(long) != maxStringRunes || long != strings.Repeat("😀", maxStringRunes) {
		t.Fatalf("long string bound wrong: runes=%d valid=%v", utf8.RuneCountInString(long), utf8.ValidString(long))
	}
	if len(records[0].value) > 200000 {
		t.Fatalf("cyclic payload not bounded: %d bytes", len(records[0].value))
	}
	consoleEntry := decodeLine(t, strings.TrimSuffix(out.String(), "\n"))
	consoleData := consoleEntry["data"].(map[string]any)
	if consoleData["password"] != "[redacted]" || consoleData["message"] != "héllo 😀 世界" {
		t.Fatalf("console sanitization wrong: %v", consoleData)
	}
}

func TestPeriodTokenAllowlistIsExactAndValidated(t *testing.T) {
	valid := []string{"2026-W01", "2026-W51", "2020-W53", "2026-01", "2026-12"}
	for _, token := range valid {
		out := sanitizeMap(map[string]any{
			"periodToken": token,
			"nested":      map[string]any{"periodToken": token},
			"strings":     map[string]string{"periodToken": token},
		}, 0)
		if out["periodToken"] != token {
			t.Fatalf("valid periodToken %q redacted: %#v", token, out["periodToken"])
		}
		nested := out["nested"].(map[string]any)
		if nested["periodToken"] != token {
			t.Fatalf("nested valid periodToken %q redacted: %#v", token, nested["periodToken"])
		}
		stringsMap := out["strings"].(map[string]any)
		if stringsMap["periodToken"] != token {
			t.Fatalf("map[string]string valid periodToken %q redacted: %#v", token, stringsMap["periodToken"])
		}
	}

	invalid := []string{
		"", "2026-W00", "2026-W54", "2026-W99", "2026-00", "2026-13",
		"2026-0a", "2026-W5x", "2026-W5", "2026-3", " 2026-W51", "2026-W51 ", "2026-W51\nsecret",
		"2026-W51:secret", "secret-token", "ñandú-漢字", "\xff",
	}
	for _, token := range invalid {
		out := sanitizeMap(map[string]any{"periodToken": token}, 0)
		if out["periodToken"] != "[redacted]" {
			t.Fatalf("invalid periodToken %q was not redacted: %#v", token, out["periodToken"])
		}
		outStrings := sanitizeValue(map[string]string{"periodToken": token}, 0).(map[string]any)
		if outStrings["periodToken"] != "[redacted]" {
			t.Fatalf("map[string]string invalid periodToken %q was not redacted: %#v", token, outStrings["periodToken"])
		}
	}
	for _, value := range []any{202651, 2026.03, true, nil, []any{"2026-W51"}, map[string]any{"periodToken": "2026-W51"}} {
		out := sanitizeMap(map[string]any{"periodToken": value}, 0)
		if out["periodToken"] != "[redacted]" {
			t.Fatalf("non-string periodToken %#v was not redacted: %#v", value, out["periodToken"])
		}
	}

	// The narrow exception never relaxes arbitrary token or token-like keys.
	fields := map[string]any{
		"periodToken":       "2026-W51",
		"token":             "secret-token",
		"access_token":      "secret-access",
		"refreshToken":      "secret-refresh",
		"period_token":      "2026-W51",
		"PeriodToken":       "2026-W51",
		"periodtoken":       "2026-W51",
		"otherPeriodToken":  "2026-W51",
		"myToken":           "secret-my",
		"periodTokenSecret": "secret-period",
		"safe":              "visible",
	}
	sanitized := sanitizeMap(fields, 0)
	if sanitized["periodToken"] != "2026-W51" {
		t.Fatalf("exact periodToken not preserved: %#v", sanitized["periodToken"])
	}
	for _, key := range []string{"token", "access_token", "refreshToken", "period_token", "PeriodToken", "periodtoken", "otherPeriodToken", "myToken", "periodTokenSecret"} {
		if sanitized[key] != "[redacted]" {
			t.Fatalf("sensitive key %q was not redacted: %#v", key, sanitized[key])
		}
	}
	if sanitized["safe"] != "visible" {
		t.Fatalf("unrelated safe field changed: %#v", sanitized["safe"])
	}
}

func TestSensitiveKeyNormalizationAndMalformedTruncation(t *testing.T) {
	if got := normalizeSensitiveKey(" Proxy.Authorization "); got != "proxyauthorization" {
		t.Fatalf("normalizeSensitiveKey = %q", got)
	}
	for _, key := range []string{
		"Authorization", "Proxy-Authorization", "Set.Cookie", "X API Key",
		"session.id", "access_token", "pass word", "refreshtoken",
	} {
		if !isSensitiveKey(key) {
			t.Fatalf("sensitive key %q was not redacted", key)
		}
	}
	for _, key := range []string{"safe_key", "channelID", "ñ😀"} {
		if isSensitiveKey(key) {
			t.Fatalf("non-sensitive key %q was redacted", key)
		}
	}
	malformed := strings.Repeat("\xff", maxStringRunes+10)
	got, ok := sanitizeValue(malformed, 0).(string)
	if !ok || len(got) != maxStringRunes || strings.Trim(got, "\xff") != "" {
		t.Fatalf("malformed truncation length = %d, ok=%v", len(got), ok)
	}
}

func TestCacheConsoleFailuresAndTelemetryRecorder(t *testing.T) {
	clock := &testClock{now: time.UnixMilli(1793100600000)}

	// Store failure: console still written, error returned.
	storeFail, out, _ := newTestLogger(t, &platform.Env{Clock: clock})
	failingCache := &captureCache{err: errors.New("store failed")}
	useCache(storeFail, failingCache)
	if err := storeFail.Log(context.Background(), "info", "w", "m", nil, platform.LogOptions{}); err == nil {
		t.Fatal("store failure returned nil error")
	}
	if out.Len() == 0 || len(failingCache.all()) != 0 {
		t.Fatalf("store failure behavior wrong: out=%q records=%d", out.String(), len(failingCache.all()))
	}

	// Load failure with cache-only destination returns error and no console output.
	loadFail, loadOut, loadErr := newTestLogger(t, &platform.Env{Clock: clock})
	loadFail.loadCache = func(context.Context) (cacheWriter, error) {
		return nil, errors.New("no cache")
	}
	if err := loadFail.Log(context.Background(), "warn", "w", "m", nil, platform.LogOptions{Destination: "cache"}); err == nil {
		t.Fatal("load failure returned nil")
	}
	if loadOut.Len() != 0 || loadErr.Len() != 0 {
		t.Fatal("cache-only failure wrote console")
	}

	// Console failure with both: cache write still happened, error returned.
	consoleFail, _, _ := newTestLogger(t, &platform.Env{Clock: clock})
	consoleFail.stdout = errorWriter{errors.New("write failed")}
	okCache := &captureCache{}
	useCache(consoleFail, okCache)
	if err := consoleFail.Log(context.Background(), "info", "w", "m", nil, platform.LogOptions{}); err == nil {
		t.Fatal("console failure returned nil")
	}
	if written := okCache.all(); len(written) != 1 {
		t.Fatalf("cache write skipped after console failure: %d", len(written))
	}

	recorder := &recordingMetrics{}
	withTelemetry, telOut, telErr := newTestLogger(t, &platform.Env{Clock: clock, Metrics: recorder})
	withTelemetry.loadCache = func(context.Context) (cacheWriter, error) {
		t.Fatal("console log unexpectedly touched cache")
		return nil, nil
	}
	err := withTelemetry.Log(context.Background(), "warn", "w", "msg", map[string]any{
		"attempt": 2, "function": "fixture", "password": "TOPSECRET",
	}, platform.LogOptions{Destination: "console", ChannelID: "owner-123"})
	if err != nil {
		t.Fatalf("telemetry log: %v", err)
	}
	calls := recorder.snapshot()
	if len(calls) != 1 || calls[0].level != "warn" || calls[0].channel != "owner-123" {
		t.Fatalf("telemetry recorder call wrong: %+v", calls)
	}
	if calls[0].data["worker"] != "w" || calls[0].data["message"] != "msg" || calls[0].data["password"] != "[redacted]" {
		t.Fatalf("telemetry data wrong: %v", calls[0].data)
	}
	if telOut.Len() != 0 || telErr.Len() == 0 {
		t.Fatalf("warn console stream wrong: stdout=%q stderr=%q", telOut.String(), telErr.String())
	}
}

type contextLogCall struct {
	ctx         context.Context
	trace       platform.Trace
	hasTrace    bool
	contextChan string
	level       string
	data        map[string]any
	channel     string
}

type preferenceMetrics struct {
	mu           sync.Mutex
	legacyCalls  int
	contextCalls []contextLogCall
}

func (m *preferenceMetrics) Observe(string, string, float64, string, string) {}

func (m *preferenceMetrics) Batch(string, string, int, time.Duration, bool, map[string]float64) {}

func (m *preferenceMetrics) Health(string, map[string]any, *time.Duration) {}

func (m *preferenceMetrics) Close(context.Context) error { return nil }

func (m *preferenceMetrics) RecordLog(level string, data map[string]any, channel string) {
	m.mu.Lock()
	m.legacyCalls++
	m.mu.Unlock()
}

func (m *preferenceMetrics) RecordLogContext(ctx context.Context, level string, data map[string]any, channel string) {
	trace, hasTrace := platform.TraceFromContext(ctx)
	dataCopy := make(map[string]any, len(data))
	for key, value := range data {
		dataCopy[key] = value
	}
	m.mu.Lock()
	m.contextCalls = append(m.contextCalls, contextLogCall{
		ctx:         ctx,
		trace:       trace,
		hasTrace:    hasTrace,
		contextChan: platform.ChannelFromContext(ctx),
		level:       level,
		data:        dataCopy,
		channel:     channel,
	})
	m.mu.Unlock()
}

func (m *preferenceMetrics) snapshot() (int, []contextLogCall) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.legacyCalls, append([]contextLogCall(nil), m.contextCalls...)
}

func TestContextLogRecorderReceivesCallerContextAndNoDoubleReporting(t *testing.T) {
	clock := &testClock{now: time.UnixMilli(1793100600000)}
	metrics := &preferenceMetrics{}
	instance, out, errOut := newTestLogger(t, &platform.Env{Clock: clock, Metrics: metrics})
	instance.loadCache = func(context.Context) (cacheWriter, error) {
		t.Fatal("console log unexpectedly touched cache")
		return nil, nil
	}

	trace := platform.Trace{
		TraceID: strings.Repeat("a", 32),
		SpanID:  strings.Repeat("b", 16),
		Sampled: true,
		Channel: "canal_1",
	}
	ctx := platform.WithTrace(context.Background(), trace)
	fields := map[string]any{
		"function": "fixture.run",
		"data":     "héllo 😀 世界",
		"password": "TOPSECRET",
	}
	err := instance.Log(ctx, "error", "w", "fallo 😀", fields, platform.LogOptions{
		Destination: "console",
		ChannelID:   "owner-123",
	})
	if err != nil {
		t.Fatalf("context log: %v", err)
	}
	legacyCalls, calls := metrics.snapshot()
	if legacyCalls != 0 {
		t.Fatalf("legacy RecordLog called %d times; context capability must not double-report", legacyCalls)
	}
	if len(calls) != 1 {
		t.Fatalf("context RecordLogContext calls=%d, want 1", len(calls))
	}
	call := calls[0]
	if call.ctx == nil || !call.hasTrace || call.trace != trace || call.contextChan != "canal_1" {
		t.Fatalf("caller context not forwarded intact: ctxNil=%v trace=%+v has=%v channel=%q", call.ctx == nil, call.trace, call.hasTrace, call.contextChan)
	}
	if call.level != "error" || call.channel != "owner-123" {
		t.Fatalf("recorder metadata wrong: level=%q channel=%q", call.level, call.channel)
	}
	if call.data["worker"] != "w" || call.data["message"] != "fallo 😀" || call.data["data"] != "héllo 😀 世界" || call.data["password"] != "[redacted]" {
		t.Fatalf("recorder payload wrong: %v", call.data)
	}
	if strings.Contains(out.String()+errOut.String(), "TOPSECRET") || errOut.Len() == 0 {
		t.Fatalf("console output wrong: stdout=%q stderr=%q", out.String(), errOut.String())
	}
}

func TestContextLogRecorderNilContextAndChannelFallbackAttribution(t *testing.T) {
	clock := &testClock{now: time.UnixMilli(1793100600000)}
	metrics := &preferenceMetrics{}
	instance, _, _ := newTestLogger(t, &platform.Env{Clock: clock, Metrics: metrics})
	instance.loadCache = func(context.Context) (cacheWriter, error) {
		t.Fatal("console log unexpectedly touched cache")
		return nil, nil
	}

	channelCtx := platform.WithChannel(context.Background(), "canal_2")
	for _, tc := range []struct {
		name        string
		ctx         context.Context
		channelOpt  string
		wantChannel string
		wantCtxChan string
	}{
		{name: "nil context", ctx: nil, channelOpt: "", wantChannel: "", wantCtxChan: ""},
		{name: "context channel fallback", ctx: channelCtx, channelOpt: "", wantChannel: "", wantCtxChan: "canal_2"},
		{name: "explicit channel wins", ctx: channelCtx, channelOpt: "owner-456", wantChannel: "owner-456", wantCtxChan: "canal_2"},
	} {
		err := instance.Log(tc.ctx, "warn", "w", "m", map[string]any{"function": "fixture"}, platform.LogOptions{
			Destination: "console",
			ChannelID:   tc.channelOpt,
		})
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
	}
	legacyCalls, calls := metrics.snapshot()
	if legacyCalls != 0 || len(calls) != 3 {
		t.Fatalf("recorder calls legacy=%d context=%d, want 0/3", legacyCalls, len(calls))
	}
	if calls[0].ctx == nil {
		t.Fatal("nil caller context was passed through instead of a safe context")
	}
	for i, want := range []struct {
		channel   string
		contextCh string
	}{
		{"", ""},
		{"", "canal_2"},
		{"owner-456", "canal_2"},
	} {
		if calls[i].channel != want.channel || calls[i].contextChan != want.contextCh {
			t.Fatalf("call %d channel=%q contextChannel=%q, want %q/%q", i, calls[i].channel, calls[i].contextChan, want.channel, want.contextCh)
		}
	}
}
