package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"
)

func (f *fakeStore) creators(_ context.Context, days int, _ time.Time) (*creatorsReport, error) {
	f.days = days
	if f.readyErr != nil {
		return nil, f.readyErr
	}
	at := testNow.Add(-time.Hour)
	cost := 0.25
	return &creatorsReport{
		Window: engagementWindow{From: testNow.Add(-time.Duration(days) * 24 * time.Hour), To: testNow, Days: days},
		Creators: []creatorRow{{
			CreatorRef: ref('c'), Active: true, LastActiveAt: &at, Streams: 1, Used: 1, Seconds: 60, LongestStreak: 1,
			Uses: 3, Modules: map[string]int64{"commands": 3}, LiveModules: map[string]int64{"commands": 2},
			Credits: 10, CostUSD: &cost,
		}},
	}, nil
}

// creatorlessStore embeds only the backend interface, so it lacks creators.
type creatorlessStore struct{ backend }

var creatorRowKeys = []string{"creator_ref", "active", "previous", "enabled_only", "last_active_at", "streams", "used",
	"quiet_enabled", "disabled", "unknown", "seconds", "longest_streak", "uses", "modules", "live_modules", "credits",
	"cost_usd", "missing_costs"}

func TestCreatorsEndpoint(t *testing.T) {
	f := &fakeStore{}
	cfg := config{ReadKey: testReadKey, IngestKey: testIngestKey, ProductKey: ref('a'), BusinessKey: ref('b'),
		PreferencesKey: ref('d'), SignalsKey: ref('e'), EraseKey: ref('f')}
	s := newServer(cfg, f)
	s.now = func() time.Time { return testNow }
	h := s.routes()
	const path = "/v1/creators"
	read := "Bearer " + testReadKey
	for _, tc := range []struct {
		method, target, auth string
		headers              map[string]string
		body                 string
		code, days           int
	}{
		{"GET", path, "", nil, "", 401, 0},
		{"GET", path, "Bearer " + testIngestKey, nil, "", 401, 0},
		{"GET", path, "Bearer " + cfg.ProductKey, nil, "", 401, 0},
		{"GET", path, "Bearer " + cfg.BusinessKey, nil, "", 401, 0},
		{"GET", path, "Bearer " + cfg.PreferencesKey, nil, "", 401, 0},
		{"GET", path, "Bearer " + cfg.SignalsKey, nil, "", 401, 0},
		{"GET", path, "Bearer " + cfg.EraseKey, nil, "", 401, 0},
		{"GET", path + "?days=7", "Bearer " + testIngestKey, nil, "", 401, 0},
		{"GET", path, read, nil, "", 200, 30},
		{"GET", path + "?days=7", read, nil, "", 200, 7},
		{"GET", path + "?days=30", read, nil, "", 200, 30},
		{"GET", path + "?days=90", read, nil, "", 200, 90},
		{"GET", path + "?days=365", read, nil, "", 200, 365},
		{"GET", path + "?days=14", read, nil, "", 400, 0},
		{"GET", path + "?days=0", read, nil, "", 400, 0},
		{"GET", path + "?days=007", read, nil, "", 400, 0},
		{"GET", path + "?days=", read, nil, "", 400, 0},
		{"GET", path + "?days=30&", read, nil, "", 400, 0},
		{"GET", path + "?days=7&days=30", read, nil, "", 400, 0},
		{"GET", path + "?days=30&limit=1", read, nil, "", 400, 0},
		{"GET", path + "?creator_ref=" + ref('c'), read, nil, "", 400, 0},
		{"GET", path, read, map[string]string{"X-Creator-Ref": ref('c')}, "", 400, 0},
		{"GET", path, read, map[string]string{"X-Creator-Ref": ""}, "", 400, 0},
		{"GET", path, read, map[string]string{"X-Event-ID": hexOf('1', 32)}, "", 400, 0},
		{"GET", path, read, nil, `{"days":7}`, 400, 0},
		{"POST", path, read, nil, "", 405, 0},
		{"DELETE", path, read, nil, "", 405, 0},
		{"GET", path + "/" + ref('c'), read, nil, "", 404, 0},
	} {
		r := httptest.NewRequest(tc.method, tc.target, strings.NewReader(tc.body))
		if tc.auth != "" {
			r.Header.Set("Authorization", tc.auth)
		}
		for k, v := range tc.headers {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		f.days = 0
		h.ServeHTTP(w, r)
		if w.Code != tc.code || f.days != tc.days {
			t.Fatalf("%s %s: got %d days=%d, want %d days=%d: %s", tc.method, tc.target, w.Code, f.days, tc.code, tc.days, w.Body)
		}
		if tc.code == 401 && w.Header().Get("WWW-Authenticate") == "" {
			t.Errorf("%s: no bearer challenge", tc.target)
		}
		if tc.code != 200 {
			continue
		}
		if w.Header().Get("Cache-Control") != "no-store" || !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") {
			t.Fatalf("headers: %v", w.Header())
		}
		var doc map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &doc); err != nil {
			t.Fatal(err)
		}
		assertKeys(t, "report", doc, "window", "truncated", "creators")
		assertKeys(t, "window", doc["window"], "days", "from", "to")
		list, _ := doc["creators"].([]any)
		if len(list) != 1 {
			t.Fatalf("creators: %s", w.Body)
		}
		assertKeys(t, "row", list[0], creatorRowKeys...)
		if row := list[0].(map[string]any); row["cost_usd"] != 0.25 || row["missing_costs"] != float64(0) ||
			row["last_active_at"] != "2026-12-13T11:00:00Z" {
			t.Errorf("row encoding: %s", w.Body)
		}
	}

	f.readyErr = errors.New("private detail " + ref('c'))
	if w := do(h, http.MethodGet, path, read, "", nil); w.Code != 503 ||
		strings.Contains(w.Body.String(), "private detail") || strings.Contains(w.Body.String(), ref('c')) {
		t.Fatalf("unsafe outage response: %d %s", w.Code, w.Body)
	}

	// A backend without the report answers 503 without touching storage.
	plain := newServer(cfg, creatorlessStore{&fakeStore{}})
	if w := do(plain.routes(), http.MethodGet, path, read, "", nil); w.Code != 503 {
		t.Fatalf("missing store: %d %s", w.Code, w.Body)
	}
	if w := do(plain.routes(), http.MethodGet, path+"?days=14", read, "", nil); w.Code != 400 {
		t.Fatalf("validation precedes the store check: %d", w.Code)
	}
}

func TestCreatorStreamsQuery(t *testing.T) {
	if errCreatorStreams != nil {
		t.Fatal(errCreatorStreams)
	}
	q := creatorStreamsSQL
	if strings.Contains(q, "{{") || strings.Count(strings.TrimSuffix(q, creatorStreamsTail), creatorFilter) != 4 || strings.Contains(q, creatorProjectionCut) ||
		strings.Contains(q, "'grp', t.grp") || !strings.HasSuffix(q, creatorStreamsTail) ||
		!strings.Contains(q, "SELECT grp, kind, creator_ref, min(lo) AS lo, max(hi) AS hi") {
		t.Fatal("creator statement does not reuse engagement's CTEs as expected")
	}
	// The merged statement must define each CTE once.
	names := regexp.MustCompile(`(?m)(?:^WITH|^\),|^,)\s+(\w+) AS (?:MATERIALIZED )?\(`).FindAllStringSubmatch(q, -1)
	seen := map[string]bool{}
	for _, m := range names {
		if seen[m[1]] {
			t.Errorf("CTE %s defined twice", m[1])
		}
		seen[m[1]] = true
	}
	for _, name := range []string{"ends", "module_rows", "streams", "sequenced", "merged", "creator_states", "creator_seconds",
		"creator_streaks", "creator_modules", "creator_uses", "creator_credits"} {
		if !seen[name] {
			t.Errorf("CTE %s missing from %v", name, seen)
		}
	}
	// The aggregate statement keeps its own filter and projection.
	all, args := engagementQuery(testNow, testNow, "")
	if !strings.Contains(all, "'grp', t.grp") || strings.Contains(all, "creator_states") || len(args) != 2 {
		t.Error("engagement aggregate changed")
	}
	for _, base := range []string{
		strings.Replace(engagementSQL, creatorProjectionCut, "-- moved", 1),
		engagementSQL + "\n" + creatorProjectionCut,
		strings.Replace(engagementSQL, creatorFilterMarker, "", 1),
	} {
		if _, err := buildCreatorStreams(base); err == nil {
			t.Error("a changed engagement statement was accepted")
		}
	}
}

func TestCreatorsArguments(t *testing.T) {
	s := &pgStore{}
	var invalidErr *validationError
	for _, days := range []int{0, -1, maxEngagementDays + 1} {
		if _, err := s.creators(context.Background(), days, testNow); !errors.As(err, &invalidErr) {
			t.Errorf("days %d: %v", days, err)
		}
	}
	if _, err := s.creators(context.Background(), 30, testNow); !errors.Is(err, errNotReady) {
		t.Errorf("no pool: %v", err)
	}
}

func TestCreatorsFinish(t *testing.T) {
	out := &creatorsReport{Creators: []creatorRow{{
		Modules:     map[string]int64{"commands": 2, "secret": 5, "alerts": 0, "tts": -1},
		LiveModules: nil,
	}}}
	out.finish()
	c := out.Creators[0]
	if len(c.Modules) != 1 || c.Modules["commands"] != 2 || c.LiveModules == nil || len(c.LiveModules) != 0 {
		t.Fatalf("finish: %+v", c)
	}
	empty := &creatorsReport{}
	empty.finish()
	raw, _ := json.Marshal(empty)
	if !strings.Contains(string(raw), `"creators":[]`) || !strings.Contains(string(raw), `"truncated":false`) {
		t.Fatalf("empty: %s", raw)
	}
	var row map[string]any
	raw, _ = json.Marshal(c)
	if err := json.Unmarshal(raw, &row); err != nil {
		t.Fatal(err)
	}
	assertKeys(t, "row", row, creatorRowKeys...)
	if row["last_active_at"] != nil || row["cost_usd"] != nil || row["seconds"] != float64(0) {
		t.Errorf("null encoding: %s", raw)
	}
}
