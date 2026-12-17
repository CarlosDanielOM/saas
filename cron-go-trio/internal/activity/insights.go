package activity

import (
	"context"
	"errors"
	"math"
	"sort"
	"strings"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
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
	bySession := map[string]InsightSession{}
	for _, s := range sessions {
		bySession[s.ID.Hex()] = s
	}
	order := []string{}
	grouped := map[string][]InsightSnapshot{}
	for _, row := range snapshots {
		id := row.SessionID.Hex()
		session, ok := bySession[id]
		if !ok || session.EndedAt == nil || row.CapturedAt.Before(session.StartedAt) || !row.CapturedAt.Before(*session.EndedAt) {
			continue
		}
		if _, seen := grouped[id]; !seen {
			order = append(order, id)
		}
		grouped[id] = append(grouped[id], row)
	}
	result := []Interval{}
	for _, id := range order {
		rows := grouped[id]
		sort.SliceStable(rows, func(i, j int) bool { return rows[i].CapturedAt.Before(rows[j].CapturedAt) })
		for i := range rows {
			from := rows[i].CapturedAt.UnixMilli()
			to := bySession[id].EndedAt.UnixMilli()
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
	sort.SliceStable(result, func(i, j int) bool {
		if result[i].From != result[j].From {
			return result[i].From < result[j].From
		}
		return result[i].To < result[j].To
	})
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
	if at < row.To && !(row.PriorEnd != 0 && row.PriorEnd > at) {
		row.Follows++
	}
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
	completed := []InsightSession{}
	for _, s := range sessions {
		if s.Status == "offline" && s.EndedAt != nil && !s.StartedAt.Before(from) && !s.EndedAt.After(now) && s.EndedAt.After(s.StartedAt) {
			completed = append(completed, s)
		}
	}
	excluded := map[string]bool{}
	for _, s := range completed {
		for _, at := range raids {
			if !at.Before(s.StartedAt) && at.Before(*s.EndedAt) {
				excluded[s.ID.Hex()] = true
				break
			}
		}
	}
	selected := []InsightSession{}
	ids := map[string]InsightSession{}
	for _, s := range completed {
		if !excludeRaids || !excluded[s.ID.Hex()] {
			selected = append(selected, s)
			ids[s.ID.Hex()] = s
		}
	}
	type weekdayRow struct {
		weekday, streams                          int
		hours, follows, sampledHours, viewerHours float64
	}
	weekdays := make([]*weekdayRow, 7)
	for i := range weekdays {
		weekdays[i] = &weekdayRow{weekday: (i + 1) % 7}
	}
	dayOf := func(t time.Time) *weekdayRow { return weekdays[(int(t.UTC().Weekday())+6)%7] }
	for _, s := range selected {
		d := dayOf(s.StartedAt)
		d.streams++
		d.hours += float64(s.EndedAt.UnixMilli()-s.StartedAt.UnixMilli()) / hourMs
		d.follows += scalar(s.Follows)
	}
	type gameRow struct {
		game                               string
		sessions                           map[string]bool
		sampledHours, viewerHours, follows float64
	}
	gameOrder := []string{}
	games := map[string]*gameRow{}
	for _, row := range intervals {
		session, ok := ids[row.Session]
		if !ok {
			continue
		}
		hours := float64(row.To-row.From) / hourMs
		d := dayOf(session.StartedAt)
		d.sampledHours += hours
		d.viewerHours += row.Viewers * hours
		if row.Game == "" {
			continue
		}
		g := games[row.Game]
		if g == nil {
			g = &gameRow{game: row.Game, sessions: map[string]bool{}}
			games[row.Game] = g
			gameOrder = append(gameOrder, row.Game)
		}
		g.sessions[row.Session] = true
		g.sampledHours += hours
		g.viewerHours += row.Viewers * hours
		g.follows += row.Follows
	}
	type dayOut struct {
		weekday                   int
		follows, followsPerStream float64
		eligible                  bool
		doc                       bson.D
	}
	dayRows := make([]dayOut, 0, 7)
	for _, r := range weekdays {
		eligible := !truncated && r.streams >= 3 && r.hours >= 2 && r.sampledHours/r.hours >= .8
		perStream := 0.0
		if r.streams > 0 {
			perStream = rounded(r.follows / float64(r.streams))
		}
		dayRows = append(dayRows, dayOut{weekday: r.weekday, follows: r.follows, followsPerStream: perStream, eligible: eligible, doc: bson.D{
			{Key: "weekday", Value: Num(float64(r.weekday))}, {Key: "streams", Value: Num(float64(r.streams))}, {Key: "hours", Value: Num(rounded(r.hours))},
			{Key: "follows", Value: Num(r.follows)},
			{Key: "followsPerStream", Value: nullable(r.streams > 0, perStream)},
			{Key: "followsPerHour", Value: nullable(r.hours != 0, rounded(r.follows/r.hours))},
			{Key: "averageViewers", Value: nullable(r.sampledHours != 0, rounded(r.viewerHours/r.sampledHours))},
			{Key: "coverage", Value: nullable(r.hours != 0, rounded(math.Min(1, r.sampledHours/r.hours)))},
			{Key: "eligible", Value: eligible}}})
	}
	type gameOut struct {
		game                 string
		viewerHours, follows float64
		followsPerHour       float64
		eligible             bool
		doc                  bson.D
	}
	gameRows := make([]gameOut, 0, len(gameOrder))
	for _, name := range gameOrder {
		g := games[name]
		eligible := !truncated && len(g.sessions) >= 3 && g.sampledHours >= 2
		perHour := rounded(g.follows / g.sampledHours)
		var follows, followsPerHour any = Num(g.follows), Num(perHour)
		if truncated {
			follows, followsPerHour = nil, nil
		}
		gameRows = append(gameRows, gameOut{game: g.game, viewerHours: rounded(g.viewerHours), follows: g.follows, followsPerHour: perHour, eligible: eligible, doc: bson.D{
			{Key: "game", Value: g.game}, {Key: "streams", Value: Num(float64(len(g.sessions)))}, {Key: "hours", Value: Num(rounded(g.sampledHours))},
			{Key: "viewerHours", Value: Num(rounded(g.viewerHours))}, {Key: "averageViewers", Value: Num(rounded(g.viewerHours / g.sampledHours))},
			{Key: "follows", Value: follows}, {Key: "followsPerHour", Value: followsPerHour}, {Key: "eligible", Value: eligible}}})
	}
	var bestDay any
	eligibleDays := []dayOut{}
	for _, d := range dayRows {
		if d.eligible {
			eligibleDays = append(eligibleDays, d)
		}
	}
	if len(eligibleDays) >= 2 {
		candidates := []dayOut{}
		for _, d := range eligibleDays {
			if d.follows > 0 {
				candidates = append(candidates, d)
			}
		}
		sort.SliceStable(candidates, func(i, j int) bool {
			if candidates[i].followsPerStream != candidates[j].followsPerStream {
				return candidates[i].followsPerStream > candidates[j].followsPerStream
			}
			return candidates[i].weekday < candidates[j].weekday
		})
		if len(candidates) > 0 {
			bestDay = Num(float64(candidates[0].weekday))
		}
	}
	var bestGame any
	eligibleGames := []gameOut{}
	for _, g := range gameRows {
		if g.eligible {
			eligibleGames = append(eligibleGames, g)
		}
	}
	if len(eligibleGames) >= 2 {
		candidates := []gameOut{}
		for _, g := range eligibleGames {
			if g.follows > 0 {
				candidates = append(candidates, g)
			}
		}
		sort.SliceStable(candidates, func(i, j int) bool {
			if candidates[i].followsPerHour != candidates[j].followsPerHour {
				return candidates[i].followsPerHour > candidates[j].followsPerHour
			}
			return LocaleCompare(candidates[i].game, candidates[j].game) < 0
		})
		if len(candidates) > 0 {
			bestGame = candidates[0].game
		}
	}
	sort.SliceStable(gameRows, func(i, j int) bool {
		if gameRows[i].viewerHours != gameRows[j].viewerHours {
			return gameRows[i].viewerHours > gameRows[j].viewerHours
		}
		return LocaleCompare(gameRows[i].game, gameRows[j].game) < 0
	})
	weekdayDocs, gameDocs := bson.A{}, bson.A{}
	sampled, hours := 0.0, 0.0
	for i, d := range dayRows {
		weekdayDocs = append(weekdayDocs, d.doc)
		sampled += weekdays[i].sampledHours
		hours += weekdays[i].hours
	}
	for i, g := range gameRows {
		if i < 5 {
			gameDocs = append(gameDocs, g.doc)
		}
	}
	excludedStreams := 0
	if excludeRaids {
		excludedStreams = len(excluded)
	}
	return bson.D{{Key: "days", Value: Num(float64(days))}, {Key: "from", Value: from}, {Key: "to", Value: now}, {Key: "timeZone", Value: "UTC"},
		{Key: "excludeRaids", Value: excludeRaids}, {Key: "streams", Value: Num(float64(len(selected)))},
		{Key: "excludedStreams", Value: Num(float64(excludedStreams))}, {Key: "weekdays", Value: weekdayDocs}, {Key: "games", Value: gameDocs},
		{Key: "gameCount", Value: Num(float64(len(gameRows)))}, {Key: "bestDay", Value: bestDay}, {Key: "bestGrowthGame", Value: bestGame},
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
	return Exists(ctx, db.Collection(CollInsights), bson.D{{Key: "nextRefreshAt", Value: bson.D{{Key: "$lte", Value: now}}},
		{Key: "leaseUntil", Value: bson.D{{Key: "$lte", Value: now}}}, {Key: "expiresAt", Value: bson.D{{Key: "$gt", Value: now}}}}, time.Second)
}

// RefreshDashboardInsightsOnce recomputes the most overdue channel report.
func RefreshDashboardInsightsOnce(ctx context.Context, env *core.Env) (bool, error) {
	db, err := DB(ctx, env, "dashboard-activity")
	if err != nil {
		return false, err
	}
	now, owner := Millis(env.Clock.Now()), doc.NewUUID()
	insights := db.Collection(CollInsights)
	var state struct {
		ID string `bson:"_id"`
	}
	err = insights.FindOneAndUpdate(ctx, bson.D{{Key: "nextRefreshAt", Value: bson.D{{Key: "$lte", Value: now}}},
		{Key: "leaseUntil", Value: bson.D{{Key: "$lte", Value: now}}}, {Key: "expiresAt", Value: bson.D{{Key: "$gt", Value: now}}}},
		bson.D{{Key: "$set", Value: bson.D{{Key: "owner", Value: owner}, {Key: "leaseUntil", Value: now.Add(projectionLease)}}}},
		options.FindOneAndUpdate().SetReturnDocument(options.After).SetSort(bson.D{{Key: "nextRefreshAt", Value: 1}})).Decode(&state)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	owned := func() bson.D {
		return bson.D{{Key: "_id", Value: state.ID}, {Key: "owner", Value: owner}, {Key: "leaseUntil", Value: bson.D{{Key: "$gt", Value: Millis(env.Clock.Now())}}}}
	}
	defer release(ctx, insights, bson.D{{Key: "_id", Value: state.ID}, {Key: "owner", Value: owner}},
		bson.D{{Key: "$set", Value: bson.D{{Key: "leaseUntil", Value: epoch}}}})
	if err := refreshInsights(ctx, env, db, state.ID, now, owned); err != nil {
		release(ctx, insights, owned(), bson.D{{Key: "$set", Value: bson.D{{Key: "error", Value: true},
			{Key: "nextRefreshAt", Value: Millis(env.Clock.Now()).Add(30 * time.Second)}}}})
		return false, err
	}
	return true, nil
}

func findAll[T any](ctx context.Context, c *mongo.Collection, filter bson.D, opts *options.FindOptionsBuilder, maxTime time.Duration, out *[]T) error {
	ctx, cancel := withMax(ctx, maxTime)
	defer cancel()
	cursor, err := c.Find(ctx, filter, opts)
	if err != nil {
		return err
	}
	return cursor.All(ctx, out)
}

func refreshInsights(ctx context.Context, env *core.Env, db *mongo.Database, channelID string, now time.Time, owned func() bson.D) error {
	from := RangeStart(30, now)
	var sessions []InsightSession
	if err := findAll(ctx, db.Collection(CollSessions), bson.D{{Key: "channelID", Value: channelID},
		{Key: "started_at", Value: bson.D{{Key: "$gte", Value: from}, {Key: "$lte", Value: now}}}, {Key: "status", Value: "offline"},
		{Key: "ended_at", Value: bson.D{{Key: "$lte", Value: now}, {Key: "$ne", Value: nil}}}},
		options.Find().SetSort(bson.D{{Key: "started_at", Value: -1}}).SetLimit(limitSessions+1).SetProjection(bson.D{{Key: "_id", Value: 1},
			{Key: "started_at", Value: 1}, {Key: "ended_at", Value: 1}, {Key: "status", Value: 1}, {Key: "follows", Value: 1}}), 3*time.Second, &sessions); err != nil {
		return err
	}
	selected := sessions[:min(len(sessions), limitSessions)]
	sessionIDs := bson.A{}
	for _, s := range selected {
		sessionIDs = append(sessionIDs, s.ID)
	}
	var snapshots []InsightSnapshot
	var raids []struct {
		OccurredAt time.Time `bson:"occurredAt"`
	}
	snapErr, raidErr := make(chan error, 1), make(chan error, 1)
	go func() {
		snapErr <- findAll(ctx, db.Collection(CollSnapshots), bson.D{{Key: "channelID", Value: channelID},
			{Key: "session_id", Value: bson.D{{Key: "$in", Value: sessionIDs}}}, {Key: "captured_at", Value: bson.D{{Key: "$gte", Value: from}, {Key: "$lte", Value: now}}}},
			options.Find().SetSort(bson.D{{Key: "captured_at", Value: 1}}).SetLimit(limitSnapshots+1).SetProjection(bson.D{{Key: "session_id", Value: 1},
				{Key: "captured_at", Value: 1}, {Key: "viewers", Value: 1}, {Key: "game_name", Value: 1}}), 3*time.Second, &snapshots)
	}()
	go func() {
		raidErr <- findAll(ctx, db.Collection(CollDomainEvents), bson.D{{Key: "channelID", Value: channelID}, {Key: "source", Value: "twitch-eventsub"},
			{Key: "type", Value: "channel.raid.received"}, {Key: "occurredAt", Value: bson.D{{Key: "$gte", Value: from}, {Key: "$lte", Value: now}}},
			{Key: "expiresAt", Value: bson.D{{Key: "$gt", Value: now}}}},
			options.Find().SetSort(bson.D{{Key: "occurredAt", Value: 1}}).SetLimit(limitRaids+1).SetProjection(bson.D{{Key: "occurredAt", Value: 1}}), 3*time.Second, &raids)
	}()
	if err := errors.Join(<-snapErr, <-raidErr); err != nil {
		return err
	}
	intervals := InsightIntervals(selected, snapshots[:min(len(snapshots), limitSnapshots)])
	follows := 0
	// Stream only timestamps in bounded batches, never chat text, payloads or identities.
	if len(intervals) > 0 {
		c, cancel := withMax(ctx, 10*time.Second)
		cursor, err := db.Collection(CollDomainEvents).Find(c, bson.D{{Key: "channelID", Value: channelID}, {Key: "source", Value: "twitch-eventsub"},
			{Key: "type", Value: "channel.follow.received"}, {Key: "occurredAt", Value: bson.D{{Key: "$gte", Value: from}, {Key: "$lte", Value: now}}},
			{Key: "expiresAt", Value: bson.D{{Key: "$gt", Value: now}}}},
			options.Find().SetSort(bson.D{{Key: "occurredAt", Value: 1}}).SetLimit(limitFollows+1).SetBatchSize(500).
				SetProjection(bson.D{{Key: "occurredAt", Value: 1}, {Key: "_id", Value: 0}}))
		if err != nil {
			cancel()
			return err
		}
		for cursor.Next(c) {
			follows++
			if follows > limitFollows {
				break
			}
			var row struct {
				OccurredAt time.Time `bson:"occurredAt"`
			}
			if err := cursor.Decode(&row); err != nil {
				_ = cursor.Close(context.WithoutCancel(ctx))
				cancel()
				return err
			}
			AssignInsightFollow(intervals, row.OccurredAt)
		}
		err = cursor.Err()
		_ = cursor.Close(context.WithoutCancel(ctx))
		cancel()
		if err != nil {
			return err
		}
	}
	truncated := len(sessions) > limitSessions || len(snapshots) > limitSnapshots || len(raids) > limitRaids || follows > limitFollows
	raidTimes := make([]time.Time, 0, min(len(raids), limitRaids))
	for i, r := range raids {
		if i < limitRaids {
			raidTimes = append(raidTimes, r.OccurredAt)
		}
	}
	payload := bson.D{}
	for _, days := range []int{7, 30} {
		for _, exclude := range []bool{false, true} {
			key := "7"
			if days == 30 {
				key = "30"
			}
			if exclude {
				key += ":exclude"
			} else {
				key += ":include"
			}
			payload = append(payload, bson.E{Key: key, Value: CalculateInsights(selected, intervals, raidTimes, days, exclude, now, truncated)})
		}
	}
	published, err := db.Collection(CollInsights).UpdateOne(ctx, owned(), bson.D{{Key: "$set", Value: bson.D{{Key: "payload", Value: payload},
		{Key: "updatedAt", Value: now}, {Key: "error", Value: false}, {Key: "nextRefreshAt", Value: Millis(env.Clock.Now()).Add(5 * time.Minute)}}}})
	if err != nil {
		return err
	}
	if published.MatchedCount == 0 {
		return errInsightsLease
	}
	return nil
}
