package core

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

func TestWatchdogCancelsSetupBeforeFlushing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rec := &loopRecorder{}
		env := &Env{Clock: RealClock{}, Log: rec, Metrics: rec}
		setup := make(chan context.Context, 1)
		spec := loopSpec(Exit, func(ctx context.Context) (Runtime, error) {
			setup <- ctx
			<-ctx.Done()
			return Runtime{}, ctx.Err()
		})
		spec.Watchdog = time.Second
		rec.flush = func(context.Context) error {
			if (<-setup).Err() != context.Canceled {
				t.Error("startup still active during watchdog flush")
			}
			return nil
		}
		start := time.Now()
		err := Run(t.Context(), env, spec)
		if !errors.Is(err, ErrWatchdog) || time.Since(start) != spec.Watchdog || rec.flushCount() != 1 {
			t.Fatalf("err %v after %v, flushes %d", err, time.Since(start), rec.flushCount())
		}
	})
}

func TestStopAllowsPassToFinishBeforeWatchdogAndDrainAfterward(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rec := &loopRecorder{}
		env := &Env{Clock: RealClock{}, Log: rec, Metrics: rec}
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		const watchdog = time.Second
		const work = watchdog - time.Millisecond
		spec := loopSpec(Exit, func(stopping context.Context) (Runtime, error) {
			return Runtime{
				Pass: func(pass context.Context) (Outcome, error) {
					stop()
					if stopping.Err() != context.Canceled {
						t.Error("setup did not receive the stop")
					}
					return Outcome{Events: 1}, env.Clock.Sleep(pass, work)
				},
				Delay: func(*Outcome) time.Duration { return time.Minute },
				Close: func(c context.Context) error {
					// The completed pass's deadline falls during cleanup.
					return env.Clock.Sleep(c, time.Second)
				},
			}, nil
		})
		spec.Watchdog = watchdog
		start := time.Now()
		rec.flush = func(c context.Context) error {
			if c.Err() != nil || time.Since(start) != work+time.Second {
				t.Errorf("flush at %v, context error %v", time.Since(start), c.Err())
			}
			return nil
		}
		err := Run(ctx, env, spec)
		got := rec.batches()
		if err != nil || len(got) != 1 || got[0].outcome != "ok" || got[0].value != 1 || rec.flushCount() != 1 || len(rec.messages()) != 0 {
			t.Fatalf("err %v, batches %v, flushes %d, logs %v", err, got, rec.flushCount(), rec.messages())
		}
	})
}

func TestHungProbeDoesNotAccumulateCalls(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rec := &loopRecorder{}
		env := &Env{Clock: RealClock{}, Log: rec, Metrics: rec}
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		release := make(chan struct{})
		defer close(release)
		calls, passes := 0, 0
		err := Run(ctx, env, loopSpec(Exit, withRuntime(Runtime{
			Health: func(context.Context) (Health, error) {
				calls++
				<-release
				return Health{}, nil
			},
			Pass: func(context.Context) (Outcome, error) {
				passes++
				if passes == 3 {
					stop()
				}
				return Outcome{}, nil
			},
			Delay: func(*Outcome) time.Duration { return HealthInterval },
		})))
		synctest.Wait()
		failures := 0
		for _, row := range rec.metrics() {
			if row.name == "fixture.health_errors" {
				failures++
			}
		}
		if err != nil || failures != 3 || calls != 1 || passes != 3 {
			t.Fatalf("err %v, failures %d, calls %d, passes %d", err, failures, calls, passes)
		}
	})
}
