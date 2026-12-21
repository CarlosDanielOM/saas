package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"strconv"
	"sync/atomic"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/domain"
	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

// Exercise journal acceptance only. Providers and handlers aren't running.
// Start after clean shutdown, keeping the Mongo producer independent of Valkey.
func journalOffline(journal *mongo.Collection) {
	start := time.Now()
	for second := range 60 {
		time.Sleep(time.Until(start.Add(time.Duration(second) * time.Second)))
		conn, err := net.DialTimeout("tcp", "127.0.0.1:6379", time.Second)
		if err == nil {
			conn.Close()
			panic("Valkey still running")
		}
		for i := range 20 {
			r, _ := fixture(20+20*second+i, time.Now().UTC().Truncate(time.Millisecond))
			_, err := journal.InsertOne(ctx, r)
			check(err)
		}
	}
	time.Sleep(time.Until(start.Add(time.Minute)))
}

// The two pre-shutdown records come from recoverClaim's crash phase. Check
// them before dispatch, so history fallback can't hide missing Valkey state.
func catchUp(store pipeline, journal *mongo.Collection, vk *redis.Client) {
	done, leased := checkRestoredQueue(vk, domain.Definition{ID: "goal-custom-contributions-v1", Topic: "domain"})
	assert(leased.Status == "processing" && leased.Attempts == 1 && leased.LockedUntil <= time.Now().UnixMilli(), "lost or unexpired claim")
	defs := registry()
	tails, elapsed, stale := drainOutage(store, journal, defs)
	verifyQueues(vk, 3122, defs, tails, &totals{}, leased.ID)
	checkMongoQueuesEmpty(journal.Database())
	for _, row := range []receipt{done, leased} {
		r, err := vk.HGet(ctx, "rows", row.ID).Result()
		check(err)
		assert(decode(r).EventID == row.EventID, "lost original receipt")
	}
	offlineMs, err := strconv.Atoi(os.Getenv("OUTAGE_MS"))
	check(err)
	assert(offlineMs >= 60000, "outage too short")
	check(json.NewEncoder(os.Stdout).Encode(map[string]any{"valkeyOfflineMs": offlineMs, "journaledDuringOutage": 1200, "deliveriesDuringOutageCaughtUp": 3120, "previouslyClaimedResumed": 1, "previouslyCompletedRepeated": 0, "catchUpMs": elapsed.Milliseconds(), "followsAtLeast60sOld": stale, "totalFollows": 120}))
}

// Both probes leave the same 1,200 events and previously dispatched item
// (fixture 10) to run. Fixture 9 must never run a second time.
func drainOutage(store pipeline, journal *mongo.Collection, defs []domain.Definition) (map[string]bson.ObjectID, time.Duration, int64) {
	pending := bson.M{"dispatchPending": true}
	n, err := journal.CountDocuments(ctx, pending)
	check(err)
	assert(n == 1200, "missing journal rows", n)
	expected := map[string]map[string]bool{}
	for _, d := range defs {
		expected[d.ID] = map[string]bool{}
	}
	add := func(i int) {
		r, consumers := fixture(i, time.Now())
		for _, id := range consumers {
			expected[id+"-v1"][r.EventKey] = true
		}
	}
	add(10)
	for i := 20; i < 1220; i++ {
		add(i)
	}
	var stale atomic.Int64
	last := make([]bson.ObjectID, len(defs))
	start := time.Now()
	for total := 0; total < 1200; {
		batch, err := store.Dispatch(ctx, defs)
		check(err)
		assert(batch > 0, "dispatch stopped")
		total += batch
	}
	parallel(len(defs), func(i int) {
		d := defs[i]
		want := expected[d.ID]
		d.Handler = func(_ context.Context, _ *core.Env, e domain.Event) error {
			if !want[e.EventKey] {
				return fmt.Errorf("unexpected handler call %s", d.ID)
			}
			delete(want, e.EventKey)
			if bytes.Compare(e.ID[:], last[i][:]) > 0 {
				last[i] = e.ID
			}
			if d.ID == "follow-defense-v1" && e.Type == "channel.follow.received" && time.Since(e.OccurredAt) >= time.Minute {
				stale.Add(1)
			}
			return nil
		}
		for {
			r, err := store.Drain(ctx, d, observer{})
			check(err)
			assert(r.Dead+r.Skipped+r.Retried+r.Deferred+r.AlreadyComplete+r.Scanned == 0, "delivery error", r)
			if r.Ready < 100 && r.Scanned < 100 {
				break
			}
		}
		assert(len(want) == 0, "missing calls ", d.ID)
	})
	elapsed := time.Since(start)
	n, err = journal.CountDocuments(ctx, pending)
	check(err)
	assert(n == 0, "pending dispatch")
	tails := map[string]bson.ObjectID{}
	for i, d := range defs {
		tails[d.ID] = last[i]
	}
	return tails, elapsed, stale.Load()
}
