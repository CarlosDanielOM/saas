package streams

import (
	"context"
	"errors"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/platform"
)

func TestGetLiveSessionMetricsAndErrorSwallowing(t *testing.T) {
	ctx := context.Background()
	clock := &fakeClock{now: time.Date(2026, 9, 5, 13, 0, 0, 0, time.UTC)}
	started := time.Date(2026, 9, 5, 12, 30, 0, 0, time.UTC)
	sessionID := bson.NewObjectID()
	store := &fakeStore{}
	store.findLiveSessionFn = func(context.Context, string) (*Session, error) {
		return &Session{
			ID: sessionID, ChannelID: "channel-🎬", StartedAt: started, Status: "live",
			AverageViewers: 21.4, PeakViewers: 50, Follows: 2, Subs: 3, Bits: 100, Donations: 12.5, Messages: 8, Commands: 4,
		}, nil
	}
	viewers := 17.0
	store.findLatestSnapshotFn = func(context.Context, string, bson.ObjectID) (*float64, error) { return &viewers, nil }
	svc := newTestService(store, nil, nil, &fakeLogger{}, clock)
	metrics := svc.GetLiveSessionMetrics(ctx, "channel-🎬", nil)
	if metrics == nil || !metrics.IsLive || metrics.DurationMinutes != 30 || metrics.CurrentViewers != 17 ||
		metrics.StartedAt == nil || *metrics.StartedAt != "2026-09-05T12:30:00.000Z" || metrics.Bits != 100 {
		t.Fatalf("metrics = %+v", metrics)
	}
	override := 99.0
	if got := svc.GetLiveSessionMetrics(ctx, "channel-🎬", &override); got == nil || got.CurrentViewers != 99 {
		t.Fatalf("override metrics = %+v", got)
	}

	logger := &fakeLogger{}
	storeErr := &fakeStore{findLiveSessionFn: func(context.Context, string) (*Session, error) {
		return nil, errors.New("Mongo unavailable")
	}}
	svcErr := newTestService(storeErr, nil, nil, logger, clock)
	if got := svcErr.GetLiveSessionMetrics(ctx, "channel", nil); got != nil {
		t.Fatalf("error metrics must be nil, got %+v", got)
	}
	if len(logger.records) == 0 || logger.records[0].level != platform.LogLevelError {
		t.Fatalf("error not logged: %+v", logger.records)
	}
}

func TestGetDashboardAnalyticsAggregates(t *testing.T) {
	ctx := context.Background()
	clock := &fakeClock{now: time.Date(2026, 9, 5, 13, 0, 0, 0, time.UTC)}
	liveID := bson.NewObjectID()
	ended1 := time.Date(2026, 9, 4, 13, 0, 0, 0, time.UTC)
	ended2 := time.Date(2026, 9, 5, 12, 0, 0, 0, time.UTC)
	store := &fakeStore{}
	var since time.Time
	store.findCompletedSessionsFn = func(_ context.Context, channelID string, at time.Time) ([]Session, error) {
		since = at
		if channelID != "channel-🎬" {
			t.Fatalf("channel = %q", channelID)
		}
		return []Session{
			{
				ChannelID: channelID, StartedAt: time.Date(2026, 9, 4, 12, 0, 0, 0, time.UTC), EndedAt: &ended1,
				Status: "offline", AverageViewers: 20.4, DurationMinutes: 60, Bits: 10, Donations: 5.126,
				Follows: 2, Subs: 3,
			},
			{
				ChannelID: channelID, StartedAt: time.Date(2026, 9, 5, 11, 0, 0, 0, time.UTC), EndedAt: &ended2,
				Status: "orphaned", AverageViewers: 30, DurationMinutes: 0, Bits: 4, Donations: 1,
				Follows: 1, Subs: 1,
			},
		}, nil
	}
	store.findLiveSessionFn = func(context.Context, string) (*Session, error) {
		return &Session{
			ID: liveID, ChannelID: "channel-🎬", StartedAt: time.Date(2026, 9, 5, 12, 30, 0, 0, time.UTC),
			Status: "live", AverageViewers: 10, Bits: 2, Donations: 0.5, Follows: 1, Subs: 1,
		}, nil
	}
	active := 12.6
	store.findLatestSnapshotFn = func(context.Context, string, bson.ObjectID) (*float64, error) { return &active, nil }
	svc := newTestService(store, nil, nil, &fakeLogger{}, clock)
	result, err := svc.GetDashboardAnalytics(ctx, "channel-🎬", 30)
	if err != nil {
		t.Fatal(err)
	}
	wantSince := time.Date(2026, 8, 7, 0, 0, 0, 0, time.UTC)
	if !since.Equal(wantSince) {
		t.Fatalf("since = %v, want %v", since, wantSince)
	}
	if len(result.StreamHistory) != 3 {
		t.Fatalf("stream history = %d", len(result.StreamHistory))
	}
	if result.StreamHistory[0].Viewers != 20 || result.StreamHistory[0].Donations != 5.13 || result.StreamHistory[1].Hours != 1 {
		t.Fatalf("history[0/1] = %+v %+v", result.StreamHistory[0], result.StreamHistory[1])
	}
	if result.StreamHistory[2].Date != "2026-09-05T13:00:00.000Z" || result.StreamHistory[2].Viewers != 10 {
		t.Fatalf("live history = %+v", result.StreamHistory[2])
	}
	if len(result.Trend) != 2 || result.Trend[0].Date != "2026-09-04T00:00:00.000Z" || result.Trend[1].Viewers != 20 {
		t.Fatalf("trend = %+v", result.Trend)
	}
	if result.KPIs.ActiveViewers != 13 || result.KPIs.TotalStreams != 3 || result.KPIs.TotalBits != 16 ||
		result.KPIs.AverageHoursPerStream != 0.8 || result.KPIs.MonthlyGoalSubs != 1000 ||
		result.KPIs.SubsProgressPct != 1 || result.KPIs.ActiveSubs != 5 {
		t.Fatalf("kpis = %+v", result.KPIs)
	}

	// Storage errors propagate (dashboard route rejects).
	storeErr := &fakeStore{findCompletedSessionsFn: func(context.Context, string, time.Time) ([]Session, error) {
		return nil, errors.New("Mongo unavailable")
	}}
	svcErr := newTestService(storeErr, nil, nil, &fakeLogger{}, clock)
	if _, err := svcErr.GetDashboardAnalytics(ctx, "channel", 30); err == nil {
		t.Fatal("dashboard storage error must propagate")
	}
}
