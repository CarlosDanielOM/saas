package usage

import (
	"math"
	"time"

	"dimacron/internal/platform"
)

// AiCreditsSnapshot mirrors the fields of AiCreditsData used by pacing.
type AiCreditsSnapshot struct {
	Used      float64
	Limit     float64
	Balance   float64
	Available bool
	Status    string
}

// BuildPacingInput mirrors buildAiUsagePacing input.
type BuildPacingInput struct {
	Credits         AiCreditsSnapshot
	BillingPeriod   AiUsageBillingPeriod
	History         *AiUsagePacingHistory
	HistoryComplete *bool
	Now             *time.Time
}

// BuildAiUsagePacing mirrors buildAiUsagePacing.
func BuildAiUsagePacing(input BuildPacingInput) *AiUsagePacing {
	if input.BillingPeriod.Source != PeriodSubscription && input.BillingPeriod.Source != PeriodFreeMonthly {
		return nil
	}
	if !input.Credits.Available {
		return nil
	}
	now := time.Now().UTC()
	if input.Now != nil {
		now = *input.Now
	}
	start, startOK := parseISOString(input.BillingPeriod.StartsAt)
	end, endOK := parseISOString(input.BillingPeriod.EndsAt)
	if !startOK || !endOK || !start.Before(end) {
		return nil
	}
	isSubscription := input.BillingPeriod.Source == PeriodSubscription
	msPerDay := float64(millisecondsPerDay)
	totalDays := float64(end.Sub(start)) / float64(time.Millisecond) / msPerDay
	minNowEnd := now
	if end.Before(minNowEnd) {
		minNowEnd = end
	}
	elapsedDays := maxFloat(1, minFloat(totalDays, float64(minNowEnd.Sub(start))/float64(time.Millisecond)/msPerDay))
	maxNowStart := now
	if start.After(maxNowStart) {
		maxNowStart = start
	}
	remainingPeriodDays := maxFloat(0, float64(end.Sub(maxNowStart))/float64(time.Millisecond)/msPerDay)
	used := maxFloat(0, input.Credits.Used)
	limit := maxFloat(0, input.Credits.Limit)
	balance := maxFloat(0, input.Credits.Balance)
	currentCycleAverage := used / elapsedDays

	var usableHistory *AiUsagePacingHistory
	if input.History != nil && input.History.DayCount >= minimumPacingHistoryDays {
		usableHistory = input.History
	}
	forecastDaily := currentCycleAverage
	if usableHistory != nil {
		forecastDaily = maxFloat(0, usableHistory.AverageDailyCredits)
	}
	projectedPeriodCredits := used + forecastDaily*remainingPeriodDays
	availableForForecast := maxFloat(limit, input.Credits.Used+balance)
	projectedOverageCredits := maxFloat(0, math.Ceil(projectedPeriodCredits-availableForForecast))

	var estimatedDays *float64
	if balance <= 0 {
		estimatedDays = floatPtr(0)
	} else if forecastDaily > 0 {
		estimatedDays = floatPtr(balance / forecastDaily)
	}
	expectedToExhaust := estimatedDays != nil && *estimatedDays < remainingPeriodDays
	showExhaustion := balance <= 0 || expectedToExhaust
	var estimatedExhaustionAt *string
	if showExhaustion && estimatedDays != nil {
		// Match JS Date's TimeClip after adding the fractional millisecond
		// offset as a double (adding before truncation avoids losing a ms).
		at := time.UnixMilli(int64(math.Trunc(float64(now.UnixMilli()) + *estimatedDays*msPerDay))).UTC()
		estimatedExhaustionAt = strPtr(isoMillis(at))
	}

	status := "within_pace"
	if input.Credits.Status == "exhausted" || balance <= 0 {
		status = "exhausted"
	} else if forecastDaily <= 0 {
		status = "no_usage"
	} else if expectedToExhaust {
		status = "over_pace"
	}

	confidenceReasons := make([]string, 0)
	historyDays := elapsedDays
	activeDays := 0.0
	variability := math.Inf(1)
	if usableHistory != nil {
		historyDays = usableHistory.DayCount
		if usableHistory.ActiveDayCount != nil {
			activeDays = *usableHistory.ActiveDayCount
		}
		if usableHistory.CoefficientOfVariation != nil {
			variability = *usableHistory.CoefficientOfVariation
		}
	}
	if historyDays < 7 {
		confidenceReasons = append(confidenceReasons, "insufficient_history")
	}
	if activeDays < 3 {
		confidenceReasons = append(confidenceReasons, "limited_activity")
	}
	if !math.IsInf(variability, 0) && !math.IsNaN(variability) && variability > 1 {
		confidenceReasons = append(confidenceReasons, "variable_usage")
	}
	historyCompleteFalse := input.HistoryComplete != nil && !*input.HistoryComplete
	if historyCompleteFalse {
		confidenceReasons = append(confidenceReasons, "history_sync_pending")
	}
	confidence := "medium"
	if historyCompleteFalse || historyDays < 7 || activeDays < 3 {
		confidence = "low"
	} else if historyDays >= 21 && activeDays >= 7 && variability <= 1 {
		confidence = "high"
	}

	var recentAverage *float64
	if input.History != nil && input.History.RecentAverageDailyCredits != nil {
		recentAverage = floatPtr(rounded(*input.History.RecentAverageDailyCredits, 2))
	}
	recentHistoryDays := 0.0
	if input.History != nil && input.History.RecentDayCount != nil {
		recentHistoryDays = *input.History.RecentDayCount
	}
	forecastBasis := "current_free_credit_period"
	if isSubscription {
		forecastBasis = "current_billing_period"
	}
	forecastRateBasis := "current_cycle"
	if usableHistory != nil {
		forecastRateBasis = "retention_history"
	}
	quotaUsedPercent := 0.0
	if limit > 0 {
		quotaUsedPercent = rounded((maxFloat(0, input.Credits.Used)/limit)*100, 2)
	}
	projectedQuotaUsedPercent := 0.0
	if limit > 0 {
		projectedQuotaUsedPercent = rounded((projectedPeriodCredits/limit)*100, 2)
	}
	var historicalAverage *float64
	forecastHistoryDays := 0.0
	if usableHistory != nil {
		historicalAverage = floatPtr(rounded(usableHistory.AverageDailyCredits, 2))
		forecastHistoryDays = rounded(usableHistory.DayCount, 1)
	}
	dailyCreditsToLastPeriod := 0.0
	if remainingPeriodDays > 0 {
		dailyCreditsToLastPeriod = rounded(balance/remainingPeriodDays, 2)
	}
	var estimatedDaysUntilExhaustion *float64
	if showExhaustion && estimatedDays != nil {
		estimatedDaysUntilExhaustion = floatPtr(rounded(*estimatedDays, 1))
	}

	return &AiUsagePacing{
		Status:                          status,
		ForecastBasis:                   forecastBasis,
		ForecastRateBasis:               forecastRateBasis,
		Confidence:                      confidence,
		ConfidenceReasons:               confidenceReasons,
		RecentAverageDailyCredits:       recentAverage,
		RecentHistoryDays:               recentHistoryDays,
		QuotaUsedPercent:                quotaUsedPercent,
		AverageDailyCredits:             rounded(forecastDaily, 2),
		CurrentCycleAverageDailyCredits: rounded(currentCycleAverage, 2),
		HistoricalAverageDailyCredits:   historicalAverage,
		ForecastHistoryDays:             forecastHistoryDays,
		ProjectedPeriodCredits:          platform.RoundJS(projectedPeriodCredits),
		ProjectedQuotaUsedPercent:       projectedQuotaUsedPercent,
		ProjectedOverageCredits:         projectedOverageCredits,
		RemainingPeriodDays:             rounded(remainingPeriodDays, 2),
		DailyCreditsToLastPeriod:        dailyCreditsToLastPeriod,
		ExpectedToExhaustWithinPeriod:   expectedToExhaust,
		EstimatedDaysUntilExhaustion:    estimatedDaysUntilExhaustion,
		EstimatedExhaustionAt:           estimatedExhaustionAt,
	}
}
