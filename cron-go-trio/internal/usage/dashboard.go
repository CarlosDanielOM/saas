package usage

import (
	"context"
	"math"
	"slices"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"dimacron/internal/doc"
)

// DashboardWindow is the serialized window of a stored dashboard request.
type DashboardWindow struct {
	From                  string   `bson:"from"`
	To                    string   `bson:"to"`
	TimeZone              string   `bson:"timeZone"`
	StartTimestamp        any      `bson:"startTimestamp"` // ISO strings as stored by the API
	EndTimestampExclusive any      `bson:"endTimestampExclusive"`
	Days                  []string `bson:"days"`
}

// DashboardRequest is the stored request of an ai_usage_dashboards document.
type DashboardRequest struct {
	ChannelID        string          `bson:"channelID"`
	CustomerID       string          `bson:"customerId"`
	PlanTier         string          `bson:"planTier"`
	AccountCreatedAt any             `bson:"accountCreatedAt"` // ISO string as stored by the API
	Window           DashboardWindow `bson:"window"`
}

// DashboardGroup is one aggregate row: at most one per day, category, kind
// and adjustment type, regardless of receipt volume.
type DashboardGroup struct {
	ID struct {
		Date           string `bson:"date"`
		Category       any    `bson:"category"`
		Kind           any    `bson:"kind"`
		AdjustmentType any    `bson:"adjustmentType"`
	} `bson:"_id"`
	Spent       float64 `bson:"spent"`
	Granted     float64 `bson:"granted"`
	Debited     float64 `bson:"debited"`
	Count       float64 `bson:"count"`
	Adjustments float64 `bson:"adjustments"`
	// Saved is what the logo banner discount saved: list price minus credits.
	Saved float64 `bson:"saved"`
}

// savedSum sums list price minus credits on usage that carries a real
// brand_banner discount, as ai_usage_dashboard.ts does.
func savedSum() bson.D {
	return bson.D{{Key: "$sum", Value: bson.D{{Key: "$cond", Value: bson.A{
		bson.D{{Key: "$and", Value: bson.A{
			bson.D{{Key: "$gt", Value: bson.A{"$credits", int32(0)}}},
			bson.D{{Key: "$ne", Value: bson.A{"$entryKind", "adjustment"}}},
			bson.D{{Key: "$eq", Value: bson.A{"$discount", "brand_banner"}}},
			bson.D{{Key: "$isNumber", Value: "$listCredits"}},
			bson.D{{Key: "$gt", Value: bson.A{"$listCredits", "$credits"}}},
		}}},
		bson.D{{Key: "$subtract", Value: bson.A{"$listCredits", "$credits"}}}, int32(0)}}}}}
}

func dashboardPipeline(channelID, customerID string, start, end time.Time, timeZone string, now time.Time) bson.A {
	return bson.A{
		bson.D{{Key: "$match", Value: bson.D{
			{Key: "channelID", Value: channelID}, {Key: "customerId", Value: customerID},
			{Key: "occurredAt", Value: bson.D{{Key: "$gte", Value: start}, {Key: "$lt", Value: end}}},
			{Key: "expiresAt", Value: bson.D{{Key: "$gt", Value: now}}},
		}}},
		bson.D{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: bson.D{
				{Key: "date", Value: dateToString(timeZone)},
				{Key: "category", Value: "$category"}, {Key: "kind", Value: "$entryKind"},
				{Key: "adjustmentType", Value: bson.D{{Key: "$ifNull", Value: bson.A{"$adjustmentType", "other"}}}},
			}},
			{Key: "spent", Value: bson.D{{Key: "$sum", Value: bson.D{{Key: "$cond", Value: bson.A{usageCondition(), "$credits", int32(0)}}}}}},
			{Key: "granted", Value: grantedSum()},
			{Key: "debited", Value: debitedSum()},
			{Key: "count", Value: bson.D{{Key: "$sum", Value: bson.D{{Key: "$cond", Value: bson.A{usageCondition(), int32(1), int32(0)}}}}}},
			{Key: "adjustments", Value: bson.D{{Key: "$sum", Value: bson.D{{Key: "$cond", Value: bson.A{
				bson.D{{Key: "$or", Value: bson.A{
					bson.D{{Key: "$eq", Value: bson.A{"$entryKind", "adjustment"}}},
					bson.D{{Key: "$lt", Value: bson.A{"$credits", int32(0)}}},
				}}},
				int32(1), int32(0)}}}}}},
			{Key: "saved", Value: savedSum()},
		}}},
	}
}

func (l *Ledger) aggregateDashboard(ctx context.Context, request DashboardRequest, start, end time.Time, timeZone string, now time.Time) ([]DashboardGroup, error) {
	cursor, err := l.coll(ReceiptsCollection).Aggregate(ctx, dashboardPipeline(request.ChannelID, request.CustomerID, start, end, timeZone, now))
	if err != nil {
		return nil, err
	}
	var rows []DashboardGroup
	if err := cursor.All(ctx, &rows); err != nil {
		return nil, err
	}
	return rows, nil
}

type categoryTotal struct {
	category              string
	credits, transactions float64
}

type adjustmentTotal struct {
	kind                           string
	granted, debited, transactions float64
}

func truthyKey(v any, fallback string) string {
	if !jsTruthy(v, true) {
		return fallback
	}
	return jsToString(v)
}

// BuildDashboardSummary folds window rows into the stored summary object.
func BuildDashboardSummary(window DashboardWindow, rows []DashboardGroup) Object {
	type dayTotal struct{ credits, transactions float64 }
	daily := make(map[string]*dayTotal, len(window.Days))
	for _, date := range window.Days {
		if _, ok := daily[date]; !ok {
			daily[date] = &dayTotal{}
		}
	}
	categories := []*categoryTotal{}
	categoryIndex := map[string]int{}
	adjustments := []*adjustmentTotal{}
	adjustmentIndex := map[string]int{}
	var spent, granted, debited, count, saved float64
	for _, row := range rows {
		spent += row.Spent
		granted += row.Granted
		debited += row.Debited
		count += row.Count
		saved += row.Saved
		if day := daily[row.ID.Date]; day != nil {
			day.credits += row.Spent
			day.transactions += row.Count
		}
		if jsTruthy(row.Count, true) {
			key := truthyKey(row.ID.Category, "uncategorized")
			i, ok := categoryIndex[key]
			if !ok {
				i = len(categories)
				categoryIndex[key] = i
				categories = append(categories, &categoryTotal{category: key})
			}
			categories[i].credits += row.Spent
			categories[i].transactions += row.Count
		}
		if jsTruthy(row.Adjustments, true) {
			key := jsToString(row.ID.AdjustmentType)
			i, ok := adjustmentIndex[key]
			if !ok {
				i = len(adjustments)
				adjustmentIndex[key] = i
				adjustments = append(adjustments, &adjustmentTotal{kind: key})
			}
			adjustments[i].granted += row.Granted
			adjustments[i].debited += row.Debited
			adjustments[i].transactions += row.Adjustments
		}
	}
	dayRows := make([]Object, 0, len(window.Days))
	seen := map[string]bool{}
	for _, date := range window.Days {
		if seen[date] {
			continue // a Map keeps one entry per date, at its first position
		}
		seen[date] = true
		day := daily[date]
		dayRows = append(dayRows, Object{{"date", date}, {"credits", day.credits}, {"transactionCount", day.transactions}})
	}
	slices.SortStableFunc(categories, func(a, b *categoryTotal) int {
		if diff := b.credits - a.credits; diff != 0 && !math.IsNaN(diff) {
			if diff > 0 {
				return 1
			}
			return -1
		}
		return localeCompare(a.category, b.category)
	})
	categoryRows := make([]Object, len(categories))
	for i, c := range categories {
		percentage := 0.0
		if jsTruthy(spent, true) {
			percentage = jsRound(c.credits/spent*10000) / 100
		}
		categoryRows[i] = Object{{"category", c.category}, {"credits", c.credits}, {"transactionCount", c.transactions}, {"percentage", percentage}}
	}
	slices.SortStableFunc(adjustments, func(a, b *adjustmentTotal) int { return localeCompare(a.kind, b.kind) })
	adjustmentRows := make([]Object, len(adjustments))
	for i, a := range adjustments {
		adjustmentRows[i] = Object{{"type", a.kind}, {"grantedCredits", a.granted}, {"debitedCredits", a.debited}, {"transactionCount", a.transactions}}
	}
	dayCount := float64(len(window.Days))
	return Object{
		{"schemaVersion", 1}, {"itemizationStartedAt", ItemizationStartedAt},
		{"period", Object{{"from", window.From}, {"to", window.To}, {"timeZone", window.TimeZone}, {"dayCount", dayCount}}},
		{"totalSpentCredits", spent},
		{"averageDailySpentCredits", jsRound(spent/math.Max(1, dayCount)*100) / 100},
		{"grantedCredits", granted}, {"adjustmentDebitedCredits", debited},
		{"netConsumedCredits", spent + debited - granted}, {"transactionCount", count}, {"savedCredits", saved},
		{"daily", dayRows}, {"categories", categoryRows}, {"adjustments", adjustmentRows},
	}
}

// HistoryWindow is the completed-UTC-day pacing baseline of a dashboard:
// start and day count (0 means no history).
func HistoryWindow(now time.Time, planTier string, accountCreatedAt any, state *LedgerState) (time.Time, time.Time, int) {
	now = doc.JSTime(now)
	end := utcDayStart(now)
	floor := float64(now.UnixMilli() - int64(RetentionDays(planTier))*dayMS)
	created := 0.0
	if at, ok := dateFromValue(accountCreatedAt, true); ok {
		created = float64(at.UnixMilli())
	}
	coverage := float64(now.UnixMilli())
	if state != nil && state.CoverageStart.UnixMilli() != 0 {
		coverage = float64(state.CoverageStart.UnixMilli())
	}
	floor = math.Max(floor, math.Max(created, coverage))
	start := msTime(int64(math.Ceil(floor/float64(dayMS))) * dayMS)
	days := int(math.Max(0, math.Floor(float64(end.Sub(start).Milliseconds())/float64(dayMS))))
	return start, end, days
}

// BuildHistory turns per-day totals into the pacing history.
func BuildHistory(start, end time.Time, days int, rows []DashboardGroup) *PacingHistory {
	totals := map[string]float64{}
	for _, row := range rows {
		totals[row.ID.Date] += row.Spent
	}
	samples := make([]float64, days)
	total := 0.0
	for i := range samples {
		samples[i] = totals[dayLabel(start.Add(time.Duration(int64(i)*dayMS)*time.Millisecond))]
		total += samples[i]
	}
	mean := total / float64(days)
	variance := 0.0
	active := 0.0
	for _, v := range samples {
		variance += (v - mean) * (v - mean)
		if v > 0 {
			active++
		}
	}
	variance /= float64(days)
	recent := samples[max(0, len(samples)-7):]
	recentTotal := 0.0
	for _, v := range recent {
		recentTotal += v
	}
	cv := 0.0
	if mean > 0 {
		cv = math.Sqrt(variance) / mean
	}
	recentAverage := recentTotal / float64(len(recent))
	recentDays := float64(len(recent))
	dayCount := float64(days)
	return &PacingHistory{
		AverageDailyCredits: mean, TotalSpentCredits: total, DayCount: dayCount,
		From: dayLabel(start), To: dayLabel(end.Add(-time.Millisecond)),
		ActiveDayCount: &active, CoefficientOfVariation: &cv, RecentAverageDailyCredits: &recentAverage, RecentDayCount: &recentDays,
	}
}

// ComputeDashboard is computeDashboard: the window summary plus the pacing
// history from completed UTC days the ledger covers.
func (l *Ledger) ComputeDashboard(ctx context.Context, request DashboardRequest, now time.Time) (Object, error) {
	now = doc.JSTime(now)
	start, ok1 := dateFromValue(request.Window.StartTimestamp, true)
	end, ok2 := dateFromValue(request.Window.EndTimestampExclusive, true)
	if !ok1 || !ok2 {
		return nil, errInvalidTime
	}
	rows, err := l.aggregateDashboard(ctx, request, start, end, request.Window.TimeZone, now)
	if err != nil {
		return nil, err
	}
	summary := BuildDashboardSummary(request.Window, rows)
	state, err := l.State(ctx, request.ChannelID, request.CustomerID)
	if err != nil {
		return nil, err
	}
	historyStart, historyEnd, days := HistoryWindow(now, request.PlanTier, request.AccountCreatedAt, state)
	var history *PacingHistory
	if days > 0 && state != nil {
		historyRows, err := l.aggregateDashboard(ctx, request, historyStart, historyEnd, "UTC", now)
		if err != nil {
			return nil, err
		}
		history = BuildHistory(historyStart, historyEnd, days, historyRows)
	}
	return Object{{"summary", summary}, {"history", history.object()}}, nil
}

type dashboardDoc struct {
	ID         bson.ObjectID    `bson:"_id"`
	ChannelID  string           `bson:"channelID"`
	CustomerID string           `bson:"customerId"`
	Request    DashboardRequest `bson:"request"`
}

// Dashboard refresh bounds.
const (
	DashboardRefreshLimit = 20
	dashboardMaxAge       = 60 * time.Second
)

// Bound runs one maintenance step under the worker's watchdog.
type Bound func(ctx context.Context, step func(context.Context) error) error

// RefreshDashboards is refreshAiUsageDashboards: up to limit dirty or stale
// unexpired dashboards, oldest first. It stops between dashboards when
// stopping reports true; the lookup and each refresh run under bound.
func (l *Ledger) RefreshDashboards(ctx context.Context, limit int64, stopping func() bool, bound Bound) (int, error) {
	if bound == nil {
		bound = func(ctx context.Context, step func(context.Context) error) error { return step(ctx) }
	}
	now := l.now()
	var docs []dashboardDoc
	err := bound(ctx, func(ctx context.Context) error {
		cursor, err := l.coll(DashboardsCollection).Find(ctx, bson.D{
			{Key: "expiresAt", Value: bson.D{{Key: "$gt", Value: now}}},
			{Key: "$or", Value: bson.A{
				bson.D{{Key: "dirty", Value: true}},
				bson.D{{Key: "refreshedAt", Value: bson.D{{Key: "$lte", Value: now.Add(-dashboardMaxAge)}}}},
			}},
		}, options.Find().SetSort(bson.D{{Key: "refreshedAt", Value: 1}}).SetLimit(limit))
		if err != nil {
			return err
		}
		return cursor.All(ctx, &docs)
	})
	if err != nil {
		return 0, err
	}
	refreshed := 0
	for _, document := range docs {
		if stopping != nil && stopping() {
			break
		}
		err := bound(ctx, func(ctx context.Context) error {
			_, err := WithLock(ctx, l.Cache, l.Clock, document.ChannelID, document.CustomerID, func(ctx context.Context) (struct{}, error) {
				data, err := l.ComputeDashboard(ctx, document.Request, l.now())
				if err != nil {
					return struct{}{}, err
				}
				_, err = l.coll(DashboardsCollection).UpdateOne(ctx, bson.D{{Key: "_id", Value: document.ID}}, bson.D{{Key: "$set", Value: bson.D{
					{Key: "data", Value: toBSON(data)}, {Key: "dirty", Value: false}, {Key: "refreshedAt", Value: l.now()},
				}}})
				return struct{}{}, err
			})
			return err
		})
		if err != nil {
			return refreshed, err
		}
		refreshed++
	}
	return refreshed, nil
}
