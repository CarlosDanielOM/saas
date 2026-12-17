package queue

import (
	"context"
	"errors"
	"testing"

	"dimacron/internal/doc"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestEnqueueDedupesAtomicallyAndSurvivesLostReplies(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	input := EnqueueInput{Job: "summary", QueueKey: "queue", DedupeToken: "session:summary", DedupeSeconds: 120}
	h.redis.loseReply = 1
	if _, err := h.queue.Enqueue(ctx, input); err == nil {
		t.Fatal("lost reply must surface")
	}
	replay, err := h.queue.Enqueue(ctx, input)
	if err != nil || replay.Enqueued || replay.Message != MessageQueuedRecently {
		t.Fatalf("replay = %+v %v", replay, err)
	}
	if got := len(h.redis.list("queue")); got != 1 {
		t.Fatalf("queue length %d, want exactly one push", got)
	}
	call := h.redis.calls[0]
	if call.Script != EnqueueDeduplicated.Name || call.Keys[0] != "cron:jobs:dedupe:session:summary" || call.Keys[1] != "queue" || call.Args[0] != "120" {
		t.Fatalf("call = %+v", call)
	}
	pushed := mustParse(t, h.redis.list("queue")[0])
	if pushed.DedupeKey != replay.Job.DedupeKey {
		t.Fatal("pushed payload carries the dedupe key")
	}
}

func TestEnqueueLeavesNoMarkerWhenThePushFails(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	input := EnqueueInput{Job: "summary", DedupeToken: "session:summary"}
	h.redis.failPush[JobsQueueKey] = true
	if _, err := h.queue.Enqueue(ctx, input); err == nil {
		t.Fatal("wrong-type queue must fail")
	}
	if _, ok := h.redis.value("cron:jobs:dedupe:session:summary"); ok {
		t.Fatal("failed push left a dedupe marker")
	}
	h.redis.failPush[JobsQueueKey] = false
	h.redis.fail = errors.New("cache unavailable")
	if _, err := h.queue.Enqueue(ctx, input); err == nil {
		t.Fatal("unavailable cache must fail")
	}
	h.redis.fail = nil
	result, err := h.queue.Enqueue(ctx, input)
	if err != nil || !result.Enqueued {
		t.Fatalf("recovered enqueue = %+v %v", result, err)
	}
	if call := h.redis.calls[len(h.redis.calls)-1]; call.Args[0] != "900" {
		t.Fatalf("default dedupe = %s", call.Args[0])
	}
}

func TestAutomaticSessionAcceptanceOutlivesDedupeExpiry(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	data := bson.D{{Key: "source", Value: "stream_offline"}, {Key: "sessionID", Value: "séance"}}
	input := EnqueueInput{Job: "summary", DedupeToken: "session:automatic-summary", Data: data}
	h.redis.loseReply = 1
	if _, err := h.queue.Enqueue(ctx, input); err == nil {
		t.Fatal("lost reply must surface")
	}
	// The worker deleting the dedupe marker is not permission to resend.
	if err := h.queue.ClearDedupe(ctx, "cron:jobs:dedupe:session:automatic-summary"); err != nil {
		t.Fatal(err)
	}
	if result, _ := h.queue.Enqueue(ctx, input); result.Enqueued {
		t.Fatal("automatic job enqueued twice")
	}
	call := h.redis.calls[len(h.redis.calls)-1]
	if len(call.Keys) != 3 || call.Keys[2] != "cron:jobs:accepted:summary::séance" {
		t.Fatalf("acceptance key = %v", call.Keys)
	}
	corrected := input
	corrected.DedupeToken = "corrected-stream-id"
	if result, _ := h.queue.Enqueue(ctx, corrected); result.Enqueued {
		t.Fatal("acceptance must hold across stream-ID corrections")
	}
	manual := input
	manual.Data = doc.With(data, "source", "manual")
	if result, _ := h.queue.Enqueue(ctx, manual); !result.Enqueued {
		t.Fatal("manual jobs keep short-lived dedupe")
	}
	if got := len(h.redis.list(JobsQueueKey)); got != 2 {
		t.Fatalf("pushes = %d", got)
	}
	h.clock.Advance(901e9)
	if result, _ := h.queue.Enqueue(ctx, manual); !result.Enqueued {
		t.Fatal("manual dedupe expires")
	}
}

func TestEnqueueValidatesAndBuildsDefaults(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	invalid, err := h.queue.Enqueue(ctx, EnqueueInput{Job: " \t"})
	if err != nil || invalid.Enqueued || invalid.Message != MessageInvalidJob || invalid.Job.ID == "" || len(h.redis.calls) != 0 {
		t.Fatalf("invalid = %+v %v", invalid, err)
	}
	h.vars[envJobsDedupe] = "30"
	result, err := h.queue.Enqueue(ctx, EnqueueInput{Job: "x", ChannelID: " 漢 ", UserID: "u", DedupeSeconds: 0})
	if err != nil || !result.Enqueued {
		t.Fatal(err)
	}
	call := h.redis.calls[0]
	if call.Keys[0] != "cron:jobs:dedupe:x:漢:u" || call.Args[0] != "60" {
		t.Fatalf("default token/ttl = %v %v", call.Keys, call.Args)
	}
	if result.Job.ChannelID != "漢" || result.Job.RequestedAt != "2026-11-02T00:00:00.000Z" {
		t.Fatalf("job = %+v", result.Job)
	}
	if call.Args[1] != Serialize(result.Job) {
		t.Fatal("the pushed bytes are the serialized job")
	}
}
