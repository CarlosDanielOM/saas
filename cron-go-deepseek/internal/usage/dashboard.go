package usage

import (
	"context"
	"math"
	"sort"
	"time"

	"dimacron/internal/platform"
	"dimacron/internal/wire"
)

// DashboardStore is the persistence boundary for ai_usage_dashboards and the
// receipts aggregate used by dashboards.
type DashboardStore interface {
	AggregateDashboard(ctx context.Context, filter DashboardAggregateFilter) ([]DailyAggregateRow, error)
	FindDashboardByKey(ctx context.Context, key string) (*DashboardDocument, error)
	SaveDashboard(ctx context.Context, document DashboardDocument) error
	FindOpenDashboards(ctx context.Context, now time.Time, limit int) ([]DashboardDocument, error)
	UpdateDashboardData(ctx context.Context, id any, data DashboardData, refreshedAt time.Time) error
}

// DashboardStateStore is the ledger-state dependency of computeDashboard.
type DashboardStateStore interface {
	FindLedgerState(ctx context.Context, channelID, customerID string) (*LedgerState, error)
}

// DashboardInput mirrors getAiUsageDashboard input.
type DashboardInput struct {
	ChannelID        string
	CustomerID       string
	PlanTier         string
	AccountCreatedAt time.Time
	Window           AiUsageWindow
}

// DashboardRequestFromInput mirrors the request object serialized into
// ai_usage_dashboards and hashed for its cache key.
func DashboardRequestFromInput(input DashboardInput) DashboardRequest {
	return DashboardRequest{
		ChannelID: input.ChannelID, CustomerID: input.CustomerID,
		PlanTier: input.PlanTier, AccountCreatedAt: isoMillis(input.AccountCreatedAt),
		Window: AiUsageWindowJSON{
			From: input.Window.From, To: input.Window.To, TimeZone: input.Window.TimeZone,
			StartTimestamp:        isoMillis(input.Window.StartTimestamp),
			EndTimestampExclusive: isoMillis(input.Window.EndTimestampExclusive),
			Days:                  nonNilStringSlice(input.Window.Days),
		},
	}
}

// ComputeDashboard mirrors computeDashboard.
func ComputeDashboard(ctx context.Context, dashboard DashboardStore, states DashboardStateStore, request DashboardRequest, nowOpt ...time.Time) (DashboardData, error) {
	now := time.Now().UTC()
	if len(nowOpt) > 0 {
		now = nowOpt[0]
	}
	start, startOK := parseISOString(request.Window.StartTimestamp)
	end, endOK := parseISOString(request.Window.EndTimestampExclusive)
	if !startOK || !endOK {
		return DashboardData{}, validationError("Invalid dashboard window")
	}
	rows, err := dashboard.AggregateDashboard(ctx, DashboardAggregateFilter{
		ChannelID: request.ChannelID, CustomerID: request.CustomerID,
		Start: start, End: end, TimeZone: request.Window.TimeZone, Now: now,
	})
	if err != nil {
		return DashboardData{}, err
	}
	type dailyAccumulator struct {
		date             string
		credits          float64
		transactionCount float64
	}
	dailyOrder := make([]string, 0, len(request.Window.Days))
	daily := make(map[string]*dailyAccumulator, len(request.Window.Days))
	for _, date := range request.Window.Days {
		if _, exists := daily[date]; !exists {
			dailyOrder = append(dailyOrder, date)
		}
		daily[date] = &dailyAccumulator{date: date}
	}
	type categoryAccumulator struct {
		category         string
		credits          float64
		transactionCount float64
	}
	type adjustmentAccumulator struct {
		adjustmentType   string
		grantedCredits   float64
		debitedCredits   float64
		transactionCount float64
	}
	categories := make(map[string]*categoryAccumulator)
	adjustments := make(map[string]*adjustmentAccumulator)
	spent, granted, debited, count := 0.0, 0.0, 0.0, 0.0
	for _, row := range rows {
		spent += row.Spent
		granted += row.Granted
		debited += row.Debited
		count += row.Count
		if day, exists := daily[row.Date]; exists {
			day.credits += row.Spent
			day.transactionCount += row.Count
		}
		if row.Count != 0 {
			key := row.Category
			if key == "" {
				key = "uncategorized"
			}
			category := categories[key]
			if category == nil {
				category = &categoryAccumulator{category: key}
				categories[key] = category
			}
			category.credits += row.Spent
			category.transactionCount += row.Count
		}
		if row.Adjustments != 0 {
			key := row.AdjustmentType
			adjustment := adjustments[key]
			if adjustment == nil {
				adjustment = &adjustmentAccumulator{adjustmentType: key}
				adjustments[key] = adjustment
			}
			adjustment.grantedCredits += row.Granted
			adjustment.debitedCredits += row.Debited
			adjustment.transactionCount += row.Adjustments
		}
	}
	dailyRows := make([]SummaryDaily, 0, len(dailyOrder))
	for _, date := range dailyOrder {
		day := daily[date]
		dailyRows = append(dailyRows, SummaryDaily{
			Date: day.date, Credits: day.credits, TransactionCount: day.transactionCount,
		})
	}
	categoryList := make([]*categoryAccumulator, 0, len(categories))
	for _, category := range categories {
		categoryList = append(categoryList, category)
	}
	sort.SliceStable(categoryList, func(i, j int) bool {
		if categoryList[i].credits != categoryList[j].credits {
			return categoryList[i].credits > categoryList[j].credits
		}
		return categoryList[i].category < categoryList[j].category
	})
	categoryRows := make([]DashboardCategory, 0, len(categoryList))
	for _, category := range categoryList {
		percentage := 0.0
		if spent != 0 {
			percentage = platform.RoundJS(category.credits/spent*10_000) / 100
		}
		categoryRows = append(categoryRows, DashboardCategory{
			Category: category.category, Credits: category.credits,
			TransactionCount: category.transactionCount, Percentage: percentage,
		})
	}
	adjustmentList := make([]*adjustmentAccumulator, 0, len(adjustments))
	for _, adjustment := range adjustments {
		adjustmentList = append(adjustmentList, adjustment)
	}
	sort.SliceStable(adjustmentList, func(i, j int) bool {
		return adjustmentList[i].adjustmentType < adjustmentList[j].adjustmentType
	})
	adjustmentRows := make([]DashboardAdjustment, 0, len(adjustmentList))
	for _, adjustment := range adjustmentList {
		adjustmentRows = append(adjustmentRows, DashboardAdjustment{
			Type: adjustment.adjustmentType, GrantedCredits: adjustment.grantedCredits,
			DebitedCredits: adjustment.debitedCredits, TransactionCount: adjustment.transactionCount,
		})
	}
	dayCount := len(request.Window.Days)
	average := 0.0
	if dayCount > 0 {
		average = platform.RoundJS((spent/float64(maxInt(1, dayCount)))*100) / 100
	}
	summary := &DashboardSummary{
		SchemaVersion: 1, ItemizationStartedAt: AIUsageItemizationStartedAt,
		Period:            SummaryPeriod{From: request.Window.From, To: request.Window.To, TimeZone: request.Window.TimeZone, DayCount: dayCount},
		TotalSpentCredits: spent, AverageDailySpentCredits: average,
		GrantedCredits: granted, AdjustmentDebitedCredits: debited,
		NetConsumedCredits: spent + debited - granted, TransactionCount: count,
		Daily: dailyRows, Categories: categoryRows, Adjustments: adjustmentRows,
	}
	state, err := states.FindLedgerState(ctx, request.ChannelID, request.CustomerID)
	if err != nil {
		return DashboardData{}, err
	}
	endDay := time.Date(now.UTC().Year(), now.UTC().Month(), now.UTC().Day(), 0, 0, 0, 0, time.UTC)
	endMs := endDay.UnixMilli()
	nowMs := now.UnixMilli()
	accountCreatedMs := int64(0)
	if createdAt, ok := parseDateValue(request.AccountCreatedAt); ok {
		accountCreatedMs = createdAt.UnixMilli()
	}
	coverageMs := nowMs
	if state != nil {
		if coverage := state.CoverageStart.UnixMilli(); coverage != 0 {
			coverageMs = coverage
		}
	}
	floorMs := nowMs - int64(GetAiUsageRetentionDays(request.PlanTier))*millisecondsPerDay
	if accountCreatedMs > floorMs {
		floorMs = accountCreatedMs
	}
	if coverageMs > floorMs {
		floorMs = coverageMs
	}
	startMs := int64(math.Ceil(float64(floorMs)/float64(millisecondsPerDay)) * float64(millisecondsPerDay))
	days := int(math.Floor(float64(endMs-startMs) / float64(millisecondsPerDay)))
	if days < 0 {
		days = 0
	}
	var history *AiUsagePacingHistory
	if days > 0 && state != nil {
		startTime := time.UnixMilli(startMs).UTC()
		historyRows, err := dashboard.AggregateDashboard(ctx, DashboardAggregateFilter{
			ChannelID: request.ChannelID, CustomerID: request.CustomerID,
			Start: startTime, End: endDay, TimeZone: "UTC", Now: now,
		})
		if err != nil {
			return DashboardData{}, err
		}
		totals := make(map[string]float64)
		for _, row := range historyRows {
			totals[row.Date] += row.Spent
		}
		samples := make([]float64, 0, days)
		for i := 0; i < days; i++ {
			date := time.UnixMilli(startMs + int64(i)*millisecondsPerDay).UTC().Format("2006-01-02")
			samples = append(samples, totals[date])
		}
		total := 0.0
		for _, sample := range samples {
			total += sample
		}
		mean := total / float64(days)
		variance := 0.0
		activeDays := 0.0
		for _, sample := range samples {
			diff := sample - mean
			variance += diff * diff
			if sample > 0 {
				activeDays++
			}
		}
		variance /= float64(days)
		recent := samples
		if len(recent) > 7 {
			recent = recent[len(recent)-7:]
		}
		recentTotal := 0.0
		for _, sample := range recent {
			recentTotal += sample
		}
		recentAverage := 0.0
		if len(recent) > 0 {
			recentAverage = recentTotal / float64(len(recent))
		}
		cv := 0.0
		if mean > 0 {
			cv = math.Sqrt(variance) / mean
		}
		active := activeDays
		cvValue := cv
		recentAvg := recentAverage
		recentCount := float64(len(recent))
		history = &AiUsagePacingHistory{
			AverageDailyCredits: mean, TotalSpentCredits: total, DayCount: float64(days),
			From: startTime.Format("2006-01-02"), To: time.UnixMilli(endMs - 1).UTC().Format("2006-01-02"),
			ActiveDayCount: &active, CoefficientOfVariation: &cvValue,
			RecentAverageDailyCredits: &recentAvg, RecentDayCount: &recentCount,
		}
	}
	return DashboardData{Summary: summary, History: history}, nil
}

// GetAiUsageDashboard mirrors getAiUsageDashboard.
func GetAiUsageDashboard(ctx context.Context, dashboard DashboardStore, states DashboardStateStore, cache Cache, input DashboardInput, nowFunc ...func() time.Time) (DashboardResult, error) {
	request := DashboardRequestFromInput(input)
	payload, err := marshalJSON(request)
	if err != nil {
		return DashboardResult{}, err
	}
	key := wire.SHA256Hex(payload)
	getNow := func() time.Time { return time.Now().UTC() }
	if len(nowFunc) > 0 && nowFunc[0] != nil {
		getNow = nowFunc[0]
	}
	now := getNow()
	existing, err := dashboard.FindDashboardByKey(ctx, key)
	if err != nil {
		return DashboardResult{}, err
	}
	if existing != nil && !existing.Dirty && now.Sub(existing.RefreshedAt) < 60_000*time.Millisecond {
		copied := existing.Data
		return DashboardResult{
			Summary: copied.Summary, History: copied.History,
			RefreshedAt: isoMillis(existing.RefreshedAt), Cached: true,
		}, nil
	}
	var computed DashboardData
	err = WithAiUsageLock(ctx, cache, input.ChannelID, input.CustomerID, func(lockCtx context.Context) error {
		data, err := ComputeDashboard(lockCtx, dashboard, states, request, now)
		if err != nil {
			return err
		}
		computed = data
		return dashboard.SaveDashboard(lockCtx, DashboardDocument{
			Key: key, ChannelID: input.ChannelID, CustomerID: input.CustomerID,
			PlanTier: input.PlanTier, Request: request, Data: data, Dirty: false,
			RefreshedAt: now, ExpiresAt: now.Add(24 * time.Hour),
			CreatedAt: now, UpdatedAt: now,
		})
	})
	if err != nil {
		return DashboardResult{}, err
	}
	return DashboardResult{Summary: computed.Summary, History: computed.History, RefreshedAt: isoMillis(now), Cached: false}, nil
}

// DashboardRefreshOptions bounds refreshAiUsageDashboards.
type DashboardRefreshOptions struct {
	Limit    int
	Stopping func() bool
	Bound    func(ctx context.Context, work func(context.Context) error) error
	Now      func() time.Time
}

// RefreshAiUsageDashboards mirrors refreshAiUsageDashboards.
func RefreshAiUsageDashboards(ctx context.Context, dashboard DashboardStore, states DashboardStateStore, cache Cache, options DashboardRefreshOptions) (int, error) {
	limit := options.Limit
	if limit == 0 {
		limit = 20
	}
	bound := options.Bound
	if bound == nil {
		bound = func(ctx context.Context, work func(context.Context) error) error { return work(ctx) }
	}
	getNow := options.Now
	if getNow == nil {
		getNow = func() time.Time { return time.Now().UTC() }
	}
	var docs []DashboardDocument
	if err := bound(ctx, func(workCtx context.Context) error {
		found, err := dashboard.FindOpenDashboards(workCtx, getNow(), limit)
		docs = found
		return err
	}); err != nil {
		return 0, err
	}
	refreshed := 0
	for _, doc := range docs {
		if options.Stopping != nil && options.Stopping() {
			break
		}
		document := doc
		if err := bound(ctx, func(workCtx context.Context) error {
			return WithAiUsageLock(workCtx, cache, document.ChannelID, document.CustomerID, func(lockCtx context.Context) error {
				now := getNow()
				data, err := ComputeDashboard(lockCtx, dashboard, states, document.Request, now)
				if err != nil {
					return err
				}
				return dashboard.UpdateDashboardData(lockCtx, document.ID, data, now)
			})
		}); err != nil {
			return refreshed, err
		}
		refreshed++
	}
	return refreshed, nil
}
