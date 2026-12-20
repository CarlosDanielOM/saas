package goals

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

const (
	probe   = "aggregate goal_contributions" // also every scan and windowed read
	configs = "find channel_goals"
	account = "find users"
	write   = "update channel_goals"
)

var done = bson.M{"completion": bson.M{"type": "message", "text": "done"}, "failure": bson.M{"type": "message", "text": "missed"}}

func total(id string, target int, extra ...any) bson.M {
	g := bson.M{"id": id, "mode": "total", "metric": "bits", "target": target, "actions": done}
	for i := 0; i+1 < len(extra); i += 2 {
		g[extra[i].(string)] = extra[i+1]
	}
	return g
}

func (f *fakeDB) channel(id string, revision any, goals ...bson.M) {
	list := bson.A{}
	for _, g := range goals {
		list = append(list, g)
	}
	f.sets[id] = bson.M{"_id": id, "revision": revision, "goals": list}
	f.plans[id] = "premium"
}

// The first stage of the last probe: $match when something is excluded.
func (f *fakeDB) probeFilter() bson.M {
	first := f.cmds[0]["pipeline"].(bson.A)[0].(bson.M)
	m, _ := first["$match"].(bson.M)
	return m
}

func TestWarmProofSurvivesDelayedCleanupAndRestart(t *testing.T) {
	f, p, logs, sent := newFake(t)
	now := f.now()
	f.channel("a", 1, total("g", 10), total("h", 100))
	f.channel("b", 2, total("f", 5, "mode", "fixed", "endsAt", now+3_600_000))
	f.sets["idle"] = bson.M{"_id": "idle", "revision": 3, "goals": bson.A{}}
	f.add("a", "g", now-1000, 4)
	f.add("b", "f", now-1000, 1)

	if out := f.expect(p, configs, probe); out.Events != 2 || out.Failed {
		t.Fatal(out)
	}
	if !p.Watches("a") || p.Watches("idle") {
		t.Fatal("watched channels")
	}
	f.at = f.at.Add(Poll)
	if out := f.expect(p, probe); out.Events != 0 || p.Next() != Poll {
		t.Fatal(out, p.Next())
	}

	// A counted insert settles its channel from the scan, without other reads.
	f.add("a", "g", f.now(), 6)
	f.expect(p, probe, probe, configs, account, write, write)
	if o := f.outcome("a", "g"); o["phase"] != "completed" || o["actionStatus"] != "finished" || len(*sent) != 1 {
		t.Fatal(o, *sent)
	}
	f.expect(p, probe)

	// Deleting g bumps the revision first; its rows go later and stay outside the count.
	f.sets["a"]["revision"], f.sets["a"]["goals"] = 2, bson.A{total("h", 100)}
	f.expect(p, probe, configs, probe)
	f.expect(p, probe)
	if nor := f.probeFilter()["$nor"]; len(nor.(bson.A)) != 1 {
		t.Fatal(f.probeFilter())
	}
	// The delayed cleanup cancels a same-count silent insert in the total count.
	f.remove(func(r bson.M) bool { return r["goal"] != "g" })
	f.add("b", "f", f.now(), 2)
	f.add("b", "f", f.now(), 2)
	f.expect(p, probe, probe, configs, account, write, write)
	if o := f.outcome("b", "f"); o["phase"] != "completed" {
		t.Fatal(o)
	}
	f.expect(p, probe)
	if f.probeFilter() != nil {
		t.Fatal("cleaned orphans stay excluded", f.probeFilter())
	}

	// After a restart, a late row of the deleted goal is an orphan again.
	f.add("a", "g", f.now(), 50)
	restarted, err := New(t.Context(), p.env, p.deliver)
	if err != nil {
		t.Fatal(err)
	}
	f.expect(restarted, configs, probe)
	f.remove(func(r bson.M) bool { return r["goal"] != "g" })
	f.add("a", "h", f.now(), 50)
	f.expect(restarted, probe, probe, configs) // h: 50 of 100, nothing to write
	f.expect(restarted, probe)
	if len(logs.errors) != 0 || len(*sent) != 2 {
		t.Fatal(logs.errors, *sent)
	}
}

func TestHotChannelsAreReadEveryPoll(t *testing.T) {
	f, p, _, _ := newFake(t)
	now := f.now()
	expires := f.at.Add(time.Hour)
	f.channel("r", 1, bson.M{"id": "w", "mode": "rolling", "target": 3, "windowSeconds": 60, "actions": done})
	f.channel("e", 1, total("x", 100)) // an expiring row outside the writer contract
	f.channel("t", 1, total("t", 2))
	f.add("r", "w", now-1000, 1, "expiresAt", expires)
	f.add("e", "x", now-1000, 1, "expiresAt", expires)
	f.add("t", "t", now-1000, 1)

	f.expect(p, configs, probe)
	f.expect(p, probe, configs, probe)
	if nin := f.probeFilter()["channel"].(bson.M)["$nin"]; !slices.Equal(nin.(bson.A), bson.A{"e", "r"}) {
		t.Fatal(nin)
	}
	// A TTL expiry cannot hide a silent insert: hot rows are never counted.
	f.remove(func(r bson.M) bool { return r["channel"] != "r" })
	f.add("t", "t", f.now(), 1)
	f.expect(p, probe, probe, configs, account, write, write)
	if f.outcome("t", "t")["phase"] != "completed" || f.outcome("r", "w") != nil {
		t.Fatal(f.sets)
	}
	f.expect(p, probe, configs, probe)
}

func TestDeadlinesAndFutureRowsWakeOnTime(t *testing.T) {
	f, p, _, sent := newFake(t)
	start := f.now()
	f.channel("d", 1, total("f", 5, "mode", "fixed", "endsAt", start+2000))
	f.channel("s", 1, total("later", 1, "startsAt", start+4000))
	f.channel("u", 1, total("u", 1))
	f.add("d", "f", start-10, 1)
	f.add("s", "later", start-10, 1) // before the start: never counted
	f.add("u", "u", start+3000, 1)   // ahead of the clock

	f.expect(p, configs, probe, probe)
	if p.Next() != 2*time.Second {
		t.Fatal(p.Next())
	}
	f.at = f.at.Add(2 * time.Second)
	f.expect(p, probe, configs, account, write, write) // the end needs no reads
	if f.outcome("d", "f")["phase"] != "failed" || p.Next() != time.Second {
		t.Fatal(f.sets["d"], p.Next())
	}
	f.at = f.at.Add(time.Second)
	f.expect(p, probe, probe, configs, account, write, write)
	if f.outcome("u", "u")["phase"] != "completed" || p.Next() != time.Second {
		t.Fatal(f.sets["u"], p.Next())
	}
	f.at = f.at.Add(time.Second)
	f.expect(p, probe, configs, probe)
	f.expect(p, probe)
	if f.outcome("s", "later") != nil || p.Next() != Poll || len(*sent) != 2 {
		t.Fatal(f.sets["s"], p.Next(), *sent)
	}
}

func TestMonthlyCatchupClosesOneMonthPerPass(t *testing.T) {
	f, p, _, _ := newFake(t)
	created := time.Date(2025, 12, 10, 0, 0, 0, 0, time.UTC).UnixMilli()
	f.channel("m", 1, bson.M{"id": "mo", "mode": "monthly", "target": 5, "timeZone": "UTC", "createdAt": created})
	f.add("m", "mo", time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC).UnixMilli(), 7)

	out := f.expect(p, configs, probe, probe, probe, account, write)
	if !out.Ready || p.Next() != 0 {
		t.Fatal(out, p.Next())
	}
	out = f.expect(p, probe, configs, probe, probe, account, write)
	if !out.Ready {
		t.Fatal(out)
	}
	out = f.expect(p, probe, configs, probe, probe, account, write)
	if out.Ready || p.Next() != Poll {
		t.Fatal(out, p.Next())
	}
	f.expect(p, probe)
	phases := []any{f.outcome("m", "mo:2025-12")["phase"], f.outcome("m", "mo:2026-01")["phase"], f.outcome("m", "mo:2026-02")["phase"]}
	if !slices.Equal(phases, []any{"failed", "completed", "failed"}) || f.sets["m"]["monthlyCursors"].(bson.M)["mo"] != "2026-03" {
		t.Fatal(phases, f.sets["m"])
	}
}

func TestUnprovableDataStaysAuthoritative(t *testing.T) {
	f, p, _, _ := newFake(t)
	now := f.now()
	f.channel("a", 1, total("g", 10))
	f.add("a", "g", now-1000, 1)
	f.rows = append(f.rows, bson.M{"_id": "odd", "channel": 5, "goal": "g", "occurredAt": float64(now), "amount": 1})
	for range 2 { // a malformed key leaves the scan unusable: exact reads every pass
		f.expect(p, configs, probe, probe)
	}
	f.remove(func(r bson.M) bool { return r["_id"] != "odd" })
	f.sets["v"] = bson.M{"_id": "v", "revision": "seven", "goals": bson.A{}}
	for range 2 { // an unreadable revision cannot fingerprint the configuration
		f.expect(p, configs, probe)
	}
	f.sets["v"]["revision"] = 7
	f.expect(p, configs, probe)
	f.expect(p, probe)
}

func TestFailedChannelsRetryAndCoolDown(t *testing.T) {
	f, p, logs, _ := newFake(t)
	now := f.now()
	f.channel("a", 1, total("g", 1))
	delete(f.plans, "a")
	f.add("a", "g", now-1000, 1)

	// Without an account nothing is written, and the channel is retried.
	if out := f.expect(p, configs, probe, account); !out.Failed || len(logs.errors) != 1 {
		t.Fatal(out, logs.errors)
	}
	f.expect(p, probe, configs, probe, account)
	f.plans["a"] = "free"
	f.refuse = true // a concurrent edit wins the fence
	if out := f.expect(p, probe, configs, probe, account, write); out.Failed {
		t.Fatal(out)
	}
	f.refuse = false
	f.expect(p, probe, probe, configs, account, write, write)
	if f.outcome("a", "g")["phase"] != "completed" {
		t.Fatal(f.sets["a"])
	}
	f.expect(p, probe)
}

func TestProofLimitsFallBack(t *testing.T) {
	c := &channel{id: "a", st: state{Goals: []goal{{ID: "g", Mode: "total"}}}, due: never}
	orphans := groups{"a": {}}
	for i := range maxOrphans + 1 {
		orphans["a"][fmt.Sprint("o", i)] = &summary{rows: 1, future: never}
	}
	if build(config{}, []*channel{c}, &scan{groups: orphans}) != nil {
		t.Fatal("orphan cap")
	}
	strays := groups{}
	for i := range maxExcluded + 1 {
		strays[fmt.Sprint("s", i)] = map[string]*summary{"g": {rows: 1, future: never}}
	}
	if build(config{}, []*channel{c}, &scan{groups: strays}) != nil {
		t.Fatal("excluded cap")
	}
	m := build(config{}, []*channel{c}, &scan{groups: groups{"a": {"g": {rows: 2, future: never}}}})
	if m == nil || m.rows != 2 || len(m.filter) != 0 || len(m.targets(0)) != 0 || m.wake(0) != never {
		t.Fatal(m)
	}
	if m.absorb(&scan{unusable: true}, 0, map[string]bool{}) {
		t.Fatal("unusable scan absorbed")
	}
}

func TestRefreshDoesNotPostponeOtherChannels(t *testing.T) {
	f, p, _, sent := newFake(t)
	now := f.now()
	f.channel("a", 1, total("t", 1))
	f.channel("b", 1, total("d", 2, "mode", "fixed", "endsAt", now+2000))
	f.expect(p, configs, probe)
	f.at = f.at.Add(time.Second)
	f.add("a", "t", now, 1)
	f.log = nil
	out, err := p.Refresh(t.Context(), "a")
	if err != nil || out.Failed || len(*sent) != 1 || p.Next() != time.Second || !slices.Equal(f.log, []string{configs, probe, account, write, write}) {
		t.Fatal(out, err, f.log, *sent, p.Next())
	}
	f.at = f.at.Add(time.Second)
	out, err = p.Refresh(t.Context(), "a")
	if err != nil || out.Failed || len(*sent) != 2 || f.outcome("b", "d")["phase"] != "failed" {
		t.Fatal(out, err, *sent)
	}
	f.expect(p, probe)
}

func TestConcurrentEditAfterProbeRereadsTotals(t *testing.T) {
	f, p, _, sent := newFake(t)
	end := f.now() + 1000
	f.channel("a", 1, total("t", 10, "mode", "fixed", "endsAt", end))
	f.expect(p, configs, probe)
	f.at = f.at.Add(time.Second)
	// The new revision must not authorize a failure using the old total.
	f.beforeConfigRead = func() {
		f.add("a", "t", end-1, 5)
		f.channel("a", 2, total("t", 5, "mode", "fixed", "endsAt", end))
	}
	f.pass(p)
	if f.outcome("a", "t")["phase"] != "completed" || len(*sent) != 1 {
		t.Fatal(f.sets, *sent)
	}
}

func TestPassCrossingDeadlineRunsAgainWithoutWaiting(t *testing.T) {
	f, p, _, sent := newFake(t)
	end := f.now() + 1000
	f.channel("d", 1, total("t", 10, "mode", "fixed", "endsAt", end))
	f.beforeConfigRead = func() { f.at = f.at.Add(1500 * time.Millisecond) }
	f.pass(p)
	if p.Next() != 0 || len(*sent) != 0 {
		t.Fatal(p.Next(), *sent)
	}
	f.pass(p)
	if f.outcome("d", "t")["phase"] != "failed" || len(*sent) != 1 || p.Next() != Poll {
		t.Fatal(f.sets, *sent, p.Next())
	}
}

func TestRefreshStopsDuringChannelRead(t *testing.T) {
	f, p, _, sent := newFake(t)
	f.channel("a", 1, total("t", 10))
	f.expect(p, configs, probe)
	stop, cancel := context.WithCancel(t.Context())
	defer cancel()
	p.stop = stop
	f.beforeConfigRead = cancel
	f.log = nil
	out, err := p.Refresh(t.Context(), "a")
	if err != nil || out.Failed || len(*sent) != 0 || !slices.Equal(f.log, []string{configs}) {
		t.Fatal(out, err, f.log, *sent)
	}
}

func TestRefreshReconcilesChangedOrRemovedChannel(t *testing.T) {
	f, p, _, sent := newFake(t)
	f.channel("a", 1, total("t", 10))
	f.add("a", "t", f.now()-100, 5)
	f.expect(p, configs, probe)
	f.channel("a", 2, total("t", 5))
	out, err := p.Refresh(t.Context(), "a")
	if err != nil || out.Failed || len(*sent) != 1 || p.m == nil || p.m.revisions["a"] != 2 {
		t.Fatal(out, err, *sent)
	}
	f.channel("a", 3)
	out, err = p.Refresh(t.Context(), "a")
	if err != nil || out.Failed || len(*sent) != 1 || p.Watches("a") {
		t.Fatal(out, err, *sent)
	}
}
