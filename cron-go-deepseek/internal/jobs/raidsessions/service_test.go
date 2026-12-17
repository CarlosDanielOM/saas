package raidsessions

import (
	"context"
	"errors"
	"testing"
	"time"

	"dimacron/internal/platform"
	"dimacron/internal/raids"
)

type fakeSessionStore struct {
	raids.SessionStore
	retentionReady bool
	existsCalls    int
	leaseCalled    bool
}

func (f *fakeSessionStore) FindSessionForRetentionWiden(context.Context, time.Time) (*raids.RaidSession, error) {
	return nil, nil
}

func (f *fakeSessionStore) FindSessionForBackfill(context.Context, time.Time) (*raids.RaidSession, error) {
	return nil, nil
}

func (f *fakeSessionStore) ExpireRequests(context.Context, time.Time) error { return nil }

func (f *fakeSessionStore) FindStaleAuthorizing(context.Context, time.Time) (*raids.RaidRequest, error) {
	return nil, nil
}

func (f *fakeSessionStore) FindAndLeaseModerationRequest(_ context.Context, _ time.Time, _ string) (*raids.RaidRequest, error) {
	f.leaseCalled = true
	return nil, nil
}

func (f *fakeSessionStore) ExistsSessionRetentionWiden(context.Context, time.Time) (bool, error) {
	f.existsCalls++
	return f.retentionReady, nil
}

func (f *fakeSessionStore) ExistsSessionBackfill(context.Context, time.Time) (bool, error) {
	f.existsCalls++
	return false, nil
}

func (f *fakeSessionStore) ExistsReadyAuthorizing(context.Context, time.Time) (bool, error) {
	f.existsCalls++
	return false, nil
}

func (f *fakeSessionStore) ExistsReadyModerationRequest(context.Context, time.Time) (bool, error) {
	f.existsCalls++
	return false, nil
}

type fakeCache struct {
	raids.DefenseCache
}

func (f *fakeCache) Eval(context.Context, string, []string, ...any) (any, error) {
	return []any{int64(0), ""}, nil
}

func (f *fakeCache) Get(context.Context, string) (string, bool, error) {
	return "", false, nil
}

type fixedClock struct{ now time.Time }

func (c fixedClock) Now() time.Time { return c.now }

func TestPassProbeMappingAndDelay(t *testing.T) {
	clock := fixedClock{now: time.UnixMilli(1000).UTC()}
	store := &fakeSessionStore{}
	svc := NewService(store, &fakeCache{}, clock)

	onceOutcome, err := svc.Pass(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	if onceOutcome.Events != 0 || onceOutcome.Ready || store.existsCalls != 0 {
		t.Fatalf("once outcome=%#v existsCalls=%d", onceOutcome, store.existsCalls)
	}
	if got := svc.Delay(onceOutcome, nil); got != time.Second {
		t.Fatalf("once delay = %v", got)
	}

	store.retentionReady = true
	outcome, err := svc.Pass(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Events != 0 || !outcome.Ready || store.existsCalls == 0 {
		t.Fatalf("ready outcome=%#v calls=%d", outcome, store.existsCalls)
	}
	if got := svc.Delay(outcome, nil); got != 0 {
		t.Fatalf("ready delay = %v", got)
	}
	if got := svc.Delay(platform.Outcome{Ready: true}, errors.New("failed")); got != time.Second {
		t.Fatalf("error delay = %v", got)
	}
}

func TestWorkerConfiguration(t *testing.T) {
	if workerName != "raid-sessions" || prefix != "raid_sessions" || batchMetric != "batch_items" {
		t.Fatal("worker identity drift")
	}
	if dryRunText != `{"worker":"raid-sessions","batchSize":200}` {
		t.Fatalf("dry run text = %q", dryRunText)
	}
	if watchdog != 20*time.Second {
		t.Fatalf("watchdog = %v", watchdog)
	}
	if platform.HasArg([]string{"--once"}, "--once") != true || platform.HasArg(nil, "--once") {
		t.Fatal("hasArg mismatch")
	}
}
