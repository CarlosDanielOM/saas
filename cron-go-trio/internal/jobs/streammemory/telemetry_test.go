package streammemory

import (
	"context"
	"testing"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/memory"
	"dimacron/internal/queue"
	"dimacron/internal/workertest"
	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestStreamMemoryTelemetryScheduleDeferSuccessAndRetry(t *testing.T) {
	now := time.Date(2026, 6, 1, 0, 45, 0, 0, time.UTC)
	sink := &workertest.TelemetrySink{}
	env := core.NewEnv(nil)
	env.Vars = core.MapVars{"DRAGONFLY_HOST": "offline"}
	env.Clock = &testClock{now: now}
	env.Log = silent{}
	env.Redis = offline{}
	env.NewTelemetryClient = func(*redis.Options) core.TelemetryClient { return sink }
	env.StartTelemetry()
	env.BindWorker("stream-memory", core.WorkerQueue{})
	defer env.DrainTelemetry(context.Background())

	cfg := readConfig(env)

	// 1. Scheduler tick on due UTC minute emits pass_ms + items=1.
	sched := scheduler{
		env:      env,
		channels: func(context.Context) ([]string, error) { return []string{"17"}, nil },
		enqueue: func(context.Context, queue.MaintenanceInput) (queue.ProducerResult, error) {
			return queue.ProducerResult{Enqueued: true}, nil
		},
	}
	if err := sched.tick(t.Context(), queue.Weekly, cfg.weekly, now); err != nil {
		t.Fatal(err)
	}

	// 2. Consumer: future notBeforeUnix deferral emits neither item_ms nor retries.
	c, intents, lists, _ := harness()
	c.env = env
	c.config = cfg
	futureJob := queue.Job{
		ID: "future", ChannelID: "17", Job: queue.StreamMemorySummaryJob,
		RequestedAt: doc.ISOTime(now),
		Data:        bson.D{{Key: "notBeforeUnix", Value: float64(now.Add(5 * time.Minute).Unix())}},
	}
	rawFuture := queue.Serialize(futureJob)
	lists.processing = []string{rawFuture}
	if err := c.process(t.Context(), rawFuture, queue.ClaimResult{Status: queue.Claimed, Job: futureJob, Claim: queue.Claim{Token: "token"}}); err != nil {
		t.Fatal(err)
	}

	// 3. Consumer: due claimed job succeeds -> wait_ms (>= 4s), item_ms ok.
	dueJob := queue.Job{
		ID: "due-ok", ChannelID: "17", Job: queue.StreamMemorySummaryJob,
		RequestedAt: doc.ISOTime(now.Add(-4 * time.Second)),
	}
	rawDue := queue.Serialize(dueJob)
	lists.processing = []string{rawDue}
	c.workflow = func(context.Context, memory.Input) (memory.Result, error) {
		return memory.Result{Status: "completed"}, nil
	}
	if err := c.process(t.Context(), rawDue, queue.ClaimResult{Status: queue.Claimed, Job: dueJob, Claim: queue.Claim{Token: "token"}}); err != nil {
		t.Fatal(err)
	}

	// 4. Consumer: failed retryable job -> item_ms error, retries=1.
	intents.terminal = false
	lists.processing = []string{rawDue}
	c.workflow = func(context.Context, memory.Input) (memory.Result, error) {
		return memory.Result{Failed: true, Message: "transient"}, nil
	}
	if err := c.process(t.Context(), rawDue, queue.ClaimResult{Status: queue.Claimed, Job: dueJob, Claim: queue.Claim{Token: "token"}}); err != nil {
		t.Fatal(err)
	}

	_ = env.DrainTelemetry(context.Background())

	if r, ok := sink.Find("stream-memory.pass_ms", "ok"); !ok || r.Count != 1 {
		t.Fatalf("pass_ms = %+v %v", r, ok)
	}
	if r, ok := sink.Find("stream-memory.items", "ok"); !ok || r.Count != 1 || r.Sum != 1 {
		t.Fatalf("items = %+v %v", r, ok)
	}
	if r, ok := sink.Find("stream-memory.item_ms", "ok"); !ok || r.Count != 1 {
		t.Fatalf("item_ms ok = %+v %v", r, ok)
	}
	if r, ok := sink.Find("stream-memory.item_ms", "error"); !ok || r.Count != 1 {
		t.Fatalf("item_ms error = %+v %v", r, ok)
	}
	if r, ok := sink.Find("stream-memory.wait_ms", "ok"); !ok || r.Count != 2 || r.Sum < 8000 {
		t.Fatalf("wait_ms = %+v %v", r, ok)
	}
	if r, ok := sink.Find("stream-memory.retries", "ok"); !ok || r.Count != 1 {
		t.Fatalf("retries = %+v %v", r, ok)
	}
}
