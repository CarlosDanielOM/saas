package usage

import (
	"testing"
	"time"

	"dimacron/internal/doc"
)

func dailyGroup(date string, category any, spent, granted, debited, count float64, expires time.Time) DailyGroup {
	g := DailyGroup{Spent: spent, Granted: granted, Debited: debited, Count: count, ExpiresAt: expires}
	g.ID.Date, g.ID.Category = date, category
	return g
}

func TestBuildDailyRowsFoldsCategories(t *testing.T) {
	early, late := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC)
	rows := BuildDailyRows([]DailyGroup{
		dailyGroup("2026-12-02", "tts", 10, 0, 0, 2, early),
		dailyGroup("2026-12-01", "credit_adjustment", 0, 500, 7, 0, early),
		dailyGroup("2026-12-02", "weird", 4, 0, 0, 1, late),
		dailyGroup("2026-12-02", nil, 6, 0, 0, 1, early),
	})
	if len(rows) != 2 || rows[0].Date != "2026-12-02" || rows[1].Date != "2026-12-01" {
		t.Fatalf("rows keep first-seen day order: %+v", rows)
	}
	day := rows[0]
	if day.SpentCredits != 20 || day.TransactionCount != 4 || !day.ExpiresAt.Equal(late) {
		t.Fatalf("day = %+v", day)
	}
	got := StringifyJSON(day.Categories)
	if got != `{"tts":{"credits":10,"transactionCount":2},"uncategorized":{"credits":6,"transactionCount":1}}` {
		t.Fatalf("two invalid categories collapse and the later one wins, in place: %s", got)
	}
	document, err := rows[1].document("1", "c", TierFree, early)
	if err != nil || doc.Get(document, "netConsumedCredits") != int32(-493) || len(rows[1].Categories) != 0 {
		t.Fatalf("adjustment day = %v %v", document, err)
	}
	dayStart, _ := doc.Get(document, "dayStart").(time.Time)
	if doc.Get(document, "__v") != int32(0) || !dayStart.Equal(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatal("insertMany adds the version key and day start")
	}
}

func dashboardGroup(date, category, kind, adjustment string, spent, granted, debited, count, adjustments float64) DashboardGroup {
	g := DashboardGroup{Spent: spent, Granted: granted, Debited: debited, Count: count, Adjustments: adjustments}
	g.ID.Date, g.ID.Kind, g.ID.AdjustmentType = date, kind, adjustment
	if category != "" {
		g.ID.Category = category
	}
	return g
}

func withSaved(g DashboardGroup, saved float64) DashboardGroup { g.Saved = saved; return g }

func TestBuildDashboardSummary(t *testing.T) {
	window := DashboardWindow{From: "2026-12-01", To: "2026-12-02", TimeZone: "America/Mexico_City", Days: []string{"2026-12-01", "2026-12-02"}}
	summary := BuildDashboardSummary(window, []DashboardGroup{
		withSaved(dashboardGroup("2026-12-01", "tts", "usage", "other", 30, 0, 0, 3, 0), 3),
		withSaved(dashboardGroup("2026-12-02", "ai_chat", "usage", "other", 30, 0, 0, 1, 0), 4),
		dashboardGroup("2026-12-02", "", "usage", "other", 7, 0, 0, 1, 0),
		dashboardGroup("2026-12-02", "credit_adjustment", "adjustment", "monthly_reset", 0, 25000, 0, 0, 1),
		dashboardGroup("2026-11-30", "credit_adjustment", "adjustment", "correction", 0, 0, 5, 0, 1),
	})
	got := StringifyJSON(summary)
	want := `{"schemaVersion":1,"itemizationStartedAt":"2026-09-18T19:30:00.000Z","period":{"from":"2026-12-01","to":"2026-12-02","timeZone":"America/Mexico_City","dayCount":2},` +
		`"totalSpentCredits":67,"averageDailySpentCredits":33.5,"grantedCredits":25000,"adjustmentDebitedCredits":5,"netConsumedCredits":-24928,"transactionCount":5,"savedCredits":7,` +
		`"daily":[{"date":"2026-12-01","credits":30,"transactionCount":3},{"date":"2026-12-02","credits":37,"transactionCount":2}],` +
		`"categories":[{"category":"ai_chat","credits":30,"transactionCount":1,"percentage":44.78},{"category":"tts","credits":30,"transactionCount":3,"percentage":44.78},` +
		`{"category":"uncategorized","credits":7,"transactionCount":1,"percentage":10.45}],` +
		`"adjustments":[{"type":"correction","grantedCredits":0,"debitedCredits":5,"transactionCount":1},{"type":"monthly_reset","grantedCredits":25000,"debitedCredits":0,"transactionCount":1}]}`
	if got != want {
		t.Fatalf("summary\n got %s\nwant %s", got, want)
	}
}

func TestHistoryWindowUsesCompletedCoveredDays(t *testing.T) {
	now := time.Date(2026, 12, 17, 15, 30, 0, 0, time.UTC)
	state := &LedgerState{CoverageStart: time.Date(2026, 12, 3, 8, 0, 0, 0, time.UTC)}
	start, end, days := HistoryWindow(now, TierPro, "2026-12-05T10:00:00.000Z", state)
	if !start.Equal(time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)) || !end.Equal(time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)) || days != 11 {
		t.Fatalf("window = %v %v %d", start, end, days)
	}
	if _, _, days := HistoryWindow(now, TierFree, "garbage", nil); days != 0 {
		t.Fatal("no ledger state means no history days (the floor is now)")
	}
	history := BuildHistory(start, end, days, []DashboardGroup{
		dashboardGroup("2026-12-06", "tts", "usage", "other", 110, 0, 0, 1, 0),
		dashboardGroup("2026-12-16", "tts", "usage", "other", 70, 0, 0, 1, 0),
		dashboardGroup("2026-12-16", "ai_chat", "usage", "other", 40, 0, 0, 1, 0),
	})
	if history.TotalSpentCredits != 220 || history.AverageDailyCredits != 20 || *history.ActiveDayCount != 2 || *history.RecentDayCount != 7 {
		t.Fatalf("history = %+v", history)
	}
	if *history.RecentAverageDailyCredits != 110.0/7 || history.From != "2026-12-06" || history.To != "2026-12-16" || *history.CoefficientOfVariation <= 1 {
		t.Fatalf("history = %+v cv %v", history, *history.CoefficientOfVariation)
	}
}

func TestFreeCreditPeriodClampsMonthEnds(t *testing.T) {
	anchor := time.Date(2026, 1, 31, 18, 0, 0, 0, time.UTC)
	start, end, ok := FreeCreditPeriod(anchor, time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC))
	if !ok || !start.Equal(time.Date(2026, 2, 28, 18, 0, 0, 0, time.UTC)) || !end.Equal(time.Date(2026, 3, 31, 18, 0, 0, 0, time.UTC)) {
		t.Fatalf("period = %v %v", start, end)
	}
	if _, _, ok := FreeCreditPeriod(anchor, anchor.Add(-time.Second)); ok {
		t.Fatal("no period before the anchor")
	}
}

func TestBuildPacing(t *testing.T) {
	now := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	period := BillingPeriod{Source: "subscription", StartsAt: "2026-12-01T00:00:00.000Z", EndsAt: "2026-12-31T00:00:00.000Z"}
	p := BuildPacing(CreditsSnapshot{Used: 100000, Limit: 200000, Balance: 100000, Available: true, Status: "available"}, period, nil, nil, now)
	if p == nil || p.Status != "over_pace" || p.AverageDailyCredits != 10000 || p.ProjectedPeriodCredits != 300000 || p.ProjectedOverageCredits != 100000 {
		t.Fatalf("pacing = %+v", p)
	}
	if *p.EstimatedDaysUntilExhaustion != 10 || *p.EstimatedExhaustionAt != "2026-12-21T00:00:00.000Z" || p.Confidence != "low" {
		t.Fatalf("exhaustion = %+v", p)
	}
	if BuildPacing(CreditsSnapshot{Available: true}, BillingPeriod{Source: "custom"}, nil, nil, now) != nil {
		t.Fatal("custom ranges have no pacing")
	}
	active, cv, recent, recentDays := 20.0, 0.5, 900.0, 7.0
	history := &PacingHistory{AverageDailyCredits: 1000, DayCount: 25, ActiveDayCount: &active, CoefficientOfVariation: &cv, RecentAverageDailyCredits: &recent, RecentDayCount: &recentDays}
	p = BuildPacing(CreditsSnapshot{Used: 10000, Limit: 200000, Balance: 190000, Available: true}, period, history, nil, now)
	if p.Status != "within_pace" || p.Confidence != "high" || p.ForecastRateBasis != "retention_history" || p.EstimatedExhaustionAt != nil || p.RecentHistoryDays != 7 {
		t.Fatalf("history pacing = %+v", p)
	}
}
