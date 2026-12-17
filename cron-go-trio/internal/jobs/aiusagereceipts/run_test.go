package aiusagereceipts

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"sync"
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
	w                          *worker
	cache                      *usagetest.Cache
	clock                      *usagetest.Clock
	log                        *recorder
	persisted                  []string
	lookups, refreshes, checks int
}

func newHarness(vars core.MapVars) *harness {
	h := &harness{cache: usagetest.NewCache(), clock: usagetest.NewClock(start), log: &recorder{}}
	env := &core.Env{Vars: vars, Clock: h.clock, Log: h.log, Stdout: &bytes.Buffer{}}
	h.w = &worker{env: env, cfg: loadConfig(vars), cache: h.cache, stopping: context.Background(), limit: time.Hour}
	h.w.persist = func(_ context.Context, r usage.QueuedReceipt, tier string) (string, error) {
		h.persisted = append(h.persisted, r.ID+":"+tier)
		switch r.ID {
		case "dup":
			return usage.Duplicate, nil
		case "bad":
			return "", errors.New("mongo write failed")
		}
		return usage.Inserted, nil
	}
	h.w.lookupTier = func(context.Context, string) (string, error) { h.lookups++; return usage.TierPro, nil }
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
	if !slices.Equal(h.persisted, []string{"left:pro", "dup:pro", "bad:pro", "bad:pro", "bad:pro"}) || h.lookups != 1 {
		t.Fatalf("persist calls = %v, tier lookups = %d", h.persisted, h.lookups)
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
	h.w.persist = func(context.Context, usage.QueuedReceipt, string) (string, error) {
		<-release
		return "", errors.New("late")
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
