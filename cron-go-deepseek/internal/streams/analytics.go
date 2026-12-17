package streams

import (
	"context"
	"math"
	"sort"
	"time"
)

// GetLiveSessionMetrics mirrors getLiveSessionMetrics. Any storage error is
// logged and resolves to nil, matching the TS helper.
func (s *Service) GetLiveSessionMetrics(ctx context.Context, channelID string, currentViewers *float64) *LiveSessionMetrics {
	store := s.store()
	if store == nil {
		return nil
	}
	fail := func(err error) *LiveSessionMetrics {
		s.logAnalyticsError(ctx, "getLiveSessionMetrics", map[string]any{
			"channelID": channelID, "error": err.Error(), "timestamp": isoMillis(s.now()),
		})
		return nil
	}
	liveSession, err := store.FindLiveSession(ctx, channelID)
	if err != nil {
		return fail(err)
	}
	if liveSession == nil || liveSession.Status != "live" || liveSession.EndedAt != nil {
		return nil
	}
	latest, err := store.FindLatestSnapshotViewers(ctx, channelID, liveSession.ID)
	if err != nil {
		return fail(err)
	}
	now := s.now()
	durationMinutes := jsRound(float64(now.Sub(liveSession.StartedAt).Milliseconds()) / 60000)
	var viewers float64
	if currentViewers != nil {
		viewers = *currentViewers
	} else if latest != nil && numberOrZero(*latest) != 0 {
		viewers = *latest
	} else {
		viewers = 0
	}
	if math.IsNaN(viewers) {
		viewers = 0
	}
	if viewers < 0 {
		viewers = 0
	}
	startedAt := isoMillis(liveSession.StartedAt)
	return &LiveSessionMetrics{
		IsLive:          true,
		StartedAt:       &startedAt,
		DurationMinutes: durationMinutes,
		AverageViewers:  numberOrZero(liveSession.AverageViewers),
		PeakViewers:     numberOrZero(liveSession.PeakViewers),
		CurrentViewers:  viewers,
		Follows:         numberOrZero(liveSession.Follows),
		Subs:            numberOrZero(liveSession.Subs),
		Bits:            numberOrZero(liveSession.Bits),
		Donations:       numberOrZero(liveSession.Donations),
		Messages:        numberOrZero(liveSession.Messages),
		Commands:        numberOrZero(liveSession.Commands),
	}
}

// GetDashboardAnalytics mirrors getDashboardAnalytics.
func (s *Service) GetDashboardAnalytics(ctx context.Context, channelID string, days int) (DashboardAnalyticsResult, error) {
	if days < 1 {
		days = 1
	}
	store := s.store()
	if store == nil {
		return DashboardAnalyticsResult{}, nil
	}
	now := s.now()
	sinceDate := now.UTC().AddDate(0, 0, -(days - 1))
	since := time.Date(sinceDate.Year(), sinceDate.Month(), sinceDate.Day(), 0, 0, 0, 0, time.UTC)

	sessions, err := store.FindCompletedSessions(ctx, channelID, since)
	if err != nil {
		return DashboardAnalyticsResult{}, err
	}
	streamHistory := make([]DashboardStreamHistoryPoint, 0, len(sessions)+1)
	for _, session := range sessions {
		endedAt := now
		if session.EndedAt != nil {
			endedAt = *session.EndedAt
		}
		durationMinutes := session.DurationMinutes
		if !(durationMinutes > 0) {
			durationMinutes = getDurationMinutes(session.StartedAt, endedAt)
		}
		streamHistory = append(streamHistory, DashboardStreamHistoryPoint{
			Date:      isoMillis(session.StartedAt),
			Viewers:   jsRound(numberOrZero(session.AverageViewers)),
			Hours:     roundToOneDecimal(durationMinutes / 60),
			Bits:      jsRound(numberOrZero(session.Bits)),
			Donations: jsToFixed(numberOrZero(session.Donations), 2),
			Follows:   jsRound(numberOrZero(session.Follows)),
			Subs:      jsRound(numberOrZero(session.Subs)),
		})
	}

	liveSession, err := store.FindLiveSession(ctx, channelID)
	if err != nil {
		return DashboardAnalyticsResult{}, err
	}
	if liveSession != nil && liveSession.Status == "live" && liveSession.EndedAt == nil {
		durationMinutes := getDurationMinutes(liveSession.StartedAt, now)
		streamHistory = append(streamHistory, DashboardStreamHistoryPoint{
			Date:      isoMillis(now),
			Viewers:   jsRound(numberOrZero(liveSession.AverageViewers)),
			Hours:     roundToOneDecimal(durationMinutes / 60),
			Bits:      jsRound(numberOrZero(liveSession.Bits)),
			Donations: jsToFixed(numberOrZero(liveSession.Donations), 2),
			Follows:   jsRound(numberOrZero(liveSession.Follows)),
			Subs:      jsRound(numberOrZero(liveSession.Subs)),
		})
	}

	type dayTotals struct {
		viewersTotal float64
		viewersCount int
		hoursTotal   float64
	}
	trendByDay := make(map[string]*dayTotals)
	for _, point := range streamHistory {
		parsed, ok := parseDateString(point.Date)
		if !ok {
			continue
		}
		dayKey := utcDayKey(parsed)
		totals := trendByDay[dayKey]
		if totals == nil {
			totals = &dayTotals{}
			trendByDay[dayKey] = totals
		}
		totals.viewersTotal += point.Viewers
		totals.viewersCount++
		totals.hoursTotal += point.Hours
	}
	dayKeys := make([]string, 0, len(trendByDay))
	for key := range trendByDay {
		dayKeys = append(dayKeys, key)
	}
	sort.Strings(dayKeys)
	trend := make([]DashboardTrendPoint, 0, len(dayKeys))
	for _, dayKey := range dayKeys {
		totals := trendByDay[dayKey]
		viewers := 0.0
		if totals.viewersCount > 0 {
			viewers = jsRound(totals.viewersTotal / float64(totals.viewersCount))
		}
		trend = append(trend, DashboardTrendPoint{
			Date:    utcDayISO(dayKey),
			Viewers: viewers,
			Hours:   roundToOneDecimal(totals.hoursTotal),
		})
	}

	var totals struct {
		viewers   float64
		hours     float64
		bits      float64
		donations float64
		follows   float64
		subs      float64
	}
	for _, point := range streamHistory {
		totals.viewers += point.Viewers
		totals.hours += point.Hours
		totals.bits += point.Bits
		totals.donations += point.Donations
		totals.follows += point.Follows
		totals.subs += point.Subs
	}

	var activeViewers float64
	if liveSession != nil && liveSession.Status == "live" && liveSession.EndedAt == nil {
		latest, err := store.FindLatestSnapshotViewers(ctx, channelID, liveSession.ID)
		if err != nil {
			return DashboardAnalyticsResult{}, err
		}
		if latest != nil {
			activeViewers = jsRound(numberOrZero(*latest))
		}
	}
	totalStreams := len(streamHistory)
	averageViewers := 0.0
	averageHours := 0.0
	if totalStreams > 0 {
		averageViewers = jsRound(totals.viewers / float64(totalStreams))
		averageHours = roundToOneDecimal(totals.hours / float64(totalStreams))
	}
	const monthlyGoalSubs = 1000.0
	subsProgress := math.Min(100, jsRound((totals.subs/math.Max(monthlyGoalSubs, 1))*100))

	return DashboardAnalyticsResult{
		KPIs: DashboardKpis{
			ActiveViewers:         activeViewers,
			AverageViewers:        averageViewers,
			MonthlyAverageViewers: averageViewers,
			AverageHoursPerStream: averageHours,
			TotalBits:             jsRound(totals.bits),
			TotalStreams:          totalStreams,
			TotalDonations:        jsToFixed(totals.donations, 2),
			ActiveFollows:         jsRound(totals.follows),
			ActiveSubs:            jsRound(totals.subs),
			MonthlyGoalSubs:       monthlyGoalSubs,
			SubsProgressPct:       subsProgress,
		},
		Trend:         trend,
		StreamHistory: streamHistory,
	}, nil
}
