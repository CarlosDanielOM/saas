package clips

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"dimacron/internal/platform"
)

type fakeClock struct {
	mu     sync.Mutex
	now    time.Time
	sleeps []time.Duration
}

func newFakeClock(now time.Time) *fakeClock {
	return &fakeClock{now: now}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) After(duration time.Duration) <-chan time.Time {
	return make(chan time.Time)
}

func (c *fakeClock) Sleep(ctx context.Context, duration time.Duration) error {
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sleeps = append(c.sleeps, duration)
	return nil
}

func (c *fakeClock) Sleeps() []time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]time.Duration, len(c.sleeps))
	copy(out, c.sleeps)
	return out
}

type testLogEntry struct {
	Level   string
	Worker  string
	Message string
	Fields  map[string]any
	Opt     platform.LogOptions
}

type testLogger struct {
	mu      sync.Mutex
	entries []testLogEntry
}

func (l *testLogger) Log(ctx context.Context, level, worker, message string, fields map[string]any, opt platform.LogOptions) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	copied := make(map[string]any, len(fields))
	for key, value := range fields {
		copied[key] = value
	}
	l.entries = append(l.entries, testLogEntry{Level: level, Worker: worker, Message: message, Fields: copied, Opt: opt})
	return nil
}

func (l *testLogger) Entries() []testLogEntry {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]testLogEntry, len(l.entries))
	copy(out, l.entries)
	return out
}

func (l *testLogger) JSON() string {
	encoded, _ := json.Marshal(l.Entries())
	return string(encoded)
}

type fakeCheckpointCache struct {
	mu     sync.Mutex
	values map[string]string
	ttls   map[string]time.Duration
	gets   int
	sets   int
	getErr error
	setErr error
}

func newFakeCheckpointCache() *fakeCheckpointCache {
	return &fakeCheckpointCache{values: map[string]string{}, ttls: map[string]time.Duration{}}
}

func (c *fakeCheckpointCache) Get(ctx context.Context, key string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gets++
	if c.getErr != nil {
		return "", c.getErr
	}
	return c.values[key], nil
}

func (c *fakeCheckpointCache) Set(ctx context.Context, key, value string, ttl time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sets++
	if c.setErr != nil {
		return c.setErr
	}
	c.values[key] = value
	c.ttls[key] = ttl
	return nil
}
