package main

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// Run this compiled test only as a fixture in the isolated candidate network.
// No wall-clock overrides or fixture routes are shipped in the service.
func TestAnnualPostgres(t *testing.T) {
	store, ctx := testStore(t)
	pool := store.pool.Load()
	ref := strings.Repeat("a", 64)
	when := func(date string) time.Time {
		d, err := time.Parse(time.RFC3339, date)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	var events []Event
	for i, stamp := range []string{"2026-12-31T23:59:59Z", "2026-12-31T23:00:00-01:00", "2027-01-01T04:00:00Z", "2027-01-02T03:00:00Z", "2027-12-31T23:59:59Z", "2028-01-01T00:00:00Z"} {
		events = append(events, Event{ID: fmt.Sprintf("%032x", 500+i), OccurredAt: when(stamp), Type: "module_used", CreatorRef: ref,
			ChannelRef: strings.Repeat("b", 64), StreamRef: strings.Repeat("c", 64), Platform: "kick", Scope: "authorized", Module: "overlays", Count: 2})
	}
	for i := 0; i < 2; i++ {
		result, err := store.ingest(ctx, events)
		if err != nil || result.Deduplicated != i*len(events) {
			t.Fatalf("ingest %v %v", result, err)
		}
	}
	// Simulate the following spring, well beyond 90 days.
	later := when("2028-05-01T00:00:00Z")
	if _, err := store.cleanup(ctx, later); err != nil {
		t.Fatal(err)
	}
	var remaining int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM growth_events WHERE creator_ref=$1", ref).Scan(&remaining); err != nil || remaining != len(events) {
		t.Fatalf("expected internal events to remain, got %d: %v", remaining, err)
	}

	start, end, ok := wrapWindow(later, 2027)
	if !ok {
		t.Fatal("missing recap window")
	}
	w, err := readWrap(ctx, pool, ref, 2027, start, end)
	if err != nil || w.Total != 8 || w.Monthly[0] != 6 || w.Monthly[11] != 2 || w.ActiveDays != 3 || w.Streak != 2 || w.Streams != 1 || w.Peak != "2027-01-01" {
		t.Fatalf("2027 recap: %+v error %v", w, err)
	}
	if _, err := store.cleanup(ctx, when("2033-01-01T00:00:00Z")); err != nil {
		t.Fatal(err)
	}
	w, err = readWrap(ctx, pool, ref, 2027, start, end)
	if err != nil || w.Total != 0 || w.Streams != 0 {
		t.Fatalf("expired recap: %+v error %v", w, err)
	}
}

func TestStoreFiveYearCleanup(t *testing.T) {
	store, ctx := testStore(t)
	pool := store.pool.Load()
	now := time.Date(2032, 2, 29, 12, 0, 0, 0, time.UTC)
	start := historyStart(now)
	prior := start.AddDate(0, 0, -1)
	if _, err := parseOccurredAt(start.Format(time.RFC3339), now); err != nil {
		t.Fatal(err)
	}
	if _, err := parseOccurredAt(start.Add(-time.Second).Format(time.RFC3339), now); err == nil {
		t.Fatal("accepted out-of-retention event")
	}
	for _, query := range []string{
		`INSERT INTO growth_wrap_daily
         SELECT repeat('a',64),CASE WHEN i=0 THEN $1::date ELSE $2::date END,
         'kick',lpad(to_hex(i),64,'0'),'commands',1 FROM generate_series(0,5001) i`,
		`INSERT INTO growth_wrap_streams
         SELECT repeat('a',64),2027,'kick',repeat('b',64),lpad(to_hex(i),64,'0'),
         CASE WHEN i=0 THEN $1::date ELSE $2::date END FROM generate_series(0,5001) i`,
	} {
		if _, err := pool.Exec(ctx, query, start, prior); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := store.cleanup(ctx, now); err != nil || n != 10002 {
		t.Fatalf("cleanup deleted %d rows: %v", n, err)
	}
	recap, err := readWrap(ctx, pool, strings.Repeat("a", 64), 2027, prior, now)
	if err != nil || recap.Streams != 1 || recap.Total != 1 || recap.First != "2027-03-01" {
		t.Fatalf("cleanup boundary: %+v error %v", recap, err)
	}
}
