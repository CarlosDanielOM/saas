package main

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func (b *evb) metric(module, metric string, value int, creator byte, d time.Duration) string {
	extra := ""
	if creator != 0 {
		extra = fmt.Sprintf(`,"creator_ref":%q,"stream_ref":%q`, ref(creator), ref('f'))
	}
	return fmt.Sprintf(`{"event_id":%q,"type":"module_metric","occurred_at":%q,"platform":"twitch","channel_ref":%q,"scope":"ecosystem","module":%q,"metric":%q,"value":%d%s}`,
		b.id(), b.at(d), ref('c'), module, metric, value, extra)
}

func TestMetricContract(t *testing.T) {
	b := evb{now: testNow}
	want := map[string][]string{
		"commands": {"created", "enabled"}, "timers": {"active"}, "overlays": {"connected", "component", "active_seconds"},
		"triggers": {"activated", "actions"}, "tts": {"credits", "characters"}, "ai": {"requests", "credits", "tokens"},
		"pets": {"sessions", "interactions", "active_seconds"}, "alerts": {"delivered"},
	}
	all := set("unknown", "private text", "Credits", "")
	for _, names := range want {
		for _, name := range names {
			all[name] = true
		}
	}
	for module := range modules {
		allowed := set(want[module]...)
		for metric := range all {
			raw := b.metric(module, metric, 1, 0, 0)
			events, err := parseEvents(body(raw), testNow)
			if allowed[metric] {
				if err != nil || events[0].Metric != metric || events[0].Value != 1 || events[0].Count != 0 {
					t.Fatalf("%s/%s: %v %v", module, metric, events, err)
				}
			} else if err == nil || strings.Contains(err.Error(), "private text") {
				t.Fatalf("invalid pair %s/%s: %v", module, metric, err)
			}
		}
	}

	raw := b.metric("ai", "tokens", 1000000000, '1', 0)
	e := mustParse(t, testNow, raw)[0]
	if e.Value != 1000000000 || e.CreatorRef != ref('1') || e.StreamRef != ref('f') {
		t.Fatal(e)
	}
	for _, value := range []string{"0", "-1", "1.0", "1e3", "1000000001", "99999999999999999999", `"1"`, "null", "false", "[]", "{}"} {
		if _, err := parseEvents(body(strings.Replace(raw, "1000000000", value, 1)), testNow); err == nil {
			t.Errorf("accepted value %s", value)
		}
	}
	for _, field := range []string{`"metric":"tokens"`, `"value":1`, `"count":2`, `"tts_characters":8`, `"source":"direct"`, `"credits_spent":1`, `"input_origin":"unknown"`} {
		if _, err := parseEvents(body(strings.TrimSuffix(raw, "}")+","+field+"}"), testNow); err == nil {
			t.Errorf("accepted extra field %s", field)
		}
	}
	for _, part := range []string{`,"module":"ai"`, `,"metric":"tokens"`, `,"value":1000000000`, `,"scope":"ecosystem"`, `,"platform":"twitch"`, `,"channel_ref":"` + ref('c') + `"`} {
		if _, err := parseEvents(body(strings.Replace(raw, part, "", 1)), testNow); err == nil {
			t.Errorf("accepted missing field %s", part)
		}
	}
	if _, err := parseEvents(body(strings.Replace(raw, "module_metric", "module_used", 1)), testNow); err == nil {
		t.Error("accepted metric fields on a module use")
	}
	store := &fakeStore{}
	s := newServer(config{IngestKey: testIngestKey, ReadKey: testReadKey, ProductKey: ref('a'), BusinessKey: ref('b')}, store)
	s.now = func() time.Time { return testNow }
	h := s.routes()
	for _, tc := range []struct {
		path, key string
		code      int
	}{
		{"/v1/product-events", ref('a'), 400}, {"/v1/business-events", ref('b'), 400},
		{"/v1/events", testReadKey, 401}, {"/v1/events", testIngestKey, 200},
	} {
		w := do(h, "POST", tc.path, "Bearer "+tc.key, "application/json", body(raw))
		if w.Code != tc.code {
			t.Fatalf("%s: %d", tc.path, w.Code)
		}
	}
	if len(store.got) != 1 || store.got[0] != e {
		t.Fatal("wrong event reached store")
	}
}

func TestStoreMetricClaims(t *testing.T) {
	s, ctx := testStore(t)
	b := evb{now: testNow}
	raw := b.metric("ai", "tokens", 11, '1', 0)
	dashboard := b.dashboard('1', 0)
	use := b.module("kick", '2', "authorized", "commands", '1', 0)
	events := mustParse(t, testNow, raw, dashboard, use, raw)
	if res, err := s.ingest(ctx, events); err != nil || res.Accepted != 3 || res.Deduplicated != 1 {
		t.Fatal(res, err)
	}
	if err := applySchema(ctx, s.pool.Load()); err != nil {
		t.Fatal(err)
	}
	if res, err := s.ingest(ctx, events); err != nil || res.Deduplicated != 4 {
		t.Fatal(res, err)
	}
	for _, collision := range []string{
		strings.Replace(raw, "tokens", "requests", 1),
		strings.Replace(raw, `"value":11`, `"value":12`, 1),
		strings.Replace(raw, events[0].ID, events[1].ID, 1),
		strings.Replace(raw, events[0].ID, events[2].ID, 1),
		strings.Replace(dashboard, events[1].ID, events[0].ID, 1),
		strings.Replace(use, events[2].ID, events[0].ID, 1),
	} {
		fresh := b.metric("timers", "active", 1, 0, 0)
		_, err := s.ingest(ctx, mustParse(t, testNow, fresh, collision))
		var conflict *conflictError
		if !errors.As(err, &conflict) || conflict.Index != 1 {
			t.Fatalf("expected conflict: %v", err)
		}
		if res, err := s.ingest(ctx, mustParse(t, testNow, fresh)); err != nil || res.Accepted != 1 {
			t.Fatalf("batch not atomic: %+v %v", res, err)
		}
	}
	// The metric and enrollment writers must serialize across connections.
	pair := mustParse(t, testNow, b.dashboard('2', 0), b.metric("triggers", "activated", 2, 0, 0))
	pair[1].ID = pair[0].ID
	results := make(chan error, 2)
	for i := range pair {
		go func() {
			_, err := s.ingest(ctx, pair[i:i+1])
			results <- err
		}()
	}
	a, c := <-results, <-results
	var conflict *conflictError
	if !(a == nil && errors.As(c, &conflict) || c == nil && errors.As(a, &conflict)) {
		t.Fatalf("concurrent claims: %v %v", a, c)
	}
}

func TestStoreMetricPrivacy(t *testing.T) {
	s, ctx := testStore(t)
	pool := s.pool.Load()
	creator := ref('1')
	p, err := setPreferences(ctx, pool, creator, preferences{Analytics: true, Wrapped: true, Same: true, Cross: true, Personalization: true})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	b := evb{now: now}
	events := mustParse(t, now, b.metric("ai", "tokens", 33, '1', 0), b.metric("ai", "tokens", 7, 0, 0),
		b.module("twitch", 'c', "authorized", "ai", '1', 0), b.configure('1', "twitch", 'c', "ai", 0), b.signup('1', 0, 0))
	if _, err := s.ingest(ctx, events); err != nil {
		t.Fatal(err)
	}
	report, err := provenance(ctx, pool, events[0].ID, false, now)
	if err != nil || report.OfferRule != "runtime_excluded" || len(report.Fields) != 5 ||
		len(report.Fields["metric"].Uses) != 2 || len(report.Fields["value"].Uses) != 2 || report.Trigger != "twitch" {
		t.Fatalf("provenance %+v %v", report, err)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM growth_signals`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("runtime metric in signals: %d %v", n, err)
	}
	start, end, _ := wrapWindow(now, now.Year())
	p, err = setPreferences(ctx, pool, creator, preferences{Version: p.Version, Analytics: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := readWrap(ctx, pool, creator, now.Year(), start, end); !errors.Is(err, errWrapDisabled) {
		t.Fatalf("wrap-only opt out: %v", err)
	}
	if eco, err := s.ecosystem(ctx, now); err != nil || eco.Metrics["ai"]["tokens"] != 40 {
		t.Fatalf("wrap preference changed analytics: %+v %v", eco, err)
	}
	blocked := func(wantRows int) {
		t.Helper()
		var conflict *conflictError
		if _, err := s.ingest(ctx, events[:1]); !errors.As(err, &conflict) {
			t.Fatalf("metric replay allowed: %v", err)
		}
		if _, err := provenance(ctx, pool, events[0].ID, false, now); !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("provenance visible: %v", err)
		}
		if eco, err := s.ecosystem(ctx, now); err != nil || eco.Metrics["ai"]["tokens"] != 7 || eco.Active30 != 0 || eco.Configured != 0 || eco.Retention.Signups != 0 {
			t.Fatalf("creator visible: %+v %v", eco, err)
		}
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM growth_module_metrics`).Scan(&n); err != nil || n != wantRows {
			t.Fatalf("rows: %d %v", n, err)
		}
	}
	if _, err := setPreferences(ctx, pool, creator, preferences{Version: p.Version}); err != nil {
		t.Fatal(err)
	}
	blocked(2)
	if err := s.erase(ctx, creator); err != nil {
		t.Fatal(err)
	}
	blocked(1)
	later := now.AddDate(6, 0, 0)
	if _, err := provenance(ctx, pool, events[1].ID, false, later); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("expired metric visible: %v", err)
	}
	if _, err := s.cleanup(ctx, later); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM growth_module_metrics`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("expired metrics: %d %v", n, err)
	}
}
