package raidanalytics

import (
	"context"
	"errors"
	"testing"
	"time"

	"dimacron/internal/platform"
	"dimacron/internal/raids"
)

type fakeStore struct {
	raids.AnalyticsStore

	claimDoc  map[string]any
	findErr   error
	backlog   func(context.Context, time.Time) (int64, bool, time.Time, error)
	markCalls int
	relCalls  int
}

func (f *fakeStore) ClaimSummary(context.Context, time.Time, time.Time, string, time.Duration) (map[string]any, error) {
	return f.claimDoc, nil
}

func (f *fakeStore) FindFollowDue(context.Context, string, time.Time, time.Time, time.Time, int) ([]raids.FollowDueRow, error) {
	if f.findErr != nil {
		return nil, f.findErr
	}
	return nil, nil
}

func (f *fakeStore) MarkSummaryError(context.Context, string, string, *time.Time, time.Time, time.Time) error {
	f.markCalls++
	return nil
}

func (f *fakeStore) ReleaseSummary(context.Context, string, string) error {
	f.relCalls++
	return nil
}

func (f *fakeStore) AssertSummaryOwner(context.Context, string, string, time.Time) (bool, error) {
	return true, nil
}

func (f *fakeStore) BacklogHealth(ctx context.Context, now time.Time) (int64, bool, time.Time, error) {
	if f.backlog != nil {
		return f.backlog(ctx, now)
	}
	return 0, false, time.Time{}, nil
}

type clock struct{ now time.Time }

func (c clock) Now() time.Time { return c.now }

func TestPassEmptyClaimOutcomeAndIdleBackoff(t *testing.T) {
	svc := NewService(&fakeStore{}, clock{now: time.UnixMilli(1000).UTC()})
	outcome, err := svc.Pass(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Events != 0 || outcome.Ready || outcome.Failed || outcome.Phases["claimMs"] < 0 {
		t.Fatalf("outcome = %#v", outcome)
	}
	idle := platform.IdleBackoff()
	if got := svc.Delay(idle, outcome, nil); got != time.Second {
		t.Fatalf("first idle delay = %v", got)
	}
	if got := svc.Delay(idle, outcome, nil); got != 2*time.Second {
		t.Fatalf("second idle delay = %v", got)
	}
	if got := svc.Delay(platform.IdleBackoff(), platform.Outcome{Ready: true}, nil); got != 0 {
		t.Fatalf("claimed delay = %v", got)
	}
	if got := svc.Delay(platform.IdleBackoff(), platform.Outcome{Ready: true}, errors.New("boom")); got != time.Second {
		t.Fatalf("failed delay = %v", got)
	}
}

func TestPassFailureRetainsPhasesAndClaims(t *testing.T) {
	store := &fakeStore{
		claimDoc: map[string]any{"_id": "channel"},
		findErr:  errors.New("follow failure"),
	}
	svc := NewService(store, clock{now: time.UnixMilli(1000).UTC()})
	outcome, err := svc.Pass(context.Background())
	var projectionErr *raids.RaidProjectionError
	if !errors.As(err, &projectionErr) {
		t.Fatalf("err = %v", err)
	}
	if !outcome.Failed || outcome.Events != 0 || outcome.Phases == nil {
		t.Fatalf("outcome = %#v", outcome)
	}
	for _, key := range []string{"claimMs", "followQueriesMs", "releaseMs"} {
		if _, ok := outcome.Phases[key]; !ok {
			t.Fatalf("outcome missing %s: %#v", key, outcome.Phases)
		}
	}
	if store.markCalls != 1 || store.relCalls != 1 {
		t.Fatalf("mark=%d release=%d", store.markCalls, store.relCalls)
	}
	if got := svc.Delay(platform.IdleBackoff(), outcome, err); got != time.Second {
		t.Fatalf("failure delay = %v", got)
	}
}

func TestHealthMapping(t *testing.T) {
	now := time.UnixMilli(10000).UTC()
	oldest := now.Add(-1500 * time.Millisecond)
	store := &fakeStore{backlog: func(context.Context, time.Time) (int64, bool, time.Time, error) {
		return 4, true, oldest, nil
	}}
	svc := NewService(store, clock{now: now})
	health, err := svc.Health(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if health["backlog_channels"] != int64(4) || health["oldest_due_age_ms"] != int64(1500) {
		t.Fatalf("health = %#v", health)
	}
	store.backlog = func(context.Context, time.Time) (int64, bool, time.Time, error) {
		return 0, false, time.Time{}, nil
	}
	health, err = svc.Health(context.Background())
	if err != nil || health["oldest_due_age_ms"] != nil || health["backlog_channels"] != int64(0) {
		t.Fatalf("empty health = %#v err=%v", health, err)
	}
	store.backlog = func(context.Context, time.Time) (int64, bool, time.Time, error) {
		return 0, false, time.Time{}, errors.New("db down")
	}
	if _, err := svc.Health(context.Background()); err == nil {
		t.Fatal("expected health error")
	}
}

func TestWorkerConfiguration(t *testing.T) {
	if workerName != "raid-analytics" || prefix != "raid_analytics" || batchMetric != "batch_channels" {
		t.Fatal("worker identity drift")
	}
	if dryRunText != "Raid analytics: one channel per pass, bounded follow-count refresh" {
		t.Fatalf("dry run text = %q", dryRunText)
	}
}
