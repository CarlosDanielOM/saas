package core

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"time"
)

const (
	// HealthInterval is the least time between two health probes.
	HealthInterval = 30 * time.Second
	// HealthTimeout bounds one probe; a slow probe is reported as failed.
	HealthTimeout = 2 * time.Second
	// Reserve the final provider close inside the four-second watchdog
	// exit budget. Two consecutive 1.8 s telemetry sends still fit.
	FailedCloseTimeout = 100 * time.Millisecond
	FlushTimeout       = 4*time.Second - FailedCloseTimeout
	// CloseTimeout bounds Runtime.Close. Close and the final flush together
	// stay well inside the supervisor's 25 s shutdown grace.
	CloseTimeout = 5 * time.Second
)

// Errors Run wraps; any non-nil result means the process should exit 1.
var (
	ErrStartup    = errors.New("worker startup failed")
	ErrPassFailed = errors.New("worker pass failed")
	ErrWatchdog   = errors.New("worker watchdog expired")
)

// Run is the loop every supervised worker shares (TS runWorker): one bounded
// pass at a time with batch, phase and health metrics, a watchdog, and a
// shutdown that never cancels the pass in flight. ctx is the stopping
// context: when it ends the loop finishes the current pass, closes the
// runtime, flushes metrics and returns. --dry-run prints spec.DryRun to
// env.Stdout and returns before setup; --once runs a single pass.
func Run(ctx context.Context, env *Env, spec Spec) error {
	if err := spec.validate(); err != nil {
		return err
	}
	if env.HasArg("--dry-run") {
		out := env.Stdout
		if out == nil {
			out = os.Stdout
		}
		_, err := fmt.Fprintln(out, spec.DryRun)
		return err
	}
	env.StartTelemetry()
	l := &loop{ctx: ctx, env: env, spec: spec, metrics: workerMetrics{env.Metrics, spec.Prefix, spec.BatchMetric}}
	return l.run(env.HasArg("--once"))
}

func (s Spec) validate() error {
	var problem string
	switch {
	case s.Name == "" || s.Prefix == "" || s.BatchMetric == "":
		problem = "Name, Prefix and BatchMetric are required"
	case s.OnFailure != Exit && s.OnFailure != Retry:
		problem = fmt.Sprintf("OnFailure must be %q or %q", Exit, Retry)
	case s.Setup == nil:
		problem = "Setup is required"
	case s.Watchdog < 0:
		problem = "Watchdog must not be negative"
	default:
		return nil
	}
	return fmt.Errorf("core.Run: invalid spec %q: %s", s.Name, problem)
}

type loop struct {
	ctx       context.Context
	env       *Env
	spec      Spec
	metrics   workerMetrics
	probeDone <-chan struct{}
}

func (l *loop) run(once bool) error {
	clock := l.env.Clock
	stopping, stop := context.WithCancel(l.ctx)
	defer stop()
	rt, stalled, err := within(stopping, clock, l.spec.Watchdog, l.spec.Setup)
	if stalled {
		stop()
		return l.stall("startup", nil)
	}
	if err == nil && (rt.Pass == nil || rt.Delay == nil) {
		err = errors.New("runtime has no Pass or Delay")
	}
	if err != nil {
		stop()
		l.logError("startup failed", err)
		l.flush()
		return fmt.Errorf("%s: %w: %w", l.spec.Name, ErrStartup, err)
	}

	var result error
	lastSuccess, lastHealth := time.Time{}, time.Time{}
	for l.ctx.Err() == nil {
		if rt.Health != nil && (lastHealth.IsZero() || clock.Now().Sub(lastHealth) >= HealthInterval) {
			lastHealth = l.probe(rt.Health, lastSuccess)
			if l.ctx.Err() != nil {
				break
			}
		}
		endPass := BeginWorkerPass(l.env)
		started := clock.Now()
		passCtx, cancel := detached(l.ctx)
		outcome, stalled, err := within(passCtx, clock, l.spec.Watchdog, rt.Pass)
		cancel() // after a stall this tells the abandoned pass to stop
		if stalled {
			stop()
			endPass(0, ErrWatchdog)
			return l.stall("pass", func() { l.metrics.batch(0, clock.Now().Sub(started), false, nil) })
		}
		if err != nil {
			l.logError("pass failed", err)
			outcome.Events = 0 // an aborted pass reports no events, only the phases it finished
		}
		succeeded := err == nil && !outcome.Failed
		if succeeded {
			endPass(outcome.Events, nil)
		} else {
			endPass(0, ErrPassFailed)
		}
		l.metrics.batch(outcome.Events, clock.Now().Sub(started), succeeded, outcome.Phases)
		if succeeded && outcome.Events > 0 {
			lastSuccess = clock.Now()
		}
		if err != nil && l.spec.OnFailure == Exit {
			result = fmt.Errorf("%s: %w: %w", l.spec.Name, ErrPassFailed, err)
			break
		}
		if once {
			if err != nil {
				result = fmt.Errorf("%s: %w: %w", l.spec.Name, ErrPassFailed, err)
			} else if outcome.Failed {
				result = fmt.Errorf("%s: %w: the pass reported a partial failure", l.spec.Name, ErrPassFailed)
			}
			break
		}
		var delay time.Duration
		if err != nil {
			delay = rt.Delay(nil)
		} else {
			delay = rt.Delay(&outcome)
		}
		if delay > 0 {
			_ = clock.Sleep(l.ctx, delay) // a stop cuts the wait short; the loop condition ends it
		}
	}
	stop()
	l.close(rt.Close)
	l.flush()
	return result
}

// probe runs one bounded health check and returns when it finished. A failed
// or slow probe never fails a pass.
func (l *loop) probe(health func(context.Context) (Health, error), lastSuccess time.Time) time.Time {
	values, ok := l.healthValues(health)
	now := l.env.Clock.Now()
	age := time.Duration(-1)
	if !lastSuccess.IsZero() {
		age = now.Sub(lastSuccess)
	}
	l.metrics.health(values, ok, age)
	workerHealth(l.env, values, ok)
	return now
}

// An uncooperative probe must not accumulate one goroutine per interval.
// Report it as unavailable until the previous call actually returns.
func (l *loop) healthValues(health func(context.Context) (Health, error)) (Health, bool) {
	if l.probeDone != nil {
		select {
		case <-l.probeDone:
		default:
			return nil, false
		}
	}
	done := make(chan struct{})
	l.probeDone = done
	ctx, cancel := detached(l.ctx)
	defer cancel()
	values, stalled, err := within(ctx, l.env.Clock, HealthTimeout, func(c context.Context) (Health, error) {
		defer close(done)
		return health(c)
	})
	return values, err == nil && !stalled
}

// stall handles a startup or pass that outlived the watchdog: a stalled
// operation must not outlive its lease, so Run returns at once and leaves the
// abandoned call behind for the process exit to end.
func (l *loop) stall(what string, report func()) error {
	WorkerWatchdog(l.env)
	seconds := strconv.FormatFloat(l.spec.Watchdog.Seconds(), 'f', -1, 64)
	l.env.Log.Error(what+" exceeded the "+seconds+"-second watchdog", Fields{"worker": l.spec.Name})
	if report != nil {
		report()
	}
	l.flush()
	return fmt.Errorf("%s: %w: %s exceeded %v", l.spec.Name, ErrWatchdog, what, l.spec.Watchdog)
}

func (l *loop) close(closeFn func(context.Context) error) {
	if closeFn == nil {
		return
	}
	ctx, cancel := detached(l.ctx)
	defer cancel()
	_, stalled, err := within(ctx, l.env.Clock, CloseTimeout, func(c context.Context) (struct{}, error) {
		return struct{}{}, closeFn(c)
	})
	if stalled {
		err = timeoutError{"close"}
	}
	if err != nil {
		l.env.Log.Warn("close failed", errorFields(l.spec.Name, err))
	}
}

// flush drains metrics within FlushTimeout, even after the stopping context ended.
func (l *loop) flush() {
	ctx, cancel := detached(l.ctx)
	defer cancel()
	_, stalled, err := within(ctx, l.env.Clock, FlushTimeout, func(c context.Context) (struct{}, error) {
		// Stop the sampler before the final drain. Env.Close calls the same
		// idempotent shutdown for processes that don't use the shared loop.
		if _, ok := l.env.Metrics.(*telemetry); ok {
			return struct{}{}, l.env.DrainTelemetry(c)
		}
		return struct{}{}, l.env.Metrics.Flush(c)
	})
	if stalled {
		err = timeoutError{"flush"}
	}
	if err != nil {
		l.env.Log.Warn("metrics flush failed", errorFields(l.spec.Name, err))
	}
}

func (l *loop) logError(message string, err error) {
	l.env.Log.Error(message, errorFields(l.spec.Name, err))
}
