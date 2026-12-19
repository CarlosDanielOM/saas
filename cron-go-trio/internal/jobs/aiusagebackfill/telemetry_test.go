package aiusagebackfill

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/usage"
	"dimacron/internal/workertest"
	"github.com/redis/go-redis/v9"
)

func TestSweepCountsOnlyHandledJobs(t *testing.T) {
	h := newHarness(core.MapVars{"DRAGONFLY_HOST": "offline"}).withOwner()
	env, sink := attachTelemetry(t, h)
	if n, err := h.c.sweep(t.Context(), usage.ReasonStartupSweep); err != nil || n != 1 {
		t.Fatalf("startup sweep = %d, %v", n, err)
	}
	if n, err := h.c.sweep(t.Context(), usage.ReasonDailySweep); err != nil || n != 0 {
		t.Fatalf("deduplicated sweep = %d, %v", n, err)
	}
	if processed, err := h.c.processOne(t.Context(), t.Context()); err != nil || !processed {
		t.Fatalf("processOne = %v, %v", processed, err)
	}
	if err := env.DrainTelemetry(t.Context()); err != nil {
		t.Fatal(err)
	}
	for metric, want := range map[string]int64{"pass_ms": 2, "idle_ms": 1, "item_ms": 1, "items": 1} {
		row, ok := sink.Find("ai-usage-backfill."+metric, "ok")
		if !ok || int64(row.Count) != want || (metric == "items" && row.Sum != 1) {
			t.Errorf("%s = %+v, want %d", metric, row, want)
		}
	}
}

func TestBackfillTelemetryEmptyPollSuccessAndRetry(t *testing.T) {
	h := newHarness(core.MapVars{
		"DRAGONFLY_HOST":                     "offline",
		"AI_USAGE_BACKFILL_REQUEST_DELAY_MS": "5000",
	}).withOwner()
	sink := &workertest.TelemetrySink{}
	env := core.NewEnv(nil)
	env.Vars = h.c.env.Vars
	env.Clock = h.clock
	env.Log = h.log
	env.Stdout = &bytes.Buffer{}
	env.NewTelemetryClient = func(*redis.Options) core.TelemetryClient { return sink }
	env.StartTelemetry()
	env.BindWorker("ai-usage-backfill", core.WorkerQueue{})
	defer env.DrainTelemetry(context.Background())
	h.c.env = env

	// 1. Empty queue poll: idle_ms only, no item_ms.
	processed, err := h.c.processOne(t.Context(), t.Context())
	if err != nil || processed {
		t.Fatalf("empty poll = %v %v", processed, err)
	}

	// 2. Claimed job queued 2 seconds earlier: wait_ms ~ 2000ms, item_ms excludes 5s requestDelayMS.
	queuedAt := h.clock.Now().Add(-2 * time.Second)
	job := usage.BackfillJob{
		ID: "j1", ChannelID: "1", CustomerID: "cus_1", PlanTier: usage.TierPro,
		CoverageStart: "2026-09-19T00:00:00.000Z", RequestedAt: usage.ISO(queuedAt),
		Reason: usage.ReasonStartupSweep, DedupeKey: dedupeKey,
	}
	h.cache.Push(usage.BackfillQueueKey, job.JSON())
	processed, err = h.c.processOne(t.Context(), t.Context())
	if err != nil || !processed {
		t.Fatalf("success processOne = %v %v", processed, err)
	}

	// 3. Failed job that requeues: records item_ms error and retries=1.
	h.fail = errors.New("polar 503")
	h.cache.Push(usage.BackfillQueueKey, job.JSON())
	processed, err = h.c.processOne(t.Context(), t.Context())
	if err != nil || !processed {
		t.Fatalf("retry processOne = %v %v", processed, err)
	}

	_ = env.DrainTelemetry(context.Background())

	if r, ok := sink.Find("ai-usage-backfill.idle_ms", "ok"); !ok || r.Count != 1 {
		t.Fatalf("idle_ms = %+v %v", r, ok)
	}
	if r, ok := sink.Find("ai-usage-backfill.item_ms", "ok"); !ok || r.Count != 1 || r.Sum >= 5000 {
		t.Fatalf("item_ms ok (must exclude 5s pacing sleep) = %+v %v", r, ok)
	}
	if r, ok := sink.Find("ai-usage-backfill.item_ms", "error"); !ok || r.Count != 1 {
		t.Fatalf("item_ms error = %+v %v", r, ok)
	}
	if r, ok := sink.Find("ai-usage-backfill.wait_ms", "ok"); !ok || r.Count != 2 || r.Sum < 2000 {
		t.Fatalf("wait_ms = %+v %v", r, ok)
	}
	if r, ok := sink.Find("ai-usage-backfill.retries", "ok"); !ok || r.Count != 1 {
		t.Fatalf("retries = %+v %v", r, ok)
	}
	if r, ok := sink.Find("ai-usage-backfill.items", "ok"); !ok || r.Count != 1 || r.Sum != 1 {
		t.Fatalf("items = %+v %v", r, ok)
	}
}

func assertDeadAdded(t *testing.T, sink *workertest.TelemetrySink, want int64) {
	t.Helper()
	r, ok := sink.Find("ai-usage-backfill.dead_added", "ok")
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
	env.Vars = h.c.env.Vars
	env.Clock = h.clock
	env.Log = h.log
	env.Stdout = &bytes.Buffer{}
	env.TelemetryPhase = 10 * time.Second
	env.NewTelemetryClient = func(*redis.Options) core.TelemetryClient { return sink }
	env.StartTelemetry()
	env.BindWorker("ai-usage-backfill", core.WorkerQueue{})
	t.Cleanup(func() { _ = env.DrainTelemetry(context.Background()) })
	h.c.env = env
	return env, sink
}

func TestBackfillTelemetryDeadAdded(t *testing.T) {
	validJob := func(clockTime time.Time) string {
		return usage.BackfillJob{
			ID: "j1", ChannelID: "1", CustomerID: "cus_1", PlanTier: usage.TierPro,
			CoverageStart: "2026-09-19T00:00:00.000Z", RequestedAt: usage.ISO(clockTime),
			Reason: usage.ReasonStartupSweep, DedupeKey: dedupeKey,
		}.JSON()
	}

	t.Run("invalid raw queue transfer counts once", func(t *testing.T) {
		h := newHarness(core.MapVars{"DRAGONFLY_HOST": "offline"}).withOwner()
		env, sink := attachTelemetry(t, h)
		h.cache.Push(usage.BackfillQueueKey, "{bad")
		processed, err := h.c.processOne(t.Context(), t.Context())
		if err != nil || !processed {
			t.Fatalf("invalid processOne = %v %v", processed, err)
		}
		_ = env.DrainTelemetry(context.Background())
		assertDeadAdded(t, sink, 1)
	})

	t.Run("requeued retries do not count dead until exhausted", func(t *testing.T) {
		h := newHarness(core.MapVars{"DRAGONFLY_HOST": "offline"}).withOwner()
		env, sink := attachTelemetry(t, h)
		h.fail = errors.New("polar 503")
		h.cache.Push(usage.BackfillQueueKey, validJob(h.clock.Now()))
		for i := range 2 {
			if processed, err := h.c.processOne(t.Context(), t.Context()); err != nil || !processed {
				t.Fatalf("attempt %d = %v %v", i+1, processed, err)
			}
		}
		_ = env.DrainTelemetry(context.Background())
		assertDeadAdded(t, sink, 0)
	})

	t.Run("exhausted retries count dead once", func(t *testing.T) {
		h := newHarness(core.MapVars{"DRAGONFLY_HOST": "offline"}).withOwner()
		env, sink := attachTelemetry(t, h)
		h.fail = errors.New("polar 503")
		h.cache.Push(usage.BackfillQueueKey, validJob(h.clock.Now()))
		for i := range 3 {
			if processed, err := h.c.processOne(t.Context(), t.Context()); err != nil || !processed {
				t.Fatalf("attempt %d = %v %v", i+1, processed, err)
			}
		}
		_ = env.DrainTelemetry(context.Background())
		assertDeadAdded(t, sink, 1)
	})

	t.Run("failed redis dead-letter write does not count", func(t *testing.T) {
		h := newHarness(core.MapVars{"DRAGONFLY_HOST": "offline", "AI_USAGE_BACKFILL_MAX_ATTEMPTS": "1"}).withOwner()
		env, sink := attachTelemetry(t, h)
		h.cache.Errors["fail"] = errors.New("valkey down")
		h.cache.Push(usage.BackfillQueueKey, "{bad")
		if _, err := h.c.processOne(t.Context(), t.Context()); err == nil {
			t.Fatal("expected invalid fail error")
		}
		h.fail = errors.New("polar 503")
		h.cache.Push(usage.BackfillQueueKey, validJob(h.clock.Now()))
		if _, err := h.c.processOne(t.Context(), t.Context()); err == nil {
			t.Fatal("expected exhausted fail error")
		}
		_ = env.DrainTelemetry(context.Background())
		assertDeadAdded(t, sink, 0)
	})

	t.Run("not-claimed entry does not count", func(t *testing.T) {
		h := newHarness(core.MapVars{"DRAGONFLY_HOST": "offline", "AI_USAGE_BACKFILL_MAX_ATTEMPTS": "1"}).withOwner()
		env, sink := attachTelemetry(t, h)
		h.c.sync = func(context.Context, usage.BackfillJob) (usage.BackfillResult, error) {
			delete(h.cache.Lists, usage.BackfillProcessingKey)
			return usage.BackfillResult{}, errors.New("polar 503")
		}
		h.cache.Push(usage.BackfillQueueKey, validJob(h.clock.Now()))
		if processed, err := h.c.processOne(t.Context(), t.Context()); err != nil || !processed {
			t.Fatalf("not-claimed processOne = %v %v", processed, err)
		}
		_ = env.DrainTelemetry(context.Background())
		assertDeadAdded(t, sink, 0)
	})

	t.Run("confirmed dead write still counts if dedupe release fails", func(t *testing.T) {
		h := newHarness(core.MapVars{"DRAGONFLY_HOST": "offline", "AI_USAGE_BACKFILL_MAX_ATTEMPTS": "1"}).withOwner()
		env, sink := attachTelemetry(t, h)
		h.fail = errors.New("polar 503")
		h.cache.Errors["release"] = errors.New("release failed")
		h.cache.Push(usage.BackfillQueueKey, validJob(h.clock.Now()))
		if _, err := h.c.processOne(t.Context(), t.Context()); err == nil {
			t.Fatal("expected release error")
		}
		if len(h.cache.List(usage.BackfillDeadKey)) != 1 {
			t.Fatalf("dead = %v", h.cache.List(usage.BackfillDeadKey))
		}
		_ = env.DrainTelemetry(context.Background())
		assertDeadAdded(t, sink, 1)
	})
}
