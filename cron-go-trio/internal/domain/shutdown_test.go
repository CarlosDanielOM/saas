package domain

import (
	"context"
	"testing"
	"time"

	"dimacron/internal/core"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

type finalWrites struct {
	scriptedCollection
	t    *testing.T
	stop context.Context
}

func (c finalWrites) UpdateOne(ctx context.Context, f, u any, opts ...options.Lister[options.UpdateOneOptions]) (*mongo.UpdateResult, error) {
	c.t.Helper()
	deadline, ok := ctx.Deadline()
	if c.stop.Err() == nil || ctx.Err() != nil || !ok || time.Until(deadline) > core.CloseTimeout {
		c.t.Fatalf("expected a bounded write independent of shutdown: stop=%v ctx=%v deadline=%v", c.stop.Err(), ctx.Err(), deadline)
	}
	return c.scriptedCollection.UpdateOne(ctx, f, u, opts...)
}

func TestStopCommitsDeliveryAndCheckpointBeforeNextEvent(t *testing.T) {
	stop, signal := context.WithCancel(t.Context())
	defer signal()
	e := followEvent()
	rt := &observer{}
	clock := &testClock{now: e.JournaledAt}
	s := Store{env: &core.Env{Clock: clock, Log: rt, Metrics: rt}, Batch: 2, Lease: time.Minute, MaxAttempts: 5}
	reads, writes := 0, 0
	s.journal = scriptedCollection{
		find: func(bson.M) []any { return []any{eventRef{e.ID}, eventRef{bson.NewObjectID()}} },
		one:  func(bson.M) any { reads++; return e },
	}
	id := bson.NewObjectID()
	s.deliveries = finalWrites{scriptedCollection{
		find: func(bson.M) []any { return []any{} },
		change: func(_ bson.M, u bson.M) (any, error) {
			if has(u, "$setOnInsert") {
				return bson.M{"_id": id, "status": "pending"}, nil
			}
			return bson.M{"_id": id, "leaseToken": "claim", "attempts": 1, "lockedUntil": clock.now.Add(time.Minute)}, nil
		},
		update: func(f, u bson.M) (int64, error) {
			if f["leaseToken"] != "claim" || doc(u["$set"])["status"] != "succeeded" {
				t.Fatal("unfenced or failed completion")
			}
			writes++
			return 1, nil
		},
	}, t, stop}
	s.checkpoints = finalWrites{scriptedCollection{
		one: func(bson.M) any { return nil },
		update: func(_, u bson.M) (int64, error) {
			if writes != 1 || doc(u["$max"])["lastEventID"] != e.ID {
				t.Fatal("checkpoint crossed an unfinished delivery")
			}
			writes++
			return 1, nil
		},
	}, t, stop}
	def := Definition{ID: "test", Topic: e.Topic, Handler: func(ctx context.Context, _ *core.Env, _ Event) error {
		signal()
		return ctx.Err()
	}}
	r, err := s.Drain(stop, def, rt)
	if err != nil || r.Succeeded != 1 || r.Scanned != 1 || writes != 2 || reads != 1 {
		t.Fatal(r, err, reads, writes)
	}
}

func TestStopRetiresMissingJournalOnlyOnce(t *testing.T) {
	stop, signal := context.WithCancel(t.Context())
	defer signal()
	first := delivery{ID: bson.NewObjectID(), EventID: bson.NewObjectID(), Status: "pending"}
	s := Store{env: &core.Env{Clock: core.RealClock{}}, Batch: 2}
	s.journal = scriptedCollection{one: func(bson.M) any { signal(); return nil }}
	s.deliveries = finalWrites{scriptedCollection{
		find: func(bson.M) []any { return []any{first, delivery{ID: bson.NewObjectID()}} },
		update: func(f, u bson.M) (int64, error) {
			if f["_id"] != first.ID || doc(u["$set"])["lastErrorCode"] != "journal_missing" {
				t.Fatal("incorrect journal retirement")
			}
			return 1, nil
		},
	}, t, stop}
	r, err := s.Drain(stop, Definition{ID: "test"}, &observer{})
	if err != nil || r.Ready != 2 || r.Dead != 1 {
		t.Fatal(r, err)
	}
}
