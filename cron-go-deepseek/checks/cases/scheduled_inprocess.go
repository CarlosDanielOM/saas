package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"sort"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/mongo"

	"dimacron/internal/platform"
)

// This file contains shared in-process integration fixtures. These checks call
// the native Go job entry points directly with isolated fakes over the lab's
// disposable Mongo/Redis instances. They are complementary to, and deliberately
// separate from, the compiled CLI black-box cases in the other scheduled files.

const scheduledInProcTimeout = 10 * time.Second

func scheduledInProcNow() time.Time {
	return time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
}

type scheduledInProcMongo struct {
	db *mongo.Database
}

func (m *scheduledInProcMongo) Database(ctx context.Context, _ string) (*mongo.Database, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	if m == nil || m.db == nil {
		return nil, fmt.Errorf("in-process fixture: mongo database is not configured")
	}
	return m.db, nil
}

type scheduledInProcCache struct {
	client redis.UniversalClient
}

func (c *scheduledInProcCache) Client(ctx context.Context, _ string) (redis.UniversalClient, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	if c == nil || c.client == nil {
		return nil, fmt.Errorf("in-process fixture: cache client is not configured")
	}
	return c.client, nil
}

type scheduledInProcClock struct {
	now time.Time
}

func (c *scheduledInProcClock) Now() time.Time {
	if c == nil {
		return scheduledInProcNow()
	}
	return c.now
}

func (c *scheduledInProcClock) After(time.Duration) <-chan time.Time {
	return make(chan time.Time)
}

func (c *scheduledInProcClock) Sleep(ctx context.Context, d time.Duration) error {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	return fmt.Errorf("in-process fixture: unexpected sleep %s", d)
}

type scheduledInProcLogEntry struct {
	Level       string
	Worker      string
	Message     string
	Destination string
	Platform    string
	ChannelID   string
	Fields      map[string]any
}

type scheduledInProcLogger struct {
	mu      sync.Mutex
	entries []scheduledInProcLogEntry
}

func (l *scheduledInProcLogger) Log(_ context.Context, level, worker, message string, fields map[string]any, opt platform.LogOptions) error {
	copied := make(map[string]any, len(fields))
	for key, value := range fields {
		copied[key] = value
	}
	entry := scheduledInProcLogEntry{
		Level:       level,
		Worker:      worker,
		Message:     message,
		Destination: opt.Destination,
		Platform:    opt.Platform,
		ChannelID:   opt.ChannelID,
		Fields:      copied,
	}
	l.mu.Lock()
	l.entries = append(l.entries, entry)
	l.mu.Unlock()
	return nil
}

func (l *scheduledInProcLogger) scheduledEntries() []scheduledInProcLogEntry {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]scheduledInProcLogEntry(nil), l.entries...)
}

func (l *scheduledInProcLogger) scheduledMatching(level, worker, message string) []scheduledInProcLogEntry {
	entries := l.scheduledEntries()
	out := make([]scheduledInProcLogEntry, 0)
	for _, entry := range entries {
		if entry.Level != level {
			continue
		}
		if worker != "" && entry.Worker != worker {
			continue
		}
		if entry.Message != message {
			continue
		}
		out = append(out, entry)
	}
	return out
}

func scheduledInProcRequireLog(c *scheduledCase, label string, logger *scheduledInProcLogger, level, worker, message string) scheduledInProcLogEntry {
	matches := logger.scheduledMatching(level, worker, message)
	if len(matches) == 0 {
		c.scheduledFail("in-process %s: missing log level=%s worker=%s message=%q in %+v", label, level, worker, message, logger.scheduledEntries())
	}
	return matches[0]
}

func scheduledInProcRequireNoLog(c *scheduledCase, label string, logger *scheduledInProcLogger, level, worker, message string) {
	if matches := logger.scheduledMatching(level, worker, message); len(matches) != 0 {
		c.scheduledFail("in-process %s: unexpected log level=%s worker=%s message=%q: %+v", label, level, worker, message, matches)
	}
}

func scheduledInProcRequireNoLogsAtLevel(c *scheduledCase, label string, logger *scheduledInProcLogger, levels ...string) {
	blocked := make(map[string]bool, len(levels))
	for _, level := range levels {
		blocked[level] = true
	}
	for _, entry := range logger.scheduledEntries() {
		if blocked[entry.Level] {
			c.scheduledFail("in-process %s: unexpected %s log: %+v", label, entry.Level, entry)
		}
	}
}

func scheduledInProcRequireLogString(c *scheduledCase, label string, entry scheduledInProcLogEntry, key, want string) {
	raw, ok := entry.Fields[key]
	if !ok {
		c.scheduledFail("in-process %s: log missing field %q: %+v", label, key, entry)
	}
	text, ok := raw.(string)
	if !ok {
		c.scheduledFail("in-process %s: log field %q is not a string: %#v", label, key, raw)
	}
	if text != want {
		c.scheduledFail("in-process %s: log field %q = %q want %q", label, key, text, want)
	}
}

func scheduledInProcRequireLogNumber(c *scheduledCase, label string, entry scheduledInProcLogEntry, key string, want float64) {
	raw, ok := entry.Fields[key]
	if !ok {
		c.scheduledFail("in-process %s: log missing field %q: %+v", label, key, entry)
	}
	var got float64
	switch typed := raw.(type) {
	case float64:
		got = typed
	case int:
		got = float64(typed)
	case int64:
		got = float64(typed)
	default:
		c.scheduledFail("in-process %s: log field %q is not numeric: %#v", label, key, raw)
	}
	if got != want {
		c.scheduledFail("in-process %s: log field %q = %v want %v", label, key, got, want)
	}
}

type scheduledInProcTwitchCall struct {
	Auth   platform.TwitchAuth
	Method string
	Path   string
	Query  url.Values
	Body   any
}

type scheduledInProcTwitchHandler func(context.Context, scheduledInProcTwitchCall) (platform.HelixResponse, error)

type scheduledInProcTwitch struct {
	mu      sync.Mutex
	calls   []scheduledInProcTwitchCall
	handler scheduledInProcTwitchHandler
}

func newScheduledInProcTwitch(handler scheduledInProcTwitchHandler) *scheduledInProcTwitch {
	return &scheduledInProcTwitch{handler: handler}
}

func (t *scheduledInProcTwitch) Helix(
	ctx context.Context,
	auth platform.TwitchAuth,
	method, path string,
	query url.Values,
	body any,
) (platform.HelixResponse, error) {
	call := scheduledInProcTwitchCall{
		Auth:   auth,
		Method: method,
		Path:   path,
		Query:  scheduledInProcCloneQuery(query),
		Body:   body,
	}
	t.mu.Lock()
	t.calls = append(t.calls, call)
	handler := t.handler
	t.mu.Unlock()
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return platform.HelixResponse{}, err
		}
	}
	if handler == nil {
		return platform.HelixResponse{}, fmt.Errorf("in-process fixture: no scripted Twitch response for %s %s", method, path)
	}
	return handler(ctx, call)
}

func (t *scheduledInProcTwitch) scheduledCalls() []scheduledInProcTwitchCall {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]scheduledInProcTwitchCall(nil), t.calls...)
}

func scheduledInProcCloneQuery(query url.Values) url.Values {
	if query == nil {
		return nil
	}
	out := make(url.Values, len(query))
	for key, values := range query {
		out[key] = append([]string(nil), values...)
	}
	return out
}

func scheduledInProcHelix(status int, body string) platform.HelixResponse {
	return platform.HelixResponse{Status: status, Body: []byte(body)}
}

type scheduledExpectedHelixCall struct {
	Auth   platform.TwitchAuth
	Method string
	Path   string
	Query  url.Values
	Body   any
}

func scheduledInProcCallsForPath(calls []scheduledInProcTwitchCall, path string) []scheduledInProcTwitchCall {
	out := make([]scheduledInProcTwitchCall, 0)
	for _, call := range calls {
		if call.Path == path {
			out = append(out, call)
		}
	}
	return out
}

func scheduledInProcRequireTwitchCalls(c *scheduledCase, label string, got []scheduledInProcTwitchCall, want []scheduledExpectedHelixCall) {
	if len(got) != len(want) {
		c.scheduledFail("in-process %s: Twitch call count=%d want=%d got=%+v", label, len(got), len(want), got)
	}
	for index := range want {
		if !scheduledInProcTwitchCallMatches(c, label, got[index], want[index]) {
			c.scheduledFail("in-process %s: Twitch call %d mismatch: got=%+v want=%+v", label, index, got[index], want[index])
		}
	}
}

func scheduledInProcRequireTwitchCallsAnyOrder(c *scheduledCase, label string, got []scheduledInProcTwitchCall, want []scheduledExpectedHelixCall) {
	if len(got) != len(want) {
		c.scheduledFail("in-process %s: Twitch call count=%d want=%d got=%+v", label, len(got), len(want), got)
	}
	used := make([]bool, len(got))
	for _, expected := range want {
		found := false
		for index, actual := range got {
			if used[index] {
				continue
			}
			if scheduledInProcTwitchCallMatches(c, label, actual, expected) {
				used[index] = true
				found = true
				break
			}
		}
		if !found {
			c.scheduledFail("in-process %s: missing Twitch call %+v in %+v", label, expected, got)
		}
	}
}

func scheduledInProcTwitchCallMatches(c *scheduledCase, label string, got scheduledInProcTwitchCall, want scheduledExpectedHelixCall) bool {
	if got.Auth != want.Auth || got.Method != want.Method || got.Path != want.Path {
		return false
	}
	if got.Query.Encode() != want.Query.Encode() {
		return false
	}
	gotBody, okGot := scheduledInProcJSONValue(c, label, got.Body)
	if !okGot {
		return false
	}
	wantBody, okWant := scheduledInProcJSONValue(c, label, want.Body)
	if !okWant {
		return false
	}
	return reflect.DeepEqual(gotBody, wantBody)
}

func scheduledInProcJSONValue(c *scheduledCase, label string, value any) (any, bool) {
	if value == nil {
		return nil, true
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		c.scheduledFail("in-process %s: marshal value %#v: %v", label, value, err)
		return nil, false
	}
	var decoded any
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		c.scheduledFail("in-process %s: unmarshal value %q: %v", label, encoded, err)
		return nil, false
	}
	return decoded, true
}

type scheduledInProcHTTPDoer struct {
	mu    sync.Mutex
	calls []string
}

func (d *scheduledInProcHTTPDoer) Do(req *http.Request) (*http.Response, error) {
	method, target := "", ""
	if req != nil {
		method = req.Method
		if req.URL != nil {
			target = req.URL.String()
		}
	}
	message := method + " " + target
	d.mu.Lock()
	d.calls = append(d.calls, message)
	d.mu.Unlock()
	return nil, fmt.Errorf("in-process fixture forbids HTTP request: %s", message)
}

func (d *scheduledInProcHTTPDoer) scheduledCallCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.calls)
}

func scheduledInProcRequireNoHTTP(c *scheduledCase, label string, doer *scheduledInProcHTTPDoer) {
	if count := doer.scheduledCallCount(); count != 0 {
		d := doer
		d.mu.Lock()
		calls := append([]string(nil), d.calls...)
		d.mu.Unlock()
		c.scheduledFail("in-process %s: unexpected HTTP Doer calls=%d %v", label, count, calls)
	}
}

func scheduledInProcEnv(
	c *scheduledCase,
	worker string,
	vars map[string]string,
	clock platform.Clock,
	twitch platform.Twitch,
	doer platform.Doer,
	logger platform.Logger,
) *platform.Env {
	copiedVars := make(map[string]string, len(vars))
	for key, value := range vars {
		copiedVars[key] = value
	}
	c.s.RememberEnvSecrets(copiedVars)
	return &platform.Env{
		Name:   worker,
		Args:   []string{"--once"},
		Vars:   platform.MapVars(copiedVars),
		Log:    logger,
		Clock:  clock,
		Mongo:  &scheduledInProcMongo{db: c.s.DB},
		Cache:  &scheduledInProcCache{client: c.s.Redis},
		HTTP:   doer,
		Twitch: twitch,
	}
}

func scheduledInProcRun(c *scheduledCase, label string, run func(context.Context) error) {
	ctx, cancel := context.WithTimeout(c.ctx, scheduledInProcTimeout)
	defer cancel()
	if err := run(ctx); err != nil {
		c.scheduledFail("in-process %s: run error: %v", label, err)
	}
}

func scheduledInProcRequireStringSet(c *scheduledCase, label string, got, want []string) {
	gotCopy := append([]string(nil), got...)
	wantCopy := append([]string(nil), want...)
	sort.Strings(gotCopy)
	sort.Strings(wantCopy)
	if !reflect.DeepEqual(gotCopy, wantCopy) {
		c.scheduledFail("in-process %s: string set got=%v want=%v", label, got, want)
	}
}

func scheduledInProcRequireStringMap(c *scheduledCase, label string, got, want map[string]string) {
	if !reflect.DeepEqual(got, want) {
		c.scheduledFail("in-process %s: map got=%v want=%v", label, got, want)
	}
}

func scheduledInProcPass(worker, name string) {
	fmt.Printf("in-process %s (not compiled CLI): %s ok\n", worker, name)
}
