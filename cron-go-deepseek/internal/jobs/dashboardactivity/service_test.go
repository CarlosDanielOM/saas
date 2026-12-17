package dashboardactivity

import (
	"context"
	"errors"
	"testing"
	"time"

	"dimacron/internal/activity"
)

type fakeServiceStore struct {
	activity.DashboardActivityStore
	activity.DashboardSummaryStore
	activity.InsightsStore

	claimActivity     *activity.DashboardProjectionState
	activityClaimErr  error
	pending           []string
	rows              []activity.ActivityRow
	activityQueueErr  error
	summaryClaim      *activity.SummaryClaim
	summaryClaimErr   error
	period            activity.PeriodData
	publishSummaryOK  bool
	publishSummaryErr error
	publishInsightsOK bool
	insightsClaim     *activity.InsightsState
	snapshot          activity.DashboardStateSnapshot
	pendingExists     bool
	pendingExistsErr  error
	pendingExistsCall int
	summaryDue        bool
	summaryDueCall    int
	insightsReady     bool
	insightsReadyCall int
	refreshedActivity bool
	refreshedInsights bool

	calls []string
}

func newFakeServiceStore() *fakeServiceStore {
	return &fakeServiceStore{
		claimActivity:     &activity.DashboardProjectionState{Seq: 0},
		summaryClaim:      &activity.SummaryClaim{ChannelID: "c1"},
		publishSummaryOK:  true,
		publishInsightsOK: true,
		insightsClaim:     &activity.InsightsState{ChannelID: "c1"},
	}
}

func (f *fakeServiceStore) EnsureDashboardState(ctx context.Context) error {
	f.calls = append(f.calls, "ensure")
	return nil
}
func (f *fakeServiceStore) ClaimDashboardState(ctx context.Context, owner string, now, leaseUntil time.Time) (*activity.DashboardProjectionState, error) {
	f.calls = append(f.calls, "claim")
	if f.activityClaimErr != nil {
		return nil, f.activityClaimErr
	}
	return f.claimActivity, nil
}
func (f *fakeServiceStore) RenewDashboardLease(ctx context.Context, owner string, leaseUntil time.Time) (bool, error) {
	return true, nil
}
func (f *fakeServiceStore) DashboardStateOwned(ctx context.Context, owner string, after time.Time) (bool, error) {
	return true, nil
}
func (f *fakeServiceStore) FindPendingDashboardActivityIDs(ctx context.Context, now time.Time, limit int) ([]string, error) {
	f.calls = append(f.calls, "pending")
	return f.pending, nil
}
func (f *fakeServiceStore) SaveDashboardActive(ctx context.Context, owner string, seq int64, ids []string) (bool, error) {
	return true, nil
}
func (f *fakeServiceStore) FindDashboardActivities(ctx context.Context, ids []string, now time.Time) ([]activity.ActivityRow, error) {
	return f.rows, nil
}
func (f *fakeServiceStore) BulkUpsertDashboardDaily(ctx context.Context, changes []activity.DailyChange) error {
	return nil
}
func (f *fakeServiceStore) UpsertDashboardSummaryQueue(ctx context.Context, channelID string, now time.Time) error {
	f.calls = append(f.calls, "queue")
	return f.activityQueueErr
}
func (f *fakeServiceStore) UpdateDashboardSummaryQueue(ctx context.Context, channelID string, now time.Time) error {
	return nil
}
func (f *fakeServiceStore) MarkDashboardActivitiesProcessed(ctx context.Context, ids []string) error {
	return nil
}
func (f *fakeServiceStore) CompleteDashboardState(ctx context.Context, owner string, updatedAt time.Time) (bool, error) {
	return true, nil
}
func (f *fakeServiceStore) ReleaseDashboardState(ctx context.Context, owner string, epoch time.Time) error {
	return nil
}
func (f *fakeServiceStore) GetDashboardStateSnapshot(ctx context.Context) (activity.DashboardStateSnapshot, error) {
	return f.snapshot, nil
}
func (f *fakeServiceStore) DashboardPendingExists(ctx context.Context, now time.Time) (bool, error) {
	f.pendingExistsCall++
	f.calls = append(f.calls, "pending-exists")
	return f.pendingExists, f.pendingExistsErr
}
func (f *fakeServiceStore) DashboardSummaryDue(ctx context.Context, now time.Time) (bool, error) {
	f.summaryDueCall++
	f.calls = append(f.calls, "summary-due")
	return f.summaryDue, nil
}
func (f *fakeServiceStore) ClaimDashboardSummary(ctx context.Context, owner string, now, leaseUntil time.Time) (*activity.SummaryClaim, error) {
	f.calls = append(f.calls, "summary-claim")
	if f.summaryClaimErr != nil {
		return nil, f.summaryClaimErr
	}
	return f.summaryClaim, nil
}
func (f *fakeServiceStore) PublishDashboardSummary(ctx context.Context, channelID, owner string, ownedAfter time.Time, payload map[string]any, updatedAt time.Time) (bool, error) {
	f.calls = append(f.calls, "summary-publish")
	return f.publishSummaryOK, f.publishSummaryErr
}
func (f *fakeServiceStore) RescheduleDashboardSummary(ctx context.Context, channelID, owner string, ownedAfter, dirtyAtLTE, nextRefreshAt time.Time) error {
	return nil
}
func (f *fakeServiceStore) FailDashboardSummary(ctx context.Context, channelID, owner string, ownedAfter, nextRefreshAt time.Time) error {
	return nil
}
func (f *fakeServiceStore) ReleaseDashboardSummary(ctx context.Context, channelID, owner string, epoch time.Time) error {
	return nil
}
func (f *fakeServiceStore) DashboardDailyPeriod(ctx context.Context, channelID string, from, to, now time.Time, emoteKeys []string) (activity.PeriodData, error) {
	return f.period, nil
}
func (f *fakeServiceStore) DashboardPendingInRange(ctx context.Context, channelID string, from, to, now time.Time) (bool, error) {
	return false, nil
}
func (f *fakeServiceStore) InsertInsightsQueue(ctx context.Context, channelID string, now, expiresAt time.Time) error {
	return nil
}
func (f *fakeServiceStore) ExtendInsightsQueueExpiry(ctx context.Context, channelID string, cutoff, expiresAt time.Time) error {
	return nil
}
func (f *fakeServiceStore) ClaimInsights(ctx context.Context, owner string, now, leaseUntil time.Time) (*activity.InsightsState, error) {
	f.calls = append(f.calls, "insights-claim")
	return f.insightsClaim, nil
}
func (f *fakeServiceStore) PublishInsights(ctx context.Context, channelID, owner string, ownedAfter time.Time, payload map[string]any, updatedAt, nextRefreshAt time.Time) (bool, error) {
	f.calls = append(f.calls, "insights-publish")
	return f.publishInsightsOK, nil
}
func (f *fakeServiceStore) FailInsights(ctx context.Context, channelID, owner string, ownedAfter, nextRefreshAt time.Time) error {
	return nil
}
func (f *fakeServiceStore) ReleaseInsights(ctx context.Context, channelID, owner string, epoch time.Time) error {
	return nil
}
func (f *fakeServiceStore) InsightsReadyExists(ctx context.Context, now time.Time) (bool, error) {
	f.insightsReadyCall++
	f.calls = append(f.calls, "insights-ready")
	return f.insightsReady, nil
}
func (f *fakeServiceStore) InsightsSessions(ctx context.Context, channelID string, from, to time.Time) ([]activity.InsightSession, error) {
	return nil, nil
}
func (f *fakeServiceStore) InsightsSnapshots(ctx context.Context, channelID string, sessions []activity.InsightSession, from, to time.Time) ([]activity.InsightSnapshot, error) {
	return nil, nil
}
func (f *fakeServiceStore) InsightsRaids(ctx context.Context, channelID string, from, to time.Time) ([]time.Time, error) {
	return nil, nil
}
func (f *fakeServiceStore) ForEachInsightFollow(ctx context.Context, channelID string, from, to time.Time, limit int, fn func(time.Time) error) (int, error) {
	return 0, nil
}

func TestDashboardServicePassSumsProjectionAndRefreshes(t *testing.T) {
	now := time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)
	clock := &fixedClock{now: now}
	store := newFakeServiceStore()
	store.pending = []string{"a"}
	at := time.Date(2026, 10, 19, 11, 0, 0, 0, time.UTC)
	store.rows = []activity.ActivityRow{{ID: "a", ChannelID: "c1", OccurredAt: at, ExpiresAt: at.Add(time.Hour), Kind: "command", Key: "!hello", Label: "!hello"}}
	catalog := &fakeCatalog{value: activity.UnavailableEmoteCatalog()}
	store.pendingExists = true
	service := NewService(store, catalog, clock, loadConfig())
	service.NewOwner = func() string { return "owner" }
	result, err := service.Pass(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	if result.Events != 3 || !result.Ready {
		t.Fatalf("pass result = %+v", result)
	}
	if store.pendingExistsCall != 1 || store.insightsReadyCall != 0 {
		t.Fatalf("ready calls = pending %d insights %d", store.pendingExistsCall, store.insightsReadyCall)
	}
	if len(store.calls) == 0 || store.calls[0] != "ensure" {
		t.Fatalf("calls = %v", store.calls)
	}
}

func TestDashboardServiceOnceSkipsReadinessAndFallsThroughInsights(t *testing.T) {
	now := time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)
	clock := &fixedClock{now: now}
	store := newFakeServiceStore()
	store.claimActivity = nil
	store.summaryClaim = nil
	store.insightsClaim = nil
	service := NewService(store, &fakeCatalog{value: activity.UnavailableEmoteCatalog()}, clock, loadConfig())
	result, err := service.Pass(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	if result.Events != 0 || result.Ready {
		t.Fatalf("once result = %+v", result)
	}
	for _, call := range store.calls {
		if call == "pending-exists" || call == "summary-due" || call == "insights-ready" {
			t.Fatalf("once pass must not probe readiness: %v", store.calls)
		}
	}

	store = newFakeServiceStore()
	store.claimActivity = nil
	store.summaryClaim = nil
	store.insightsClaim = nil
	store.snapshot = activity.DashboardStateSnapshot{Exists: true, LeaseUntil: &now}
	store.pendingExists = false
	store.summaryDue = false
	store.insightsReady = true
	service = NewService(store, &fakeCatalog{value: activity.UnavailableEmoteCatalog()}, clock, loadConfig())
	result, err = service.Pass(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	if result.Events != 0 || !result.Ready {
		t.Fatalf("insights ready result = %+v", result)
	}
	if store.pendingExistsCall != 1 || store.summaryDueCall != 1 || store.insightsReadyCall != 1 {
		t.Fatalf("readiness calls = %d/%d/%d", store.pendingExistsCall, store.summaryDueCall, store.insightsReadyCall)
	}
}

func TestDashboardServiceErrorsStopThePass(t *testing.T) {
	now := time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)
	clock := &fixedClock{now: now}
	boom := errors.New("boom")
	store := newFakeServiceStore()
	store.activityClaimErr = boom
	service := NewService(store, &fakeCatalog{value: activity.UnavailableEmoteCatalog()}, clock, loadConfig())
	if _, err := service.Pass(context.Background(), false); !errors.Is(err, boom) {
		t.Fatalf("project error = %v", err)
	}
	for _, call := range store.calls {
		if call == "summary-claim" || call == "insights-claim" {
			t.Fatalf("project error must stop later refreshes: %v", store.calls)
		}
	}

	store = newFakeServiceStore()
	store.summaryClaimErr = boom
	service = NewService(store, &fakeCatalog{value: activity.UnavailableEmoteCatalog()}, clock, loadConfig())
	if _, err := service.Pass(context.Background(), false); !errors.Is(err, boom) {
		t.Fatalf("summary error = %v", err)
	}
	for _, call := range store.calls {
		if call == "insights-claim" {
			t.Fatal("summary error must stop insights refresh")
		}
	}
}

func TestDashboardConfig(t *testing.T) {
	cfg := loadConfig()
	if cfg.BatchLimit != 500 || cfg.Watchdog != 40*time.Second || cfg.IdleDelay != time.Second {
		t.Fatalf("config = %+v", cfg)
	}
	if dryRunText != "Dashboard activity: bounded metadata batches and cached 7/30-day ranks" {
		t.Fatalf("dryRunText = %q", dryRunText)
	}
}

type fixedClock struct{ now time.Time }

func (c *fixedClock) Now() time.Time                         { return c.now }
func (c *fixedClock) After(d time.Duration) <-chan time.Time { return make(chan time.Time) }

type fakeCatalog struct {
	value activity.ChannelEmoteCatalog
}

func (f *fakeCatalog) Get(ctx context.Context, channelID string) (activity.ChannelEmoteCatalog, error) {
	return f.value, nil
}
