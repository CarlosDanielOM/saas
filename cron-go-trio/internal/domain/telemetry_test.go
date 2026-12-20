package domain

import (
	"context"
	"errors"
	"testing"
	"time"

	"dimacron/internal/core"
	docutil "dimacron/internal/doc"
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
	var due time.Time
	s.deliveries = scriptedCollection{
		change: func(f, u bson.M) (any, error) {
			if has(u, "$setOnInsert") {
				row := doc(u["$setOnInsert"])
				row["_id"] = id
				if !due.IsZero() {
					row["status"], row["nextAttemptAt"] = "retry", due
				}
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

	// A follow awaiting a possible late stream start is normal work.
	waitDef := Definition{ID: "stream-analytics-v1", Topic: e.Topic, Handler: func(context.Context, *core.Env, Event) error {
		return Missing("metric-session:42")
	}}
	if status, err := s.process(t.Context(), waitDef, rt, e); err != nil || status != "retry-scheduled" {
		t.Fatalf("follow session check = %q %v", status, err)
	}
	due = e.JournaledAt.Add(15 * time.Minute)
	clock.now = due.Add(time.Second)
	if status, err := s.process(t.Context(), waitDef, rt, e); err != nil || status != "skipped" {
		t.Fatalf("offline follow = %q %v", status, err)
	}
	_ = env.DrainTelemetry(context.Background())

	assertDeadAdded(t, sink, 0)
	for _, check := range []struct {
		kind, outcome string
		count         int
	}{
		{"queue_run", "deferred", 1}, {"queue_run", "ok", 1}, {"queue_run", "error", 0},
		{"queue_total", "ok", 1}, {"queue_wait", "ok", 2},
	} {
		r, _ := sink.FindKind(check.kind, waitDef.ID, check.outcome)
		if r.Count != check.count || check.kind == "queue_wait" && r.Sum != 4000 {
			t.Errorf("%+v got %+v", check, r)
		}
	}
	if r, ok := sink.FindKind("queue_run", retryDef.ID, "error"); !ok || r.Count != 1 {
		t.Fatalf("handler failure = %+v %v", r, ok)
	}
	if r, ok := sink.Find("domain-events.item_ms", "ok"); !ok || r.Count != 3 {
		t.Fatalf("item_ms ok = %+v %v", r, ok)
	}
	if r, ok := sink.Find("domain-events.item_ms", "error"); !ok || r.Count != 1 {
		t.Fatalf("item_ms error = %+v %v", r, ok)
	}
	if r, ok := sink.Find("domain-events.wait_ms", "ok"); !ok || r.Count != 4 || r.Sum != 10000 {
		t.Fatalf("wait_ms = %+v %v", r, ok)
	}
	if r, ok := sink.Find("domain-events.retries", "ok"); !ok || r.Count != 1 {
		t.Fatalf("retries = %+v %v", r, ok)
	}
	if _, ok := sink.Find("domain-events.pass_ms", "ok"); ok {
		t.Fatal("consumer process must not emit pass_ms")
	}
}

func assertDeadAdded(t *testing.T, sink *workertest.TelemetrySink, want int64) {
	t.Helper()
	r, ok := sink.Find("domain-events.dead_added", "ok")
	if want == 0 {
		if ok {
			t.Fatalf("dead_added = %+v, want none", r)
		}
		return
	}
	if !ok || r.Sum != float64(want) {
		t.Fatalf("dead_added = %+v (ok=%v), want sum %d", r, ok, want)
	}
}

func newDomainTelemetryEnv(t *testing.T, now time.Time, args ...string) (*core.Env, *workertest.TelemetrySink) {
	t.Helper()
	sink := &workertest.TelemetrySink{}
	env := core.NewEnv(args)
	env.Vars = core.MapVars{"DRAGONFLY_HOST": "offline"}
	env.Clock = &testClock{now: now}
	env.TelemetryPhase = 10 * time.Second
	env.NewTelemetryClient = func(*redis.Options) core.TelemetryClient { return sink }
	env.StartTelemetry()
	env.BindWorker("domain-events", core.WorkerQueue{})
	t.Cleanup(func() { _ = env.DrainTelemetry(context.Background()) })
	return env, sink
}

func TestDomainTelemetryDeadAdded(t *testing.T) {
	e := followEvent()

	t.Run("post-claim exhausted handler dead counts once", func(t *testing.T) {
		env, sink := newDomainTelemetryEnv(t, e.JournaledAt.Add(time.Second), "--worker=domain-events", "--consumer=test-consumer")
		id := bson.NewObjectID()
		s := Store{env: env, Batch: 1, Lease: time.Minute, MaxAttempts: 1}
		s.deliveries = scriptedCollection{
			change: func(f, u bson.M) (any, error) {
				if has(u, "$setOnInsert") {
					row := doc(u["$setOnInsert"])
					row["_id"] = id
					return row, nil
				}
				set := doc(u["$set"])
				return bson.M{
					"_id": id, "eventID": e.ID, "status": "processing", "attempts": 1,
					"leaseToken": set["leaseToken"], "lockedUntil": set["lockedUntil"],
				}, nil
			},
			update: func(f, u bson.M) (int64, error) { return 1, nil },
		}
		def := Definition{ID: "test-consumer", Topic: e.Topic, MaxAge: 5 * time.Minute, Handler: func(context.Context, *core.Env, Event) error {
			return errors.New("permanent failure")
		}}
		if status, err := s.process(t.Context(), def, &observer{}, e); err != nil || status != "dead" {
			t.Fatalf("process = %q %v", status, err)
		}
		_ = env.DrainTelemetry(context.Background())
		assertDeadAdded(t, sink, 1)
	})

	t.Run("pre-claim interrupted attempt exhaustion counts once", func(t *testing.T) {
		env, sink := newDomainTelemetryEnv(t, e.JournaledAt.Add(time.Second), "--worker=domain-events", "--consumer=test-consumer")
		id := bson.NewObjectID()
		s := Store{env: env, Batch: 1, Lease: time.Minute, MaxAttempts: 3}
		s.deliveries = scriptedCollection{
			change: func(f, u bson.M) (any, error) {
				return bson.M{"_id": id, "eventID": e.ID, "status": "pending", "attempts": 3}, nil
			},
			update: func(f, u bson.M) (int64, error) { return 1, nil },
		}
		def := Definition{ID: "test-consumer", Topic: e.Topic, MaxAge: 5 * time.Minute}
		if status, err := s.process(t.Context(), def, &observer{}, e); err != nil || status != "dead" {
			t.Fatalf("process = %q %v", status, err)
		}
		_ = env.DrainTelemetry(context.Background())
		assertDeadAdded(t, sink, 1)
	})

	t.Run("drain missing journal dead counts once", func(t *testing.T) {
		env, sink := newDomainTelemetryEnv(t, e.JournaledAt, "--worker=domain-events", "--consumer=test-consumer")
		old := docutil.NewUUID()
		d := delivery{ID: bson.NewObjectID(), EventID: e.ID, Status: "processing", Token: &old, LockedUntil: e.JournaledAt.Add(-time.Second)}
		s := Store{Batch: 1, env: env}
		s.journal = scriptedCollection{one: func(bson.M) any { return nil }, find: func(bson.M) []any { return []any{} }}
		s.checkpoints = scriptedCollection{one: func(bson.M) any { return nil }}
		s.deliveries = scriptedCollection{
			find:   func(bson.M) []any { return []any{d} },
			update: func(f, u bson.M) (int64, error) { return 1, nil },
		}
		r, err := s.Drain(t.Context(), Definition{ID: "test-consumer", Topic: e.Topic}, &observer{})
		if err != nil || r.Dead != 1 {
			t.Fatalf("drain = %+v %v", r, err)
		}
		_ = env.DrainTelemetry(context.Background())
		assertDeadAdded(t, sink, 1)
	})

	t.Run("dispatch policy dead counts once", func(t *testing.T) {
		env, sink := newDomainTelemetryEnv(t, e.JournaledAt, "--worker=domain-events")
		id := bson.NewObjectID()
		badEvent := bson.M{
			"_id": e.ID, "eventKey": e.EventKey, "topic": e.Topic,
			"schemaVersion": 1, "journaledAt": e.JournaledAt, "expiresAt": e.ExpiresAt,
		}
		s := Store{env: env, Batch: 10}
		s.journal = scriptedCollection{
			find: func(f bson.M) []any {
				if f["dispatchPending"] == true {
					return []any{badEvent}
				}
				return []any{eventRef{e.ID}}
			},
			many: func(bson.M, bson.M) {},
		}
		s.deliveries = scriptedCollection{
			change: func(f, u bson.M) (any, error) {
				row := doc(u["$setOnInsert"])
				row["_id"] = id
				return row, nil
			},
			update: func(f, u bson.M) (int64, error) { return 1, nil },
		}
		if n, err := s.Dispatch(t.Context(), []Definition{{ID: "age-limited", Topic: e.Topic, MaxAge: time.Minute}}); err != nil || n != 1 {
			t.Fatalf("dispatch = %d %v", n, err)
		}
		_ = env.DrainTelemetry(context.Background())
		assertDeadAdded(t, sink, 1)
	})

	t.Run("already-dead re-read and skipped policy do not count", func(t *testing.T) {
		env, sink := newDomainTelemetryEnv(t, e.JournaledAt.Add(10*time.Minute), "--worker=domain-events", "--consumer=test-consumer")
		id := bson.NewObjectID()
		s := Store{env: env, Batch: 1, Lease: time.Minute, MaxAttempts: 3}
		s.deliveries = scriptedCollection{
			change: func(f, u bson.M) (any, error) {
				return bson.M{"_id": id, "eventID": e.ID, "status": "dead", "attempts": 3}, nil
			},
			update: func(f, u bson.M) (int64, error) {
				t.Fatal("already-dead delivery must not update")
				return 0, nil
			},
		}
		def := Definition{ID: "test-consumer", Topic: e.Topic, MaxAge: time.Minute}
		if status, err := s.process(t.Context(), def, &observer{}, e); err != nil || status != "already-complete" {
			t.Fatalf("already-dead process = %q %v", status, err)
		}

		s.deliveries = scriptedCollection{
			change: func(f, u bson.M) (any, error) {
				return bson.M{"_id": id, "eventID": e.ID, "status": "pending", "attempts": 0}, nil
			},
			update: func(f, u bson.M) (int64, error) { return 1, nil },
		}
		if status, err := s.process(t.Context(), def, &observer{}, e); err != nil || status != "skipped" {
			t.Fatalf("skipped process = %q %v", status, err)
		}
		_ = env.DrainTelemetry(context.Background())
		assertDeadAdded(t, sink, 0)
	})

	t.Run("failed write and lost ownership do not count", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			modified int64
			err      error
		}{
			{name: "mongo error", modified: 0, err: errors.New("mongo down")},
			{name: "lost ownership", modified: 0, err: nil},
		} {
			t.Run(tc.name, func(t *testing.T) {
				env, sink := newDomainTelemetryEnv(t, e.JournaledAt.Add(time.Second), "--worker=domain-events", "--consumer=test-consumer")
				id := bson.NewObjectID()
				s := Store{env: env, Batch: 1, Lease: time.Minute, MaxAttempts: 1}
				s.deliveries = scriptedCollection{
					change: func(f, u bson.M) (any, error) {
						if has(u, "$setOnInsert") {
							row := doc(u["$setOnInsert"])
							row["_id"] = id
							return row, nil
						}
						set := doc(u["$set"])
						return bson.M{
							"_id": id, "eventID": e.ID, "status": "processing", "attempts": 1,
							"leaseToken": set["leaseToken"], "lockedUntil": set["lockedUntil"],
						}, nil
					},
					update: func(f, u bson.M) (int64, error) { return tc.modified, tc.err },
				}
				def := Definition{ID: "test-consumer", Topic: e.Topic, MaxAge: 5 * time.Minute, Handler: func(context.Context, *core.Env, Event) error {
					return errors.New("permanent failure")
				}}
				if _, err := s.process(t.Context(), def, &observer{}, e); err == nil {
					t.Fatal("expected update failure")
				}
				_ = env.DrainTelemetry(context.Background())
				assertDeadAdded(t, sink, 0)
			})
		}
	})
}
