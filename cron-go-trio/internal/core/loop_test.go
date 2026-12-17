package core

import (
	"bytes"
	"context"
	"errors"
	"math"
	"slices"
	"testing"
	"time"
)

func TestDryRunPrintsAndNeverSetsUpOrFlushes(t *testing.T) {
	f := newLoopFixture("--dry-run")
	var out bytes.Buffer
	f.env.Stdout = &out
	err := Run(context.Background(), f.env, loopSpec(Exit, func(context.Context) (Runtime, error) {
		t.Fatal("dry run ran setup")
		return Runtime{}, nil
	}))
	if err != nil || out.String() != "dry\n" || len(f.rec.metrics()) != 0 || f.rec.flushCount() != 0 || len(f.clock.armed) != 0 {
		t.Fatalf("err %v, out %q, metrics %v, flushes %d", err, out.String(), f.rec.metrics(), f.rec.flushCount())
	}
}

func TestInvalidSpecsFailBeforeAnything(t *testing.T) {
	f := newLoopFixture("--dry-run")
	var out bytes.Buffer
	f.env.Stdout = &out
	good := loopSpec(Exit, withRuntime(Runtime{}))
	for _, bad := range []func(*Spec){
		func(s *Spec) { s.Setup = nil }, func(s *Spec) { s.OnFailure = "" }, func(s *Spec) { s.OnFailure = "Exit" },
		func(s *Spec) { s.Watchdog = -time.Second }, func(s *Spec) { s.Prefix = "" }, func(s *Spec) { s.BatchMetric = "" },
	} {
		s := good
		bad(&s)
		if err := Run(context.Background(), f.env, s); err == nil {
			t.Errorf("accepted %+v", s)
		}
	}
	if out.Len() != 0 {
		t.Fatal("an invalid spec printed its dry run")
	}
}

func TestReadyPassesRunBackToBackAndAStopLetsThePassInFlightFinish(t *testing.T) {
	f := newLoopFixture()
	ctx, stop := context.WithCancel(context.Background())
	passes, delays := 0, []int{}
	err := Run(ctx, f.env, loopSpec(Exit, withRuntime(Runtime{
		Pass: func(pass context.Context) (Outcome, error) {
			passes++
			if passes == 3 {
				stop()
				if pass.Err() != nil {
					t.Error("the stop cancelled the pass in flight")
				}
			}
			f.clock.Advance(7 * time.Millisecond)
			return Outcome{Events: passes, Phases: Phases{"claimMs": 1}}, nil
		},
		Delay: func(o *Outcome) time.Duration { delays = append(delays, o.Events); return 0 },
	})))
	if err != nil || passes != 3 || !slices.Equal(delays, []int{1, 2, 3}) || f.rec.flushCount() != 1 {
		t.Fatalf("err %v passes %d delays %v flushes %d", err, passes, delays, f.rec.flushCount())
	}
	var want []loopMetric
	for i := 1; i <= 3; i++ {
		want = append(want, loopMetric{"worker", "fixture.batch_events", float64(i), "ok"},
			loopMetric{"queue_run", "fixture.project_batch", 7, "ok"}, loopMetric{"queue_run", "fixture.phase.claimMs", 1, "ok"})
	}
	if got := f.rec.metrics(); !slices.Equal(got, want) {
		t.Fatalf("metrics = %v", got)
	}
}

func TestAnIdleWaitIsCutShortByAStop(t *testing.T) {
	f := newLoopFixture()
	ctx, stop := context.WithCancel(context.Background())
	done := startLoop(ctx, f.env, loopSpec(Exit, withRuntime(Runtime{
		Pass:  func(context.Context) (Outcome, error) { return Outcome{}, nil },
		Delay: func(*Outcome) time.Duration { return time.Minute },
	})))
	f.clock.expectTimer(t, time.Minute)
	stop()
	if err := awaitLoop(t, done); err != nil {
		t.Fatal(err)
	}
	if got := f.rec.batches(); !slices.Equal(got, []loopMetric{{"worker", "fixture.batch_events", 0, "idle"}}) {
		t.Fatalf("batches = %v", got)
	}
}

func TestAFailedPassExitsOrIsRetriedWithANilOutcome(t *testing.T) {
	f := newLoopFixture()
	err := Run(context.Background(), f.env, loopSpec(Exit, withRuntime(Runtime{
		Pass:  func(context.Context) (Outcome, error) { return Outcome{}, errors.New("storage") },
		Delay: func(*Outcome) time.Duration { t.Fatal("an exiting worker asked for a delay"); return 0 },
	})))
	if !errors.Is(err, ErrPassFailed) || !slices.Equal(f.rec.messages(), []string{"pass failed"}) || f.rec.flushCount() != 1 {
		t.Fatalf("err %v logs %v", err, f.rec.messages())
	}
	want := []loopMetric{{"worker", "fixture.batch_events", 0, "error"}, {"queue_run", "fixture.project_batch", 0, "error"}}
	if got := f.rec.metrics(); !slices.Equal(got, want) {
		t.Fatalf("metrics = %v", got)
	}

	r := newLoopFixture()
	ctx, stop := context.WithCancel(context.Background())
	passes, seen := 0, []*Outcome{}
	err = Run(ctx, r.env, loopSpec(Retry, withRuntime(Runtime{
		Pass: func(context.Context) (Outcome, error) {
			if passes++; passes < 3 {
				return Outcome{}, errors.New("storage")
			}
			stop()
			return Outcome{Events: 4}, nil
		},
		Delay: func(o *Outcome) time.Duration { seen = append(seen, o); return 0 },
	})))
	if err != nil || len(seen) != 3 || seen[0] != nil || seen[1] != nil || seen[2].Events != 4 {
		t.Fatalf("err %v delays %v", err, seen)
	}
	if got := r.rec.batches(); !slices.Equal(got, []loopMetric{{"worker", "fixture.batch_events", 0, "error"},
		{"worker", "fixture.batch_events", 0, "error"}, {"worker", "fixture.batch_events", 4, "ok"}}) {
		t.Fatalf("batches = %v", got)
	}
}

func TestAnAbortedPassReportsOnlyThePhasesItFinished(t *testing.T) {
	f := newLoopFixture()
	err := Run(context.Background(), f.env, loopSpec(Exit, withRuntime(Runtime{
		Pass: func(context.Context) (Outcome, error) {
			return Outcome{Events: 5, Phases: Phases{"projectMs": 2, "claimMs": 3, "bad": math.NaN()}}, errors.New("projection")
		},
		Delay: func(*Outcome) time.Duration { return 0 },
	})))
	want := []loopMetric{{"worker", "fixture.batch_events", 0, "error"}, {"queue_run", "fixture.project_batch", 0, "error"},
		{"queue_run", "fixture.phase.claimMs", 3, "error"}, {"queue_run", "fixture.phase.projectMs", 2, "error"}}
	if got := f.rec.metrics(); !errors.Is(err, ErrPassFailed) || !slices.Equal(got, want) {
		t.Fatalf("err %v metrics %v", err, got)
	}
}

func TestAPanickingPassIsAFailedPass(t *testing.T) {
	f := newLoopFixture()
	ctx, stop := context.WithCancel(context.Background())
	passes := 0
	err := Run(ctx, f.env, loopSpec(Retry, withRuntime(Runtime{
		Pass: func(context.Context) (Outcome, error) {
			if passes++; passes == 1 {
				panic("boom")
			}
			stop()
			return Outcome{}, nil
		},
		Delay: func(*Outcome) time.Duration { return 0 },
	})))
	if err != nil || passes != 2 || f.rec.logs[0].message != "pass failed" || f.rec.logs[0].fields["type"] != "core.panicError" {
		t.Fatalf("err %v logs %v", err, f.rec.logs)
	}
}

func TestOnceRunsOnePassAndReportsAnyFailure(t *testing.T) {
	for _, tc := range []struct {
		name    string
		policy  string
		outcome Outcome
		err     error
		fails   bool
	}{
		{"success", Exit, Outcome{Events: 1}, nil, false},
		{"idle", Retry, Outcome{}, nil, false},
		{"retrying worker fails", Retry, Outcome{}, errors.New("x"), true},
		{"partial failure", Exit, Outcome{Events: 3, Failed: true}, nil, true},
	} {
		f := newLoopFixture("--once")
		passes := 0
		err := Run(context.Background(), f.env, loopSpec(tc.policy, withRuntime(Runtime{
			Pass:  func(context.Context) (Outcome, error) { passes++; return tc.outcome, tc.err },
			Delay: func(*Outcome) time.Duration { t.Fatal("once asked for a delay"); return 0 },
		})))
		if passes != 1 || (err != nil) != tc.fails || (tc.fails && !errors.Is(err, ErrPassFailed)) || f.rec.flushCount() != 1 {
			t.Errorf("%s: passes %d err %v", tc.name, passes, err)
		}
	}
}

func TestAPartialFailureIsAFailedBatchButNeverEndsTheWorker(t *testing.T) {
	f := newLoopFixture()
	ctx, stop := context.WithCancel(context.Background())
	passes, waits := 0, []bool{}
	var setupCtx context.Context
	err := Run(ctx, f.env, loopSpec(Exit, func(stopping context.Context) (Runtime, error) {
		setupCtx = stopping
		return Runtime{
			Pass: func(context.Context) (Outcome, error) {
				if passes++; passes == 2 {
					stop()
				}
				return Outcome{Events: 3, Failed: passes == 1, Phases: Phases{"queueMs": 2}}, nil
			},
			Delay: func(o *Outcome) time.Duration { waits = append(waits, o.Failed); return 0 },
		}, nil
	}))
	if err != nil || !slices.Equal(waits, []bool{true, false}) || setupCtx.Err() == nil {
		t.Fatalf("err %v waits %v", err, waits)
	}
	want := []loopMetric{{"worker", "fixture.batch_events", 0, "error"}, {"queue_run", "fixture.project_batch", 0, "error"},
		{"queue_run", "fixture.phase.queueMs", 2, "error"}, {"worker", "fixture.batch_events", 3, "ok"},
		{"queue_run", "fixture.project_batch", 0, "ok"}, {"queue_run", "fixture.phase.queueMs", 2, "ok"}}
	if got := f.rec.metrics(); !slices.Equal(got, want) {
		t.Fatalf("metrics = %v", got)
	}
}

func TestStartupFailuresExitWithoutAPass(t *testing.T) {
	for name, setup := range map[string]func(context.Context) (Runtime, error){
		"error":      func(context.Context) (Runtime, error) { return Runtime{}, errors.New("no database") },
		"panic":      func(context.Context) (Runtime, error) { panic("no database") },
		"incomplete": withRuntime(Runtime{Pass: func(context.Context) (Outcome, error) { return Outcome{}, nil }}),
	} {
		f := newLoopFixture()
		err := Run(context.Background(), f.env, loopSpec(Retry, setup))
		if !errors.Is(err, ErrStartup) || !slices.Equal(f.rec.messages(), []string{"startup failed"}) || len(f.rec.metrics()) != 0 {
			t.Errorf("%s: err %v logs %v metrics %v", name, err, f.rec.messages(), f.rec.metrics())
		}
	}
}

func TestHealthRunsFirstThenEvery30SecondsWithTheLastSuccessAge(t *testing.T) {
	f := newLoopFixture()
	ctx, stop := context.WithCancel(context.Background())
	passes := 0
	err := Run(ctx, f.env, loopSpec(Exit, withRuntime(Runtime{
		Pass: func(context.Context) (Outcome, error) {
			f.clock.Advance(HealthInterval / 2)
			if passes++; passes == 4 {
				stop()
			}
			events := 1
			if passes == 1 {
				events = 0
			}
			return Outcome{Events: events}, nil
		},
		Delay: func(*Outcome) time.Duration { return 0 },
		Health: func(context.Context) (Health, error) {
			if passes == 2 {
				return nil, errors.New("probe")
			}
			return Health{"backlog_channels": passes, "stale": true, "note": "text", "missing": nil}, nil
		},
	})))
	var health []loopMetric
	for _, row := range f.rec.metrics() {
		if row.kind == "worker" && row.name != "fixture.batch_events" {
			health = append(health, row)
		}
	}
	// At start; after two passes the probe fails: reported as unknown, never
	// as an empty backlog, with the age of the success that just happened.
	want := []loopMetric{{"worker", "fixture.health_query", 1, ""}, {"worker", "fixture.backlog_channels", 0, ""},
		{"worker", "fixture.stale", 1, ""}, {"worker", "fixture.health_query", 0, ""},
		{"worker", "fixture.health_errors", 1, "error"}, {"worker", "fixture.last_success_age_ms", 0, ""}}
	if err != nil || !slices.Equal(health, want) || len(f.rec.batches()) != 4 {
		t.Fatalf("err %v health %v", err, health)
	}
}

func TestASlowHealthProbeIsReportedAsFailedAndCancelled(t *testing.T) {
	f := newLoopFixture()
	ctx, stop := context.WithCancel(context.Background())
	probeEnded := make(chan error, 1)
	done := startLoop(ctx, f.env, loopSpec(Exit, withRuntime(Runtime{
		Pass:  func(context.Context) (Outcome, error) { stop(); return Outcome{}, nil },
		Delay: func(*Outcome) time.Duration { return 0 },
		Health: func(probe context.Context) (Health, error) {
			<-probe.Done()
			probeEnded <- probe.Err()
			return Health{"late": 1}, nil
		},
	})))
	f.clock.expectTimer(t, HealthTimeout)
	f.clock.Advance(HealthTimeout)
	if err := awaitLoop(t, done); err != nil {
		t.Fatal(err)
	}
	if err := <-probeEnded; !errors.Is(err, context.Canceled) {
		t.Fatalf("probe context: %v", err)
	}
	got := f.rec.metrics()[:2]
	if !slices.Equal(got, []loopMetric{{"worker", "fixture.health_query", 0, ""}, {"worker", "fixture.health_errors", 1, "error"}}) {
		t.Fatalf("health = %v", got)
	}
}

func TestAPassThatOutlivesTheWatchdogFailsTheBatchAndReturns(t *testing.T) {
	f := newLoopFixture()
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	started := make(chan context.Context, 1)
	passEnded := make(chan error, 1)
	s := loopSpec(Retry, withRuntime(Runtime{
		Pass: func(pass context.Context) (Outcome, error) {
			started <- pass
			<-pass.Done()
			passEnded <- pass.Err()
			return Outcome{}, nil
		},
		Delay: func(*Outcome) time.Duration { return 0 },
		Close: func(context.Context) error { t.Error("closed a runtime whose pass is still running"); return nil },
	}))
	s.Watchdog = 20 * time.Millisecond
	done := startLoop(ctx, f.env, s)
	f.clock.expectTimer(t, s.Watchdog) // setup's watchdog
	f.clock.expectTimer(t, s.Watchdog) // pass's watchdog
	// Arming the timer doesn't guarantee the pass goroutine has started.
	// Check cancellation here, before advancing the clock can expire it.
	pass := <-started
	stop()
	if pass.Err() != nil {
		t.Error("a stop cancelled the stalled pass before the watchdog")
	}
	f.clock.Advance(s.Watchdog)
	err := awaitLoop(t, done)
	if !errors.Is(err, ErrWatchdog) || !errors.Is(<-passEnded, context.Canceled) {
		t.Fatalf("err %v", err)
	}
	if msgs := f.rec.messages(); len(msgs) != 1 || msgs[0] != "pass exceeded the 0.02-second watchdog" {
		t.Fatalf("logs %v", msgs)
	}
	want := []loopMetric{{"worker", "fixture.batch_events", 0, "error"}, {"queue_run", "fixture.project_batch", 20, "error"}}
	if got := f.rec.metrics(); !slices.Equal(got, want) || f.rec.flushCount() != 1 {
		t.Fatalf("metrics %v flushes %d", got, f.rec.flushCount())
	}
}

func TestAStalledStartupAndAHungFlushStayBounded(t *testing.T) {
	f := newLoopFixture()
	release := make(chan struct{})
	defer close(release)
	flushEnded := make(chan error, 1)
	f.rec.flush = func(ctx context.Context) error { <-ctx.Done(); flushEnded <- ctx.Err(); return ctx.Err() }
	s := loopSpec(Exit, func(context.Context) (Runtime, error) { <-release; return Runtime{}, nil })
	s.Watchdog = time.Second
	done := startLoop(context.Background(), f.env, s)
	f.clock.expectTimer(t, time.Second)
	f.clock.Advance(time.Second)
	f.clock.expectTimer(t, FlushTimeout)
	f.clock.Advance(FlushTimeout)
	if err := awaitLoop(t, done); !errors.Is(err, ErrWatchdog) {
		t.Fatalf("err %v", err)
	}
	if !errors.Is(<-flushEnded, context.Canceled) {
		t.Fatal("the abandoned flush was not cancelled")
	}
	if msgs := f.rec.messages(); !slices.Equal(msgs, []string{"startup exceeded the 1-second watchdog", "metrics flush failed"}) {
		t.Fatalf("logs %v", msgs)
	}
}

func TestCloseRunsOnceAfterTheLoopWithinItsBound(t *testing.T) {
	f := newLoopFixture("--once")
	closes, closeEnded := 0, make(chan error, 1)
	done := startLoop(context.Background(), f.env, loopSpec(Exit, withRuntime(Runtime{
		Pass:  func(context.Context) (Outcome, error) { return Outcome{Events: 1}, nil },
		Delay: func(*Outcome) time.Duration { return 0 },
		Close: func(ctx context.Context) error { closes++; <-ctx.Done(); closeEnded <- ctx.Err(); return nil },
	})))
	f.clock.expectTimer(t, CloseTimeout)
	f.clock.Advance(CloseTimeout)
	err := awaitLoop(t, done)
	if ended := <-closeEnded; err != nil || closes != 1 || !errors.Is(ended, context.Canceled) {
		t.Fatalf("err %v closes %d", err, closes)
	}
	if msgs := f.rec.messages(); !slices.Equal(msgs, []string{"close failed"}) || f.rec.flushCount() != 1 {
		t.Fatalf("logs %v", msgs)
	}
}

func TestAStopBeforeTheFirstPassRunsNoPass(t *testing.T) {
	f := newLoopFixture()
	ctx, stop := context.WithCancel(context.Background())
	stop()
	err := Run(ctx, f.env, loopSpec(Exit, withRuntime(Runtime{
		Pass:  func(context.Context) (Outcome, error) { t.Fatal("ran a pass after a stop"); return Outcome{}, nil },
		Delay: func(*Outcome) time.Duration { return 0 },
	})))
	if err != nil || len(f.rec.metrics()) != 0 || f.rec.flushCount() != 1 {
		t.Fatalf("err %v", err)
	}
}

func TestHealthValueTypes(t *testing.T) {
	for v, want := range map[any]float64{true: 1, false: 0, int64(-4): -4, uint8(7): 7, float32(1.5): 1.5, 2.25: 2.25} {
		if got, ok := healthValue(v); !ok || got != want {
			t.Errorf("%T(%v) = %v %v", v, v, got, ok)
		}
	}
	for _, v := range []any{nil, "3", math.Inf(1), math.NaN(), []int{1}} {
		if _, ok := healthValue(v); ok {
			t.Errorf("%T(%v) was reported", v, v)
		}
	}
}
