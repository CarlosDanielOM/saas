package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"strconv"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/writeconcern"
)

// Only the isolated runner coordinates the fault. The queue receives no
// failover signal and uses the same clients and routing throughout.
func signalLab(name string) {
	check(os.WriteFile("/tmp/"+name, []byte(strconv.FormatInt(time.Now().UnixMilli(), 10)), 0600))
}
func awaitLab(name string) int64 {
	deadline := time.Now().Add(90 * time.Second)
	for {
		data, err := os.ReadFile("/tmp/" + name)
		if err == nil && len(data) > 0 {
			n, err := strconv.ParseInt(string(data), 10, 64)
			check(err)
			return n
		}
		assert(time.Now().Before(deadline), "timeout waiting for ", name)
		time.Sleep(10 * time.Millisecond)
	}
}

func checkDown() {
	conn, err := net.DialTimeout("tcp", "127.0.0.1:6379", time.Second)
	if err == nil {
		conn.Close()
		panic("Valkey still reachable")
	}
}

func failover(q *nativeQueue) {
	s := q.scheduler
	db := q.journal.Database()
	durable := true
	effects := db.Collection("synthetic_effects", options.Collection().SetWriteConcern(&writeconcern.WriteConcern{W: 1, Journal: &durable}))
	defs := registry()
	want := map[string]map[string]bool{}
	tails := map[string]bson.ObjectID{}
	var active domain.Event
	var claimed bson.ObjectID
	var downAt int64
	var follows, staleFollows int
	const consumer = "goal-custom-contributions-v1"
	for i := range defs {
		id := defs[i].ID
		want[id] = map[string]bool{}
		defs[i].Handler = func(c context.Context, _ *core.Env, e domain.Event) error {
			if !want[id][e.EventKey] {
				return fmt.Errorf("duplicate/unexpected handler %s", id)
			}
			delete(want[id], e.EventKey)
			if id == "follow-defense-v1" && e.Type == "channel.follow.received" {
				follows++
				if time.Since(e.OccurredAt) >= time.Minute {
					staleFollows++
				}
			}
			if e.ID == active.ID {
				assert(id == consumer && s.hits.Load() == 1, "expected Valkey handoff")
				var record struct {
					ID bson.ObjectID `bson:"_id"`
				}
				check(q.deliveries.FindOne(c, bson.M{"eventID": e.ID, "consumer": id, "status": "processing", "attempts": 1}).Decode(&record))
				claimed = record.ID
				check(s.c.ZScore(c, "ready:"+consumer, claimed.Hex()).Err())
				signalLab("claimed")
				downAt = awaitLab("down")
				checkDown()
			}
			// A real MongoDB side effect with a unique per-consumer event key.
			_, err := effects.InsertOne(c, bson.M{"_id": id + ":" + e.EventKey, "eventID": e.ID, "at": time.Now()})
			return err
		}
	}
	insert := func(i int) domain.Event {
		r, names := fixture(i, time.Now().UTC().Truncate(time.Millisecond))
		_, err := q.journal.InsertOne(ctx, r)
		check(err)
		for _, name := range names {
			id := name + "-v1"
			want[id][r.EventKey] = true
			tails[id] = r.ID
		}
		return r.Event
	}
	dispatch := func(n int) {
		got, err := q.Dispatch(ctx, defs)
		check(err)
		assert(got == n, "dispatch count", got)
	}
	drain := func(d domain.Definition) {
		r, err := q.Drain(ctx, d, observer{})
		check(err)
		assert(r.Ready < q.Batch && r.Dead+r.Skipped+r.Retried+r.Deferred+r.AlreadyComplete == 0, "unexpected drain result", r)
		assert(len(want[d.ID]) == 0, "missing handler ", d.ID)
	}
	drainAll := func() { parallel(len(defs), func(i int) { drain(defs[i]) }) }
	countRows := func(col *mongo.Collection, f bson.M, want int) {
		n, err := col.CountDocuments(ctx, f)
		check(err)
		assert(int(n) == want, col.Name(), n, want)
	}
	verify := func(events, deliveries int) {
		countRows(q.journal, bson.M{}, events)
		countRows(q.journal, bson.M{"dispatchPending": true}, 0)
		countRows(q.deliveries, bson.M{}, deliveries)
		countRows(q.deliveries, bson.M{"status": "succeeded"}, deliveries)
		countRows(effects, bson.M{}, deliveries)
		verifyMongo(db, tails, defs)
	}

	// One claim in flight. One unrelated pending delivery still in Valkey.
	active = insert(9)
	pending := insert(15)
	dispatch(2)
	// Simulate retry after the fanout write but before dispatchPending clears.
	_, err := q.journal.UpdateOne(ctx, bson.M{"_id": pending.ID}, bson.M{"$set": bson.M{"dispatchPending": true}})
	check(err)
	dispatch(1)
	pendingKey := "ready:overlay-interactions-v1"
	before, err := s.c.ZRange(ctx, pendingKey, 0, -1).Result()
	check(err)
	assert(len(before) == 1, "retry published a phantom ID")
	for _, d := range defs {
		if d.ID == consumer {
			drain(d)
		}
	}
	checkDown()
	check(effects.FindOne(ctx, bson.M{"eventID": active.ID}).Err())
	check(q.deliveries.FindOne(ctx, bson.M{"_id": claimed, "status": "succeeded", "attempts": 1, "leaseToken": nil}).Err())
	completionMs := time.Now().UnixMilli() - downAt
	drainAll()
	assert(s.fallback.Load() == 1, "unclaimed work was not picked up from MongoDB")

	start := time.Now()
	for sec := range 60 {
		time.Sleep(time.Until(start.Add(time.Duration(sec) * time.Second)))
		checkDown()
		for i := range 20 {
			insert(20 + sec*20 + i)
		}
		dispatch(20)
		drainAll()
	}
	verify(1202, 3122)
	checkDown()
	assert(s.failures.Load() > 0 && s.fallback.Load() == 3121, "incorrect fallback count")
	assert(follows == 120 && staleFollows == 0, "follow age or count")
	offlineFollows, offlineStale := follows, staleFollows
	offlineMs := time.Now().UnixMilli() - downAt
	assert(offlineMs < 60000, "could not sustain 20 events/s")
	// Leave a Mongo-only item for reconciliation when the scheduler returns.
	insert(1229)
	dispatch(1)
	time.Sleep(time.Until(time.UnixMilli(downAt).Add(time.Minute)))
	signalLab("restart")
	upAt := awaitLab("up")
	assert(upAt-downAt >= 60000, "outage too short")
	// Observe the restarted server without priming the worker's connection pool.
	inspect := openValkey(true)
	defer inspect.Close()
	// Require both old IDs to have survived the process crash. A missing
	// entry would make this stale-hint probe inconclusive.
	check(inspect.ZScore(ctx, "ready:"+consumer, claimed.Hex()).Err())
	check(inspect.ZScore(ctx, pendingKey, before[0]).Err())
	// The existing pool may still be backing off. The first pass must
	// finish the Mongo-only delivery even if Valkey is still unreachable.
	drainAll()
	backlogMs := time.Now().UnixMilli() - upAt
	verify(1203, 3123)
	for s.stale.Load() < 2 {
		assert(time.Now().UnixMilli()-upAt < 5000, "stale hints not reconciled")
		// Idle polling cadence while waiting for the pool to reconnect.
		time.Sleep(time.Second)
		drainAll()
	}
	rejoinedMs := time.Now().UnixMilli() - upAt
	assert(s.stale.Load() == 2 && s.fallback.Load() == 3122, "failed stale or missing hint recovery")
	for _, d := range defs {
		n, err := s.c.ZCard(ctx, "ready:"+d.ID).Result()
		check(err)
		assert(n == 0, "stale queue entries remain")
	}
	// Prove the same worker returns to the fast path without a switch or restart.
	for i := range 20 {
		insert(1240 + i)
	}
	dispatch(20)
	drainAll()
	assert(s.hits.Load() == 53, "Valkey scheduling did not recover")
	verify(1223, 3175)
	keys, err := s.c.DBSize(ctx).Result()
	check(err)
	assert(keys == 0, "leftover scheduling keys")
	check(json.NewEncoder(os.Stdout).Encode(map[string]any{
		"mongoBacklogCompletedAfterRestartMs": backlogMs, "staleHintsClearedAfterRestartMs": rejoinedMs,
		"valkeyOfflineMs": upAt - downAt, "claimCompletedWhileOfflineMs": completionMs,
		"previouslyPendingCompleted": 1, "newEventsDuringMinute": 1200, "newDeliveriesCompletedBeforeRestart": 3120,
		"offlineVerificationMs": offlineMs, "mongoOnlyBacklogRecovered": 1, "oldHintsAfterRestart": 2,
		"totalFollowsDuringMinute": offlineFollows, "followsAtLeast60sOld": offlineStale,
		"staleHintsRejected": s.stale.Load(), "scheduledAfterRestart": 52,
		"verifiedMongoEffects": 3175, "duplicateHandlerCalls": 0, "valkeyRequestErrors": s.failures.Load(),
	}))
}
