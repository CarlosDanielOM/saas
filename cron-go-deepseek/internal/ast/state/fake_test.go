package state

import (
	"context"
	"net/url"
	"sync"
	"time"

	"dimacron/internal/platform"
)

type fakeClock struct {
	mu    sync.Mutex
	now   time.Time
	slept []time.Duration
}

func newFakeClock() *fakeClock {
	return &fakeClock{now: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) After(d time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	ch <- c.Now().Add(d)
	return ch
}

func (c *fakeClock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.slept = append(c.slept, d)
	c.mu.Unlock()
	return nil
}

func (c *fakeClock) sleepCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.slept)
}

type cacheCall struct {
	op     string
	caller string
	key    string
	value  string
	ttl    time.Duration
}

type evalCall struct {
	caller string
	script string
	keys   []string
	args   []string
}

type fakeCache struct {
	mu sync.Mutex

	data      map[string]string
	ttls      map[string]time.Duration
	calls     []cacheCall
	evalCalls []evalCall

	getErr    error
	setErr    error
	delErr    error
	existsErr error
	setNXErr  error
	evalErr   error

	setNXAttempts int
	afterSetNX    func(key, value string)
}

func newFakeCache() *fakeCache {
	return &fakeCache{
		data: make(map[string]string),
		ttls: make(map[string]time.Duration),
	}
}

func (c *fakeCache) Get(ctx context.Context, caller, key string) (string, bool, error) {
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, cacheCall{op: "get", caller: caller, key: key})
	if c.getErr != nil {
		return "", false, c.getErr
	}
	value, ok := c.data[key]
	return value, ok, nil
}

func (c *fakeCache) Set(ctx context.Context, caller, key, value string, ttl time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, cacheCall{op: "set", caller: caller, key: key, value: value, ttl: ttl})
	if c.setErr != nil {
		return c.setErr
	}
	c.data[key] = value
	c.ttls[key] = ttl
	return nil
}

func (c *fakeCache) Del(ctx context.Context, caller, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, cacheCall{op: "del", caller: caller, key: key})
	if c.delErr != nil {
		return c.delErr
	}
	delete(c.data, key)
	delete(c.ttls, key)
	return nil
}

func (c *fakeCache) Exists(ctx context.Context, caller, key string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, cacheCall{op: "exists", caller: caller, key: key})
	if c.existsErr != nil {
		return false, c.existsErr
	}
	_, ok := c.data[key]
	return ok, nil
}

func (c *fakeCache) SetNX(ctx context.Context, caller, key, value string, ttl time.Duration) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	c.mu.Lock()
	c.calls = append(c.calls, cacheCall{op: "setnx", caller: caller, key: key, value: value, ttl: ttl})
	c.setNXAttempts++
	if c.setNXErr != nil {
		err := c.setNXErr
		c.mu.Unlock()
		return false, err
	}
	if _, exists := c.data[key]; exists {
		c.mu.Unlock()
		return false, nil
	}
	c.data[key] = value
	c.ttls[key] = ttl
	hook := c.afterSetNX
	c.mu.Unlock()
	if hook != nil {
		hook(key, value)
	}
	return true, nil
}

func (c *fakeCache) Eval(ctx context.Context, caller, script string, keys []string, args ...string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.evalCalls = append(c.evalCalls, evalCall{
		caller: caller,
		script: script,
		keys:   append([]string(nil), keys...),
		args:   append([]string(nil), args...),
	})
	if c.evalErr != nil {
		return c.evalErr
	}
	if script == quotaReleaseScript && len(keys) == 1 && len(args) == 1 {
		if c.data[keys[0]] == args[0] {
			delete(c.data, keys[0])
			delete(c.ttls, keys[0])
		}
	}
	return nil
}

func (c *fakeCache) value(key string) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	value, ok := c.data[key]
	return value, ok
}

func (c *fakeCache) setData(key, value string) {
	c.mu.Lock()
	c.data[key] = value
	c.mu.Unlock()
}

func (c *fakeCache) callsOf(op string) []cacheCall {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]cacheCall, 0)
	for _, call := range c.calls {
		if call.op == op {
			out = append(out, call)
		}
	}
	return out
}

func (c *fakeCache) evals() []evalCall {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]evalCall, len(c.evalCalls))
	copy(out, c.evalCalls)
	return out
}

type writeCall struct {
	channelID    string
	userID       string
	name         string
	value        string
	upsert       bool
	tightTimeout bool
	now          time.Time
}

type unsetCall struct {
	channelID string
	userID    string
	name      string
	now       time.Time
}

type activeCall struct {
	channelID string
	viewer    bool
	name      string
}

type fakeWriteResult struct {
	matched bool
	err     error
}

type fakeRepo struct {
	mu sync.Mutex

	global         map[string]string
	legacy         map[string]string
	legacyExists   map[string]bool
	activeNames    []string
	writeResults   []fakeWriteResult
	writeErr       error
	tightTimeouts  []bool
	readErr        error
	legacyReadErr  error
	legacyExistErr error
	unsetErr       error
	activeErr      error
	writeCalls     []writeCall
	unsetCalls     []unsetCall
	activeCalls    []activeCall
	activeHook     func(context.Context, string, bool, string) error
	writeHook      func(context.Context, writeCall) (bool, error)
}

func newFakeRepo() *fakeRepo {
	return &fakeRepo{
		global:       make(map[string]string),
		legacy:       make(map[string]string),
		legacyExists: make(map[string]bool),
	}
}

func variableMapKey(channelID, userID, name string) string {
	return channelID + "\x00" + userID + "\x00" + name
}

func (r *fakeRepo) ReadGlobal(ctx context.Context, channelID, userID, name string) (string, bool, error) {
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.readErr != nil {
		return "", false, r.readErr
	}
	value, ok := r.global[variableMapKey(channelID, userID, name)]
	return value, ok, nil
}

func (r *fakeRepo) ReadLegacy(ctx context.Context, channelID, userID, name string) (string, bool, error) {
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.legacyReadErr != nil {
		return "", false, r.legacyReadErr
	}
	value, ok := r.legacy[variableMapKey(channelID, userID, name)]
	return value, ok, nil
}

func (r *fakeRepo) LegacyFieldExists(ctx context.Context, channelID, userID, name string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.legacyExistErr != nil {
		return false, r.legacyExistErr
	}
	return r.legacyExists[variableMapKey(channelID, userID, name)], nil
}

func (r *fakeRepo) WriteField(
	ctx context.Context,
	channelID, userID, name, value string,
	upsert, tightTimeout bool,
	now time.Time,
) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	call := writeCall{
		channelID:    channelID,
		userID:       userID,
		name:         name,
		value:        value,
		upsert:       upsert,
		tightTimeout: tightTimeout,
		now:          now,
	}
	r.mu.Lock()
	r.writeCalls = append(r.writeCalls, call)
	r.tightTimeouts = append(r.tightTimeouts, tightTimeout)
	var result *fakeWriteResult
	if len(r.writeResults) > 0 {
		item := r.writeResults[0]
		r.writeResults = r.writeResults[1:]
		result = &item
	}
	hook := r.writeHook
	writeErr := r.writeErr
	r.mu.Unlock()

	if hook != nil {
		return hook(ctx, call)
	}
	if result != nil {
		return result.matched, result.err
	}
	if writeErr != nil {
		return false, writeErr
	}
	return true, nil
}

func (r *fakeRepo) UnsetField(ctx context.Context, channelID, userID, name string, now time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.unsetCalls = append(r.unsetCalls, unsetCall{
		channelID: channelID,
		userID:    userID,
		name:      name,
		now:       now,
	})
	return r.unsetErr
}

func (r *fakeRepo) ActiveNames(ctx context.Context, channelID string, viewer bool, name string) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r.mu.Lock()
	r.activeCalls = append(r.activeCalls, activeCall{channelID: channelID, viewer: viewer, name: name})
	hook := r.activeHook
	activeErr := r.activeErr
	names := append([]string(nil), r.activeNames...)
	r.mu.Unlock()
	if hook != nil {
		if err := hook(ctx, channelID, viewer, name); err != nil {
			return nil, err
		}
	}
	if activeErr != nil {
		return nil, activeErr
	}
	return names, nil
}

type helixCall struct {
	auth   platform.TwitchAuth
	method string
	path   string
	query  url.Values
	body   any
}

type fakeTwitch struct {
	mu    sync.Mutex
	calls []helixCall
	resp  platform.HelixResponse
	err   error
	fn    func(context.Context, helixCall) (platform.HelixResponse, error)
}

func (t *fakeTwitch) Helix(
	ctx context.Context,
	auth platform.TwitchAuth,
	method, path string,
	query url.Values,
	body any,
) (platform.HelixResponse, error) {
	call := helixCall{
		auth:   auth,
		method: method,
		path:   path,
		query:  cloneQuery(query),
		body:   body,
	}
	t.mu.Lock()
	t.calls = append(t.calls, call)
	fn := t.fn
	resp := t.resp
	err := t.err
	t.mu.Unlock()
	if fn != nil {
		return fn(ctx, call)
	}
	return resp, err
}

func cloneQuery(q url.Values) url.Values {
	out := make(url.Values, len(q))
	for key, values := range q {
		out[key] = append([]string(nil), values...)
	}
	return out
}

func (t *fakeTwitch) recorded() []helixCall {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]helixCall, len(t.calls))
	copy(out, t.calls)
	return out
}
