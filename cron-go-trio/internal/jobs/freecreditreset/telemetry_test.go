package freecreditreset

import (
	"context"
	"errors"
	"testing"

	"dimacron/internal/billing"
	"dimacron/internal/core"
	"dimacron/internal/workertest"
	"github.com/redis/go-redis/v9"
)

func TestFreeCreditResetTelemetrySkipRetryAndGrant(t *testing.T) {
	f := setup()
	sink := &workertest.TelemetrySink{}
	env := core.NewEnv(nil)
	env.Vars = core.MapVars{"DRAGONFLY_HOST": "offline"}
	env.Clock = f
	env.NewTelemetryClient = func(*redis.Options) core.TelemetryClient { return sink }
	env.StartTelemetry()
	env.BindWorker("free-credit-reset", core.WorkerQueue{})
	defer env.DrainTelemetry(context.Background())

	s := scanner{env: env, ledger: f, polar: f, ownsLock: func(context.Context) bool { return true }}

	// 1. Paid user skips fast without emitting item_ms.
	paid := f.u
	paid.Tier = billing.Premium
	if res, err := s.process(t.Context(), paid); err != nil || res != "skipped" {
		t.Fatalf("paid = %q %v", res, err)
	}

	// 2. Grant failure records wait_ms (>= 2m settle window), item_ms error, and retries=1.
	f.failGrant = true
	if _, err := s.process(t.Context(), f.u); !errors.Is(err, errGrant) {
		t.Fatalf("expected errGrant, got %v", err)
	}

	// 3. Subsequent retry succeeds: records wait_ms and item_ms ok.
	f.failGrant = false
	if res, err := s.process(t.Context(), f.u); err != nil || res != "granted" {
		t.Fatalf("grant = %q %v", res, err)
	}

	_ = env.DrainTelemetry(context.Background())

	if r, ok := sink.Find("free-credit-reset.item_ms", "error"); !ok || r.Count != 1 {
		t.Fatalf("item_ms error = %+v %v", r, ok)
	}
	if r, ok := sink.Find("free-credit-reset.item_ms", "ok"); !ok || r.Count != 1 {
		t.Fatalf("item_ms ok = %+v %v", r, ok)
	}
	if r, ok := sink.Find("free-credit-reset.wait_ms", "ok"); !ok || r.Count != 2 || r.Sum <= 0 {
		t.Fatalf("wait_ms = %+v %v", r, ok)
	}
	if r, ok := sink.Find("free-credit-reset.retries", "ok"); !ok || r.Count != 1 {
		t.Fatalf("retries = %+v %v", r, ok)
	}
}
