package queue

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestEnqueueDeduplicatedUsesOneAtomicScriptAndSurvivesLostResponse(t *testing.T) {
	h := newQueueFixture(t)
	ctx := context.Background()
	h.redis.loseEnqueueResponse = true

	input := EnqueueInput{
		Job:           "summary",
		QueueKey:      "queue",
		DedupeToken:   "session:summary",
		DedupeSeconds: 120,
	}
	if _, err := h.client.Enqueue(ctx, input); err == nil || !strings.Contains(err.Error(), "Enqueue response lost") {
		t.Fatalf("expected lost response error, got %v", err)
	}
	replay, err := h.client.Enqueue(ctx, input)
	if err != nil {
		t.Fatalf("replay error: %v", err)
	}
	if replay.Enqueued {
		t.Fatal("replay must not enqueue twice")
	}
	if replay.Message != "Cron job already queued recently" {
		t.Fatalf("message = %q", replay.Message)
	}
	if len(h.redis.queue("queue")) != 1 {
		t.Fatalf("queue length = %d", len(h.redis.queue("queue")))
	}
	calls := h.redis.evalCallsFor(EnqueueDeduplicatedJobLua)
	if len(calls) != 2 {
		t.Fatalf("eval calls = %d", len(calls))
	}
	first := calls[0]
	if len(first.keys) != 2 || first.keys[0] != "cron:jobs:dedupe:session:summary" || first.keys[1] != "queue" {
		t.Fatalf("keys = %#v", first.keys)
	}
	if len(first.args) != 2 || first.args[0] != "120" {
		t.Fatalf("args = %#v", first.args)
	}
	var payload Job
	if err := json.Unmarshal([]byte(first.args[1]), &payload); err != nil {
		t.Fatalf("payload json: %v", err)
	}
	if payload.DedupeKey != replay.Job.DedupeKey || payload.DedupeKey != "cron:jobs:dedupe:session:summary" {
		t.Fatalf("dedupeKey = %q", payload.DedupeKey)
	}
	if len(h.redis.directLPushCalls()) != 0 {
		t.Fatal("deduplicated enqueue must not use separate LPUSH")
	}
	for _, fragment := range []string{"redis.call('SET'", "'NX'", "'EX'", "redis.pcall('LPUSH'", "redis.call('DEL'", "redis.error_reply"} {
		if !strings.Contains(first.script, fragment) {
			t.Fatalf("script missing %q", fragment)
		}
	}
}

func TestEnqueueFailuresLeaveNoFalseMarker(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name    string
		prepare func(*fakeRedis)
		clear   func(*fakeRedis)
		message string
	}{
		{
			name:    "wrong type queue",
			prepare: func(r *fakeRedis) { r.failPush = true },
			clear:   func(r *fakeRedis) { r.failPush = false },
			message: "WRONGTYPE",
		},
		{
			name:    "redis unavailable",
			prepare: func(r *fakeRedis) { r.unavailable = true },
			clear:   func(r *fakeRedis) { r.unavailable = false },
			message: "Cache unavailable",
		},
		{
			name:    "acceptance failure",
			prepare: func(r *fakeRedis) { r.failAcceptance = true },
			clear:   func(r *fakeRedis) { r.failAcceptance = false },
			message: "OOM acceptance",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newQueueFixture(t)
			tc.prepare(h.redis)
			input := EnqueueInput{
				Job:         "summary",
				DedupeToken: "session:summary",
				Data:        map[string]any{"source": "stream_offline", "sessionID": "session"},
			}
			if _, err := h.client.Enqueue(ctx, input); err == nil || !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("expected %q, got %v", tc.message, err)
			}
			if _, ok := h.redis.kvValue("cron:jobs:dedupe:session:summary"); ok {
				t.Fatal("dedupe marker survived failed enqueue")
			}
			if _, ok := h.redis.kvValue("cron:jobs:accepted:summary::session"); ok {
				t.Fatal("acceptance marker survived failed enqueue")
			}
			if len(h.redis.queue(CronJobsQueueKey)) != 0 {
				t.Fatal("payload was pushed despite failure")
			}
			tc.clear(h.redis)
			result, err := h.client.Enqueue(ctx, input)
			if err != nil || !result.Enqueued {
				t.Fatalf("retry after failure = %#v, %v", result, err)
			}
			if len(h.redis.queue(CronJobsQueueKey)) != 1 {
				t.Fatalf("queue length = %d", len(h.redis.queue(CronJobsQueueKey)))
			}
		})
	}
}

func TestEnqueueAutomaticAcceptanceSurvivesResponseLossAndDedupeCleanup(t *testing.T) {
	h := newQueueFixture(t)
	ctx := context.Background()
	h.redis.loseEnqueueResponse = true
	input := EnqueueInput{
		Job:         "summary",
		DedupeToken: "session:automatic-summary",
		Data:        map[string]any{"source": "stream_offline", "sessionID": "session"},
	}
	if _, err := h.client.Enqueue(ctx, input); err == nil {
		t.Fatal("expected lost response")
	}
	if err := h.client.ClearDedupe(ctx, "cron:jobs:dedupe:session:automatic-summary"); err != nil {
		t.Fatal(err)
	}
	replay, err := h.client.Enqueue(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	if replay.Enqueued || len(h.redis.queue(CronJobsQueueKey)) != 1 {
		t.Fatalf("automatic acceptance replay = %#v", replay)
	}
	calls := h.redis.evalCallsFor(EnqueueDeduplicatedJobLua)
	last := calls[len(calls)-1]
	if len(last.keys) != 3 || last.keys[2] != "cron:jobs:accepted:summary::session" {
		t.Fatalf("acceptance keys = %#v", last.keys)
	}
	for _, fragment := range []string{"redis.call('EXISTS', KEYS[3])", "redis.pcall('SET', KEYS[3], '1')", "redis.call('DEL', KEYS[3])"} {
		if !strings.Contains(last.script, fragment) {
			t.Fatalf("script missing %q", fragment)
		}
	}
	corrected := input
	corrected.DedupeToken = "corrected-stream-id"
	result, err := h.client.Enqueue(ctx, corrected)
	if err != nil || result.Enqueued {
		t.Fatalf("corrected stream id = %#v, %v", result, err)
	}
	if len(h.redis.queue(CronJobsQueueKey)) != 1 {
		t.Fatal("acceptance must remain stable across stream-ID corrections")
	}
	manual := input
	manual.Data = map[string]any{"source": "manual", "sessionID": "session"}
	result, err = h.client.Enqueue(ctx, manual)
	if err != nil || !result.Enqueued {
		t.Fatalf("manual job = %#v, %v", result, err)
	}
	if len(h.redis.queue(CronJobsQueueKey)) != 2 {
		t.Fatal("manual jobs retain short-lived dedupe behavior")
	}
}

func TestEnqueueValidationDefaultsAndMultibyte(t *testing.T) {
	h := newQueueFixture(t)
	ctx := context.Background()
	invalid, err := h.client.Enqueue(ctx, EnqueueInput{Job: "   "})
	if err != nil {
		t.Fatal(err)
	}
	if invalid.Enqueued || invalid.Message != "Invalid cron job name" || invalid.Job.Job != "" {
		t.Fatalf("invalid result = %#v", invalid)
	}
	if invalid.Job.ID == "" || invalid.Job.RequestedAt != "2026-11-02T00:00:00.000Z" {
		t.Fatalf("invalid job identity = %#v", invalid.Job)
	}
	if len(h.redis.evalCallsFor(EnqueueDeduplicatedJobLua)) != 0 {
		t.Fatal("invalid input reached Redis")
	}

	result, err := h.client.Enqueue(ctx, EnqueueInput{
		Job:           "  summary  ",
		RequestedBy:   "  監視  ",
		ChannelID:     "  チャンネル  ",
		AccountID:     "  アカウント  ",
		DedupeSeconds: 10,
		Data:          map[string]any{"source": "manual", "note": "café 🎬"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Enqueued || result.Message != "Cron job queued" {
		t.Fatalf("result = %#v", result)
	}
	if result.Job.Job != "summary" || result.Job.ChannelID != "チャンネル" || result.Job.RequestedBy != "監視" {
		t.Fatalf("trimmed job = %#v", result.Job)
	}
	if result.Job.DedupeKey != "cron:jobs:dedupe:summary:チャンネル:アカウント" {
		t.Fatalf("dedupe key = %q", result.Job.DedupeKey)
	}
	calls := h.redis.evalCallsFor(EnqueueDeduplicatedJobLua)
	if len(calls) != 1 || calls[0].args[0] != "60" {
		t.Fatalf("default min dedupe args = %#v", calls)
	}
	if !strings.Contains(calls[0].args[1], "café 🎬") || strings.Contains(calls[0].args[1], `\u`) {
		t.Fatalf("multibyte payload = %s", calls[0].args[1])
	}
}

func TestClearDedupe(t *testing.T) {
	h := newQueueFixture(t)
	ctx := context.Background()
	if err := h.client.ClearDedupe(ctx, "   "); err != nil {
		t.Fatal(err)
	}
	if len(h.redis.delCalls()) != 0 {
		t.Fatal("empty dedupe key must not touch Redis")
	}
	if _, err := h.client.Enqueue(ctx, EnqueueInput{Job: "summary", DedupeToken: "tok"}); err != nil {
		t.Fatal(err)
	}
	if err := h.client.ClearDedupe(ctx, "  cron:jobs:dedupe:tok  "); err != nil {
		t.Fatal(err)
	}
	if got := h.redis.delCalls(); len(got) != 1 || got[0] != "cron:jobs:dedupe:tok" {
		t.Fatalf("del calls = %#v", got)
	}
	if _, ok := h.redis.kvValue("cron:jobs:dedupe:tok"); ok {
		t.Fatal("dedupe marker not deleted")
	}
	noRedis := &Client{store: newFakeStore(), now: h.clock.Now, uuid: h.clock.UUID}
	if err := noRedis.ClearDedupe(ctx, "cron:jobs:dedupe:tok"); err == nil {
		t.Fatal("missing Redis must fail honestly")
	}
}

func TestDurableEnqueueAcceptsPublishesAndDeduplicates(t *testing.T) {
	h := newQueueFixture(t)
	ctx := context.Background()
	input := EnqueueInput{
		Job:           "stream-memory-summary",
		QueueKey:      StreamMemoryQueueKey,
		ChannelID:     "channel",
		DedupeToken:   "durable:1",
		DedupeSeconds: 60,
		Data:          map[string]any{"source": "stream_offline", "sessionID": "session"},
	}
	result, err := h.client.Enqueue(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Enqueued || result.Message != "Cron job durably accepted" {
		t.Fatalf("result = %#v", result)
	}
	if result.Job.DedupeKey != "cron:jobs:dedupe:durable:1" {
		t.Fatalf("dedupeKey = %q", result.Job.DedupeKey)
	}
	rows := h.store.snapshot()
	if len(rows) != 1 || rows[0]["status"] != StatusQueued {
		t.Fatalf("rows = %#v", rows)
	}
	acceptance := "cron:jobs:accepted:stream-memory-summary:channel:session"
	if got := h.redis.existsCalls(); len(got) != 1 || got[0] != acceptance {
		t.Fatalf("exists calls = %#v", got)
	}
	publishes := h.redis.evalCallsFor(PublishDurableCronJobLua)
	if len(publishes) != 1 {
		t.Fatalf("publish calls = %d", len(publishes))
	}
	if len(publishes[0].keys) != 2 || publishes[0].keys[0] != StreamMemoryQueueKey || publishes[0].keys[1] != acceptance {
		t.Fatalf("publish keys = %#v", publishes[0].keys)
	}
	if len(publishes[0].args) != 2 || publishes[0].args[1] != "1000" {
		t.Fatalf("publish args = %#v", publishes[0].args)
	}
	if len(h.redis.queue(StreamMemoryQueueKey)) != 1 {
		t.Fatal("payload was not published")
	}

	replay, err := h.client.Enqueue(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	if replay.Enqueued || replay.Message != "Cron job already accepted" {
		t.Fatalf("replay = %#v", replay)
	}
	if len(h.store.snapshot()) != 1 || len(h.redis.queue(StreamMemoryQueueKey)) != 1 {
		t.Fatal("durable replay duplicated intent or queue item")
	}
	if replay.Job.ID != result.Job.ID {
		t.Fatalf("replay returned different job: %#v", replay.Job)
	}
}

func TestDurableEnqueueLegacyMarkerAndPublishFailure(t *testing.T) {
	h := newQueueFixture(t)
	ctx := context.Background()
	acceptance := "cron:jobs:accepted:stream-memory-summary:channel:session"
	h.redis.kv[acceptance] = "1"
	input := EnqueueInput{
		Job:           "stream-memory-summary",
		QueueKey:      StreamMemoryQueueKey,
		ChannelID:     "channel",
		DedupeToken:   "durable:legacy",
		DedupeSeconds: 60,
		Data:          map[string]any{"source": "stream_offline", "sessionID": "session"},
	}
	result, err := h.client.Enqueue(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	if result.Enqueued || result.Message != "Cron job already accepted" {
		t.Fatalf("legacy result = %#v", result)
	}
	rows := h.store.snapshot()
	if len(rows) != 1 || rows[0]["status"] != StatusLegacyAccepted {
		t.Fatalf("legacy row = %#v", rows)
	}
	if len(h.redis.evalCallsFor(PublishDurableCronJobLua)) != 0 {
		t.Fatal("legacy marker must not publish a payload")
	}

	h2 := newQueueFixture(t)
	h2.redis.failPublish = true
	input2 := input
	input2.DedupeToken = "durable:fail"
	if _, err := h2.client.Enqueue(ctx, input2); err == nil || !strings.Contains(err.Error(), "Redis unavailable") {
		t.Fatalf("expected publish failure, got %v", err)
	}
	rows2 := h2.store.snapshot()
	if len(rows2) != 1 || rows2[0]["status"] != StatusQueued {
		t.Fatalf("acceptance row = %#v", rows2)
	}
	h2.redis.failPublish = false
	h2.clock.Advance(30_001 * 1_000_000)
	recovered, err := h2.client.Recover(ctx, StreamMemoryQueueKey, RecoverOptions{Limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	if recovered.Examined != 1 || recovered.Published != 1 || recovered.Uncertain != 0 {
		t.Fatalf("recovery = %#v", recovered)
	}
}
