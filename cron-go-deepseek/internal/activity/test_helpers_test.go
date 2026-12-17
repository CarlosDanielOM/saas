package activity

import (
	"context"
	"sync"
	"time"
)

type manualClock struct {
	mu     sync.Mutex
	now    time.Time
	timers chan chan time.Time
}

func newManualClock(now time.Time) *manualClock {
	return &manualClock{now: now, timers: make(chan chan time.Time, 32)}
}

func (c *manualClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *manualClock) SetNow(now time.Time) {
	c.mu.Lock()
	c.now = now
	c.mu.Unlock()
}

func (c *manualClock) After(d time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	c.timers <- ch
	return ch
}

type fakeEmoteCatalog struct {
	value ChannelEmoteCatalog
	err   error
	calls int
	block chan struct{}
}

func (f *fakeEmoteCatalog) Get(ctx context.Context, channelID string) (ChannelEmoteCatalog, error) {
	f.calls++
	if f.block != nil {
		select {
		case <-f.block:
		case <-ctx.Done():
			return UnavailableEmoteCatalog(), ctx.Err()
		}
	}
	return f.value, f.err
}

func mapStringValue(m map[string]any, key string) string {
	value, _ := m[key].(string)
	return value
}

func mapBoolValue(m map[string]any, key string) bool {
	value, _ := m[key].(bool)
	return value
}

func mapIntValue(m map[string]any, key string) int64 {
	switch value := m[key].(type) {
	case int:
		return int64(value)
	case int64:
		return value
	case float64:
		return int64(value)
	default:
		return 0
	}
}

func mapFloatValue(m map[string]any, key string) float64 {
	switch value := m[key].(type) {
	case int:
		return float64(value)
	case int64:
		return float64(value)
	case float64:
		return value
	default:
		return 0
	}
}
