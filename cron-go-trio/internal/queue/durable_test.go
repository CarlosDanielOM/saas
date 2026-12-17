package queue

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"dimacron/internal/doc"

	"go.mongodb.org/mongo-driver/v2/bson"
)

const memoryQueue = StreamMemoryQueueKey

func durableJob(id string, edit ...func(*Job)) Job {
	job := Job{ID: id, Job: StreamMemorySummaryJob, ChannelID: "canal-ñ", RequestedAt: "2026-11-02T00:00:00Z",
		DedupeKey: "dedupe:one", Data: bson.D{{Key: "source", Value: "stream_offline"}, {Key: "sessionID", Value: "sesión-😀"}}}
	for _, change := range edit {
		change(&job)
	}
	return job
}

func manual(job *Job) { job.Data = bson.D{{Key: "source", Value: "manual"}} }

func mustClaim(t *testing.T, h *harness, job Job, owner string) ClaimResult {
	t.Helper()
	result, err := h.queue.Claim(context.Background(), job, memoryQueue, owner)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func mustRecover(t *testing.T, h *harness, limit int) RecoverResult {
	t.Helper()
	result, err := h.queue.Recover(context.Background(), memoryQueue, limit)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestMongoAcceptancePrecedesRedisAndRecoveryRestoresALostQueue(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	job := durableJob("one")
	prepared, err := h.queue.Prepare(ctx, job, memoryQueue, PrepareOptions{DedupeSeconds: 60})
	if err != nil || !prepared.Created {
		t.Fatalf("prepare = %+v %v", prepared, err)
	}
	h.redis.fail = errors.New("redis unavailable")
	if _, err := h.queue.Publish(ctx, job, memoryQueue); err == nil {
		t.Fatal("publish must fail while Redis is down")
	}
	if status := h.intents.all()[0].Status; status != StatusQueued {
		t.Fatalf("status = %s", status)
	}
	h.redis.fail = nil
	h.clock.Advance(30*time.Second + time.Millisecond)
	if got := mustRecover(t, h, 5); got != (RecoverResult{Examined: 1, Published: 1}) {
		t.Fatalf("recover = %+v", got)
	}
	h.redis.lists[memoryQueue] = nil // the list is lost although the acceptance marker survived
	h.clock.Advance(30*time.Second + time.Millisecond)
	if got := mustRecover(t, h, 5); got != (RecoverResult{Examined: 1, Published: 1}) {
		t.Fatalf("second recover = %+v", got)
	}
	queued := h.redis.list(memoryQueue)
	if len(queued) != 1 || queued[0] != Serialize(job) {
		t.Fatalf("queue = %v", queued)
	}
	if _, ok := h.redis.value(AutomaticKey(job)); !ok {
		t.Fatal("publication sets the acceptance marker")
	}
	if h.intents.indexed != 1 {
		t.Fatalf("indexes ensured %d times, want once", h.intents.indexed)
	}
}

func TestLostPublishReplyAndConcurrentDeliveriesYieldOneFencedClaim(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	job := durableJob("one")
	if _, err := h.queue.Prepare(ctx, job, memoryQueue, PrepareOptions{DedupeSeconds: 60}); err != nil {
		t.Fatal(err)
	}
	h.redis.loseReply = 1
	if _, err := h.queue.Publish(ctx, job, memoryQueue); err == nil {
		t.Fatal("lost reply must surface")
	}
	if published, _ := h.queue.Publish(ctx, job, memoryQueue); published {
		t.Fatal("duplicate publish pushed twice")
	}
	results := make([]ClaimResult, 8)
	errs := make([]error, len(results))
	var wg sync.WaitGroup
	for i := range results {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i], errs[i] = h.queue.Claim(ctx, job, memoryQueue, "worker")
		}()
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
	var claim *Claim
	for i := range results {
		switch results[i].Status {
		case Claimed:
			if claim != nil {
				t.Fatal("two deliveries claimed the same intent")
			}
			claim = &results[i].Claim
		case Busy:
		default:
			t.Fatalf("unexpected %s", results[i].Status)
		}
	}
	if claim == nil {
		t.Fatal("no delivery claimed")
	}
	wrong := *claim
	wrong.Token = "wrong"
	if ok, _ := h.queue.Complete(ctx, wrong); ok {
		t.Fatal("wrong token completed the intent")
	}
	if ok, _ := h.queue.Complete(ctx, *claim); !ok {
		t.Fatal("complete failed")
	}
	if got := mustClaim(t, h, job, "worker-c"); got.Status != Terminal {
		t.Fatalf("after completion = %s", got.Status)
	}
}

func TestLegacyMarkerIsKeptWithoutReplayAndARealOldPayloadIsAdopted(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	modern := durableJob("modern")
	accepted, err := h.queue.Prepare(ctx, modern, memoryQueue, PrepareOptions{DedupeSeconds: 60, LegacyAccepted: true})
	if err != nil || accepted.Status != StatusLegacyAccepted {
		t.Fatalf("prepare = %+v %v", accepted, err)
	}
	if published, _ := h.queue.Publish(ctx, modern, memoryQueue); published {
		t.Fatal("legacy acceptance must not publish")
	}
	if got := mustRecover(t, h, 5); got.Examined != 0 {
		t.Fatal("legacy acceptance must not be recovered")
	}
	old := durableJob("legacy", func(j *Job) { j.DedupeKey = "old-stream-id" })
	claimed := mustClaim(t, h, old, "worker")
	if claimed.Status != Claimed || claimed.Job.ID != "legacy" {
		t.Fatalf("adoption = %+v", claimed)
	}
	if got := mustClaim(t, h, modern, "other"); got.Status != Busy {
		t.Fatalf("modern alias = %s", got.Status)
	}
	if ok, _ := h.queue.Complete(ctx, claimed.Claim); !ok {
		t.Fatal("complete")
	}
	duplicate, _ := h.queue.Prepare(ctx, durableJob("later"), memoryQueue, PrepareOptions{DedupeSeconds: 60})
	if duplicate.Created || duplicate.Job.ID != "legacy" {
		t.Fatalf("automatic identity must stay authoritative: %+v", duplicate)
	}
}

func TestExpiredLeaseBecomesUncertainAndIsNeverReplayed(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	job := durableJob("one")
	_, _ = h.queue.Prepare(ctx, job, memoryQueue, PrepareOptions{DedupeSeconds: 60})
	claimed := mustClaim(t, h, job, "worker")
	if claimed.Status != Claimed {
		t.Fatal("expected claim")
	}
	if ok, _ := h.queue.Renew(ctx, claimed.Claim); !ok {
		t.Fatal("renew while live")
	}
	h.clock.Advance(LeaseDuration + time.Millisecond)
	if ok, _ := h.queue.Renew(ctx, claimed.Claim); ok {
		t.Fatal("renewed an expired lease")
	}
	if ok, _ := h.queue.Active(ctx, claimed.Claim); ok {
		t.Fatal("expired claim still active")
	}
	if got := mustRecover(t, h, 5); got != (RecoverResult{Uncertain: 1}) {
		t.Fatalf("recover = %+v", got)
	}
	intent := h.intents.all()[0]
	if intent.Status != StatusUncertain || intent.Reason != "processing lease expired" || intent.Owner != "" || !intent.LeaseUntil.IsZero() {
		t.Fatalf("intent = %+v", intent)
	}
	if got := mustClaim(t, h, job, "other"); got.Status != Terminal {
		t.Fatalf("uncertain must be terminal, got %s", got.Status)
	}
	if ok, _ := h.queue.Complete(ctx, claimed.Claim); ok {
		t.Fatal("stale worker completed uncertain work")
	}
}

func TestRetryKeepsTheUpdatedPayloadAndWaitsUntilDue(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	job := durableJob("one")
	_, _ = h.queue.Prepare(ctx, job, memoryQueue, PrepareOptions{DedupeSeconds: 60})
	claimed := mustClaim(t, h, job, "worker")
	retry := WithNextAttempt(claimed.Job)
	if ok, err := h.queue.Retry(ctx, claimed.Claim, retry, h.clock.Now().Add(time.Minute)); !ok || err != nil {
		t.Fatalf("retry = %v %v", ok, err)
	}
	if got := mustClaim(t, h, job, "worker"); got.Status != Busy {
		t.Fatalf("not yet due = %s", got.Status)
	}
	if got := mustRecover(t, h, 5); got.Examined != 0 {
		t.Fatal("recovery published early")
	}
	h.clock.Advance(time.Minute)
	if got := mustRecover(t, h, 5); got.Published != 1 {
		t.Fatalf("recover = %+v", got)
	}
	queued := h.redis.list(memoryQueue)
	if len(queued) != 1 || doc.Int(mustParse(t, queued[0]), "data.attempt") != 2 {
		t.Fatalf("republished payload = %v", queued)
	}
	next := mustClaim(t, h, job, "worker")
	if next.Status != Claimed || Attempt(next.Job) != 2 || doc.String(next.Job, "data.sessionID") != "sesión-😀" {
		t.Fatalf("next = %+v", next)
	}
}

func TestOrdinaryTerminalDedupeExpiresButPendingWorkStaysAuthoritative(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	first := durableJob("one", manual)
	_, _ = h.queue.Prepare(ctx, first, memoryQueue, PrepareOptions{DedupeSeconds: 60})
	h.clock.Advance(61 * time.Second)
	if again, _ := h.queue.Prepare(ctx, durableJob("two", manual), memoryQueue, PrepareOptions{DedupeSeconds: 60}); again.Created {
		t.Fatal("queued work must stay authoritative after its window")
	}
	claimed := mustClaim(t, h, first, "worker")
	if ok, _ := h.queue.Complete(ctx, claimed.Claim); !ok {
		t.Fatal("complete")
	}
	if again, _ := h.queue.Prepare(ctx, durableJob("two", manual), memoryQueue, PrepareOptions{DedupeSeconds: 60}); !again.Created {
		t.Fatal("expired terminal dedupe must allow new work")
	}
	if rows := h.intents.all(); len(rows) != 2 || rows[0].ActiveKey != "" {
		t.Fatalf("history must be kept with activeKey released: %+v", rows)
	}
}

func TestLaterOldProducerPayloadIsAdoptedButADelayedAliasIsNot(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	first := durableJob("one", manual)
	_, _ = h.queue.Prepare(ctx, first, memoryQueue, PrepareOptions{DedupeSeconds: 60})
	original := mustClaim(t, h, first, "worker")
	_, _ = h.queue.Complete(ctx, original.Claim)
	h.clock.Advance(60*time.Second + time.Millisecond)
	alias := first
	alias.ID = "old-producer-alias"
	if got := mustClaim(t, h, alias, "worker"); got.Status != Terminal || len(h.intents.all()) != 1 {
		t.Fatalf("delayed alias = %s", got.Status)
	}
	later := durableJob("two", manual, func(j *Job) { j.RequestedAt = doc.ISOTime(h.clock.Now()) })
	got := mustClaim(t, h, later, "worker")
	if got.Status != Claimed || got.Job.ID != "two" || len(h.intents.all()) != 2 {
		t.Fatalf("later payload = %+v", got)
	}
}

func TestRetryCannotChangeAnAutomaticIdentity(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	job := durableJob("one")
	_, _ = h.queue.Prepare(ctx, job, memoryQueue, PrepareOptions{DedupeSeconds: 60})
	claimed := mustClaim(t, h, job, "worker")
	moved := job
	moved.Data = bson.D{{Key: "source", Value: "stream_offline"}, {Key: "sessionID", Value: "other"}}
	if ok, _ := h.queue.Retry(ctx, claimed.Claim, moved, h.clock.Now()); ok {
		t.Fatal("retry changed the automatic identity")
	}
	renamed := job
	renamed.ChannelID = "elsewhere"
	if ok, _ := h.queue.Retry(ctx, claimed.Claim, renamed, h.clock.Now()); ok {
		t.Fatal("retry changed the channel")
	}
	if ok, _ := h.queue.Active(ctx, claimed.Claim); !ok {
		t.Fatal("refused retries must keep the claim")
	}
	if _, err := h.queue.Retry(ctx, claimed.Claim, job, time.Time{}); err == nil {
		t.Fatal("zero due time must be rejected")
	}
}

func TestBoundedRecoveryProgressesPastAFutureJob(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	for i := range 5 {
		job := durableJob("job-"+string(rune('a'+i)), manual, func(j *Job) { j.DedupeKey = "dedupe-" + string(rune('a'+i)) })
		if i == 0 {
			job.Data = doc.With(job.Data, "notBeforeUnix", float64(h.clock.Now().Unix()+3600))
		}
		if _, err := h.queue.Prepare(ctx, job, memoryQueue, PrepareOptions{DedupeSeconds: 60}); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if got := mustRecover(t, h, 2); got != (RecoverResult{Examined: 2, Published: 2}) {
			t.Fatalf("recover = %+v", got)
		}
	}
	if got := len(h.redis.list(memoryQueue)); got != 4 {
		t.Fatalf("published %d, want the 4 due jobs", got)
	}
	if got := mustRecover(t, h, 2); got.Examined != 0 || got.Full(2) {
		t.Fatalf("republish waits 30 s: %+v", got)
	}
	future := h.intents.all()[0]
	if !future.DueAt.Equal(h.clock.Now().Add(time.Hour)) {
		t.Fatalf("dueAt = %v", future.DueAt)
	}
}

func TestPrepareAndClaimValidateInputs(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	if _, err := h.queue.Prepare(ctx, Job{Job: "x"}, memoryQueue, PrepareOptions{DedupeSeconds: 60}); err == nil {
		t.Fatal("missing id")
	}
	if _, err := h.queue.Prepare(ctx, durableJob("a"), memoryQueue, PrepareOptions{}); err == nil {
		t.Fatal("missing dedupe")
	}
	if _, err := h.queue.Prepare(ctx, durableJob("a"), memoryQueue, PrepareOptions{DedupeSeconds: 60, AcceptanceKey: "wrong"}); err == nil {
		t.Fatal("wrong acceptance key")
	}
	if _, err := h.queue.Claim(ctx, durableJob("a"), memoryQueue, ""); err == nil {
		t.Fatal("missing owner")
	}
	if _, err := h.queue.Recover(ctx, memoryQueue, 0); err == nil {
		t.Fatal("invalid limit")
	}
	fresh := newHarness(t)
	fresh.intents.failIndex = errors.New("index build failed")
	if _, err := fresh.queue.Publish(ctx, durableJob("a"), memoryQueue); err == nil {
		t.Fatal("index failure must surface")
	}
	fresh.intents.failIndex = nil
	if _, err := fresh.queue.Publish(ctx, durableJob("a"), memoryQueue); err != nil || fresh.intents.indexed != 1 {
		t.Fatalf("index build retried: %v %d", err, fresh.intents.indexed)
	}
}

func TestClaimAdoptsALegacyRedisPayloadWithProducerDefaults(t *testing.T) {
	h := newHarness(t)
	h.vars[envSummaryDedupe] = "7200"
	job := durableJob("legacy-only", manual)
	if got := mustClaim(t, h, job, "worker"); got.Status != Claimed {
		t.Fatalf("legacy payload = %s", got.Status)
	}
	intent := h.intents.all()[0]
	if !intent.DedupeUntil.Equal(h.clock.Now().Add(2*time.Hour)) || intent.Owner != "worker" {
		t.Fatalf("adopted intent = %+v", intent)
	}
	clip := Job{ID: "c", Job: ClipAnalysisJob, RequestedAt: "x", Data: bson.D{{Key: "source", Value: "recovery"}}}
	if legacyDedupeSeconds(h.vars, clip) != 3600 {
		t.Fatal("clip recovery default")
	}
	clip.Data = nil
	if legacyDedupeSeconds(h.vars, clip) != 6*3600 {
		t.Fatal("clip default")
	}
}
