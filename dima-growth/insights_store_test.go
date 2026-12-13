package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"
)

func (b *evb) insightUse(platform string, channel byte, scope, module string, creator byte, d time.Duration, extra string) string {
	return strings.TrimSuffix(b.module(platform, channel, scope, module, creator, d), "}") + extra + "}"
}

func insightsSnapshot(t *testing.T, s *pgStore, ctx context.Context, days int, now time.Time) *insightsReport {
	t.Helper()
	out, err := s.insights(ctx, days, now)
	if err != nil {
		t.Fatal(err)
	}
	assertInsightsShape(t, out)
	return out
}

func assertKeys(t *testing.T, name string, v any, want ...string) {
	t.Helper()
	m, ok := v.(map[string]any)
	if !ok || len(m) != len(want) {
		t.Errorf("%s: want keys %v, got %v", name, want, v)
		return
	}
	for _, k := range want {
		if _, ok := m[k]; !ok {
			t.Errorf("%s: missing key %s", name, k)
		}
	}
}

var insightRateKeys = []string{"eligible", "converted", "rate"}
var insightRetentionKeys = []string{"key", "creators", "d1", "d7", "d14", "d30", "d60", "d90"}

// The JSON must match the contract exactly: no refs or IDs, every field
// present, arrays never null, rates null only without a denominator.
func assertInsightsShape(t *testing.T, out *insightsReport) {
	t.Helper()
	raw, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	if regexp.MustCompile(`[0-9a-f]{32}`).Match(raw) {
		t.Errorf("report contains an ID or ref: %s", raw)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	assertKeys(t, "report", doc, "window", "signups", "stages", "weeks", "first_modules", "plans", "breadth",
		"activity", "journeys", "features", "coverage", "modules")
	assertKeys(t, "window", doc["window"], "from", "to", "days")
	assertKeys(t, "activity", doc["activity"], "weekly", "monthly", "inactive", "reactivated", "streaks")
	activity := doc["activity"].(map[string]any)
	assertKeys(t, "weekly", activity["weekly"], insightRateKeys...)
	assertKeys(t, "monthly", activity["monthly"], insightRateKeys...)
	for name, keys := range map[string][]string{
		"stages":        {"stage", "base", "completed", "median_seconds", "p90_seconds", "h1", "h24", "d7"},
		"weeks":         insightRetentionKeys,
		"first_modules": insightRetentionKeys,
		"plans":         insightRetentionKeys,
		"breadth":       insightRetentionKeys,
		"journeys":      {"first", "second", "creators"},
		"features":      {"module", "first", "second", "configured", "never_used", "used", "abandoned", "paid"},
		"coverage":      {"source", "last_at", "events", "previous_events"},
		"modules":       {"module", "last_use_at", "last_save_at", "uses", "saves"},
	} {
		items, ok := doc[name].([]any)
		if !ok {
			t.Errorf("%s is not an array: %v", name, doc[name])
			continue
		}
		for _, item := range items {
			assertKeys(t, name, item, keys...)
		}
	}
	if streaks, ok := activity["streaks"].([]any); !ok {
		t.Error("streaks is not an array")
	} else {
		for _, item := range streaks {
			assertKeys(t, "streaks", item, "weeks", "creators")
		}
	}
	if !strings.HasSuffix(string(raw), "}") || strings.Contains(string(raw), `"stages":null`) {
		t.Fatalf("invalid report: %s", raw)
	}
	if len(out.Stages) != len(insightStageNames) {
		t.Fatalf("stages: %+v", out.Stages)
	}
	rates := []insightRate{out.Activity.Weekly, out.Activity.Monthly}
	for i, s := range out.Stages {
		if s.Stage != insightStageNames[i] || s.Completed > s.Base || (s.Completed == 0) != (s.MedianSeconds == nil) ||
			(s.MedianSeconds == nil) != (s.P90Seconds == nil) {
			t.Errorf("stage %d: %+v", i, s)
		}
		rates = append(rates, s.H1, s.H24, s.D7)
	}
	for _, group := range [][]insightRetention{out.Weeks, out.FirstModules, out.Plans, out.Breadth} {
		for _, g := range group {
			for _, r := range []insightRate{g.D1, g.D7, g.D14, g.D30, g.D60, g.D90} {
				if r.Eligible > g.Creators {
					t.Errorf("segment %s: eligible exceeds creators", g.Key)
				}
				rates = append(rates, r)
			}
		}
	}
	for _, f := range out.Features {
		rates = append(rates, f.Abandoned, f.Paid)
		if f.NeverUsed > f.Configured || f.Abandoned.Eligible > f.Used || f.Paid.Eligible > f.Used {
			t.Errorf("feature %+v", f)
		}
	}
	for _, r := range rates {
		if r.Converted > r.Eligible || r.Converted < 0 || (r.Eligible == 0) != (r.Rate == nil) ||
			(r.Rate != nil && math.Abs(*r.Rate-float64(r.Converted)/float64(r.Eligible)) > 1e-12) {
			t.Errorf("inconsistent rate %+v", r)
		}
	}
	if len(out.Coverage) != len(insightSources) {
		t.Fatalf("coverage: %+v", out.Coverage)
	}
	for i, c := range out.Coverage {
		if c.Source != insightSources[i] || (c.LastAt != nil && c.LastAt.Location() != time.UTC) {
			t.Errorf("coverage %d: %+v", i, c)
		}
	}
	if len(out.Modules) != len(modules) || !sort.SliceIsSorted(out.Modules, func(i, j int) bool { return out.Modules[i].Module < out.Modules[j].Module }) {
		t.Fatalf("modules: %+v", out.Modules)
	}
	for _, m := range out.Modules {
		if !modules[m.Module] || (m.LastUseAt != nil && m.LastUseAt.Location() != time.UTC) ||
			(m.LastSaveAt != nil && m.LastSaveAt.Location() != time.UTC) {
			t.Errorf("module %+v", m)
		}
	}
}

func checkInsightRate(t *testing.T, name string, r insightRate, eligible, converted int64) {
	t.Helper()
	if r.Eligible != eligible || r.Converted != converted {
		t.Errorf("%s: got %d/%d, want %d/%d", name, r.Converted, r.Eligible, converted, eligible)
	}
}

func checkInsightSeconds(t *testing.T, name string, got *float64, want float64) {
	t.Helper()
	if got == nil || math.Abs(*got-want) > 1e-6 {
		t.Errorf("%s: got %v, want %v", name, got, want)
	}
}

func checkStage(t *testing.T, s insightStage, base, completed int64, median, p90 float64, h1, h24, d7 [2]int64) {
	t.Helper()
	if s.Base != base || s.Completed != completed {
		t.Errorf("%s: base %d completed %d, want %d %d", s.Stage, s.Base, s.Completed, base, completed)
	}
	if completed > 0 {
		checkInsightSeconds(t, s.Stage+" median", s.MedianSeconds, median)
		checkInsightSeconds(t, s.Stage+" p90", s.P90Seconds, p90)
	}
	checkInsightRate(t, s.Stage+" h1", s.H1, h1[0], h1[1])
	checkInsightRate(t, s.Stage+" h24", s.H24, h24[0], h24[1])
	checkInsightRate(t, s.Stage+" d7", s.D7, d7[0], d7[1])
}

// Segment rows in order; d30 to d90 must be empty for these short windows.
func checkSegments(t *testing.T, name string, got []insightRetention, want ...insightRetention) {
	t.Helper()
	if len(got) != len(want) {
		t.Errorf("%s: got %+v", name, got)
		return
	}
	for i, w := range want {
		g := got[i]
		if g.Key != w.Key || g.Creators != w.Creators {
			t.Errorf("%s[%d]: got %s/%d, want %s/%d", name, i, g.Key, g.Creators, w.Key, w.Creators)
		}
		label := name + " " + w.Key
		checkInsightRate(t, label+" d1", g.D1, w.D1.Eligible, w.D1.Converted)
		checkInsightRate(t, label+" d7", g.D7, w.D7.Eligible, w.D7.Converted)
		checkInsightRate(t, label+" d14", g.D14, w.D14.Eligible, w.D14.Converted)
		checkInsightRate(t, label+" d30", g.D30, w.D30.Eligible, w.D30.Converted)
		checkInsightRate(t, label+" d60", g.D60, w.D60.Eligible, w.D60.Converted)
		checkInsightRate(t, label+" d90", g.D90, w.D90.Eligible, w.D90.Converted)
	}
}

func segment(key string, creators int64, d1, d7, d14 [2]int64) insightRetention {
	return insightRetention{Key: key, Creators: creators, D1: insightRate{Eligible: d1[0], Converted: d1[1]},
		D7: insightRate{Eligible: d7[0], Converted: d7[1]}, D14: insightRate{Eligible: d14[0], Converted: d14[1]}}
}

func feature(module string, first, second, configured, neverUsed, used int64, abandoned, paid [2]int64) insightFeature {
	return insightFeature{Module: module, First: first, Second: second, Configured: configured, NeverUsed: neverUsed, Used: used,
		Abandoned: insightRate{Eligible: abandoned[0], Converted: abandoned[1]}, Paid: insightRate{Eligible: paid[0], Converted: paid[1]}}
}

func insightModuleNamed(out *insightsReport, name string) insightModule {
	for _, m := range out.Modules {
		if m.Module == name {
			return m
		}
	}
	return insightModule{}
}

func sameInsightTime(got *time.Time, want time.Time) bool { return got != nil && got.Equal(want) }

func TestStoreInsightsEmpty(t *testing.T) {
	s, ctx := testStore(t)
	for _, days := range []int{7, 30, 90, 365} {
		out := insightsSnapshot(t, s, ctx, days, testNow)
		if out.Signups != 0 || out.Window.Days != days || !out.Window.To.Equal(testNow) ||
			!out.Window.From.Equal(testNow.Add(-time.Duration(days)*24*time.Hour)) {
			t.Fatalf("window: %+v", out.Window)
		}
		if len(out.Weeks)+len(out.FirstModules)+len(out.Plans)+len(out.Breadth)+len(out.Journeys)+len(out.Features)+len(out.Activity.Streaks) != 0 ||
			out.Activity.Weekly != (insightRate{}) || out.Activity.Monthly != (insightRate{}) || out.Activity.Inactive != 0 || out.Activity.Reactivated != 0 {
			t.Fatalf("empty report has data: %+v", out)
		}
		for _, st := range out.Stages {
			if st.Base != 0 || st.MedianSeconds != nil || st.H1 != (insightRate{}) || st.H24 != (insightRate{}) || st.D7 != (insightRate{}) {
				t.Fatalf("empty stage: %+v", st)
			}
		}
		for _, c := range out.Coverage {
			if c.LastAt != nil || c.Events != 0 || c.PreviousEvents != 0 {
				t.Fatalf("empty coverage: %+v", c)
			}
		}
		for _, m := range out.Modules {
			if m != (insightModule{Module: m.Module}) {
				t.Fatalf("empty module: %+v", m)
			}
		}
		raw, _ := json.Marshal(out)
		for _, part := range []string{`"weeks":[]`, `"first_modules":[]`, `"plans":[]`, `"breadth":[]`, `"journeys":[]`,
			`"features":[]`, `"streaks":[]`, `"median_seconds":null`, `"rate":null`, `"last_at":null`, `"last_use_at":null`} {
			if !strings.Contains(string(raw), part) {
				t.Errorf("empty JSON lacks %s: %s", part, raw)
			}
		}
	}
}

func TestStoreInsightsCohortActivityAndPrivacy(t *testing.T) {
	s, ctx := testStore(t)
	pool := s.pool.Load()
	b := evb{now: testNow}
	const d, h, m = 24 * time.Hour, time.Hour, time.Minute
	use := b.insightUse
	events := []string{
		// Creator 1: two linked visitors, a bot and a broadcaster grant, saves
		// and uses on two accounts, and an ecosystem use that is not a use.
		b.visit('a', "direct", -20*d), b.visit('b', "search", -19*d),
		b.signup('1', 'a', -18*d), b.link('b', '1', -18*d),
		b.authorize('1', "twitch", 'd', "bot", -18*d+10*m),
		b.authorize('1', "twitch", 'c', "broadcaster", -18*d+30*m),
		b.configure('1', "twitch", 'c', "commands", -18*d+2*h),
		b.configure('1', "kick", 'e', "tts", -17*d),
		b.configure('1', "twitch", 'c', "tts", -17*d),
		b.configure('1', "twitch", 'c', "timers", -16*d),
		use("kick", 'e', "ecosystem", "alerts", '1', -18*d+h, ""),
		use("twitch", 'c', "authorized", "commands", '1', -18*d+3*h, `,"plan_at_use":"free"`),
		use("kick", 'e', "authorized", "commands", '1', -18*d+4*h, ""),
		use("twitch", 'c', "authorized", "commands", '1', -17*d-11*h, ""), // next UTC date
		use("twitch", 'c', "authorized", "tts", '1', -17*d+h, ""),
		use("twitch", 'c', "authorized", "commands", '1', -11*d+h, ""),
		// Creator 2: no visit; the only use on the saved account precedes the
		// save, later uses run on another account.
		b.signup('2', 0, -10*d),
		b.authorize('2', "kick", 'f', "broadcaster", -10*d+2*h),
		use("twitch", 'b', "authorized", "commands", '2', -10*d+30*m, ""),
		b.configure('2', "twitch", 'b', "commands", -10*d+h),
		use("kick", 'f', "authorized", "commands", '2', -9*d, ""),
		use("kick", 'f', "authorized", "commands", '2', -d, ""),
		// Creator 3: saves without ever using it.
		b.visit('c', "social", -5*d), b.signup('3', 'c', -5*d+h),
		b.configure('3', "twitch", '3', "overlays", -5*d+2*h),
		// Creator 4: first retained signup before the window.
		b.signup('4', 0, -40*d), b.signup('4', 0, -5*d),
		use("twitch", '4', "authorized", "commands", '4', -70*d, ""),
		use("twitch", '4', "authorized", "commands", '4', -4*d, ""),
		// Creator 5 opts out after delivery.
		b.visit('f', "direct", -7*d), b.signup('5', 'f', -6*d),
		b.authorize('5', "twitch", '5', "broadcaster", -6*d+h),
		use("twitch", '5', "authorized", "commands", '5', -6*d+h, ""),
		b.configure('5', "twitch", '5', "commands", -6*d+2*h),
		// Creator 6: first day not complete yet.
		b.signup('6', 0, -30*m),
		use("twitch", '6', "authorized", "commands", '6', -10*m, ""),
		use("twitch", '6', "authorized", "timers", '6', -9*m, ""),
		use("twitch", '6', "authorized", "alerts", '6', -8*m, ""),
		// Creator 7: the only use is after the report end.
		b.signup('7', 0, -2*d),
		use("twitch", '7', "authorized", "commands", '7', 2*m, ""),
		// Activity outside the cohort, including exact window boundaries.
		use("twitch", '8', "authorized", "commands", '8', -45*d, ""),
		use("twitch", '8', "authorized", "commands", '8', -40*d, ""),
		use("twitch", '9', "authorized", "commands", '9', -35*d, ""),
		use("twitch", '9', "authorized", "commands", '9', -3*d, ""),
		use("twitch", 'd', "authorized", "commands", 'd', -30*d, ""),
		use("twitch", 'd', "authorized", "commands", 'd', -60*d, ""),
		use("twitch", 'e', "authorized", "commands", 'e', -7*d, ""),
		use("kick", '0', "ecosystem", "commands", 0, -d, ""),
		b.visit('e', "direct", -3*d), b.visit('d', "direct", -40*d),
	}
	for k := 0; k < 12; k++ { // one use in each of the last 12 rolling weeks
		events = append(events, use("twitch", 'a', "authorized", "commands", 'f', -time.Duration(7*k+1)*d, ""))
	}
	if res, err := s.ingest(ctx, mustParse(t, testNow, events...)); err != nil || res.Accepted != len(events) {
		t.Fatalf("ingest: %+v %v", res, err)
	}
	storeCommercial(t, s, ctx, testNow,
		b.subscription('1', 'a', "premium", "", "monthly", -16*d, `,"amount_cents":1000`),
		b.subscription('2', 'b', "pro", "", "monthly", -20*d, `,"amount_cents":2500`))
	if _, err := setPreferences(ctx, pool, ref('5'), preferences{}); err != nil {
		t.Fatal(err)
	}

	out := insightsSnapshot(t, s, ctx, 30, testNow)
	if out.Signups != 5 {
		t.Errorf("signups %d", out.Signups)
	}
	checkStage(t, out.Stages[0], 4, 2, 88200, 155880, [2]int64{4, 0}, [2]int64{4, 1}, [2]int64{2, 1})
	checkStage(t, out.Stages[1], 5, 2, 4500, 6660, [2]int64{4, 1}, [2]int64{4, 2}, [2]int64{2, 2})
	checkStage(t, out.Stages[2], 5, 3, 3600, 6480, [2]int64{4, 0}, [2]int64{4, 3}, [2]int64{2, 2})
	checkStage(t, out.Stages[3], 5, 3, 1800, 9000, [2]int64{4, 1}, [2]int64{4, 2}, [2]int64{2, 2})
	checkStage(t, out.Stages[4], 3, 2, 60300, 79740, [2]int64{2, 0}, [2]int64{2, 2}, [2]int64{2, 2})
	checkStage(t, out.Stages[5], 3, 2, 39630, 71286, [2]int64{2, 0}, [2]int64{2, 1}, [2]int64{2, 1})

	checkSegments(t, "weeks", out.Weeks,
		segment("2026-11-23", 1, [2]int64{1, 1}, [2]int64{1, 1}, [2]int64{1, 0}),
		segment("2026-11-30", 1, [2]int64{1, 1}, [2]int64{1, 0}, [2]int64{}),
		segment("2026-12-07", 3, [2]int64{2, 0}, [2]int64{}, [2]int64{}))
	checkSegments(t, "first_modules", out.FirstModules,
		segment("commands", 2, [2]int64{2, 2}, [2]int64{2, 1}, [2]int64{1, 0}),
		segment("none", 2, [2]int64{2, 0}, [2]int64{}, [2]int64{}))
	checkSegments(t, "plans", out.Plans,
		segment("unknown", 3, [2]int64{3, 1}, [2]int64{1, 0}, [2]int64{}),
		segment("free", 1, [2]int64{1, 1}, [2]int64{1, 1}, [2]int64{1, 0}))
	checkSegments(t, "breadth", out.Breadth,
		segment("0", 2, [2]int64{2, 0}, [2]int64{}, [2]int64{}),
		segment("1", 2, [2]int64{2, 2}, [2]int64{2, 1}, [2]int64{1, 0}))

	a := out.Activity
	checkInsightRate(t, "weekly", a.Weekly, 3, 2)
	checkInsightRate(t, "monthly", a.Monthly, 4, 3)
	if a.Inactive != 1 || a.Reactivated != 1 || fmt.Sprint(a.Streaks) != "[{1 4} {2 1} {12 1}]" {
		t.Errorf("activity: %+v", a)
	}
	if fmt.Sprint(out.Journeys) != "[{commands none 1} {commands timers 1} {commands tts 1}]" {
		t.Errorf("journeys: %+v", out.Journeys)
	}
	want := []insightFeature{
		feature("alerts", 0, 0, 0, 0, 1, [2]int64{}, [2]int64{}),
		feature("commands", 3, 0, 2, 1, 3, [2]int64{2, 0}, [2]int64{1, 1}),
		feature("overlays", 0, 0, 1, 1, 0, [2]int64{}, [2]int64{}),
		feature("timers", 0, 1, 1, 1, 1, [2]int64{}, [2]int64{}),
		feature("tts", 0, 1, 1, 0, 1, [2]int64{1, 1}, [2]int64{1, 1}),
	}
	if len(out.Features) != len(want) {
		t.Fatalf("features: %+v", out.Features)
	}
	for i, w := range want {
		g := out.Features[i]
		if g.Module != w.Module || g.First != w.First || g.Second != w.Second || g.Configured != w.Configured ||
			g.NeverUsed != w.NeverUsed || g.Used != w.Used {
			t.Errorf("feature %d: %+v, want %+v", i, g, w)
		}
		checkInsightRate(t, w.Module+" abandoned", g.Abandoned, w.Abandoned.Eligible, w.Abandoned.Converted)
		checkInsightRate(t, w.Module+" paid", g.Paid, w.Paid.Eligible, w.Paid.Converted)
	}
	// Totals include ecosystem and unattributed uses, never future or
	// opted-out rows. Saves count events.
	commands := insightModuleNamed(out, "commands")
	if commands.Uses != 18 || commands.Saves != 2 || !sameInsightTime(commands.LastUseAt, testNow.Add(-10*m)) ||
		!sameInsightTime(commands.LastSaveAt, testNow.Add(-10*d+h)) {
		t.Errorf("commands module: %+v", commands)
	}

	// Re-enabling analytics restores retained history.
	if _, err := setPreferences(ctx, pool, ref('5'), preferences{Version: 1, Analytics: true}); err != nil {
		t.Fatal(err)
	}
	back := insightsSnapshot(t, s, ctx, 30, testNow)
	if back.Signups != 6 || back.Stages[0].Base != 5 || back.Stages[0].Completed != 3 || insightModuleNamed(back, "commands").Saves != 3 {
		t.Errorf("opt back in: %d %+v", back.Signups, back.Stages[0])
	}

	// An earlier report end ignores everything after it, including later
	// signups of creators whose first retained signup was in that window.
	past := insightsSnapshot(t, s, ctx, 30, testNow.Add(-12*d))
	if past.Signups != 2 || past.Stages[0].Base != 3 || past.Stages[0].Completed != 1 ||
		past.Stages[3].Completed != 1 || past.Stages[4].Completed != 1 || past.Stages[5].Completed != 1 {
		t.Errorf("past report: %d %+v", past.Signups, past.Stages)
	}

	// Erasure removes the creator, their linked visits and their payments.
	if err := s.erase(ctx, ref('1')); err != nil {
		t.Fatal(err)
	}
	gone := insightsSnapshot(t, s, ctx, 30, testNow)
	if gone.Signups != 5 || gone.Stages[0].Base != 3 || gone.Stages[0].Completed != 2 ||
		fmt.Sprint(gone.Journeys) != "[{commands none 2} {commands timers 1}]" {
		t.Errorf("after erasure: %d %+v %+v", gone.Signups, gone.Stages[0], gone.Journeys)
	}
	checkInsightRate(t, "weekly after erasure", gone.Activity.Weekly, 2, 2)
	for _, f := range gone.Features {
		if f.Module == "tts" || f.Paid.Eligible != 0 {
			t.Errorf("erased feature data: %+v", f)
		}
	}
}

func TestStoreInsightsBoundaries(t *testing.T) {
	s, ctx := testStore(t)
	monday := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC) // ISO week and UTC date boundary
	now := monday.Add(3 * 24 * time.Hour)
	b := evb{now: now}
	rel := func(at time.Time) time.Duration { return at.Sub(now) }
	const us, h = time.Microsecond, time.Hour
	events := mustParse(t, now,
		// Simultaneous signup and first uses: zero elapsed time, names break
		// the tie and the plan comes from the first use.
		b.signup('1', 0, rel(monday.Add(-us))),
		b.insightUse("twitch", '1', "authorized", "tts", '1', rel(monday.Add(-us)), ""),
		b.insightUse("twitch", '1', "authorized", "ai", '1', rel(monday.Add(-us)), `,"plan_at_use":"pro"`),
		b.insightUse("twitch", '1', "authorized", "tts", '1', rel(monday), ""), // next UTC date, 1 µs later
		b.authorize('1', "twitch", '1', "broadcaster", rel(monday.Add(-h))),    // before signup
		b.signup('2', 0, rel(monday)),
		b.authorize('2', "twitch", '2', "broadcaster", rel(monday.Add(h))), // exactly one hour is not within it
		b.insightUse("twitch", '2', "authorized", "commands", '2', rel(monday.Add(h-us)), ""),
		b.insightUse("twitch", '2', "authorized", "commands", '2', rel(monday.Add(48*h-us)), ""), // last instant of D1
	)
	if _, err := s.ingest(ctx, events); err != nil {
		t.Fatal(err)
	}
	out := insightsSnapshot(t, s, ctx, 7, now)
	checkStage(t, out.Stages[1], 2, 1, 3600, 3600, [2]int64{2, 0}, [2]int64{2, 1}, [2]int64{})
	checkStage(t, out.Stages[3], 2, 2, 1799.9999995, 3239.9999991, [2]int64{2, 2}, [2]int64{2, 2}, [2]int64{})
	checkStage(t, out.Stages[4], 2, 2, 84600.0000005, 152280.0000001, [2]int64{2, 1}, [2]int64{2, 1}, [2]int64{})
	checkStage(t, out.Stages[5], 2, 1, 0, 0, [2]int64{2, 1}, [2]int64{2, 1}, [2]int64{})
	checkSegments(t, "weeks", out.Weeks,
		segment("2026-11-30", 1, [2]int64{1, 0}, [2]int64{}, [2]int64{}),
		segment("2026-12-07", 1, [2]int64{1, 1}, [2]int64{}, [2]int64{}))
	checkSegments(t, "first_modules", out.FirstModules,
		segment("ai", 1, [2]int64{1, 0}, [2]int64{}, [2]int64{}),
		segment("commands", 1, [2]int64{1, 1}, [2]int64{}, [2]int64{}))
	checkSegments(t, "plans", out.Plans,
		segment("pro", 1, [2]int64{1, 0}, [2]int64{}, [2]int64{}),
		segment("unknown", 1, [2]int64{1, 1}, [2]int64{}, [2]int64{}))
	checkSegments(t, "breadth", out.Breadth,
		segment("1", 1, [2]int64{1, 1}, [2]int64{}, [2]int64{}),
		segment("2", 1, [2]int64{1, 0}, [2]int64{}, [2]int64{}))
	if fmt.Sprint(out.Journeys) != "[{ai tts 1} {commands none 1}]" || fmt.Sprint(out.Activity.Streaks) != "[{1 2}]" ||
		out.Activity.Weekly.Rate != nil {
		t.Errorf("journeys %+v activity %+v", out.Journeys, out.Activity)
	}
}

func TestStoreInsightsCoverageAndModules(t *testing.T) {
	s, ctx := testStore(t)
	pool := s.pool.Load()
	b := evb{now: testNow}
	const d = 24 * time.Hour
	product := func(creator byte) string {
		return fmt.Sprintf(`{"event_id":%q,"occurred_at":%q,"type":"product_action","creator_ref":%q,"product_action":"command_saved"}`,
			b.id(), b.at(-d), ref(creator))
	}
	runtime := []string{
		b.visit('a', "direct", -d), b.visit('b', "search", -10*d), b.signup('1', 0, -2*d), b.link('c', '1', -20*d),
		b.insightUse("twitch", 'c', "authorized", "commands", '1', -d, `,"count":3`),
		b.insightUse("kick", 'd', "ecosystem", "commands", 0, -2*d, ""),
		b.insightUse("twitch", 'c', "authorized", "tts", '1', -9*d, ""),
		b.insightUse("twitch", 'c', "authorized", "alerts", '1', -400*d, ""),
		fmt.Sprintf(`{"event_id":%q,"type":"stream_ended","occurred_at":%q,"platform":"twitch","channel_ref":%q,"stream_ref":%q,"creator_ref":%q,"scope":"authorized","stream_seconds":60}`,
			b.id(), b.at(-d), ref('c'), ref('5'), ref('1')),
		b.metric("timers", "active", 5, '1', -d),
		b.start('a', -d), b.authorize('1', "twitch", 'c', "broadcaster", -8*d),
		b.configure('1', "twitch", 'c', "commands", -3*d), b.configure('1', "twitch", 'c', "commands", -12*d),
		b.insightUse("twitch", 'e', "authorized", "timers", '2', -d, ""),
		b.configure('2', "twitch", 'e', "pets", -d),
	}
	if _, err := s.ingest(ctx, mustParse(t, testNow, runtime...)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ingest(ctx, mustParse(t, testNow, product('1'), product('2'))); err != nil {
		t.Fatal(err)
	}
	storeCommercial(t, s, ctx, testNow,
		b.commercial('1', "pack_paid", "free", -2*d, `,"amount_cents":500`),
		b.commercial('1', "usage", "free", -8*d, `,"feature":"tts","credits":10`),
		b.commercial('2', "pack_paid", "free", -d, `,"amount_cents":500`))
	if _, err := setPreferences(ctx, pool, ref('2'), preferences{}); err != nil {
		t.Fatal(err)
	}
	before := time.Now().Add(time.Minute)
	out := insightsSnapshot(t, s, ctx, 7, testNow)
	for i, want := range [][2]int64{{2, 1}, {2, 2}, {4, 1}, {1, 0}, {1, 1}} {
		c := out.Coverage[i]
		if c.Events != want[0] || c.PreviousEvents != want[1] || c.LastAt == nil || c.LastAt.After(before) {
			t.Errorf("coverage %s: %+v, want %v", c.Source, c, want)
		}
	}
	for _, w := range []struct {
		name        string
		uses, saves int64
		use, save   time.Duration // 1 means never
	}{
		{"commands", 4, 1, -d, -3 * d}, {"tts", 0, 0, -9 * d, 1}, {"alerts", 0, 0, -400 * d, 1},
		{"timers", 0, 0, 1, 1}, {"pets", 0, 0, 1, 1}, {"ai", 0, 0, 1, 1},
	} {
		got := insightModuleNamed(out, w.name)
		if got.Uses != w.uses || got.Saves != w.saves ||
			(w.use == 1) != (got.LastUseAt == nil) || (w.use != 1 && !sameInsightTime(got.LastUseAt, testNow.Add(w.use))) ||
			(w.save == 1) != (got.LastSaveAt == nil) || (w.save != 1 && !sameInsightTime(got.LastSaveAt, testNow.Add(w.save))) {
			t.Errorf("module %s: %+v", w.name, got)
		}
	}
	// A feed can have no activity in either comparison window and still
	// report the last receipt from retained history.
	idle := insightsSnapshot(t, s, ctx, 7, testNow.Add(30*d))
	for _, c := range idle.Coverage {
		if c.LastAt == nil || c.Events != 0 || c.PreviousEvents != 0 {
			t.Errorf("idle coverage %+v", c)
		}
	}
	// Coverage reads only retained rows that occurred by the report end.
	early := insightsSnapshot(t, s, ctx, 7, testNow.Add(-500*d))
	for _, c := range early.Coverage {
		if c.LastAt != nil || c.Events != 0 {
			t.Errorf("early coverage %+v", c)
		}
	}
}

// Representative volume: 1000 creators with visitors, grants, saves, ten
// days of uses, multiple accounts and payments.
func TestStoreInsightsScale(t *testing.T) {
	s, ctx := testStore(t)
	now := testNow
	pseudonym := func(domain, n int) string { return fmt.Sprintf("%064x", domain<<32|n) }
	signed := func(i int) time.Time {
		return now.Add(-time.Duration(i%28+1)*24*time.Hour - time.Duration(i%24)*time.Hour)
	}
	mods := []string{"commands", "timers", "overlays", "tts"}
	plans := []string{"free", "premium", "pro", ""}
	var events []Event
	var uses, linked int
	add := func(e Event) {
		e.ID = fmt.Sprintf("%032x", len(events)+1)
		if e.Type == "module_used" {
			e.Count = 1
			uses++
		}
		e.fingerprint = fingerprint(&e)
		events = append(events, e)
	}
	var paid []string
	for i := 0; i < 1000; i++ {
		creator, channel, at := pseudonym(1, i), pseudonym(3, i), signed(i)
		add(Event{Type: "visit", AnonRef: pseudonym(2, 1000+i), Source: "direct", OccurredAt: at.Add(-3 * time.Hour)})
		signup := Event{Type: "signup", CreatorRef: creator, OccurredAt: at}
		if i%2 == 0 {
			add(Event{Type: "visit", AnonRef: pseudonym(2, i), Source: "search", OccurredAt: at.Add(-2 * time.Hour)})
			signup.AnonRef = pseudonym(2, i)
			linked++
		}
		add(signup)
		role := "broadcaster"
		if i%10 == 0 {
			role = "bot"
		}
		add(Event{Type: "account_authorized", CreatorRef: creator, Platform: "twitch", ChannelRef: channel, AccountRole: role, OccurredAt: at.Add(30 * time.Minute)})
		add(Event{Type: "feature_configured", CreatorRef: creator, Platform: "twitch", ChannelRef: channel, Module: mods[i%4], OccurredAt: at.Add(time.Hour)})
		for j := 0; j < 10; j++ {
			when := at.Add(2*time.Hour + time.Duration(j)*24*time.Hour)
			if when.After(now) {
				continue
			}
			e := Event{Type: "module_used", CreatorRef: creator, Platform: "twitch", ChannelRef: channel, Scope: "authorized",
				Module: mods[(i+j/3)%4], OccurredAt: when}
			if j == 0 {
				e.PlanAtUse = plans[i%4]
			}
			if i%7 == 0 && j%2 == 1 {
				e.Platform, e.ChannelRef = "kick", pseudonym(4, i)
			}
			add(e)
		}
		if when := at.Add(72 * time.Hour); i%10 == 1 && !when.After(now) {
			paid = append(paid, fmt.Sprintf(`{"event_id":"%032x","creator_ref":%q,"occurred_at":%q,"type":"subscription_paid","plan":"pro","subscription_ref":%q,"cadence":"monthly","amount_cents":1000}`,
				1_000_000+i, creator, when.Format(time.RFC3339Nano), pseudonym(5, i)))
		}
	}
	total := len(events)
	for rest := events; len(rest) > 0; {
		n := min(maxEvents, len(rest))
		if res, err := s.ingest(ctx, rest[:n]); err != nil || res.Accepted != n {
			t.Fatalf("ingest: %+v %v", res, err)
		}
		rest = rest[n:]
	}
	storeCommercial(t, s, ctx, now, paid...)
	if _, err := s.pool.Load().Exec(ctx, `ANALYZE growth_events; ANALYZE growth_enrollment_events; ANALYZE growth_identity_links;
        ANALYZE growth_preferences; ANALYZE growth_commercial_events; ANALYZE growth_module_metrics; ANALYZE growth_product_events`); err != nil {
		t.Fatal(err)
	}
	for _, days := range []int{30, 365} {
		tick := time.Now()
		out := insightsSnapshot(t, s, ctx, days, now)
		took := time.Since(tick)
		var firstDay, journeys int64
		for _, g := range out.FirstModules {
			firstDay += g.Creators
		}
		for _, j := range out.Journeys {
			journeys += j.Creators
		}
		if out.Signups != 1000 || out.Stages[0].Base != 1500 || out.Stages[0].Completed != int64(linked) ||
			out.Stages[1].Completed != 900 || out.Stages[2].Completed != 1000 || out.Stages[3].Completed != 1000 ||
			firstDay != 1000 || journeys != 1000 || len(out.Plans) != 4 || len(out.Features) != len(mods) ||
			out.Coverage[0].Events != 2500 || out.Coverage[1].Events != 2000 || out.Coverage[2].Events != int64(uses) ||
			insightModuleNamed(out, "commands").Uses == 0 {
			t.Fatalf("scale report %d days: %+v", days, out)
		}
		t.Logf("1000 creators, %d events, %d payments: %d-day insights %v", total, len(paid), days, took)
	}
}
