package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"
)

// engRef is a stable 64-hex pseudonym for a readable test name.
func engRef(name string) string {
	sum := sha256.Sum256([]byte("engagement-test:" + name))
	return hex.EncodeToString(sum[:])
}

// engKey names one broadcast. An empty creator is unattributed; an empty
// stream is offline activity.
type engKey struct{ platform, creator, channel, stream string }

func (k engKey) scope() string {
	if k.creator == "" {
		return "ecosystem"
	}
	return "authorized"
}

func (k engKey) refs() string {
	out := ""
	if k.creator != "" {
		out += fmt.Sprintf(`,"creator_ref":%q`, engRef(k.creator))
	}
	if k.stream != "" {
		out += fmt.Sprintf(`,"stream_ref":%q`, engRef(k.stream))
	}
	return out
}

func (b *evb) engObserve(k engKey, state string, d time.Duration) string {
	return fmt.Sprintf(`{"event_id":%q,"occurred_at":%q,"type":"stream_observed","platform":%q,"creator_ref":%q,"channel_ref":%q,"stream_ref":%q,"bot_state":%q}`,
		b.id(), b.at(d), k.platform, engRef(k.creator), engRef(k.channel), engRef(k.stream), state)
}

func (b *evb) engUse(k engKey, module string, count int, d time.Duration, extra string) string {
	return fmt.Sprintf(`{"event_id":%q,"occurred_at":%q,"type":"module_used","platform":%q,"channel_ref":%q,"scope":%q,"module":%q,"count":%d%s%s}`,
		b.id(), b.at(d), k.platform, engRef(k.channel), k.scope(), module, count, k.refs(), extra)
}

func (b *evb) engEnd(k engKey, seconds int, d time.Duration) string {
	return fmt.Sprintf(`{"event_id":%q,"occurred_at":%q,"type":"stream_ended","platform":%q,"channel_ref":%q,"scope":%q,"stream_seconds":%d%s}`,
		b.id(), b.at(d), k.platform, engRef(k.channel), k.scope(), seconds, k.refs())
}

func (b *evb) engMetric(k engKey, module, metric string, value int, d time.Duration) string {
	return fmt.Sprintf(`{"event_id":%q,"occurred_at":%q,"type":"module_metric","platform":%q,"channel_ref":%q,"scope":%q,"module":%q,"metric":%q,"value":%d%s}`,
		b.id(), b.at(d), k.platform, engRef(k.channel), k.scope(), module, metric, value, k.refs())
}

// engIngest stores events in batches well inside the request limits.
func engIngest(t *testing.T, s *pgStore, ctx context.Context, events []string) {
	t.Helper()
	for len(events) > 0 {
		n := min(len(events), 50)
		if res, err := s.ingest(ctx, mustParse(t, testNow, events[:n]...)); err != nil || res.Accepted != n {
			t.Fatalf("ingest: %+v %v", res, err)
		}
		events = events[n:]
	}
}

func engagementSnapshot(t *testing.T, s *pgStore, ctx context.Context, days int, creator string) *engagementReport {
	t.Helper()
	out, err := s.engagement(ctx, days, testNow, creator)
	if err != nil {
		t.Fatal(err)
	}
	assertEngagementShape(t, out)
	return out
}

var engagementTotalKeys = []string{"creators", "channels", "streams", "closed", "used", "quiet_enabled", "disabled",
	"unknown", "enabled", "coverage", "use_rate", "repeated_creators", "longest_streak", "seconds", "covered_seconds",
	"uses", "timed_uses", "uses_per_hour", "uses_per_stream", "distinct_modules"}

func checkEngagementRate(t *testing.T, name string, got *float64, n, d int64) {
	t.Helper()
	if (d <= 0) != (got == nil) || (got != nil && math.Abs(*got-float64(n)/float64(d)) > 1e-9) {
		t.Errorf("%s: got %v for %d/%d", name, got, n, d)
	}
}

func checkEngagementPerHour(t *testing.T, name string, got *float64, uses int64, seconds float64) {
	t.Helper()
	if (seconds <= 0) != (got == nil) || (got != nil && math.Abs(*got-float64(uses)*3600/seconds) > 1e-9) {
		t.Errorf("%s: got %v for %d uses in %v s", name, got, uses, seconds)
	}
}

func checkEngagementInvariants(t *testing.T, name string, x engagementTotals) {
	t.Helper()
	if x.Used+x.QuietEnabled+x.Disabled+x.Unknown != x.Streams || x.Enabled > x.Streams || x.Closed > x.Streams ||
		x.Creators > x.Streams || x.Channels > x.Streams || x.TimedUses > x.Uses || x.Uses < x.Used ||
		x.RepeatedCreators > x.Creators || x.LongestStreak > x.Used || (x.Used > 0) != (x.LongestStreak > 0) ||
		x.CoveredSeconds > x.Seconds+1e-6 || x.Seconds < 0 || (x.Closed == 0 && x.Seconds != 0) ||
		x.DistinctModules > int64(len(modules)) || (x.Uses > 0) != (x.DistinctModules > 0) {
		t.Errorf("%s: inconsistent totals %+v", name, x)
	}
	checkEngagementRate(t, name+" coverage", x.Coverage, x.Used+x.QuietEnabled, x.Streams)
	checkEngagementRate(t, name+" use_rate", x.UseRate, x.Used, x.Streams)
	checkEngagementRate(t, name+" uses_per_stream", x.UsesPerStream, x.Uses, x.Streams)
	checkEngagementPerHour(t, name+" uses_per_hour", x.UsesPerHour, x.TimedUses, x.Seconds)
}

// The JSON must match the contract exactly: every key, no refs or IDs,
// arrays and maps never null, rates null only without a denominator, and
// every breakdown adds up to its total.
func assertEngagementShape(t *testing.T, out *engagementReport) {
	t.Helper()
	raw, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	if regexp.MustCompile(`[0-9a-f]{32}`).Match(raw) || strings.Contains(string(raw), "_ref") {
		t.Fatalf("report exposes an ID or ref: %s", raw)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	assertKeys(t, "report", doc, "window", "totals", "platforms", "active_creators", "module_creators",
		"enabled_only_creators", "depth", "modules", "measurements", "metrics", "repeat", "daily")
	assertKeys(t, "window", doc["window"], "from", "to", "days")
	assertKeys(t, "totals", doc["totals"], engagementTotalKeys...)
	assertKeys(t, "platforms", doc["platforms"], "twitch", "kick")
	platforms, _ := doc["platforms"].(map[string]any)
	for _, p := range []string{"twitch", "kick"} {
		assertKeys(t, p, platforms[p], engagementTotalKeys...)
	}
	assertKeys(t, "depth", doc["depth"], "quiet", "exploring", "adopting", "integrated", "power")
	assertKeys(t, "measurements", doc["measurements"], "tts_characters", "tts_credits_spent", "moderation")
	assertKeys(t, "repeat", doc["repeat"], "eligible", "returned", "rate")
	names := make([]string, 0, len(modules))
	for name := range modules {
		names = append(names, name)
	}
	assertKeys(t, "modules", doc["modules"], names...)
	moduleDoc, _ := doc["modules"].(map[string]any)
	for _, name := range names {
		assertKeys(t, "module "+name, moduleDoc[name], "uses", "streams", "creators", "per_hour")
	}
	metricNames := make([]string, 0, len(moduleMetrics))
	for module := range moduleMetrics {
		metricNames = append(metricNames, module)
	}
	assertKeys(t, "metrics", doc["metrics"], metricNames...)
	metricDoc, _ := doc["metrics"].(map[string]any)
	for module, allowed := range moduleMetrics {
		var keys []string
		for metric := range allowed {
			keys = append(keys, metric)
		}
		assertKeys(t, "metrics "+module, metricDoc[module], keys...)
	}
	measurementDoc, _ := doc["measurements"].(map[string]any)
	for name, items := range map[string]any{"daily": doc["daily"], "moderation": measurementDoc["moderation"]} {
		list, ok := items.([]any)
		if !ok {
			t.Fatalf("%s is not an array: %s", name, raw)
		}
		for _, item := range list {
			if name == "daily" {
				assertKeys(t, name, item, "date", "streams", "used", "uses", "seconds")
			} else {
				assertKeys(t, name, item, "action", "reason", "initiator", "count")
			}
		}
	}

	if out.Window.To.Location() != time.UTC || out.Window.From.After(out.Window.To) {
		t.Errorf("window: %+v", out.Window)
	}
	all, tw, kk := out.Totals, out.Platforms.Twitch, out.Platforms.Kick
	checkEngagementInvariants(t, "totals", all)
	checkEngagementInvariants(t, "twitch", tw)
	checkEngagementInvariants(t, "kick", kk)
	for _, f := range [][3]int64{{all.Streams, tw.Streams, kk.Streams}, {all.Closed, tw.Closed, kk.Closed},
		{all.Used, tw.Used, kk.Used}, {all.QuietEnabled, tw.QuietEnabled, kk.QuietEnabled},
		{all.Disabled, tw.Disabled, kk.Disabled}, {all.Unknown, tw.Unknown, kk.Unknown},
		{all.Enabled, tw.Enabled, kk.Enabled}, {all.Uses, tw.Uses, kk.Uses}, {all.TimedUses, tw.TimedUses, kk.TimedUses},
		{all.Channels, tw.Channels, kk.Channels}} {
		if f[0] != f[1]+f[2] {
			t.Errorf("platform stream counts do not add up: %v", f)
		}
	}
	// A simulcast can only shrink the union of hours and creators.
	if all.Creators > tw.Creators+kk.Creators || all.Creators < max(tw.Creators, kk.Creators) ||
		all.Seconds > tw.Seconds+kk.Seconds+1e-6 || all.Seconds < max(tw.Seconds, kk.Seconds)-1e-6 ||
		all.CoveredSeconds > tw.CoveredSeconds+kk.CoveredSeconds+1e-6 || all.CoveredSeconds < max(tw.CoveredSeconds, kk.CoveredSeconds)-1e-6 ||
		all.DistinctModules > tw.DistinctModules+kk.DistinctModules || all.DistinctModules < max(tw.DistinctModules, kk.DistinctModules) {
		t.Errorf("platform union: all %+v twitch %+v kick %+v", all, tw, kk)
	}
	dp := out.Depth
	if dp.Quiet+dp.Exploring+dp.Adopting+dp.Integrated+dp.Power != all.Creators || dp.Quiet < 0 {
		t.Errorf("depth %+v for %d creators", dp, all.Creators)
	}
	if out.ModuleCreators > out.ActiveCreators || out.EnabledOnlyCreators != out.ActiveCreators-out.ModuleCreators {
		t.Errorf("active %d module %d enabled only %d", out.ActiveCreators, out.ModuleCreators, out.EnabledOnlyCreators)
	}
	var moduleUses int64
	for name, m := range out.Modules {
		moduleUses += m.Uses
		if m.Streams > all.Used || m.Creators > all.Creators || m.Uses < m.Streams || m.Streams < m.Creators {
			t.Errorf("module %s: %+v", name, m)
		}
		if (all.Seconds <= 0) != (m.PerHour == nil) || (m.PerHour != nil && *m.PerHour < 0) {
			t.Errorf("module %s per hour: %v", name, m.PerHour)
		}
	}
	if moduleUses != all.Uses {
		t.Errorf("module uses %d, totals %d", moduleUses, all.Uses)
	}
	checkEngagementRate(t, "repeat", out.Repeat.Rate, out.Repeat.Returned, out.Repeat.Eligible)
	if out.Repeat.Returned > out.Repeat.Eligible {
		t.Errorf("repeat: %+v", out.Repeat)
	}
	var day engagementDay
	first := out.Window.From.Format(time.DateOnly)
	last := out.Window.To.Format(time.DateOnly)
	for i, row := range out.Daily {
		if _, err := time.Parse(time.DateOnly, row.Date); err != nil || row.Date < first || row.Date > last ||
			(i > 0 && row.Date <= out.Daily[i-1].Date) || (row.Streams == 0 && row.Seconds <= 0) || row.Used > row.Streams {
			t.Errorf("daily %d: %+v", i, row)
		}
		day.Streams += row.Streams
		day.Used += row.Used
		day.Uses += row.Uses
		day.Seconds += row.Seconds
	}
	if day.Streams != all.Streams || day.Used != all.Used || day.Uses != all.Uses || math.Abs(day.Seconds-all.Seconds) > 1e-6 {
		t.Errorf("daily rows add up to %+v, totals %+v", day, all)
	}
	if !sort.SliceIsSorted(out.Measurements.Moderation, func(i, j int) bool {
		a, b := out.Measurements.Moderation[i], out.Measurements.Moderation[j]
		return a.Action+"\x00"+a.Reason+"\x00"+a.Initiator < b.Action+"\x00"+b.Reason+"\x00"+b.Initiator
	}) {
		t.Errorf("moderation order: %+v", out.Measurements.Moderation)
	}
}

func checkEngagementTotals(t *testing.T, name string, got, want engagementTotals) {
	t.Helper()
	got.Coverage, got.UseRate, got.UsesPerHour, got.UsesPerStream = nil, nil, nil, nil
	if got != want {
		t.Errorf("%s:\n got  %+v\n want %+v", name, got, want)
	}
}

func checkEngagementFloat(t *testing.T, name string, got *float64, want float64) {
	t.Helper()
	if got == nil || math.Abs(*got-want) > 1e-9 {
		t.Errorf("%s: got %v, want %v", name, got, want)
	}
}

func TestEngagementArguments(t *testing.T) {
	s := &pgStore{}
	var invalidErr *validationError
	for _, days := range []int{0, -1, maxEngagementDays + 1} {
		if _, err := s.engagement(context.Background(), days, testNow, ""); !errors.As(err, &invalidErr) {
			t.Errorf("days %d: %v", days, err)
		}
	}
	for _, creator := range []string{"abc", strings.Repeat("A", 64), strings.Repeat("g", 64), strings.Repeat("a", 65)} {
		if _, err := s.engagement(context.Background(), 30, testNow, creator); !errors.As(err, &invalidErr) {
			t.Errorf("creator %q: %v", creator, err)
		}
	}
	if _, err := s.engagement(context.Background(), 30, testNow, engRef("c1")); !errors.Is(err, errNotReady) {
		t.Errorf("no pool: %v", err)
	}
	all, args := engagementQuery(testNow, testNow, "")
	if strings.Contains(all, "{{") || strings.Contains(all, "$3") || len(args) != 2 {
		t.Errorf("aggregate query keeps a creator filter")
	}
	filtered, args := engagementQuery(testNow, testNow, engRef("c1"))
	if strings.Contains(filtered, "{{") || strings.Count(filtered, "AND creator_ref = $3") != 4 || len(args) != 3 {
		t.Errorf("creator query must filter each of the four scans")
	}
}

func TestStoreEngagementEmpty(t *testing.T) {
	s, ctx := testStore(t)
	for _, days := range []int{7, 30, 90, 365} {
		for _, creator := range []string{"", engRef("nobody")} {
			out := engagementSnapshot(t, s, ctx, days, creator)
			if out.Window.Days != days || !out.Window.To.Equal(testNow) ||
				!out.Window.From.Equal(testNow.Add(-time.Duration(days)*24*time.Hour)) {
				t.Fatalf("window: %+v", out.Window)
			}
			for _, x := range []engagementTotals{out.Totals, out.Platforms.Twitch, out.Platforms.Kick} {
				checkEngagementTotals(t, "empty", x, engagementTotals{})
			}
			if out.ActiveCreators != 0 || out.ModuleCreators != 0 || out.EnabledOnlyCreators != 0 ||
				out.Depth != (engagementDepth{}) || out.Repeat != (engagementRepeat{}) || len(out.Daily) != 0 ||
				out.Measurements.TTSCharacters != 0 || out.Measurements.TTSCreditsSpent != 0 {
				t.Fatalf("empty report has data: %+v", out)
			}
			raw, _ := json.Marshal(out)
			for _, part := range []string{`"daily":[]`, `"moderation":[]`, `"coverage":null`, `"uses_per_hour":null`,
				`"rate":null`, `"per_hour":null`, `"active_seconds":0`} {
				if !strings.Contains(string(raw), part) {
					t.Errorf("empty JSON lacks %s: %s", part, raw)
				}
			}
		}
	}
}

// Seven creators cover each stream state, a Twitch/Kick simulcast, a
// disjoint second broadcast on the same day, unclosed broadcasts, a stream
// clipped by the window, a stream across midnight, offline and unattributed
// activity, then opt-out and erasure.
func TestStoreEngagementStreams(t *testing.T) {
	s, ctx := testStore(t)
	pool := s.pool.Load()
	b := &evb{now: testNow}
	const d, h, m = 24 * time.Hour, time.Hour, time.Minute
	var (
		s1a   = engKey{"twitch", "c1", "c1tw", "s1a"}
		s1b   = engKey{"kick", "c1", "c1kk", "s1b"}
		s1c   = engKey{"twitch", "c1", "c1tw", "s1c"}
		c1off = engKey{"twitch", "c1", "c1tw", ""}
		s2a   = engKey{"twitch", "c2", "c2tw", "s2a"}
		s2b   = engKey{"kick", "c2", "c2kk", "s2b"}
		s3a   = engKey{"twitch", "c3", "c3tw", "s3a"}
		s3b   = engKey{"twitch", "c3", "c3tw", "s3b"}
		s3c   = engKey{"twitch", "c3", "c3tw", "s3c"}
		c3off = engKey{"twitch", "c3", "c3tw", ""}
		s4a   = engKey{"kick", "c4", "c4kk", "s4a"}
		s5a   = engKey{"twitch", "c5", "c5tw", "s5a"}
		s5b   = engKey{"twitch", "c5", "c5tw", "s5b"}
		s5c   = engKey{"twitch", "c5", "c5tw", "s5c"}
		s5d   = engKey{"twitch", "c5", "c5tw", "s5d"}
		s9a   = engKey{"twitch", "c9", "c9tw", "s9a"}
		s9b   = engKey{"twitch", "c9", "c9tw", "s9b"}
		s6a   = engKey{"twitch", "c6", "c6tw", "s6a"}
		s7a   = engKey{"kick", "c7", "c7kk", "s7a"}
		s8a   = engKey{"twitch", "c8", "c8tw", "s8a"}
		s8b   = engKey{"twitch", "c8", "c8tw", "s8b"}
		anon  = engKey{"twitch", "", "uxtw", "sx"}
	)
	timeout := `,"action":"timeout","reason":"spam","initiator":"automatic","outcome":"applied"`
	ban := `,"action":"ban","reason":"spam","initiator":"manual","outcome":"applied"`
	engIngest(t, s, ctx, []string{
		// c1, Dec 11: Twitch 10:00-12:00 and Kick 09:30-11:30 overlap, both
		// used: one episode and 2.5 h. A disjoint Twitch broadcast 16:00-17:00
		// the same day is a second episode. Offline uses count only as activity.
		b.engObserve(s1a, "enabled", -49*h),
		b.engUse(s1a, "commands", 3, -49*h-30*m, ""),
		b.engUse(s1a, "tts", 1, -49*h, `,"tts_characters":40,"credits_spent":25`),
		b.engUse(s1a, "moderation", 1, -48*h-30*m, timeout),
		b.engEnd(s1a, 7200, -48*h),
		b.engMetric(s1a, "overlays", "active_seconds", 120, -48*h-30*m),
		b.engObserve(s1b, "enabled", -49*h),
		b.engUse(s1b, "alerts", 2, -49*h-15*m, ""),
		b.engEnd(s1b, 7200, -48*h-30*m),
		b.engObserve(s1c, "enabled", -43*h-30*m),
		b.engUse(s1c, "commands", 2, -43*h-20*m, ""),
		b.engEnd(s1c, 3600, -43*h),
		b.engUse(c1off, "tts", 1, -60*h, `,"tts_characters":99`),
		b.engUse(c1off, "moderation", 1, -60*h, ban),
		b.engMetric(c1off, "ai", "requests", 3, -49*h),
		// c2, Dec 12: closed Twitch 06:00-08:00 and an unclosed Kick stream
		// observed 07:30-09:00 overlap: one used episode, not a return.
		b.engObserve(s2a, "enabled", -29*h-30*m),
		b.engUse(s2a, "commands", 1, -29*h, ""),
		b.engEnd(s2a, 7200, -28*h),
		b.engUse(s2b, "alerts", 1, -28*h-30*m, ""),
		b.engObserve(s2b, "unknown", -27*h),
		// c3: quiet enabled (closed), disabled with an inconclusive check,
		// an end alone (unknown) and one offline use.
		b.engObserve(s3a, "enabled", -5*d),
		b.engEnd(s3a, 7200, -5*d+h),
		b.engObserve(s3b, "disabled", -3*d),
		b.engObserve(s3b, "unknown", -3*d+10*m),
		b.engEnd(s3c, 1800, -2*d),
		b.engUse(c3off, "commands", 4, -4*d, ""),
		// c4: live now with the bot enabled and no use anywhere.
		b.engObserve(s4a, "enabled", -6*h),
		// c5: used, used, quiet, used on separate days.
		b.engUse(s5a, "commands", 1, -20*d-30*m, ""),
		b.engEnd(s5a, 3600, -20*d),
		b.engUse(s5b, "timers", 2, -15*d-30*m, ""),
		b.engEnd(s5b, 3600, -15*d),
		b.engObserve(s5c, "enabled", -10*d),
		b.engUse(s5d, "overlays", 1, -8*d, ""),
		b.engObserve(s5d, "enabled", -8*d+h),
		// c9: a closed stream clipped at the window start, its earlier use
		// outside, and an end alone across midnight Dec 11-12.
		b.engUse(s9a, "commands", 1, -30*d-30*m, ""),
		b.engUse(s9a, "commands", 1, -30*d+30*m, ""),
		b.engEnd(s9a, 7200, -30*d+h),
		b.engEnd(s9b, 7200, -35*h),
		// c6 opts out and c7 is erased after delivery.
		b.engObserve(s6a, "enabled", -3*h),
		b.engUse(s6a, "commands", 5, -2*h-30*m, ""),
		b.engEnd(s6a, 3600, -2*h),
		b.engMetric(s6a, "timers", "active", 4, -2*h-30*m),
		b.engObserve(s7a, "enabled", -4*h),
		b.engUse(s7a, "alerts", 7, -3*h-30*m, ""),
		b.engUse(s7a, "tts", 1, -3*h-30*m, `,"tts_characters":500`),
		b.engEnd(s7a, 3600, -3*h),
		b.engMetric(s7a, "tts", "characters", 500, -3*h-30*m),
		// c8: before the window and after the report end only.
		b.engObserve(s8a, "enabled", -31*d),
		b.engUse(s8b, "commands", 1, 2*m, ""),
		// Unattributed activity never forms a stream.
		b.engUse(anon, "commands", 1, -h, ""),
		b.engEnd(anon, 600, -30*m),
		b.engMetric(anon, "alerts", "delivered", 9, -h),
	})

	// Everything is visible before the opt-out and the erasure.
	before := engagementSnapshot(t, s, ctx, 30, "")
	if x := before.Totals; x.Creators != 8 || x.Streams != 17 || x.Used != 11 || x.Closed != 12 || x.Uses != 29 ||
		x.Seconds != 54000 || before.ActiveCreators != 8 || before.ModuleCreators != 7 ||
		before.Measurements.TTSCharacters != 540 || before.Metrics["tts"]["characters"] != 500 ||
		before.Metrics["timers"]["active"] != 4 {
		t.Fatalf("before opt-out and erasure: %+v active %d module %d %+v %v", x, before.ActiveCreators,
			before.ModuleCreators, before.Measurements, before.Metrics)
	}
	if _, err := setPreferences(ctx, pool, engRef("c6"), preferences{}); err != nil {
		t.Fatal(err)
	}
	if err := s.erase(ctx, engRef("c7")); err != nil {
		t.Fatal(err)
	}

	out := engagementSnapshot(t, s, ctx, 30, "")
	if !out.Window.From.Equal(testNow.Add(-30*d)) || !out.Window.To.Equal(testNow) || out.Window.Days != 30 {
		t.Fatalf("window: %+v", out.Window)
	}
	checkEngagementTotals(t, "totals", out.Totals, engagementTotals{
		Creators: 6, Channels: 8, Streams: 15, Closed: 10, Used: 9, QuietEnabled: 3, Disabled: 1, Unknown: 2, Enabled: 8,
		RepeatedCreators: 2, LongestStreak: 2, Seconds: 46800, CoveredSeconds: 37800, Uses: 16, TimedUses: 14,
		DistinctModules: 6,
	})
	checkEngagementFloat(t, "coverage", out.Totals.Coverage, 0.8)
	checkEngagementFloat(t, "use_rate", out.Totals.UseRate, 0.6)
	checkEngagementFloat(t, "uses_per_hour", out.Totals.UsesPerHour, 14.0/13)
	checkEngagementFloat(t, "uses_per_stream", out.Totals.UsesPerStream, 16.0/15)
	// Per platform, hours are unioned within the platform and episodes merge
	// only that platform's broadcasts.
	checkEngagementTotals(t, "twitch", out.Platforms.Twitch, engagementTotals{
		Creators: 5, Channels: 5, Streams: 12, Closed: 9, Used: 7, QuietEnabled: 2, Disabled: 1, Unknown: 2, Enabled: 6,
		RepeatedCreators: 2, LongestStreak: 2, Seconds: 45000, CoveredSeconds: 36000, Uses: 13, TimedUses: 12,
		DistinctModules: 5,
	})
	checkEngagementFloat(t, "twitch per hour", out.Platforms.Twitch.UsesPerHour, 0.96)
	checkEngagementTotals(t, "kick", out.Platforms.Kick, engagementTotals{
		Creators: 3, Channels: 3, Streams: 3, Closed: 1, Used: 2, QuietEnabled: 1, Enabled: 2,
		LongestStreak: 1, Seconds: 7200, CoveredSeconds: 7200, Uses: 3, TimedUses: 2, DistinctModules: 1,
	})
	checkEngagementFloat(t, "kick coverage", out.Platforms.Kick.Coverage, 1)
	if out.ActiveCreators != 6 || out.ModuleCreators != 5 || out.EnabledOnlyCreators != 1 {
		t.Errorf("active %d module %d enabled only %d", out.ActiveCreators, out.ModuleCreators, out.EnabledOnlyCreators)
	}
	if out.Depth != (engagementDepth{Quiet: 2, Exploring: 1, Adopting: 2, Integrated: 1}) {
		t.Errorf("depth: %+v", out.Depth)
	}
	// Episodes c1 E1->E2, c5 a->b and b->quiet, c9 used->unknown.
	if out.Repeat.Eligible != 4 || out.Repeat.Returned != 2 {
		t.Errorf("repeat: %+v", out.Repeat)
	}
	checkEngagementFloat(t, "repeat rate", out.Repeat.Rate, 0.5)
	for name, want := range map[string][4]int64{
		"commands": {8, 5, 4, 8}, "alerts": {3, 2, 2, 2}, "tts": {1, 1, 1, 1}, "moderation": {1, 1, 1, 1},
		"timers": {2, 1, 1, 2}, "overlays": {1, 1, 1, 0}, "ai": {0, 0, 0, 0}, "games": {0, 0, 0, 0},
	} {
		got := out.Modules[name]
		if got.Uses != want[0] || got.Streams != want[1] || got.Creators != want[2] {
			t.Errorf("module %s: %+v, want %v", name, got, want)
		}
		checkEngagementFloat(t, name+" per hour", got.PerHour, float64(want[3])*3600/46800)
	}
	if mm := out.Measurements; mm.TTSCharacters != 40 || mm.TTSCreditsSpent != 25 || len(mm.Moderation) != 1 ||
		mm.Moderation[0] != (moderationTotal{Action: "timeout", Reason: "spam", Initiator: "automatic", Count: 1}) {
		t.Errorf("measurements: %+v", mm)
	}
	// Only the stream-linked, attributed, visible metric remains.
	for module, metrics := range out.Metrics {
		for metric, value := range metrics {
			want := int64(0)
			if module == "overlays" && metric == "active_seconds" {
				want = 120
			}
			if value != want {
				t.Errorf("metric %s.%s: %d, want %d", module, metric, value, want)
			}
		}
	}
	wantDaily := []engagementDay{
		{"2026-11-13", 1, 1, 1, 3600}, {"2026-11-23", 1, 1, 1, 3600}, {"2026-11-28", 1, 1, 2, 3600},
		{"2026-12-03", 1, 0, 0, 0}, {"2026-12-05", 1, 1, 1, 0}, {"2026-12-08", 1, 0, 0, 7200},
		{"2026-12-10", 1, 0, 0, 0}, {"2026-12-11", 4, 3, 9, 18000}, {"2026-12-12", 3, 2, 2, 10800},
		{"2026-12-13", 1, 0, 0, 0},
	}
	if fmt.Sprint(out.Daily) != fmt.Sprint(wantDaily) {
		t.Errorf("daily:\n got  %v\n want %v", out.Daily, wantDaily)
	}

	// One creator includes every account and nothing from anyone else.
	c1 := engagementSnapshot(t, s, ctx, 30, engRef("c1"))
	checkEngagementTotals(t, "c1", c1.Totals, engagementTotals{
		Creators: 1, Channels: 2, Streams: 3, Closed: 3, Used: 3, Enabled: 3, RepeatedCreators: 1, LongestStreak: 2,
		Seconds: 12600, CoveredSeconds: 12600, Uses: 9, TimedUses: 9, DistinctModules: 4,
	})
	checkEngagementFloat(t, "c1 per hour", c1.Totals.UsesPerHour, 9*3600.0/12600)
	checkEngagementTotals(t, "c1 twitch", c1.Platforms.Twitch, engagementTotals{
		Creators: 1, Channels: 1, Streams: 2, Closed: 2, Used: 2, Enabled: 2, RepeatedCreators: 1, LongestStreak: 2,
		Seconds: 10800, CoveredSeconds: 10800, Uses: 7, TimedUses: 7, DistinctModules: 3,
	})
	checkEngagementTotals(t, "c1 kick", c1.Platforms.Kick, engagementTotals{
		Creators: 1, Channels: 1, Streams: 1, Closed: 1, Used: 1, Enabled: 1, LongestStreak: 1,
		Seconds: 7200, CoveredSeconds: 7200, Uses: 2, TimedUses: 2, DistinctModules: 1,
	})
	if c1.ActiveCreators != 1 || c1.ModuleCreators != 1 || c1.EnabledOnlyCreators != 0 ||
		c1.Depth != (engagementDepth{Integrated: 1}) || c1.Repeat.Eligible != 1 || c1.Repeat.Returned != 1 ||
		c1.Measurements.TTSCharacters != 40 || c1.Metrics["overlays"]["active_seconds"] != 120 ||
		fmt.Sprint(c1.Daily) != fmt.Sprint([]engagementDay{{"2026-12-11", 3, 3, 9, 12600}}) ||
		c1.Modules["alerts"].Uses != 2 || c1.Modules["commands"].Streams != 2 {
		t.Errorf("c1: %+v", c1)
	}
	c4 := engagementSnapshot(t, s, ctx, 30, engRef("c4"))
	if c4.ActiveCreators != 1 || c4.EnabledOnlyCreators != 1 || c4.Totals.QuietEnabled != 1 || c4.Totals.Seconds != 0 ||
		c4.Totals.UsesPerHour != nil || c4.Depth.Quiet != 1 || c4.Modules["commands"].PerHour != nil {
		t.Errorf("c4: %+v", c4)
	}
	// Opted-out, erased and out-of-window creators show nothing.
	for _, name := range []string{"c6", "c7", "c8"} {
		x := engagementSnapshot(t, s, ctx, 30, engRef(name))
		checkEngagementTotals(t, name, x.Totals, engagementTotals{})
		if x.ActiveCreators != 0 || len(x.Daily) != 0 || x.Measurements.TTSCharacters != 0 ||
			x.Metrics["timers"]["active"] != 0 || x.Metrics["tts"]["characters"] != 0 {
			t.Errorf("%s leaks: %+v", name, x)
		}
	}

	// Seven days: only evidence from Dec 6 12:00 on.
	week := engagementSnapshot(t, s, ctx, 7, "")
	if x := week.Totals; x.Streams != 10 || x.Creators != 5 || x.Seconds != 36000 || x.Used != 5 || week.Repeat.Eligible != 1 {
		t.Errorf("seven days: %+v %+v", x, week.Repeat)
	}
}

// 1,000 creators each simulcast Twitch and Kick, then return to Twitch
// without using the bot: one used episode each and no return.
func TestStoreEngagementScale(t *testing.T) {
	s, ctx := testStore(t)
	b := &evb{now: testNow}
	const d, h, m = 24 * time.Hour, time.Hour, time.Minute
	events := make([]string, 0, 6000)
	for i := 0; i < 1000; i++ {
		creator := fmt.Sprintf("scale-%d", i)
		start := -time.Duration(1+i%25)*d - 6*h
		a := engKey{"twitch", creator, "tw-" + creator, "a-" + creator}
		k := engKey{"kick", creator, "kk-" + creator, "b-" + creator}
		c := engKey{"twitch", creator, "tw-" + creator, "c-" + creator}
		events = append(events,
			b.engObserve(a, "enabled", start), b.engUse(a, "commands", 2, start+10*m, ""), b.engEnd(a, 3600, start+h),
			b.engUse(k, "alerts", 1, start+40*m, ""), b.engEnd(k, 3600, start+90*m),
			b.engObserve(c, "enabled", start+3*h))
	}
	tick := time.Now()
	engIngest(t, s, ctx, events)
	ingest := time.Since(tick)
	if _, err := s.pool.Load().Exec(ctx, "ANALYZE growth_events; ANALYZE growth_stream_observations; ANALYZE growth_module_metrics; ANALYZE growth_preferences"); err != nil {
		t.Fatal(err)
	}
	tick = time.Now()
	out := engagementSnapshot(t, s, ctx, 30, "")
	aggregate := time.Since(tick)
	checkEngagementTotals(t, "totals", out.Totals, engagementTotals{
		Creators: 1000, Channels: 2000, Streams: 3000, Closed: 2000, Used: 2000, QuietEnabled: 1000, Enabled: 2000,
		LongestStreak: 1, Seconds: 5_400_000, CoveredSeconds: 5_400_000, Uses: 3000, TimedUses: 3000, DistinctModules: 2,
	})
	checkEngagementTotals(t, "twitch", out.Platforms.Twitch, engagementTotals{
		Creators: 1000, Channels: 1000, Streams: 2000, Closed: 1000, Used: 1000, QuietEnabled: 1000, Enabled: 2000,
		LongestStreak: 1, Seconds: 3_600_000, CoveredSeconds: 3_600_000, Uses: 2000, TimedUses: 2000, DistinctModules: 1,
	})
	checkEngagementTotals(t, "kick", out.Platforms.Kick, engagementTotals{
		Creators: 1000, Channels: 1000, Streams: 1000, Closed: 1000, Used: 1000,
		LongestStreak: 1, Seconds: 3_600_000, CoveredSeconds: 3_600_000, Uses: 1000, TimedUses: 1000, DistinctModules: 1,
	})
	if out.ActiveCreators != 1000 || out.ModuleCreators != 1000 || out.EnabledOnlyCreators != 0 ||
		out.Depth != (engagementDepth{Adopting: 1000}) || out.Repeat.Eligible != 1000 || out.Repeat.Returned != 0 ||
		out.Modules["commands"] != (engagementModule{Uses: 2000, Streams: 1000, Creators: 1000, PerHour: out.Modules["commands"].PerHour}) ||
		out.Modules["alerts"].Streams != 1000 || len(out.Daily) != 25 {
		t.Fatalf("scale report: %+v", out)
	}
	checkEngagementFloat(t, "repeat rate", out.Repeat.Rate, 0)
	checkEngagementFloat(t, "commands per hour", out.Modules["commands"].PerHour, 2000*3600.0/5_400_000)
	tick = time.Now()
	one := engagementSnapshot(t, s, ctx, 365, engRef("scale-7"))
	single := time.Since(tick)
	if one.Totals.Streams != 3 || one.Totals.Seconds != 5400 || one.Repeat.Eligible != 1 || one.Repeat.Returned != 0 {
		t.Fatalf("one creator: %+v %+v", one.Totals, one.Repeat)
	}
	t.Logf("1000 creators, %d events: ingest %v, 30-day aggregate %v, 365-day creator %v", len(events), ingest, aggregate, single)
}

func TestStoreEngagementIdenticalSpans(t *testing.T) {
	s, ctx := testStore(t)
	b := evb{now: testNow}
	engIngest(t, s, ctx, []string{
		b.engEnd(engKey{"twitch", "a", "1", "earlier"}, 3600, -6*time.Hour),
		b.engEnd(engKey{"twitch", "a", "1", "same"}, 3600, -time.Hour),
		b.engEnd(engKey{"kick", "a", "2", "same"}, 3600, -time.Hour),
	})
	out := engagementSnapshot(t, s, ctx, 7, "")
	if out.Totals.Streams != 3 || out.Totals.Seconds != 7200 || out.Totals.Unknown != 3 {
		t.Fatalf("identical spans or the intervening gap counted twice: %+v", out.Totals)
	}
}
