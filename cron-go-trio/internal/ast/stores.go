package ast

import (
	"context"
	"errors"
	"sync"
	"time"

	"dimacron/internal/core"

	"github.com/redis/go-redis/v9"
)

// VariableStore persists *x (userID "") and **x variables of one channel.
// Save with value "" deletes. Save returns true only when the write was
// accepted (Free quota, valid name); errors count as refused.
type VariableStore interface {
	Load(ctx context.Context, name, userID string) (string, error)
	Save(ctx context.Context, name, value, userID string) (bool, error)
}

// CacheStore holds #x and ##x variables.
type CacheStore interface {
	Get(ctx context.Context, key string) (value string, found bool, err error)
	Set(ctx context.Context, key, value string, ttl time.Duration) error
	Exists(ctx context.Context, key string) (bool, error)
	Del(ctx context.Context, key string) error
}

// CacheVariableTTL is the lifetime of a cache variable write.
const CacheVariableTTL = 24 * time.Hour

// Viewer is a resolved Twitch user.
type Viewer struct {
	ID    string
	Login string
}

// ViewerResolver looks a login up on Twitch, bypassing caches. found is
// false when Twitch has no such user. The engine bounds each call.
type ViewerResolver interface {
	LookupViewer(ctx context.Context, login string) (viewer Viewer, found bool, err error)
}

// ViewerLookupTimeout bounds one viewer lookup.
const ViewerLookupTimeout = 2500 * time.Millisecond

// RedisCache is the production CacheStore. The client is fetched per call.
type RedisCache struct {
	redis  core.Redis
	caller string
}

// NewRedisCache returns a CacheStore over the process Redis provider.
func NewRedisCache(r core.Redis) *RedisCache { return &RedisCache{redis: r, caller: "AstVariables"} }

func (c *RedisCache) client(ctx context.Context) (*redis.Client, error) {
	if c == nil || c.redis == nil {
		return nil, errors.New("ast: no redis provider")
	}
	return c.redis.Client(ctx, c.caller)
}

// Get reads a key.
func (c *RedisCache) Get(ctx context.Context, key string) (string, bool, error) {
	cl, err := c.client(ctx)
	if err != nil {
		return "", false, err
	}
	v, err := cl.Get(ctx, key).Result()
	if errors.Is(err, redis.Nil) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return v, true, nil
}

// Set writes a key with a TTL.
func (c *RedisCache) Set(ctx context.Context, key, value string, ttl time.Duration) error {
	cl, err := c.client(ctx)
	if err != nil {
		return err
	}
	return cl.Set(ctx, key, value, ttl).Err()
}

// Exists reports whether a key exists.
func (c *RedisCache) Exists(ctx context.Context, key string) (bool, error) {
	cl, err := c.client(ctx)
	if err != nil {
		return false, err
	}
	n, err := cl.Exists(ctx, key).Result()
	return n == 1, err
}

// Del removes a key.
func (c *RedisCache) Del(ctx context.Context, key string) error {
	cl, err := c.client(ctx)
	if err != nil {
		return err
	}
	return cl.Del(ctx, key).Err()
}

// MemoryCache is an in-process CacheStore for simulations and tests. It
// honours TTLs against its clock.
type MemoryCache struct {
	mu    sync.Mutex
	now   func() time.Time
	items map[string]memoryItem
}

type memoryItem struct {
	value   string
	expires time.Time
}

// NewMemoryCache returns an empty cache; now may be nil for time.Now.
func NewMemoryCache(now func() time.Time) *MemoryCache {
	if now == nil {
		now = time.Now
	}
	return &MemoryCache{now: now, items: map[string]memoryItem{}}
}

func (m *MemoryCache) live(key string) (memoryItem, bool) {
	item, ok := m.items[key]
	if ok && !item.expires.IsZero() && !m.now().Before(item.expires) {
		delete(m.items, key)
		return memoryItem{}, false
	}
	return item, ok
}

// Get reads a key.
func (m *MemoryCache) Get(_ context.Context, key string) (string, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	item, ok := m.live(key)
	return item.value, ok, nil
}

// Set writes a key; ttl <= 0 never expires.
func (m *MemoryCache) Set(_ context.Context, key, value string, ttl time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	item := memoryItem{value: value}
	if ttl > 0 {
		item.expires = m.now().Add(ttl)
	}
	m.items[key] = item
	return nil
}

// Exists reports whether a key exists.
func (m *MemoryCache) Exists(_ context.Context, key string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.live(key)
	return ok, nil
}

// Del removes a key.
func (m *MemoryCache) Del(_ context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.items, key)
	return nil
}

// Keys returns live keys (diagnostics and tests).
func (m *MemoryCache) Keys() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for k := range m.items {
		if _, ok := m.live(k); ok {
			out = append(out, k)
		}
	}
	return out
}
