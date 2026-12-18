package timers

import (
	"context"
	"errors"
	"testing"
	"time"

	"dimacron/internal/activity/fakes"
	"dimacron/internal/core"
	"dimacron/internal/workertest"
	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestAvailabilityTelemetryOnlyOnRecoverNotSet(t *testing.T) {
	s, m, clock := newFixture()
	sink := &workertest.TelemetrySink{}
	env := core.NewEnv(nil)
	env.Vars = core.MapVars{"DRAGONFLY_HOST": "offline"}
	env.Clock = fakes.NewClock(clock.Now())
	env.NewTelemetryClient = func(*redis.Options) core.TelemetryClient { return sink }
	env.StartTelemetry()
	env.BindWorker("timer", core.WorkerQueue{})
	defer env.DrainTelemetry(context.Background())
	s.env = env

	// 1. Availability.Set (used by AST commands) must NOT emit timer item_ms or retries.
	s.publish = func(context.Context, adapter, bson.M) error { return nil }
	secs := 60.0
	if _, err := s.Set(t.Context(), "command", "7", "Étoile.⭐", false, &secs); err != nil {
		t.Fatal(err)
	}

	// 2. Advance past restoreAt by 5s, fail publish once in Recover -> wait_ms >= 5000, item_ms error, retries=1.
	if err := env.Clock.Sleep(t.Context(), 65*time.Second); err != nil {
		t.Fatal(err)
	}
	s.publish = func(context.Context, adapter, bson.M) error { return errors.New("twitch 503") }
	if err := s.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	if m.row["availability"] == nil {
		t.Fatal("expected pending retry state")
	}

	// 3. Advance 30s to retry nextAt, succeed in Recover -> item_ms ok.
	if err := env.Clock.Sleep(t.Context(), 30*time.Second); err != nil {
		t.Fatal(err)
	}
	s.publish = func(context.Context, adapter, bson.M) error { return nil }
	if err := s.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}

	_ = env.DrainTelemetry(context.Background())

	if r, ok := sink.Find("timer.item_ms", "error"); !ok || r.Count != 1 {
		t.Fatalf("item_ms error = %+v %v", r, ok)
	}
	if r, ok := sink.Find("timer.item_ms", "ok"); !ok || r.Count != 1 {
		t.Fatalf("item_ms ok = %+v %v", r, ok)
	}
	if r, ok := sink.Find("timer.wait_ms", "ok"); !ok || r.Count != 2 || r.Sum < 5000 {
		t.Fatalf("wait_ms = %+v %v", r, ok)
	}
	if r, ok := sink.Find("timer.retries", "ok"); !ok || r.Count != 1 {
		t.Fatalf("retries = %+v %v", r, ok)
	}
}
