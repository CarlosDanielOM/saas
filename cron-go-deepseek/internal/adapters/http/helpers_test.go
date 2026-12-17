package httpx

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"dimacron/internal/platform"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

type fakeVars map[string]string

func (v fakeVars) Get(key string) string { return v[key] }

func (v fakeVars) Lookup(key string) (string, bool) {
	value, ok := v[key]
	return value, ok
}

type observation struct {
	kind    string
	name    string
	value   float64
	outcome string
	channel string
}

type fakeMetrics struct {
	mu           sync.Mutex
	observations []observation
}

func (m *fakeMetrics) Observe(kind, name string, value float64, outcome, channel string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.observations = append(m.observations, observation{
		kind: kind, name: name, value: value, outcome: outcome, channel: channel,
	})
}

func (m *fakeMetrics) Batch(prefix, metric string, events int, d time.Duration, ok bool, phases map[string]float64) {
}

func (m *fakeMetrics) Health(prefix string, values map[string]any, lastSuccessAge *time.Duration) {
}

func (m *fakeMetrics) Close(ctx context.Context) error { return nil }

func (m *fakeMetrics) snapshot() []observation {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]observation, len(m.observations))
	copy(out, m.observations)
	return out
}

var _ platform.Metrics = (*fakeMetrics)(nil)

func jsonResponse(req *http.Request, status int, body string) *http.Response {
	return &http.Response{
		StatusCode:    status,
		Status:        fmt.Sprintf("%d %s", status, http.StatusText(status)),
		Header:        http.Header{"Content-Type": []string{"application/json"}},
		Body:          io.NopCloser(strings.NewReader(body)),
		ContentLength: int64(len(body)),
		Request:       req,
	}
}

func newTestClient(transport http.RoundTripper, vars platform.Vars, metrics platform.Metrics) *Client {
	env := &platform.Env{}
	if vars == nil {
		vars = fakeVars{}
	}
	env.Vars = vars
	if metrics != nil {
		env.Metrics = metrics
	}
	client := New(env)
	client.httpClient.Transport = transport
	client.now = func() time.Time { return time.Unix(1000, 0).UTC() }
	return client
}

type fakeTimer struct {
	mu        sync.Mutex
	stopped   bool
	stopCalls int
	resets    []time.Duration
}

func (t *fakeTimer) Stop() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.stopCalls++
	wasActive := !t.stopped
	t.stopped = true
	return wasActive
}

func (t *fakeTimer) Reset(d time.Duration) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.resets = append(t.resets, d)
	t.stopped = false
	return true
}

func (t *fakeTimer) isStopped() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.stopped
}

func (t *fakeTimer) resetDurations() []time.Duration {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]time.Duration, len(t.resets))
	copy(out, t.resets)
	return out
}

type fakeTimerFactory struct {
	mu        sync.Mutex
	callbacks []func()
	durations []time.Duration
	timers    []*fakeTimer
}

func (f *fakeTimerFactory) newTimer(d time.Duration, cb func()) stoppableTimer {
	f.mu.Lock()
	defer f.mu.Unlock()
	timer := &fakeTimer{}
	f.callbacks = append(f.callbacks, cb)
	f.durations = append(f.durations, d)
	f.timers = append(f.timers, timer)
	return timer
}

func (f *fakeTimerFactory) fire(index int) {
	f.mu.Lock()
	cb := f.callbacks[index]
	f.mu.Unlock()
	cb()
}

func (f *fakeTimerFactory) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.callbacks)
}

func (f *fakeTimerFactory) duration(index int) time.Duration {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.durations[index]
}

func (f *fakeTimerFactory) timer(index int) *fakeTimer {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.timers[index]
}

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

type blockingReadBody struct {
	started   chan struct{}
	unblock   chan struct{}
	startOnce sync.Once
	closeOnce sync.Once
}

func newBlockingReadBody() *blockingReadBody {
	return &blockingReadBody{
		started: make(chan struct{}),
		unblock: make(chan struct{}),
	}
}

func (b *blockingReadBody) Read(p []byte) (int, error) {
	b.startOnce.Do(func() { close(b.started) })
	<-b.unblock
	return 0, io.ErrClosedPipe
}

func (b *blockingReadBody) Close() error {
	b.closeOnce.Do(func() { close(b.unblock) })
	return nil
}

func mustRequest(t *testing.T, method, target string) *http.Request {
	t.Helper()
	req, err := http.NewRequest(method, target, nil)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	return req
}
