package vodcliprecommender

import (
	"context"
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
