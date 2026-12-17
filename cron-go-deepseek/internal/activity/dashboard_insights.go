package activity

import (
	"context"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"dimacron/internal/wire"
)

// InsightSession is one completed stream session input row.
type InsightSession struct {
	ID        string
	RawID     any
	StartedAt time.Time
	EndedAt   *time.Time
	Status    string
	Follows   float64
}

// InsightSnapshot is one viewer sample input row.
type InsightSnapshot struct {
	SessionID  string
	CapturedAt time.Time
	Viewers    float64
	GameName   string
}

// InsightInterval is one bounded sampled interval in Unix milliseconds.
type InsightInterval struct {
	From     int64
	To       int64
	Session  string
	Game     string
	Viewers  float64
	Follows  int64
	PriorEnd int64
}

// InsightsStore is the persistence contract for cached dashboard insights.
type InsightsStore interface {
	InsertInsightsQueue(ctx context.Context, channelID string, now, expiresAt time.Time) error
	ExtendInsightsQueueExpiry(ctx context.Context, channelID string, cutoff, expiresAt time.Time) error
	ClaimInsights(ctx context.Context, owner string, now, leaseUntil time.Time) (*InsightsState, error)
	PublishInsights(ctx context.Context, channelID, owner string, ownedAfter time.Time, payload map[string]any, updatedAt, nextRefreshAt time.Time) (bool, error)
	FailInsights(ctx context.Context, channelID, owner string, ownedAfter, nextRefreshAt time.Time) error
	ReleaseInsights(ctx context.Context, channelID, owner string, epoch time.Time) error
	InsightsReadyExists(ctx context.Context, now time.Time) (bool, error)
	InsightsSessions(ctx context.Context, channelID string, from, to time.Time) ([]InsightSession, error)
	InsightsSnapshots(ctx context.Context, channelID string, sessions []InsightSession, from, to time.Time) ([]InsightSnapshot, error)
	InsightsRaids(ctx context.Context, channelID string, from, to time.Time) ([]time.Time, error)
	ForEachInsightFollow(ctx context.Context, channelID string, from, to time.Time, limit int, fn func(time.Time) error) (int, error)
}

// InsightsState is the claimed dashboard_insights channel document.
type InsightsState struct {
	ChannelID string
}

// Bounded read caps shared with the Mongo store.
const (
	InsightLimitSessions  = 500
	InsightLimitSnapshots = 20000
	InsightLimitRaids     = 10000
	InsightLimitFollows   = 100000
	insightGapMs          = 600_000
)

// InsightIntervals groups retained viewer samples into contiguous intervals
// bounded by the existing ten-minute gap rule; missing starts and offline time
// are never filled.
func InsightIntervals(sessions []InsightSession, snapshots []InsightSnapshot) []InsightInterval {
	bySession := make(map[string]InsightSession, len(sessions))
	for _, row := range sessions {
		bySession[row.ID] = row
	}

	type group struct {
		id   string
		rows []InsightSnapshot
	}
	groupIndex := make(map[string]int)
	groups := make([]group, 0)
	for _, row := range snapshots {
		session, ok := bySession[row.SessionID]
		if !ok {
			continue
		}
		if session.EndedAt == nil || session.EndedAt.IsZero() {
			continue
		}
		capturedMs := row.CapturedAt.UnixMilli()
		if capturedMs < session.StartedAt.UnixMilli() || capturedMs >= session.EndedAt.UnixMilli() {
			continue
		}
		idx, exists := groupIndex[row.SessionID]
		if !exists {
			idx = len(groups)
			groupIndex[row.SessionID] = idx
			groups = append(groups, group{id: row.SessionID})
		}
		groups[idx].rows = append(groups[idx].rows, row)
	}

	result := make([]InsightInterval, 0)
	for _, item := range groups {
		rows := item.rows
		sort.SliceStable(rows, func(i, j int) bool {
			return rows[i].CapturedAt.Before(rows[j].CapturedAt)
		})
		session := bySession[item.id]
		for i := range rows {
			from := rows[i].CapturedAt.UnixMilli()
			var to int64
			if i+1 < len(rows) {
				to = rows[i+1].CapturedAt.UnixMilli()
			} else if session.EndedAt != nil {
				to = session.EndedAt.UnixMilli()
			}
			if to <= from || to-from > insightGapMs {
				continue
			}
			game := Bounded(wire.TrimSpace(rows[i].GameName), 128)
			result = append(result, InsightInterval{
				From:    from,
				To:      to,
				Session: item.id,
				Game:    game,
				Viewers: Scalar(rows[i].Viewers),
				Follows: 0,
			})
		}
	}
	sort.SliceStable(result, func(i, j int) bool {
		if result[i].From != result[j].From {
			return result[i].From < result[j].From
		}
		return result[i].To < result[j].To
	})
	var priorEnd int64
	for i := range result {
		result[i].PriorEnd = priorEnd
		if result[i].To > priorEnd {
			priorEnd = result[i].To
		}
	}
	return result
}

// AssignInsightFollow credits one follow timestamp to the single covering
// interval, never crediting overlapping session coverage twice.
func AssignInsightFollow(intervals []InsightInterval, occurredAt time.Time) {
	at := occurredAt.UnixMilli()
	low, high := 0, len(intervals)
	for low < high {
		mid := int(uint(low+high) >> 1)
		if intervals[mid].From <= at {
			low = mid + 1
		} else {
			high = mid
		}
	}
	if low == 0 {
		return
	}
	row := &intervals[low-1]
	if at < row.To && (row.PriorEnd == 0 || row.PriorEnd <= at) {
		row.Follows++
	}
}

type simpleDayStats struct {
	weekday      int
	streams      int
	hours        float64
	follows      float64
	sampledHours float64
	viewerHours  float64
}

type adminGameStats struct {
	game         string
	sessions     map[string]struct{}
	sampledHours float64
	viewerHours  float64
	follows      float64
}

type insightDayRow struct {
	weekday          int
	streams          int
	hours            float64
	follows          float64
	followsPerStream *float64
	followsPerHour   *float64
	averageViewers   *float64
	coverage         *float64
	eligible         bool
}

type insightGameRow struct {
	game           string
	streams        int
	hours          float64
	viewerHours    float64
	averageViewers float64
	follows        *float64
	followsPerHour *float64
	eligible       bool
}

func floatPointer(value float64) *float64 {
	return &value
}

func roundedPointer(value float64) *float64 {
	rounded := Rounded(value)
	return &rounded
}

func compareGameNames(a, b string) int {
	lowerA := strings.ToLower(a)
	lowerB := strings.ToLower(b)
	if lowerA != lowerB {
		return strings.Compare(lowerA, lowerB)
	}
	return strings.Compare(a, b)
}

// CalculateInsights builds one cached 7/30-day UTC report over completed
// sessions, sampled intervals, raid times and the follow flag.
func CalculateInsights(sessions []InsightSession, intervals []InsightInterval, raids []time.Time, days int, excludeRaids bool, now time.Time, truncated bool) map[string]any {
	now = now.UTC()
	from := DashboardRangeStart(days, now)

	completed := make([]InsightSession, 0, len(sessions))
	for _, row := range sessions {
		if row.Status != "offline" || row.EndedAt == nil || row.EndedAt.IsZero() {
			continue
		}
		if row.StartedAt.Before(from) || row.EndedAt.After(now) || !row.EndedAt.After(row.StartedAt) {
			continue
		}
		completed = append(completed, row)
	}

	excluded := make(map[string]struct{})
	for _, row := range completed {
		for _, raidAt := range raids {
			if !raidAt.Before(row.StartedAt) && raidAt.Before(*row.EndedAt) {
				excluded[row.ID] = struct{}{}
				break
			}
		}
	}
	selected := make([]InsightSession, 0, len(completed))
	ids := make(map[string]struct{})
	for _, row := range completed {
		if excludeRaids {
			if _, skip := excluded[row.ID]; skip {
				continue
			}
		}
		selected = append(selected, row)
		ids[row.ID] = struct{}{}
	}

	weekdays := make([]simpleDayStats, 7)
	for index := range weekdays {
		weekdays[index].weekday = (index + 1) % 7
	}
	for _, row := range selected {
		weekday := int(row.StartedAt.UTC().Weekday())
		day := &weekdays[findWeekdayIndex(weekdays, weekday)]
		day.streams++
		day.hours += float64(row.EndedAt.Sub(row.StartedAt)) / float64(time.Hour)
		day.follows += Scalar(row.Follows)
	}

	gameIndex := make(map[string]int)
	games := make([]adminGameStats, 0)
	selectedByID := make(map[string]InsightSession, len(selected))
	for _, row := range selected {
		if _, exists := selectedByID[row.ID]; !exists {
			selectedByID[row.ID] = row
		}
	}
	for _, interval := range intervals {
		if _, ok := ids[interval.Session]; !ok {
			continue
		}
		hours := float64(interval.To-interval.From) / float64(HourMs)
		session, ok := selectedByID[interval.Session]
		if !ok {
			continue
		}
		weekday := int(session.StartedAt.UTC().Weekday())
		day := &weekdays[findWeekdayIndex(weekdays, weekday)]
		day.sampledHours += hours
		day.viewerHours += interval.Viewers * hours
		if interval.Game == "" {
			continue
		}
		idx, exists := gameIndex[interval.Game]
		if !exists {
			idx = len(games)
			gameIndex[interval.Game] = idx
			games = append(games, adminGameStats{game: interval.Game, sessions: make(map[string]struct{})})
		}
		game := &games[idx]
		game.sessions[interval.Session] = struct{}{}
		game.sampledHours += hours
		game.viewerHours += interval.Viewers * hours
		game.follows += float64(interval.Follows)
	}

	dayRows := make([]insightDayRow, 0, len(weekdays))
	for _, day := range weekdays {
		row := insightDayRow{
			weekday: day.weekday,
			streams: day.streams,
			hours:   Rounded(day.hours),
			follows: day.follows,
		}
		if day.streams != 0 {
			row.followsPerStream = roundedPointer(day.follows / float64(day.streams))
		}
		if day.hours != 0 {
			row.followsPerHour = roundedPointer(day.follows / day.hours)
		}
		if day.sampledHours != 0 {
			row.averageViewers = roundedPointer(day.viewerHours / day.sampledHours)
		}
		if day.hours != 0 {
			row.coverage = roundedPointer(math.Min(1, day.sampledHours/day.hours))
		}
		row.eligible = !truncated && day.streams >= 3 && day.hours >= 2 && day.sampledHours/day.hours >= 0.8
		dayRows = append(dayRows, row)
	}

	gameRows := make([]insightGameRow, 0, len(games))
	for _, game := range games {
		row := insightGameRow{
			game:           game.game,
			streams:        len(game.sessions),
			hours:          Rounded(game.sampledHours),
			viewerHours:    Rounded(game.viewerHours),
			averageViewers: Rounded(game.viewerHours / game.sampledHours),
		}
		if !truncated {
			row.follows = floatPointer(game.follows)
			row.followsPerHour = roundedPointer(game.follows / game.sampledHours)
		}
		row.eligible = !truncated && len(game.sessions) >= 3 && game.sampledHours >= 2
		gameRows = append(gameRows, row)
	}

	eligibleDays := make([]insightDayRow, 0, len(dayRows))
	for _, row := range dayRows {
		if row.eligible {
			eligibleDays = append(eligibleDays, row)
		}
	}
	eligibleGames := make([]insightGameRow, 0, len(gameRows))
	for _, row := range gameRows {
		if row.eligible {
			eligibleGames = append(eligibleGames, row)
		}
	}

	var bestDay any
	if len(eligibleDays) >= 2 {
		candidates := make([]insightDayRow, 0, len(eligibleDays))
		for _, row := range eligibleDays {
			if row.follows > 0 {
				candidates = append(candidates, row)
			}
		}
		sort.SliceStable(candidates, func(i, j int) bool {
			left, right := *candidates[i].followsPerStream, *candidates[j].followsPerStream
			if left != right {
				return left > right
			}
			return candidates[i].weekday < candidates[j].weekday
		})
		if len(candidates) > 0 {
			bestDay = candidates[0].weekday
		}
	}

	var bestGrowthGame any
	if len(eligibleGames) >= 2 {
		candidates := make([]insightGameRow, 0, len(eligibleGames))
		for _, row := range eligibleGames {
			if row.follows != nil && *row.follows > 0 {
				candidates = append(candidates, row)
			}
		}
		sort.SliceStable(candidates, func(i, j int) bool {
			left, right := *candidates[i].followsPerHour, *candidates[j].followsPerHour
			if left != right {
				return left > right
			}
			return compareGameNames(candidates[i].game, candidates[j].game) < 0
		})
		if len(candidates) > 0 {
			bestGrowthGame = candidates[0].game
		}
	}

	sort.SliceStable(gameRows, func(i, j int) bool {
		if gameRows[i].viewerHours != gameRows[j].viewerHours {
			return gameRows[i].viewerHours > gameRows[j].viewerHours
		}
		return compareGameNames(gameRows[i].game, gameRows[j].game) < 0
	})
	gameCount := len(gameRows)
	if len(gameRows) > 5 {
		gameRows = gameRows[:5]
	}

	weekdayOutput := make([]any, 0, len(dayRows))
	for _, row := range dayRows {
		weekdayOutput = append(weekdayOutput, map[string]any{
			"weekday":          row.weekday,
			"streams":          row.streams,
			"hours":            row.hours,
			"follows":          row.follows,
			"followsPerStream": floatPointerValue(row.followsPerStream),
			"followsPerHour":   floatPointerValue(row.followsPerHour),
			"averageViewers":   floatPointerValue(row.averageViewers),
			"coverage":         floatPointerValue(row.coverage),
			"eligible":         row.eligible,
		})
	}
	gameOutput := make([]any, 0, len(gameRows))
	for _, row := range gameRows {
		gameOutput = append(gameOutput, map[string]any{
			"game":           row.game,
			"streams":        row.streams,
			"hours":          row.hours,
			"viewerHours":    row.viewerHours,
			"averageViewers": row.averageViewers,
			"follows":        floatPointerValue(row.follows),
			"followsPerHour": floatPointerValue(row.followsPerHour),
			"eligible":       row.eligible,
		})
	}

	var totalSampled, totalHours float64
	for _, day := range weekdays {
		totalSampled += day.sampledHours
		totalHours += day.hours
	}
	excludedStreams := 0
	if excludeRaids {
		excludedStreams = len(excluded)
	}
	return map[string]any{
		"days":            days,
		"from":            from,
		"to":              now,
		"timeZone":        "UTC",
		"excludeRaids":    excludeRaids,
		"streams":         len(selected),
		"excludedStreams": excludedStreams,
		"weekdays":        weekdayOutput,
		"games":           gameOutput,
		"gameCount":       gameCount,
		"bestDay":         bestDay,
		"bestGrowthGame":  bestGrowthGame,
		"limited":         truncated,
		"sampledHours":    Rounded(totalSampled),
		"hours":           Rounded(totalHours),
		"minimumStreams":  3,
		"minimumHours":    2,
	}
}

func findWeekdayIndex(weekdays []simpleDayStats, weekday int) int {
	for i := range weekdays {
		if weekdays[i].weekday == weekday {
			return i
		}
	}
	return 0
}

func floatPointerValue(value *float64) any {
	if value == nil {
		return nil
	}
	return *value
}

// QueueDashboardInsights marks a channel insights report due and keeps the
// 24-hour expiry extended while readers keep asking.
func QueueDashboardInsights(ctx context.Context, store InsightsStore, channelID string, now time.Time) error {
	now = now.UTC()
	expiresAt := now.Add(InsightsQueueTTL)
	if err := store.InsertInsightsQueue(ctx, channelID, now, expiresAt); err != nil {
		if !HasErrorCode(err, 11000) {
			return err
		}
	}
	cutoff := now.Add(InsightsQueueTTL - InsightsQueueExtendAt)
	return store.ExtendInsightsQueueExpiry(ctx, channelID, cutoff, expiresAt)
}

// RefreshDashboardInsightsOnce claims one due channel report, reads bounded
// sessions/snapshots/raids/follow timestamps and publishes four variants.
func RefreshDashboardInsightsOnce(ctx context.Context, store InsightsStore, clock Clock, newOwner func() string) (bool, error) {
	now := Now(clock).UTC()
	owner := ""
	if newOwner != nil {
		owner = newOwner()
	}
	if owner == "" {
		owner = NewUUID()
	}
	claim, err := store.ClaimInsights(ctx, owner, now, now.Add(DashboardInsightsLease))
	if err != nil {
		return false, err
	}
	if claim == nil {
		return false, nil
	}
	channelID := claim.ChannelID

	result, refreshErr := func() (bool, error) {
		from := DashboardRangeStart(30, now)
		sessionsRaw, err := store.InsightsSessions(ctx, channelID, from, now)
		if err != nil {
			return false, err
		}
		selected := sessionsRaw
		if len(selected) > InsightLimitSessions {
			selected = selected[:InsightLimitSessions]
		}
		snapshotsRaw, err := store.InsightsSnapshots(ctx, channelID, selected, from, now)
		if err != nil {
			return false, err
		}
		snapshots := snapshotsRaw
		if len(snapshots) > InsightLimitSnapshots {
			snapshots = snapshots[:InsightLimitSnapshots]
		}
		raidsRaw, err := store.InsightsRaids(ctx, channelID, from, now)
		if err != nil {
			return false, err
		}
		raids := raidsRaw
		if len(raids) > InsightLimitRaids {
			raids = raids[:InsightLimitRaids]
		}

		intervals := InsightIntervals(selected, snapshots)
		followsSeen := 0
		if len(intervals) > 0 {
			seen, err := store.ForEachInsightFollow(ctx, channelID, from, now, InsightLimitFollows, func(at time.Time) error {
				AssignInsightFollow(intervals, at)
				return nil
			})
			if err != nil {
				return false, err
			}
			followsSeen = seen
		}
		truncated := len(sessionsRaw) > InsightLimitSessions ||
			len(snapshotsRaw) > InsightLimitSnapshots ||
			len(raidsRaw) > InsightLimitRaids ||
			followsSeen > InsightLimitFollows

		payload := make(map[string]any, 4)
		for _, days := range []int{7, 30} {
			for _, exclude := range []bool{false, true} {
				suffix := "include"
				if exclude {
					suffix = "exclude"
				}
				key := strconv.Itoa(days) + ":" + suffix
				payload[key] = CalculateInsights(selected, intervals, raids, days, exclude, now, truncated)
			}
		}
		published, err := store.PublishInsights(ctx, channelID, owner, Now(clock).UTC(), payload, now, Now(clock).UTC().Add(InsightsRefreshDelay))
		if err != nil {
			return false, err
		}
		if !published {
			return false, ErrDashboardInsightsLeaseLost
		}
		return true, nil
	}()

	if refreshErr != nil {
		failNow := Now(clock).UTC()
		cleanupCtx, cancel := CleanupContext(ctx)
		_ = store.FailInsights(cleanupCtx, channelID, owner, failNow, failNow.Add(InsightsFailureDelay))
		cancel()
	}
	cleanupCtx, cancel := CleanupContext(ctx)
	_ = store.ReleaseInsights(cleanupCtx, channelID, owner, Epoch())
	cancel()
	return result, refreshErr
}

// DashboardInsightsReady reports whether any channel report is due and alive.
func DashboardInsightsReady(ctx context.Context, store InsightsStore, now time.Time) (bool, error) {
	return store.InsightsReadyExists(ctx, now.UTC())
}
