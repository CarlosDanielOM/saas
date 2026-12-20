package activity

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	wt "dimacron/internal/workertest"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestInsightsIdleProbeAndLookahead(t *testing.T) {
	r := wt.New(t)
	cmds := r.Script(t, wt.Find(CollInsights), wt.Find(CollInsights, bson.M{"_id": "b"}, bson.M{"_id": "a"}, bson.M{"_id": "c"}))
	if refreshed, err := RefreshDashboardInsightsOnce(r.Ctx, r.Env); err != nil || refreshed {
		t.Fatalf("idle refresh = %v, %v", refreshed, err)
	}
	db, err := DB(r.Ctx, r.Env, "dashboard-activity")
	if err != nil {
		t.Fatal(err)
	}
	ids, more, err := scanDueInsights(r.Ctx, db, r.Now(), 2)
	if err != nil || !more || !slices.Equal(ids, []string{"b", "a"}) {
		t.Fatalf("scan = %v, %v, %v", ids, more, err)
	}
	cmd := cmds[1]
	if cmd.Lookup("sort", "nextRefreshAt").AsInt64() != 1 || cmd.Lookup("limit").AsInt64() != 3 || cmd.Lookup("projection", "_id").AsInt64() != 1 ||
		cmd.Lookup("filter", "nextRefreshAt", "$lte").DateTime() != r.Now().UnixMilli() ||
		cmd.Lookup("filter", "leaseUntil", "$lte").DateTime() != r.Now().UnixMilli() ||
		cmd.Lookup("filter", "expiresAt", "$gt").DateTime() != r.Now().UnixMilli() {
		t.Fatalf("scan command %v", cmd)
	}
}

func TestInsightPartialClaimAndIsolatedFailure(t *testing.T) {
	r := wt.New(t)
	cmds := r.Script(t, wt.Update(CollInsights), wt.Find(CollInsights, bson.M{"_id": "second"}), wt.Update(CollInsights), wt.Update(CollInsights))
	db, err := DB(r.Ctx, r.Env, "dashboard-activity")
	if err != nil {
		t.Fatal(err)
	}
	c := db.Collection(CollInsights)
	ids := []string{"first", "second"}
	claimed, err := claimInsights(r.Ctx, c, ids, "mine", r.Now())
	if err != nil || !slices.Equal(claimed, []string{"second"}) {
		t.Fatalf("partial claim = %v, %v", claimed, err)
	}
	if cmds[0].Lookup("updates", "0", "q", "expiresAt", "$gt").DateTime() != r.Now().UnixMilli() ||
		cmds[1].Lookup("filter", "owner").StringValue() != "mine" {
		t.Fatalf("unfenced claim %v, %v", cmds[0], cmds[1])
	}
	readErr := errors.New("bad session")
	n, err := publishInsights(r.Ctx, r.Env, c, ids, "mine", r.Now().Add(-time.Second), []insightResult{{err: readErr}, {payload: bson.D{}}})
	if n != 1 || !errors.Is(err, readErr) {
		t.Fatalf("publish = %d, %v", n, err)
	}
	for i, delay := range []time.Duration{5 * time.Minute, 30 * time.Second} {
		write := cmds[2+i].Lookup("updates", "0").Document()
		if write.Lookup("q", "owner").StringValue() != "mine" || write.Lookup("q", "leaseUntil", "$gt").DateTime() != r.Now().UnixMilli() {
			t.Fatalf("unfenced write %v", write)
		}
		set := write.Lookup("u", "$set").Document()
		if set.Lookup("error").Boolean() != (i == 1) || set.Lookup("leaseUntil").DateTime() != 0 || set.Lookup("nextRefreshAt").DateTime() != r.Now().Add(delay).UnixMilli() || set.Lookup("expiresAt").Type != 0 {
			t.Fatalf("publish deadlines %v", set)
		}
	}
	if cmds[2].Lookup("updates", "0", "q", "_id").StringValue() != "second" || cmds[2].Lookup("ordered").Boolean() {
		t.Fatalf("unexpected success set %v", cmds[2])
	}
}

func TestInsightIntervalOrderGapsAndFollowBoundaries(t *testing.T) {
	start := time.Date(2030, 6, 9, 23, 55, 0, 0, time.UTC)
	at := func(minutes int) time.Time { return start.Add(time.Duration(minutes) * time.Minute) }
	end := at(24)
	a, b := bson.ObjectID{1}, bson.ObjectID{2}
	sessions := []InsightSession{{ID: a, StartedAt: start, EndedAt: &end}, {ID: b, StartedAt: start, EndedAt: &end}}
	label := strings.Repeat("配", 128)
	rows := []InsightSnapshot{
		{SessionID: b, CapturedAt: at(14), GameName: "B"},
		{SessionID: a, CapturedAt: at(14), GameName: "A"},
		{SessionID: a, CapturedAt: start, GameName: "superseded"},
		{SessionID: a, CapturedAt: start, GameName: "\ufeff " + label + "余", Viewers: int32(7)},
		{SessionID: a, CapturedAt: at(3), GameName: "gap"},
		{SessionID: b, CapturedAt: end, GameName: "outside"},
	}
	intervals := InsightIntervals(sessions, rows)
	if len(intervals) != 3 || intervals[0].Game != label || intervals[0].Viewers != 7 || intervals[1].Game != "B" || intervals[2].Game != "A" {
		t.Fatalf("intervals %#v", intervals)
	}
	next := 0
	for _, minute := range []int{0, 3, 11, 14, 20, 24, 1} {
		next = creditInsightFollow(intervals, next, at(minute).UnixMilli())
	}
	if intervals[0].Follows != 2 || intervals[1].Follows != 0 || intervals[2].Follows != 0 {
		t.Fatalf("credits %#v", intervals)
	}
}

func insightTestDoc(t *testing.T, value any) bson.Raw {
	t.Helper()
	raw, err := bson.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestInsightGameRankingAndRaidWindow(t *testing.T) {
	start := time.Date(2030, 6, 10, 1, 0, 0, 0, time.FixedZone("east", 2*3600)) // Sunday in UTC
	now := start.Add(4 * day)
	var sessions []InsightSession
	var intervals []Interval
	for i := range 3 {
		st := start.Add(time.Duration(i) * day)
		end := st.Add(6 * time.Hour)
		id := bson.ObjectID{byte(i + 1)}
		sessions = append(sessions, InsightSession{ID: id, StartedAt: st, EndedAt: &end, Status: "offline"})
		for j, game := range []string{"z", "e", "d", "c", "b", "a"} {
			from := st.Add(time.Duration(j) * time.Hour).UnixMilli()
			v, f := 10.0, 1.0
			if game == "z" {
				v, f = 1, 5
			}
			intervals = append(intervals, Interval{Session: id.Hex(), Game: game, From: from, To: from + 3600000, Viewers: v, Follows: f})
		}
	}
	raids := []time.Time{*sessions[2].EndedAt, start}
	report := func(exclude, limited bool) bson.Raw {
		return insightTestDoc(t, CalculateInsights(sessions, intervals, raids, 7, exclude, now, limited))
	}
	all := report(false, false)
	if all.Lookup("bestGrowthGame").StringValue() != "z" || all.Lookup("gameCount").AsInt64() != 6 || all.Lookup("games", "0", "game").StringValue() != "a" ||
		all.Lookup("games", "4", "game").StringValue() != "e" || all.Lookup("games", "5").Type != 0 || all.Lookup("weekdays", "6", "streams").AsInt64() != 1 {
		t.Fatalf("ranking or UTC weekday %v", all)
	}
	excluded := report(true, false)
	if excluded.Lookup("excludedStreams").AsInt64() != 1 || excluded.Lookup("streams").AsInt64() != 2 || !raids[1].Equal(start) {
		t.Fatalf("raid exclusions %v, input %v", excluded, raids)
	}
	limited := report(false, true)
	if limited.Lookup("games", "0", "follows").Type != bson.TypeNull || limited.Lookup("bestGrowthGame").Type != bson.TypeNull || limited.Lookup("games", "0", "eligible").Boolean() {
		t.Fatalf("limited ranking %v", limited)
	}
}

func TestInsightSnapshotNativeAndLegacyFields(t *testing.T) {
	at := time.UnixMilli(12345).UTC()
	for _, game := range []any{"  Étoile  ", int32(42)} {
		raw := insightTestDoc(t, bson.M{"session_id": bson.ObjectID{3}, "captured_at": at, "game_name": game, "viewers": int64(99)})
		row, err := decodeInsightSnapshot(raw)
		if err != nil || row.SessionID != (bson.ObjectID{3}) || row.CapturedAt != at || row.GameName != game || row.Viewers != int64(99) {
			t.Fatalf("decode = %#v, %v", row, err)
		}
	}
	if _, err := decodeInsightSnapshot(insightTestDoc(t, bson.M{"captured_at": "invalid"})); err == nil {
		t.Fatal("ignored invalid date")
	}
}

func TestInsightReportLabelsWithoutRaids(t *testing.T) {
	now := time.UnixMilli(1800000000000).UTC()
	payload := buildInsightReports(nil, nil, nil, now, true)
	keys := []string{"7:include", "7:exclude", "30:include", "30:exclude"}
	if len(payload) != len(keys) {
		t.Fatalf("report count %d", len(payload))
	}
	for i, key := range keys {
		report := insightTestDoc(t, payload[i].Value)
		if payload[i].Key != key || report.Lookup("excludeRaids").Boolean() != (i%2 == 1) ||
			report.Lookup("days").AsInt64() != []int64{7, 30}[i/2] || !report.Lookup("limited").Boolean() {
			t.Fatalf("report %q = %v", payload[i].Key, report)
		}
	}
}
