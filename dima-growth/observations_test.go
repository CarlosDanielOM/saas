package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func (f *fakeStore) engagement(_ context.Context, days int, _ time.Time, creator string) (*engagementReport, error) {
	f.days = days
	f.got = []Event{{CreatorRef: creator}}
	return &engagementReport{}, f.readyErr
}

func TestEngagementEndpoint(t *testing.T) {
	f := &fakeStore{}
	_, handler := newTestServer(f)
	const path = "/v1/engagement"
	for _, tc := range []struct {
		query, key string
		headers    []string
		code, days int
	}{
		{"", "", nil, 401, 0}, {"", testIngestKey, nil, 401, 0}, {"", testReadKey, nil, 200, 30},
		{"?days=7", testReadKey, []string{ref('a')}, 200, 7},
		{"?days=7&days=365", testReadKey, nil, 400, 0},
		{"?days=14", testReadKey, nil, 400, 0},
		{"?creator_ref=abcd", testReadKey, nil, 400, 0},
		{"", testReadKey, []string{""}, 400, 0},
		{"", testReadKey, []string{ref('A')}, 400, 0},
		{"", testReadKey, []string{ref('1'), ref('2')}, 400, 0},
	} {
		r := httptest.NewRequest("GET", path+tc.query, nil)
		r.Header.Set("Authorization", "Bearer "+tc.key)
		for _, v := range tc.headers {
			r.Header.Add("X-Creator-Ref", v)
		}
		w := httptest.NewRecorder()
		f.days = 0
		handler.ServeHTTP(w, r)
		if w.Code != tc.code || f.days != tc.days || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s got %d days=%d", tc.query, w.Code, f.days)
		}
		if tc.code == 200 && f.got[0].CreatorRef != r.Header.Get("X-Creator-Ref") {
			t.Fatal("wrong creator")
		}
	}
	f.readyErr = errors.New("private detail")
	if w := do(handler, http.MethodGet, path, "Bearer "+testReadKey, "", nil); w.Code != 503 || strings.Contains(w.Body.String(), "private detail") {
		t.Fatal("unsafe outage response")
	}
}

func obsJSON(id string, at time.Time, state string) string {
	return fmt.Sprintf(`{"event_id":%q,"occurred_at":%q,"type":"stream_observed","creator_ref":%q,"platform":"kick","channel_ref":%q,"stream_ref":%q,"bot_state":%q,"plan_at_use":"free"}`, id, at.UTC().Format(time.RFC3339Nano), ref('1'), ref('2'), ref('3'), state)
}

func TestObservationContract(t *testing.T) {
	raw := obsJSON(hexOf('7', 32), testNow, "enabled")
	e := mustParse(t, testNow, raw)[0]
	if e.BotState != "enabled" || e.PlanAtUse != "free" || e.Count != 0 || eventRole(e) != "runtime" {
		t.Fatal("wrong observation")
	}
	for _, state := range []string{"disabled", "unknown"} {
		other := mustParse(t, testNow, strings.Replace(raw, "enabled", state, 1))[0]
		if e.fingerprint == other.fingerprint {
			t.Fatal("state missing from fingerprint")
		}
	}
	for _, bad := range []string{strings.Replace(raw, "enabled", "secret text", 1), strings.Replace(raw, "kick", "other", 1), strings.Replace(raw, "stream_ref", "stream", 1), strings.Replace(raw, "creator_ref", "anon_ref", 1), strings.Replace(raw, "free", "other", 1), strings.Replace(raw, `"bot_state":"enabled",`, "", 1), strings.TrimSuffix(raw, "}") + `,"scope":"authorized"}`, strings.TrimSuffix(raw, "}") + `,"count":1}`} {
		if _, err := parseEvents(body(bad), testNow); err == nil || strings.Contains(err.Error(), "secret text") {
			t.Fatalf("invalid observation handling %v", err)
		}
	}
}

func TestStoreObservationIsolation(t *testing.T) {
	s, ctx := testStore(t)
	pool := s.pool.Load()
	b := evb{now: testNow}
	id := b.id()
	raw := obsJSON(id, testNow, "enabled")
	obs := mustParse(t, testNow, raw)[0]
	if r, err := s.ingest(ctx, []Event{obs, obs}); err != nil || r.Accepted != 1 || r.Deduplicated != 1 {
		t.Fatal(r, err)
	}
	if r, err := s.ingest(ctx, []Event{obs}); err != nil || r.Accepted != 0 || r.Deduplicated != 1 {
		t.Fatal(r, err)
	}
	var conflict *conflictError
	for _, other := range []string{b.visit('2', "direct", 0), b.start('3', 0), b.metric("ai", "tokens", 7, '4', 0)} {
		e := mustParse(t, testNow, other)[0]
		e.ID = id
		if _, err := s.ingest(ctx, []Event{e}); !errors.As(err, &conflict) {
			t.Fatalf("cross-table collision: %v", err)
		}
		e.ID = b.id()
		collision := obs
		collision.ID = e.ID
		if _, err := s.ingest(ctx, []Event{e, collision}); !errors.As(err, &conflict) {
			t.Fatalf("reverse collision: %v", err)
		}
		if r, err := s.ingest(ctx, []Event{collision}); err != nil || r.Accepted != 1 {
			t.Fatal("batch did not roll back", err)
		}
	}
	changed := mustParse(t, testNow, strings.Replace(raw, "enabled", "disabled", 1))
	if _, err := s.ingest(ctx, changed); !errors.As(err, &conflict) {
		t.Fatal("changed state accepted", err)
	}
	lineage, err := provenance(ctx, pool, id, false, testNow)
	if err != nil || lineage.OfferRule != "runtime_excluded" || len(lineage.Fields["bot_state"].Uses) != 1 {
		t.Fatal(lineage, err)
	}
	if _, err = setPreferences(ctx, pool, ref('1'), preferences{}); err != nil {
		t.Fatal(err)
	}
	if _, err = s.ingest(ctx, []Event{obs}); !errors.As(err, &conflict) {
		t.Fatal("ingested after opt-out", err)
	}
	if _, err := provenance(ctx, pool, id, false, testNow); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal("opted-out provenance", err)
	}
	if err = s.erase(ctx, ref('1')); err != nil {
		t.Fatal(err)
	}
	var n int
	if err = pool.QueryRow(ctx, "SELECT count(*) FROM growth_stream_observations").Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	if _, err = s.ingest(ctx, []Event{obs}); !errors.As(err, &conflict) {
		t.Fatal("replay", err)
	}
}

func TestStoreObservationCleanup(t *testing.T) {
	s, ctx := testStore(t)
	b := evb{now: testNow}
	cutoff := historyStart(testNow)
	events := mustParse(t, cutoff, obsJSON(b.id(), cutoff.Add(-time.Second), "unknown"), obsJSON(b.id(), cutoff, "disabled"))
	if _, err := s.ingest(ctx, events); err != nil {
		t.Fatal(err)
	}
	if _, err := s.cleanup(ctx, testNow); err != nil {
		t.Fatal(err)
	}
	pool := s.pool.Load()
	var id string
	if err := pool.QueryRow(ctx, "SELECT string_agg(event_id,',') FROM growth_stream_observations").Scan(&id); err != nil || id != events[1].ID {
		t.Fatal("wrong retention", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO growth_erased(digest) VALUES (sha256(convert_to('creator:'||$1,'UTF8')))`, ref('1')); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM growth_stream_observations").Scan(&n); err != nil || n != 0 {
		t.Fatal("rollback erasure", n, err)
	}
}
