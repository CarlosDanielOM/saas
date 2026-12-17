package platform

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"time"
)

const (
	// HealthInterval is how often the loop asks a worker for health metrics.
	HealthInterval = 30 * time.Second
	// HealthTimeout bounds one health probe so a stalled probe cannot hold the loop.
	HealthTimeout = 2 * time.Second
	// WatchdogFlushTimeout bounds telemetry flush after a watchdog stall.
	WatchdogFlushTimeout = 4 * time.Second
)

// Outcome is one bounded pass result. Failed marks a partial failure (the pass
// ran to the end but part of it failed); it reports a failed batch but never
// stops a long-running worker by itself. Phases and Ready are job-specific
// pass metadata consumed by the job's Delay/Dry reporting.
type Outcome struct {
	Events int
	Failed bool
	Phases map[string]float64
	Ready  bool
}

// Runtime is the loop returned by Spec.Setup.
type Runtime struct {
	Pass   func(ctx context.Context) (Outcome, error)
	Delay  func(Outcome, error) time.Duration
	Health func(ctx context.Context) (map[string]any, error)
}

// Failure selects what a failed pass does to a long-running worker.
type Failure string

const (
	// Exit stops the job so the supervisor restarts the process.
	Exit Failure = "exit"
	// Retry logs the failure and keeps running after the delay.
	Retry Failure = "retry"
)

// Spec describes one worker loop.
type Spec struct {
	Name        string
	Prefix      string
	BatchMetric string
	DryRun      string
	OnFailure   Failure
	Watchdog    time.Duration
	Setup       func(ctx context.Context, env *Env) (*Runtime, error)
}

// Run executes the shared worker loop ported from worker_loop.ts. It prints
// the dry-run description without connecting or flushing telemetry; otherwise
// it runs Setup, optional 30 s-interval health probes with a 2 s timeout, and
// bounded passes. A watchdog stall cancels work, logs the stall, flushes within
// 4 s and returns a failure. Exit stops on a failed pass; Retry continues.
// Graceful context cancellation returns nil (except an interrupted --once run).
func Run(ctx context.Context, env *Env, spec Spec) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if env == nil {
		env = &Env{}
	}
	if loopHasArg(env.Args, "--dry-run") {
		_, _ = fmt.Fprintln(os.Stdout, spec.DryRun)
		return nil
	}

	clock := env.Clock
	if clock == nil {
		clock = RealClock{}
	}
	once := loopHasArg(env.Args, "--once")

	var (
		worker       *Runtime
		setupErr     error
		setupStalled bool
	)
	if spec.Setup == nil {
		setupErr = errors.New("setup is not defined")
	} else {
		worker, setupErr, setupStalled = loopGuarded(ctx, clock, spec.Watchdog,
			func(workCtx context.Context) (*Runtime, error) {
				return spec.Setup(workCtx, env)
			},
			func() {
				loopLog(env, spec, LogLevelError, loopWatchdogMessage("startup", spec.Watchdog), nil)
			})
	}
	if setupStalled {
		loopFlushBounded(env, clock)
		return &WatchdogError{Phase: "startup", Timeout: spec.Watchdog}
	}
	if setupErr != nil {
		if ctx.Err() != nil && loopIsCancellation(ctx, setupErr) {
			loopFlush(env)
			if once {
				return &OnceError{Cause: setupErr, Reason: "once run interrupted during startup"}
			}
			return nil
		}
		loopLog(env, spec, LogLevelError, "startup failed", map[string]any{"error": setupErr.Error()})
		loopFlush(env)
		return &StartupError{Err: setupErr}
	}
	if worker == nil || worker.Pass == nil {
		if ctx.Err() != nil {
			loopFlush(env)
			if once {
				return &OnceError{Cause: ctx.Err()}
			}
			return nil
		}
		err := errors.New("startup returned no pass function")
		loopLog(env, spec, LogLevelError, "startup failed", map[string]any{"error": err.Error()})
		loopFlush(env)
		return &StartupError{Err: err}
	}

	var (
		lastSuccess    time.Time
		lastSuccessSet bool
		lastHealth     time.Time
		lastHealthSet  bool
		loopErr        error
		onceSucceeded  bool
	)
	healthProber := newLoopHealthProber()

	for ctx.Err() == nil {
		if worker.Health != nil && (!lastHealthSet || clock.Now().Sub(lastHealth) >= HealthInterval) {
			values := healthProber.Probe(ctx, clock, worker.Health)
			lastHealth = clock.Now()
			lastHealthSet = true
			var lastSuccessAge *time.Duration
			if lastSuccessSet {
				age := clock.Now().Sub(lastSuccess)
				lastSuccessAge = &age
			}
			if env.Metrics != nil {
				env.Metrics.Health(loopPrefix(env, spec), values, lastSuccessAge)
			}
			if ctx.Err() != nil {
				break
			}
		}

		startedAt := clock.Now()
		outcome, passErr, stalled := loopGuarded(ctx, clock, spec.Watchdog,
			func(workCtx context.Context) (Outcome, error) {
				return worker.Pass(workCtx)
			},
			func() {
				loopLog(env, spec, LogLevelError, loopWatchdogMessage("pass", spec.Watchdog), nil)
				loopBatch(env, spec, 0, clock.Now().Sub(startedAt), false, nil)
			})
		if stalled {
			loopErr = &WatchdogError{Phase: "pass", Timeout: spec.Watchdog}
			break
		}
		duration := clock.Now().Sub(startedAt)

		if passErr != nil {
			loopLog(env, spec, LogLevelError, "pass failed", map[string]any{"error": passErr.Error()})
			loopBatch(env, spec, 0, duration, false, loopErrorPhases(passErr))
			if once {
				if ctx.Err() != nil && loopIsCancellation(ctx, passErr) {
					loopErr = &OnceError{Cause: passErr, Reason: "once run interrupted before the pass succeeded"}
				} else {
					loopErr = &PassError{Err: loopPassCause(passErr)}
				}
				break
			}
			if ctx.Err() != nil && loopIsCancellation(ctx, passErr) {
				break
			}
			if spec.OnFailure == Exit {
				loopErr = &PassError{Err: loopPassCause(passErr)}
				break
			}
			delay := loopDelay(worker, Outcome{}, passErr)
			if ctx.Err() != nil {
				break
			}
			if delay > 0 {
				_ = clock.Sleep(ctx, delay)
				if ctx.Err() != nil {
					break
				}
			} else {
				runtime.Gosched()
			}
			continue
		}

		succeeded := !outcome.Failed
		loopBatch(env, spec, outcome.Events, duration, succeeded, outcome.Phases)
		if succeeded && outcome.Events > 0 {
			lastSuccess = clock.Now()
			lastSuccessSet = true
		}

		if once {
			switch {
			case !succeeded && ctx.Err() != nil:
				loopErr = &OnceError{Cause: ctx.Err(), Reason: "once run interrupted before the pass succeeded"}
			case !succeeded:
				loopErr = &PassError{Err: errors.New("pass reported failure")}
			case ctx.Err() != nil:
				loopErr = &OnceError{Cause: ctx.Err(), Reason: "once run interrupted"}
			default:
				onceSucceeded = true
			}
			break
		}

		delay := loopDelay(worker, outcome, nil)
		if ctx.Err() != nil {
			break
		}
		if delay > 0 {
			_ = clock.Sleep(ctx, delay)
			if ctx.Err() != nil {
				break
			}
		} else {
			runtime.Gosched()
		}
	}

	if once && loopErr == nil && !onceSucceeded {
		loopErr = &OnceError{Cause: ctx.Err(), Reason: "once run interrupted before the pass succeeded"}
	}

	var watchdogErr *WatchdogError
	if errors.As(loopErr, &watchdogErr) {
		loopFlushBounded(env, clock)
	} else {
		loopFlush(env)
	}
	return loopErr
}

// loopGuarded runs work with an optional watchdog. When the watchdog fires it
// logs via onStall, cancels the work context, and returns stalled without
// waiting for hung work to finish. The caller exits failure; in production the
// worker process exits on return.
func loopGuarded[T any](ctx context.Context, clock Clock, watchdog time.Duration,
	work func(context.Context) (T, error), onStall func()) (value T, err error, stalled bool) {
	if watchdog <= 0 {
		value, err = work(ctx)
		return value, err, false
	}
	workCtx, cancel := context.WithCancel(ctx)
	type result struct {
		value T
		err   error
	}
	done := make(chan result, 1)
	// Register the timer before starting work so a fake clock advanced as soon
	// as the pass signals startup always observes the watchdog deadline.
	timer := clock.After(watchdog)
	go func() {
		v, e := work(workCtx)
		done <- result{value: v, err: e}
	}()
	select {
	case res := <-done:
		cancel()
		return res.value, res.err, false
	case <-timer:
		if onStall != nil {
			onStall()
		}
		cancel()
		var zero T
		return zero, nil, true
	}
}

func loopHasArg(args []string, flag string) bool {
	for _, arg := range args {
		if arg == flag {
			return true
		}
	}
	return false
}

func loopPrefix(env *Env, spec Spec) string {
	if spec.Prefix != "" {
		return spec.Prefix
	}
	if env != nil {
		return env.Prefix
	}
	return ""
}

func loopBatch(env *Env, spec Spec, events int, duration time.Duration, ok bool, phases map[string]float64) {
	if env == nil || env.Metrics == nil {
		return
	}
	env.Metrics.Batch(loopPrefix(env, spec), spec.BatchMetric, events, duration, ok, phases)
}

func loopLog(env *Env, spec Spec, level, message string, fields map[string]any) {
	if env == nil || env.Log == nil {
		return
	}
	worker := spec.Name
	if worker == "" {
		worker = env.Name
	}
	_ = env.Log.Log(context.Background(), level, worker, message, fields, LogOptions{
		Destination: LogDestinationConsole,
	})
}

func loopDelay(worker *Runtime, outcome Outcome, err error) time.Duration {
	if worker == nil || worker.Delay == nil {
		return 0
	}
	return worker.Delay(outcome, err)
}

func loopFlush(env *Env) {
	if env == nil || env.Metrics == nil {
		return
	}
	_ = env.Metrics.Close(context.Background())
}

// loopFlushBounded flushes telemetry but waits no more than WatchdogFlushTimeout
// (4 s) for a hung Close after a watchdog stall.
func loopFlushBounded(env *Env, clock Clock) {
	if env == nil || env.Metrics == nil {
		return
	}
	flushCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	timer := clock.After(WatchdogFlushTimeout)
	done := make(chan struct{}, 1)
	go func() {
		_ = env.Metrics.Close(flushCtx)
		done <- struct{}{}
	}()
	select {
	case <-done:
	case <-timer:
		cancel()
	}
}

func loopWatchdogMessage(phase string, timeout time.Duration) string {
	return fmt.Sprintf("%s exceeded the %s-second watchdog", phase, loopSeconds(timeout))
}

func loopSeconds(d time.Duration) string {
	return strconv.FormatFloat(d.Seconds(), 'f', -1, 64)
}
