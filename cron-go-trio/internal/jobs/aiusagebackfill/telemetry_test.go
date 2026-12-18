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
