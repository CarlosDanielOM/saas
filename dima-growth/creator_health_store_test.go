package main

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"
)

// Readable creators for the health fixtures, with engRef pseudonyms.
func (b *evb) hlSignup(creator string, d time.Duration) string {
	return fmt.Sprintf(`{"event_id":%q,"occurred_at":%q,"type":"signup","creator_ref":%q}`, b.id(), b.at(d), engRef(creator))
}

func (b *evb) hlAuthorize(k engKey, role string, d time.Duration) string {
	return fmt.Sprintf(`{"event_id":%q,"occurred_at":%q,"type":"account_authorized","creator_ref":%q,"platform":%q,"channel_ref":%q,"account_role":%q}`,
		b.id(), b.at(d), engRef(k.creator), k.platform, engRef(k.channel), role)
}

func (b *evb) hlConfigure(k engKey, module string, d time.Duration) string {
	return fmt.Sprintf(`{"event_id":%q,"occurred_at":%q,"type":"feature_configured","creator_ref":%q,"platform":%q,"channel_ref":%q,"module":%q}`,
		b.id(), b.at(d), engRef(k.creator), k.platform, engRef(k.channel), module)
}

// hlSubscription is a commercial event of the creator's own subscription.
func (b *evb) hlSubscription(creator, typ string, d time.Duration, extra string) string {
	return fmt.Sprintf(`{"event_id":%q,"occurred_at":%q,"creator_ref":%q,"type":%q,"plan":"pro","subscription_ref":%q,"cadence":"monthly"%s}`,
		b.id(), b.at(d), engRef(creator), typ, engRef("subscription:"+creator), extra)
}

func hlSnapshot(t *testing.T, s *pgStore, ctx context.Context, days int) *creatorHealthReport {
	t.Helper()
	out, err := s.creatorHealth(ctx, days, testNow)
	if err != nil {
		t.Fatal(err)
	}
	assertCreatorHealthShape(t, out)
	return out
}

// The JSON must match the contract: only creator refs, every key, maps,
// arrays and nullable keys always present, the owner API's UTC time
// spelling, allowlisted values and the pairings between fields.
func assertCreatorHealthShape(t *testing.T, out *creatorHealthReport) {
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
	for _, word := range []string{"channel", "stream_ref", "event_id", "name", "platform", "subscription"} {
		if strings.Contains(stripped, word) {
			t.Fatalf("report exposes %s: %s", word, raw)
		}
	}
	if crtHex32.MatchString(stripped) {
		t.Fatalf("report exposes an ID: %s", raw)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	assertKeys(t, "report", doc, "window", "truncated", "creators")
	assertKeys(t, "window", doc["window"], "days", "from", "to")
	window, _ := doc["window"].(map[string]any)
	list, ok := doc["creators"].([]any)
	if !ok {
		t.Fatalf("creators is not an array: %s", raw)
	}
	isTime := func(v any) bool { s, ok := v.(string); return ok && creatorHealthTime.MatchString(s) }
	if !isTime(window["from"]) || !isTime(window["to"]) {
		t.Fatalf("window times: %s", raw)
	}
	for _, item := range list {
		assertKeys(t, "row", item, creatorHealthRowKeys...)
		row, _ := item.(map[string]any)
		for _, key := range []string{"current", "previous", "before_paid", "before_cancel"} {
			if row[key] == nil && key != "current" && key != "previous" {
				continue
			}
			assertKeys(t, key, row[key], creatorHealthPeriodKeys...)
			period, _ := row[key].(map[string]any)
			if _, ok := period["modules"].(map[string]any); !ok {
				t.Fatalf("%s modules is not an object: %s", key, raw)
			}
		}
		if _, ok := row["lost_modules"].([]any); !ok {
			t.Fatalf("lost_modules is not an array: %s", raw)
		}
		for _, key := range []string{"last_active_at", "setup_at", "first_stream_at", "signup_at", "paid_at", "cancel_at"} {
			if row[key] != nil && !isTime(row[key]) {
				t.Fatalf("%s spelling: %s", key, raw)
			}
		}
	}

	w := out.Window
	previous := w.From.Add(-w.To.Sub(w.From))
	if w.To.Location() != time.UTC || w.From.Location() != time.UTC || w.From.After(w.To) ||
		len(out.Creators) > maxCreatorHealthRows || (out.Truncated && len(out.Creators) != maxCreatorHealthRows) {
		t.Errorf("window or size: %+v truncated %v rows %d", w, out.Truncated, len(out.Creators))
	}
	inWindow := func(p *time.Time) bool {
		return p == nil || (p.Location() == time.UTC && !p.Before(w.From) && !p.After(w.To))
	}
	for i, c := range out.Creators {
		for _, p := range []*creatorHealthPeriod{&c.Current, &c.Previous, c.BeforePaid, c.BeforeCancel} {
			if p == nil {
				continue
			}
			var total int64
			for name, n := range p.Modules {
				if !modules[name] || n <= 0 {
					t.Errorf("row %d module %s=%d", i, name, n)
				}
				total += n
			}
			if p.Used+p.QuietEnabled+p.Disabled+p.Unknown != p.Streams || total != p.Uses || (p.Used > 0) != (p.Uses > 0) ||
				(p.Used+p.QuietEnabled > 0 && !p.Active) || min(p.Used, p.QuietEnabled, p.Disabled, p.Unknown) < 0 {
				t.Errorf("row %d period inconsistent: %s", i, hlPeriodText(p))
			}
		}
		noStream := c.FirstStream == "no_setup" || c.FirstStream == "waiting"
		if !creatorHealthFirstStreams[c.FirstStream] || (c.SetupAt == nil) != (c.FirstStream == "no_setup") ||
			(c.SetupModule == nil) != (c.SetupAt == nil) || (c.FirstStreamAt == nil) != noStream ||
			(c.SetupUsed && c.FirstStream != "used") || (c.FirstStreamAt != nil && c.FirstStreamAt.Before(*c.SetupAt)) ||
			!inWindow(c.SetupAt) || !inWindow(c.FirstStreamAt) || !inWindow(c.SignupAt) || !inWindow(c.PaidAt) ||
			!inWindow(c.CancelAt) || (c.PaidAt == nil) != (c.BeforePaid == nil) ||
			(c.CancelAt == nil) != (c.CancelStatus == nil) || (c.CancelAt == nil) != (c.BeforeCancel == nil) ||
			(c.LastActiveAt == nil) != (!c.Current.Active && !c.Previous.Active) {
			t.Errorf("row %d inconsistent: %s", i, hlRowText(c))
		}
		if c.LastActiveAt != nil && (c.LastActiveAt.Location() != time.UTC || c.LastActiveAt.Before(previous) ||
			c.LastActiveAt.After(w.To)) {
			t.Errorf("row %d last active outside both windows: %v", i, c.LastActiveAt)
		}
		for j, name := range c.LostModules {
			if !modules[name] || c.Previous.Modules[name] == 0 || c.Current.Modules[name] != 0 || c.Current.Streams < 2 ||
				(j > 0 && c.LostModules[j-1] >= name) {
				t.Errorf("row %d lost modules: %s", i, hlRowText(c))
			}
		}
	}
}

// checkCreatorHealthParity compares each row's current period with the
// engagement report for that creator alone.
func checkCreatorHealthParity(t *testing.T, s *pgStore, ctx context.Context, out *creatorHealthReport, rows ...int) {
	t.Helper()
	if len(rows) == 0 {
		for i := range out.Creators {
			rows = append(rows, i)
		}
	}
	for _, i := range rows {
		c := out.Creators[i].Current
		e := engagementSnapshot(t, s, ctx, out.Window.Days, out.Creators[i].CreatorRef)
		x := e.Totals
		live := map[string]int64{}
		for name, m := range e.Modules {
			if m.Uses > 0 {
				live[name] = m.Uses
			}
		}
		if c.Streams != x.Streams || c.Used != x.Used || c.QuietEnabled != x.QuietEnabled || c.Disabled != x.Disabled ||
			c.Unknown != x.Unknown || c.Uses != x.Uses || fmt.Sprint(c.Modules) != fmt.Sprint(live) ||
			c.Active != (e.ActiveCreators == 1) || !e.Window.From.Equal(out.Window.From) {
			t.Errorf("row %d differs from engagement:\n row %s\n engagement %+v %v active %d", i, hlPeriodText(&c), x, live, e.ActiveCreators)
		}
	}
}

func hlNames(out *creatorHealthReport, names ...string) string {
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

func hlPeriodText(p *creatorHealthPeriod) string {
	if p == nil {
		return "null"
	}
	mods := make([]string, 0, len(p.Modules))
	for k, v := range p.Modules {
		mods = append(mods, fmt.Sprintf("%s=%d", k, v))
	}
	sort.Strings(mods)
	return fmt.Sprintf("{streams=%d used=%d quiet=%d disabled=%d unknown=%d uses=%d modules=%v active=%v}",
		p.Streams, p.Used, p.QuietEnabled, p.Disabled, p.Unknown, p.Uses, mods, p.Active)
}

// hlRowText prints a row, ref aside, with its pointers and maps resolved.
func hlRowText(c creatorHealthRow) string {
	at := func(p *time.Time) string {
		if p == nil {
			return "null"
		}
		return p.UTC().Format(time.RFC3339Nano)
	}
	str := func(p *string) string {
		if p == nil {
			return "null"
		}
		return *p
	}
	return fmt.Sprintf("current=%s previous=%s last=%s setup=%s/%s first=%s/%s setup_used=%v lost=%v signup=%s paid=%s cancel=%s/%s before_paid=%s before_cancel=%s",
		hlPeriodText(&c.Current), hlPeriodText(&c.Previous), at(c.LastActiveAt), at(c.SetupAt), str(c.SetupModule),
		at(c.FirstStreamAt), c.FirstStream, c.SetupUsed, c.LostModules, at(c.SignupAt), at(c.PaidAt), at(c.CancelAt),
		str(c.CancelStatus), hlPeriodText(c.BeforePaid), hlPeriodText(c.BeforeCancel))
}

// hlPeriod builds an expected period; kv lists module names and counts.
func hlPeriod(streams, used, quiet, disabled, unknown, uses int64, active bool, kv ...any) creatorHealthPeriod {
	p := creatorHealthPeriod{Streams: streams, Used: used, QuietEnabled: quiet, Disabled: disabled, Unknown: unknown,
		Uses: uses, Active: active, Modules: map[string]int64{}}
	for i := 0; i < len(kv); i += 2 {
		p.Modules[kv[i].(string)] = int64(kv[i+1].(int))
	}
	return p
}

// checkHealthRows compares the named rows with their expected text.
func checkHealthRows(t *testing.T, name string, out *creatorHealthReport, want map[string]creatorHealthRow) {
	t.Helper()
	byRef := map[string]creatorHealthRow{}
	for _, c := range out.Creators {
		byRef[c.CreatorRef] = c
	}
	for creator, w := range want {
		got, ok := byRef[engRef(creator)]
		if !ok {
			t.Errorf("%s %s: missing", name, creator)
			continue
		}
		if hlRowText(got) != hlRowText(w) {
			t.Errorf("%s %s:\n got  %s\n want %s", name, creator, hlRowText(got), hlRowText(w))
		}
	}
}

func TestStoreCreatorHealthEmpty(t *testing.T) {
	s, ctx := testStore(t)
	for _, days := range []int{7, 30, 90, 365} {
		out := hlSnapshot(t, s, ctx, days)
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

// Setup outcomes (setup only, used, setup during a closed stream, an open
// stream that began before setup, pending, unknown, a stream on another
// account), lost modules and their gate, first payment versus a known payer,
// cancellation with a tie, the 14-day lookbacks, ties in order, previous-only
// activity, bot authorizations, unattributed activity, opt-out and erasure.
func TestStoreCreatorHealthRows(t *testing.T) {
	s, ctx := testStore(t)
	pool := s.pool.Load()
	b := &evb{now: testNow}
	const d, h, m = 24 * time.Hour, time.Hour, time.Minute
	key := func(creator, platform, stream string) engKey {
		return engKey{platform, creator, creator + "-" + platform, stream}
	}
	tw := func(creator, stream string) engKey { return key(creator, "twitch", stream) }
	off := func(creator string) engKey { return tw(creator, "") }
	var (
		dA, dB    = tw("during", "during-a"), tw("during", "during-b")
		mT, mK    = tw("multi", "multi-t"), key("multi", "kick", "multi-k")
		lp1, lp2  = tw("lost", "lost-p1"), tw("lost", "lost-p2")
		lp3, lc1  = tw("lost", "lost-p3"), tw("lost", "lost-c1")
		lc2       = tw("lost", "lost-c2")
		pa, pb    = tw("payer", "payer-a"), tw("payer", "payer-b")
		pc        = tw("payer", "payer-c")
		ca, cb    = tw("canceler", "canceler-a"), tw("canceler", "canceler-b")
		optA, erA = tw("optout", "optout-a"), tw("erased", "erased-a")
		anon      = engKey{"twitch", "", "anon-tw", "anon-a"}
	)
	engIngest(t, s, ctx, []string{
		// fresh: signed up, authorized and configured, no stream yet.
		b.hlSignup("fresh", -10*d),
		b.hlAuthorize(off("fresh"), "broadcaster", -10*d+5*m),
		b.hlConfigure(off("fresh"), "commands", -10*d+10*m),
		// botonly: a bot authorization never qualifies a creator.
		b.hlAuthorize(off("botonly"), "bot", -2*d),
		// used: a closed stream after setup used the configured module.
		b.hlConfigure(off("used"), "timers", -5*d),
		b.engObserve(tw("used", "used-1"), "enabled", -4*d),
		b.engUse(tw("used", "used-1"), "timers", 2, -4*d+10*m, ""),
		b.engUse(tw("used", "used-1"), "commands", 1, -4*d+20*m, ""),
		b.engEnd(tw("used", "used-1"), 7200, -4*d+h),
		// during: setup inside closed stream A [-3d-1h, -3d+2h] excludes it;
		// the next stream B is the first one, with the bot disabled.
		b.engObserve(dA, "enabled", -3*d),
		b.hlConfigure(dA, "commands", -3*d+30*m),
		b.engUse(dA, "commands", 1, -3*d+h, ""),
		b.engEnd(dA, 10800, -3*d+2*h),
		b.engObserve(dB, "disabled", -d),
		b.engEnd(dB, 3600, -d+h),
		// pending: open, enabled, no use yet.
		b.hlConfigure(off("pending"), "tts", -2*d),
		b.engObserve(tw("pending", "pending-1"), "enabled", -h),
		// overlapopen: an open stream first seen before setup never counts.
		b.engObserve(tw("overlapopen", "overlap-1"), "enabled", -5*h),
		b.hlConfigure(off("overlapopen"), "commands", -4*h),
		b.engUse(tw("overlapopen", "overlap-1"), "commands", 1, -3*h, ""),
		// unknownend: an end alone after setup.
		b.hlConfigure(off("unknownend"), "commands", -8*d),
		b.engEnd(tw("unknownend", "unknown-1"), 1800, -6*d),
		// multi: setup on Twitch; an earlier Kick stream is another account.
		b.hlConfigure(mT, "commands", -9*d),
		b.engObserve(mK, "enabled", -8*d),
		b.engUse(mK, "alerts", 2, -8*d+10*m, ""),
		b.engEnd(mK, 3600, -8*d+h),
		b.engObserve(mT, "enabled", -2*d),
		b.engUse(mT, "commands", 1, -2*d+5*m, ""),
		b.engEnd(mT, 3600, -2*d+h),
		// lost: alerts and timers on two previous streams each, two current
		// streams without them.
		b.engUse(lp1, "commands", 1, -40*d, ""),
		b.engUse(lp1, "alerts", 1, -40*d+5*m, ""),
		b.engEnd(lp1, 3600, -40*d+h),
		b.engUse(lp2, "commands", 1, -35*d, ""),
		b.engUse(lp2, "timers", 1, -35*d+5*m, ""),
		b.engUse(lp2, "alerts", 1, -35*d+10*m, ""),
		b.engEnd(lp2, 3600, -35*d+h),
		b.engUse(lp3, "timers", 1, -33*d, ""),
		b.engUse(lc1, "commands", 1, -10*d, ""),
		b.engEnd(lc1, 3600, -10*d+h),
		b.engObserve(lc2, "enabled", -5*d),
		b.engEnd(lc2, 3600, -5*d+h),
		// gate: commands left, but only one current stream to compare.
		b.engUse(tw("gate", "gate-p1"), "commands", 1, -40*d, ""),
		b.engUse(tw("gate", "gate-p2"), "commands", 1, -38*d, ""),
		b.engUse(tw("gate", "gate-c1"), "alerts", 1, -10*d, ""),
		// payer: [-20d, -6d) before the payment holds payer-a, offline use
		// and payer-c observed exactly at its start; payer-b's use at the
		// payment itself is excluded.
		b.engUse(pa, "commands", 2, -10*d, ""),
		b.engEnd(pa, 3600, -10*d+h),
		b.engUse(off("payer"), "commands", 1, -19*d, ""),
		b.engUse(pb, "commands", 1, -6*d, ""),
		b.engObserve(pc, "enabled", -20*d),
		// canceler: [-17d, -3d) holds canceler-a; canceler-b is observed at
		// the cancellation itself.
		b.engUse(ca, "commands", 1, -16*d, ""),
		b.engEnd(ca, 3600, -16*d+h),
		b.engObserve(cb, "disabled", -3*d),
		// Ties at the same instant sort by ref; previous-only activity lists.
		b.engUse(off("tie-a"), "commands", 1, -12*h, ""),
		b.engUse(off("tie-b"), "commands", 1, -12*h, ""),
		b.engUse(off("prevonly"), "commands", 1, -45*d, ""),
		// Visible until the opt-out and the erasure.
		b.engObserve(optA, "enabled", -2*h),
		b.engUse(optA, "commands", 5, -30*m, ""),
		b.engUse(erA, "alerts", 1, -40*m, ""),
		// Unattributed activity is never a creator.
		b.engUse(anon, "commands", 1, -h, ""),
		b.engEnd(anon, 600, -30*m),
	})
	storeCommercial(t, s, ctx, testNow,
		b.hlSubscription("payer", "subscription_paid", -6*d, `,"amount_cents":1000`),
		b.hlSubscription("payer", "subscription_paid", -d, `,"amount_cents":1000`),
		b.hlSubscription("renewal", "subscription_paid", -40*d, ""),
		b.hlSubscription("renewal", "subscription_paid", -5*d, ""),
		b.hlSubscription("canceler", "subscription_state", -9*d, `,"status":"canceling"`),
		b.hlSubscription("canceler", "subscription_state", -3*d, `,"status":"ended"`),
		b.hlSubscription("canceler", "subscription_state", -3*d, `,"status":"canceling"`),
		b.hlSubscription("canceler", "subscription_state", -d-h, `,"status":"active"`),
	)
	names := []string{"fresh", "botonly", "used", "during", "pending", "overlapopen", "unknownend", "multi", "lost", "gate",
		"payer", "renewal", "canceler", "tie-a", "tie-b", "prevonly", "optout", "erased"}
	ties := []string{"tie-a", "tie-b"}
	if engRef("tie-b") < engRef("tie-a") {
		ties[0], ties[1] = ties[1], ties[0]
	}
	// Latest qualifying evidence first; the seven-day list keeps only those
	// with evidence in its windows.
	head := append(append([]string{"pending", "overlapopen"}, ties...),
		"during", "payer", "canceler", "multi", "used", "lost", "renewal", "unknownend")
	order := strings.Join(append(head, "fresh", "gate", "prevonly"), ",")
	weekOrder := strings.Join(append(head, "gate"), ",")

	before := hlSnapshot(t, s, ctx, 30)
	if got := hlNames(before, names...); got != "optout,erased,"+order {
		t.Fatalf("before opt-out and erasure: %s", got)
	}
	if c := before.Creators[0]; c.Current.Uses != 5 || c.Current.Streams != 1 {
		t.Fatalf("optout before: %s", hlRowText(c))
	}
	if _, err := setPreferences(ctx, pool, engRef("optout"), preferences{}); err != nil {
		t.Fatal(err)
	}
	if err := s.erase(ctx, engRef("erased")); err != nil {
		t.Fatal(err)
	}

	at := func(d time.Duration) *time.Time { v := testNow.Add(d); return &v }
	str := func(s string) *string { return &s }
	zero := hlPeriod(0, 0, 0, 0, 0, 0, false)
	row := func(c creatorHealthRow) creatorHealthRow {
		if c.FirstStream == "" {
			c.FirstStream = "no_setup"
		}
		if c.Current.Modules == nil {
			c.Current = zero
		}
		if c.Previous.Modules == nil {
			c.Previous = zero
		}
		return c
	}

	out := hlSnapshot(t, s, ctx, 30)
	if !out.Window.From.Equal(testNow.Add(-30*d)) || out.Window.Days != 30 || out.Truncated {
		t.Fatalf("window: %+v truncated %v", out.Window, out.Truncated)
	}
	if got := hlNames(out, names...); got != order {
		t.Fatalf("rows: %s", got)
	}
	checkHealthRows(t, "30 days", out, map[string]creatorHealthRow{
		"fresh": row(creatorHealthRow{SetupAt: at(-10*d + 10*m), SetupModule: str("commands"), FirstStream: "waiting",
			SignupAt: at(-10 * d)}),
		"used": row(creatorHealthRow{Current: hlPeriod(1, 1, 0, 0, 0, 3, true, "commands", 1, "timers", 2),
			LastActiveAt: at(-4*d + 20*m), SetupAt: at(-5 * d), SetupModule: str("timers"),
			FirstStreamAt: at(-4*d - h), FirstStream: "used", SetupUsed: true}),
		"during": row(creatorHealthRow{Current: hlPeriod(2, 1, 0, 1, 0, 1, true, "commands", 1), LastActiveAt: at(-3*d + h),
			SetupAt: at(-3*d + 30*m), SetupModule: str("commands"), FirstStreamAt: at(-d), FirstStream: "disabled"}),
		"pending": row(creatorHealthRow{Current: hlPeriod(1, 0, 1, 0, 0, 0, true), LastActiveAt: at(-h),
			SetupAt: at(-2 * d), SetupModule: str("tts"), FirstStreamAt: at(-h), FirstStream: "pending"}),
		"overlapopen": row(creatorHealthRow{Current: hlPeriod(1, 1, 0, 0, 0, 1, true, "commands", 1), LastActiveAt: at(-3 * h),
			SetupAt: at(-4 * h), SetupModule: str("commands"), FirstStream: "waiting"}),
		"unknownend": row(creatorHealthRow{Current: hlPeriod(1, 0, 0, 0, 1, 0, false), SetupAt: at(-8 * d),
			SetupModule: str("commands"), FirstStreamAt: at(-6*d - 30*m), FirstStream: "unknown"}),
		"multi": row(creatorHealthRow{Current: hlPeriod(2, 2, 0, 0, 0, 3, true, "alerts", 2, "commands", 1),
			LastActiveAt: at(-2*d + 5*m), SetupAt: at(-9 * d), SetupModule: str("commands"),
			FirstStreamAt: at(-2 * d), FirstStream: "used", SetupUsed: true}),
		"lost": row(creatorHealthRow{Current: hlPeriod(2, 1, 1, 0, 0, 1, true, "commands", 1),
			Previous:     hlPeriod(3, 3, 0, 0, 0, 6, true, "alerts", 2, "commands", 2, "timers", 2),
			LastActiveAt: at(-5 * d), LostModules: []string{"alerts", "timers"}}),
		"gate": row(creatorHealthRow{Current: hlPeriod(1, 1, 0, 0, 0, 1, true, "alerts", 1),
			Previous: hlPeriod(2, 2, 0, 0, 0, 2, true, "commands", 2), LastActiveAt: at(-10 * d)}),
		"payer": row(creatorHealthRow{Current: hlPeriod(3, 2, 1, 0, 0, 3, true, "commands", 3), LastActiveAt: at(-6 * d),
			PaidAt: at(-6 * d), BeforePaid: &creatorHealthPeriod{Streams: 2, Used: 1, QuietEnabled: 1, Uses: 2,
				Modules: map[string]int64{"commands": 2}, Active: true}}),
		"renewal": row(creatorHealthRow{}),
		"canceler": row(creatorHealthRow{Current: hlPeriod(2, 1, 0, 1, 0, 1, true, "commands", 1), LastActiveAt: at(-16 * d),
			CancelAt: at(-3 * d), CancelStatus: str("ended"),
			BeforeCancel: &creatorHealthPeriod{Streams: 1, Used: 1, Uses: 1, Modules: map[string]int64{"commands": 1}, Active: true}}),
		"tie-a":    row(creatorHealthRow{Current: hlPeriod(0, 0, 0, 0, 0, 0, true), LastActiveAt: at(-12 * h)}),
		"prevonly": row(creatorHealthRow{Previous: hlPeriod(0, 0, 0, 0, 0, 0, true), LastActiveAt: at(-45 * d)}),
	})
	checkCreatorHealthParity(t, s, ctx, out)

	// Seven days: setups before the window leave, the payment lookback still
	// reaches before the window, and one current stream gates lost modules.
	week := hlSnapshot(t, s, ctx, 7)
	if got := hlNames(week, names...); got != weekOrder {
		t.Fatalf("seven days: %s", got)
	}
	checkHealthRows(t, "7 days", week, map[string]creatorHealthRow{
		"payer": row(creatorHealthRow{Current: hlPeriod(1, 1, 0, 0, 0, 1, true, "commands", 1),
			Previous: hlPeriod(1, 1, 0, 0, 0, 2, true, "commands", 2), LastActiveAt: at(-6 * d), PaidAt: at(-6 * d),
			BeforePaid: &creatorHealthPeriod{Streams: 2, Used: 1, QuietEnabled: 1, Uses: 2,
				Modules: map[string]int64{"commands": 2}, Active: true}}),
		"lost": row(creatorHealthRow{Current: hlPeriod(1, 0, 1, 0, 0, 0, true),
			Previous: hlPeriod(1, 1, 0, 0, 0, 1, true, "commands", 1), LastActiveAt: at(-5 * d)}),
		"multi": row(creatorHealthRow{Current: hlPeriod(1, 1, 0, 0, 0, 1, true, "commands", 1),
			Previous: hlPeriod(1, 1, 0, 0, 0, 2, true, "alerts", 2), LastActiveAt: at(-2*d + 5*m)}),
		"renewal": row(creatorHealthRow{}),
	})
	checkCreatorHealthParity(t, s, ctx, week)

	// A year: the earlier payment is the first observed one, with an empty
	// lookback, and every lost stream is current.
	year := hlSnapshot(t, s, ctx, 365)
	if got := hlNames(year, names...); got != order {
		t.Fatalf("a year: %s", got)
	}
	checkHealthRows(t, "365 days", year, map[string]creatorHealthRow{
		"renewal": row(creatorHealthRow{PaidAt: at(-40 * d), BeforePaid: &creatorHealthPeriod{Modules: map[string]int64{}}}),
		"lost": row(creatorHealthRow{Current: hlPeriod(5, 4, 1, 0, 0, 7, true, "alerts", 2, "commands", 3, "timers", 2),
			LastActiveAt: at(-5 * d)}),
		"prevonly": row(creatorHealthRow{Current: hlPeriod(0, 0, 0, 0, 0, 0, true), LastActiveAt: at(-45 * d)}),
	})
	checkCreatorHealthParity(t, s, ctx, year)
}

// 2,050 creators each configure commands, then stream once with a use;
// every 50th pays during the stream. The list keeps the 2,000 with the
// latest evidence and says so.
func TestStoreCreatorHealthScale(t *testing.T) {
	s, ctx := testStore(t)
	b := &evb{now: testNow}
	const h, m = time.Hour, time.Minute
	const n = maxCreatorHealthRows + 50
	events := make([]string, 0, 4*n)
	var paid []string
	for i := 0; i < n; i++ {
		creator := fmt.Sprintf("hl-scale-%d", i)
		start := -2*h - time.Duration(i)*10*m
		k := engKey{"twitch", creator, "tw-" + creator, "s-" + creator}
		events = append(events, b.hlConfigure(k, "commands", start-30*m), b.engObserve(k, "enabled", start),
			b.engUse(k, "commands", 2, start+10*m, ""), b.engEnd(k, 3600, start+h))
		if i%50 == 0 {
			paid = append(paid, b.hlSubscription(creator, "subscription_paid", start+5*m, ""))
		}
	}
	tick := time.Now()
	engIngest(t, s, ctx, events)
	for len(paid) > 0 {
		k := min(len(paid), 50)
		storeCommercial(t, s, ctx, testNow, paid[:k]...)
		paid = paid[k:]
	}
	ingest := time.Since(tick)
	if _, err := s.pool.Load().Exec(ctx, `ANALYZE growth_events; ANALYZE growth_stream_observations;
        ANALYZE growth_enrollment_events; ANALYZE growth_commercial_events; ANALYZE growth_preferences`); err != nil {
		t.Fatal(err)
	}
	timings := map[int]time.Duration{}
	for _, days := range []int{30, 365} {
		tick = time.Now()
		out := hlSnapshot(t, s, ctx, days)
		timings[days] = time.Since(tick)
		if !out.Truncated || len(out.Creators) != maxCreatorHealthRows {
			t.Fatalf("%d days: truncated %v rows %d", days, out.Truncated, len(out.Creators))
		}
		for i, c := range out.Creators {
			start := -2*h - time.Duration(i)*10*m
			at := func(d time.Duration) *time.Time { v := testNow.Add(d); return &v }
			module := "commands"
			want := creatorHealthRow{
				Current: hlPeriod(1, 1, 0, 0, 0, 2, true, "commands", 2), Previous: hlPeriod(0, 0, 0, 0, 0, 0, false),
				LastActiveAt: at(start + 10*m), SetupAt: at(start - 30*m), SetupModule: &module,
				FirstStreamAt: at(start), FirstStream: "used", SetupUsed: true,
			}
			if i%50 == 0 {
				want.PaidAt = at(start + 5*m)
				before := hlPeriod(1, 0, 1, 0, 0, 0, true)
				want.BeforePaid = &before
			}
			if c.CreatorRef != engRef(fmt.Sprintf("hl-scale-%d", i)) || hlRowText(c) != hlRowText(want) {
				t.Fatalf("%d days row %d:\n got  %s\n want %s", days, i, hlRowText(c), hlRowText(want))
			}
		}
		checkCreatorHealthParity(t, s, ctx, out, 0, 999, maxCreatorHealthRows-1)
	}
	t.Logf("%d creators, %d events: ingest %v, 30-day health %v, 365-day health %v", n, len(events), ingest, timings[30], timings[365])
}

func TestStoreCreatorHealthNextStream(t *testing.T) {
	s, ctx := testStore(t)
	b := evb{now: testNow}
	const h = time.Hour
	quiet := engKey{"twitch", "quiet", "a", "second"}
	overlap := engKey{"twitch", "quiet", "a", "first"}
	other := engKey{"twitch", "other", "b", "third"}
	engIngest(t, s, ctx, []string{
		b.hlConfigure(quiet, "commands", -6*h),
		// No observation before setup. Only the duration tells us it started earlier.
		b.engEnd(overlap, 7200, -5*h),
		b.engObserve(quiet, "enabled", -4*h),
		b.engEnd(quiet, 3600, -3*h),
		b.hlConfigure(other, "commands", -5*h),
		b.engUse(other, "alerts", 3, -2*h, ""),
		b.engEnd(other, 3600, -h),
	})
	storeCommercial(t, s, ctx, testNow, b.hlSubscription("other", "subscription_state", -30*time.Minute, `,"status":"canceling"`))
	report := hlSnapshot(t, s, ctx, 7)
	if len(report.Creators) != 2 {
		t.Fatal("missing outcomes")
	}
	a, q := report.Creators[0], report.Creators[1]
	if a.FirstStream != "used" || a.SetupUsed || a.CancelStatus == nil || *a.CancelStatus != "canceling" || a.BeforeCancel == nil || a.BeforeCancel.Uses != 3 {
		t.Fatal(hlRowText(a))
	}
	if q.FirstStream != "quiet_enabled" || q.SetupUsed || q.FirstStreamAt == nil || !q.FirstStreamAt.Equal(testNow.Add(-4*h)) {
		t.Fatal(hlRowText(q))
	}
}
