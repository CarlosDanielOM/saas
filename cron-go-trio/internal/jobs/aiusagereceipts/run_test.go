package aiusagereceipts

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/usage"
	"dimacron/internal/usage/usagetest"
)

type logLine struct {
	level, message string
	fields         core.Fields
}

type recorder struct {
	mu    sync.Mutex
	lines []logLine
}

func (r *recorder) add(level, message string, fields core.Fields) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lines = append(r.lines, logLine{level, message, fields})
}
func (r *recorder) Info(m string, f core.Fields)  { r.add("info", m, f) }
func (r *recorder) Warn(m string, f core.Fields)  { r.add("warn", m, f) }
func (r *recorder) Error(m string, f core.Fields) { r.add("error", m, f) }

func (r *recorder) count(message string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, line := range r.lines {
		if line.message == message {
			n++
		}
	}
	return n
}

// timerClock keeps fake time but fires After on real timers, so the unit
// watchdog can trip.
type timerClock struct{ *usagetest.Clock }

func (timerClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

var start = time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)

const failedLine = "Receipt persistence failed; requeued or retained in dead letters"

func receipt(id string) string {
	return `{"channelID":"1","customerId":"cus_1","id":"` + id + `","occurredAt":"2026-12-17T11:00:00.000Z","credits":5,"actorName":"Ñandú 😀"}`
}

type harness struct {
	w                 *worker
	cache             *queueCache
	clock             *usagetest.Clock
	log               *recorder
	persisted         []string
	refreshes, checks int
	mu                sync.Mutex
}

func newHarness(vars core.MapVars) *harness {
	h := &harness{cache: &queueCache{Cache: usagetest.NewCache()}, clock: usagetest.NewClock(start), log: &recorder{}}
	env := &core.Env{Vars: vars, Clock: h.clock, Log: h.log, Stdout: &bytes.Buffer{}}
	h.w = &worker{env: env, cfg: loadConfig(vars), cache: h.cache, stopping: context.Background(), limit: time.Hour}
	h.w.persist = func(_ context.Context, ch, customer, tier string, receipts []usage.QueuedReceipt) ([]usage.ReceiptOutcome, error) {
		h.mu.Lock()
		defer h.mu.Unlock()
		results := make([]usage.ReceiptOutcome, len(receipts))
		for i, r := range receipts {
			if tier != "" || r.ChannelID != ch || r.CustomerID != customer {
				return nil, errors.New("unexpected group or plan")
			}
			h.persisted = append(h.persisted, r.ID)
			switch r.ID {
			case "dup":
				results[i].Result = usage.Duplicate
			case "bad":
				results[i].Err = errors.New("mongo write failed")
			case "expired":
				results[i].Result = usage.Expired
			default:
				results[i].Result = usage.Inserted
			}
		}
		return results, nil
	}
	h.w.repair = func(context.Context, string, int) (string, error) { return "", nil }
	h.w.refresh = func(ctx context.Context, stopping func() bool, bound usage.Bound) error {
		h.refreshes++
		return bound(ctx, func(context.Context) error { return nil })
	}
	h.w.monitor = func(context.Context) error { h.checks++; return nil }
	return h
}

func TestConfigClampsLikeTheWorker(t *testing.T) {
	c := loadConfig(core.MapVars{})
	want := `{"worker":"ai_usage_receipts","message":"Dry run mode - resolved configuration","config":{"intervalMs":1000,"batchSize":200,"lockKey":"worker:ai-usage-receipts:lock","lockTtlSeconds":300}}`
	if got := c.dryRun(); got != want {
		t.Fatalf("dry run = %s", got)
	}
	c = loadConfig(core.MapVars{"AI_USAGE_RECEIPTS_INTERVAL_MS": "10", "AI_USAGE_RECEIPTS_BATCH_SIZE": "2.2", "AI_USAGE_RECEIPTS_LOCK_TTL_SECONDS": "45.9"})
	if c.interval() != 250*time.Millisecond || c.batchSize != 3 || c.lockTTLSeconds != 45 || c.heartbeat() != 15*time.Second {
		t.Fatalf("clamped config = %+v", c)
	}
	c = loadConfig(core.MapVars{"AI_USAGE_RECEIPTS_INTERVAL_MS": "abc", "AI_USAGE_RECEIPTS_BATCH_SIZE": "5000", "AI_USAGE_RECEIPTS_LOCK_TTL_SECONDS": "Infinity"})
	if c.interval() != time.Second || c.batchSize != 1000 || c.lockTTLSeconds != 300 || c.heartbeat() != 100*time.Second {
		t.Fatalf("non-numeric values fall back: %+v", c)
	}
}

func TestDisabledWorkerPrintsOneLine(t *testing.T) {
	var out bytes.Buffer
	env := &core.Env{Vars: core.MapVars{"AI_USAGE_RECEIPTS_ENABLED": "false"}, Stdout: &out}
	if err := Run(context.Background(), env); err != nil || out.String() != disabledLine+"\n" {
		t.Fatalf("disabled run = %q %v", out.String(), err)
	}
}

func TestBatchPersistsRetriesAndDeadLetters(t *testing.T) {
	h := newHarness(core.MapVars{})
	// A receipt left in processing by a crashed batch is reclaimed first.
	h.cache.Push(usage.ReceiptProcessingKey, receipt("left"))
	h.cache.Push(usage.ReceiptQueueKey, receipt("dup"), "not json", receipt("bad"))

	outcome, err := h.w.pass(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Events != 0 || !outcome.Failed || outcome.Ready || h.w.delay(&outcome) != time.Second {
		t.Fatalf("a batch with failures is not counted and keeps the interval: %+v", outcome)
	}
	if !slices.Equal(h.persisted, []string{"left", "dup", "bad", "bad", "bad"}) {
		t.Fatalf("persist calls = %v", h.persisted)
	}
	if dead := h.cache.List(usage.ReceiptsQueue.Dead); !slices.Equal(dead, []string{"not json", receipt("bad")}) {
		t.Fatalf("malformed entries die at once, failing ones after 3 attempts: %v", dead)
	}
	if len(h.cache.List(usage.ReceiptQueueKey)) != 0 || len(h.cache.List(usage.ReceiptProcessingKey)) != 0 {
		t.Fatal("queue and processing list are drained")
	}
	if h.cache.KV[usage.GenerationKey("1")] != "2" {
		t.Fatalf("generation bumps once per persisted receipt: %q", h.cache.KV[usage.GenerationKey("1")])
	}
	if _, held := h.cache.KV[defaultLockKey]; held {
		t.Fatal("the batch lease is released")
	}
	if h.log.count(failedLine) != 3 || h.log.count("AI usage receipt batch completed") != 1 {
		t.Fatalf("logs = %+v", h.log.lines)
	}
	for _, line := range h.log.lines {
		if line.message == "AI usage receipt batch completed" && (line.fields["processed"] != 6 || line.fields["invalid"] != 1 || line.fields["failed"] != 3 || line.fields["inserted"] != 1 || line.fields["duplicates"] != 1) {
			t.Fatalf("batch counts = %v", line.fields)
		}
	}
	if h.refreshes != 1 || h.checks != 1 {
		t.Fatal("maintenance runs after the batch")
	}
	if _, err := h.w.pass(context.Background()); err != nil || h.refreshes != 1 {
		t.Fatal("maintenance waits 10 s between runs")
	}
	_ = h.clock.Sleep(context.Background(), maintenanceGap)
	if _, err := h.w.pass(context.Background()); err != nil || h.refreshes != 2 || h.checks != 2 {
		t.Fatal("maintenance runs again after the gap")
	}
}

func TestFullCleanBatchContinuesAtOnce(t *testing.T) {
	h := newHarness(core.MapVars{"AI_USAGE_RECEIPTS_BATCH_SIZE": "2"})
	h.cache.Push(usage.ReceiptQueueKey, receipt("a"), receipt("b"), receipt("c"))
	outcome, err := h.w.pass(context.Background())
	if err != nil || outcome.Events != 2 || !outcome.Ready || h.w.delay(&outcome) != 0 {
		t.Fatalf("full batch = %+v %v", outcome, err)
	}
	outcome, err = h.w.pass(context.Background())
	if err != nil || outcome.Events != 1 || outcome.Ready || h.w.delay(&outcome) != time.Second {
		t.Fatalf("partial batch = %+v %v", outcome, err)
	}
}

func TestHeldLeaseSkipsTheBatch(t *testing.T) {
	h := newHarness(core.MapVars{})
	h.cache.KV[defaultLockKey] = "other-owner"
	h.cache.Push(usage.ReceiptQueueKey, receipt("a"))
	outcome, err := h.w.pass(context.Background())
	if err != nil || outcome.Events != 0 || outcome.Failed || len(h.persisted) != 0 {
		t.Fatalf("held lease = %+v %v", outcome, err)
	}
	if h.cache.KV[defaultLockKey] != "other-owner" || len(h.cache.List(usage.ReceiptQueueKey)) != 1 {
		t.Fatal("another owner's lease and queue are untouched")
	}
}

func TestQueueFailureFailsThePassAndReleasesTheLease(t *testing.T) {
	h := newHarness(core.MapVars{})
	h.cache.Errors["claim"] = errors.New("valkey down")
	h.cache.Push(usage.ReceiptQueueKey, receipt("a"))
	if _, err := h.w.pass(context.Background()); err == nil || err.Error() != "valkey down" {
		t.Fatalf("pass error = %v", err)
	}
	if _, held := h.cache.KV[defaultLockKey]; held || h.refreshes != 0 {
		t.Fatal("the lease is released and maintenance skipped")
	}
}

func TestWatchdogFailsThePassWithoutDroppingTheReceipt(t *testing.T) {
	h := newHarness(core.MapVars{})
	h.w.env.Clock = timerClock{h.clock}
	h.w.limit = 200 * time.Millisecond
	release := make(chan struct{})
	defer close(release)
	h.w.persist = func(context.Context, string, string, string, []usage.QueuedReceipt) ([]usage.ReceiptOutcome, error) {
		<-release
		return nil, errors.New("late")
	}
	h.cache.Push(usage.ReceiptQueueKey, receipt("slow"))
	if _, err := h.w.pass(context.Background()); !errors.Is(err, errUnitTimeout) {
		t.Fatalf("pass error = %v", err)
	}
	if processing := h.cache.List(usage.ReceiptProcessingKey); !slices.Equal(processing, []string{receipt("slow")}) {
		t.Fatalf("the claimed receipt stays in processing for the next reclaim: %v", processing)
	}
	if _, held := h.cache.KV[defaultLockKey]; !held {
		t.Fatal("the lease keeps its TTL while the step may still run")
	}
}

func TestReclaimBoundAndOwnershipChangeBetweenChunks(t *testing.T) {
	h := newHarness(core.MapVars{"AI_USAGE_RECEIPTS_BATCH_SIZE": "202"})
	for i := range 200 {
		h.cache.Push(usage.ReceiptProcessingKey, receipt(strconv.Itoa(i)))
	}
	remaining := []string{receipt("dup"), receipt("bad"), receipt("expired")}
	h.cache.Push(usage.ReceiptProcessingKey, remaining...)
	h.cache.Push(usage.ReceiptQueueKey, receipt("next"))
	persist := h.w.persist
	h.w.persist = func(ctx context.Context, ch, cust, tier string, rs []usage.QueuedReceipt) ([]usage.ReceiptOutcome, error) {
		if rs[0].ID == "dup" {
			h.cache.KV[defaultLockKey] = "successor"
		}
		return persist(ctx, ch, cust, tier, rs)
	}
	b, err := h.w.runBatch(t.Context())
	if err != nil || b.success || b.ready || !slices.Equal(h.cache.claims, []int{200, 2}) || !slices.Equal(h.cache.settlements, []int{200, 2}) {
		t.Fatalf("handoff: %+v %v claims %v settlements %v", b, err, h.cache.claims, h.cache.settlements)
	}
	if h.cache.KV[defaultLockKey] != "successor" || h.cache.KV[usage.GenerationKey("1")] != "200" ||
		!slices.Equal(h.cache.List(usage.ReceiptProcessingKey), remaining) ||
		!slices.Equal(h.cache.List(usage.ReceiptQueueKey), []string{receipt("next")}) ||
		h.cache.KV[usage.ReceiptsQueue.RetryKey(receipt("bad"))] != "" || h.log.count(failedLine) != 0 {
		t.Fatal("stale owner mutated the second chunk or lost the first")
	}
	if _, err := h.w.claim(t.Context(), "former-owner", 1, false); !errors.Is(err, errQueueLeaseLost) {
		t.Fatalf("stale continuation: %v", err)
	}
	delete(h.cache.KV, defaultLockKey)
	h.w.persist = persist
	if _, err = h.w.runBatch(t.Context()); err != nil || h.cache.KV[usage.GenerationKey("1")] != "203" || len(h.cache.List(usage.ReceiptProcessingKey)) != 0 {
		t.Fatalf("reclaim after handoff: %v %v", err, h.cache.KV)
	}
}

func TestStopFinishesInFlightGroupsOnly(t *testing.T) {
	h := newHarness(core.MapVars{})
	stopping, stop := context.WithCancel(t.Context())
	defer stop()
	h.w.stopping = stopping
	var started atomic.Int32
	var unstarted []string
	for i := range groupConcurrency + 3 {
		raw := strings.Replace(receipt(strconv.Itoa(i)), "cus_1", "cus_"+strconv.Itoa(i), 1)
		h.cache.Push(usage.ReceiptQueueKey, raw)
		if i >= groupConcurrency {
			unstarted = append(unstarted, raw)
		}
	}
	persist := h.w.persist
	h.w.persist = func(ctx context.Context, ch, cust, tier string, rs []usage.QueuedReceipt) ([]usage.ReceiptOutcome, error) {
		if started.Add(1) == groupConcurrency {
			stop()
		}
		select {
		case <-stopping.Done():
		case <-time.After(2 * time.Second):
			stop()
			return nil, errors.New("groups did not run concurrently")
		}
		return persist(ctx, ch, cust, tier, rs)
	}
	out, err := h.w.pass(t.Context())
	if err != nil || out.Events != groupConcurrency || out.Ready || h.refreshes != 0 || started.Load() != groupConcurrency ||
		!slices.Equal(h.cache.List(usage.ReceiptProcessingKey), unstarted) || h.cache.KV[defaultLockKey] != "" {
		t.Fatalf("stop: %+v %v started %d processing %v", out, err, started.Load(), h.cache.List(usage.ReceiptProcessingKey))
	}
}

func TestMissingLedgerOutcomeNeverAcknowledged(t *testing.T) {
	h := newHarness(core.MapVars{})
	h.cache.Push(usage.ReceiptQueueKey, receipt("a"))
	h.w.persist = func(context.Context, string, string, string, []usage.QueuedReceipt) ([]usage.ReceiptOutcome, error) {
		return nil, nil
	}
	if _, err := h.w.runBatch(t.Context()); err == nil || len(h.cache.settlements) != 0 || len(h.cache.List(usage.ReceiptProcessingKey)) != 1 || h.cache.KV[defaultLockKey] != "" {
		t.Fatalf("incomplete ledger result: %v %v", err, h.cache.KV)
	}
}

func TestRepairBudgetAndProgressOnPartialFailure(t *testing.T) {
	h := newHarness(core.MapVars{})
	var cursors []string
	h.w.repair = func(ctx context.Context, after string, limit int) (string, error) {
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) > 5*time.Second || time.Until(deadline) <= 0 || limit != 8 {
			t.Errorf("unexpected repair deadline %v or limit %d", deadline, limit)
		}
		cursors = append(cursors, after)
		return "next-day", context.DeadlineExceeded
	}
	for range 4 {
		if _, err := h.w.pass(t.Context()); err != nil {
			t.Fatal(err)
		}
		_ = h.clock.Sleep(t.Context(), maintenanceGap)
	}
	if !slices.Equal(cursors, []string{"", "next-day"}) || h.refreshes != 4 || h.checks != 4 {
		t.Fatalf("repair cursors %v, dashboard runs %d, queue checks %d", cursors, h.refreshes, h.checks)
	}
}

type heartbeatClock struct {
	*usagetest.Clock
	tick chan time.Time
}

func (c heartbeatClock) After(d time.Duration) <-chan time.Time {
	if d == 100*time.Second {
		return c.tick
	}
	return c.Clock.After(d)
}

func TestFailedHeartbeatCancelsPersistenceWithoutRetries(t *testing.T) {
	h := newHarness(core.MapVars{})
	tick := make(chan time.Time, 1)
	h.w.env.Clock = heartbeatClock{h.clock, tick}
	h.cache.Errors["extend"] = errors.New("renewal failed")
	h.cache.Push(usage.ReceiptQueueKey, receipt("a"))
	h.w.persist = func(ctx context.Context, _, _, _ string, _ []usage.QueuedReceipt) ([]usage.ReceiptOutcome, error) {
		tick <- start
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(2 * time.Second):
			t.Error("lease loss did not cancel the group")
			return nil, errors.New("still running")
		}
	}
	b, err := h.w.runBatch(t.Context())
	if err != nil || b.success || b.ready || len(h.cache.settlements) != 0 || len(h.cache.List(usage.ReceiptProcessingKey)) != 1 || h.log.count(failedLine) != 0 {
		t.Fatalf("lease loss: %+v %v settlements %v", b, err, h.cache.settlements)
	}
}

func TestSettlementFailureReclaimsWithoutSpendingRetries(t *testing.T) {
	h := newHarness(core.MapVars{})
	raw := receipt("dup")
	h.cache.Push(usage.ReceiptQueueKey, raw)
	h.cache.Errors["complete"] = errors.New("Valkey unavailable")
	if _, err := h.w.runBatch(t.Context()); err == nil || h.cache.KV[defaultLockKey] != "" ||
		!slices.Equal(h.cache.List(usage.ReceiptProcessingKey), []string{raw}) || h.cache.KV[usage.ReceiptsQueue.RetryKey(raw)] != "" {
		t.Fatalf("unconfirmed settlement: %v %v", err, h.cache.KV)
	}
	delete(h.cache.Errors, "complete")
	b, err := h.w.runBatch(t.Context())
	if err != nil || !b.success || b.processed != 1 || h.cache.KV[usage.GenerationKey("1")] != "1" || len(h.cache.List(usage.ReceiptProcessingKey)) != 0 {
		t.Fatalf("reclaim: %+v %v %v", b, err, h.cache.KV)
	}
}

func TestBusyLedgerDefersWithoutSpendingAttempts(t *testing.T) {
	for _, cause := range []error{usage.ErrLedgerBusy, usage.ErrLeaseLost} {
		h := newHarness(core.MapVars{"AI_USAGE_RECEIPTS_BATCH_SIZE": "2"})
		persist := h.w.persist
		h.w.persist = func(context.Context, string, string, string, []usage.QueuedReceipt) ([]usage.ReceiptOutcome, error) {
			return nil, cause
		}
		first, second := receipt("first"), receipt("second")
		h.cache.Push(usage.ReceiptQueueKey, first, second)
		for range 4 {
			result, err := h.w.pass(t.Context())
			if err != nil || result.Ready || !result.Failed || h.w.delay(&result) == 0 {
				t.Fatal(result, err)
			}
			if !slices.Equal(h.cache.List(usage.ReceiptProcessingKey), []string{first, second}) ||
				len(h.cache.List(usage.ReceiptsQueue.Dead)) != 0 || h.cache.KV[usage.ReceiptsQueue.RetryKey(first)] != "" ||
				h.cache.Hashes[usage.ReceiptsQueue.HealthKey()]["failures"] != "" {
				t.Fatal("spent retries on contention")
			}
		}
		h.w.persist = persist
		result, err := h.w.pass(t.Context())
		if err != nil || result.Events != 2 || len(h.cache.List(usage.ReceiptProcessingKey)) != 0 {
			t.Fatal(result, err)
		}
	}
}

func TestRepairWatchdogStopsStalledMaintenance(t *testing.T) {
	h := newHarness(core.MapVars{})
	h.w.env.Clock = timerClock{h.clock}
	h.w.limit = 200 * time.Millisecond
	release := make(chan struct{})
	defer close(release)
	h.w.repair = func(context.Context, string, int) (string, error) { <-release; return "", nil }
	if err := h.w.maintain(t.Context()); !errors.Is(err, errUnitTimeout) {
		t.Fatalf("watchdog: %v", err)
	}
}
