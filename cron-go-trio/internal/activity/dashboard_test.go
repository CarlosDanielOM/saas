package activity

import (
	"context"
	"testing"
	"time"

	"dimacron/internal/core"
	wt "dimacron/internal/workertest"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestDashboardStalePrefetch(t *testing.T) {
	r := wt.New(t)
	// A second worker processed the captured cursor before the parallel
	// sequence read returned. No second increment or claim may follow.
	cmds := r.Script(t, wt.Find(CollActivity))
	d, err := NewDashboard(r.Ctx, r.Env, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	d.settled, d.seq = true, 10
	d.entries["1"] = &dashboardEntry{}
	p := dashboardPass{Dashboard: d, at: r.Now(), checkpoint: dashboardCheckpoint{Seq: 11}, rows: []activityRow{{ID: "old", ChannelID: "1"}}}
	if err = p.run(r.Ctx, 500); err != nil {
		t.Fatal(err)
	}
	if p.projected != 0 || len(d.entries) != 0 || cmds[0].Lookup("limit").AsInt64() != 501 || cmds[0].Lookup("filter", "dashboardProcessed").Type != bson.TypeNull {
		t.Fatal("stale cursor was trusted or wrong activity filter")
	}
}

func TestDashboardCacheBoundaries(t *testing.T) {
	now := time.Date(2026, 1, 1, 23, 59, 0, 0, time.UTC)
	e := &dashboardEntry{summaryHeader: summaryHeader{ID: "1", Updated: now, Dirty: now}, ranks: &dashboardRanks{}}
	if !e.usable(now) || e.usable(now.Add(time.Minute)) || e.usable(now.Add(-time.Millisecond)) {
		t.Fatal("wrong UTC day or clock reversal")
	}
	e.ranks.expiry = now.Add(time.Second)
	if e.usable(e.ranks.expiry) {
		t.Fatal("cached expired daily")
	}
	d := Dashboard{entries: map[string]*dashboardEntry{}}
	d.remember(e)
	d.weight = maxDashboardWeight
	large := &dashboardEntry{summaryHeader: summaryHeader{ID: "2"}, ranks: &dashboardRanks{}, raw: string(make([]byte, 128))}
	d.remember(large)
	if len(d.entries) != 1 || d.entries["1"] != e {
		t.Fatal("cache overflow evicted unrelated channel")
	}
}

func TestWarmPublicationGuardsAndAging(t *testing.T) {
	at := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	h := summaryHeader{ID: "123", Updated: at.Add(-time.Minute), Dirty: at.Add(-time.Hour), Owner: "before"}
	e := &dashboardEntry{summaryHeader: h, ranks: new(dashboardRanks), status: "ready"}
	p := dashboardPass{Dashboard: &Dashboard{batchCatalogs: true, entries: map[string]*dashboardEntry{"123": e}}, raw: map[string]string{"123": `{"checkedAt":"2026-05-01T11:00:00Z","emotes":[],"retryAt":4102444800000}`}}
	w, ok := p.prepare("123", at, "after", nil)
	if !ok || w.payload == nil || e.status != "stale" {
		t.Fatal("catalog age must regenerate payload")
	}
	f, _ := w.update(at)
	if f["owner"] != "before" || f["dirtyAt"] != h.Dirty || f["updatedAt"] != h.Updated || f["leaseUntil"] == nil || f["nextRefreshAt"] == nil {
		t.Fatalf("missing warm guard: %v", f)
	}
	if _, ok = p.prepare("123", at, "late", []*dailyChange{{day: DayStart(at).Add(-day), expiresAt: at.Add(day)}}); ok {
		t.Fatal("backfill applied as today")
	}
}

func TestInjectedCatalogSkipsValkey(t *testing.T) {
	d := Dashboard{env: &core.Env{}, catalogs: func(context.Context, string) EmoteCatalog { return unavailableCatalog() }}
	p := dashboardPass{Dashboard: &d, due: []summaryHeader{{ID: "1"}}}
	p.fillCatalogs(t.Context(), nil)
	if p.raw != nil {
		t.Fatal("read default catalog despite injected resolver")
	}
}

func TestHeldProjectionBacksOffWithSummaryBacklog(t *testing.T) {
	now := time.Now().UTC()
	p := dashboardPass{Dashboard: &Dashboard{}, at: now, more: true, checkpoint: dashboardCheckpoint{LeaseUntil: now.Add(time.Minute)}}
	if err := p.run(t.Context(), dashboardLimit); err != nil || p.more {
		t.Fatalf("held projection lease must yield, more=%t error=%v", p.more, err)
	}
}

func TestDashboardHotChannelDisplacesIdle(t *testing.T) {
	now := time.UnixMilli(1800000000000).UTC()
	d := Dashboard{entries: map[string]*dashboardEntry{}}
	for i := 0; i < maxDashboardChannels; i++ {
		d.remember(&dashboardEntry{summaryHeader: summaryHeader{ID: string(rune(100 + i)), Updated: now, Dirty: now.Add(-time.Hour)}, ranks: new(dashboardRanks)})
	}
	d.remember(&dashboardEntry{summaryHeader: summaryHeader{ID: "hot", Updated: now, Dirty: now}, ranks: new(dashboardRanks)})
	if d.entries["hot"] == nil || len(d.entries) != maxDashboardChannels {
		t.Fatal("hot channel starved")
	}
}

func TestDashboardSameMillisecondChange(t *testing.T) {
	at := time.UnixMilli(1800000000000).UTC()
	h := summaryHeader{ID: "1", Updated: at, Dirty: at, Owner: "a"}
	e := &dashboardEntry{summaryHeader: h, ranks: new(dashboardRanks)}
	p := dashboardPass{Dashboard: &Dashboard{batchCatalogs: true, entries: map[string]*dashboardEntry{"1": e}}, raw: map[string]string{"1": `{"checkedAt":null,"retryAt":4102444800000,"emotes":[]}`}}
	w, ok := p.prepare("1", at, "b", []*dailyChange{{kind: "command", key: "x", count: 1, day: DayStart(at), expiresAt: at.Add(day)}})
	if !ok {
		t.Fatal("same-millisecond update was discarded")
	}
	f, u := w.update(at)
	if f["nextRefreshAt"] != nil || u["$set"].(bson.M)["dirtyAt"] != at {
		t.Fatal("delta treated as scheduled refresh")
	}
}

func TestStreamedDashboardRanks(t *testing.T) {
	r := wt.New(t)
	at := DayStart(r.Now())
	row := func(k string, n int) bson.M {
		return bson.M{"channelID": "123", "day": at, "expiresAt": at.Add(day), "kind": "emote", "key": "twitch:" + k, "count": n}
	}
	r.Script(t, wt.Find(CollDaily, row("a", 6), row("a", 4), row("b", 7), row("c", 1), row("d", 2)))
	db, _ := DB(r.Ctx, r.Env, "dashboard-activity")
	cat := EmoteCatalog{Status: "ready", Emotes: []CatalogEmote{{ID: "b"}}}
	m, err := streamDashboardRanks(r.Ctx, db, "123", at, cat)
	if err != nil {
		t.Fatal(err)
	}
	ranks := m["123"]
	doc := dashboardRankDoc(t, ranks.payload(at, cat, false, false))
	if ranks.size() != 2 || doc.Lookup("7", "emoteUses").AsInt64() != 20 || doc.Lookup("30", "emotes", "0", "count").AsInt64() != 10 || doc.Lookup("7", "streamerEmoteUses").AsInt64() != 7 {
		t.Fatalf("streamed totals %v", doc)
	}
	d := Dashboard{entries: map[string]*dashboardEntry{}}
	d.remember(&dashboardEntry{summaryHeader: summaryHeader{ID: "123"}, ranks: ranks})
	if len(d.entries) != 0 {
		t.Fatal("incomplete key map cached")
	}
}
