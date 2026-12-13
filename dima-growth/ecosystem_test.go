package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func (f *fakeStore) ecosystem(_ context.Context, now time.Time) (*ecosystemReport, error) {
	return &ecosystemReport{Window: summaryWindow{To: now}, Active30: 3}, f.readyErr
}

func TestEcosystemRoute(t *testing.T) {
	f := &fakeStore{}
	_, h := newTestServer(f)
	const path = "/v1/ecosystem"
	for _, tc := range []struct {
		key, query, payload string
		code                int
	}{
		{"", "", "", 401}, {testIngestKey, "", "", 401}, {testReadKey, "?days=30", "", 400},
		{testReadKey, "?creator_ref=x", "", 400}, {testReadKey, "", "{}", 400}, {testReadKey, "", "", 200},
	} {
		w := do(h, "GET", path+tc.query, "Bearer "+tc.key, "", []byte(tc.payload))
		if w.Code != tc.code || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("status %d: %s", w.Code, w.Body)
		}
		if w.Code == 200 {
			var out ecosystemReport
			if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out.Active30 != 3 || !out.Window.To.Equal(testNow) {
				t.Fatalf("response: %v %v", out, err)
			}
		}
	}
	r := httptest.NewRequest("GET", path, nil)
	r.Header.Set("Authorization", "Bearer "+testReadKey)
	r.Header.Set("X-Creator-Ref", ref('1'))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 400 {
		t.Fatalf("accepted creator filter: %d", w.Code)
	}
	f.readyErr = errNotReady
	if w := do(h, "GET", path, "Bearer "+testReadKey, "", nil); w.Code != 503 {
		t.Fatalf("not ready: %d", w.Code)
	}
}

func TestStoreEcosystemAdoption(t *testing.T) {
	s, ctx := testStore(t)
	b := evb{now: testNow}
	const day = 24 * time.Hour
	events := []string{
		// First creator keeps using commands, drops TTS, moves to exploring.
		b.module("twitch", 'a', "authorized", "commands", '1', -60*day),
		b.module("twitch", 'a', "authorized", "tts", '1', -30*day-time.Microsecond),
		b.module("twitch", 'a', "authorized", "commands", '1', -day),
		b.module("kick", 'a', "authorized", "commands", '1', 0),
		// Another member of the previous pair goes inactive.
		b.module("twitch", 'b', "authorized", "commands", '2', -31*day),
		b.module("twitch", 'b', "authorized", "tts", '2', -32*day),
		// Creator 3 skipped the prior window. Activity starts exactly 30 days ago.
		b.module("twitch", 'c', "authorized", "tts", '3', -60*day-time.Microsecond),
		b.module("twitch", 'c', "authorized", "commands", '3', -30*day),
		b.module("twitch", 'c', "authorized", "tts", '3', -7*day),
		b.module("twitch", 'c', "authorized", "tts", '3', -7*day),
		// Unlinked channels, including overlap with authorized scope.
		b.module("twitch", 'a', "ecosystem", "commands", 0, -day),
		b.module("twitch", 'f', "ecosystem", "ai", 0, -day),
		b.configure('6', "kick", 'a', "ai", -day),
		b.configure('6', "kick", 'a', "ai", -day),
		b.metric("ai", "tokens", 1000000000, '6', -day),
		b.metric("ai", "tokens", 1000000000, '6', -day),
		b.metric("ai", "tokens", 1000000000, 0, -day),
		b.metric("ai", "tokens", 1, 0, time.Minute),
		b.module("kick", 'f', "ecosystem", "pets", '7', time.Minute),
	}
	for i, module := range []string{"commands", "tts", "timers", "overlays", "pets", "ai"} {
		if i < 4 {
			events = append(events, b.module("twitch", 'd', "authorized", module, '4', -2*day))
		}
		events = append(events, b.module("twitch", 'e', "authorized", module, '5', -15*day))
	}
	if _, err := s.ingest(ctx, mustParse(t, testNow, events...)); err != nil {
		t.Fatal(err)
	}
	out, err := s.ecosystem(ctx, testNow)
	if err != nil {
		t.Fatal(err)
	}
	if out.Active1 != 1 || out.Active7 != 3 || out.Active30 != 4 ||
		out.New != 2 || out.Retained != 1 || out.Returning != 1 || out.Inactive != 1 ||
		out.Goal != (ecosystemGoal{Year: 2027, ActiveCreators: 1000, Remaining: 996, Progress: 0.004}) {
		t.Fatalf("creator lifecycle: %+v", out)
	}
	if out.Channels != 6 || out.Authorized != 5 || out.Ecosystem != 2 || out.Uses != 17 ||
		out.Configured != 2 || out.Modules["ai"].Configured != 2 || out.Metrics["ai"]["tokens"] != 3000000000 {
		t.Fatalf("channels: %+v metrics: %+v", out.channelActivity, out.Metrics)
	}
	if m := out.Modules["commands"]; m.Active != 4 || m.Adopted != 3 || m.Retained != 1 || m.Lost != 1 ||
		m.Channels != 5 || m.Authorized != 5 || m.Ecosystem != 1 || m.Uses != 6 {
		t.Fatalf("commands: %+v", m)
	}
	if m := out.Modules["tts"]; m.Active != 3 || m.Adopted != 3 || m.Retained != 0 || m.Lost != 2 || m.Uses != 4 {
		t.Fatalf("tts: %+v", m)
	}
	for _, band := range []string{"exploring", "adopting", "integrated", "power"} {
		m := out.Bands[band]
		if m == nil || m.Creators != 1 || (band != "adopting" && m.Rate != nil) {
			t.Fatalf("%s: %+v", band, m)
		}
	}
	if m := out.Bands["adopting"]; m.Previous != 2 || m.Retained != 1 || m.Rate == nil || *m.Rate != 0.5 {
		t.Fatalf("adopting: %+v", m)
	}
	found := false
	for _, p := range out.Pairs {
		if p.Modules == [2]string{"commands", "tts"} {
			found = p.Creators == 3 && p.Previous == 2 && p.Retained == 1 && p.Rate != nil && *p.Rate == 0.5
		}
	}
	if len(out.Pairs) != 15 || !found {
		t.Fatalf("pairs: %+v", out.Pairs)
	}
	raw, err := json.Marshal(out)
	if err != nil || strings.Contains(string(raw), "_ref") || strings.Contains(string(raw), ref('1')) || strings.Contains(string(raw), ref('f')) ||
		!strings.Contains(string(raw), `"active_channels":6`) || !strings.Contains(string(raw), `"rate":0.5`) {
		t.Fatalf("invalid aggregate response: %s %v", raw, err)
	}
	sum, err := s.summary(ctx, 30, testNow)
	if err != nil || sum.ActiveCreators != out.Active30 || sum.ActiveChannels != out.Channels || sum.Samples.ModuleActivityTotal != out.Uses {
		t.Fatalf("summary disagrees: %+v %v", sum, err)
	}
}

func TestStoreEcosystemRetention(t *testing.T) {
	s, ctx := testStore(t)
	b := evb{now: testNow}
	const day = 24 * time.Hour
	events := mustParse(t, testNow,
		b.signup('1', 0, -91*day), b.signup('1', 0, -day),
		b.signup('2', 0, -365*day), b.signup('3', 0, -365*day-time.Microsecond), b.signup('3', 0, -2*day),
		b.signup('4', 0, -8*day), b.signup('5', 0, -2*day+time.Microsecond),
		b.module("twitch", 'a', "authorized", "pets", '1', -90*day),
		b.module("twitch", 'a', "authorized", "pets", '1', -90*day+time.Hour),
		b.module("twitch", 'a', "authorized", "pets", '1', -84*day-time.Microsecond),
		b.module("twitch", 'a', "authorized", "pets", '1', -60*day-time.Microsecond),
		b.module("twitch", 'a', "authorized", "pets", '1', -time.Microsecond),
		b.module("kick", 'a', "ecosystem", "alerts", '2', -363*day), // excluded D1 upper bound
		b.module("kick", 'a', "ecosystem", "alerts", '2', -358*day),
		b.module("kick", 'a', "ecosystem", "alerts", '2', -274*day), // excluded D90 upper bound
		b.module("twitch", 'a', "authorized", "tts", '4', -day),
		b.module("twitch", 'a', "authorized", "tts", '5', 0), // incomplete D1
		b.dashboard('1', -84*day), b.metric("pets", "sessions", 1, '1', -84*day),
		b.configure('2', "twitch", 'a', "tts", -335*day))
	if _, err := s.ingest(ctx, events); err != nil {
		t.Fatal(err)
	}
	out, err := s.ecosystem(ctx, testNow)
	if err != nil {
		t.Fatal(err)
	}
	r := out.Retention
	if r.Signups != 4 || r.Days != 365 {
		t.Fatal(r)
	}
	for _, tc := range []struct {
		window             returnWindow
		day                int
		eligible, returned int64
		rate               float64
	}{
		{r.D1, 1, 3, 1, 0.3333}, {r.D7, 7, 3, 2, 0.6667}, {r.D30, 30, 2, 1, 0.5}, {r.D90, 90, 2, 1, 0.5},
	} {
		w := tc.window
		if w.FromHourInclusive != tc.day*24 || w.ToHourExclusive != (tc.day+1)*24 ||
			w.Eligible != tc.eligible || w.Returned != tc.returned || w.Incomplete != r.Signups-w.Eligible || w.Rate == nil || *w.Rate != tc.rate {
			t.Errorf("D%d: %+v", tc.day, w)
		}
	}
}

func TestStoreEcosystemAndWrapStreams(t *testing.T) {
	s, ctx := testStore(t)
	b := evb{now: testNow}
	const day = 24 * time.Hour
	withStream := func(module string, stream byte, extra string, d time.Duration) string {
		return strings.TrimSuffix(b.module("twitch", 'a', "authorized", module, '1', d), "}") + fmt.Sprintf(`,"stream_ref":%q%s}`, ref(stream), extra)
	}
	end := func(stream byte, seconds int) string {
		return fmt.Sprintf(`{"event_id":%q,"type":"stream_ended","occurred_at":%q,"platform":"twitch","channel_ref":%q,"stream_ref":%q,"creator_ref":%q,"scope":"authorized","stream_seconds":%d}`, b.id(), b.at(0), ref('a'), ref(stream), ref('1'), seconds)
	}
	events := mustParse(t, testNow,
		withStream("commands", 'b', `,"count":3,"command_kind":"built_in"`, -16*day),
		withStream("commands", 'b', `,"command_kind":"custom"`, -day),
		withStream("tts", 'b', `,"voice_tier":"standard","tts_characters":18,"credits_spent":4`, -day),
		withStream("moderation", 'c', `,"action":"ban","initiator":"automatic","reason":"spam","outcome":"applied"`, -day),
		end('b', 900), end('d', 300),
		b.metric("tts", "characters", 6, '1', 0), b.metric("pets", "sessions", 1, '1', 0),
		b.metric("tts", "characters", 3, '2', 0), b.metric("tts", "characters", 2, 0, 0),
		b.metric("tts", "characters", 99, '1', -365*day))
	for range 2 {
		if _, err := s.ingest(ctx, events); err != nil {
			t.Fatal(err)
		}
	}
	eco, err := s.ecosystem(ctx, testNow)
	if err != nil {
		t.Fatal(err)
	}
	start, through, _ := wrapWindow(testNow, testNow.Year())
	w, err := readWrap(ctx, s.pool.Load(), ref('1'), testNow.Year(), start, through)
	if err != nil {
		t.Fatal(err)
	}
	want := streamTotals{Identified: 3, Closed: 2, Seconds: 1200, ModulesTotal: 3, ModulesAverage: 1, ModulesMax: 2}
	if eco.Streams != want || w.StreamSummary != want || w.Streams != 3 || eco.Uses != 6 || w.Total != 6 ||
		w.DistinctModules != 3 || w.PeakMonth != "2026-11" || w.PeakMonthUses != 3 ||
		eco.Metrics["tts"]["characters"] != 11 || w.Metrics["tts"]["characters"] != 6 || w.Metrics["pets"]["sessions"] != 1 {
		t.Fatalf("ecosystem %+v wrap %+v", eco, w)
	}
	for _, m := range []measurements{w.Measurements, eco.Measurements} {
		if m.Commands["built_in"] != 3 || m.Commands["custom"] != 1 || m.TTSCharacters != 18 ||
			m.TTSCredits != 4 || m.Voices["standard"] != 1 || len(m.Moderation) != 1 || m.Moderation[0].Reason != "spam" || m.StreamSeconds != 1200 {
			t.Fatal(m)
		}
	}
	onlyMetrics, err := readWrap(ctx, s.pool.Load(), ref('2'), testNow.Year(), start, through)
	if err != nil || onlyMetrics.Metrics["tts"]["characters"] != 3 || onlyMetrics.DistinctModules != 0 || onlyMetrics.PeakMonth != "" || onlyMetrics.Streams != 0 {
		t.Fatalf("metrics-only recap: %+v %v", onlyMetrics, err)
	}
}
