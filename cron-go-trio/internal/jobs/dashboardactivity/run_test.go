package dashboardactivity

import (
	"context"
	"errors"
	"testing"
	"time"

	"dimacron/internal/core"
	wt "dimacron/internal/workertest"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

func TestEntry(t *testing.T) {
	wt.Entry(t, Run, "Dashboard activity: bounded metadata batches and cached 7/30-day ranks", "dashboard-activity", true)
}

func TestDelayDrainsBeforeWaiting(t *testing.T) {
	r := wt.New(t)
	// Setup binds the database. The test only exercises scheduling.
	r.Env.Mongo = wt.DatabaseFunc(func(context.Context, string) (*mongo.Database, error) { return new(mongo.Database), nil })
	spec := Spec(r.Env, nil)
	rt, err := spec.Setup(r.Ctx)
	if err != nil {
		t.Fatal(err)
	}
	if spec.Watchdog != 40*time.Second || spec.OnFailure != core.Retry {
		t.Fatal("worker lost retry or watchdog")
	}
	for _, out := range []*core.Outcome{nil, {}, {Events: 12}} {
		if rt.Delay(out) != time.Second {
			t.Fatal("missing idle or failure backoff")
		}
	}
	for _, n := range []int{0, 1, 500} {
		if rt.Delay(&core.Outcome{Events: n, Ready: true}) != 0 {
			t.Fatal("sleep with ready work")
		}
	}
}

func TestDatabaseUnavailable(t *testing.T) {
	r := wt.New(t, "--once")
	r.Env.Mongo = wt.DatabaseFunc(func(context.Context, string) (*mongo.Database, error) { return nil, errors.New("offline") })
	if err := Run(r.Ctx, r.Env); !errors.Is(err, core.ErrStartup) {
		t.Fatalf("startup error: %v", err)
	}
	r.Sleeps(t)
}
