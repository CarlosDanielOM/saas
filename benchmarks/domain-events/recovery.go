package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sync/atomic"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/domain"
	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

// Exit between the durable claim and handler. The next process must wait for
// expiry, then retry only this delivery while retaining its completed sibling.
type crashAfterClaim struct {
	observer
	scheduler *scheduler
}

func (r crashAfterClaim) Report(kind string, _ *domain.Lease) {
	if kind == "claimed" {
		if s := r.scheduler; s != nil {
			assert(s.hits.Load() == 2 && s.failures.Load() == 0 && s.fallback.Load() == 0, "expected both claims via Valkey")
		}
		os.Exit(82)
	}
}

func recoverClaim(mode string, db *mongo.Database, store pipeline, journal *mongo.Collection, vk *redis.Client) {
	var sched *scheduler
	var split *completionLog
	if q, ok := store.(*nativeQueue); ok {
		sched = q.scheduler
		split = q.split
	}
	var def domain.Definition
	for _, d := range registry() {
		if d.ID == "goal-custom-contributions-v1" {
			def = d
		}
	}
	assert(def.ID != "", "missing recovery consumer")
	calls := 0
	def.Handler = func(_ context.Context, _ *core.Env, e domain.Event) error {
		calls++
		if e.SourceEventID != "11" {
			return fmt.Errorf("unexpected handler %s", e.SourceEventID)
		}
		return nil
	}
	if mode == "crash" {
		names, err := db.ListCollectionNames(ctx, bson.M{})
		check(err)
		assert(len(names) == 0, "requires empty lab")
		check(store.EnsureIndexes(ctx))
		for i := 9; i <= 10; i++ {
			r, _ := fixture(i, time.Now().UTC().Truncate(time.Millisecond))
			_, err := journal.InsertOne(ctx, r)
			check(err)
			n, err := store.Dispatch(ctx, registry())
			check(err)
			assert(n == 1, "dispatch")
			if i == 9 {
				def.Handler = func(_ context.Context, _ *core.Env, e domain.Event) error {
					assert(e.SourceEventID == "10", "wrong sibling")
					return nil
				}
				dr, err := store.Drain(ctx, def, observer{})
				check(err)
				assert(dr.Succeeded == 1, "sibling missing")
			} else {
				_, err = store.Drain(ctx, def, crashAfterClaim{scheduler: sched})
				check(err)
			}
		}
		panic("crash point missed")
	}
	deliveries := db.Collection("domain_event_deliveries")
	var d struct {
		Until   time.Time     `bson:"lockedUntil"`
		First   time.Time     `bson:"firstAttemptAt"`
		ID      bson.ObjectID `bson:"_id"`
		EventID bson.ObjectID `bson:"eventID"`
		Token   string        `bson:"leaseToken"`
	}
	if split != nil {
		r := split.interrupted(def)
		d.ID, d.First, d.Until, d.Token, d.EventID = oid(r.ID), time.UnixMilli(r.FirstAttemptAt), time.UnixMilli(r.LockedUntil), r.LeaseToken, oid(r.EventID)
	} else if vk != nil {
		// Check before the Mongo history fallback can repair a missing queue.
		_, r := checkRestoredQueue(vk, def)
		d.ID, d.First, d.Until = oid(r.ID), time.UnixMilli(r.FirstAttemptAt), time.UnixMilli(r.LockedUntil)
	} else {
		count, err := deliveries.CountDocuments(ctx, bson.M{})
		check(err)
		assert(count == 2, "wrong recovery delivery count")
		check(deliveries.FindOne(ctx, bson.M{"status": "processing", "attempts": 1}).Decode(&d))
		if q, ok := store.(*nativeQueue); ok {
			// Even a checkpoint attempt beyond this live lease must leave it untouched.
			assert(d.Token != "", "missing claim token")
			var sibling struct {
				EventID bson.ObjectID `bson:"eventID"`
			}
			check(deliveries.FindOne(ctx, bson.M{"status": "succeeded", "attempts": 1}).Decode(&sibling))
			check(q.checkpointIfEmpty(ctx, def, bson.NewObjectID()))
			check(db.Collection("domain_event_checkpoints").FindOne(ctx, bson.M{"consumer": def.ID, "topic": def.Topic, "lastEventID": sibling.EventID}).Err())
		}
	}
	if sched != nil {
		check(sched.c.ZScore(ctx, "ready:"+def.ID, d.ID.Hex()).Err())
	}
	assert(time.Now().Before(d.Until), "restart missed lease")
	dr, err := store.Drain(ctx, def, observer{})
	check(err)
	if split != nil {
		r := split.interrupted(def)
		assert(r.LeaseToken == d.Token && r.ID == d.ID.Hex() && r.LockedUntil == d.Until.UnixMilli(), "live lease changed")
	} else if _, native := store.(*nativeQueue); native && vk != nil {
		_, r := recoveryRows(vk)
		assert(r.Status == "processing" && oid(r.ID) == d.ID && r.Attempts == 1 && r.LockedUntil == d.Until.UnixMilli(), "live lease changed")
	}
	if vk == nil {
		check(deliveries.FindOne(ctx, bson.M{"_id": d.ID, "status": "processing", "leaseToken": d.Token, "lockedUntil": d.Until, "attempts": 1}).Err())
	}
	assert(calls == 0 && dr.Ready == 0 && dr.Deferred == 1 && dr.AlreadyComplete == 0 && dr.Succeeded == 0, "live claim stolen")
	for remaining := time.Until(d.Until); remaining > 0; remaining = time.Until(d.Until) {
		time.Sleep(remaining)
	}
	dr, err = store.Drain(ctx, def, observer{})
	check(err)
	end := time.Now()
	assert(dr.Ready == 1 && dr.Succeeded == 1 && calls == 1, "recovery failed")
	// One complete idle pass after recovery, with no scheduler or network wakeups.
	measuring.Store(true)
	defs := registry()
	n, err := store.Dispatch(ctx, defs)
	check(err)
	assert(n == 0, "remaining dispatch")
	parallel(len(defs), func(j int) {
		defs[j].Handler = func(context.Context, *core.Env, domain.Event) error { return fmt.Errorf("unexpected idle work") }
		idle, err := store.Drain(ctx, defs[j], observer{})
		check(err)
		assert(idle.Ready == 0 && idle.Scanned == 0, "not drained")
	})
	measuring.Store(false)
	idleCommands := map[string]int64{}
	commands.Range(func(k, v any) bool { idleCommands[k.(string)] = v.(*atomic.Int64).Load(); return true })
	if split != nil {
		check(deliveries.FindOne(ctx, bson.M{"_id": d.ID, "eventID": d.EventID, "status": "succeeded", "attempts": 2, "firstAttemptAt": d.First}).Err())
		check(deliveries.FindOne(ctx, bson.M{"_id": bson.M{"$ne": d.ID}, "status": "succeeded", "attempts": 1}).Err())
		last, err := vk.HGet(ctx, "checkpoints", def.ID+":"+def.Topic).Result()
		check(err)
		keys, err := vk.DBSize(ctx).Result()
		check(err)
		assert(last == d.EventID.Hex() && keys == 1 && split.failedACK.Load() == 0, "failed split recovery")
	} else if vk != nil {
		_, r := recoveryRows(vk)
		assert(r.ID == d.ID.Hex() && r.Status == "succeeded" && r.Attempts == 2 && r.LeaseToken == "" && r.LockedUntil == 0, "failed to resume")
		checkMongoQueuesEmpty(db)
		n, err := vk.ZCard(ctx, "due:"+def.ID).Result()
		check(err)
		assert(n == 0, "recovery left queued work")
		last, err := vk.HGet(ctx, "checkpoints", def.ID+":"+def.Topic).Result()
		check(err)
		assert(last == r.EventID, "incorrect recovery checkpoint")
	} else {
		check(deliveries.FindOne(ctx, bson.M{"_id": d.ID, "status": "succeeded", "attempts": 2, "lockedUntil": nil, "leaseToken": nil, "firstAttemptAt": d.First}).Err())
		check(db.Collection("domain_event_checkpoints").FindOne(ctx, bson.M{"consumer": def.ID, "topic": def.Topic, "lastEventID": d.EventID}).Err())
		check(deliveries.FindOne(ctx, bson.M{"_id": bson.M{"$ne": d.ID}, "status": "succeeded", "attempts": 1}).Err())
	}
	if sched != nil {
		n, err := sched.c.DBSize(ctx).Result()
		check(err)
		assert(n == 0 && sched.failures.Load() == 0 && sched.stale.Load() == 1 && sched.fallback.Load() == 1 && sched.hits.Load() == 0, "expected MongoDB lease recovery after stale hint")
	}
	check(json.NewEncoder(os.Stdout).Encode(map[string]any{"probe": os.Getenv("recovery_mode"), "claimToDrainMs": end.Sub(d.First).Milliseconds(), "afterExpiryMs": end.Sub(d.Until).Milliseconds(), "recovered": calls, "siblingAttempts": 1, "recoveredAttempts": 2, "idlePassCommands": idleCommands}))
}

func checkRestoredQueue(vk *redis.Client, def domain.Definition) (receipt, receipt) {
	sibling, r := recoveryRows(vk)
	assert(r.Attempts == 1 && r.Status == "processing" && r.LeaseToken != "", "no interrupted claim")
	index, err := vk.HGetAll(ctx, "identity").Result()
	check(err)
	assert(len(index) == 2 && index[def.ID+":"+r.EventKey] == r.ID && index[def.ID+":"+sibling.EventKey] == sibling.ID, "missing receipt identity")
	due, err := vk.ZRangeWithScores(ctx, "due:"+def.ID, 0, -1).Result()
	check(err)
	assert(len(due) == 1 && due[0].Member == r.ID && due[0].Score == float64(r.LockedUntil), "missing lease schedule")
	last, err := vk.HGet(ctx, "checkpoints", def.ID+":"+def.Topic).Result()
	check(err)
	assert(last == sibling.EventID, "missing sibling checkpoint")
	return sibling, r
}
