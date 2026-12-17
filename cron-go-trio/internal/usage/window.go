package usage

import (
	"math"
	"time"

	"dimacron/internal/doc"
)

// Window is AiUsageWindow.
type Window struct {
	From, To, TimeZone string
	Start, End         time.Time // End is exclusive
	Days               []string
}

// BillingPeriod is AiUsageBillingPeriod.
type BillingPeriod struct {
	Source           string // subscription, free_monthly, rolling_30_day or custom
	StartsAt, EndsAt string
	From, To         string
	TotalDayCount    int
	ElapsedDayCount  int
}

// CreditsSnapshot is the subset of the credit snapshot pacing reads.
type CreditsSnapshot struct {
	Used, Limit, Balance float64
	Available            bool
	Status               string
}

// Pacing is AiUsagePacing; nil pointers are JSON null.
type Pacing struct {
	Status, ForecastBasis, ForecastRateBasis, Confidence string
	ConfidenceReasons                                    []string
	RecentAverageDailyCredits                            *float64
	RecentHistoryDays                                    float64
	QuotaUsedPercent, AverageDailyCredits                float64
	CurrentCycleAverageDailyCredits                      float64
	HistoricalAverageDailyCredits                        *float64
	ForecastHistoryDays, ProjectedPeriodCredits          float64
	ProjectedQuotaUsedPercent, ProjectedOverageCredits   float64
	RemainingPeriodDays, DailyCreditsToLastPeriod        float64
	ExpectedToExhaustWithinPeriod                        bool
	EstimatedDaysUntilExhaustion                         *float64
	EstimatedExhaustionAt                                *string
}

const minimumPacingHistoryDays = 7

// FreeCreditPeriod is resolveFreeCreditPeriod: the monthly free-credit period
// anchored on a UTC instant, clamped to month ends.
func FreeCreditPeriod(anchor, now time.Time) (time.Time, time.Time, bool) {
	anchor, now = doc.JSTime(anchor), doc.JSTime(now)
	if anchor.After(now) {
		return time.Time{}, time.Time{}, false
	}
	offset := (now.Year()-anchor.Year())*12 + int(now.Month()) - int(anchor.Month())
	start := addUTCMonths(anchor, offset)
	if start.After(now) {
		offset--
		start = addUTCMonths(anchor, offset)
	}
	return start, addUTCMonths(anchor, offset+1), true
}

func addUTCMonths(anchor time.Time, months int) time.Time {
	first := time.Date(anchor.Year(), anchor.Month()+time.Month(months), 1, anchor.Hour(), anchor.Minute(), anchor.Second(), anchor.Nanosecond(), time.UTC)
	lastDay := time.Date(first.Year(), first.Month()+1, 0, 0, 0, 0, 0, time.UTC).Day()
	return time.Date(first.Year(), first.Month(), min(anchor.Day(), lastDay), first.Hour(), first.Minute(), first.Second(), first.Nanosecond(), time.UTC)
}

// BuildPacing is buildAiUsagePacing; nil outside a subscription or free
// monthly period, or when credits are unavailable.
func BuildPacing(credits CreditsSnapshot, period BillingPeriod, history *PacingHistory, historyComplete *bool, now time.Time) *Pacing {
	if (period.Source != "subscription" && period.Source != "free_monthly") || !credits.Available {
		return nil
	}
	start, ok1 := ParseDate(period.StartsAt)
	end, ok2 := ParseDate(period.EndsAt)
	if !ok1 || !ok2 || !start.Before(end) {
		return nil
	}
	nowMS, startMS, endMS := float64(doc.JSTime(now).UnixMilli()), float64(start.UnixMilli()), float64(end.UnixMilli())
	day := float64(dayMS)
	totalDays := (endMS - startMS) / day
	elapsedDays := math.Max(1, math.Min(totalDays, (math.Min(nowMS, endMS)-startMS)/day))
	remaining := math.Max(0, (endMS-math.Max(nowMS, startMS))/day)
	used, limit, balance := math.Max(0, credits.Used), math.Max(0, credits.Limit), math.Max(0, credits.Balance)
	cycleAverage := used / elapsedDays
	var usable *PacingHistory
	if history != nil && history.DayCount >= minimumPacingHistoryDays {
		usable = history
	}
	forecast := cycleAverage
	if usable != nil {
		forecast = math.Max(0, usable.AverageDailyCredits)
	}
	projected := used + forecast*remaining
	availableForForecast := math.Max(limit, credits.Used+balance)
	overage := math.Max(0, math.Ceil(projected-availableForForecast))
	var estimated *float64
	switch {
	case balance <= 0:
		estimated = new(float64)
	case forecast > 0:
		v := balance / forecast
		estimated = &v
	}
	expected := estimated != nil && *estimated < remaining
	show := balance <= 0 || expected
	p := &Pacing{
		ConfidenceReasons: []string{}, ExpectedToExhaustWithinPeriod: expected,
		ForecastBasis: "current_free_credit_period", ForecastRateBasis: "current_cycle",
	}
	if show && estimated != nil {
		at := ISO(msTime(int64(nowMS + *estimated*day)))
		p.EstimatedExhaustionAt = &at
		d := rounded(*estimated, 1)
		p.EstimatedDaysUntilExhaustion = &d
	}
	switch {
	case credits.Status == "exhausted" || balance <= 0:
		p.Status = "exhausted"
	case forecast <= 0:
		p.Status = "no_usage"
	case expected:
		p.Status = "over_pace"
	default:
		p.Status = "within_pace"
	}
	historyDays, activeDays, variability := elapsedDays, 0.0, math.Inf(1)
	if usable != nil {
		if usable.DayCount != 0 {
			historyDays = usable.DayCount
		}
		if usable.ActiveDayCount != nil {
			activeDays = *usable.ActiveDayCount
		}
		if usable.CoefficientOfVariation != nil {
			variability = *usable.CoefficientOfVariation
		}
	}
	if historyDays < 7 {
		p.ConfidenceReasons = append(p.ConfidenceReasons, "insufficient_history")
	}
	if activeDays < 3 {
		p.ConfidenceReasons = append(p.ConfidenceReasons, "limited_activity")
	}
	if doc.IsFinite(variability) && variability > 1 {
		p.ConfidenceReasons = append(p.ConfidenceReasons, "variable_usage")
	}
	incomplete := historyComplete != nil && !*historyComplete
	if incomplete {
		p.ConfidenceReasons = append(p.ConfidenceReasons, "history_sync_pending")
	}
	switch {
	case incomplete || historyDays < 7 || activeDays < 3:
		p.Confidence = "low"
	case historyDays >= 21 && activeDays >= 7 && variability <= 1:
		p.Confidence = "high"
	default:
		p.Confidence = "medium"
	}
	if history != nil && history.RecentAverageDailyCredits != nil {
		v := rounded(*history.RecentAverageDailyCredits, 2)
		p.RecentAverageDailyCredits = &v
	}
	if history != nil && history.RecentDayCount != nil && jsTruthy(*history.RecentDayCount, true) {
		p.RecentHistoryDays = *history.RecentDayCount
	}
	if period.Source == "subscription" {
		p.ForecastBasis = "current_billing_period"
	}
	if usable != nil {
		p.ForecastRateBasis = "retention_history"
		v := rounded(usable.AverageDailyCredits, 2)
		p.HistoricalAverageDailyCredits = &v
		p.ForecastHistoryDays = rounded(usable.DayCount, 1)
	}
	if limit > 0 {
		p.QuotaUsedPercent = rounded(math.Max(0, credits.Used)/limit*100, 2)
		p.ProjectedQuotaUsedPercent = rounded(projected/limit*100, 2)
	}
	p.AverageDailyCredits = rounded(forecast, 2)
	p.CurrentCycleAverageDailyCredits = rounded(cycleAverage, 2)
	p.ProjectedPeriodCredits = jsRound(projected)
	p.ProjectedOverageCredits = overage
	p.RemainingPeriodDays = rounded(remaining, 2)
	if remaining > 0 {
		p.DailyCreditsToLastPeriod = rounded(balance/remaining, 2)
	}
	return p
}
