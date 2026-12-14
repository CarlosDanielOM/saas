package main

// A creator is active in a period with a successful module use or an
// observed live stream with the bot enabled. Module counts, breadth,
// adoption, signup activation and feature metrics stay real module uses.

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

// observe builds a stream_observed runtime event. plan may be "".
func (b *evb) observe(platform string, channel byte, creator byte, stream byte, state, plan string, d time.Duration) string {
	extra := ""
	if plan != "" {
		extra = fmt.Sprintf(`,"plan_at_use":%q`, plan)
	}
	return fmt.Sprintf(`{"event_id":%q,"occurred_at":%q,"type":"stream_observed","platform":%q,"creator_ref":%q,"channel_ref":%q,"stream_ref":%q,"bot_state":%q%s}`,
		b.id(), b.at(d), platform, ref(creator), ref(channel), ref(stream), state, extra)
}

func TestStoreStreamActivityEcosystemAndSummary(t *testing.T) {
	s, ctx := testStore(t)
	pool := s.pool.Load()
	b := evb{now: testNow}
	const d, h = 24 * time.Hour, time.Hour
	events := mustParse(t, testNow,
		// Creator 1: two accounts, observed on both, one module use: new.
		b.observe("twitch", 'a', '1', 'a', "enabled", "", -2*h),
		b.observe("kick", 'b', '1', 'b', "enabled", "", -3*d),
		b.module("twitch", 'a', "authorized", "commands", '1', -5*d),
		// Creator 2: used TTS in the previous period, only observed now:
		// retained, enabled only, and still a member of the exploring band.
		b.module("twitch", 'c', "authorized", "tts", '2', -40*d),
		b.observe("twitch", 'c', '2', 'c', "enabled", "", -10*d),
		// Creator 3: observed only in the previous period: inactive.
		b.observe("twitch", '3', '3', '3', "enabled", "", -45*d),
		// Creator 4: observed long ago and again now: returning, enabled only.
		b.observe("twitch", 'd', '4', 'd', "enabled", "", -100*d),
		b.observe("twitch", 'd', '4', 'e', "enabled", "", -6*d),
		// Creator 5: disabled or inconclusive observations and a stream end
		// are not activity.
		b.observe("twitch", 'e', '5', '5', "disabled", "", -d),
		b.observe("twitch", 'e', '5', '5', "unknown", "", -d),
		fmt.Sprintf(`{"event_id":%q,"type":"stream_ended","occurred_at":%q,"platform":"twitch","channel_ref":%q,"stream_ref":%q,"creator_ref":%q,"scope":"authorized","stream_seconds":600}`,
			b.id(), b.at(-d), ref('e'), ref('5'), ref('5')),
		// Creator 6 opts out after delivery.
		b.observe("twitch", '6', '6', '6', "enabled", "", -12*h),
		// Unlinked ecosystem activity still counts as a channel.
		b.module("kick", 'f', "ecosystem", "ai", 0, -d),
	)
	if res, err := s.ingest(ctx, events); err != nil || res.Accepted != len(events) {
		t.Fatalf("ingest: %+v %v", res, err)
	}
	if _, err := setPreferences(ctx, pool, ref('6'), preferences{}); err != nil {
		t.Fatal(err)
	}
	out, err := s.ecosystem(ctx, testNow)
	if err != nil {
		t.Fatal(err)
	}
	if out.Active1 != 1 || out.Active7 != 2 || out.Active30 != 3 || out.New != 1 || out.Retained != 1 ||
		out.Returning != 1 || out.Inactive != 1 || out.EnabledOnly != 2 ||
		out.Goal != (ecosystemGoal{Year: 2027, ActiveCreators: 1000, Remaining: 997, Progress: 0.003}) {
		t.Fatalf("creator lifecycle: %+v", out)
	}
	if out.Channels != 5 || out.Authorized != 4 || out.Ecosystem != 1 || out.Uses != 2 {
		t.Fatalf("channels: %+v", out.channelActivity)
	}
	if len(out.Modules) != len(modules) || out.Modules[""] != nil {
		t.Fatalf("observations must not form a module: %v", out.Modules)
	}
	if m := out.Modules["commands"]; m.Active != 1 || m.Adopted != 1 || m.Retained != 0 || m.Lost != 0 ||
		m.Channels != 1 || m.Authorized != 1 || m.Ecosystem != 0 || m.Uses != 1 {
		t.Fatalf("commands: %+v", m)
	}
	if m := out.Modules["tts"]; m.Active != 0 || m.Lost != 1 || m.Channels != 0 || m.Uses != 0 {
		t.Fatalf("tts: %+v", m)
	}
	if m := out.Modules["ai"]; m.Active != 0 || m.Channels != 1 || m.Ecosystem != 1 || m.Uses != 1 {
		t.Fatalf("ai: %+v", m)
	}
	// Band membership is module breadth; retention accepts any activity.
	if m := out.Bands["exploring"]; m.Creators != 1 || m.Previous != 1 || m.Retained != 1 || m.Rate == nil || *m.Rate != 1 {
		t.Fatalf("exploring: %+v", m)
	}
	for _, band := range []string{"adopting", "integrated", "power"} {
		if m := out.Bands[band]; m.Creators != 0 || m.Previous != 0 || m.Rate != nil {
			t.Fatalf("%s: %+v", band, m)
		}
	}
	if len(out.Pairs) != 0 {
		t.Fatalf("pairs: %+v", out.Pairs)
	}
	raw, err := json.Marshal(out)
	if err != nil || strings.Contains(string(raw), "_ref") || strings.Contains(string(raw), ref('6')) ||
		!strings.Contains(string(raw), `"enabled_only_creators":2`) || !strings.Contains(string(raw), `"active_channels":5`) {
		t.Fatalf("invalid aggregate response: %s %v", raw, err)
	}

	sum, err := s.summary(ctx, 30, testNow)
	if err != nil {
		t.Fatal(err)
	}
	if sum.ActiveCreators != 3 || sum.ActiveChannels != 5 || sum.AuthorizedChannels != 4 || sum.EcosystemChannels != 1 ||
		sum.Creators3Plus != 0 || sum.Modules["commands"] != 1 || sum.Modules["ai"] != 1 || sum.Modules["tts"] != 0 ||
		sum.Samples.Events != 3 || sum.Samples.ModuleUsedEvents != 2 || sum.Samples.ModuleActivityTotal != 2 {
		t.Fatalf("summary: %+v", sum)
	}
	if day, err := s.summary(ctx, 1, testNow); err != nil || day.ActiveCreators != 1 || day.ActiveChannels != 2 {
		t.Fatalf("one-day summary: %+v %v", day, err)
	}

	// Re-enabling analytics restores the retained observation.
	if _, err := setPreferences(ctx, pool, ref('6'), preferences{Version: 1, Analytics: true}); err != nil {
		t.Fatal(err)
	}
	out, err = s.ecosystem(ctx, testNow)
	if err != nil {
		t.Fatal(err)
	}
	if out.Active1 != 2 || out.Active30 != 4 || out.New != 2 || out.EnabledOnly != 3 || out.Channels != 6 || out.Authorized != 5 {
		t.Fatalf("restored: %+v", out)
	}
}

func TestStoreStreamActivityRetentionAndInsights(t *testing.T) {
	s, ctx := testStore(t)
	b := evb{now: testNow}
	const d, h = 24 * time.Hour, time.Hour
	events := mustParse(t, testNow,
		// Creator 7 is observed in its D1 window and again yesterday. The
		// D7 window only has a disabled observation.
		b.signup('7', 0, -10*d),
		b.observe("twitch", '7', '7', 'a', "enabled", "", -9*d+h),
		b.observe("twitch", '7', '7', 'b', "disabled", "", -3*d+h),
		b.observe("twitch", '7', '7', 'c', "enabled", "", -d),
		// Creator 8 is observed in its D7 window.
		b.signup('8', 0, -10*d),
		b.observe("kick", '8', '8', '8', "enabled", "", -3*d+h),
		// Creator 9 is reactivated: observed before the previous 30 days.
		b.observe("twitch", '9', '9', 'd', "enabled", "", -90*d),
		b.observe("twitch", '9', '9', 'e', "enabled", "", -d),
		// Creator 3 was observed only in the previous 30 days.
		b.observe("twitch", '3', '3', '3', "enabled", "", -45*d),
	)
	if res, err := s.ingest(ctx, events); err != nil || res.Accepted != len(events) {
		t.Fatalf("ingest: %+v %v", res, err)
	}

	eco, err := s.ecosystem(ctx, testNow)
	if err != nil {
		t.Fatal(err)
	}
	r := eco.Retention
	if r.Signups != 2 || r.D1.Eligible != 2 || r.D1.Returned != 1 || r.D7.Eligible != 2 || r.D7.Returned != 1 ||
		r.D30.Eligible != 0 || r.D30.Returned != 0 || r.D30.Rate != nil || r.D1.Rate == nil || *r.D1.Rate != 0.5 {
		t.Fatalf("usage retention: %+v", r)
	}
	if eco.Active30 != 3 || eco.Inactive != 1 || eco.Returning != 1 || eco.EnabledOnly != 3 || eco.Uses != 0 {
		t.Fatalf("lifecycle: %+v", eco)
	}

	out := insightsSnapshot(t, s, ctx, 30, testNow)
	if out.Signups != 2 {
		t.Fatalf("signups: %d", out.Signups)
	}
	// Strict signup activation stays a module use.
	for _, st := range out.Stages {
		switch st.Stage {
		case "activation", "authorization", "configuration":
			checkStage(t, st, 2, 0, 0, 0, [2]int64{2, 0}, [2]int64{2, 0}, [2]int64{2, 0})
		case "repeat", "expansion":
			checkStage(t, st, 0, 0, 0, 0, [2]int64{}, [2]int64{}, [2]int64{})
		}
	}
	// Returns accept enabled observations; zero breadth is a valid group.
	want := func(key string) insightRetention {
		return segment(key, 2, [2]int64{2, 1}, [2]int64{2, 1}, [2]int64{})
	}
	checkSegments(t, "weeks", out.Weeks, want("2026-11-30"))
	checkSegments(t, "first modules", out.FirstModules, want("none"))
	checkSegments(t, "plans", out.Plans, want("unknown"))
	checkSegments(t, "breadth", out.Breadth, want("0"))
	if len(out.Journeys) != 0 || len(out.Features) != 0 {
		t.Fatalf("module journeys and features: %+v %+v", out.Journeys, out.Features)
	}

	a := out.Activity
	checkInsightRate(t, "weekly", a.Weekly, 1, 1)
	checkInsightRate(t, "monthly", a.Monthly, 1, 0)
	if a.Inactive != 1 || a.Reactivated != 1 || len(a.Streaks) != 2 ||
		a.Streaks[0] != (insightStreak{Weeks: 1, Creators: 2}) || a.Streaks[1] != (insightStreak{Weeks: 2, Creators: 1}) {
		t.Fatalf("activity: %+v", a)
	}

	// Observations of every state are runtime feed receipts, never uses.
	runtime := out.Coverage[2]
	if runtime.Source != "runtime" || runtime.Events != 5 || runtime.PreviousEvents != 1 || runtime.LastAt == nil {
		t.Fatalf("runtime coverage: %+v", runtime)
	}
	for _, m := range out.Modules {
		if m.Uses != 0 || m.LastUseAt != nil {
			t.Fatalf("module coverage: %+v", m)
		}
	}
}

func TestStoreStreamActivityCommercial(t *testing.T) {
	s, ctx := testStore(t)
	b := evb{now: testNow}
	const d = 24 * time.Hour
	free := func(channel byte, module string, creator byte, at time.Duration) string {
		return b.insightUse("twitch", channel, "authorized", module, creator, at, `,"plan_at_use":"free"`)
	}
	runtime := mustParse(t, testNow,
		// Creator 1: only observed, on a known free plan that is newer than
		// the plan on its pack orders. Active free and a frequent buyer.
		b.observe("twitch", '1', '1', '1', "enabled", "free", -2*d),
		// Creator 2: three free modules and an observation: engaged free.
		free('2', "commands", '2', -d), free('2', "timers", '2', -d), free('2', "overlays", '2', -d),
		b.observe("twitch", '2', '2', '2', "enabled", "", -d),
		// Creator 3: observed only in the previous window: at risk.
		b.observe("twitch", '3', '3', '3', "enabled", "", -40*d),
		// Creator 4: observed long ago, uses TTS now: returning.
		b.observe("twitch", '4', '4', '4', "enabled", "", -90*d),
		b.module("twitch", '4', "authorized", "tts", '4', -5*d),
		// Creator 5: observed in the previous window, uses TTS now.
		b.observe("twitch", '5', '5', '5', "enabled", "", -45*d),
		b.module("twitch", '5', "authorized", "tts", '5', -3*d),
		// Creator 6: first activity is one module now: new exploring.
		b.module("twitch", '6', "authorized", "commands", '6', -d),
		// Creator 7: one module now, but an earlier observation means this
		// is not first activity.
		b.observe("twitch", '7', '7', '7', "enabled", "", -40*d),
		b.module("twitch", '7', "authorized", "commands", '7', -d),
		// Creator 8: pays, used TTS before, only observed now. Active, not
		// at risk; feature retention still needs a current module use.
		b.module("twitch", '8', "authorized", "tts", '8', -40*d),
		b.observe("twitch", '8', '8', '8', "enabled", "pro", -d),
		// A disabled observation never makes a creator active.
		b.observe("twitch", '9', '9', '9', "disabled", "free", -d),
	)
	if res, err := s.ingest(ctx, runtime); err != nil || res.Accepted != len(runtime) {
		t.Fatalf("ingest: %+v %v", res, err)
	}
	storeCommercial(t, s, ctx, testNow,
		b.commercial('1', "pack_paid", "premium", -20*d, `,"amount_cents":500`),
		b.commercial('1', "pack_paid", "premium", -10*d, `,"amount_cents":500`),
		b.subscription('8', '8', "pro", "", "monthly", -10*d, `,"amount_cents":2500`))
	r := commercialSnapshot(t, s, ctx, testNow)
	if r.Segments != (commercialSegments{NewExploring: 1, ActiveFree: 2, EngagedFree: 1, Paying: 1, FrequentBuyers: 1, AtRisk: 1, Returning: 1}) {
		t.Errorf("segments: %+v", r.Segments)
	}
	features := map[string]commercialFeature{}
	for _, f := range r.Features {
		features[f.Feature] = f
	}
	tts, commands := features["tts"], features["commands"]
	if len(features) != 4 || features["timers"].Creators != 1 || features["overlays"].Creators != 1 ||
		commands.Creators != 3 || commands.Uses != 3 || commands.PreviousCreators != 0 ||
		tts.Creators != 2 || tts.Uses != 2 || tts.PreviousCreators != 1 || tts.RetainedCreators != 0 || tts.PaidCreators != 0 {
		t.Errorf("features: %+v", r.Features)
	}
	checkCommercialValue(t, "tts retention", tts.RetentionRate, 0)
}

func TestStoreStreamActivityLinkedEcosystem(t *testing.T) {
	s, ctx := testStore(t)
	b := evb{now: testNow}
	const d = 24 * time.Hour
	events := mustParse(t, testNow, b.signup('1', 0, -8*d),
		b.insightUse("twitch", '1', "ecosystem", "commands", '1', -8*d, ""),
		b.insightUse("twitch", '1', "ecosystem", "commands", '1', -7*d, ""))
	if _, err := s.ingest(ctx, events); err != nil {
		t.Fatal(err)
	}
	out := insightsSnapshot(t, s, ctx, 30, testNow)
	checkInsightRate(t, "weekly", out.Activity.Weekly, 1, 1)
	checkInsightRate(t, "D1", out.Weeks[0].D1, 1, 1)
}
