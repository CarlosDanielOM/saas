package vodcliprecommender

import (
	"context"
	"errors"
	"testing"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/queue"
	"dimacron/internal/workertest"
	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestClipTelemetryDeferralExcludedAndExecutionTimed(t *testing.T) {
	now := time.Date(2026, 11, 2, 0, 5, 0, 0, time.UTC)

	// 1. Future notBeforeUnix job is deferred without recording item_ms or retries.
	futureJob := queue.Job{
		ID: "deferred", Job: queue.ClipAnalysisJob, ChannelID: "42",
		RequestedAt: doc.ISOTime(now),
		Data:        bson.D{{Key: "notBeforeUnix", Value: float64(now.Add(10 * time.Minute).Unix())}},
	}
	rawFuture := queue.Serialize(futureJob)
	w1, _, ctx1 := newDelivery(t, now, futureJob, rawFuture)
	sink1 := &workertest.TelemetrySink{}
	w1.env.Vars = core.MapVars{"DRAGONFLY_HOST": "offline"}
	w1.env.NewTelemetryClient = func(*redis.Options) core.TelemetryClient { return sink1 }
	w1.env.StartTelemetry()
	w1.env.BindWorker("vod-clip-recommender", core.WorkerQueue{})
	defer w1.env.DrainTelemetry(context.Background())

	if _, err := w1.receive(ctx1, rawFuture); err != nil {
		t.Fatal(err)
	}
	_ = w1.env.DrainTelemetry(context.Background())
	if _, ok := sink1.Find("vod-clip-recommender.item_ms", "ok"); ok {
		t.Fatal("deferred future job must not emit item_ms ok")
	}
	if _, ok := sink1.Find("vod-clip-recommender.item_ms", "error"); ok {
		t.Fatal("deferred future job must not emit item_ms error")
	}
	if _, ok := sink1.Find("vod-clip-recommender.retries", "ok"); ok {
		t.Fatal("deferred future job must not emit retries")
	}

	// 2. Due job that enters Process and is interrupted records wait_ms (>= 3s) and item_ms error.
	dueJob := queue.Job{
		ID: "due", Job: queue.ClipAnalysisJob, ChannelID: "42",
		RequestedAt: doc.ISOTime(now.Add(-3 * time.Second)),
	}
	rawDue := queue.Serialize(dueJob)
	w2, d2, ctx2 := newDelivery(t, now, dueJob, rawDue)
	sink2 := &workertest.TelemetrySink{}
	w2.env.Vars = core.MapVars{"DRAGONFLY_HOST": "offline"}
	w2.env.NewTelemetryClient = func(*redis.Options) core.TelemetryClient { return sink2 }
	w2.env.StartTelemetry()
	w2.env.BindWorker("vod-clip-recommender", core.WorkerQueue{})
	defer w2.env.DrainTelemetry(context.Background())
	checks := 0
	d2.onActive = func(context.Context) {
		checks++
		if checks == 1 {
			w2.stop(context.Canceled)
		}
	}
	if _, err := w2.receive(ctx2, rawDue); err != nil {
		t.Fatal(err)
	}
	_ = w2.env.DrainTelemetry(context.Background())
	if r, ok := sink2.Find("vod-clip-recommender.item_ms", "error"); !ok || r.Count != 1 {
		t.Fatalf("item_ms error = %+v %v", r, ok)
	}
	if r, ok := sink2.Find("vod-clip-recommender.wait_ms", "ok"); !ok || r.Count != 1 || r.Sum < 3000 {
		t.Fatalf("wait_ms = %+v %v", r, ok)
	}
}

func assertDeadAdded(t *testing.T, sink *workertest.TelemetrySink, want int64) {
	t.Helper()
	r, ok := sink.Find("vod-clip-recommender.dead_added", "ok")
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

func attachClipTelemetry(t *testing.T, w *worker) *workertest.TelemetrySink {
	t.Helper()
	sink := &workertest.TelemetrySink{}
	w.env.Vars = core.MapVars{"DRAGONFLY_HOST": "offline"}
	w.env.TelemetryPhase = 10 * time.Second
	w.env.NewTelemetryClient = func(*redis.Options) core.TelemetryClient { return sink }
	w.env.StartTelemetry()
	w.env.BindWorker("vod-clip-recommender", core.WorkerQueue{})
	t.Cleanup(func() { _ = w.env.DrainTelemetry(context.Background()) })
	return sink
}

type rawDeadRedis struct {
	queue.Redis
	reply int64
	err   error
	dead  []string
}

func (r *rawDeadRedis) Eval(_ context.Context, s *queue.Script, _ []string, args ...string) (any, error) {
	if s != queue.DeadLetterClaim {
		return nil, errors.New("unexpected script: " + s.Name)
	}
	if r.err != nil {
		return nil, r.err
	}
	if r.reply == 1 {
		r.dead = append(r.dead, args[2])
	}
	return r.reply, nil
}

type mirrorFailRedis struct {
	deliveryRedis
	rpushErr error
}

func (r mirrorFailRedis) RPush(ctx context.Context, key, payload string) error {
	if r.rpushErr != nil {
		return r.rpushErr
	}
	return r.deliveryRedis.RPush(ctx, key, payload)
}

func TestClipTelemetryDeadAdded(t *testing.T) {
	now := time.Date(2026, 11, 2, 0, 5, 0, 0, time.UTC)

	t.Run("invalid and unsupported raw transfers count when moved", func(t *testing.T) {
		rd := &rawDeadRedis{reply: 1}
		env := core.NewEnv(nil)
		env.Clock = &fixedClock{t: now}
		q := queue.New(queue.Deps{Now: env.Clock.Now, Redis: func(context.Context) (queue.Redis, error) { return rd, nil }})
		lease := q.Lock("lock", "owner", time.Minute)
		w := &worker{
			config:    settings(core.MapVars{}),
			env:       env,
			q:         q,
			lease:     lease,
			transport: q.Transport(queue.ClipQueueKey, queue.ClipProcessingKey, queue.ClipDeadLetterKey, lease),
		}
		sink := attachClipTelemetry(t, w)

		if _, err := w.receive(t.Context(), "{bad"); err != nil {
			t.Fatal(err)
		}
		if _, err := w.receive(t.Context(), `{"id":"u1","job":"other-job","channelID":"42"}`); err != nil {
			t.Fatal(err)
		}
		if len(rd.dead) != 2 {
			t.Fatalf("dead = %v", rd.dead)
		}
		_ = w.env.DrainTelemetry(context.Background())
		assertDeadAdded(t, sink, 2)
	})

	t.Run("unmoved or failed raw dead-letter transfer does not count", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			reply   int64
			err     error
			wantErr error
		}{
			{name: "not in processing", reply: 0},
			{name: "lease lost", reply: -1, wantErr: queue.ErrLeaseLost},
			{name: "redis error", err: errors.New("valkey down")},
		} {
			t.Run(tc.name, func(t *testing.T) {
				rd := &rawDeadRedis{reply: tc.reply, err: tc.err}
				env := core.NewEnv(nil)
				env.Clock = &fixedClock{t: now}
				q := queue.New(queue.Deps{Now: env.Clock.Now, Redis: func(context.Context) (queue.Redis, error) { return rd, nil }})
				lease := q.Lock("lock", "owner", time.Minute)
				w := &worker{
					config:    settings(core.MapVars{}),
					env:       env,
					q:         q,
					lease:     lease,
					transport: q.Transport(queue.ClipQueueKey, queue.ClipProcessingKey, queue.ClipDeadLetterKey, lease),
				}
				sink := attachClipTelemetry(t, w)

				_, err := w.receive(t.Context(), "{bad")
				if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want %v", err, tc.wantErr)
				}
				if tc.err != nil && err == nil {
					t.Fatal("expected redis error")
				}
				_ = w.env.DrainTelemetry(context.Background())
				assertDeadAdded(t, sink, 0)
			})
		}
	})

	t.Run("durable dead counts once without mirror double-count or terminal redelivery", func(t *testing.T) {
		j := queue.Job{ID: "expired", Job: queue.ClipAnalysisJob, ChannelID: "42", RequestedAt: doc.ISOTime(now.Add(-25 * time.Hour))}
		raw := queue.Serialize(j)
		w, d, ctx := newDelivery(t, now, j, raw)
		sink := attachClipTelemetry(t, w)

		if _, err := w.receive(ctx, raw); err != nil {
			t.Fatal(err)
		}
		if _, err := w.receive(ctx, raw); err != nil {
			t.Fatal(err)
		}
		if d.intent.Status != queue.StatusDead {
			t.Fatalf("status = %s", d.intent.Status)
		}
		_ = w.env.DrainTelemetry(context.Background())
		assertDeadAdded(t, sink, 1)
	})

	t.Run("durable dead still counts when best-effort mirror fails", func(t *testing.T) {
		j := queue.Job{ID: "mirror-fail", Job: queue.ClipAnalysisJob, ChannelID: "42", RequestedAt: doc.ISOTime(now.Add(-25 * time.Hour))}
		raw := queue.Serialize(j)
		w, d, ctx := newDelivery(t, now, j, raw)
		q := queue.New(queue.Deps{
			Now: d.clock.Now,
			Redis: func(context.Context) (queue.Redis, error) {
				return mirrorFailRedis{deliveryRedis: deliveryRedis{state: d}, rpushErr: errors.New("valkey down")}, nil
			},
			Intents: func(context.Context) (queue.IntentStore, error) { return d, nil },
		})
		w.q = q
		w.lease = q.Lock("lock", "owner", time.Minute)
		w.transport = q.Transport(queue.ClipQueueKey, queue.ClipProcessingKey, queue.ClipDeadLetterKey, w.lease)
		sink := attachClipTelemetry(t, w)

		if _, err := w.receive(ctx, raw); err != nil {
			t.Fatal(err)
		}
		if d.intent.Status != queue.StatusDead {
			t.Fatalf("status = %s", d.intent.Status)
		}
		_ = w.env.DrainTelemetry(context.Background())
		assertDeadAdded(t, sink, 1)
	})

	t.Run("durable dead does not count on claim conflict or lease loss", func(t *testing.T) {
		for _, tc := range []struct {
			name               string
			conflict, lockLost bool
			wantErr            error
		}{
			{name: "claim conflict", conflict: true, wantErr: queue.ErrClaimLost},
			{name: "lease lost", lockLost: true, wantErr: queue.ErrLeaseLost},
		} {
			t.Run(tc.name, func(t *testing.T) {
				j := queue.Job{ID: "lost", Job: queue.ClipAnalysisJob, ChannelID: "42", RequestedAt: doc.ISOTime(now.Add(-25 * time.Hour))}
				raw := queue.Serialize(j)
				w, d, ctx := newDelivery(t, now, j, raw)
				d.conflict, d.lockLost = tc.conflict, tc.lockLost
				sink := attachClipTelemetry(t, w)

				if _, err := w.receive(ctx, raw); !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want %v", err, tc.wantErr)
				}
				_ = w.env.DrainTelemetry(context.Background())
				assertDeadAdded(t, sink, 0)
			})
		}
	})

	t.Run("uncertain delivery does not count dead", func(t *testing.T) {
		j := queue.Job{ID: "uncertain", Job: queue.ClipAnalysisJob, ChannelID: "42", RequestedAt: doc.ISOTime(now)}
		raw := queue.Serialize(j)
		w, d, ctx := newDelivery(t, now, j, raw)
		sink := attachClipTelemetry(t, w)
		checks := 0
		d.onActive = func(context.Context) {
			checks++
			if checks == 1 {
				w.stop(context.Canceled)
			}
		}
		if _, err := w.receive(ctx, raw); err != nil {
			t.Fatal(err)
		}
		if d.intent.Status != queue.StatusUncertain {
			t.Fatalf("status = %s", d.intent.Status)
		}
		_ = w.env.DrainTelemetry(context.Background())
		assertDeadAdded(t, sink, 0)
	})
}
