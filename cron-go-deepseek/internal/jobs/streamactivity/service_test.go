package streamactivity

import (
	"context"
	"errors"
	"testing"
	"time"

	"dimacron/internal/activity"
)

type fakeServiceStore struct {
	activity.StreamActivityStore
	claim     *activity.StreamProjectionState
	claimErr  error
	pending   []string
	release   int
	releaseID string
	releaseBy string
	oldest    *time.Time
	health    *activity.StreamHealthState
}

func (f *fakeServiceStore) EnsureStreamState(ctx context.Context) error { return nil }
func (f *fakeServiceStore) ClaimStreamState(ctx context.Context, owner string, now, leaseUntil time.Time) (*activity.StreamProjectionState, error) {
	if f.claimErr != nil {
		return nil, f.claimErr
	}
	return f.claim, nil
}
func (f *fakeServiceStore) RenewStreamLease(ctx context.Context, stateID, owner string, leaseUntil time.Time) (bool, error) {
	return true, nil
}
func (f *fakeServiceStore) StreamStateOwned(ctx context.Context, stateID, owner string, after time.Time) (bool, error) {
	return true, nil
}
func (f *fakeServiceStore) FindPendingStreamActivityIDs(ctx context.Context, now time.Time, limit int) ([]string, error) {
	return f.pending, nil
}
func (f *fakeServiceStore) FindStreamActivities(ctx context.Context, ids []string) ([]activity.ActivityRow, error) {
	return nil, nil
}
func (f *fakeServiceStore) ReleaseStreamState(ctx context.Context, stateID, owner string, epoch time.Time) error {
	f.release++
	f.releaseID = stateID
	f.releaseBy = owner
	return nil
}
func (f *fakeServiceStore) OldestPendingActivity(ctx context.Context, now time.Time) (*time.Time, error) {
	return f.oldest, nil
}
func (f *fakeServiceStore) StreamStateForHealth(ctx context.Context) (*activity.StreamHealthState, error) {
	return f.health, nil
}

type fixedClock struct{ now time.Time }

func (c *fixedClock) Now() time.Time                         { return c.now }
func (c *fixedClock) After(d time.Duration) <-chan time.Time { return make(chan time.Time) }

func TestStreamServicePassAndHealth(t *testing.T) {
	now := time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)
	clock := &fixedClock{now: now}
	store := &fakeServiceStore{claim: &activity.StreamProjectionState{ID: activity.StreamStateID, Seq: 0}}
	service := NewService(store, clock, loadConfig())
	service.NewOwner = func() string { return "owner" }
	result, err := service.Pass(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if result.Events != 0 || store.release != 1 || store.releaseID != activity.StreamStateID || store.releaseBy != "owner" {
		t.Fatalf("pass = %+v release=%d %s %s", result, store.release, store.releaseID, store.releaseBy)
	}

	boom := errors.New("boom")
	store = &fakeServiceStore{claimErr: boom}
	service = NewService(store, clock, loadConfig())
	if _, err := service.Pass(context.Background()); !errors.Is(err, boom) {
		t.Fatalf("claim error = %v", err)
	}

	oldest := now.Add(-time.Minute)
	seq := int64(4)
	store = &fakeServiceStore{oldest: &oldest, health: &activity.StreamHealthState{Exists: true, Seq: &seq, ActiveCount: 2}}
	service = NewService(store, clock, loadConfig())
	values, err := service.Health(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if values["pending_work"] != true || values["oldest_pending_age_ms"] != int64(60000) || values["checkpoint_seq"] != int64(4) || values["active_batch_events"] != int64(2) {
		t.Fatalf("health = %#v", values)
	}
}

func TestStreamConfig(t *testing.T) {
	cfg := loadConfig()
	if cfg.BatchLimit != 500 || cfg.Watchdog != 0 {
		t.Fatalf("config = %+v", cfg)
	}
	if dryRunText != "Stream activity: bounded 500-event batches" {
		t.Fatalf("dryRunText = %q", dryRunText)
	}
}
