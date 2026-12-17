package queue

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

const durableTestQueue = StreamMemoryQueueKey

func TestDurableAcceptancePrecedesRedisFailureAndBoundedRecoveryRestoresLostQueue(t *testing.T) {
	h := newQueueFixture(t)
	ctx := context.Background()
	input := testJob("one")
	accepted, err := h.client.Prepare(ctx, input, durableTestQueue, PrepareOptions{DedupeSeconds: 60})
	if err != nil {
		t.Fatal(err)
	}
	if !accepted.Created || !accepted.Accepted || accepted.Status != StatusQueued || accepted.Job.ID != "one" {
		t.Fatalf("accepted = %#v", accepted)
	}
	h.redis.failPublish = true
	if _, err := h.client.Publish(ctx, input, durableTestQueue); err == nil || !strings.Contains(err.Error(), "Redis unavailable") {
		t.Fatalf("expected publish failure, got %v", err)
	}
	rows := h.store.snapshot()
	if len(rows) != 1 || rows[0]["status"] != StatusQueued {
		t.Fatalf("row after failed publish = %#v", rows)
	}
	h.redis.failPublish = false
	h.clock.Advance(30*time.Second + time.Millisecond)
	recovered, err := h.client.Recover(ctx, durableTestQueue, RecoverOptions{Limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	if recovered.Examined != 1 || recovered.Published != 1 || recovered.Uncertain != 0 {
		t.Fatalf("first recovery = %#v", recovered)
	}
	h.redis.deleteList(durableTestQueue)
	h.clock.Advance(30*time.Second + time.Millisecond)
	recovered, err = h.client.Recover(ctx, durableTestQueue, RecoverOptions{Limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	if recovered.Examined != 1 || recovered.Published != 1 || recovered.Uncertain != 0 {
		t.Fatalf("second recovery = %#v", recovered)
	}
	queue := h.redis.queue(durableTestQueue)
	if len(queue) != 1 {
		t.Fatalf("queue length = %d", len(queue))
	}
	publishedJob, ok := Parse(queue[0])
	if !ok || publishedJob.ID != "one" {
		t.Fatalf("published payload = %#v, ok=%v", publishedJob, ok)
	}
}

func TestDurableLostPublishAckAndConcurrentDuplicatesYieldOneFencedClaim(t *testing.T) {
	h := newQueueFixture(t)
	ctx := context.Background()
	input := testJob("one")
	if _, err := h.client.Prepare(ctx, input, durableTestQueue, PrepareOptions{DedupeSeconds: 60}); err != nil {
		t.Fatal(err)
	}
	h.redis.losePublishResponse = true
	if _, err := h.client.Publish(ctx, input, durableTestQueue); err == nil || !strings.Contains(err.Error(), "lost publication response") {
		t.Fatalf("expected lost publish response, got %v", err)
	}
	publishedAgain, err := h.client.Publish(ctx, input, durableTestQueue)
	if err != nil || publishedAgain {
		t.Fatalf("second publish = %v, %v", publishedAgain, err)
	}

	results := make([]ClaimResult, 2)
	errs := make([]error, 2)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		results[0], errs[0] = h.client.Claim(ctx, input, durableTestQueue, "worker-a")
	}()
	go func() {
		defer wg.Done()
		results[1], errs[1] = h.client.Claim(ctx, input, durableTestQueue, "worker-b")
	}()
	wg.Wait()
	for i := range errs {
		if errs[i] != nil {
			t.Fatalf("claim %d error: %v", i, errs[i])
		}
	}
	statuses := []string{results[0].Status, results[1].Status}
	if !((statuses[0] == ClaimStatusClaimed && statuses[1] == ClaimStatusBusy) ||
		(statuses[1] == ClaimStatusClaimed && statuses[0] == ClaimStatusBusy)) {
		t.Fatalf("concurrent statuses = %#v", statuses)
	}
	var claim *Claim
	if results[0].Status == ClaimStatusClaimed {
		claim = results[0].Claim
	} else {
		claim = results[1].Claim
	}
	if claim == nil {
		t.Fatal("missing claim")
	}
	wrong := *claim
	wrong.Token = "wrong"
	completed, err := h.client.Complete(ctx, wrong)
	if err != nil || completed {
		t.Fatalf("wrong-token complete = %v, %v", completed, err)
	}
	completed, err = h.client.Complete(ctx, *claim)
	if err != nil || !completed {
		t.Fatalf("complete = %v, %v", completed, err)
	}
	terminal, err := h.client.Claim(ctx, input, durableTestQueue, "worker-c")
	if err != nil || terminal.Status != ClaimStatusTerminal {
		t.Fatalf("post-complete claim = %#v, %v", terminal, err)
	}
}

func TestDurableLegacyMarkerPreservedAndRealPayloadAdoptsAutomaticIdentity(t *testing.T) {
	h := newQueueFixture(t)
	ctx := context.Background()
	modern := testJob("modern")
	accepted, err := h.client.Prepare(ctx, modern, durableTestQueue, PrepareOptions{DedupeSeconds: 60, LegacyAccepted: true})
	if err != nil {
		t.Fatal(err)
	}
	if accepted.Status != StatusLegacyAccepted {
		t.Fatalf("status = %q", accepted.Status)
	}
	published, err := h.client.Publish(ctx, modern, durableTestQueue)
	if err != nil || published {
		t.Fatalf("legacy marker publish = %v, %v", published, err)
	}
	recovered, err := h.client.Recover(ctx, durableTestQueue, RecoverOptions{Limit: 5})
	if err != nil || recovered.Examined != 0 {
		t.Fatalf("legacy recovery = %#v, %v", recovered, err)
	}

	old := testJob("legacy", func(job *Job) { job.DedupeKey = "old-stream-id" })
	claimed, err := h.client.Claim(ctx, old, durableTestQueue, "worker")
	if err != nil {
		t.Fatal(err)
	}
	if claimed.Status != ClaimStatusClaimed || claimed.Job.ID != "legacy" || claimed.Claim == nil {
		t.Fatalf("adopted claim = %#v", claimed)
	}
	busy, err := h.client.Claim(ctx, modern, durableTestQueue, "other")
	if err != nil || busy.Status != ClaimStatusBusy {
		t.Fatalf("modern claim = %#v, %v", busy, err)
	}
	completed, err := h.client.Complete(ctx, *claimed.Claim)
	if err != nil || !completed {
		t.Fatalf("complete = %v, %v", completed, err)
	}
	duplicate, err := h.client.Prepare(ctx, testJob("later"), durableTestQueue, PrepareOptions{DedupeSeconds: 60})
	if err != nil {
		t.Fatal(err)
	}
	if duplicate.Created || duplicate.Job.ID != "legacy" {
		t.Fatalf("duplicate = %#v", duplicate)
	}
}

func TestDurableLeaseExpiryIsUncertainAndNeverReplayed(t *testing.T) {
	h := newQueueFixture(t)
	ctx := context.Background()
	input := testJob("one")
	if _, err := h.client.Prepare(ctx, input, durableTestQueue, PrepareOptions{DedupeSeconds: 60}); err != nil {
		t.Fatal(err)
	}
	claimed, err := h.client.Claim(ctx, input, durableTestQueue, "worker")
	if err != nil || claimed.Status != ClaimStatusClaimed || claimed.Claim == nil {
		t.Fatalf("claim = %#v, %v", claimed, err)
	}
	h.clock.Advance(DurableCronLease + time.Millisecond)
	renewed, err := h.client.Renew(ctx, *claimed.Claim)
	if err != nil || renewed {
		t.Fatalf("renew = %v, %v", renewed, err)
	}
	active, err := h.client.AssertActive(ctx, *claimed.Claim)
	if err != nil || active {
		t.Fatalf("active = %v, %v", active, err)
	}
	recovered, err := h.client.Recover(ctx, durableTestQueue, RecoverOptions{Limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	if recovered.Examined != 0 || recovered.Published != 0 || recovered.Uncertain != 1 {
		t.Fatalf("recovery = %#v", recovered)
	}
	rows := h.store.snapshot()
	if rows[0]["status"] != StatusUncertain {
		t.Fatalf("status = %#v", rows[0]["status"])
	}
	terminal, err := h.client.Claim(ctx, input, durableTestQueue, "other")
	if err != nil || terminal.Status != ClaimStatusTerminal {
		t.Fatalf("claim after uncertain = %#v, %v", terminal, err)
	}
	completed, err := h.client.Complete(ctx, *claimed.Claim)
	if err != nil || completed {
		t.Fatalf("late complete = %v, %v", completed, err)
	}
}

func TestDurableKnownRetryRetainsPayloadAndWaitsUntilDue(t *testing.T) {
	h := newQueueFixture(t)
	ctx := context.Background()
	input := testJob("one")
	if _, err := h.client.Prepare(ctx, input, durableTestQueue, PrepareOptions{DedupeSeconds: 60}); err != nil {
		t.Fatal(err)
	}
	claimed, err := h.client.Claim(ctx, input, durableTestQueue, "worker")
	if err != nil || claimed.Status != ClaimStatusClaimed || claimed.Claim == nil {
		t.Fatalf("claim = %#v, %v", claimed, err)
	}
	retryJob := claimed.Job
	retryJob.Data = map[string]any{
		"source":    "stream_offline",
		"sessionID": "session",
		"attempts":  2,
		"note":      "再試行🔁",
	}
	due := h.clock.Now().Add(time.Minute)
	retried, err := h.client.Retry(ctx, *claimed.Claim, retryJob, due)
	if err != nil || !retried {
		t.Fatalf("retry = %v, %v", retried, err)
	}
	busy, err := h.client.Claim(ctx, input, durableTestQueue, "worker")
	if err != nil || busy.Status != ClaimStatusBusy {
		t.Fatalf("claim before due = %#v, %v", busy, err)
	}
	recovered, err := h.client.Recover(ctx, durableTestQueue, RecoverOptions{Limit: 5})
	if err != nil || recovered.Examined != 0 {
		t.Fatalf("recover before due = %#v, %v", recovered, err)
	}
	h.clock.Advance(time.Minute)
	recovered, err = h.client.Recover(ctx, durableTestQueue, RecoverOptions{Limit: 5})
	if err != nil || recovered.Published != 1 {
		t.Fatalf("recover after due = %#v, %v", recovered, err)
	}
	next, err := h.client.Claim(ctx, input, durableTestQueue, "worker")
	if err != nil || next.Status != ClaimStatusClaimed {
		t.Fatalf("next claim = %#v, %v", next, err)
	}
	attempts, ok := numericValue(next.Job.Data["attempts"])
	if !ok || attempts != 2 {
		t.Fatalf("attempts = %#v", next.Job.Data["attempts"])
	}
	if next.Job.Data["note"] != "再試行🔁" {
		t.Fatalf("multibyte payload = %#v", next.Job.Data)
	}
}

func TestDurableOrdinaryTerminalDedupeExpires(t *testing.T) {
	h := newQueueFixture(t)
	ctx := context.Background()
	manualData := func() map[string]any { return map[string]any{"source": "manual"} }
	manual := testJob("one", func(job *Job) { job.Data = manualData() })
	if _, err := h.client.Prepare(ctx, manual, durableTestQueue, PrepareOptions{DedupeSeconds: 60}); err != nil {
		t.Fatal(err)
	}
	h.clock.Advance(61 * time.Second)
	second := testJob("two", func(job *Job) { job.Data = manualData() })
	result, err := h.client.Prepare(ctx, second, durableTestQueue, PrepareOptions{DedupeSeconds: 60})
	if err != nil || result.Created {
		t.Fatalf("prepare before completion = %#v, %v", result, err)
	}
	claimed, err := h.client.Claim(ctx, manual, durableTestQueue, "worker")
	if err != nil || claimed.Status != ClaimStatusClaimed || claimed.Claim == nil {
		t.Fatalf("claim = %#v, %v", claimed, err)
	}
	if ok, err := h.client.Complete(ctx, *claimed.Claim); err != nil || !ok {
		t.Fatalf("complete = %v, %v", ok, err)
	}
	result, err = h.client.Prepare(ctx, second, durableTestQueue, PrepareOptions{DedupeSeconds: 60})
	if err != nil || !result.Created {
		t.Fatalf("prepare after expiry = %#v, %v", result, err)
	}
	if len(h.store.snapshot()) != 2 {
		t.Fatalf("row count = %d", len(h.store.snapshot()))
	}
}

func TestDurableLaterOldProducerPayloadAdoptedWhenTerminalDedupeExpired(t *testing.T) {
	h := newQueueFixture(t)
	ctx := context.Background()
	first := testJob("one", func(job *Job) { job.Data = map[string]any{"source": "manual"} })
	if _, err := h.client.Prepare(ctx, first, durableTestQueue, PrepareOptions{DedupeSeconds: 60}); err != nil {
		t.Fatal(err)
	}
	claimed, err := h.client.Claim(ctx, first, durableTestQueue, "worker")
	if err != nil || claimed.Status != ClaimStatusClaimed || claimed.Claim == nil {
		t.Fatalf("claim = %#v, %v", claimed, err)
	}
	if ok, err := h.client.Complete(ctx, *claimed.Claim); err != nil || !ok {
		t.Fatalf("complete = %v, %v", ok, err)
	}
	h.clock.Advance(60*time.Second + time.Millisecond)
	now := h.clock.Now()
	later := testJob("two", func(job *Job) {
		job.Data = map[string]any{"source": "manual"}
		job.RequestedAt = formatISO(now)
	})
	readopted, err := h.client.Claim(ctx, later, durableTestQueue, "worker")
	if err != nil || readopted.Status != ClaimStatusClaimed || readopted.Job.ID != "two" {
		t.Fatalf("readopted = %#v, %v", readopted, err)
	}
	if len(h.store.snapshot()) != 2 {
		t.Fatalf("row count = %d", len(h.store.snapshot()))
	}
}

func TestDurableDelayedLegacyAliasCannotReplayCompletedWork(t *testing.T) {
	h := newQueueFixture(t)
	ctx := context.Background()
	original := testJob("modern", func(job *Job) { job.Data = map[string]any{"source": "manual"} })
	if _, err := h.client.Prepare(ctx, original, durableTestQueue, PrepareOptions{DedupeSeconds: 60}); err != nil {
		t.Fatal(err)
	}
	claimed, err := h.client.Claim(ctx, original, durableTestQueue, "worker")
	if err != nil || claimed.Status != ClaimStatusClaimed || claimed.Claim == nil {
		t.Fatalf("claim = %#v, %v", claimed, err)
	}
	if ok, err := h.client.Complete(ctx, *claimed.Claim); err != nil || !ok {
		t.Fatalf("complete = %v, %v", ok, err)
	}
	h.clock.Advance(60*time.Second + time.Millisecond)
	alias := original
	alias.ID = "old-producer-alias"
	result, err := h.client.Claim(ctx, alias, durableTestQueue, "worker")
	if err != nil || result.Status != ClaimStatusTerminal {
		t.Fatalf("alias claim = %#v, %v", result, err)
	}
	if len(h.store.snapshot()) != 1 {
		t.Fatalf("row count = %d", len(h.store.snapshot()))
	}
}

func TestDurableRetryCannotChangeAutomaticIdentity(t *testing.T) {
	h := newQueueFixture(t)
	ctx := context.Background()
	input := testJob("one")
	if _, err := h.client.Prepare(ctx, input, durableTestQueue, PrepareOptions{DedupeSeconds: 60}); err != nil {
		t.Fatal(err)
	}
	claimed, err := h.client.Claim(ctx, input, durableTestQueue, "worker")
	if err != nil || claimed.Status != ClaimStatusClaimed || claimed.Claim == nil {
		t.Fatalf("claim = %#v, %v", claimed, err)
	}
	changed := input
	changed.Data = map[string]any{"source": "stream_offline", "sessionID": "other"}
	retried, err := h.client.Retry(ctx, *claimed.Claim, changed, h.clock.Now())
	if err != nil || retried {
		t.Fatalf("retry changed identity = %v, %v", retried, err)
	}
	active, err := h.client.AssertActive(ctx, *claimed.Claim)
	if err != nil || !active {
		t.Fatalf("active = %v, %v", active, err)
	}
}

func TestDurableBoundedRecoveryProgressesAcrossReadyBacklog(t *testing.T) {
	h := newQueueFixture(t)
	ctx := context.Background()
	base := h.clock.Now()
	for i := 0; i < 5; i++ {
		data := map[string]any{"source": "manual"}
		if i == 0 {
			data["notBeforeUnix"] = base.Unix() + 3600
		}
		job := testJob(fmt.Sprintf("job-%d", i), func(job *Job) {
			job.DedupeKey = fmt.Sprintf("dedupe-%d", i)
			job.Data = data
		})
		if _, err := h.client.Prepare(ctx, job, durableTestQueue, PrepareOptions{DedupeSeconds: 60}); err != nil {
			t.Fatal(err)
		}
	}
	first, err := h.client.Recover(ctx, durableTestQueue, RecoverOptions{Limit: 2})
	if err != nil || first.Examined != 2 || first.Published != 2 || first.Uncertain != 0 {
		t.Fatalf("first recovery = %#v, %v", first, err)
	}
	second, err := h.client.Recover(ctx, durableTestQueue, RecoverOptions{Limit: 2})
	if err != nil || second.Examined != 2 || second.Published != 2 || second.Uncertain != 0 {
		t.Fatalf("second recovery = %#v, %v", second, err)
	}
	if len(h.redis.queue(durableTestQueue)) != 4 {
		t.Fatalf("queue length = %d", len(h.redis.queue(durableTestQueue)))
	}
	third, err := h.client.Recover(ctx, durableTestQueue, RecoverOptions{Limit: 2})
	if err != nil || third.Examined != 0 {
		t.Fatalf("third recovery = %#v, %v", third, err)
	}
}

func TestDurableValidationAndInitializationFailure(t *testing.T) {
	h := newQueueFixture(t)
	ctx := context.Background()
	if _, err := h.client.Prepare(ctx, Job{}, durableTestQueue, PrepareOptions{DedupeSeconds: 60}); err == nil {
		t.Fatal("missing identity must fail")
	}
	if h.store.initCallCount() != 0 {
		t.Fatal("identity validation must run before model init")
	}
	input := testJob("one")
	if _, err := h.client.Prepare(ctx, input, durableTestQueue, PrepareOptions{DedupeSeconds: 0}); err == nil {
		t.Fatal("zero dedupe duration must fail")
	}
	if _, err := h.client.Prepare(ctx, input, durableTestQueue, PrepareOptions{DedupeSeconds: 60, AcceptanceKey: "wrong"}); err == nil {
		t.Fatal("acceptance key mismatch must fail")
	}
	if _, err := h.client.Claim(ctx, input, durableTestQueue, ""); err == nil {
		t.Fatal("empty owner must fail")
	}
	claim := Claim{IntentID: "intent-1", QueueKey: durableTestQueue, Owner: "worker", Token: "token-1"}
	if _, err := h.client.Retry(ctx, claim, Job{}, h.clock.Now()); err == nil {
		t.Fatal("retry identity must be validated")
	}
	if _, err := h.client.Retry(ctx, claim, input, time.Time{}); err == nil {
		t.Fatal("zero retry time must fail")
	}
	if _, err := h.client.Recover(ctx, "", RecoverOptions{Limit: 1}); err == nil {
		t.Fatal("empty recovery queue must fail")
	}
	if _, err := h.client.Recover(ctx, durableTestQueue, RecoverOptions{Limit: 0}); err == nil {
		t.Fatal("zero recovery limit must fail")
	}

	h2 := newQueueFixture(t)
	h2.store.setInitError(errors.New("index fail"))
	if _, err := h2.client.Prepare(ctx, input, durableTestQueue, PrepareOptions{DedupeSeconds: 60}); err == nil || !strings.Contains(err.Error(), "index fail") {
		t.Fatalf("expected init failure, got %v", err)
	}
	h2.store.setInitError(nil)
	if _, err := h2.client.Prepare(ctx, input, durableTestQueue, PrepareOptions{DedupeSeconds: 60}); err != nil {
		t.Fatal(err)
	}
	if _, err := h2.client.Prepare(ctx, input, durableTestQueue, PrepareOptions{DedupeSeconds: 60}); err != nil {
		t.Fatal(err)
	}
	if h2.store.initCallCount() != 2 {
		t.Fatalf("init calls = %d", h2.store.initCallCount())
	}

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	h3 := newQueueFixture(t)
	if _, err := h3.client.Enqueue(canceled, EnqueueInput{Job: "summary", DedupeToken: "x"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled enqueue error = %v", err)
	}
}

func TestDurableMultibyteFieldsAndSchemaContract(t *testing.T) {
	if CollectionName != "cron_job_intents" {
		t.Fatalf("collection = %q", CollectionName)
	}
	if len(collectionIndexSpecs) != 5 {
		t.Fatalf("index count = %d", len(collectionIndexSpecs))
	}
	expectedKeys := [][]string{
		{"jobID"},
		{"automaticKey"},
		{"activeKey"},
		{"queueKey", "status", "nextPublishAt", "_id"},
		{"queueKey", "status", "leaseUntil", "_id"},
	}
	for i, spec := range collectionIndexSpecs {
		if len(spec.Keys) != len(expectedKeys[i]) {
			t.Fatalf("index %d key count = %d", i, len(spec.Keys))
		}
		for j, entry := range spec.Keys {
			if entry.Key != expectedKeys[i][j] || entry.Value != 1 {
				t.Fatalf("index %d key %d = %#v", i, j, entry)
			}
		}
		if (i < 3) != spec.Unique || (i == 1 || i == 2) != spec.Sparse {
			t.Fatalf("index %d unique=%v sparse=%v", i, spec.Unique, spec.Sparse)
		}
	}
	wc := queueWriteConcern()
	if wc.W != 1 || wc.Journal == nil || !*wc.Journal {
		t.Fatalf("write concern = %#v", wc)
	}
	if !strings.HasPrefix(EnqueueDeduplicatedJobLua, "\nif KEYS[3]") || !strings.HasSuffix(EnqueueDeduplicatedJobLua, "return 1\n") {
		t.Fatal("enqueue Lua whitespace changed")
	}
	if !strings.HasPrefix(PublishDurableCronJobLua, "\nlocal found") || !strings.HasSuffix(PublishDurableCronJobLua, "return 1 end\n") {
		t.Fatal("publish Lua whitespace changed")
	}

	h := newQueueFixture(t)
	ctx := context.Background()
	input := testJob("🎬-id", func(job *Job) {
		job.Job = "stream-memory-summary"
		job.ChannelID = "チャンネル-日本"
		job.RequestedBy = "監視"
		job.DedupeKey = "dedupe:🔴"
		job.Data = map[string]any{
			"source":    "stream_offline",
			"sessionID": "セッション-é",
			"nested":    map[string]any{"ключ": "значение"},
		}
	})
	if _, err := h.client.Prepare(ctx, input, durableTestQueue, PrepareOptions{DedupeSeconds: 60}); err != nil {
		t.Fatal(err)
	}
	claimed, err := h.client.Claim(ctx, input, durableTestQueue, "ワーカー")
	if err != nil || claimed.Status != ClaimStatusClaimed {
		t.Fatalf("claim = %#v, %v", claimed, err)
	}
	if claimed.Job.ID != "🎬-id" || claimed.Job.ChannelID != "チャンネル-日本" || claimed.Job.RequestedBy != "監視" {
		t.Fatalf("multibyte fields = %#v", claimed.Job)
	}
	if claimed.Job.Data["sessionID"] != "セッション-é" {
		t.Fatalf("multibyte session = %#v", claimed.Job.Data)
	}
	nested, ok := claimed.Job.Data["nested"].(map[string]any)
	if !ok || nested["ключ"] != "значение" {
		t.Fatalf("multibyte nested = %#v", claimed.Job.Data["nested"])
	}
	serialized, err := Serialize(claimed.Job)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(serialized, `\u`) {
		t.Fatalf("payload escaped multibyte: %s", serialized)
	}
}
