package usage

import (
	"context"
	"testing"
	"time"
)

func TestComputeDashboardSummaryHistoryAndCache(t *testing.T) {
	now := testTime("2026-09-19T12:00:00Z")
	endDay := testTime("2026-09-19T00:00:00Z")
	historyStart := testTime("2026-08-20T00:00:00Z")
	days := make([]string, 0, 31)
	for day := historyStart; !day.After(testTime("2026-09-19T00:00:00Z")); day = day.Add(24 * time.Hour) {
		days = append(days, day.Format("2006-01-02"))
	}
	state := &LedgerState{
		ChannelID: "channel-1", CustomerID: "customer-1",
		CoverageStart: historyStart, BackfilledAt: now, ReportVersion: AIUsageReportVersion,
	}
	aggregate := func(ctx context.Context, filter DashboardAggregateFilter) ([]DailyAggregateRow, error) {
		if filter.End.Equal(endDay) {
			rows := make([]DailyAggregateRow, 0, 30)
			for day := historyStart; day.Before(endDay); day = day.Add(24 * time.Hour) {
				rows = append(rows, DailyAggregateRow{
					Date: day.Format("2006-01-02"), Category: "tts", EntryKind: "usage", Spent: 100, Count: 1,
				})
			}
			return rows, nil
		}
		return []DailyAggregateRow{
			{Date: "2026-09-19", Category: "tts", EntryKind: "usage", Spent: 180, Count: 1},
			{Date: "2026-09-19", Category: "ai_chat", EntryKind: "usage", Spent: 50, Count: 1},
			{Date: "2026-09-19", Category: "credit_adjustment", EntryKind: "adjustment", AdjustmentType: "monthly_reset", Granted: 5000, Debited: 25, Adjustments: 2},
		}, nil
	}
	dashboard := &fakeDashboardStore{aggregate: aggregate}
	states := &fakeDashboardStates{fakeLedgerStore: fakeLedgerStore{
		findState: func(ctx context.Context, channelID, customerID string) (*LedgerState, error) {
			return state, nil
		},
	}}
	input := DashboardInput{
		ChannelID: "channel-1", CustomerID: "customer-1", PlanTier: "pro",
		AccountCreatedAt: testTime("2025-01-01T00:00:00Z"),
		Window: AiUsageWindow{
			From: "2026-08-20", To: "2026-09-19", TimeZone: "UTC",
			StartTimestamp: historyStart, EndTimestampExclusive: testTime("2026-09-20T00:00:00Z"), Days: days,
		},
	}
	request := DashboardRequestFromInput(input)
	data, err := ComputeDashboard(context.Background(), dashboard, states, request, now)
	if err != nil {
		t.Fatal(err)
	}
	if data.Summary == nil || data.Summary.TotalSpentCredits != 230 || data.Summary.GrantedCredits != 5000 ||
		data.Summary.AdjustmentDebitedCredits != 25 || data.Summary.NetConsumedCredits != 230+25-5000 ||
		len(data.Summary.Categories) != 2 || data.Summary.Categories[0].Category != "tts" ||
		len(data.Summary.Adjustments) != 1 || data.Summary.Adjustments[0].Type != "monthly_reset" {
		t.Fatalf("unexpected summary %#v", data.Summary)
	}
	if data.History == nil || data.History.AverageDailyCredits != 100 || data.History.DayCount != 30 ||
		data.History.TotalSpentCredits != 3000 || data.History.From != "2026-08-20" ||
		data.History.To != "2026-09-18" || data.History.ActiveDayCount == nil || *data.History.ActiveDayCount != 30 ||
		data.History.RecentAverageDailyCredits == nil || *data.History.RecentAverageDailyCredits != 100 ||
		data.History.CoefficientOfVariation == nil || *data.History.CoefficientOfVariation != 0 {
		t.Fatalf("unexpected history %#v", data.History)
	}

	var saved *DashboardDocument
	saveCalls := 0
	cachedDashboard := &fakeDashboardStore{
		aggregate: aggregate,
		findByKey: func(ctx context.Context, key string) (*DashboardDocument, error) {
			if saved != nil && saved.Key == key {
				copyDoc := *saved
				copyDoc.Data = DashboardData{Summary: saved.Data.Summary, History: saved.Data.History}
				return &copyDoc, nil
			}
			return nil, nil
		},
		save: func(ctx context.Context, document DashboardDocument) error {
			saveCalls++
			copyDoc := document
			saved = &copyDoc
			return nil
		},
	}
	nowFunc := func() time.Time { return now }
	cache := newFakeCache()
	first, err := GetAiUsageDashboard(context.Background(), cachedDashboard, states, cache, input, nowFunc)
	if err != nil || first.Cached || saveCalls != 1 || first.Summary == nil {
		t.Fatalf("first=%#v err=%v saves=%d", first, err, saveCalls)
	}
	second, err := GetAiUsageDashboard(context.Background(), cachedDashboard, states, cache, input, nowFunc)
	if err != nil || !second.Cached || saveCalls != 1 {
		t.Fatalf("second=%#v err=%v saves=%d", second, err, saveCalls)
	}
}

func TestRefreshAiUsageDashboardsStopsBetweenItems(t *testing.T) {
	now := testTime("2026-09-19T12:00:00Z")
	updated := 0
	dashboard := &fakeDashboardStore{
		aggregate: func(ctx context.Context, filter DashboardAggregateFilter) ([]DailyAggregateRow, error) {
			return nil, nil
		},
		findOpen: func(ctx context.Context, nowArg time.Time, limit int) ([]DashboardDocument, error) {
			return []DashboardDocument{{
				ID: "dash-1", ChannelID: "channel-1", CustomerID: "customer-1",
				Request: DashboardRequest{
					ChannelID: "channel-1", CustomerID: "customer-1", PlanTier: "free",
					AccountCreatedAt: "2026-01-01T00:00:00.000Z",
					Window: AiUsageWindowJSON{
						From: "2026-09-01", To: "2026-09-01", TimeZone: "UTC",
						StartTimestamp:        "2026-09-01T00:00:00.000Z",
						EndTimestampExclusive: "2026-09-02T00:00:00.000Z",
						Days:                  []string{"2026-09-01"},
					},
				},
			}}, nil
		},
		update: func(ctx context.Context, id any, data DashboardData, refreshedAt time.Time) error {
			updated++
			if id != "dash-1" || refreshedAt != now {
				t.Fatalf("unexpected update id=%v refreshedAt=%v", id, refreshedAt)
			}
			return nil
		},
	}
	states := &fakeDashboardStates{}
	refreshed, err := RefreshAiUsageDashboards(context.Background(), dashboard, states, newFakeCache(), DashboardRefreshOptions{
		Limit: 20, Now: func() time.Time { return now },
	})
	if err != nil || refreshed != 1 || updated != 1 {
		t.Fatalf("refreshed=%d updated=%d err=%v", refreshed, updated, err)
	}
}
