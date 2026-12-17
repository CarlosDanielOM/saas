package core

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"
)

const loopRealWait = 5 * time.Second

// loopClock fires timers only when the test advances it and reports every
// After call on armed, so a test can wait until the loop has armed a timer.
type loopClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []loopTimer
	armed  chan time.Duration
}

type loopTimer struct {
	at time.Time
	ch chan time.Time
}

func newLoopClock() *loopClock {
	return &loopClock{now: time.Unix(1_800_000_000, 0), armed: make(chan time.Duration, 4096)}
}

func (c *loopClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }

func (c *loopClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	ch := make(chan time.Time, 1)
	if d <= 0 {
		ch <- c.now
	} else {
		c.timers = append(c.timers, loopTimer{at: c.now.Add(d), ch: ch})
	}
	c.mu.Unlock()
	c.armed <- d
	return ch
}

func (c *loopClock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case <-c.After(d):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *loopClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	keep := c.timers[:0]
	for _, t := range c.timers {
		if t.at.After(c.now) {
			keep = append(keep, t)
		} else {
			t.ch <- c.now
		}
	}
	c.timers = keep
}

func (c *loopClock) expectTimer(t *testing.T, d time.Duration) {
	t.Helper()
	deadline := time.After(loopRealWait)
	for {
		select {
		case got := <-c.armed:
			if got == d {
				return
			}
		case <-deadline:
			t.Fatalf("no %v timer was armed", d)
		}
	}
}

type loopLog struct {
	level, message string
	fields         Fields
}

type loopMetric struct {
	kind, name string
	value      float64
	outcome    string
}

// loopRecorder is the fake Logger and Metrics; flush, when set, replaces Flush.
type loopRecorder struct {
	mu       sync.Mutex
	logs     []loopLog
	observed []loopMetric
	flushes  int
	flush    func(context.Context) error
}

func (r *loopRecorder) add(level, message string, fields Fields) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.logs = append(r.logs, loopLog{level, message, fields})
}

func (r *loopRecorder) Info(m string, f Fields)  { r.add("info", m, f) }
func (r *loopRecorder) Warn(m string, f Fields)  { r.add("warn", m, f) }
func (r *loopRecorder) Error(m string, f Fields) { r.add("error", m, f) }

func (r *loopRecorder) Observe(kind, name string, value float64, outcome string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.observed = append(r.observed, loopMetric{kind, name, value, outcome})
}

func (r *loopRecorder) Flush(ctx context.Context) error {
	r.mu.Lock()
	r.flushes++
	flush := r.flush
	r.mu.Unlock()
	if flush != nil {
		return flush(ctx)
	}
	return nil
}

func (r *loopRecorder) messages() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, row := range r.logs {
		out = append(out, row.message)
	}
	return out
}

func (r *loopRecorder) metrics() []loopMetric {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.observed)
}

func (r *loopRecorder) flushCount() int { r.mu.Lock(); defer r.mu.Unlock(); return r.flushes }

// batches keeps the per-pass batch metric rows (value and outcome).
func (r *loopRecorder) batches() []loopMetric {
	var out []loopMetric
	for _, row := range r.metrics() {
		if row.name == "fixture.batch_events" {
			out = append(out, row)
		}
	}
	return out
}

type loopFixture struct {
	clock *loopClock
	rec   *loopRecorder
	env   *Env
}

func newLoopFixture(args ...string) *loopFixture {
	f := &loopFixture{clock: newLoopClock(), rec: &loopRecorder{}}
	f.env = &Env{Args: args, Clock: f.clock, Log: f.rec, Metrics: f.rec}
	return f
}

func loopSpec(onFailure string, setup func(context.Context) (Runtime, error)) Spec {
	return Spec{Name: "fixture", Prefix: "fixture", BatchMetric: "batch_events", DryRun: "dry",
		OnFailure: onFailure, Setup: setup}
}

func withRuntime(rt Runtime) func(context.Context) (Runtime, error) {
	return func(context.Context) (Runtime, error) { return rt, nil }
}

// startLoop runs Run on its own goroutine and returns its result channel.
func startLoop(ctx context.Context, env *Env, s Spec) <-chan error {
	done := make(chan error, 1)
	go func() { done <- Run(ctx, env, s) }()
	return done
}

func awaitLoop(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(loopRealWait):
		t.Fatal("Run did not return")
		return nil
	}
}
