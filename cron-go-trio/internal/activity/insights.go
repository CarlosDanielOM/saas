package activity

import (
	"cmp"
	"context"
	"errors"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	"dimacron/internal/core"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"golang.org/x/text/collate"
	"golang.org/x/text/language"
)

const (
	limitSessions  = 500
	limitSnapshots = 20000
	limitRaids     = 10000
	limitFollows   = 100000
	hourMs         = 3600000.0
	gapMs          = 600000
)

var errInsightsLease = errors.New("Dashboard insights lease lost")

// InsightSession is the projected stream session the insights read.
type InsightSession struct {
	ID        bson.ObjectID `bson:"_id"`
	StartedAt time.Time     `bson:"started_at"`
	EndedAt   *time.Time    `bson:"ended_at"`
	Status    string        `bson:"status"`
	Follows   any           `bson:"follows"`
}

// InsightSnapshot is the projected viewer snapshot the insights read.
type InsightSnapshot struct {
	SessionID  bson.ObjectID `bson:"session_id"`
	CapturedAt time.Time     `bson:"captured_at"`
	Viewers    any           `bson:"viewers"`
	GameName   any           `bson:"game_name"`
}

// Interval is one sampled stretch between consecutive snapshots.
type Interval struct {
	From, To int64
	Session  string
	Game     string
	Viewers  float64
	Follows  float64
	PriorEnd int64
}

// JSRound is Math.round: nearest integer, halves toward +Infinity.
func JSRound(x float64) float64 {
	if math.IsNaN(x) || math.IsInf(x, 0) {
		return x
	}
	r := math.Floor(x)
	if x-r >= 0.5 {
		r++
	}
	return r
}

func rounded(v float64) float64 { return JSRound(v*100) / 100 }

func scalar(v any) float64 {
	n, ok := Float(v)
	if !ok || math.IsNaN(n) || math.IsInf(n, 0) {
		return 0
	}
	return math.Max(0, n)
}

// LocaleCompare is String#localeCompare with the ICU root collation.
func LocaleCompare(a, b string) int { return collate.New(language.Und).CompareString(a, b) }

// InsightIntervals uses the timeline's ten-minute gap boundary. Missing
// starts, long gaps and offline time are never filled.
func InsightIntervals(sessions []InsightSession, snapshots []InsightSnapshot) []Interval {
	// Group references, preserving the first valid appearance of each
	// session as the tie-breaker for otherwise identical intervals.
	type group struct {
		session *InsightSession
		rows    []*InsightSnapshot
	}
	groups := make([]group, len(sessions))
	bySession := make(map[bson.ObjectID]*group, len(sessions))
	for i := range sessions {
		groups[i].session = &sessions[i]
		bySession[sessions[i].ID] = &groups[i]
	}
	order := make([]*group, 0, len(sessions))
	for i := range snapshots {
		row := &snapshots[i]
		g := bySession[row.SessionID]
		if g == nil || g.session.EndedAt == nil || row.CapturedAt.Before(g.session.StartedAt) || !row.CapturedAt.Before(*g.session.EndedAt) {
			continue
		}
		if len(g.rows) == 0 {
			order = append(order, g)
		}
		g.rows = append(g.rows, row)
	}
	result := make([]Interval, 0, len(snapshots))
	byTime := func(a, b *InsightSnapshot) int { return a.CapturedAt.Compare(b.CapturedAt) }
	for _, g := range order {
		rows := g.rows
		if !slices.IsSortedFunc(rows, byTime) {
			slices.SortStableFunc(rows, byTime)
		}
		id, end := g.session.ID.Hex(), g.session.EndedAt.UnixMilli()
		for i := range rows {
			from := rows[i].CapturedAt.UnixMilli()
			to := end
			if i+1 < len(rows) {
				to = rows[i+1].CapturedAt.UnixMilli()
			}
			if to <= from || to-from > gapMs {
				continue
			}
			game := strings.TrimFunc(Or(rows[i].GameName, ""), jsSpace)
			result = append(result, Interval{From: from, To: to, Session: id, Game: Bounded(game, 128), Viewers: scalar(rows[i].Viewers)})
		}
	}
	byBounds := func(a, b Interval) int {
		if a.From != b.From {
			return cmp.Compare(a.From, b.From)
		}
		return cmp.Compare(a.To, b.To)
	}
	if !slices.IsSortedFunc(result, byBounds) {
		slices.SortStableFunc(result, byBounds)
	}
	var priorEnd int64
	for i := range result {
		result[i].PriorEnd = priorEnd
		priorEnd = max(priorEnd, result[i].To)
	}
	return result
}

// AssignInsightFollow credits a follow to the interval covering it. Overlapping
// coverage is ambiguous: never credit two games.
func AssignInsightFollow(intervals []Interval, occurredAt time.Time) {
	at := occurredAt.UnixMilli()
	next := sort.Search(len(intervals), func(i int) bool { return intervals[i].From > at })
	creditInsightFollow(intervals, next, at)
}

// Advance once through the sorted follow cursor. Re-seek if a legacy date
// representation puts a timestamp out of chronological order.
func creditInsightFollow(intervals []Interval, next int, at int64) int {
	if next > 0 && intervals[next-1].From > at {
		next = sort.Search(next, func(i int) bool { return intervals[i].From > at })
	}
	for next < len(intervals) && intervals[next].From <= at {
		next++
	}
	if next > 0 {
		row := &intervals[next-1]
		if at < row.To && (row.PriorEnd == 0 || row.PriorEnd <= at) {
			row.Follows++
		}
	}
	return next
}

func nullable(ok bool, v float64) any {
	if !ok {
		return nil
	}
	return Num(v)
}

// CalculateInsights builds one weekday/game report.
func CalculateInsights(sessions []InsightSession, intervals []Interval, raids []time.Time, days int, excludeRaids bool, now time.Time, truncated bool) bson.D {
	from := RangeStart(days, now)
	completed := func(s *InsightSession) bool {
		return s.Status == "offline" && s.EndedAt != nil && !s.StartedAt.Before(from) && !s.EndedAt.After(now) && s.EndedAt.After(s.StartedAt)
	}
	excluded := map[bson.ObjectID]bool{}
	if excludeRaids && len(raids) > 0 {
		if !slices.IsSortedFunc(raids, time.Time.Compare) {
			raids = slices.Clone(raids)
			slices.SortFunc(raids, time.Time.Compare)
		}
		for i := range sessions {
			s := &sessions[i]
			if !completed(s) {
				continue
			}
			at := sort.Search(len(raids), func(i int) bool { return !raids[i].Before(s.StartedAt) })
			if at < len(raids) && raids[at].Before(*s.EndedAt) {
				excluded[s.ID] = true
			}
		}
	}
	type weekdayRow struct {
		weekday, streams                          int
		hours, follows, sampledHours, viewerHours float64
	}
	var weekdays [7]weekdayRow
	for i := range weekdays {
		weekdays[i] = weekdayRow{weekday: (i + 1) % 7}
	}
	dayOf := func(t time.Time) *weekdayRow { return &weekdays[(int(t.UTC().Weekday())+6)%7] }
	selected := 0
	ids := make(map[string]*weekdayRow, len(sessions))
	for i := range sessions {
		s := &sessions[i]
		if !completed(s) || excluded[s.ID] {
			continue
		}
		selected++
		d := dayOf(s.StartedAt)
		ids[s.ID.Hex()] = d
		d.streams++
		d.hours += float64(s.EndedAt.UnixMilli()-s.StartedAt.UnixMilli()) / hourMs
		d.follows += scalar(s.Follows)
	}
	type gameRow struct {
		game                               string
		firstSession                       string
		otherSessions                      map[string]struct{}
		eligible                           bool
		perHour, roundedViewerHours        float64
		sampledHours, viewerHours, follows float64
	}
	gameOrder := []*gameRow{}
	games := map[string]*gameRow{}
	for _, row := range intervals {
		d, ok := ids[row.Session]
		if !ok {
			continue
		}
		hours := float64(row.To-row.From) / hourMs
		d.sampledHours += hours
		d.viewerHours += row.Viewers * hours
		if row.Game == "" {
			continue
		}
		g := games[row.Game]
		if g == nil {
			g = &gameRow{game: row.Game, firstSession: row.Session}
			games[row.Game] = g
			gameOrder = append(gameOrder, g)
		}
		if row.Session != g.firstSession {
			if g.otherSessions == nil {
				g.otherSessions = make(map[string]struct{})
			}
			g.otherSessions[row.Session] = struct{}{}
		}
		g.sampledHours += hours
		g.viewerHours += row.Viewers * hours
		g.follows += row.Follows
	}
	weekdayDocs := make(bson.A, 0, 7)
	sampled, hours := 0.0, 0.0
	eligibleDays := 0
	bestWeekday, bestRate := -1, 0.0
	for _, r := range weekdays {
		eligible := !truncated && r.streams >= 3 && r.hours >= 2 && r.sampledHours/r.hours >= .8
		perStream := 0.0
		if r.streams > 0 {
			perStream = rounded(r.follows / float64(r.streams))
		}
		if eligible {
			eligibleDays++
			if r.follows > 0 && (bestWeekday < 0 || perStream > bestRate || (perStream == bestRate && r.weekday < bestWeekday)) {
				bestWeekday, bestRate = r.weekday, perStream
			}
		}
		sampled += r.sampledHours
		hours += r.hours
		weekdayDocs = append(weekdayDocs, bson.D{
			{Key: "weekday", Value: Num(float64(r.weekday))}, {Key: "streams", Value: Num(float64(r.streams))}, {Key: "hours", Value: Num(rounded(r.hours))},
			{Key: "follows", Value: Num(r.follows)},
			{Key: "followsPerStream", Value: nullable(r.streams > 0, perStream)},
			{Key: "followsPerHour", Value: nullable(r.hours != 0, rounded(r.follows/r.hours))},
			{Key: "averageViewers", Value: nullable(r.sampledHours != 0, rounded(r.viewerHours/r.sampledHours))},
			{Key: "coverage", Value: nullable(r.hours != 0, rounded(math.Min(1, r.sampledHours/r.hours)))},
			{Key: "eligible", Value: eligible}})
	}
	var bestDay any
	if eligibleDays >= 2 && bestWeekday >= 0 {
		bestDay = Num(float64(bestWeekday))
	}

	// Only the five highest viewer-hour totals need BSON documents. Growth
	// considers all eligible games, even ones outside those five.
	var collator *collate.Collator
	before := func(a, b string) bool {
		if collator == nil {
			collator = collate.New(language.Und)
		}
		return collator.CompareString(a, b) < 0
	}
	ahead := func(a, b *gameRow) bool {
		if a.roundedViewerHours != b.roundedViewerHours {
			return a.roundedViewerHours > b.roundedViewerHours
		}
		return before(a.game, b.game)
	}
	eligibleCount := 0
	var growth *gameRow
	top := make([]*gameRow, 0, 5)
	for _, g := range gameOrder {
		g.roundedViewerHours = rounded(g.viewerHours)
		g.perHour = rounded(g.follows / g.sampledHours)
		g.eligible = !truncated && 1+len(g.otherSessions) >= 3 && g.sampledHours >= 2
		if g.eligible {
			eligibleCount++
			if g.follows > 0 && (growth == nil || g.perHour > growth.perHour || (g.perHour == growth.perHour && before(g.game, growth.game))) {
				growth = g
			}
		}
		i := len(top)
		for i > 0 && ahead(g, top[i-1]) {
			i--
		}
		if i < 5 {
			if len(top) < 5 {
				top = append(top, nil)
			}
			copy(top[i+1:], top[i:])
			top[i] = g
		}
	}
	var bestGame any
	if eligibleCount >= 2 && growth != nil {
		bestGame = growth.game
	}
	gameDocs := make(bson.A, 0, len(top))
	for _, g := range top {
		gameDocs = append(gameDocs, bson.D{
			{Key: "game", Value: g.game}, {Key: "streams", Value: Num(float64(1 + len(g.otherSessions)))}, {Key: "hours", Value: Num(rounded(g.sampledHours))},
			{Key: "viewerHours", Value: Num(g.roundedViewerHours)}, {Key: "averageViewers", Value: Num(rounded(g.viewerHours / g.sampledHours))},
			{Key: "follows", Value: nullable(!truncated, g.follows)}, {Key: "followsPerHour", Value: nullable(!truncated, g.perHour)}, {Key: "eligible", Value: g.eligible}})
	}
	return bson.D{{Key: "days", Value: Num(float64(days))}, {Key: "from", Value: from}, {Key: "to", Value: now}, {Key: "timeZone", Value: "UTC"},
		{Key: "excludeRaids", Value: excludeRaids}, {Key: "streams", Value: Num(float64(selected))},
		{Key: "excludedStreams", Value: Num(float64(len(excluded)))}, {Key: "weekdays", Value: weekdayDocs}, {Key: "games", Value: gameDocs},
		{Key: "gameCount", Value: Num(float64(len(gameOrder)))}, {Key: "bestDay", Value: bestDay}, {Key: "bestGrowthGame", Value: bestGame},
		{Key: "limited", Value: truncated}, {Key: "sampledHours", Value: Num(rounded(sampled))}, {Key: "hours", Value: Num(rounded(hours))},
		{Key: "minimumStreams", Value: int32(3)}, {Key: "minimumHours", Value: int32(2)}}
}

// QueueDashboardInsights asks for a refresh without repeated aggregation:
// frequent readers only extend the request's expiry.
func QueueDashboardInsights(ctx context.Context, env *core.Env, channelID string) error {
	db, err := DB(ctx, env, "dashboard-activity")
	if err != nil {
		return err
	}
	now := Millis(env.Clock.Now())
	insights := db.Collection(CollInsights)
	_, err = insights.UpdateOne(ctx, bson.D{{Key: "_id", Value: channelID}}, bson.D{{Key: "$setOnInsert", Value: bson.D{
		{Key: "nextRefreshAt", Value: now}, {Key: "leaseUntil", Value: epoch}, {Key: "expiresAt", Value: now.Add(day)}, {Key: "error", Value: false}}}},
		options.UpdateOne().SetUpsert(true))
	if err != nil && !isDuplicate(err) {
		return err
	}
	_, err = insights.UpdateOne(ctx, bson.D{{Key: "_id", Value: channelID}, {Key: "expiresAt", Value: bson.D{{Key: "$lt", Value: now.Add(day - 5*time.Minute)}}}},
		bson.D{{Key: "$set", Value: bson.D{{Key: "expiresAt", Value: now.Add(day)}}}})
	return err
}

// DashboardInsightsReady reports a due, unleased and still wanted refresh.
func DashboardInsightsReady(ctx context.Context, env *core.Env, now time.Time) (bool, error) {
	db, err := DB(ctx, env, "dashboard-activity")
	if err != nil {
		return false, err
	}
	return Exists(ctx, db.Collection(CollInsights), dueInsights(now), time.Second)
}

// RefreshDashboardInsightsOnce recomputes the most overdue channel report.
func RefreshDashboardInsightsOnce(ctx context.Context, env *core.Env) (bool, error) {
	db, err := DB(ctx, env, "dashboard-activity")
	if err != nil {
		return false, err
	}
	now := Millis(env.Clock.Now())
	ids, _, err := scanDueInsights(ctx, db, now, 1)
	if err != nil {
		return false, err
	}
	n, _, err := refreshDueInsightsBatch(ctx, env, db, now, ids, false)
	return n > 0, err
}
