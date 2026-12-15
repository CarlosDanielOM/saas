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

// crtCommercial is a commercial event for a readable engRef creator.
func crtCommercial(b *evb, creator, typ string, d time.Duration, extra string) string {
	return fmt.Sprintf(`{"event_id":%q,"occurred_at":%q,"creator_ref":%q,"type":%q,"plan":"free"%s}`,
		b.id(), b.at(d), engRef(creator), typ, extra)
}

func creatorsSnapshot(t *testing.T, s *pgStore, ctx context.Context, days int) *creatorsReport {
	t.Helper()
	out, err := s.creators(ctx, days, testNow)
	if err != nil {
		t.Fatal(err)
	}
	assertCreatorsShape(t, out)
	return out
}

var crtHex64 = regexp.MustCompile(`[0-9a-f]{64}`)
var crtHex32 = regexp.MustCompile(`[0-9a-f]{32}`)

// The JSON must match the contract exactly: only creator refs, every key,
// maps and arrays never null, positive known modules, consistent states,
// one row per creator, most recently active first.
func assertCreatorsShape(t *testing.T, out *creatorsReport) {
	t.Helper()
	raw, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	refs := map[string]bool{}
	for _, c := range out.Creators {
		if refs[c.CreatorRef] || !isLowerHex(c.CreatorRef, 64) {
			t.Fatalf("duplicate or malformed creator ref %q", c.CreatorRef)
		}
		refs[c.CreatorRef] = true
	}
	for _, h := range crtHex64.FindAllString(string(raw), -1) {
		if !refs[h] {
			t.Fatalf("report exposes a ref other than a row's creator_ref: %s", raw)
		}
	}
	stripped := crtHex64.ReplaceAllString(string(raw), "")
	if crtHex32.MatchString(stripped) || strings.Contains(stripped, "channel") || strings.Contains(stripped, "stream_ref") ||
		strings.Contains(stripped, "event_id") || strings.Contains(stripped, "name") {
		t.Fatalf("report exposes an ID or identity field: %s", raw)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	assertKeys(t, "report", doc, "window", "truncated", "creators")
	assertKeys(t, "window", doc["window"], "days", "from", "to")
	list, ok := doc["creators"].([]any)
	if !ok {
		t.Fatalf("creators is not an array: %s", raw)
	}
	for _, item := range list {
		assertKeys(t, "row", item, creatorRowKeys...)
		row := item.(map[string]any)
		for _, key := range []string{"modules", "live_modules"} {
			if _, ok := row[key].(map[string]any); !ok {
				t.Fatalf("%s is not an object: %s", key, raw)
			}
		}
	}

	w := out.Window
	previous := w.From.Add(-w.To.Sub(w.From))
	if w.To.Location() != time.UTC || w.From.After(w.To) || len(out.Creators) > maxCreatorRows ||
		(out.Truncated && len(out.Creators) != maxCreatorRows) {
		t.Errorf("window or size: %+v truncated %v rows %d", w, out.Truncated, len(out.Creators))
	}
	for i, c := range out.Creators {
		var total, live int64
		for name, n := range c.Modules {
			total += n
			if !modules[name] || n <= 0 || c.LiveModules[name] > n {
				t.Errorf("row %d module %s: %d live %d", i, name, n, c.LiveModules[name])
			}
		}
		for name, n := range c.LiveModules {
			live += n
			if !modules[name] || n <= 0 || c.Modules[name] < n {
				t.Errorf("row %d live module %s: %d", i, name, n)
			}
		}
		if c.Used+c.QuietEnabled+c.Disabled+c.Unknown != c.Streams || c.LongestStreak > c.Used ||
			(c.Used > 0) != (c.LongestStreak > 0) || c.Seconds < 0 || total != c.Uses || live > c.Uses ||
			(c.Used > 0 && live == 0) || (c.Uses > 0 && !c.Active) || c.EnabledOnly != (c.Active && c.Uses == 0) ||
			(c.LastActiveAt == nil) != (!c.Active && !c.Previous) || c.Credits < 0 || c.MissingCosts < 0 ||
			(c.CostUSD != nil && *c.CostUSD < 0) {
			t.Errorf("row %d inconsistent: %+v", i, c)
		}
		if c.LastActiveAt != nil && (c.LastActiveAt.Location() != time.UTC || c.LastActiveAt.Before(previous) ||
			c.LastActiveAt.After(w.To)) {
			t.Errorf("row %d last active outside both windows: %v", i, c.LastActiveAt)
		}
		if i > 0 {
			p := out.Creators[i-1].LastActiveAt
			if p == nil && c.LastActiveAt != nil || p != nil && c.LastActiveAt != nil && c.LastActiveAt.After(*p) {
				t.Errorf("row %d out of order: %v after %v", i, c.LastActiveAt, p)
			}
		}
	}
}

// checkCreatorParity compares every row with the engagement report for that
// creator alone, and, for an untruncated list, the totals with the aggregate.
func checkCreatorParity(t *testing.T, s *pgStore, ctx context.Context, out *creatorsReport, rows ...int) {
	t.Helper()
	if len(rows) == 0 {
		for i := range out.Creators {
			rows = append(rows, i)
		}
	}
	for _, i := range rows {
		c := out.Creators[i]
		e := engagementSnapshot(t, s, ctx, out.Window.Days, c.CreatorRef)
		x := e.Totals
		live := map[string]int64{}
		for name, m := range e.Modules {
			if m.Uses > 0 {
				live[name] = m.Uses
			}
		}
		if c.Streams != x.Streams || c.Used != x.Used || c.QuietEnabled != x.QuietEnabled || c.Disabled != x.Disabled ||
			c.Unknown != x.Unknown || math.Abs(c.Seconds-x.Seconds) > 1e-6 || c.LongestStreak != x.LongestStreak ||
			fmt.Sprint(c.LiveModules) != fmt.Sprint(live) || c.Active != (e.ActiveCreators == 1) ||
			c.EnabledOnly != (e.EnabledOnlyCreators == 1) || !e.Window.From.Equal(out.Window.From) {
			t.Errorf("row %d differs from engagement:\n row %+v\n engagement %+v %v active %d", i, c, x, live, e.ActiveCreators)
		}
	}
	if out.Truncated {
		return
	}
	all := engagementSnapshot(t, s, ctx, out.Window.Days, "")
	var sum engagementTotals
	var active, enabledOnly int64
	live := map[string]int64{}
	for _, c := range out.Creators {
		sum.Streams += c.Streams
		sum.Used += c.Used
		sum.QuietEnabled += c.QuietEnabled
		sum.Disabled += c.Disabled
		sum.Unknown += c.Unknown
		sum.Seconds += c.Seconds
		sum.LongestStreak = max(sum.LongestStreak, c.LongestStreak)
		if c.Active {
			active++
		}
		if c.EnabledOnly {
			enabledOnly++
		}
		for name, n := range c.LiveModules {
			live[name] += n
		}
	}
	x := all.Totals
	if sum.Streams != x.Streams || sum.Used != x.Used || sum.QuietEnabled != x.QuietEnabled || sum.Disabled != x.Disabled ||
		sum.Unknown != x.Unknown || math.Abs(sum.Seconds-x.Seconds) > 1e-6 || sum.LongestStreak != x.LongestStreak ||
		active != all.ActiveCreators || enabledOnly != all.EnabledOnlyCreators {
		t.Errorf("rows add up to %+v active %d enabled only %d, engagement %+v active %d enabled only %d",
			sum, active, enabledOnly, x, all.ActiveCreators, all.EnabledOnlyCreators)
	}
	for name, m := range all.Modules {
		if live[name] != m.Uses {
			t.Errorf("live %s: rows %d, engagement %d", name, live[name], m.Uses)
		}
	}
}

func creatorNames(out *creatorsReport, names ...string) string {
	byRef := map[string]string{}
	for _, n := range names {
		byRef[engRef(n)] = n
	}
	got := make([]string, len(out.Creators))
	for i, c := range out.Creators {
		got[i] = byRef[c.CreatorRef]
		if got[i] == "" {
			got[i] = "?" + c.CreatorRef[:8]
		}
	}
	return strings.Join(got, ",")
}

func TestStoreCreatorsEmpty(t *testing.T) {
	s, ctx := testStore(t)
	for _, days := range []int{7, 30, 90, 365} {
		out := creatorsSnapshot(t, s, ctx, days)
		if out.Window.Days != days || !out.Window.To.Equal(testNow) ||
			!out.Window.From.Equal(testNow.Add(-time.Duration(days)*24*time.Hour)) || out.Truncated || len(out.Creators) != 0 {
			t.Fatalf("empty: %+v", out)
		}
		raw, _ := json.Marshal(out)
		if !strings.Contains(string(raw), `"truncated":false,"creators":[]`) {
			t.Errorf("empty JSON: %s", raw)
		}
	}
}

// Creators cover a Twitch/Kick simulcast with a touching broadcast, a later
// episode, offline and previous-window use, quiet, disabled and unknown
// streams, a stream clipped at the window start, exact window edges,
// commercial usage with and without costs, then opt-out and erasure.
func TestStoreCreatorsRows(t *testing.T) {
	s, ctx := testStore(t)
	pool := s.pool.Load()
	b := &evb{now: testNow}
	const d, h, m = 24 * time.Hour, time.Hour, time.Minute
	key := func(creator, platform, stream string) engKey {
		return engKey{platform, creator, creator + "-" + platform, stream}
	}
	var (
		simA, simB, simC, simD = key("sim", "twitch", "sim-a"), key("sim", "kick", "sim-b"), key("sim", "twitch", "sim-c"), key("sim", "twitch", "sim-d")
		simOld, simOff         = key("sim", "twitch", "sim-old"), key("sim", "twitch", "")
		quietA, quietB, quietC = key("quiet", "twitch", "quiet-a"), key("quiet", "twitch", "quiet-b"), key("quiet", "twitch", "quiet-c")
		stuckA, stuckOld       = key("stuck", "twitch", "stuck-a"), key("stuck", "twitch", "stuck-old")
		prevA, prevB           = key("previous", "twitch", "previous-a"), key("previous", "kick", "previous-b")
		lapsedA                = key("lapsed", "twitch", "lapsed-a")
		clipA                  = key("clip", "twitch", "clip-a")
		optA, eraseA           = key("optout", "twitch", "optout-a"), key("erased", "kick", "erased-a")
		anon                   = engKey{"twitch", "", "anon-tw", "anon-a"}
	)
	off := func(creator string) engKey { return key(creator, "twitch", "") }
	engIngest(t, s, ctx, []string{
		// sim: Twitch [-50h,-48h] and Kick [-50h30m,-48h30m] overlap and a
		// Twitch end alone [-48h,-47h] touches them: one used episode and
		// 3.5 h. Twitch [-20h,-19h] is a second used episode. Offline and
		// previous-window uses count as activity, not as streams.
		b.engObserve(simA, "enabled", -49*h),
		b.engUse(simA, "commands", 3, -49*h-30*m, ""),
		b.engEnd(simA, 7200, -48*h),
		b.engObserve(simB, "enabled", -49*h),
		b.engUse(simB, "alerts", 2, -49*h-15*m, ""),
		b.engEnd(simB, 7200, -48*h-30*m),
		b.engEnd(simC, 3600, -47*h),
		b.engObserve(simD, "enabled", -20*h),
		b.engUse(simD, "timers", 1, -19*h-30*m, ""),
		b.engEnd(simD, 3600, -19*h),
		b.engUse(simOff, "tts", 1, -60*h, `,"tts_characters":40`),
		b.engUse(simOld, "commands", 1, -40*d, ""),
		// quiet: quiet enabled and closed, disabled with an inconclusive
		// check, an end alone.
		b.engObserve(quietA, "enabled", -5*d),
		b.engEnd(quietA, 7200, -5*d+h),
		b.engObserve(quietB, "disabled", -3*d),
		b.engObserve(quietB, "unknown", -3*d+10*m),
		b.engEnd(quietC, 1800, -2*d),
		// stuck: live with the bot disabled now; a disabled stream before.
		b.engObserve(stuckA, "disabled", -6*h),
		b.engObserve(stuckOld, "disabled", -40*d),
		// offline: module use without a stream.
		b.engUse(off("offline"), "commands", 4, -4*d, ""),
		// previous: activity only in the previous window, and an end there.
		b.engUse(prevA, "commands", 1, -35*d, ""),
		b.engObserve(prevB, "enabled", -31*d),
		b.engEnd(prevB, 600, -31*d+10*m),
		// lapsed: only disabled evidence and an end before the window.
		b.engObserve(lapsedA, "disabled", -40*d),
		b.engEnd(lapsedA, 3600, -39*d),
		// clip: a closed stream clipped at the window start; its first use
		// falls in the previous window.
		b.engUse(clipA, "commands", 1, -30*d-30*m, ""),
		b.engUse(clipA, "commands", 1, -30*d+30*m, ""),
		b.engEnd(clipA, 7200, -30*d+h),
		// Exact edges: the window start is current, the previous start is
		// previous, anything earlier or after the report end is outside.
		b.engUse(off("edge-now"), "commands", 1, -30*d, ""),
		b.engUse(off("edge-before"), "commands", 1, -30*d-time.Microsecond, ""),
		b.engUse(off("edge-prev"), "commands", 1, -60*d, ""),
		b.engUse(off("too-old"), "commands", 1, -60*d-time.Second, ""),
		b.engUse(off("future"), "commands", 1, 2*m, ""),
		// optout and erased are visible until the opt-out and the erasure.
		b.engObserve(optA, "enabled", -2*h),
		b.engUse(optA, "commands", 5, -h, ""),
		b.engObserve(eraseA, "enabled", -3*h),
		b.engUse(eraseA, "alerts", 1, -2*h-30*m, ""),
		// Unattributed activity is never a creator.
		b.engUse(anon, "commands", 1, -h, ""),
		b.engEnd(anon, 600, -30*m),
	})
	storeCommercial(t, s, ctx, testNow,
		crtCommercial(b, "sim", "usage", -2*d, `,"feature":"tts","credits":100,"cost_nanos":2500000`),
		crtCommercial(b, "sim", "usage", -d, `,"feature":"ai","credits":50`),
		crtCommercial(b, "sim", "usage", -40*d, `,"feature":"tts","credits":999,"cost_nanos":1000`),
		crtCommercial(b, "sim", "debit", -d, `,"credits":500`),
		crtCommercial(b, "quiet", "usage", -3*d, `,"feature":"ai","credits":30,"cost_nanos":1000000000`),
		crtCommercial(b, "quiet", "usage", -d, `,"feature":"moderation","credits":0,"cost_nanos":0`),
		crtCommercial(b, "optout", "usage", -h, `,"feature":"ai","credits":77,"cost_nanos":5`),
		crtCommercial(b, "paying-only", "usage", -h, `,"feature":"ai","credits":5,"cost_nanos":5`),
	)
	names := []string{"sim", "quiet", "stuck", "offline", "previous", "lapsed", "clip", "edge-now", "edge-before",
		"edge-prev", "too-old", "future", "optout", "erased", "paying-only"}

	before := creatorsSnapshot(t, s, ctx, 30)
	if got := creatorNames(before, names...); got != "optout,erased,sim,offline,quiet,clip,edge-now,edge-before,previous,edge-prev,stuck" {
		t.Fatalf("before opt-out and erasure: %s", got)
	}
	if c := before.Creators[0]; c.Uses != 5 || c.Credits != 77 || c.CostUSD == nil {
		t.Fatalf("optout before: %+v", c)
	}
	checkCreatorParity(t, s, ctx, before)
	if _, err := setPreferences(ctx, pool, engRef("optout"), preferences{}); err != nil {
		t.Fatal(err)
	}
	if err := s.erase(ctx, engRef("erased")); err != nil {
		t.Fatal(err)
	}

	out := creatorsSnapshot(t, s, ctx, 30)
	if !out.Window.From.Equal(testNow.Add(-30*d)) || !out.Window.To.Equal(testNow) || out.Window.Days != 30 || out.Truncated {
		t.Fatalf("window: %+v truncated %v", out.Window, out.Truncated)
	}
	if got := creatorNames(out, names...); got != "sim,offline,quiet,clip,edge-now,edge-before,previous,edge-prev,stuck" {
		t.Fatalf("rows: %s", got)
	}
	at := func(d time.Duration) *time.Time { v := testNow.Add(d); return &v }
	cost := func(v float64) *float64 { return &v }
	mods := func(kv ...any) map[string]int64 {
		out := map[string]int64{}
		for i := 0; i < len(kv); i += 2 {
			out[kv[i].(string)] = int64(kv[i+1].(int))
		}
		return out
	}
	want := []creatorRow{
		{CreatorRef: engRef("sim"), Active: true, Previous: true, LastActiveAt: at(-19*h - 30*m),
			Streams: 4, Used: 3, Unknown: 1, Seconds: 16200, LongestStreak: 2, Uses: 7,
			Modules:     mods("commands", 3, "alerts", 2, "timers", 1, "tts", 1),
			LiveModules: mods("commands", 3, "alerts", 2, "timers", 1),
			Credits:     150, CostUSD: cost(0.0025), MissingCosts: 1},
		{CreatorRef: engRef("offline"), Active: true, LastActiveAt: at(-4 * d), Uses: 4,
			Modules: mods("commands", 4), LiveModules: mods()},
		{CreatorRef: engRef("quiet"), Active: true, EnabledOnly: true, LastActiveAt: at(-5 * d),
			Streams: 3, QuietEnabled: 1, Disabled: 1, Unknown: 1, Seconds: 9000,
			Modules: mods(), LiveModules: mods(), Credits: 30, CostUSD: cost(1)},
		{CreatorRef: engRef("clip"), Active: true, Previous: true, LastActiveAt: at(-30*d + 30*m),
			Streams: 1, Used: 1, Seconds: 3600, LongestStreak: 1, Uses: 1,
			Modules: mods("commands", 1), LiveModules: mods("commands", 1)},
		{CreatorRef: engRef("edge-now"), Active: true, LastActiveAt: at(-30 * d), Uses: 1,
			Modules: mods("commands", 1), LiveModules: mods()},
		{CreatorRef: engRef("edge-before"), Previous: true, LastActiveAt: at(-30*d - time.Microsecond),
			Modules: mods(), LiveModules: mods()},
		{CreatorRef: engRef("previous"), Previous: true, LastActiveAt: at(-31 * d), Modules: mods(), LiveModules: mods()},
		{CreatorRef: engRef("edge-prev"), Previous: true, LastActiveAt: at(-60 * d), Modules: mods(), LiveModules: mods()},
		{CreatorRef: engRef("stuck"), Streams: 1, Disabled: 1, Modules: mods(), LiveModules: mods()},
	}
	for i, w := range want {
		if creatorRowText(out.Creators[i]) != creatorRowText(w) {
			t.Errorf("row %d:\n got  %s\n want %s", i, creatorRowText(out.Creators[i]), creatorRowText(w))
		}
	}
	checkCreatorParity(t, s, ctx, out)

	// Seven days: the earlier activity leaves both windows.
	week := creatorsSnapshot(t, s, ctx, 7)
	if got := creatorNames(week, names...); got != "sim,offline,quiet,stuck" {
		t.Fatalf("seven days: %s", got)
	}
	if c := week.Creators[0]; c.Previous || c.Streams != 4 || c.Seconds != 16200 || c.Uses != 7 || c.Credits != 150 {
		t.Errorf("seven days sim: %+v", c)
	}
	checkCreatorParity(t, s, ctx, week)

	// A year: older streams join the window; the previous year is empty.
	year := creatorsSnapshot(t, s, ctx, 365)
	if got := creatorNames(year, names...); got != "sim,offline,quiet,clip,edge-now,edge-before,previous,edge-prev,too-old,stuck,lapsed" {
		t.Fatalf("a year: %s", got)
	}
	for _, c := range year.Creators {
		if c.Previous {
			t.Errorf("previous year activity: %+v", c)
		}
	}
	if c := year.Creators[0]; c.Streams != 5 || c.Used != 4 || c.Uses != 8 || c.Credits != 1149 || c.MissingCosts != 1 {
		t.Errorf("a year sim: %+v", c)
	}
	checkCreatorParity(t, s, ctx, year)
}

// creatorRowText prints a row with its pointers and maps resolved.
func creatorRowText(c creatorRow) string {
	last, cost := "null", "null"
	if c.LastActiveAt != nil {
		last = c.LastActiveAt.UTC().Format(time.RFC3339Nano)
	}
	if c.CostUSD != nil {
		cost = fmt.Sprintf("%.9f", *c.CostUSD)
	}
	keys := func(m map[string]int64) string {
		var out []string
		for k, v := range m {
			out = append(out, fmt.Sprintf("%s=%d", k, v))
		}
		sort.Strings(out)
		return "{" + strings.Join(out, " ") + "}"
	}
	return fmt.Sprintf("ref=%s active=%v previous=%v enabled_only=%v last=%s streams=%d used=%d quiet=%d disabled=%d unknown=%d seconds=%.3f streak=%d uses=%d modules=%s live=%s credits=%d cost=%s missing=%d",
		c.CreatorRef[:8], c.Active, c.Previous, c.EnabledOnly, last, c.Streams, c.Used, c.QuietEnabled, c.Disabled, c.Unknown,
		c.Seconds, c.LongestStreak, c.Uses, keys(c.Modules), keys(c.LiveModules), c.Credits, cost, c.MissingCosts)
}

// 2,050 creators each stream once with a use; every 50th has commercial
// usage. The list keeps the 2,000 most recently active and says so.
func TestStoreCreatorsScale(t *testing.T) {
	s, ctx := testStore(t)
	b := &evb{now: testNow}
	const h, m = time.Hour, time.Minute
	const n = maxCreatorRows + 50
	events := make([]string, 0, 3*n)
	var usage []string
	for i := 0; i < n; i++ {
		creator := fmt.Sprintf("crt-scale-%d", i)
		start := -2*h - time.Duration(i)*10*m
		k := engKey{"twitch", creator, "tw-" + creator, "s-" + creator}
		events = append(events, b.engObserve(k, "enabled", start), b.engUse(k, "commands", 2, start+10*m, ""), b.engEnd(k, 3600, start+h))
		if i%50 == 0 {
			usage = append(usage, crtCommercial(b, creator, "usage", start, `,"feature":"tts","credits":10,"cost_nanos":1000000`))
		}
	}
	tick := time.Now()
	engIngest(t, s, ctx, events)
	for len(usage) > 0 {
		k := min(len(usage), 50)
		storeCommercial(t, s, ctx, testNow, usage[:k]...)
		usage = usage[k:]
	}
	ingest := time.Since(tick)
	if _, err := s.pool.Load().Exec(ctx, "ANALYZE growth_events; ANALYZE growth_stream_observations; ANALYZE growth_commercial_events; ANALYZE growth_preferences"); err != nil {
		t.Fatal(err)
	}
	timings := map[int]time.Duration{}
	for _, days := range []int{30, 365} {
		tick = time.Now()
		out := creatorsSnapshot(t, s, ctx, days)
		timings[days] = time.Since(tick)
		if !out.Truncated || len(out.Creators) != maxCreatorRows {
			t.Fatalf("%d days: truncated %v rows %d", days, out.Truncated, len(out.Creators))
		}
		for i, c := range out.Creators {
			last := testNow.Add(-2*h - time.Duration(i)*10*m + 10*m)
			credits, missing := int64(0), int64(0)
			var cost *float64
			if i%50 == 0 {
				v := 0.001
				credits, cost = 10, &v
			}
			if c.CreatorRef != engRef(fmt.Sprintf("crt-scale-%d", i)) || !c.Active || c.Previous || c.EnabledOnly ||
				c.LastActiveAt == nil || !c.LastActiveAt.Equal(last) || c.Streams != 1 || c.Used != 1 || c.Seconds != 3600 ||
				c.LongestStreak != 1 || c.Uses != 2 || fmt.Sprint(c.Modules) != "map[commands:2]" ||
				fmt.Sprint(c.LiveModules) != "map[commands:2]" || c.Credits != credits || c.MissingCosts != missing ||
				(cost == nil) != (c.CostUSD == nil) || (cost != nil && math.Abs(*c.CostUSD-*cost) > 1e-12) {
				t.Fatalf("%d days row %d: %s", days, i, creatorRowText(c))
			}
		}
		checkCreatorParity(t, s, ctx, out, 0, 999, maxCreatorRows-1)
	}
	t.Logf("%d creators, %d events: ingest %v, 30-day list %v, 365-day list %v", n, len(events), ingest, timings[30], timings[365])
}
