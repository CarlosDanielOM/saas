package aiusagereceipts

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/usage"
	"dimacron/internal/workertest"
	"github.com/redis/go-redis/v9"
)

func assertDeadAdded(t *testing.T, sink *workertest.TelemetrySink, want int64) {
	t.Helper()
	r, ok := sink.Find("ai-usage-receipts.dead_added", "ok")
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

func attachTelemetry(t *testing.T, h *harness) (*core.Env, *workertest.TelemetrySink) {
	t.Helper()
	sink := &workertest.TelemetrySink{}
	env := core.NewEnv(nil)
	env.Vars = h.w.env.Vars
	env.Clock = h.clock
	env.Log = h.log
	env.Stdout = &bytes.Buffer{}
	env.TelemetryPhase = 10 * time.Second
	env.NewTelemetryClient = func(*redis.Options) core.TelemetryClient { return sink }
	env.StartTelemetry()
	env.BindWorker("ai-usage-receipts", core.WorkerQueue{})
	t.Cleanup(func() { _ = env.DrainTelemetry(context.Background()) })
	h.w.env = env
	return env, sink
}

func TestReceiptsTelemetryDeadAdded(t *testing.T) {
	t.Run("invalid and exhausted receipts count once and monitor re-read does not", func(t *testing.T) {
		h := newHarness(core.MapVars{"DRAGONFLY_HOST": "offline"})
		env, sink := attachTelemetry(t, h)
		h.w.monitor = func(ctx context.Context) error {
			_, err := usage.MonitorQueues(ctx, h.cache, env.Vars, env.Log, h.clock.Now())
			return err
		}
		h.cache.Push(usage.ReceiptQueueKey, receipt("ok"), "not json", receipt("bad"))

		if _, err := h.w.pass(t.Context()); err != nil {
			t.Fatal(err)
		}
		_ = h.clock.Sleep(t.Context(), maintenanceGap)
		if _, err := h.w.pass(t.Context()); err != nil {
			t.Fatal(err)
		}

		_ = env.DrainTelemetry(context.Background())
		assertDeadAdded(t, sink, 2)
		if r, ok := sink.Find("ai-usage-receipts.retries", "ok"); !ok || r.Sum != 2 {
			t.Fatalf("retries = %+v %v", r, ok)
		}
	})

	t.Run("requeued attempts before exhaustion do not count dead", func(t *testing.T) {
		h := newHarness(core.MapVars{"DRAGONFLY_HOST": "offline", "AI_USAGE_RECEIPTS_BATCH_SIZE": "2"})
		env, sink := attachTelemetry(t, h)
		h.cache.Push(usage.ReceiptQueueKey, receipt("bad"))

		if _, err := h.w.pass(t.Context()); err != nil {
			t.Fatal(err)
		}

		_ = env.DrainTelemetry(context.Background())
		assertDeadAdded(t, sink, 0)
		if r, ok := sink.Find("ai-usage-receipts.retries", "ok"); !ok || r.Sum != 2 {
			t.Fatalf("retries = %+v %v", r, ok)
		}
	})

	t.Run("failed dead-letter write does not count", func(t *testing.T) {
		h := newHarness(core.MapVars{"DRAGONFLY_HOST": "offline"})
		env, sink := attachTelemetry(t, h)
		h.cache.Errors["fail"] = errors.New("valkey down")
		h.cache.Push(usage.ReceiptQueueKey, "not json")

		if _, err := h.w.pass(t.Context()); err == nil {
			t.Fatal("expected fail error")
		}

		_ = env.DrainTelemetry(context.Background())
		assertDeadAdded(t, sink, 0)
	})

	t.Run("not-claimed entry does not count", func(t *testing.T) {
		h := newHarness(core.MapVars{"DRAGONFLY_HOST": "offline"})
		env, sink := attachTelemetry(t, h)
		raw := receipt("bad")
		h.cache.KV[usage.ReceiptsQueue.RetryKey(raw)] = "2"
		h.w.persist = func(context.Context, string, string, string, []usage.QueuedReceipt) ([]usage.ReceiptOutcome, error) {
			delete(h.cache.Lists, usage.ReceiptProcessingKey)
			return nil, errors.New("mongo write failed")
		}
		h.cache.Push(usage.ReceiptQueueKey, raw)

		if _, err := h.w.pass(t.Context()); err != nil {
			t.Fatal(err)
		}

		_ = env.DrainTelemetry(context.Background())
		assertDeadAdded(t, sink, 0)
	})
}

func TestPartialBatchTelemetry(t *testing.T) {
	h := newHarness(core.MapVars{"DRAGONFLY_HOST": "offline", "AI_USAGE_RECEIPTS_BATCH_SIZE": "3"})
	env, sink := attachTelemetry(t, h)
	queued := func(id string) string { return `{"enqueuedAt":"2026-12-17T11:59:57Z",` + receipt(id)[1:] }
	h.cache.Push(usage.ReceiptProcessingKey, queued("bad"), queued("grant"))
	h.cache.Push(usage.ReceiptQueueKey, "", receipt("later"))
	out, err := h.w.pass(t.Context())
	if err != nil || !out.Failed || out.Events != 0 || out.Ready || !slices.Equal(h.cache.List(usage.ReceiptQueueKey), []string{receipt("later"), queued("bad")}) {
		t.Fatalf("partial pass: %+v %v queue %v", out, err, h.cache.List(usage.ReceiptQueueKey))
	}
	_ = env.DrainTelemetry(context.Background())
	assertDeadAdded(t, sink, 1)
	for _, want := range []struct {
		name, outcome string
		count         int
	}{
		{"item_ms", "ok", 1}, {"item_ms", "error", 2}, {"wait_ms", "ok", 2}, {"retries", "ok", 1},
	} {
		row, ok := sink.Find("ai-usage-receipts."+want.name, want.outcome)
		if !ok || row.Count != want.count || (want.name == "wait_ms" && row.Sum != 6000) {
			t.Fatalf("metric %v got %+v", want, row)
		}
	}
}
