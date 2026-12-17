package growthcommercial

import (
	"context"
	"errors"
	"testing"
	"time"

	"dimacron/internal/platform"
)

type growthCommercialTestBackend struct {
	heartbeats  int
	syncCalls   int
	lastStarted time.Time
	lastBudget  time.Duration
	result      platform.GrowthCommercial
	err         error
	health      map[string]any
	healthErr   error
	order       *[]string
}

func (b *growthCommercialTestBackend) Heartbeat(ctx context.Context) error {
	b.heartbeats++
	if b.order != nil {
		*b.order = append(*b.order, "heartbeat")
	}
	return nil
}

func (b *growthCommercialTestBackend) SyncCommercial(ctx context.Context, startedAt time.Time, budget time.Duration) (platform.GrowthCommercial, error) {
	b.syncCalls++
	b.lastStarted = startedAt
	b.lastBudget = budget
	if b.order != nil {
		*b.order = append(*b.order, "sync")
	}
	return b.result, b.err
}

func (b *growthCommercialTestBackend) CommercialHealth(ctx context.Context) (map[string]any, error) {
	return b.health, b.healthErr
}

func TestGrowthCommercialServicePassAndDelay(t *testing.T) {
	started := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	order := []string{}
	backend := &growthCommercialTestBackend{
		result: platform.GrowthCommercial{Sent: 2, Deduplicated: 1, Rejected: 1, Failed: true, More: true, ConsecutiveFailures: 2},
		order:  &order,
	}
	service := newCommercialService(backend, started, commercialConfig{})
	outcome, err := service.Pass(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Events != 3 || !outcome.Failed {
		t.Fatalf("outcome = %+v", outcome)
	}
	if backend.heartbeats != 1 || backend.syncCalls != 1 || len(order) != 2 || order[0] != "heartbeat" || order[1] != "sync" {
		t.Fatalf("order=%v heartbeats=%d sync=%d", order, backend.heartbeats, backend.syncCalls)
	}
	if !backend.lastStarted.Equal(started) || backend.lastBudget != 12*time.Second {
		t.Fatalf("started=%v budget=%s", backend.lastStarted, backend.lastBudget)
	}
	if delay := service.Delay(outcome, nil); delay != 10*time.Second {
		t.Fatalf("failure backoff for 2 failures = %s", delay)
	}

	backend.result = platform.GrowthCommercial{Halted: true, Failed: true, ConsecutiveFailures: 7}
	outcome, err = service.Pass(context.Background())
	if err != nil || !outcome.Failed {
		t.Fatalf("halt pass: %+v %v", outcome, err)
	}
	if delay := service.Delay(outcome, nil); delay != 300*time.Second {
		t.Fatalf("halt delay = %s", delay)
	}

	backend.result = platform.GrowthCommercial{Sent: 1, Deduplicated: 1, More: true}
	outcome, err = service.Pass(context.Background())
	if err != nil || outcome.Events != 2 || outcome.Failed {
		t.Fatalf("more pass: %+v %v", outcome, err)
	}
	if delay := service.Delay(outcome, nil); delay != 0 {
		t.Fatalf("more delay = %s", delay)
	}

	backend.result = platform.GrowthCommercial{}
	outcome, err = service.Pass(context.Background())
	if err != nil || outcome.Events != 0 || outcome.Failed {
		t.Fatalf("idle pass: %+v %v", outcome, err)
	}
	if delay := service.Delay(outcome, nil); delay != 10*time.Second {
		t.Fatalf("idle delay = %s", delay)
	}

	// A pass error retries after 5s, even after a halt in the previous pass.
	backend.result = platform.GrowthCommercial{Halted: true, Failed: true, ConsecutiveFailures: 5}
	if _, err := service.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	backend.err = errors.New("mongo down")
	outcome, err = service.Pass(context.Background())
	if err == nil {
		t.Fatal("expected pass error")
	}
	if delay := service.Delay(outcome, err); delay != 5*time.Second {
		t.Fatalf("error delay = %s", delay)
	}
}

func TestGrowthCommercialServiceBackoffCap(t *testing.T) {
	service := newCommercialService(&growthCommercialTestBackend{}, time.Unix(0, 0), commercialConfig{})
	cases := []struct {
		failures int
		delay    time.Duration
	}{
		{1, 5 * time.Second},
		{2, 10 * time.Second},
		{3, 20 * time.Second},
		{4, 40 * time.Second},
		{5, 80 * time.Second},
		{6, 160 * time.Second},
		{7, 300 * time.Second},
		{20, 300 * time.Second},
		{0, 5 * time.Second},
	}
	for _, tc := range cases {
		outcome := platform.Outcome{Failed: true}
		service.lastHalted = false
		service.lastFailures = tc.failures
		if got := service.Delay(outcome, nil); got != tc.delay {
			t.Fatalf("failures=%d: got %s want %s", tc.failures, got, tc.delay)
		}
	}
}

func TestGrowthCommercialServiceHealth(t *testing.T) {
	backend := &growthCommercialTestBackend{health: map[string]any{"accepted": int64(3)}}
	service := newCommercialService(backend, time.Unix(0, 0), commercialConfig{})
	health, err := service.Health(context.Background())
	if err != nil || health["accepted"] != int64(3) {
		t.Fatalf("health=%v err=%v", health, err)
	}
	backend.healthErr = errors.New("down")
	if _, err := service.Health(context.Background()); err == nil {
		t.Fatal("health error must propagate")
	}
}
