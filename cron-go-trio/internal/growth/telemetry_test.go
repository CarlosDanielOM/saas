package growth

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/workertest"
	"github.com/redis/go-redis/v9"
)

func assertDeadAdded(t *testing.T, sink *workertest.TelemetrySink, want int64) {
	t.Helper()
	r, ok := sink.Find("growth-delivery.dead_added", "ok")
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

type scriptedQueue struct {
	rows     []row
	lease    string
	onSettle func(token string, ids []string, update M) (int64, error)
}

func (q *scriptedQueue) claim(_ context.Context, token string, _ time.Time) ([]row, error) {
	q.lease = token
	rows := q.rows
	q.rows = nil
	return rows, nil
}

func (q *scriptedQueue) settle(_ context.Context, token string, ids []string, update M) (int64, error) {
	if q.onSettle != nil {
		return q.onSettle(token, ids, update)
	}
	if token == q.lease {
		return int64(len(ids)), nil
	}
	return 0, nil
}

func newGrowthTelemetryEnv(t *testing.T) (*core.Env, *workertest.TelemetrySink) {
	t.Helper()
	sink := &workertest.TelemetrySink{}
	env := core.NewEnv(nil)
	env.Vars = core.MapVars{"DRAGONFLY_HOST": "offline"}
	env.TelemetryPhase = 10 * time.Second
	env.NewTelemetryClient = func(*redis.Options) core.TelemetryClient { return sink }
	env.StartTelemetry()
	env.BindWorker("growth-delivery", core.WorkerQueue{})
	t.Cleanup(func() { _ = env.DrainTelemetry(context.Background()) })
	return env, sink
}

func TestGrowthDeliveryTelemetryDeadAdded(t *testing.T) {
	mixedSender := func(_ context.Context, b []string) reply {
		if slices.Contains(b, "r1") || slices.Contains(b, "r2") {
			return reply{kind: "rejected"}
		}
		return reply{kind: "retry"}
	}

	t.Run("confirmed rejected and exhausted writes count exact modified rows", func(t *testing.T) {
		env, sink := newGrowthTelemetryEnv(t)
		q := &scriptedQueue{rows: []row{{"r1", "r1", 1}, {"r2", "r2", 1}, {"e1", "e1", 100}, {"retry1", "retry1", 2}}}
		d := &drain{env: env, store: q, now: func() time.Time { return epoch }, stopping: context.Background(), deliver: mixedSender, counts: &queueCounts{}}
		if err := d.run(t.Context()); err != nil || d.rejected != 2 || d.exhausted != 1 || d.retried != 1 {
			t.Fatalf("drain = %+v err=%v", d, err)
		}
		_ = env.DrainTelemetry(context.Background())
		assertDeadAdded(t, sink, 3)
	})

	t.Run("lost lease modifies zero rows and does not count", func(t *testing.T) {
		env, sink := newGrowthTelemetryEnv(t)
		q := &scriptedQueue{
			rows:     []row{{"r1", "r1", 1}, {"r2", "r2", 1}, {"e1", "e1", 100}, {"retry1", "retry1", 2}},
			onSettle: func(string, []string, M) (int64, error) { return 0, nil },
		}
		d := &drain{env: env, store: q, now: func() time.Time { return epoch }, stopping: context.Background(), deliver: mixedSender, counts: &queueCounts{}}
		if err := d.run(t.Context()); err != nil || d.rejected != 2 || d.exhausted != 1 {
			t.Fatalf("drain = %+v err=%v", d, err)
		}
		_ = env.DrainTelemetry(context.Background())
		assertDeadAdded(t, sink, 0)
	})

	t.Run("partial lease loss counts only modified rows", func(t *testing.T) {
		env, sink := newGrowthTelemetryEnv(t)
		q := &scriptedQueue{
			rows: []row{{"r1", "r1", 1}, {"r2", "r2", 1}},
			onSettle: func(_ string, _ []string, u M) (int64, error) {
				if doc.String(u, "$set.dead") == "rejected" {
					return 1, nil
				}
				return 0, nil
			},
		}
		d := &drain{env: env, store: q, now: func() time.Time { return epoch }, stopping: context.Background(), deliver: mixedSender, counts: &queueCounts{}}
		if err := d.run(t.Context()); err != nil || d.rejected != 2 {
			t.Fatalf("drain = %+v err=%v", d, err)
		}
		_ = env.DrainTelemetry(context.Background())
		assertDeadAdded(t, sink, 1)
	})

	t.Run("failed dead write does not count", func(t *testing.T) {
		env, sink := newGrowthTelemetryEnv(t)
		q := &scriptedQueue{
			rows: []row{{"r1", "r1", 1}, {"r2", "r2", 1}, {"e1", "e1", 100}, {"retry1", "retry1", 2}},
			onSettle: func(_ string, _ []string, u M) (int64, error) {
				if doc.String(u, "$set.dead") == "rejected" {
					return 0, errors.New("db down")
				}
				return 1, nil
			},
		}
		d := &drain{env: env, store: q, now: func() time.Time { return epoch }, stopping: context.Background(), deliver: mixedSender, counts: &queueCounts{}}
		if err := d.run(t.Context()); err == nil {
			t.Fatal("expected settle error")
		}
		_ = env.DrainTelemetry(context.Background())
		assertDeadAdded(t, sink, 0)
	})

	t.Run("earlier confirmed dead settle still counts if later dead settle fails", func(t *testing.T) {
		env, sink := newGrowthTelemetryEnv(t)
		q := &scriptedQueue{
			rows: []row{{"r1", "r1", 1}, {"r2", "r2", 1}, {"e1", "e1", 100}, {"retry1", "retry1", 2}},
			onSettle: func(_ string, ids []string, u M) (int64, error) {
				if doc.String(u, "$set.dead") == "attempts" {
					return 0, errors.New("db down")
				}
				return int64(len(ids)), nil
			},
		}
		d := &drain{env: env, store: q, now: func() time.Time { return epoch }, stopping: context.Background(), deliver: mixedSender, counts: &queueCounts{}}
		if err := d.run(t.Context()); err == nil {
			t.Fatal("expected attempts settle error")
		}
		_ = env.DrainTelemetry(context.Background())
		assertDeadAdded(t, sink, 2)
	})

	t.Run("ok retry and halt transitions do not count dead", func(t *testing.T) {
		env, sink := newGrowthTelemetryEnv(t)
		for _, kind := range []string{"ok", "retry", "halt"} {
			q := &scriptedQueue{rows: []row{{"a", "a", 1}, {"b", "b", 2}}}
			d := &drain{
				env: env, store: q, now: func() time.Time { return epoch }, stopping: context.Background(),
				deliver: func(_ context.Context, b []string) reply {
					if kind == "ok" {
						return reply{kind: "ok", accepted: len(b)}
					}
					return reply{kind: kind}
				},
				counts: &queueCounts{},
			}
			if err := d.run(t.Context()); err != nil {
				t.Fatal(kind, err)
			}
		}
		_ = env.DrainTelemetry(context.Background())
		assertDeadAdded(t, sink, 0)
	})
}
