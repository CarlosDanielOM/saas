package activity

import (
	"context"
	"errors"
	"sort"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/mongo"
)

func dayRowByWeekday(t *testing.T, report map[string]any, weekday int) map[string]any {
	t.Helper()
	rows, ok := report["weekdays"].([]any)
	if !ok {
		t.Fatalf("weekdays type %T", report["weekdays"])
	}
	for _, raw := range rows {
		row := raw.(map[string]any)
		if mapIntValue(row, "weekday") == int64(weekday) {
			return row
		}
	}
	t.Fatalf("weekday %d not found", weekday)
	return nil
}

func TestInsightIntervalsAndFollowAssignment(t *testing.T) {
	start := time.Date(2026, 10, 18, 23, 0, 0, 0, time.UTC)
	ended := start.Add(2 * time.Hour)
	session := InsightSession{ID: "overnight", StartedAt: start, EndedAt: &ended, Status: "offline", Follows: 8}
	snapshots := make([]InsightSnapshot, 0)
	for m := 0; m < 120; m += 5 {
		game := "Game A"
		viewers := 20.0
		if m >= 60 {
			game = "Game B"
			viewers = 40
		}
		snapshots = append(snapshots, InsightSnapshot{
			SessionID:  "overnight",
			CapturedAt: start.Add(time.Duration(m) * time.Minute),
			Viewers:    viewers,
			GameName:   game,
		})
	}
	intervals := InsightIntervals([]InsightSession{session}, snapshots)
	if len(intervals) != 24 {
		t.Fatalf("intervals = %d, want 24", len(intervals))
	}
	AssignInsightFollow(intervals, start.Add(time.Hour-time.Millisecond))
	AssignInsightFollow(intervals, start.Add(time.Hour))
	AssignInsightFollow(intervals, ended)
	var follows int64
	for _, interval := range intervals {
		follows += interval.Follows
	}
	if follows != 2 {
		t.Fatalf("assigned follows = %d, want 2", follows)
	}

	gap := InsightIntervals([]InsightSession{session}, []InsightSnapshot{
		{SessionID: "overnight", CapturedAt: start.Add(5 * time.Minute), Viewers: 20, GameName: "Game A"},
		{SessionID: "overnight", CapturedAt: start.Add(90 * time.Minute), Viewers: 20, GameName: "Game A"},
		{SessionID: "overnight", CapturedAt: start.Add(115 * time.Minute), Viewers: 20, GameName: "Game A"},
	})
	if len(gap) != 1 || gap[0].To-gap[0].From != 5*60_000 {
		t.Fatalf("gap intervals = %+v", gap)
	}
	nullGame := InsightIntervals([]InsightSession{session}, []InsightSnapshot{
		{SessionID: "overnight", CapturedAt: start, Viewers: 20, GameName: ""},
		{SessionID: "overnight", CapturedAt: start.Add(5 * time.Minute), Viewers: 20, GameName: ""},
	})
	if len(nullGame) != 1 || nullGame[0].Game != "" {
		t.Fatalf("null game intervals = %+v", nullGame)
	}

	overlap := InsightIntervals([]InsightSession{
		session,
		{ID: "overlap", StartedAt: start, EndedAt: &ended, Status: "offline"},
	}, []InsightSnapshot{
		{SessionID: "overnight", CapturedAt: start, Viewers: 20},
		{SessionID: "overlap", CapturedAt: start, Viewers: 20},
		{SessionID: "overnight", CapturedAt: start.Add(5 * time.Minute), Viewers: 20},
		{SessionID: "overlap", CapturedAt: start.Add(5 * time.Minute), Viewers: 20},
	})
	AssignInsightFollow(overlap, start.Add(time.Second))
	var overlapFollows int64
	for _, interval := range overlap {
		overlapFollows += interval.Follows
	}
	if overlapFollows != 0 {
		t.Fatalf("overlapping coverage credited %d follows", overlapFollows)
	}

	trimmed := InsightIntervals([]InsightSession{session}, []InsightSnapshot{
		{SessionID: "overnight", CapturedAt: start, Viewers: 20, GameName: "  " + string(make([]rune, 0)) + "game😀" + repeatRune('ñ', 200) + "  "},
		{SessionID: "overnight", CapturedAt: start.Add(5 * time.Minute)},
	})
	if len(trimmed) != 1 || len([]rune(trimmed[0].Game)) != 128 {
		t.Fatalf("trimmed game runes = %d", len([]rune(trimmed[0].Game)))
	}
}

func repeatRune(r rune, count int) string {
	out := make([]rune, count)
	for i := range out {
		out[i] = r
	}
	return string(out)
}

func TestCalculateInsightsReport(t *testing.T) {
	fixed := time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)
	start := time.Date(2026, 10, 18, 23, 0, 0, 0, time.UTC)
	ended := start.Add(2 * time.Hour)
	session := InsightSession{ID: "overnight", StartedAt: start, EndedAt: &ended, Status: "offline", Follows: 8}
	snapshots := make([]InsightSnapshot, 0)
	for m := 0; m < 120; m += 5 {
		game := "Game A"
		viewers := 20.0
		if m >= 60 {
			game = "Game B"
			viewers = 40
		}
		snapshots = append(snapshots, InsightSnapshot{
			SessionID:  "overnight",
			CapturedAt: start.Add(time.Duration(m) * time.Minute),
			Viewers:    viewers,
			GameName:   game,
		})
	}
	intervals := InsightIntervals([]InsightSession{session}, snapshots)
	AssignInsightFollow(intervals, start.Add(time.Hour-time.Millisecond))
	AssignInsightFollow(intervals, start.Add(time.Hour))
	report := CalculateInsights([]InsightSession{session}, intervals, nil, 30, true, fixed, false)
	if mapIntValue(report, "streams") != 1 || mapBoolValue(report, "excludeRaids") != true || report["timeZone"] != "UTC" {
		t.Fatalf("report basics = %+v", report)
	}
	day := dayRowByWeekday(t, report, int(start.Weekday()))
	if mapIntValue(day, "streams") != 1 || mapFloatValue(day, "hours") != 2 || mapFloatValue(day, "follows") != 8 {
		t.Fatalf("weekday = %+v", day)
	}
	if mapFloatValue(day, "followsPerStream") != 8 || mapFloatValue(day, "followsPerHour") != 4 || mapFloatValue(day, "averageViewers") != 30 || mapFloatValue(day, "coverage") != 1 {
		t.Fatalf("weekday ratios = %+v", day)
	}
	if mapBoolValue(day, "eligible") {
		t.Fatal("one stream must not be eligible")
	}
	games := report["games"].([]any)
	if len(games) != 2 {
		t.Fatalf("games = %+v", games)
	}
	first := games[0].(map[string]any)
	second := games[1].(map[string]any)
	if first["game"] != "Game B" || mapFloatValue(first, "viewerHours") != 40 || mapIntValue(first, "follows") != 1 {
		t.Fatalf("game B = %+v", first)
	}
	if second["game"] != "Game A" || mapFloatValue(second, "viewerHours") != 20 || mapIntValue(second, "follows") != 1 {
		t.Fatalf("game A = %+v", second)
	}
	if report["bestDay"] != nil || report["bestGrowthGame"] != nil {
		t.Fatalf("best = %#v %#v", report["bestDay"], report["bestGrowthGame"])
	}
	excluded := CalculateInsights([]InsightSession{session}, intervals, []time.Time{start}, 30, true, fixed, false)
	if mapIntValue(excluded, "streams") != 0 || mapIntValue(excluded, "excludedStreams") != 1 {
		t.Fatalf("raid exclude = %+v", excluded)
	}
	included := CalculateInsights([]InsightSession{session}, intervals, []time.Time{ended}, 30, true, fixed, false)
	if mapIntValue(included, "streams") != 1 {
		t.Fatal("raid at ended_at must not exclude the session")
	}
	limited := CalculateInsights([]InsightSession{session}, intervals, nil, 30, false, fixed, true)
	limitedGames := limited["games"].([]any)
	if limitedGames[0].(map[string]any)["follows"] != nil || limitedGames[0].(map[string]any)["followsPerHour"] != nil {
		t.Fatal("truncated report must suppress game follows")
	}
	if mapBoolValue(dayRowByWeekday(t, limited, int(start.Weekday())), "eligible") {
		t.Fatal("truncated report must suppress eligibility")
	}
}

func TestCalculateInsightsComparisonAndBoundaries(t *testing.T) {
	fixed := time.Date(2026, 10, 29, 0, 0, 0, 0, time.UTC)
	sessions := make([]InsightSession, 0, 6)
	intervals := make([]InsightInterval, 0, 6)
	for i := 0; i < 6; i++ {
		start := time.Date(2026, 10, 6+(i%2)+7*(i/2), 0, 0, 0, 0, time.UTC)
		ended := start.Add(time.Hour)
		id := string(rune('s' + i))
		follows := 2.0
		game := "A"
		if i%2 == 1 {
			follows = 4
			game = "B"
		}
		sessions = append(sessions, InsightSession{ID: id, StartedAt: start, EndedAt: &ended, Status: "offline", Follows: follows})
		intervals = append(intervals, InsightInterval{From: start.UnixMilli(), To: ended.UnixMilli(), Session: id, Game: game, Viewers: 10, Follows: int64(follows)})
	}
	comparison := CalculateInsights(sessions, intervals, nil, 30, false, fixed, false)
	if mapIntValue(comparison, "bestDay") != 3 || comparison["bestGrowthGame"] != "B" {
		t.Fatalf("comparison best = %#v %#v", comparison["bestDay"], comparison["bestGrowthGame"])
	}

	edge7 := DashboardRangeStart(7, fixed)
	edge30 := DashboardRangeStart(30, fixed)
	edges := make([]InsightSession, 0, 4)
	for i, at := range []time.Time{edge7, edge7.Add(-time.Millisecond), edge30, edge30.Add(-time.Millisecond)} {
		ended := at.Add(time.Hour)
		edges = append(edges, InsightSession{ID: string(rune('e' + i)), StartedAt: at, EndedAt: &ended, Status: "offline", Follows: 1})
	}
	if got := mapIntValue(CalculateInsights(edges, nil, nil, 7, false, fixed, false), "streams"); got != 1 {
		t.Fatalf("7-day edge streams = %d", got)
	}
	if got := mapIntValue(CalculateInsights(edges, nil, nil, 30, false, fixed, false), "streams"); got != 3 {
		t.Fatalf("30-day edge streams = %d", got)
	}
}

type fakeInsightsStore struct {
	claim                *InsightsState
	insertErr            error
	extendErr            error
	insertCalls          int
	extendCalls          int
	extendCutoff         time.Time
	extendExpires        time.Time
	sessions             []InsightSession
	snapshots            []InsightSnapshot
	raids                []time.Time
	followTimes          []time.Time
	forcedFollowSeen     int
	forEachFollowLimit   int
	sessionsPassedToSnap int
	publishOK            bool
	publishErr           error
	publishedPayload     map[string]any
	publishedUpdatedAt   time.Time
	publishedNext        time.Time
	publishedOwnedAfter  time.Time
	failCalls            int
	failOwnedAfter       time.Time
	failNext             time.Time
	releaseCalls         int
	ready                bool
	readyCalls           int
}

func (f *fakeInsightsStore) InsertInsightsQueue(ctx context.Context, channelID string, now, expiresAt time.Time) error {
	f.insertCalls++
	return f.insertErr
}
func (f *fakeInsightsStore) ExtendInsightsQueueExpiry(ctx context.Context, channelID string, cutoff, expiresAt time.Time) error {
	f.extendCalls++
	f.extendCutoff = cutoff
	f.extendExpires = expiresAt
	return f.extendErr
}
func (f *fakeInsightsStore) ClaimInsights(ctx context.Context, owner string, now, leaseUntil time.Time) (*InsightsState, error) {
	return f.claim, nil
}
func (f *fakeInsightsStore) PublishInsights(ctx context.Context, channelID, owner string, ownedAfter time.Time, payload map[string]any, updatedAt, nextRefreshAt time.Time) (bool, error) {
	f.publishedPayload = payload
	f.publishedUpdatedAt = updatedAt
	f.publishedNext = nextRefreshAt
	f.publishedOwnedAfter = ownedAfter
	return f.publishOK, f.publishErr
}
func (f *fakeInsightsStore) FailInsights(ctx context.Context, channelID, owner string, ownedAfter, nextRefreshAt time.Time) error {
	f.failCalls++
	f.failOwnedAfter = ownedAfter
	f.failNext = nextRefreshAt
	return nil
}
func (f *fakeInsightsStore) ReleaseInsights(ctx context.Context, channelID, owner string, epoch time.Time) error {
	f.releaseCalls++
	return nil
}
func (f *fakeInsightsStore) InsightsReadyExists(ctx context.Context, now time.Time) (bool, error) {
	f.readyCalls++
	return f.ready, nil
}
func (f *fakeInsightsStore) InsightsSessions(ctx context.Context, channelID string, from, to time.Time) ([]InsightSession, error) {
	return f.sessions, nil
}
func (f *fakeInsightsStore) InsightsSnapshots(ctx context.Context, channelID string, sessions []InsightSession, from, to time.Time) ([]InsightSnapshot, error) {
	f.sessionsPassedToSnap = len(sessions)
	return f.snapshots, nil
}
func (f *fakeInsightsStore) InsightsRaids(ctx context.Context, channelID string, from, to time.Time) ([]time.Time, error) {
	return f.raids, nil
}
func (f *fakeInsightsStore) ForEachInsightFollow(ctx context.Context, channelID string, from, to time.Time, limit int, fn func(time.Time) error) (int, error) {
	f.forEachFollowLimit = limit
	if f.forcedFollowSeen > 0 {
		return f.forcedFollowSeen, nil
	}
	seen := 0
	for _, at := range f.followTimes {
		seen++
		if seen > limit {
			break
		}
		if err := fn(at); err != nil {
			return seen, err
		}
	}
	return seen, nil
}

func TestQueueDashboardInsights(t *testing.T) {
	now := time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)
	store := &fakeInsightsStore{}
	if err := QueueDashboardInsights(context.Background(), store, "c1", now); err != nil {
		t.Fatal(err)
	}
	if store.insertCalls != 1 || store.extendCalls != 1 {
		t.Fatalf("calls = %d/%d", store.insertCalls, store.extendCalls)
	}
	if !store.extendCutoff.Equal(now.Add(24*time.Hour-5*time.Minute)) || !store.extendExpires.Equal(now.Add(24*time.Hour)) {
		t.Fatalf("cutoff/expiry = %v %v", store.extendCutoff, store.extendExpires)
	}
	dup := &fakeInsightsStore{insertErr: &mongo.WriteException{WriteErrors: mongo.WriteErrors{{Code: 11000}}}}
	if err := QueueDashboardInsights(context.Background(), dup, "c1", now); err != nil {
		t.Fatalf("duplicate queue = %v", err)
	}
	if dup.extendCalls != 1 {
		t.Fatal("duplicate insert must still extend expiry")
	}
	broken := &fakeInsightsStore{insertErr: errors.New("boom")}
	if err := QueueDashboardInsights(context.Background(), broken, "c1", now); err == nil {
		t.Fatal("other insert error must propagate")
	}
	if broken.extendCalls != 0 {
		t.Fatal("other insert error must not extend")
	}
}

func TestRefreshDashboardInsightsOnceBoundsAndPublishes(t *testing.T) {
	now := time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)
	clock := newManualClock(now)
	start := now.Add(-3 * time.Hour)
	ended := start.Add(2 * time.Hour)
	base := InsightSession{ID: "s0", StartedAt: start, EndedAt: &ended, Status: "offline", Follows: 12}
	sessions := make([]InsightSession, 0, 501)
	sessions = append(sessions, base)
	for i := 1; i < 501; i++ {
		sessions = append(sessions, InsightSession{ID: "s" + string(rune('a'+i%26)) + string(rune('0'+i/26)), StartedAt: start, EndedAt: &ended, Status: "offline", Follows: 0})
	}
	store := &fakeInsightsStore{
		claim:       &InsightsState{ChannelID: "c1"},
		sessions:    sessions,
		snapshots:   []InsightSnapshot{{SessionID: "s0", CapturedAt: start, Viewers: 10, GameName: "Game A"}, {SessionID: "s0", CapturedAt: start.Add(5 * time.Minute), Viewers: 30, GameName: "Game A"}},
		raids:       []time.Time{start},
		followTimes: []time.Time{start.Add(time.Minute)},
		publishOK:   true,
	}
	ok, err := RefreshDashboardInsightsOnce(context.Background(), store, clock, func() string { return "owner" })
	if err != nil || !ok {
		t.Fatalf("refresh = %v %v", ok, err)
	}
	if store.sessionsPassedToSnap != 500 {
		t.Fatalf("snapshot sessions = %d, want 500", store.sessionsPassedToSnap)
	}
	if store.forEachFollowLimit != 100000 {
		t.Fatalf("follow limit = %d", store.forEachFollowLimit)
	}
	keys := make([]string, 0, len(store.publishedPayload))
	for key := range store.publishedPayload {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	wantKeys := []string{"30:exclude", "30:include", "7:exclude", "7:include"}
	if len(keys) != len(wantKeys) {
		t.Fatalf("payload keys = %v", keys)
	}
	for i := range wantKeys {
		if keys[i] != wantKeys[i] {
			t.Fatalf("payload keys = %v", keys)
		}
	}
	if !store.publishedUpdatedAt.Equal(now) || !store.publishedNext.Equal(now.Add(InsightsRefreshDelay)) {
		t.Fatalf("publish times = %v %v", store.publishedUpdatedAt, store.publishedNext)
	}
	if !store.publishedOwnedAfter.Equal(now) {
		t.Fatalf("ownedAfter = %v", store.publishedOwnedAfter)
	}
	first := store.publishedPayload["30:include"].(map[string]any)
	if mapBoolValue(first, "limited") != true {
		t.Fatal("501 sessions must mark report limited")
	}
	if store.failCalls != 0 || store.releaseCalls != 1 {
		t.Fatalf("fail/release = %d/%d", store.failCalls, store.releaseCalls)
	}

	noClaim := &fakeInsightsStore{}
	if ok, err := RefreshDashboardInsightsOnce(context.Background(), noClaim, clock, nil); err != nil || ok {
		t.Fatalf("no claim = %v %v", ok, err)
	}
	if noClaim.releaseCalls != 0 {
		t.Fatal("no claim must not release")
	}

	limitedFollows := &fakeInsightsStore{
		claim:            &InsightsState{ChannelID: "c1"},
		sessions:         []InsightSession{base},
		snapshots:        store.snapshots,
		forcedFollowSeen: 100001,
		publishOK:        true,
	}
	if ok, err := RefreshDashboardInsightsOnce(context.Background(), limitedFollows, clock, nil); err != nil || !ok {
		t.Fatalf("follow limit refresh = %v %v", ok, err)
	}
	if mapBoolValue(limitedFollows.publishedPayload["7:include"].(map[string]any), "limited") != true {
		t.Fatal("follow cap must mark report limited")
	}

	failed := &fakeInsightsStore{claim: &InsightsState{ChannelID: "c1"}, publishOK: false}
	if ok, err := RefreshDashboardInsightsOnce(context.Background(), failed, clock, func() string { return "owner" }); !errors.Is(err, ErrDashboardInsightsLeaseLost) || ok {
		t.Fatalf("publish failure = %v %v", ok, err)
	}
	if failed.failCalls != 1 || failed.releaseCalls != 1 || !failed.failNext.Equal(now.Add(InsightsFailureDelay)) {
		t.Fatalf("failure accounting = %d/%d %v", failed.failCalls, failed.releaseCalls, failed.failNext)
	}
}
