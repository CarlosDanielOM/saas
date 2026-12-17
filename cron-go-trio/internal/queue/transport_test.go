package queue

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"dimacron/internal/doc"
)

func TestLockIsOwnerFenced(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	mine := h.queue.Lock("worker:stream-memory:lock", "pid-1", 900*time.Second)
	theirs := h.queue.Lock("worker:stream-memory:lock", "pid-2", 900*time.Second)
	if ok, _ := mine.Acquire(ctx); !ok {
		t.Fatal("acquire free lock")
	}
	if ok, _ := theirs.Acquire(ctx); ok {
		t.Fatal("second owner acquired a held lock")
	}
	if ok, _ := theirs.Extend(ctx); ok {
		t.Fatal("non-owner extended")
	}
	if ok, _ := theirs.Release(ctx); ok {
		t.Fatal("non-owner released")
	}
	h.clock.Advance(899 * time.Second)
	if ok, _ := mine.Extend(ctx); !ok {
		t.Fatal("owner extend")
	}
	h.clock.Advance(899 * time.Second)
	if value, ok := h.redis.value(mine.Key); !ok || value != "pid-1" {
		t.Fatal("extended lock expired early")
	}
	if call := h.redis.calls[len(h.redis.calls)-1]; call.Args[1] != "900" {
		t.Fatalf("extend ttl = %v", call.Args)
	}
	if ok, _ := mine.Release(ctx); !ok {
		t.Fatal("owner release")
	}
	if ok, _ := theirs.Acquire(ctx); !ok {
		t.Fatal("released lock must be free")
	}
	if err := mine.ForceRelease(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok := h.redis.value(mine.Key); ok {
		t.Fatal("force release")
	}
}

// A clip-style consumer crashes after claiming: the processing list and
// the Mongo lease both recover, and nothing is replayed automatically.
func TestCrashAfterClaimRecoversWithoutReplay(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	produced, err := h.queue.EnqueueClipRecommendation(ctx, ClipInput{
		ChannelID: "533538623", Channel: "Ñoño_漢字", SessionID: "s-1", VodID: "v-1", VodURL: "https://example.test/videos/1",
		Source: "stream_offline", VodDurationMinutes: 95.5,
	})
	if err != nil || !produced.Enqueued || produced.Message != MessageDurablyAccepted {
		t.Fatalf("produce = %+v %v", produced, err)
	}
	lease := h.queue.Lock("worker:clip-recommendations:lock", "pid-1", 1800*time.Second)
	if ok, _ := lease.Acquire(ctx); !ok {
		t.Fatal("lease")
	}
	transport := h.queue.Transport(ClipQueueKey, ClipProcessingKey, ClipDeadLetterKey, lease)
	raw, ok, err := transport.Take(ctx, Right, Left, 5*time.Second)
	if err != nil || !ok {
		t.Fatalf("take = %v %v", ok, err)
	}
	if raw != Serialize(*produced.Job) {
		t.Fatal("the delivery is the published payload")
	}
	payload, _ := Parse(raw, h.clock.Now, doc.NewUUID)
	claimed, err := h.queue.Claim(ctx, payload, ClipQueueKey, lease.Owner)
	if err != nil || claimed.Status != Claimed || doc.String(claimed.Job, "data.channel") != "Ñoño_漢字" {
		t.Fatalf("claim = %+v %v", claimed, err)
	}
	// Crash: the process dies holding both leases. Its Redis lock expires.
	h.clock.Advance(1801 * time.Second)
	next := h.queue.Lock(lease.Key, "pid-2", lease.TTL)
	if ok, _ := next.Acquire(ctx); !ok {
		t.Fatal("successor lease")
	}
	recovering := h.queue.Transport(ClipQueueKey, ClipProcessingKey, ClipDeadLetterKey, next)
	if moved, err := recovering.RecoverInterrupted(ctx, 100); err != nil || moved != 1 {
		t.Fatalf("recover interrupted = %d %v", moved, err)
	}
	if got, _ := h.queue.Recover(ctx, ClipQueueKey, 100); got.Uncertain != 1 {
		t.Fatalf("durable recovery = %+v", got)
	}
	again, _, _ := recovering.Take(ctx, Right, Left, time.Second)
	result, _ := h.queue.Claim(ctx, mustParse(t, again), ClipQueueKey, next.Owner)
	if result.Status != Terminal {
		t.Fatalf("ambiguous work must not be replayed, got %s", result.Status)
	}
	if removed, err := recovering.Acknowledge(ctx, again); err != nil || removed != 1 {
		t.Fatalf("acknowledge = %d %v", removed, err)
	}
	if len(h.redis.list(ClipProcessingKey)) != 0 || len(h.redis.list(ClipQueueKey)) != 0 {
		t.Fatal("transport must be empty")
	}
	// The dead process's stale lease cannot touch the lists any more.
	if _, err := transport.Acknowledge(ctx, again); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("stale owner = %v", err)
	}
	if _, err := transport.RecoverOne(ctx); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("stale recover = %v", err)
	}
}

func TestFencedRequeueAndDeadLetter(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	lease := h.queue.Lock("lock", "me", time.Minute)
	_, _ = lease.Acquire(ctx)
	transport := h.queue.Transport("q", "q:processing", "q:dead", lease)
	_ = h.redis.LPush(ctx, "q", `{"job":"bad 💥"}`)
	_ = h.redis.LPush(ctx, "q", `not json`)
	raw, _, _ := transport.Take(ctx, Left, Right, time.Second)
	if ok, err := transport.DeadLetter(ctx, raw, raw, "cron:jobs:dedupe:x"); !ok || err != nil {
		t.Fatalf("dead letter = %v %v", ok, err)
	}
	if ok, _ := transport.DeadLetter(ctx, raw, raw); ok {
		t.Fatal("dead-lettering a raw no longer in processing must be a no-op")
	}
	if dead := h.redis.list("q:dead"); len(dead) != 1 || dead[0] != "not json" {
		t.Fatalf("dead = %v", dead)
	}
	second, _, _ := transport.Take(ctx, Left, Right, time.Second)
	if ok, err := transport.Requeue(ctx, second, second); !ok || err != nil {
		t.Fatalf("requeue = %v %v", ok, err)
	}
	if queued := h.redis.list("q"); len(queued) != 1 || queued[0] != `{"job":"bad 💥"}` || len(h.redis.list("q:processing")) != 0 {
		t.Fatalf("requeue state = %v", queued)
	}
	h.redis.failPush["q"] = true
	again, _, _ := transport.Take(ctx, Left, Right, time.Second)
	h.redis.failPush["q"] = true
	if _, err := transport.Requeue(ctx, again, again); err == nil {
		t.Fatal("failed push must surface")
	}
	if processing := h.redis.list("q:processing"); len(processing) != 1 {
		t.Fatal("a failed requeue must keep the delivery in processing")
	}
	unfenced := h.queue.Transport("q", "q:processing", "q:dead", nil)
	if _, err := unfenced.Acknowledge(ctx, again); err == nil {
		t.Fatal("fenced operation without lease")
	}
	if removed, _ := unfenced.Remove(ctx, again); removed != 1 {
		t.Fatal("unfenced remove")
	}
}

// Stream-memory recovery moves interrupted deliveries back without a
// fence; the Mongo claim fences any duplicate.
func TestStreamMemoryMoveBackAndDuplicateDelivery(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	result, err := h.queue.EnqueueStreamMemorySummary(ctx, SummaryInput{ChannelID: "canal", SessionID: "sesión", StreamID: "42"})
	if err != nil || !result.Enqueued {
		t.Fatalf("enqueue = %+v %v", result, err)
	}
	transport := h.queue.Transport(StreamMemoryQueueKey, StreamMemoryProcessingKey, StreamMemoryDeadLetterKey, nil)
	raw, _, _ := transport.Take(ctx, Left, Right, time.Second)
	first, _ := h.queue.Claim(ctx, mustParse(t, raw), StreamMemoryQueueKey, "pid-1")
	if first.Status != Claimed {
		t.Fatal("claim")
	}
	// A recovery publish while the job runs duplicates the transport copy.
	_ = h.redis.LPush(ctx, StreamMemoryQueueKey, raw)
	if moved, _ := transport.MoveBack(ctx, 100); moved != 1 {
		t.Fatalf("move back = %d", moved)
	}
	duplicate, _, _ := transport.Take(ctx, Left, Right, time.Second)
	if got, _ := h.queue.Claim(ctx, mustParse(t, duplicate), StreamMemoryQueueKey, "pid-1"); got.Status != Busy {
		t.Fatalf("duplicate = %s", got.Status)
	}
	if ok, _ := h.queue.Complete(ctx, first.Claim); !ok {
		t.Fatal("complete")
	}
	if got, _ := h.queue.Claim(ctx, mustParse(t, duplicate), StreamMemoryQueueKey, "pid-1"); got.Status != Terminal {
		t.Fatalf("after completion = %s", got.Status)
	}
	if removed, _ := transport.Remove(ctx, duplicate); removed != 1 {
		t.Fatal("remove")
	}
	if err := transport.MirrorDeadLetter(ctx, raw); err != nil || len(h.redis.list(StreamMemoryDeadLetterKey)) != 1 {
		t.Fatal("dead-letter mirror")
	}
}

func TestFollowLedgerPopAndPushBack(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	for _, channel := range []string{"uno", "dos"} {
		if result, err := h.queue.EnqueueFollowLedgerSync(ctx, channel, "", "api"); err != nil || !result.Enqueued {
			t.Fatalf("enqueue %s = %+v %v", channel, result, err)
		}
	}
	transport := h.queue.Transport(JobsQueueKey, "", JobsDeadLetterKey, nil)
	raw, ok, _ := transport.Pop(ctx, time.Second)
	job := mustParse(t, raw)
	if !ok || job.ChannelID != "dos" {
		t.Fatalf("BLPOP takes the newest LPUSH first, got %+v", job)
	}
	if err := transport.PushBack(ctx, raw); err != nil {
		t.Fatal(err)
	}
	if queued := h.redis.list(JobsQueueKey); len(queued) != 2 || queued[1] != raw {
		t.Fatalf("push back appends to the tail: %v", queued)
	}
	if err := h.queue.ClearDedupe(ctx, job.DedupeKey); err != nil {
		t.Fatal(err)
	}
	if result, _ := h.queue.EnqueueFollowLedgerSync(ctx, "dos", "", ""); !result.Enqueued {
		t.Fatal("cleared dedupe allows a new request")
	}
	if _, found, _ := (&Transport{QueueKey: "none", q: h.queue}).Pop(ctx, time.Second); found {
		t.Fatal("empty queue")
	}
}

// fakeTimer is a core.Clock whose After fires when the test says so.
type fakeTimer struct {
	ticks chan time.Time
}

func (f *fakeTimer) Now() time.Time                             { return time.Time{} }
func (f *fakeTimer) Sleep(context.Context, time.Duration) error { return nil }
func (f *fakeTimer) After(time.Duration) <-chan time.Time       { return f.ticks }

func TestRenewalMarksLostAndStops(t *testing.T) {
	synctest.Test(t, testRenewalMarksLostAndStops)
}

func testRenewalMarksLostAndStops(t *testing.T) {
	timer := &fakeTimer{ticks: make(chan time.Time)}
	var calls atomic.Int32
	results := []bool{true, false, true}
	renewal := StartRenewal(context.Background(), timer, time.Minute, func(context.Context) (bool, error) {
		n := calls.Add(1)
		return results[n-1], nil
	})
	timer.ticks <- time.Time{}
	timer.ticks <- time.Time{}
	timer.ticks <- time.Time{}
	// Receiving a tick still lets Stop win before renew starts. Wait until
	// the worker has processed the result and is waiting for its next tick.
	synctest.Wait()
	renewal.Stop()
	renewal.Stop()
	if calls.Load() != 3 || !renewal.Lost() {
		t.Fatalf("calls = %d lost = %v", calls.Load(), renewal.Lost())
	}
	finish := make(chan struct{})
	failing := StartRenewal(context.Background(), timer, time.Minute, func(context.Context) (bool, error) {
		<-finish
		return true, errors.New("network")
	})
	timer.ticks <- time.Time{}
	synctest.Wait()
	stopped := make(chan struct{})
	go func() {
		failing.Stop()
		close(stopped)
	}()
	synctest.Wait()
	select {
	case <-stopped:
		t.Fatal("Stop returned during an in-flight renewal")
	default:
	}
	close(finish)
	<-stopped
	if !failing.Lost() {
		t.Fatal("errors mark the lease lost")
	}
	ctx, cancel := context.WithCancel(context.Background())
	quiet := StartRenewal(ctx, timer, time.Minute, func(context.Context) (bool, error) { return true, nil })
	cancel()
	quiet.Stop()
	if quiet.Lost() {
		t.Fatal("cancel is not a loss")
	}
}

func TestAttemptsAndDispositions(t *testing.T) {
	job := mustParse(t, `{"id":"i","job":"j","requestedAt":"r","data":{"attempt":"2.7"}}`)
	if Attempt(job) != 2 {
		t.Fatalf("Attempt = %d", Attempt(job))
	}
	for _, data := range []string{`{}`, `{"attempt":0}`, `{"attempt":-3}`, `{"attempt":"x"}`, `{"attempt":null}`} {
		if got := Attempt(mustParse(t, `{"job":"j","data":`+data+`}`)); got != 1 {
			t.Errorf("Attempt(%s) = %d", data, got)
		}
	}
	retry := FailureDisposition(job, 3)
	if !retry.Requeue || retry.Attempt != 3 || Attempt(retry.Job) != 3 || Attempt(job) != 2 {
		t.Fatalf("retry = %+v", retry)
	}
	if Serialize(retry.Job) != `{"id":"i","job":"j","requestedAt":"r","data":{"attempt":3}}` {
		t.Fatalf("retry payload = %s", Serialize(retry.Job))
	}
	if dead := FailureDisposition(retry.Job, 3); dead.Requeue || dead.Attempt != 3 {
		t.Fatalf("exhausted = %+v", dead)
	}
	if dead := FailureDisposition(job, 0); dead.Requeue {
		t.Fatal("max attempts is at least 1")
	}
	no := false
	if dead := WorkflowFailureDisposition(job, 9, &no); dead.Requeue {
		t.Fatal("non-retryable")
	}
	if again := WorkflowFailureDisposition(job, 9, nil); !again.Requeue {
		t.Fatal("unknown retryability retries")
	}
	if HeartbeatLimitReached(1, 1) || !HeartbeatLimitReached(2, 1) || !HeartbeatLimitReached(3, 3) {
		t.Fatal("heartbeat limit is at least 2")
	}
}
