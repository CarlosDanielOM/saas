package followledger

import (
	"context"
	"errors"
	"testing"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/ledger"
	"dimacron/internal/queue"
	"dimacron/internal/workertest"
	"github.com/redis/go-redis/v9"
)

type fixedLedgerClock struct {
	clock
	now time.Time
}

func (c *fixedLedgerClock) Now() time.Time { return c.now }

func TestFollowLedgerTelemetryDailyAndQueued(t *testing.T) {
	now := time.Date(2026, 12, 17, 0, 5, 0, 0, time.UTC)
	sink := &workertest.TelemetrySink{}

	r, f := newRunner()
	env := core.NewEnv(nil)
	env.Vars = core.MapVars{"DRAGONFLY_HOST": "offline"}
	env.Clock = &fixedLedgerClock{now: now}
	env.NewTelemetryClient = func(*redis.Options) core.TelemetryClient { return sink }
	env.StartTelemetry()
	env.BindWorker("follow-ledger", core.WorkerQueue{})
	defer env.DrainTelemetry(context.Background())
	r.env = env

	// 1. Daily sweep with 1 channel succeeding.
	r.channels = func(context.Context) ([]string, error) { return []string{"10"}, nil }
	r.syncChannel = func(context.Context, string) ledger.Result {
		return ledger.Result{Stats: ledger.Stats{TotalFromAPI: 5}}
	}
	if err := r.daily(t.Context()); err != nil {
		t.Fatal(err)
	}

	// 2. Queued job with busy channel lock: requeues with retries=1, no item_ms.
	key := channelPrefix + ":42"
	f.owners[key] = "other"
	requestedAt := now.Add(-5 * time.Second).Format(time.RFC3339Nano)
	raw := `{"job":"follow-ledger-sync","id":"j1","channelID":"42","requestedAt":"` + requestedAt + `","dedupeKey":"k1"}`
	if err := r.handle(t.Context(), raw); err != nil {
		t.Fatal(err)
	}

	// 3. Queued job after lock freed: claimed and synced, records wait_ms (~5000ms) and item_ms ok.
	delete(f.owners, key)
	if err := r.handle(t.Context(), raw); err != nil {
		t.Fatal(err)
	}

	_ = env.DrainTelemetry(context.Background())

	if row, ok := sink.Find("follow-ledger.pass_ms", "ok"); !ok || row.Count != 1 {
		t.Fatalf("pass_ms ok = %+v %v", row, ok)
	}
	if row, ok := sink.Find("follow-ledger.items", "ok"); !ok || row.Count != 1 || row.Sum != 1 {
		t.Fatalf("items = %+v %v", row, ok)
	}
	if row, ok := sink.Find("follow-ledger.item_ms", "ok"); !ok || row.Count != 2 {
		t.Fatalf("item_ms ok = %+v %v", row, ok)
	}
	if row, ok := sink.Find("follow-ledger.wait_ms", "ok"); !ok || row.Count != 1 || row.Sum < 5000 {
		t.Fatalf("wait_ms = %+v %v", row, ok)
	}
	if row, ok := sink.Find("follow-ledger.retries", "ok"); !ok || row.Count != 1 {
		t.Fatalf("retries = %+v %v", row, ok)
	}
}

func assertDeadAdded(t *testing.T, sink *workertest.TelemetrySink, want int64) {
	t.Helper()
	r, ok := sink.Find("follow-ledger.dead_added", "ok")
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

type errRedis struct {
	*fakeRedis
	rpushErr error
	delErr   error
}

func (f *errRedis) RPush(ctx context.Context, key, value string) error {
	if f.rpushErr != nil {
		return f.rpushErr
	}
	return f.fakeRedis.RPush(ctx, key, value)
}

func (f *errRedis) Del(ctx context.Context, key string) error {
	if f.delErr != nil {
		return f.delErr
	}
	return f.fakeRedis.Del(ctx, key)
}

func newTelemetryRunner(t *testing.T) (*runner, *errRedis, *workertest.TelemetrySink) {
	t.Helper()
	now := time.Date(2026, 12, 17, 0, 5, 0, 0, time.UTC)
	sink := &workertest.TelemetrySink{}
	env := core.NewEnv(nil)
	env.Vars = core.MapVars{"DRAGONFLY_HOST": "offline"}
	env.Clock = &fixedLedgerClock{now: now}
	env.TelemetryPhase = 10 * time.Second
	env.NewTelemetryClient = func(*redis.Options) core.TelemetryClient { return sink }
	env.StartTelemetry()
	env.BindWorker("follow-ledger", core.WorkerQueue{})
	t.Cleanup(func() { _ = env.DrainTelemetry(context.Background()) })

	client := &errRedis{fakeRedis: &fakeRedis{owners: map[string]string{}, pushes: map[string][]string{}}}
	q := queue.New(queue.Deps{Redis: func(context.Context) (queue.Redis, error) { return client, nil }})
	r := &runner{config: configure(env), env: env, q: q, jobs: q.Transport(queue.JobsQueueKey, "", queue.JobsDeadLetterKey, nil)}
	return r, client, sink
}

func TestFollowLedgerTelemetryDeadAdded(t *testing.T) {
	t.Run("unsupported job counts once and discarded payloads do not", func(t *testing.T) {
		r, f, sink := newTelemetryRunner(t)
		for _, raw := range []string{"{", `{"job":"follow-ledger-sync","dedupeKey":"missing"}`, `{"job":"unsupported","dedupeKey":"dead"}`} {
			if err := r.handle(t.Context(), raw); err != nil {
				t.Fatal(err)
			}
		}
		if len(f.pushes[queue.JobsDeadLetterKey]) != 1 {
			t.Fatalf("dead pushes = %v", f.pushes[queue.JobsDeadLetterKey])
		}
		_ = r.env.DrainTelemetry(context.Background())
		assertDeadAdded(t, sink, 1)
	})

	t.Run("failed dead-letter write does not count", func(t *testing.T) {
		r, f, sink := newTelemetryRunner(t)
		f.rpushErr = errors.New("valkey down")
		if err := r.handle(t.Context(), `{"job":"unsupported","dedupeKey":"dead"}`); err == nil {
			t.Fatal("expected dead-letter error")
		}
		_ = r.env.DrainTelemetry(context.Background())
		assertDeadAdded(t, sink, 0)
	})

	t.Run("confirmed dead-letter write still counts if clear dedupe fails", func(t *testing.T) {
		r, f, sink := newTelemetryRunner(t)
		f.delErr = errors.New("del failed")
		if err := r.handle(t.Context(), `{"job":"unsupported","dedupeKey":"dead"}`); err == nil {
			t.Fatal("expected clear dedupe error")
		}
		if len(f.pushes[queue.JobsDeadLetterKey]) != 1 {
			t.Fatalf("dead pushes = %v", f.pushes[queue.JobsDeadLetterKey])
		}
		_ = r.env.DrainTelemetry(context.Background())
		assertDeadAdded(t, sink, 1)
	})
}
