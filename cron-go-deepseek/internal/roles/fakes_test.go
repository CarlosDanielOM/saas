package roles

import (
	"context"
	"errors"
	"net/url"
	"sort"
	"sync"
	"time"

	twitchclient "dimacron/internal/integrations/twitch"
	"dimacron/internal/platform"
)

type cacheOp struct {
	name string
	key  string
	args []string
	ttl  time.Duration
}

type fakeCache struct {
	mu          sync.Mutex
	values      map[string]string
	lists       map[string][]string
	sets        map[string]map[string]bool
	hashes      map[string]map[string]string
	ops         []cacheOp
	opTTL       map[string]time.Duration
	getErr      error
	setErr      error
	delErr      error
	rpushErr    error
	expireErr   error
	lrangeErr   error
	sremErr     error
	smembersErr error
	hgetallErr  error
	hdelErr     error
}

func newFakeCache() *fakeCache {
	return &fakeCache{
		values: make(map[string]string),
		lists:  make(map[string][]string),
		sets:   make(map[string]map[string]bool),
		hashes: make(map[string]map[string]string),
		opTTL:  make(map[string]time.Duration),
	}
}

func (c *fakeCache) record(op cacheOp) {
	c.ops = append(c.ops, op)
}

func (c *fakeCache) Get(_ context.Context, key string) (string, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.record(cacheOp{name: "get", key: key})
	if c.getErr != nil {
		return "", false, c.getErr
	}
	value, ok := c.values[key]
	return value, ok, nil
}

func (c *fakeCache) Set(_ context.Context, key, value string, ttl time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.record(cacheOp{name: "set", key: key, args: []string{value}, ttl: ttl})
	if c.setErr != nil {
		return c.setErr
	}
	c.values[key] = value
	c.opTTL["set:"+key] = ttl
	return nil
}

func (c *fakeCache) Del(_ context.Context, key string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.record(cacheOp{name: "del", key: key})
	if c.delErr != nil {
		return c.delErr
	}
	delete(c.values, key)
	delete(c.lists, key)
	return nil
}

func (c *fakeCache) RPush(_ context.Context, key, value string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.record(cacheOp{name: "rpush", key: key, args: []string{value}})
	if c.rpushErr != nil {
		return c.rpushErr
	}
	c.lists[key] = append(c.lists[key], value)
	return nil
}

func (c *fakeCache) Expire(_ context.Context, key string, ttl time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.record(cacheOp{name: "expire", key: key, ttl: ttl})
	if c.expireErr != nil {
		return c.expireErr
	}
	c.opTTL["expire:"+key] = ttl
	return nil
}

func (c *fakeCache) LRange(_ context.Context, key string) ([]string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.record(cacheOp{name: "lrange", key: key})
	if c.lrangeErr != nil {
		return nil, c.lrangeErr
	}
	return append([]string(nil), c.lists[key]...), nil
}

func (c *fakeCache) SRem(_ context.Context, key string, members ...string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.record(cacheOp{name: "srem", key: key, args: append([]string(nil), members...)})
	if c.sremErr != nil {
		return c.sremErr
	}
	set := c.sets[key]
	if set == nil {
		return nil
	}
	for _, member := range members {
		delete(set, member)
	}
	return nil
}

func (c *fakeCache) SMembers(_ context.Context, key string) ([]string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.record(cacheOp{name: "smembers", key: key})
	if c.smembersErr != nil {
		return nil, c.smembersErr
	}
	out := make([]string, 0, len(c.sets[key]))
	for member := range c.sets[key] {
		out = append(out, member)
	}
	sort.Strings(out)
	return out, nil
}

func (c *fakeCache) HGetAll(_ context.Context, key string) (map[string]string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.record(cacheOp{name: "hgetall", key: key})
	if c.hgetallErr != nil {
		return nil, c.hgetallErr
	}
	out := make(map[string]string, len(c.hashes[key]))
	for field, value := range c.hashes[key] {
		out[field] = value
	}
	return out, nil
}

func (c *fakeCache) HDel(_ context.Context, key string, fields ...string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.record(cacheOp{name: "hdel", key: key, args: append([]string(nil), fields...)})
	if c.hdelErr != nil {
		return c.hdelErr
	}
	hash := c.hashes[key]
	for _, field := range fields {
		delete(hash, field)
	}
	return nil
}

func (c *fakeCache) operations() []cacheOp {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]cacheOp(nil), c.ops...)
}

type twitchCall struct {
	auth   platform.TwitchAuth
	method string
	path   string
	query  url.Values
	body   any
}

type fakeTwitch struct {
	mu      sync.Mutex
	calls   []twitchCall
	options []twitchclient.HelixOptions
	resp    platform.HelixResponse
	err     error
	fn      func(context.Context, twitchCall) (platform.HelixResponse, error)
}

func (t *fakeTwitch) Helix(
	ctx context.Context,
	auth platform.TwitchAuth,
	method, path string,
	query url.Values,
	body any,
) (platform.HelixResponse, error) {
	call := twitchCall{auth: auth, method: method, path: path, query: cloneValues(query), body: body}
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

func (t *fakeTwitch) HelixWithOptions(
	ctx context.Context,
	auth platform.TwitchAuth,
	method, path string,
	query url.Values,
	body any,
	options twitchclient.HelixOptions,
) (platform.HelixResponse, error) {
	t.mu.Lock()
	t.options = append(t.options, options)
	t.mu.Unlock()
	return t.Helix(ctx, auth, method, path, query, body)
}

func (t *fakeTwitch) recorded() []twitchCall {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]twitchCall(nil), t.calls...)
}

func (t *fakeTwitch) recordedOptions() []twitchclient.HelixOptions {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]twitchclient.HelixOptions(nil), t.options...)
}

func cloneValues(values url.Values) url.Values {
	if values == nil {
		return nil
	}
	out := make(url.Values, len(values))
	for key, list := range values {
		out[key] = append([]string(nil), list...)
	}
	return out
}

func helixResponse(status int, body string) platform.HelixResponse {
	return platform.HelixResponse{Status: status, Body: []byte(body)}
}

type logRecord struct {
	level   string
	worker  string
	message string
	fields  map[string]any
	opt     platform.LogOptions
}

type fakeLogger struct {
	mu    sync.Mutex
	items []logRecord
}

func (l *fakeLogger) Log(_ context.Context, level, worker, message string, fields map[string]any, opt platform.LogOptions) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	copied := make(map[string]any, len(fields))
	for key, value := range fields {
		copied[key] = value
	}
	l.items = append(l.items, logRecord{level: level, worker: worker, message: message, fields: copied, opt: opt})
	return nil
}

func (l *fakeLogger) records() []logRecord {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]logRecord(nil), l.items...)
}

type fakeActivity struct {
	mu     sync.Mutex
	events []BotMessageActivity
}

func (a *fakeActivity) RecordBotMessage(_ context.Context, activity BotMessageActivity) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.events = append(a.events, activity)
}

func (a *fakeActivity) recorded() []BotMessageActivity {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]BotMessageActivity(nil), a.events...)
}

type fakeClock struct {
	mu      sync.Mutex
	now     time.Time
	sleeps  []time.Duration
	sleepFn func(context.Context, time.Duration) error
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) After(d time.Duration) <-chan time.Time {
	ch := make(chan time.Time)
	if d < 0 {
		close(ch)
	}
	return ch
}

func (c *fakeClock) Sleep(ctx context.Context, d time.Duration) error {
	c.mu.Lock()
	c.sleeps = append(c.sleeps, d)
	fn := c.sleepFn
	c.mu.Unlock()
	if fn != nil {
		return fn(ctx, d)
	}
	return nil
}

func (c *fakeClock) setNow(now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = now
}

func rolesTestEnv(twitch platform.Twitch, logger platform.Logger, clock platform.Clock, vars map[string]string) *platform.Env {
	if vars == nil {
		vars = map[string]string{}
	}
	return &platform.Env{
		Twitch: twitch,
		Log:    logger,
		Clock:  clock,
		Vars:   platform.MapVars(vars),
	}
}

var errTest = errors.New("test error")
