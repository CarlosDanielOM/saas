package platform

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type loopTestTimer struct {
	deadline time.Time
	ch       chan time.Time
}

type loopTestClock struct {
	mu           sync.Mutex
	now          time.Time
	timers       []loopTestTimer
	afterCalls   int
	sleeps       []time.Duration
	sleepStarted chan time.Duration
}

func newLoopTestClock() *loopTestClock {
	return &loopTestClock{
		now:          time.Unix(1_700_000_000, 0).UTC(),
		sleepStarted: make(chan time.Duration, 64),
	}
}

func (c *loopTestClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *loopTestClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.afterCalls++
	ch := make(chan time.Time, 1)
	if d <= 0 {
		ch <- c.now
		return ch
	}
	c.timers = append(c.timers, loopTestTimer{deadline: c.now.Add(d), ch: ch})
	return ch
}

func (c *loopTestClock) Sleep(ctx context.Context, d time.Duration) error {
	c.mu.Lock()
	c.sleeps = append(c.sleeps, d)
	c.mu.Unlock()
	c.sleepStarted <- d
	if err := ctx.Err(); err != nil {
		return err
	}
	if d <= 0 {
		return nil
	}
	ch := c.After(d)
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-ch:
		return nil
	}
}

func (c *loopTestClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	remaining := c.timers[:0]
	for _, timer := range c.timers {
		if !timer.deadline.After(c.now) {
			select {
			case timer.ch <- c.now:
			default:
			}
		} else {
			remaining = append(remaining, timer)
		}
	}
	c.timers = remaining
}

func (c *loopTestClock) AfterCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.afterCalls
}

func (c *loopTestClock) Sleeps() []time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]time.Duration(nil), c.sleeps...)
}

type loopTestBatch struct {
	prefix   string
	metric   string
	events   int
	duration time.Duration
	ok       bool
	phases   map[string]float64
}

type loopTestHealth struct {
	prefix string
	values map[string]any
	age    *time.Duration
}

type loopTestMetrics struct {
	mu           sync.Mutex
	batches      []loopTestBatch
	health       []loopTestHealth
	closes       int
	closeStart   chan struct{}
	releaseClose <-chan struct{}
}

func (m *loopTestMetrics) Observe(string, string, float64, string, string) {}

func (m *loopTestMetrics) Batch(prefix, metric string, events int, d time.Duration, ok bool, phases map[string]float64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.batches = append(m.batches, loopTestBatch{
		prefix: prefix, metric: metric, events: events, duration: d, ok: ok, phases: phases,
	})
}

func (m *loopTestMetrics) Health(prefix string, values map[string]any, lastSuccessAge *time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var age *time.Duration
	if lastSuccessAge != nil {
		copied := *lastSuccessAge
		age = &copied
	}
	m.health = append(m.health, loopTestHealth{prefix: prefix, values: values, age: age})
}

func (m *loopTestMetrics) Close(ctx context.Context) error {
	m.mu.Lock()
	m.closes++
	start := m.closeStart
	release := m.releaseClose
	m.mu.Unlock()
	if start != nil {
		select {
		case start <- struct{}{}:
		default:
		}
	}
	if release != nil {
		select {
		case <-release:
		case <-ctx.Done():
		}
	}
	return nil
}

func (m *loopTestMetrics) Batches() []loopTestBatch {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]loopTestBatch(nil), m.batches...)
}

func (m *loopTestMetrics) HealthRows() []loopTestHealth {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]loopTestHealth(nil), m.health...)
}

func (m *loopTestMetrics) CloseCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.closes
}

type loopTestLogEntry struct {
	level   string
	worker  string
	message string
	fields  map[string]any
}

type loopTestLogger struct {
	mu      sync.Mutex
	entries []loopTestLogEntry
}

func (l *loopTestLogger) Log(_ context.Context, level, worker, message string, fields map[string]any, _ LogOptions) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.entries = append(l.entries, loopTestLogEntry{level: level, worker: worker, message: message, fields: fields})
	return nil
}

func (l *loopTestLogger) Entries() []loopTestLogEntry {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]loopTestLogEntry(nil), l.entries...)
}

func newLoopTestEnv(args ...string) (*Env, *loopTestClock, *loopTestMetrics, *loopTestLogger) {
	clock := newLoopTestClock()
	metrics := &loopTestMetrics{}
	logger := &loopTestLogger{}
	env := &Env{
		Name:    "fixture",
		Prefix:  "fixture",
		Args:    args,
		Clock:   clock,
		Metrics: metrics,
		Log:     logger,
	}
	return env, clock, metrics, logger
}

func loopTestRuntime(setup func(*Runtime)) func(context.Context, *Env) (*Runtime, error) {
	return func(context.Context, *Env) (*Runtime, error) {
		runtime := &Runtime{}
		setup(runtime)
		return runtime, nil
	}
}

func loopTestHasLog(entries []loopTestLogEntry, message string) bool {
	for _, entry := range entries {
		if entry.message == message {
			return true
		}
	}
	return false
}

func TestLoopRunDryRunIsolated(t *testing.T) {
	oldStdout := os.Stdout
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe() error = %v", err)
	}
	os.Stdout = writer
	defer func() { os.Stdout = oldStdout }()

	env, clock, metrics, logger := newLoopTestEnv("--once", "--dry-run")
	description := "fixture: revisión ñandú 漢字 😀"
	setupCalled := false
	spec := Spec{
		Name: "fixture", Prefix: "fixture", BatchMetric: "batch_events",
		DryRun: description, OnFailure: Exit,
		Setup: func(context.Context, *Env) (*Runtime, error) {
			setupCalled = true
			return nil, errors.New("unexpected setup")
		},
	}
	runErr := Run(context.Background(), env, spec)
	if closeErr := writer.Close(); closeErr != nil {
		t.Fatalf("writer.Close() error = %v", closeErr)
	}
	os.Stdout = oldStdout
	out, readErr := io.ReadAll(reader)
	if readErr != nil {
		t.Fatalf("io.ReadAll() error = %v", readErr)
	}
	if closeErr := reader.Close(); closeErr != nil {
		t.Fatalf("reader.Close() error = %v", closeErr)
	}
	if runErr != nil {
		t.Fatalf("Run(--dry-run) error = %v, want nil", runErr)
	}
	if got := string(out); got != description+"\n" {
		t.Fatalf("dry-run output = %q, want %q", got, description+"\n")
	}
	if setupCalled {
		t.Fatal("dry-run called Setup")
	}
	if len(metrics.Batches()) != 0 || len(metrics.HealthRows()) != 0 || metrics.CloseCount() != 0 {
		t.Fatal("dry-run touched metrics or closed telemetry")
	}
	if len(logger.Entries()) != 0 {
		t.Fatal("dry-run logged entries")
	}
	if clock.AfterCount() != 0 || len(clock.Sleeps()) != 0 {
		t.Fatal("dry-run used the clock")
	}
}

func TestLoopRunSuccessReadyAndDelay(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	env, _, metrics, logger := newLoopTestEnv()
	var passes int
	var delays []Outcome
	spec := Spec{
		Name: "fixture", Prefix: "fixture", BatchMetric: "batch_events", OnFailure: Exit,
		Setup: loopTestRuntime(func(runtime *Runtime) {
			runtime.Pass = func(context.Context) (Outcome, error) {
				passes++
				return Outcome{Events: 2, Phases: map[string]float64{"claimMs": 1.5}, Ready: true}, nil
			}
			runtime.Delay = func(outcome Outcome, err error) time.Duration {
				delays = append(delays, outcome)
				cancel()
				return 0
			}
		}),
	}
	if err := Run(ctx, env, spec); err != nil {
		t.Fatalf("Run() error = %v, want nil", err)
	}
	if passes != 1 {
		t.Fatalf("passes = %d, want 1", passes)
	}
	if len(delays) != 1 || !delays[0].Ready || delays[0].Events != 2 ||
		!reflect.DeepEqual(delays[0].Phases, map[string]float64{"claimMs": 1.5}) {
		t.Fatalf("Delay outcomes = %#v, want one ready outcome with phases", delays)
	}
	batches := metrics.Batches()
	wantBatch := loopTestBatch{
		prefix: "fixture", metric: "batch_events", events: 2, duration: 0, ok: true,
		phases: map[string]float64{"claimMs": 1.5},
	}
	if len(batches) != 1 || !reflect.DeepEqual(batches[0], wantBatch) {
		t.Fatalf("batches = %#v, want [%#v]", batches, wantBatch)
	}
	if metrics.CloseCount() != 1 {
		t.Fatalf("Close count = %d, want 1", metrics.CloseCount())
	}
	if len(logger.Entries()) != 0 {
		t.Fatalf("logs = %#v, want none", logger.Entries())
	}
}

func TestLoopRunExitFailureAndRetry(t *testing.T) {
	cause := errors.New("storage")
	phased := &PhasedError{Err: cause, Phases: map[string]float64{"scanMs": 2.5}}
	env, _, metrics, logger := newLoopTestEnv()
	delayCalled := false
	spec := Spec{
		Name: "fixture", Prefix: "fixture", BatchMetric: "batch_events", OnFailure: Exit,
		Setup: loopTestRuntime(func(runtime *Runtime) {
			runtime.Pass = func(context.Context) (Outcome, error) { return Outcome{}, phased }
			runtime.Delay = func(Outcome, error) time.Duration {
				delayCalled = true
				return 0
			}
		}),
	}
	err := Run(context.Background(), env, spec)
	if err == nil {
		t.Fatal("Run() error = nil, want exit failure")
	}
	if !errors.Is(err, ErrPassFailed) || !errors.Is(err, cause) {
		t.Fatalf("Run() error = %v, want ErrPassFailed wrapping cause", err)
	}
	var passErr *PassError
	if !errors.As(err, &passErr) || passErr.Err != cause {
		t.Fatalf("Run() error = %T %v, want *PassError", err, err)
	}
	if delayCalled {
		t.Fatal("exit failure called Delay")
	}
	batches := metrics.Batches()
	wantPhases := map[string]float64{"scanMs": 2.5}
	if len(batches) != 1 || batches[0].events != 0 || batches[0].ok ||
		!reflect.DeepEqual(batches[0].phases, wantPhases) {
		t.Fatalf("batches = %#v, want failed batch with error phases", batches)
	}
	if !loopTestHasLog(logger.Entries(), "pass failed") {
		t.Fatalf("logs = %#v, want pass failed", logger.Entries())
	}
	if metrics.CloseCount() != 1 {
		t.Fatalf("Close count = %d, want 1", metrics.CloseCount())
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	retryEnv, _, retryMetrics, retryLogger := newLoopTestEnv()
	var passes int
	type delayed struct {
		outcome Outcome
		err     error
	}
	var delays []delayed
	retrySpec := Spec{
		Name: "fixture", Prefix: "fixture", BatchMetric: "batch_events", OnFailure: Retry,
		Setup: loopTestRuntime(func(runtime *Runtime) {
			runtime.Pass = func(context.Context) (Outcome, error) {
				passes++
				switch passes {
				case 1:
					return Outcome{}, phased
				case 2:
					return Outcome{Events: 0, Failed: true, Phases: map[string]float64{"queueMs": 3}}, nil
				default:
					return Outcome{Events: 4}, nil
				}
			}
			runtime.Delay = func(outcome Outcome, err error) time.Duration {
				delays = append(delays, delayed{outcome: outcome, err: err})
				if err == nil && !outcome.Failed && outcome.Events == 4 {
					cancel()
				}
				return 0
			}
		}),
	}
	if err := Run(ctx, retryEnv, retrySpec); err != nil {
		t.Fatalf("Run(Retry) error = %v, want nil", err)
	}
	if passes != 3 {
		t.Fatalf("retry passes = %d, want 3", passes)
	}
	batches = retryMetrics.Batches()
	if len(batches) != 3 {
		t.Fatalf("retry batches = %#v, want 3", batches)
	}
	if !reflect.DeepEqual(batches[0].phases, wantPhases) || batches[0].ok {
		t.Fatalf("retry batch[0] = %#v", batches[0])
	}
	if batches[1].ok || !reflect.DeepEqual(batches[1].phases, map[string]float64{"queueMs": 3}) {
		t.Fatalf("retry batch[1] = %#v", batches[1])
	}
	if !batches[2].ok || batches[2].events != 4 {
		t.Fatalf("retry batch[2] = %#v", batches[2])
	}
	if len(delays) != 3 || delays[0].err != phased || !reflect.DeepEqual(delays[0].outcome, Outcome{}) {
		t.Fatalf("retry delays = %#v", delays)
	}
	if delays[1].err != nil || !delays[1].outcome.Failed || delays[1].outcome.Phases["queueMs"] != 3 {
		t.Fatalf("retry delay[1] = %#v", delays[1])
	}
	if delays[2].err != nil || delays[2].outcome.Events != 4 || delays[2].outcome.Ready {
		t.Fatalf("retry delay[2] = %#v", delays[2])
	}
	logs := retryLogger.Entries()
	if len(logs) != 1 || logs[0].message != "pass failed" {
		t.Fatalf("retry logs = %#v, want one pass failed", logs)
	}
	if retryMetrics.CloseCount() != 1 {
		t.Fatalf("retry Close count = %d, want 1", retryMetrics.CloseCount())
	}
}

func TestLoopRunOnce(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		env, _, metrics, _ := newLoopTestEnv("--once")
		passes, delayCalled := 0, false
		spec := Spec{
			Name: "fixture", Prefix: "fixture", BatchMetric: "batch_events", OnFailure: Exit,
			Setup: loopTestRuntime(func(runtime *Runtime) {
				runtime.Pass = func(context.Context) (Outcome, error) {
					passes++
					return Outcome{Events: 1}, nil
				}
				runtime.Delay = func(Outcome, error) time.Duration {
					delayCalled = true
					return 0
				}
			}),
		}
		if err := Run(context.Background(), env, spec); err != nil {
			t.Fatalf("Run(--once) error = %v, want nil", err)
		}
		if passes != 1 || delayCalled {
			t.Fatalf("passes = %d, delayCalled = %v; want 1, false", passes, delayCalled)
		}
		if batches := metrics.Batches(); len(batches) != 1 || !batches[0].ok || batches[0].events != 1 {
			t.Fatalf("batches = %#v", batches)
		}
		if metrics.CloseCount() != 1 {
			t.Fatalf("Close count = %d, want 1", metrics.CloseCount())
		}
	})

	t.Run("outcome failure", func(t *testing.T) {
		env, _, metrics, _ := newLoopTestEnv("--once")
		delayCalled := false
		spec := Spec{
			Name: "fixture", Prefix: "fixture", BatchMetric: "batch_events", OnFailure: Retry,
			Setup: loopTestRuntime(func(runtime *Runtime) {
				runtime.Pass = func(context.Context) (Outcome, error) {
					return Outcome{Events: 0, Failed: true}, nil
				}
				runtime.Delay = func(Outcome, error) time.Duration {
					delayCalled = true
					return 0
				}
			}),
		}
		err := Run(context.Background(), env, spec)
		if err == nil || !errors.Is(err, ErrPassFailed) {
			t.Fatalf("Run(--once failed outcome) error = %v, want ErrPassFailed", err)
		}
		if delayCalled {
			t.Fatal("once outcome failure called Delay")
		}
		if batches := metrics.Batches(); len(batches) != 1 || batches[0].ok {
			t.Fatalf("batches = %#v", batches)
		}
		if metrics.CloseCount() != 1 {
			t.Fatalf("Close count = %d, want 1", metrics.CloseCount())
		}
	})

	t.Run("error even when retry", func(t *testing.T) {
		env, _, _, _ := newLoopTestEnv("--once")
		cause := errors.New("x")
		passes := 0
		spec := Spec{
			Name: "fixture", Prefix: "fixture", BatchMetric: "batch_events", OnFailure: Retry,
			Setup: loopTestRuntime(func(runtime *Runtime) {
				runtime.Pass = func(context.Context) (Outcome, error) {
					passes++
					return Outcome{}, cause
				}
				runtime.Delay = func(Outcome, error) time.Duration { return 0 }
			}),
		}
		err := Run(context.Background(), env, spec)
		if err == nil || !errors.Is(err, ErrPassFailed) || !errors.Is(err, cause) {
			t.Fatalf("Run(--once error) error = %v, want ErrPassFailed wrapping cause", err)
		}
		if passes != 1 {
			t.Fatalf("passes = %d, want 1", passes)
		}
	})

	t.Run("interrupted before pass", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		env, _, metrics, _ := newLoopTestEnv("--once")
		passes := 0
		spec := Spec{
			Name: "fixture", Prefix: "fixture", BatchMetric: "batch_events", OnFailure: Exit,
			Setup: loopTestRuntime(func(runtime *Runtime) {
				runtime.Pass = func(context.Context) (Outcome, error) {
					passes++
					return Outcome{Events: 1}, nil
				}
			}),
		}
		err := Run(ctx, env, spec)
		if err == nil || !errors.Is(err, ErrOnceInterrupted) || !errors.Is(err, context.Canceled) {
			t.Fatalf("Run(canceled --once) error = %v, want ErrOnceInterrupted wrapping context.Canceled", err)
		}
		if passes != 0 {
			t.Fatalf("passes = %d, want 0", passes)
		}
		if metrics.CloseCount() != 1 {
			t.Fatalf("Close count = %d, want 1", metrics.CloseCount())
		}
	})

	t.Run("interrupted during pass", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		env, _, metrics, _ := newLoopTestEnv("--once")
		passes := 0
		spec := Spec{
			Name: "fixture", Prefix: "fixture", BatchMetric: "batch_events", OnFailure: Exit,
			Setup: loopTestRuntime(func(runtime *Runtime) {
				runtime.Pass = func(context.Context) (Outcome, error) {
					passes++
					cancel()
					return Outcome{Events: 1}, nil
				}
			}),
		}
		err := Run(ctx, env, spec)
		if err == nil || !errors.Is(err, ErrOnceInterrupted) || !errors.Is(err, context.Canceled) {
			t.Fatalf("Run(--once canceled pass) error = %v, want ErrOnceInterrupted", err)
		}
		if passes != 1 {
			t.Fatalf("passes = %d, want 1", passes)
		}
		if batches := metrics.Batches(); len(batches) != 1 || !batches[0].ok {
			t.Fatalf("batches = %#v", batches)
		}
		if metrics.CloseCount() != 1 {
			t.Fatalf("Close count = %d, want 1", metrics.CloseCount())
		}
	})
}

func TestLoopRunSetupFailure(t *testing.T) {
	env, _, metrics, logger := newLoopTestEnv()
	cause := errors.New("no database")
	spec := Spec{
		Name: "fixture", Prefix: "fixture", BatchMetric: "batch_events", OnFailure: Exit,
		Setup: func(context.Context, *Env) (*Runtime, error) {
			return nil, cause
		},
	}
	err := Run(context.Background(), env, spec)
	if err == nil || !errors.Is(err, ErrStartupFailed) || !errors.Is(err, cause) {
		t.Fatalf("Run(setup error) error = %v, want ErrStartupFailed wrapping cause", err)
	}
	var startupErr *StartupError
	if !errors.As(err, &startupErr) || startupErr.Err != cause {
		t.Fatalf("Run(setup error) error = %T %v, want *StartupError", err, err)
	}
	if len(metrics.Batches()) != 0 || len(metrics.HealthRows()) != 0 {
		t.Fatal("setup failure recorded pass or health metrics")
	}
	if metrics.CloseCount() != 1 {
		t.Fatalf("Close count = %d, want 1", metrics.CloseCount())
	}
	logs := logger.Entries()
	if len(logs) != 1 || logs[0].message != "startup failed" || logs[0].worker != "fixture" {
		t.Fatalf("logs = %#v, want one startup failed log", logs)
	}
}

func TestLoopRunHealthIntervalAndLastSuccess(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	env, clock, metrics, _ := newLoopTestEnv()
	passes, healthCalls := 0, 0
	spec := Spec{
		Name: "fixture", Prefix: "fixture", BatchMetric: "batch_events", OnFailure: Exit,
		Setup: loopTestRuntime(func(runtime *Runtime) {
			runtime.Pass = func(context.Context) (Outcome, error) {
				clock.Advance(HealthInterval / 2)
				passes++
				if passes == 4 {
					cancel()
				}
				events := 0
				if passes != 1 {
					events = 1
				}
				return Outcome{Events: events}, nil
			}
			runtime.Delay = func(Outcome, error) time.Duration { return 0 }
			runtime.Health = func(context.Context) (map[string]any, error) {
				healthCalls++
				if healthCalls == 2 {
					return map[string]any{"ignored": true}, errors.New("probe failed")
				}
				return map[string]any{"backlog_channels": passes}, nil
			}
		}),
	}
	if err := Run(ctx, env, spec); err != nil {
		t.Fatalf("Run(health) error = %v, want nil", err)
	}
	if passes != 4 {
		t.Fatalf("passes = %d, want 4", passes)
	}
	rows := metrics.HealthRows()
	if len(rows) != 2 {
		t.Fatalf("health rows = %#v, want 2 probes", rows)
	}
	if !reflect.DeepEqual(rows[0].values, map[string]any{"backlog_channels": 0}) || rows[0].age != nil {
		t.Fatalf("health row[0] = %#v, want initial backlog and nil age", rows[0])
	}
	if rows[1].values != nil {
		t.Fatalf("health row[1].values = %#v, want nil after probe error", rows[1].values)
	}
	if rows[1].age == nil || *rows[1].age != 0 {
		t.Fatalf("health row[1].age = %v, want pointer to 0", rows[1].age)
	}
	batches := metrics.Batches()
	if len(batches) != 4 {
		t.Fatalf("batches = %d, want 4", len(batches))
	}
	for i, batch := range batches {
		if !batch.ok {
			t.Fatalf("batch[%d].ok = false, want true", i)
		}
	}
}

func TestLoopRunHealthTimeoutDoesNotHang(t *testing.T) {
	env, clock, metrics, _ := newLoopTestEnv("--once")
	healthStarted := make(chan struct{})
	releaseHealth := make(chan struct{})
	passes := 0
	spec := Spec{
		Name: "fixture", Prefix: "fixture", BatchMetric: "batch_events", OnFailure: Exit,
		Setup: loopTestRuntime(func(runtime *Runtime) {
			runtime.Pass = func(context.Context) (Outcome, error) {
				passes++
				return Outcome{Events: 1}, nil
			}
			runtime.Health = func(context.Context) (map[string]any, error) {
				close(healthStarted)
				<-releaseHealth
				return map[string]any{"late": true}, nil
			}
		}),
	}
	done := make(chan error, 1)
	go func() { done <- Run(context.Background(), env, spec) }()
	<-healthStarted
	clock.Advance(HealthTimeout)
	err := <-done
	close(releaseHealth)
	if err != nil {
		t.Fatalf("Run(--once health timeout) error = %v, want nil", err)
	}
	if passes != 1 {
		t.Fatalf("passes = %d, want 1", passes)
	}
	rows := metrics.HealthRows()
	if len(rows) != 1 || rows[0].values != nil || rows[0].age != nil {
		t.Fatalf("health rows = %#v, want one timed-out nil probe", rows)
	}
	if batches := metrics.Batches(); len(batches) != 1 || !batches[0].ok || batches[0].events != 1 {
		t.Fatalf("batches = %#v", batches)
	}
	if metrics.CloseCount() != 1 {
		t.Fatalf("Close count = %d, want 1", metrics.CloseCount())
	}
}

func TestLoopRunHealthProbeBoundedWhenProbeIgnoresCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	env, clock, metrics, _ := newLoopTestEnv()
	healthStarted := make(chan struct{}, 4)
	releaseHealth := make(chan struct{})
	defer close(releaseHealth)
	var healthCalls atomic.Int32
	passes := 0
	spec := Spec{
		Name: "fixture", Prefix: "fixture", BatchMetric: "batch_events", OnFailure: Exit,
		Setup: loopTestRuntime(func(runtime *Runtime) {
			runtime.Pass = func(context.Context) (Outcome, error) {
				passes++
				clock.Advance(HealthInterval)
				if passes >= 2 {
					cancel()
				}
				return Outcome{Events: 0}, nil
			}
			runtime.Delay = func(Outcome, error) time.Duration { return 0 }
			runtime.Health = func(context.Context) (map[string]any, error) {
				healthCalls.Add(1)
				healthStarted <- struct{}{}
				<-releaseHealth
				return map[string]any{"late": true}, nil
			}
		}),
	}
	done := make(chan error, 1)
	go func() { done <- Run(ctx, env, spec) }()
	<-healthStarted
	clock.Advance(HealthTimeout)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run(hung health probe) error = %v, want nil", err)
		}
	case <-healthStarted:
		t.Fatal("launched a second health probe while the first was still running")
	}
	if got := healthCalls.Load(); got != 1 {
		t.Fatalf("health probe launches = %d, want 1", got)
	}
	if passes != 2 {
		t.Fatalf("passes = %d, want 2", passes)
	}
	rows := metrics.HealthRows()
	if len(rows) != 2 {
		t.Fatalf("health rows = %#v, want 2", rows)
	}
	for i, row := range rows {
		if row.values != nil || row.age != nil {
			t.Fatalf("health row[%d] = %#v, want nil values and age", i, row)
		}
	}
	if batches := metrics.Batches(); len(batches) != 2 {
		t.Fatalf("batches = %#v, want 2", batches)
	}
	if metrics.CloseCount() != 1 {
		t.Fatalf("Close count = %d, want 1", metrics.CloseCount())
	}
}

func TestLoopRunWatchdogSetupStall(t *testing.T) {
	env, clock, metrics, logger := newLoopTestEnv()
	setupStarted := make(chan struct{})
	setupCanceled := make(chan struct{})
	watchdog := 20 * time.Millisecond
	spec := Spec{
		Name: "fixture", Prefix: "fixture", BatchMetric: "batch_events", OnFailure: Exit, Watchdog: watchdog,
		Setup: func(ctx context.Context, _ *Env) (*Runtime, error) {
			close(setupStarted)
			<-ctx.Done()
			close(setupCanceled)
			return nil, ctx.Err()
		},
	}
	done := make(chan error, 1)
	go func() { done <- Run(context.Background(), env, spec) }()
	<-setupStarted
	clock.Advance(watchdog)
	err := <-done
	<-setupCanceled
	if err == nil || !errors.Is(err, ErrWatchdogTimeout) {
		t.Fatalf("Run(setup stall) error = %v, want ErrWatchdogTimeout", err)
	}
	var watchdogErr *WatchdogError
	if !errors.As(err, &watchdogErr) || watchdogErr.Phase != "startup" || watchdogErr.Timeout != watchdog {
		t.Fatalf("Run(setup stall) error = %#v, want startup WatchdogError", err)
	}
	logs := logger.Entries()
	if len(logs) != 1 || logs[0].message != "startup exceeded the 0.02-second watchdog" {
		t.Fatalf("logs = %#v, want setup watchdog stall log", logs)
	}
	if len(metrics.Batches()) != 0 || len(metrics.HealthRows()) != 0 {
		t.Fatal("setup stall recorded pass or health metrics")
	}
	if metrics.CloseCount() != 1 {
		t.Fatalf("Close count = %d, want 1", metrics.CloseCount())
	}
}

func TestLoopRunWatchdogCancelsPass(t *testing.T) {
	env, clock, metrics, logger := newLoopTestEnv()
	passStarted := make(chan struct{})
	passCanceled := make(chan struct{})
	watchdog := time.Second
	spec := Spec{
		Name: "fixture", Prefix: "fixture", BatchMetric: "batch_events", OnFailure: Exit, Watchdog: watchdog,
		Setup: loopTestRuntime(func(runtime *Runtime) {
			runtime.Pass = func(ctx context.Context) (Outcome, error) {
				close(passStarted)
				<-ctx.Done()
				close(passCanceled)
				return Outcome{}, ctx.Err()
			}
		}),
	}
	done := make(chan error, 1)
	go func() { done <- Run(context.Background(), env, spec) }()
	<-passStarted
	clock.Advance(watchdog)
	err := <-done
	<-passCanceled
	if err == nil || !errors.Is(err, ErrWatchdogTimeout) {
		t.Fatalf("Run(pass stall) error = %v, want ErrWatchdogTimeout", err)
	}
	var watchdogErr *WatchdogError
	if !errors.As(err, &watchdogErr) || watchdogErr.Phase != "pass" || watchdogErr.Timeout != watchdog {
		t.Fatalf("Run(pass stall) error = %#v, want pass WatchdogError", err)
	}
	batches := metrics.Batches()
	if len(batches) != 1 || batches[0].ok || batches[0].events != 0 || batches[0].phases != nil {
		t.Fatalf("batches = %#v, want one failed stall batch", batches)
	}
	if batches[0].duration != watchdog {
		t.Fatalf("stall batch duration = %v, want %v", batches[0].duration, watchdog)
	}
	logs := logger.Entries()
	if len(logs) != 1 || logs[0].message != "pass exceeded the 1-second watchdog" {
		t.Fatalf("logs = %#v, want pass watchdog stall log only", logs)
	}
	if metrics.CloseCount() != 1 {
		t.Fatalf("Close count = %d, want 1", metrics.CloseCount())
	}
}

func TestLoopRunWatchdogPassStallBoundedFlush(t *testing.T) {
	env, clock, metrics, logger := newLoopTestEnv()
	metrics.closeStart = make(chan struct{}, 1)
	releaseClose := make(chan struct{})
	metrics.releaseClose = releaseClose
	passStarted := make(chan struct{})
	releasePass := make(chan struct{})
	watchdog := 2 * time.Second
	spec := Spec{
		Name: "fixture", Prefix: "fixture", BatchMetric: "batch_events", OnFailure: Exit, Watchdog: watchdog,
		Setup: loopTestRuntime(func(runtime *Runtime) {
			runtime.Pass = func(context.Context) (Outcome, error) {
				close(passStarted)
				<-releasePass
				return Outcome{Events: 9}, nil
			}
		}),
	}
	done := make(chan error, 1)
	go func() { done <- Run(context.Background(), env, spec) }()
	<-passStarted
	clock.Advance(watchdog)
	<-metrics.closeStart
	batches := metrics.Batches()
	if len(batches) != 1 || batches[0].ok || batches[0].events != 0 ||
		!reflect.DeepEqual(batches[0], loopTestBatch{
			prefix: "fixture", metric: "batch_events", events: 0, duration: watchdog, ok: false, phases: nil,
		}) {
		t.Fatalf("batches = %#v, want one failed stall batch of %v", batches, watchdog)
	}
	select {
	case err := <-done:
		t.Fatalf("Run() returned %v before the bounded flush deadline", err)
	default:
	}
	clock.Advance(WatchdogFlushTimeout)
	err := <-done
	close(releasePass)
	close(releaseClose)
	if err == nil || !errors.Is(err, ErrWatchdogTimeout) {
		t.Fatalf("Run(stall with hung flush) error = %v, want ErrWatchdogTimeout", err)
	}
	var watchdogErr *WatchdogError
	if !errors.As(err, &watchdogErr) || watchdogErr.Phase != "pass" || watchdogErr.Timeout != watchdog {
		t.Fatalf("Run(stall with hung flush) error = %#v, want pass WatchdogError", err)
	}
	logs := logger.Entries()
	if len(logs) != 1 || logs[0].message != "pass exceeded the 2-second watchdog" {
		t.Fatalf("logs = %#v, want only the pass watchdog stall log", logs)
	}
	if metrics.CloseCount() != 1 {
		t.Fatalf("Close count = %d, want 1", metrics.CloseCount())
	}
}

func TestLoopRunGracefulCancellationIdleWait(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	env, clock, metrics, logger := newLoopTestEnv()
	passes := 0
	delay := 60 * time.Second
	spec := Spec{
		Name: "fixture", Prefix: "fixture", BatchMetric: "batch_events", OnFailure: Exit,
		Setup: loopTestRuntime(func(runtime *Runtime) {
			runtime.Pass = func(context.Context) (Outcome, error) {
				passes++
				return Outcome{Events: 0}, nil
			}
			runtime.Delay = func(Outcome, error) time.Duration { return delay }
		}),
	}
	done := make(chan error, 1)
	go func() { done <- Run(ctx, env, spec) }()
	if got := <-clock.sleepStarted; got != delay {
		t.Fatalf("Sleep duration = %v, want %v", got, delay)
	}
	select {
	case err := <-done:
		t.Fatalf("Run() returned %v before the signal", err)
	default:
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run(canceled idle wait) error = %v, want nil", err)
	}
	if passes != 1 {
		t.Fatalf("passes = %d, want 1", passes)
	}
	if sleeps := clock.Sleeps(); len(sleeps) != 1 || sleeps[0] != delay {
		t.Fatalf("sleeps = %v, want [%v]", sleeps, delay)
	}
	if batches := metrics.Batches(); len(batches) != 1 || !batches[0].ok || batches[0].events != 0 {
		t.Fatalf("batches = %#v, want one idle ok batch", batches)
	}
	if metrics.CloseCount() != 1 {
		t.Fatalf("Close count = %d, want 1", metrics.CloseCount())
	}
	if len(logger.Entries()) != 0 {
		t.Fatalf("logs = %#v, want none", logger.Entries())
	}
}

func TestLoopRunGracefulCancellationKeepsInFlightPass(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	env, _, metrics, logger := newLoopTestEnv()
	passStarted := make(chan struct{})
	releasePass := make(chan struct{})
	phases := map[string]float64{"done": 1}
	spec := Spec{
		Name: "fixture", Prefix: "fixture", BatchMetric: "batch_events", OnFailure: Exit,
		Setup: loopTestRuntime(func(runtime *Runtime) {
			runtime.Pass = func(context.Context) (Outcome, error) {
				close(passStarted)
				<-releasePass
				return Outcome{Events: 3, Phases: phases}, nil
			}
			runtime.Delay = func(Outcome, error) time.Duration { return 0 }
		}),
	}
	done := make(chan error, 1)
	go func() { done <- Run(ctx, env, spec) }()
	<-passStarted
	cancel()
	select {
	case err := <-done:
		t.Fatalf("Run() returned %v while the pass was still in flight", err)
	default:
	}
	close(releasePass)
	if err := <-done; err != nil {
		t.Fatalf("Run(canceled in-flight pass) error = %v, want nil", err)
	}
	batches := metrics.Batches()
	if len(batches) != 1 || !batches[0].ok || batches[0].events != 3 ||
		!reflect.DeepEqual(batches[0].phases, phases) {
		t.Fatalf("batches = %#v, want committed pass batch", batches)
	}
	if metrics.CloseCount() != 1 {
		t.Fatalf("Close count = %d, want 1", metrics.CloseCount())
	}
	if len(logger.Entries()) != 0 {
		t.Fatalf("logs = %#v, want none", logger.Entries())
	}
}

type loopTestMethodPhasesError struct {
	cause  error
	phases map[string]float64
}

func (e *loopTestMethodPhasesError) Error() string              { return e.cause.Error() }
func (e *loopTestMethodPhasesError) Unwrap() error              { return e.cause }
func (e *loopTestMethodPhasesError) Phases() map[string]float64 { return e.phases }

type loopTestFieldPhasesError struct {
	Phases map[string]float64
	detail string
}

func (e *loopTestFieldPhasesError) Error() string { return e.detail }

func TestLoopErrorPhasesTypedSources(t *testing.T) {
	methodPhases := map[string]float64{"claimMs": 1}
	wrapped := fmt.Errorf("outer: %w", &loopTestMethodPhasesError{
		cause: errors.New("projection"), phases: methodPhases,
	})
	if got := loopErrorPhases(wrapped); !reflect.DeepEqual(got, methodPhases) {
		t.Fatalf("loopErrorPhases(method) = %v, want %v", got, methodPhases)
	}
	fieldPhases := map[string]float64{"publishMs": 2}
	if got := loopErrorPhases(&loopTestFieldPhasesError{Phases: fieldPhases, detail: "detail"}); !reflect.DeepEqual(got, fieldPhases) {
		t.Fatalf("loopErrorPhases(field) = %v, want %v", got, fieldPhases)
	}
	direct := &PhasedError{Err: errors.New("direct"), Phases: map[string]float64{"queueMs": 3}}
	if got := loopErrorPhases(direct); !reflect.DeepEqual(got, direct.Phases) {
		t.Fatalf("loopErrorPhases(PhasedError) = %v, want %v", got, direct.Phases)
	}
	if got := loopErrorPhases(errors.New("plain")); got != nil {
		t.Fatalf("loopErrorPhases(plain) = %v, want nil", got)
	}
}

func TestLoopGracefulCancellationPassError(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	env, _, metrics, logger := newLoopTestEnv()
	passStarted := make(chan struct{})
	releasePass := make(chan struct{})
	cancelErr := fmt.Errorf("stopped between items: %w", context.Canceled)
	spec := Spec{
		Name: "fixture", Prefix: "fixture", BatchMetric: "batch_events", OnFailure: Exit,
		Setup: loopTestRuntime(func(runtime *Runtime) {
			runtime.Pass = func(context.Context) (Outcome, error) {
				close(passStarted)
				<-releasePass
				return Outcome{}, cancelErr
			}
		}),
	}
	done := make(chan error, 1)
	go func() { done <- Run(ctx, env, spec) }()
	<-passStarted
	cancel()
	close(releasePass)
	if err := <-done; err != nil {
		t.Fatalf("Run(canceled pass error) error = %v, want nil", err)
	}
	batches := metrics.Batches()
	if len(batches) != 1 || batches[0].ok {
		t.Fatalf("batches = %#v, want one failed batch", batches)
	}
	logs := logger.Entries()
	if len(logs) != 1 || logs[0].message != "pass failed" ||
		!strings.Contains(fmt.Sprint(logs[0].fields["error"]), "stopped between items") {
		t.Fatalf("logs = %#v, want pass failed with UTF-8 error text", logs)
	}
	if metrics.CloseCount() != 1 {
		t.Fatalf("Close count = %d, want 1", metrics.CloseCount())
	}
}
