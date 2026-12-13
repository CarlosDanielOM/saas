package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type fakeStore struct {
	readyErr  error
	ingestErr error
	result    ingestResult
	got       []Event
	days      int
	sum       *summary
}

func (f *fakeStore) erase(context.Context, string) error { return f.readyErr }

func (f *fakeStore) ready(context.Context) error { return f.readyErr }

func (f *fakeStore) ingest(_ context.Context, evs []Event) (ingestResult, error) {
	f.got = evs
	return f.result, f.ingestErr
}

func (f *fakeStore) summary(_ context.Context, days int, _ time.Time) (*summary, error) {
	f.days = days
	if f.sum == nil {
		return nil, errNotReady
	}
	return f.sum, nil
}

func newTestServer(f *fakeStore) (*server, http.Handler) {
	s := newServer(config{IngestKey: testIngestKey, ReadKey: testReadKey}, f)
	s.now = func() time.Time { return testNow }
	return s, s.routes()
}

func do(h http.Handler, method, target, auth, ctype string, b []byte) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, strings.NewReader(string(b)))
	if auth != "" {
		r.Header.Set("Authorization", auth)
	}
	if ctype != "" {
		r.Header.Set("Content-Type", ctype)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestAuthorized(t *testing.T) {
	_, h := newTestServer(&fakeStore{result: ingestResult{Accepted: 1}})
	b := body(visitJSON(1, ""))
	cases := []struct {
		auth string
		want int
	}{
		{"Bearer " + testIngestKey, 200},
		{"bearer " + testIngestKey, 200},
		{"", 401},
		{"Bearer", 401},
		{"Bearer ", 401},
		{"Basic " + testIngestKey, 401},
		{"Bearer " + testReadKey, 401}, // read key cannot ingest
		{"Bearer " + testIngestKey + "x", 401},
		{"Bearer " + testIngestKey[:len(testIngestKey)-1], 401},
		{testIngestKey, 401},
	}
	for _, c := range cases {
		w := do(h, "POST", "/v1/events", c.auth, "application/json", b)
		if w.Code != c.want {
			t.Errorf("auth %.12q: got %d, want %d", c.auth, w.Code, c.want)
		}
	}
	// Two Authorization headers are refused.
	r := httptest.NewRequest("POST", "/v1/events", strings.NewReader(string(b)))
	r.Header.Add("Authorization", "Bearer "+testIngestKey)
	r.Header.Add("Authorization", "Bearer "+testIngestKey)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 401 {
		t.Errorf("duplicate Authorization: got %d", w.Code)
	}
}

func TestEventsHandler(t *testing.T) {
	auth := "Bearer " + testIngestKey
	f := &fakeStore{result: ingestResult{Accepted: 1, Deduplicated: 1}}
	_, h := newTestServer(f)

	w := do(h, "POST", "/v1/events", auth, "application/json; charset=utf-8", body(visitJSON(1, ""), visitJSON(1, "")))
	if w.Code != 200 {
		t.Fatalf("got %d: %s", w.Code, w.Body)
	}
	var res map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if len(res) != 2 || res["accepted"] != float64(1) || res["deduplicated"] != float64(1) {
		t.Errorf("body %s", w.Body)
	}
	if len(f.got) != 2 {
		t.Errorf("store got %d events", len(f.got))
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Error("missing Cache-Control: no-store")
	}

	if w := do(h, "POST", "/v1/events", auth, "text/plain", body(visitJSON(1, ""))); w.Code != 415 {
		t.Errorf("text/plain: got %d", w.Code)
	}
	if w := do(h, "POST", "/v1/events", auth, "", body(visitJSON(1, ""))); w.Code != 415 {
		t.Errorf("no content type: got %d", w.Code)
	}
	if w := do(h, "POST", "/v1/events", auth, "application/json; charset=latin1", body(visitJSON(1, ""))); w.Code != 415 {
		t.Errorf("latin1: got %d", w.Code)
	}
	big := []byte(`{"events":[` + strings.Repeat(" ", maxBodyBytes) + visitJSON(1, "") + `]}`)
	if w := do(h, "POST", "/v1/events", auth, "application/json", big); w.Code != 413 {
		t.Errorf("oversized body: got %d", w.Code)
	}
	f.got = nil
	if w := do(h, "POST", "/v1/events", auth, "application/json", body(visitJSON(1, `,"x":"y"`))); w.Code != 400 {
		t.Errorf("invalid event: got %d", w.Code)
	}
	if f.got != nil {
		t.Error("invalid batch reached the store")
	}
	if w := do(h, "GET", "/v1/events", auth, "", nil); w.Code != 405 {
		t.Errorf("GET /v1/events: got %d", w.Code)
	}

	f.ingestErr = &conflictError{Index: 0, Reason: "anon_ref is already linked to a different creator"}
	if w := do(h, "POST", "/v1/events", auth, "application/json", body(visitJSON(1, ""))); w.Code != 409 {
		t.Errorf("conflict: got %d", w.Code)
	}
	f.ingestErr = errNotReady
	if w := do(h, "POST", "/v1/events", auth, "application/json", body(visitJSON(1, ""))); w.Code != 503 {
		t.Errorf("not ready: got %d", w.Code)
	}
	f.ingestErr = errors.New("boom")
	if w := do(h, "POST", "/v1/events", auth, "application/json", body(visitJSON(1, ""))); w.Code != 500 || strings.Contains(w.Body.String(), "boom") {
		t.Errorf("internal: got %d %s", w.Code, w.Body)
	}
}

func TestSummaryHandler(t *testing.T) {
	auth := "Bearer " + testReadKey
	f := &fakeStore{sum: &summary{Modules: map[string]int64{"tts": 2}}}
	_, h := newTestServer(f)

	if w := do(h, "GET", "/v1/summary", auth, "", nil); w.Code != 200 || f.days != 30 {
		t.Fatalf("default days: got %d days=%d", w.Code, f.days)
	}
	for _, d := range []int{1, 7, 90, 365, 1827} {
		if w := do(h, "GET", fmt.Sprintf("/v1/summary?days=%d", d), auth, "", nil); w.Code != 200 || f.days != d {
			t.Errorf("days=%d: got %d days=%d", d, w.Code, f.days)
		}
	}
	for _, q := range []string{"days=0", "days=1828", "days=-1", "days=abc", "days=30x", "days=", "days=007", "days=1&days=2", "days=30&x=1", "from=2026-01-01"} {
		if w := do(h, "GET", "/v1/summary?"+q, auth, "", nil); w.Code != 400 {
			t.Errorf("%s: got %d", q, w.Code)
		}
	}
	if w := do(h, "GET", "/v1/summary", "Bearer "+testIngestKey, "", nil); w.Code != 401 {
		t.Errorf("ingest key on summary: got %d", w.Code)
	}
	if w := do(h, "GET", "/v1/summary", "", "", nil); w.Code != 401 {
		t.Errorf("no auth: got %d", w.Code)
	}
	f.sum = nil
	if w := do(h, "GET", "/v1/summary", auth, "", nil); w.Code != 503 {
		t.Errorf("not ready: got %d", w.Code)
	}
}

func TestSummaryShape(t *testing.T) {
	out := &summary{Visitors: 10, Signups: 4, Modules: map[string]int64{}}
	out.Attribution.AttributedSignups = 3
	out.Attribution.AttributedActivated = 1
	bySource := map[string]*sourceRow{}
	for s := range sources {
		bySource[s] = &sourceRow{Source: s}
	}
	bySource["referral"].Visitors = 6
	bySource["direct"].Visitors = 4
	bySource["direct"].Signups = 3
	finishSummary(out, bySource)

	if out.Attribution.UnattributedSignups != 1 {
		t.Errorf("unattributed = %d", out.Attribution.UnattributedSignups)
	}
	steps := []string{"visit", "signup", "activity"}
	for i, s := range out.Funnel {
		if s.Step != steps[i] {
			t.Fatalf("funnel order %v", out.Funnel)
		}
	}
	if out.Funnel[1].ConversionFromPrevious != 0.3 || out.Funnel[2].ConversionFromPrevious != 0.3333 || out.Funnel[0].ConversionFromPrevious != 0 {
		t.Errorf("conversions %+v", out.Funnel)
	}
	if out.Acquisition[0].Source != "referral" || out.Acquisition[1].Source != "direct" || len(out.Acquisition) != len(sources) {
		t.Errorf("acquisition order %+v", out.Acquisition[:2])
	}
	raw, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	for _, k := range []string{"visitors", "signups", "active_creators", "active_channels", "authorized_channels",
		"ecosystem_channels", "creators_3plus", "modules", "funnel", "acquisition", "attribution", "samples", "window"} {
		if _, ok := m[k]; !ok {
			t.Errorf("summary JSON lacks %q", k)
		}
	}
	for _, k := range []string{"visitors", "signups", "active_creators", "active_channels", "authorized_channels", "ecosystem_channels", "creators_3plus"} {
		if _, ok := m[k].(float64); !ok {
			t.Errorf("%s is not numeric", k)
		}
	}
}

func TestHealthAndWrapGate(t *testing.T) {
	f := &fakeStore{readyErr: errNotReady}
	s, h := newTestServer(f)
	if w := do(h, "GET", "/health", "", "", nil); w.Code != 503 {
		t.Errorf("health before ready: %d", w.Code)
	}
	f.readyErr = nil
	if w := do(h, "GET", "/health", "", "", nil); w.Code != 503 {
		t.Error("early readiness")
	}
	auth := "Bearer " + testReadKey
	if w := do(h, "GET", "/v1/wrap", auth, "", nil); w.Code != 503 {
		t.Errorf("wrap before ready: %d", w.Code)
	}
	s.setWrap(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusTeapot) })
	if w := do(h, "GET", "/health", "", "", nil); w.Code != 200 {
		t.Error("health did not become ready")
	}
	if w := do(h, "GET", "/v1/wrap", auth, "", nil); w.Code != http.StatusTeapot {
		t.Errorf("wrap after ready: %d", w.Code)
	}
	if w := do(h, "GET", "/v1/wrap", "Bearer "+testIngestKey, "", nil); w.Code != 401 {
		t.Errorf("wrap with ingest key: %d", w.Code)
	}
}

func TestSafeErr(t *testing.T) {
	if got := safeErr(context.DeadlineExceeded); got != "timeout" {
		t.Errorf("got %q", got)
	}
	if got := safeErr(errors.New("failed to connect to user=growth password=hunter2 host=db")); strings.Contains(got, "hunter2") || strings.Contains(got, "user=") {
		t.Errorf("safeErr leaked: %q", got)
	}
}

func (f *fakeStore) insights(_ context.Context, days int, _ time.Time) (*insightsReport, error) {
	f.days = days
	return &insightsReport{}, f.readyErr
}

func TestOwnerInsightsHTTP(t *testing.T) {
	f := &fakeStore{}
	_, h := newTestServer(f)
	const path = "/v1/insights"
	const key = "Bearer " + testReadKey
	for _, test := range []struct {
		query, auth string
		want, days  int
	}{
		{"", "", 401, 0}, {"", "Bearer " + testIngestKey, 401, 0},
		{"", key, 200, 30}, {"?days=365", key, 200, 365},
		{"?days=7&days=30", key, 400, 0}, {"?days=90&x", key, 400, 0},
		{"?days=1", key, 400, 0}, {"?days=030", key, 400, 0}, {"?days=%37", key, 400, 0},
	} {
		f.days = 0
		w := do(h, "GET", path+test.query, test.auth, "", nil)
		if w.Code != test.want || f.days != test.days || w.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s: status=%d days=%d cache=%q", test.query, w.Code, f.days, w.Header().Get("Cache-Control"))
		}
	}
	f.readyErr = errors.New("private detail")
	if w := do(h, "GET", path, key, "", nil); w.Code != 503 || strings.Contains(w.Body.String(), "private detail") {
		t.Fatal("expected sanitized outage")
	}
}
