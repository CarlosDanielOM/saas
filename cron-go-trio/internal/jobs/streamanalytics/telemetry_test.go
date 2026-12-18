package streamanalytics

import (
	"context"
	"errors"
	"testing"
	"time"

	"dimacron/internal/activity/fakes"
	"dimacron/internal/core"
	"dimacron/internal/workertest"
	"github.com/redis/go-redis/v9"
)

func TestStreamAnalyticsPassTelemetryUnknownCountAndError(t *testing.T) {
	sink := &workertest.TelemetrySink{}
	env := core.NewEnv([]string{"--once"})
	env.Vars = core.MapVars{"DRAGONFLY_HOST": "offline"}
	env.Clock = fakes.NewClock(time.Unix(1800000000, 0).UTC())
	env.Log = &fakes.Log{}
	env.NewTelemetryClient = func(*redis.Options) core.TelemetryClient { return sink }
	env.StartTelemetry()
	env.BindWorker("stream-analytics", core.WorkerQueue{})
	defer env.DrainTelemetry(context.Background())

	// 1. Successful startup + once tick: 2 pass_ms ok, NO fabricated items metric.
	lock1 := &fakeLock{}
	deps := Deps{
		Connect:      func(context.Context) (Locker, error) { return lock1, nil },
		LoadAccounts: func(context.Context) error { return nil },
		Startup:      func(context.Context) {},
		Reconcile:    func(context.Context, *core.Env) error { return nil },
		Collect:      func(context.Context) (int, error) { return 0, nil },
		CloseGrowth:  func(context.Context) error { return nil },
		Owner:        "owner-1",
	}
	if err := RunWith(t.Context(), env, deps); err != nil {
		t.Fatal(err)
	}

	// 2. Reconcile error records pass_ms error on the tick without failing RunWith.
	lock2 := &fakeLock{}
	deps.Connect = func(context.Context) (Locker, error) { return lock2, nil }
	deps.Reconcile = func(context.Context, *core.Env) error { return errors.New("reconcile failed") }
	if err := RunWith(t.Context(), env, deps); err != nil {
		t.Fatal(err)
	}

	_ = env.DrainTelemetry(context.Background())

	if r, ok := sink.Find("stream-analytics.pass_ms", "ok"); !ok || r.Count != 2 {
		t.Fatalf("pass_ms ok = %+v %v", r, ok)
	}
	if r, ok := sink.Find("stream-analytics.pass_ms", "error"); !ok || r.Count != 1 {
		t.Fatalf("pass_ms error = %+v %v", r, ok)
	}
	if r, ok := sink.Find("stream-analytics.idle_ms", "ok"); !ok || r.Count != 1 {
		t.Fatal("empty tick counted as work", r)
	}
	if _, ok := sink.Find("stream-analytics.items", "ok"); ok {
		t.Fatal("custom unknown-count pass must not fabricate items count")
	}
}
