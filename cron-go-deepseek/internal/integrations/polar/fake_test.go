package polar

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"

	"dimacron/internal/platform"
)

type fakeClock struct {
	now    time.Time
	sleeps []time.Duration
}

func (f *fakeClock) Now() time.Time { return f.now }

func (f *fakeClock) After(d time.Duration) <-chan time.Time {
	return make(chan time.Time)
}

func (f *fakeClock) Sleep(_ context.Context, d time.Duration) error {
	f.sleeps = append(f.sleeps, d)
	f.now = f.now.Add(d)
	return nil
}

type loggedEntry struct {
	Level     string
	Worker    string
	Message   string
	Fields    map[string]any
	ChannelID string
}

type fakeLogger struct {
	entries []loggedEntry
}

func (l *fakeLogger) Log(_ context.Context, level, worker, message string, fields map[string]any, opt platform.LogOptions) error {
	copied := make(map[string]any, len(fields))
	for key, value := range fields {
		copied[key] = value
	}
	l.entries = append(l.entries, loggedEntry{
		Level:     level,
		Worker:    worker,
		Message:   message,
		Fields:    copied,
		ChannelID: opt.ChannelID,
	})
	return nil
}

type evalCall struct {
	Script string
	Keys   []string
	Args   []any
}

type fakeRedis struct {
	redis.UniversalClient
	mu        sync.Mutex
	strings   map[string]string
	lists     map[string][]string
	ttls      map[string]time.Duration
	evalCalls []evalCall
}

func newFakeRedis() *fakeRedis {
	return &fakeRedis{
		strings: map[string]string{},
		lists:   map[string][]string{},
		ttls:    map[string]time.Duration{},
	}
}

func (r *fakeRedis) Type(_ context.Context, key string) *redis.StatusCmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	status := "none"
	if _, ok := r.lists[key]; ok {
		status = "list"
	} else if _, ok := r.strings[key]; ok {
		status = "string"
	}
	return redis.NewStatusResult(status, nil)
}

func (r *fakeRedis) Get(_ context.Context, key string) *redis.StringCmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	value, ok := r.strings[key]
	if !ok {
		return redis.NewStringResult("", redis.Nil)
	}
	return redis.NewStringResult(value, nil)
}

func (r *fakeRedis) SetNX(_ context.Context, key string, value interface{}, expiration time.Duration) *redis.BoolCmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.strings[key]; ok {
		return redis.NewBoolResult(false, nil)
	}
	if _, ok := r.lists[key]; ok {
		return redis.NewBoolResult(false, nil)
	}
	r.strings[key] = fmt.Sprint(value)
	r.ttls[key] = expiration
	return redis.NewBoolResult(true, nil)
}

func (r *fakeRedis) Del(_ context.Context, keys ...string) *redis.IntCmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	var deleted int64
	for _, key := range keys {
		if _, ok := r.strings[key]; ok {
			delete(r.strings, key)
			delete(r.ttls, key)
			deleted++
		}
		if _, ok := r.lists[key]; ok {
			delete(r.lists, key)
			deleted++
		}
	}
	return redis.NewIntResult(deleted, nil)
}

func (r *fakeRedis) RPush(_ context.Context, key string, values ...interface{}) *redis.IntCmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.strings[key]; ok {
		return redis.NewIntResult(0, fmt.Errorf("WRONGTYPE key %s is a string", key))
	}
	list := r.lists[key]
	for _, value := range values {
		list = append(list, fmt.Sprint(value))
	}
	r.lists[key] = list
	return redis.NewIntResult(int64(len(list)), nil)
}

func (r *fakeRedis) LRange(_ context.Context, key string, start, stop int64) *redis.StringSliceCmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	list := r.lists[key]
	length := int64(len(list))
	if length == 0 {
		return redis.NewStringSliceResult([]string{}, nil)
	}
	if start < 0 {
		start = length + start
	}
	if stop < 0 {
		stop = length + stop
	}
	if start < 0 {
		start = 0
	}
	if stop >= length {
		stop = length - 1
	}
	if start > stop || start >= length {
		return redis.NewStringSliceResult([]string{}, nil)
	}
	out := append([]string(nil), list[start:stop+1]...)
	return redis.NewStringSliceResult(out, nil)
}

func (r *fakeRedis) LTrim(_ context.Context, key string, start, stop int64) *redis.StatusCmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	list, ok := r.lists[key]
	if !ok {
		return redis.NewStatusResult("OK", nil)
	}
	length := int64(len(list))
	if start < 0 {
		start = length + start
	}
	if stop < 0 {
		stop = length + stop
	}
	if start < 0 {
		start = 0
	}
	if stop >= length {
		stop = length - 1
	}
	if start > stop || start >= length || stop < 0 {
		delete(r.lists, key)
		return redis.NewStatusResult("OK", nil)
	}
	trimmed := append([]string(nil), list[start:stop+1]...)
	if len(trimmed) == 0 {
		delete(r.lists, key)
	} else {
		r.lists[key] = trimmed
	}
	return redis.NewStatusResult("OK", nil)
}

func (r *fakeRedis) Eval(ctx context.Context, script string, keys []string, args ...interface{}) *redis.Cmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.evalCalls = append(r.evalCalls, evalCall{Script: script, Keys: append([]string(nil), keys...), Args: append([]any(nil), args...)})
	cmd := redis.NewCmd(ctx)
	if !strings.Contains(script, "data.balance") || len(keys) < 4 || len(args) < 5 {
		cmd.SetVal(int64(0))
		return cmd
	}
	ttlSeconds, _ := strconv.ParseInt(fmt.Sprint(args[3]), 10, 64)
	ttl := time.Duration(ttlSeconds) * time.Second
	if fmt.Sprint(args[4]) == "1" {
		if _, exists := r.strings[keys[3]]; exists {
			cmd.SetVal(int64(2))
			return cmd
		}
		r.strings[keys[3]] = "1"
		r.ttls[keys[3]] = ttl
	}
	raw, exists := r.strings[keys[0]]
	if !exists {
		cmd.SetVal(int64(0))
		return cmd
	}
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.UseNumber()
	var data map[string]any
	if err := decoder.Decode(&data); err != nil || data == nil {
		cmd.SetVal(int64(0))
		return cmd
	}
	version, versionErr := strconv.ParseFloat(fmt.Sprint(data["version"]), 64)
	wantVersion, wantVersionErr := strconv.ParseFloat(fmt.Sprint(args[2]), 64)
	if versionErr != nil || wantVersionErr != nil || version != wantVersion {
		cmd.SetVal(int64(0))
		return cmd
	}
	if available, ok := data["available"].(bool); ok && !available {
		cmd.SetVal(int64(0))
		return cmd
	}
	creditValue, creditErr := strconv.ParseFloat(fmt.Sprint(args[0]), 64)
	if creditErr != nil {
		creditValue = 0
	}
	consumed := math.Max(0, math.Ceil(creditValue))
	if consumed == 0 {
		cmd.SetVal(int64(0))
		return cmd
	}
	number := func(key string) float64 {
		value, err := strconv.ParseFloat(fmt.Sprint(data[key]), 64)
		if err != nil || math.IsNaN(value) || math.IsInf(value, 0) {
			return 0
		}
		return value
	}
	balance := number("balance") - consumed
	data["used"] = math.Max(0, number("used")+consumed)
	data["balance"] = balance
	data["updatedAt"] = fmt.Sprint(args[1])
	if balance <= 0 {
		data["status"] = "exhausted"
	} else {
		data["status"] = "available"
	}
	encoded, err := json.Marshal(data)
	if err != nil {
		cmd.SetVal(int64(0))
		return cmd
	}
	r.strings[keys[0]] = string(encoded)
	r.ttls[keys[0]] = ttl
	if balance <= 0 {
		r.strings[keys[1]] = "true"
		r.strings[keys[2]] = "true"
		cmd.SetVal(int64(1))
		return cmd
	}
	cmd.SetVal(int64(3))
	return cmd
}

type fakeCache struct {
	client  redis.UniversalClient
	callers []string
	err     error
}

func (c *fakeCache) Client(_ context.Context, caller string) (redis.UniversalClient, error) {
	c.callers = append(c.callers, caller)
	if c.err != nil {
		return nil, c.err
	}
	return c.client, nil
}

type httpCall struct {
	Method      string
	URL         string
	Auth        string
	ContentType string
	Accept      string
	Body        []byte
}

type fakeHTTP struct {
	mu      sync.Mutex
	calls   []httpCall
	handler func(call httpCall) (int, string, error)
}

func (h *fakeHTTP) Do(req *http.Request) (*http.Response, error) {
	var body []byte
	if req.Body != nil {
		body, _ = io.ReadAll(req.Body)
		req.Body.Close()
	}
	call := httpCall{
		Method:      req.Method,
		URL:         req.URL.String(),
		Auth:        req.Header.Get("Authorization"),
		ContentType: req.Header.Get("Content-Type"),
		Accept:      req.Header.Get("Accept"),
		Body:        body,
	}
	h.mu.Lock()
	h.calls = append(h.calls, call)
	handler := h.handler
	h.mu.Unlock()
	if handler == nil {
		return nil, fmt.Errorf("unexpected HTTP request %s %s", req.Method, req.URL.String())
	}
	status, responseBody, err := handler(call)
	if err != nil {
		return nil, err
	}
	return &http.Response{
		StatusCode: status,
		Body:       io.NopCloser(strings.NewReader(responseBody)),
		Header:     make(http.Header),
	}, nil
}

func (h *fakeHTTP) setHandler(handler func(call httpCall) (int, string, error)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.handler = handler
}

func (h *fakeHTTP) recorded() []httpCall {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]httpCall(nil), h.calls...)
}

func testEnv(vars platform.MapVars, cache *fakeCache, httpClient *fakeHTTP, clock *fakeClock, logger *fakeLogger) *platform.Env {
	return &platform.Env{
		Vars:  vars,
		Log:   logger,
		Clock: clock,
		Cache: cache,
		HTTP:  httpClient,
	}
}

func defaultTestEnv() (*platform.Env, *fakeRedis, *fakeHTTP, *fakeClock, *fakeLogger) {
	redisClient := newFakeRedis()
	cache := &fakeCache{client: redisClient}
	httpClient := &fakeHTTP{}
	clock := &fakeClock{now: time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)}
	logger := &fakeLogger{}
	vars := platform.MapVars{
		"POLARSH_OAT":          "test-token",
		"POLARSH_API_BASE_URL": "http://polar.test",
		"OPENROUTER_API_KEY":   "openrouter-key",
	}
	env := testEnv(vars, cache, httpClient, clock, logger)
	return env, redisClient, httpClient, clock, logger
}
