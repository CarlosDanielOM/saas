package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"dimacron/internal/core"
)

func TestSignalDrainsBeforeClose(t *testing.T) {
	ctx, signal := context.WithCancel(t.Context())
	defer signal()
	env := &core.Env{Vars: core.MapVars{}}
	drained, closed := false, 0
	code := run(ctx, env, io.Discard, func(stopping context.Context, _ *core.Env) error {
		signal()
		if stopping.Err() != context.Canceled {
			t.Fatal("dispatch did not see stop signal")
		}
		drained = true
		return nil
	}, func(cleanup context.Context) error {
		closed++
		if _, ok := cleanup.Deadline(); !drained || !ok || cleanup.Err() != nil {
			t.Error("cleanup ran early, unbounded or already canceled")
		}
		return nil
	})
	if code != 0 || closed != 1 {
		t.Fatalf("exit %d, closed %d times", code, closed)
	}
}

func TestFailuresAreRedactedAndCloseOnce(t *testing.T) {
	for _, failure := range []string{"run", "close", "panic", "close panic"} {
		t.Run(failure, func(t *testing.T) {
			env := &core.Env{Args: []string{"--once"}, Vars: core.MapVars{}}
			var stderr bytes.Buffer
			closed := 0
			fail := func(stage string) error {
				if failure == stage {
					return errors.New("sentinel")
				}
				return nil
			}
			code := run(t.Context(), env, &stderr, func(context.Context, *core.Env) error {
				if failure == "panic" {
					panic("sentinel")
				}
				return fail("run")
			}, func(context.Context) error {
				closed++
				if failure == "close panic" {
					panic("sentinel")
				}
				return fail("close")
			})
			if code != 1 || closed != 1 || stderr.Len() == 0 || strings.Contains(stderr.String(), "sentinel") {
				t.Fatalf("exit %d, closed %d times, stderr %q", code, closed, stderr.String())
			}
		})
	}
}

func TestHungDriverCannotExtendExit(t *testing.T) {
	for _, failed := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			env := &core.Env{Vars: core.MapVars{}}
			release := make(chan struct{})
			defer close(release)
			start := time.Now()
			code := run(t.Context(), env, io.Discard, func(context.Context, *core.Env) error {
				if failed {
					return errors.New("watchdog expired")
				}
				return nil
			}, func(context.Context) error {
				<-release // simulates a driver ignoring cancellation
				return nil
			})
			limit := 2 * time.Second
			if failed {
				limit = 100 * time.Millisecond
			}
			if code != 1 || time.Since(start) != limit {
				t.Fatalf("failed=%v: exit %d after %s", failed, code, time.Since(start))
			}
		})
	}
}

func TestWorkerStopDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, signal := context.WithCancel(t.Context())
		defer signal()
		env := &core.Env{Args: []string{"--worker=timer"}, Vars: core.MapVars{}}
		release := make(chan struct{})
		defer close(release)
		start := time.Now()
		closed := 0
		code := run(ctx, env, io.Discard, func(context.Context, *core.Env) error {
			signal()
			<-release
			return nil
		}, func(ctx context.Context) error {
			closed++
			return ctx.Err()
		})
		// At the hard cutoff dispatch still owns the stores. Starting a
		// concurrent close could race a write and exceed the shared deadline.
		if code != 1 || closed != 0 || time.Since(start) != 25*time.Second {
			t.Fatalf("exit %d, closed %d times after %v", code, closed, time.Since(start))
		}
	})
}

type blockedMetrics struct {
	release <-chan struct{}
	flushes int
}

func (*blockedMetrics) Observe(string, string, float64, string) {}
func (m *blockedMetrics) Flush(context.Context) error {
	m.flushes++
	<-m.release
	return nil
}

func TestWatchdogIncludesProviderCloseInExitDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		defer close(release)
		env := core.NewEnv([]string{"--worker=timer"})
		metrics := &blockedMetrics{release: release}
		env.Vars, env.Metrics = core.MapVars{}, metrics
		start := time.Now()
		code := run(t.Context(), env, io.Discard, func(ctx context.Context, e *core.Env) error {
			return core.Run(ctx, e, core.Spec{
				Name: "timer", Prefix: "timer", BatchMetric: "batch", OnFailure: core.Exit,
				Watchdog: time.Second,
				Setup: func(stopping context.Context) (core.Runtime, error) {
					<-stopping.Done()
					return core.Runtime{}, stopping.Err()
				},
			})
		}, func(context.Context) error {
			<-release
			return nil
		})
		synctest.Wait()
		if code != 1 || metrics.flushes != 1 || time.Since(start) != 5*time.Second {
			t.Fatalf("exit %d, flushes %d after %v", code, metrics.flushes, time.Since(start))
		}
	})
}

func TestWorkerSharesGraceWithProviderClose(t *testing.T) {
	for _, hang := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			ctx, signal := context.WithCancel(t.Context())
			defer signal()
			env := &core.Env{Args: []string{"--worker=timer"}, Vars: core.MapVars{}}
			start := time.Now()
			done := make(chan struct{})
			code := run(ctx, env, io.Discard, func(context.Context, *core.Env) error {
				signal()
				time.Sleep(24 * time.Second)
				return nil
			}, func(c context.Context) error {
				defer close(done)
				deadline, ok := c.Deadline()
				if !ok || deadline.Sub(start) != 25*time.Second || c.Err() != nil {
					t.Error("close did not inherit remaining grace")
				}
				if hang {
					<-c.Done()
				}
				return c.Err()
			})
			<-done
			if hang && (code != 1 || time.Since(start) != 25*time.Second) || !hang && (code != 0 || time.Since(start) != 24*time.Second) {
				t.Fatalf("hung close=%t exit=%d after %v", hang, code, time.Since(start))
			}
		})
	}
}
