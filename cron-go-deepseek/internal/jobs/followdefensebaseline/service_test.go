package followdefensebaseline

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"dimacron/internal/defense"
)

type fakeStore struct {
	now        time.Time
	order      []string
	due        BaselineDue
	hasDue     bool
	readErr    error
	claimErr   error
	refreshErr error
	reschedErr error
	backlog    defense.BacklogHealth
	backlogErr error

	claimedChannel string
	claimedAt      time.Time
	refreshedAt    time.Time
	reschedChannel string
	reschedAt      time.Time
	refreshPhases  map[string]float64
	refreshResult  defense.DefenseBaseline
}

func (f *fakeStore) Now() time.Time { return f.now }

func (f *fakeStore) ReadDue(_ context.Context, now time.Time) (BaselineDue, bool, error) {
	f.order = append(f.order, "read_due")
	return f.due, f.hasDue, f.readErr
}

func (f *fakeStore) ClaimDue(_ context.Context, channelID string, now time.Time) error {
	f.order = append(f.order, "claim_due")
	f.claimedChannel = channelID
	f.claimedAt = now
	return f.claimErr
}

func (f *fakeStore) Refresh(_ context.Context, channelID string, now time.Time, phases map[string]float64) (defense.DefenseBaseline, error) {
	f.order = append(f.order, "refresh")
	f.refreshedAt = now
	for name, value := range f.refreshPhases {
		phases[name] = value
	}
	if f.refreshErr != nil {
		return defense.DefenseBaseline{}, f.refreshErr
	}
	return f.refreshResult, nil
}

func (f *fakeStore) Reschedule(_ context.Context, channelID string, now time.Time) error {
	f.order = append(f.order, "reschedule")
	f.reschedChannel = channelID
	f.reschedAt = now
	return f.reschedErr
}

func (f *fakeStore) Backlog(_ context.Context, now time.Time) (defense.BacklogHealth, error) {
	f.order = append(f.order, "backlog")
	return f.backlog, f.backlogErr
}

func TestProcessRefreshesOneDueChannelAndRecordsPhases(t *testing.T) {
	now := time.Unix(1700000000, 0).UTC()
	store := &fakeStore{
		now: now, hasDue: true, due: BaselineDue{Member: "chan-é", Score: float64(now.UnixMilli() - 1000)},
		refreshPhases: map[string]float64{"ledgerMs": 1.1, "streamsMs": 2.2, "attacksMs": 3.3, "publishMs": 4.4},
		refreshResult: defense.DefenseBaseline{CalculatedAt: now.UnixMilli(), AttackThreshold: func() *float64 { v := 40000.0; return &v }()},
	}
	svc := NewService(store)
	phases := map[string]float64{}
	events, err := svc.Process(context.Background(), phases)
	if err != nil {
		t.Fatalf("Process error: %v", err)
	}
	if events != 1 {
		t.Fatalf("events = %d, want 1", events)
	}
	if store.claimedChannel != "chan-é" || store.reschedChannel != "chan-é" {
		t.Fatalf("channel = %q / %q", store.claimedChannel, store.reschedChannel)
	}
	if !store.reschedAt.Equal(now) {
		t.Fatalf("reschedule now = %v", store.reschedAt)
	}
	wantOrder := []string{"read_due", "claim_due", "refresh", "reschedule"}
	if !reflect.DeepEqual(store.order, wantOrder) {
		t.Fatalf("order = %v, want %v", store.order, wantOrder)
	}
	for _, name := range []string{"queueMs", "claimMs", "ledgerMs", "streamsMs", "attacksMs", "publishMs", "rescheduleMs"} {
		if _, ok := phases[name]; !ok {
			t.Fatalf("missing phase %q in %+v", name, phases)
		}
	}
}

func TestProcessIdleFutureAndFailurePhases(t *testing.T) {
	now := time.Unix(1700000000, 0).UTC()
	t.Run("empty due queue", func(t *testing.T) {
		store := &fakeStore{now: now}
		phases := map[string]float64{}
		events, err := NewService(store).Process(context.Background(), phases)
		if err != nil || events != 0 {
			t.Fatalf("Process = %d %v", events, err)
		}
		if _, ok := phases["queueMs"]; !ok {
			t.Fatalf("missing queueMs in %+v", phases)
		}
		if len(phases) != 1 {
			t.Fatalf("unexpected phases = %+v", phases)
		}
		if !reflect.DeepEqual(store.order, []string{"read_due"}) {
			t.Fatalf("order = %v", store.order)
		}
	})
	t.Run("future due score is idle", func(t *testing.T) {
		store := &fakeStore{now: now, hasDue: true, due: BaselineDue{Member: "c", Score: float64(now.UnixMilli() + 1)}}
		events, err := NewService(store).Process(context.Background(), nil)
		if err != nil || events != 0 {
			t.Fatalf("Process = %d %v", events, err)
		}
		if !reflect.DeepEqual(store.order, []string{"read_due"}) {
			t.Fatalf("order = %v", store.order)
		}
	})
	t.Run("claim failure leaves retry receipt", func(t *testing.T) {
		store := &fakeStore{now: now, hasDue: true, due: BaselineDue{Member: "c", Score: float64(now.UnixMilli())}, claimErr: errors.New("claim offline")}
		phases := map[string]float64{}
		events, err := NewService(store).Process(context.Background(), phases)
		if err == nil || events != 0 {
			t.Fatalf("Process = %d %v", events, err)
		}
		if _, ok := phases["queueMs"]; !ok {
			t.Fatalf("missing queueMs: %+v", phases)
		}
		if _, ok := phases["claimMs"]; !ok {
			t.Fatalf("missing claimMs: %+v", phases)
		}
		if _, ok := phases["rescheduleMs"]; ok {
			t.Fatalf("reschedule phase should be absent: %+v", phases)
		}
		if !reflect.DeepEqual(store.order, []string{"read_due", "claim_due"}) {
			t.Fatalf("order = %v", store.order)
		}
	})
	t.Run("refresh failure keeps phases and skips reschedule", func(t *testing.T) {
		store := &fakeStore{
			now: now, hasDue: true, due: BaselineDue{Member: "c", Score: float64(now.UnixMilli())},
			refreshErr: errors.New("aggregate failed"), refreshPhases: map[string]float64{"ledgerMs": 7.5},
		}
		phases := map[string]float64{}
		events, err := NewService(store).Process(context.Background(), phases)
		if err == nil || events != 0 {
			t.Fatalf("Process = %d %v", events, err)
		}
		if _, ok := phases["ledgerMs"]; !ok {
			t.Fatalf("missing failed phase: %+v", phases)
		}
		if _, ok := phases["publishMs"]; ok {
			t.Fatalf("publish should not run on query failure: %+v", phases)
		}
		if !reflect.DeepEqual(store.order, []string{"read_due", "claim_due", "refresh"}) {
			t.Fatalf("order = %v", store.order)
		}
	})
	t.Run("reschedule failure records phase", func(t *testing.T) {
		store := &fakeStore{
			now: now, hasDue: true, due: BaselineDue{Member: "c", Score: float64(now.UnixMilli())},
			refreshPhases: map[string]float64{"publishMs": 1.2}, reschedErr: errors.New("reschedule failed"),
		}
		phases := map[string]float64{}
		events, err := NewService(store).Process(context.Background(), phases)
		if err == nil || events != 0 {
			t.Fatalf("Process = %d %v", events, err)
		}
		if _, ok := phases["rescheduleMs"]; !ok {
			t.Fatalf("missing rescheduleMs: %+v", phases)
		}
		if !reflect.DeepEqual(store.order, []string{"read_due", "claim_due", "refresh", "reschedule"}) {
			t.Fatalf("order = %v", store.order)
		}
	})
}

func TestHealthReportsBacklogWithoutInventingValues(t *testing.T) {
	now := time.Unix(1700000000, 0).UTC()
	age := 42000.0
	store := &fakeStore{now: now, backlog: defense.BacklogHealth{DueChannels: 3, OldestDueAgeMs: &age}}
	values, err := NewService(store).Health(context.Background())
	if err != nil {
		t.Fatalf("Health error: %v", err)
	}
	if values["backlog_channels"] != int64(3) || values["oldest_due_age_ms"] != age {
		t.Fatalf("health = %+v", values)
	}
	emptyStore := &fakeStore{now: now, backlog: defense.BacklogHealth{}}
	values, err = NewService(emptyStore).Health(context.Background())
	if err != nil {
		t.Fatalf("empty Health error: %v", err)
	}
	if values["backlog_channels"] != int64(0) || values["oldest_due_age_ms"] != nil {
		t.Fatalf("empty health = %+v", values)
	}
	failing := &fakeStore{now: now, backlogErr: errors.New("redis offline")}
	if _, err := NewService(failing).Health(context.Background()); err == nil {
		t.Fatal("failed health probe must return an error")
	}
}
