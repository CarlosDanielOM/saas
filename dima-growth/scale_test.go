package main

import (
	"fmt"
	"testing"
	"time"
)

func TestStoreTargetScale(t *testing.T) {
	store, ctx := testStore(t)
	now := time.Now().UTC()
	start := time.Now()
	for batch := 0; batch < 100; batch++ {
		events := make([]Event, 100)
		for i := range events {
			n := batch*100 + i
			creator := fmt.Sprintf("%064x", n%1000+1)
			events[i] = Event{
				ID: fmt.Sprintf("%032x", n+1), OccurredAt: now.Add(-time.Duration(n/1000+1) * 24 * time.Hour),
				Type: "module_used", CreatorRef: creator, ChannelRef: creator, StreamRef: fmt.Sprintf("%064x", n+1),
				Platform: "twitch", Scope: "authorized", Count: 4,
				Module: []string{"commands", "timers", "overlays", "triggers"}[n/1000%4],
			}
			events[i].fingerprint = fingerprint(&events[i])
		}
		res, err := store.ingest(ctx, events)
		if err != nil || res.Accepted != 100 {
			t.Fatalf("%v %v", res, err)
		}
	}
	elapsed := time.Since(start)
	// Run with planner statistics like the long-lived production tables.
	if _, err := store.pool.Load().Exec(ctx, "ANALYZE growth_events; ANALYZE growth_preferences; ANALYZE growth_identity_links"); err != nil {
		t.Fatal(err)
	}
	tick := time.Now()
	report, err := store.summary(ctx, 30, now)
	if err != nil || report.ActiveCreators != 1000 || report.Creators3Plus != 1000 || report.Samples.ModuleActivityTotal != 40000 {
		t.Fatalf("%+v %v", report, err)
	}
	query := time.Since(tick)
	tick = time.Now()
	eco, err := store.ecosystem(ctx, now)
	if err != nil || eco.Active30 != 1000 || eco.New != 1000 || eco.Goal.Progress != 1 || eco.Bands["integrated"].Creators != 1000 ||
		len(eco.Pairs) != 6 || eco.Pairs[0].Creators != 1000 || eco.Pairs[0].Rate != nil || eco.Uses != 40000 ||
		eco.Streams.Identified != 10000 || eco.Streams.ModulesAverage != 1 || eco.Retention.D1.Rate != nil {
		t.Fatalf("ecosystem: %+v %v", eco, err)
	}
	ecosystemQuery := time.Since(tick)
	startDay, endDay, ok := wrapWindow(now, now.Add(-24*time.Hour).Year())
	if !ok {
		t.Fatal("no recap window")
	}
	tick = time.Now()
	wrap, err := readWrap(ctx, store.pool.Load(), fmt.Sprintf("%064x", 1), endDay.Year(), startDay, endDay)
	if err != nil || wrap.ActiveDays == 0 || wrap.Total != int64(wrap.ActiveDays*4) {
		t.Fatalf("%+v %v", wrap, err)
	}
	t.Logf("1000 synthetic creators, 10000 events in 100 batches: ingest %v, summary %v, ecosystem %v, single-creator recap %v", elapsed, query, ecosystemQuery, time.Since(tick))
}
