package domain

import (
	"context"
	"errors"
	"testing"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/workertest"
	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestConsumerDeliveryTelemetrySuccessAndRetry(t *testing.T) {
	e := followEvent()
	clock := &testClock{now: e.JournaledAt.Add(3 * time.Second)}
	sink := &workertest.TelemetrySink{}

	env := core.NewEnv([]string{"--worker=domain-events", "--consumer=test-consumer"})
	env.Vars = core.MapVars{"DRAGONFLY_HOST": "offline"}
	env.Clock = clock
	env.NewTelemetryClient = func(*redis.Options) core.TelemetryClient { return sink }
	env.StartTelemetry()
	env.BindWorker("domain-events", core.WorkerQueue{})
	defer env.DrainTelemetry(context.Background())

	rt := &observer{}
	s := Store{env: env, Batch: 1, Lease: time.Minute, MaxAttempts: 3}
	id := bson.NewObjectID()
	s.deliveries = scriptedCollection{
		change: func(f, u bson.M) (any, error) {
			if has(u, "$setOnInsert") {
				row := doc(u["$setOnInsert"])
				row["_id"] = id
				return row, nil
			}
			set := doc(u["$set"])
			return bson.M{
				"_id":         id,
				"eventID":     e.ID,
				"status":      "processing",
				"attempts":    1,
				"leaseToken":  set["leaseToken"],
				"lockedUntil": set["lockedUntil"],
			}, nil
		},
		update: func(f, u bson.M) (int64, error) { return 1, nil },
	}

	// 1. Successful delivery records wait_ms (~3000ms) and item_ms ok.
	okDef := Definition{ID: "test-consumer", Topic: e.Topic, MaxAge: 5 * time.Minute, Handler: func(context.Context, *core.Env, Event) error {
		return nil
	}}
	if status, err := s.process(t.Context(), okDef, rt, e); err != nil || status != "succeeded" {
		t.Fatalf("success process = %q %v", status, err)
	}

	// 2. Retryable handler failure records item_ms error and retries=1.
	retryDef := Definition{ID: "test-consumer", Topic: e.Topic, MaxAge: 5 * time.Minute, Handler: func(context.Context, *core.Env, Event) error {
		return errors.New("upstream 503")
	}}
	if status, err := s.process(t.Context(), retryDef, rt, e); err != nil || status != "retry" {
		t.Fatalf("retry process = %q %v", status, err)
	}

	_ = env.DrainTelemetry(context.Background())

	if r, ok := sink.Find("domain-events.item_ms", "ok"); !ok || r.Count != 1 {
		t.Fatalf("item_ms ok = %+v %v", r, ok)
	}
	if r, ok := sink.Find("domain-events.item_ms", "error"); !ok || r.Count != 1 {
		t.Fatalf("item_ms error = %+v %v", r, ok)
	}
	if r, ok := sink.Find("domain-events.wait_ms", "ok"); !ok || r.Count != 2 || r.Sum < 6000 {
		t.Fatalf("wait_ms = %+v %v", r, ok)
	}
	if r, ok := sink.Find("domain-events.retries", "ok"); !ok || r.Count != 1 {
		t.Fatalf("retries = %+v %v", r, ok)
	}
	if _, ok := sink.Find("domain-events.pass_ms", "ok"); ok {
		t.Fatal("consumer process must not emit pass_ms")
	}
}
