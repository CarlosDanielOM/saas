package supervisor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"dimacron/internal/platform"
)

type fakeVars struct {
	values map[string]string
}

func (v fakeVars) Get(key string) string {
	return v.values[key]
}

func (v fakeVars) Lookup(key string) (string, bool) {
	value, ok := v.values[key]
	return value, ok
}

type logEntry struct {
	level   string
	worker  string
	message string
	fields  map[string]any
	opt     platform.LogOptions
}

type fakeLogger struct {
	mu      sync.Mutex
	entries []logEntry
	ch      chan logEntry
}

func newFakeLogger() *fakeLogger {
	return &fakeLogger{ch: make(chan logEntry, 2048)}
}

func (l *fakeLogger) Log(_ context.Context, level, worker, message string, fields map[string]any, opt platform.LogOptions) error {
	entry := logEntry{level: level, worker: worker, message: message, fields: fields, opt: opt}
	l.mu.Lock()
	l.entries = append(l.entries, entry)
	l.mu.Unlock()
	select {
	case l.ch <- entry:
	default:
	}
	return nil
}

type metricCall struct {
	kind    string
	name    string
	value   float64
	outcome string
	channel string
}

type fakeMetrics struct {
	mu    sync.Mutex
	calls []metricCall
	ch    chan metricCall
}

func newFakeMetrics() *fakeMetrics {
	return &fakeMetrics{ch: make(chan metricCall, 256)}
}

func (m *fakeMetrics) Observe(kind, name string, value float64, outcome, channel string) {
	call := metricCall{kind: kind, name: name, value: value, outcome: outcome, channel: channel}
	m.mu.Lock()
	m.calls = append(m.calls, call)
	m.mu.Unlock()
	select {
	case m.ch <- call:
	default:
	}
}

func (m *fakeMetrics) Batch(string, string, int, time.Duration, bool, map[string]float64) {}

func (m *fakeMetrics) Health(string, map[string]any, *time.Duration) {}

func (m *fakeMetrics) Close(context.Context) error {
	return nil
}

type clockRequest struct {
	duration time.Duration
	ch       chan time.Time
}

type fakeClock struct {
	mu       sync.Mutex
	now      time.Time
	requests []clockRequest
	reqCh    chan clockRequest
}

func newFakeClock() *fakeClock {
	return &fakeClock{
		now:   time.Unix(0, 0).UTC(),
		reqCh: make(chan clockRequest, 128),
	}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) After(d time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	request := clockRequest{duration: d, ch: ch}
	c.mu.Lock()
	c.requests = append(c.requests, request)
	c.mu.Unlock()
	select {
	case c.reqCh <- request:
	default:
	}
	return ch
}

func (c *fakeClock) Sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-c.After(d):
		return nil
	}
}

func (c *fakeClock) requestCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.requests)
}

type fakeSpawner struct {
	mu      sync.Mutex
	calls   []launchSpec
	spawnFn func(launchSpec) (childProcess, error)
	spawnCh chan launchSpec
}

func newFakeSpawner(fn func(launchSpec) (childProcess, error)) *fakeSpawner {
	return &fakeSpawner{
		spawnFn: fn,
		spawnCh: make(chan launchSpec, 256),
	}
}

func (s *fakeSpawner) Spawn(spec launchSpec) (childProcess, error) {
	s.mu.Lock()
	s.calls = append(s.calls, spec)
	fn := s.spawnFn
	s.mu.Unlock()
	var process childProcess
	var err error
	if fn == nil {
		err = errors.New("fakeSpawner: no spawn function")
	} else {
		process, err = fn(spec)
	}
	select {
	case s.spawnCh <- spec:
	default:
	}
	return process, err
}

func (s *fakeSpawner) launches() []launchSpec {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]launchSpec, len(s.calls))
	copy(out, s.calls)
	return out
}

type fakeWaitResult struct {
	code   int
	signal string
	err    error
}

type fakeProcess struct {
	pid      int
	mu       sync.Mutex
	signals  []os.Signal
	signalCh chan os.Signal
	exitCh   chan fakeWaitResult
	onSignal func(*fakeProcess, os.Signal)
}

func newFakeProcess(pid int) *fakeProcess {
	return &fakeProcess{
		pid:      pid,
		signalCh: make(chan os.Signal, 16),
		exitCh:   make(chan fakeWaitResult, 4),
	}
}

func (p *fakeProcess) PID() int {
	return p.pid
}

func (p *fakeProcess) Signal(sig os.Signal) error {
	p.mu.Lock()
	p.signals = append(p.signals, sig)
	callback := p.onSignal
	p.mu.Unlock()
	select {
	case p.signalCh <- sig:
	default:
	}
	if callback != nil {
		callback(p, sig)
	}
	return nil
}

func (p *fakeProcess) Wait() (int, string, error) {
	result := <-p.exitCh
	return result.code, result.signal, result.err
}

func (p *fakeProcess) exit(code int, signal string, err error) {
	p.exitCh <- fakeWaitResult{code: code, signal: signal, err: err}
}

func (p *fakeProcess) signalList() []os.Signal {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]os.Signal, len(p.signals))
	copy(out, p.signals)
	return out
}

func testEnv(vars platform.Vars, args []string, clock platform.Clock, log platform.Logger, metrics platform.Metrics) *platform.Env {
	return &platform.Env{
		Args:    args,
		Vars:    vars,
		Log:     log,
		Metrics: metrics,
		Clock:   clock,
	}
}

func testDeps(spawner *fakeSpawner, signals chan os.Signal) dependencies {
	return dependencies{
		spawner:    spawner,
		signalCh:   signals,
		parentEnv:  func() []string { return []string{"PATH=/usr/bin"} },
		executable: "dimacron-test",
	}
}

const testWaitLimit = 2 * time.Second

func waitRun(t *testing.T, ch <-chan error) error {
	t.Helper()
	select {
	case err := <-ch:
		return err
	case <-time.After(testWaitLimit):
		t.Fatal("timed out waiting for supervisor run")
		return nil
	}
}

func waitSpawn(t *testing.T, spawner *fakeSpawner) launchSpec {
	t.Helper()
	select {
	case spec := <-spawner.spawnCh:
		return spec
	case <-time.After(testWaitLimit):
		t.Fatal("timed out waiting for spawn")
		return launchSpec{}
	}
}

func waitClockRequest(t *testing.T, clock *fakeClock) clockRequest {
	t.Helper()
	select {
	case request := <-clock.reqCh:
		return request
	case <-time.After(testWaitLimit):
		t.Fatal("timed out waiting for clock.After")
		return clockRequest{}
	}
}

func waitMetric(t *testing.T, metrics *fakeMetrics, kind, name string) metricCall {
	t.Helper()
	deadline := time.After(testWaitLimit)
	for {
		select {
		case call := <-metrics.ch:
			if call.kind == kind && call.name == name {
				return call
			}
		case <-deadline:
			t.Fatalf("timed out waiting for metric %s/%s", kind, name)
			return metricCall{}
		}
	}
}

func waitLog(t *testing.T, logger *fakeLogger, message string, match func(logEntry) bool) logEntry {
	t.Helper()
	deadline := time.After(testWaitLimit)
	for {
		select {
		case entry := <-logger.ch:
			if entry.message == message && (match == nil || match(entry)) {
				return entry
			}
		case <-deadline:
			t.Fatalf("timed out waiting for log %q", message)
			return logEntry{}
		}
	}
}

func waitSignal(t *testing.T, ch <-chan os.Signal) os.Signal {
	t.Helper()
	select {
	case sig := <-ch:
		return sig
	case <-time.After(testWaitLimit):
		t.Fatal("timed out waiting for child signal")
		return nil
	}
}

func formatSignals(signals []os.Signal) []string {
	out := make([]string, 0, len(signals))
	for _, sig := range signals {
		out = append(out, fmt.Sprint(sig))
	}
	return out
}
