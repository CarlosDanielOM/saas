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

func (f *fakeStore) creatorHealth(_ context.Context, days int, _ time.Time) (*creatorHealthReport, error) {
	f.days = days
	if f.readyErr != nil {
		return nil, f.readyErr
	}
	at := testNow.Add(-time.Hour)
	module, status := "commands", "canceling"
	return &creatorHealthReport{
		Window: engagementWindow{From: testNow.Add(-time.Duration(days) * 24 * time.Hour), To: testNow, Days: days},
		Creators: []creatorHealthRow{{
			CreatorRef: ref('c'),
			Current: creatorHealthPeriod{Streams: 2, Used: 1, Unknown: 1, Uses: 3,
				Modules: map[string]int64{"commands": 3}, Active: true},
			Previous:     creatorHealthPeriod{Modules: map[string]int64{}},
			LastActiveAt: &at, SetupAt: &at, SetupModule: &module, FirstStreamAt: &at, FirstStream: "used",
			SetupUsed: true, LostModules: []string{}, CancelAt: &at, CancelStatus: &status,
			BeforeCancel: &creatorHealthPeriod{Modules: map[string]int64{}},
		}},
	}, nil
}

// creatorHealthlessStore embeds only the backend interface, so it lacks the report.
type creatorHealthlessStore struct{ backend }

var (
	creatorHealthRowKeys = []string{"creator_ref", "current", "previous", "last_active_at", "setup_at", "setup_module",
		"first_stream_at", "first_stream", "setup_used", "lost_modules", "signup_at", "paid_at", "cancel_at",
		"cancel_status", "before_paid", "before_cancel"}
	creatorHealthPeriodKeys = []string{"streams", "used", "quiet_enabled", "disabled", "unknown", "uses", "modules", "active"}
	// The owner API's accepted timestamp spelling (creator_reports.ts).
	creatorHealthTime = regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d{1,9})?Z$`)
)

func TestCreatorHealthEndpoint(t *testing.T) {
	f := &fakeStore{}
	cfg := config{ReadKey: testReadKey, IngestKey: testIngestKey, ProductKey: ref('a'), BusinessKey: ref('b'),
		PreferencesKey: ref('d'), SignalsKey: ref('e'), EraseKey: ref('f')}
	s := newServer(cfg, f)
	s.now = func() time.Time { return testNow }
	h := s.routes()
	const path = "/v1/creator-health"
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
		assertKeys(t, "row", list[0], creatorHealthRowKeys...)
		row := list[0].(map[string]any)
		for _, key := range []string{"current", "previous", "before_cancel"} {
			assertKeys(t, key, row[key], creatorHealthPeriodKeys...)
		}
		if row["last_active_at"] != "2026-12-13T11:00:00Z" || row["signup_at"] != nil || row["paid_at"] != nil ||
			row["before_paid"] != nil || row["cancel_status"] != "canceling" || row["setup_module"] != "commands" {
			t.Errorf("row encoding: %s", w.Body)
		}
		if lost, ok := row["lost_modules"].([]any); !ok || len(lost) != 0 {
			t.Errorf("lost modules: %s", w.Body)
		}
	}

	f.readyErr = errors.New("private detail " + ref('c'))
	if w := do(h, http.MethodGet, path, read, "", nil); w.Code != 503 ||
		strings.Contains(w.Body.String(), "private detail") || strings.Contains(w.Body.String(), ref('c')) {
		t.Fatalf("unsafe outage response: %d %s", w.Code, w.Body)
	}

	// A backend without the report answers 503 without touching storage.
	plain := newServer(cfg, creatorHealthlessStore{&fakeStore{}})
	if w := do(plain.routes(), http.MethodGet, path, read, "", nil); w.Code != 503 {
		t.Fatalf("missing store: %d %s", w.Code, w.Body)
	}
	if w := do(plain.routes(), http.MethodGet, path+"?days=14", read, "", nil); w.Code != 400 {
		t.Fatalf("validation precedes the store check: %d", w.Code)
	}
}

func TestCreatorHealthArguments(t *testing.T) {
	s := &pgStore{}
	var invalidErr *validationError
	for _, days := range []int{0, -1, maxEngagementDays + 1} {
		if _, err := s.creatorHealth(context.Background(), days, testNow); !errors.As(err, &invalidErr) {
			t.Errorf("days %d: %v", days, err)
		}
	}
	if _, err := s.creatorHealth(context.Background(), 30, testNow); !errors.Is(err, errNotReady) {
		t.Errorf("no pool: %v", err)
	}
}

// Both statements read only the analytics-visible views, never a base table
// or another projection, and take every value as a parameter.
func TestCreatorHealthStatements(t *testing.T) {
	names := regexp.MustCompile(`\bgrowth_[a-z_]+`)
	for name, q := range map[string]string{"members": creatorHealthSQL, "rows": creatorHealthRowsSQL} {
		seen := map[string]bool{}
		for _, table := range names.FindAllString(q, -1) {
			seen[table] = true
			if !strings.HasPrefix(table, "growth_analytics_") {
				t.Errorf("%s statement reads %s", name, table)
			}
		}
		if len(seen) == 0 || strings.Contains(q, "{{") || strings.Contains(q, "growth_creator_activity") {
			t.Errorf("%s statement sources: %v", name, seen)
		}
	}
	for _, want := range []string{"interval '336 hours'", "interval '604800 seconds'", "WITH ORDINALITY", "ORDER BY r.n"} {
		if !strings.Contains(creatorHealthRowsSQL, want) {
			t.Errorf("rows statement lacks %q", want)
		}
	}
	if creatorHealthLookback != 336*time.Hour || len(creatorHealthModules) != len(modules) {
		t.Fatalf("lookback %v modules %v", creatorHealthLookback, creatorHealthModules)
	}
	for i, name := range creatorHealthModules {
		if !modules[name] || (i > 0 && creatorHealthModules[i-1] >= name) {
			t.Fatalf("module allowlist not sorted and known: %v", creatorHealthModules)
		}
	}
}

func TestCreatorHealthFinish(t *testing.T) {
	at := time.Date(2026, 12, 13, 6, 0, 0, 123456000, time.FixedZone("x", -6*3600))
	module := "commands"
	valid := func() creatorHealthRow {
		return creatorHealthRow{
			CreatorRef:  ref('c'),
			Current:     creatorHealthPeriod{Modules: map[string]int64{"commands": 2, "secret": 5, "alerts": 0, "tts": -1}},
			Previous:    creatorHealthPeriod{},
			SetupAt:     &at,
			SetupModule: &module, FirstStream: "waiting", LostModules: []string{"alerts", "secret"},
			PaidAt: &at, BeforePaid: &creatorHealthPeriod{Modules: map[string]int64{"secret": 1}},
		}
	}
	out := &creatorHealthReport{Creators: []creatorHealthRow{valid()}}
	if err := out.finish(); err != nil {
		t.Fatal(err)
	}
	c := out.Creators[0]
	if len(c.Current.Modules) != 1 || c.Current.Modules["commands"] != 2 || c.Previous.Modules == nil ||
		len(c.Previous.Modules) != 0 || c.BeforePaid.Modules == nil || len(c.BeforePaid.Modules) != 0 ||
		len(c.LostModules) != 1 || c.LostModules[0] != "alerts" || c.SetupAt.Location() != time.UTC ||
		c.PaidAt.Location() != time.UTC || !c.SetupAt.Equal(at) {
		t.Fatalf("finish: %+v", c)
	}
	raw, _ := json.Marshal(c)
	var row map[string]any
	if err := json.Unmarshal(raw, &row); err != nil {
		t.Fatal(err)
	}
	assertKeys(t, "row", row, creatorHealthRowKeys...)
	if row["setup_at"] != "2026-12-13T12:00:00.123456Z" || !creatorHealthTime.MatchString(row["paid_at"].(string)) ||
		row["last_active_at"] != nil || row["first_stream_at"] != nil || row["cancel_status"] != nil ||
		row["before_cancel"] != nil || row["signup_at"] != nil {
		t.Errorf("null and time encoding: %s", raw)
	}
	assertKeys(t, "previous", row["previous"], creatorHealthPeriodKeys...)
	if !strings.Contains(string(raw), `"previous":{"streams":0,"used":0,"quiet_enabled":0,"disabled":0,"unknown":0,"uses":0,"modules":{},"active":false}`) {
		t.Errorf("empty period: %s", raw)
	}
	nilLost := valid()
	nilLost.LostModules = nil
	out = &creatorHealthReport{Creators: []creatorHealthRow{nilLost}}
	if err := out.finish(); err != nil || out.Creators[0].LostModules == nil {
		t.Fatalf("nil lost modules: %v", err)
	}

	unknown, ended, bogus := "secret", "ended", "active"
	for name, broken := range map[string]func(*creatorHealthRow){
		"ref":               func(c *creatorHealthRow) { c.CreatorRef = "C" + c.CreatorRef[1:] },
		"first stream":      func(c *creatorHealthRow) { c.FirstStream = "abandoned" },
		"empty first":       func(c *creatorHealthRow) { c.FirstStream = "" },
		"setup module":      func(c *creatorHealthRow) { c.SetupModule = &unknown },
		"module without at": func(c *creatorHealthRow) { c.SetupAt = nil },
		"no setup at":       func(c *creatorHealthRow) { c.FirstStream = "no_setup" },
		"stream without at": func(c *creatorHealthRow) { c.FirstStream = "used" },
		"at without stream": func(c *creatorHealthRow) { c.FirstStreamAt = &at },
		"setup used":        func(c *creatorHealthRow) { c.FirstStream, c.FirstStreamAt, c.SetupUsed = "pending", &at, true },
		"cancel status": func(c *creatorHealthRow) {
			c.CancelAt, c.CancelStatus, c.BeforeCancel = &at, &bogus, &creatorHealthPeriod{}
		},
		"status alone":      func(c *creatorHealthRow) { c.CancelStatus = &ended },
		"cancel alone":      func(c *creatorHealthRow) { c.CancelAt, c.CancelStatus = &at, &ended },
		"paid alone":        func(c *creatorHealthRow) { c.BeforePaid = nil },
		"before paid alone": func(c *creatorHealthRow) { c.PaidAt = nil },
	} {
		row := valid()
		broken(&row)
		out := &creatorHealthReport{Creators: []creatorHealthRow{row}}
		if err := out.finish(); err == nil {
			t.Errorf("%s: accepted %+v", name, out.Creators[0])
		}
	}

	empty := &creatorHealthReport{}
	if err := empty.finish(); err != nil {
		t.Fatal(err)
	}
	raw, _ = json.Marshal(empty)
	if !strings.Contains(string(raw), `"truncated":false,"creators":[]`) {
		t.Fatalf("empty: %s", raw)
	}
}
