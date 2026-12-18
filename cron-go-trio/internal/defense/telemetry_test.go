package defense

import (
	"context"
	"testing"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/workertest"
	"github.com/redis/go-redis/v9"
)

func TestSummaryDeliveryTelemetryClaimSuccessAndRetry(t *testing.T) {
	now := time.UnixMilli(200000).UTC()
	sink := &workertest.TelemetrySink{}
	env := core.NewEnv(nil)
	env.Vars = core.MapVars{"DRAGONFLY_HOST": "offline"}
	env.Clock = fixedClock{at: now}
	env.NewTelemetryClient = func(*redis.Options) core.TelemetryClient { return sink }
	env.StartTelemetry()
	env.BindWorker("follow-defense", core.WorkerQueue{})
	defer env.DrainTelemetry(context.Background())

	d := summaryDelivery{
		env:         env,
		now:         func() int64 { return now.UnixMilli() },
		preferences: func(context.Context, string) (preference, error) { return preference{true, "en"}, nil },
		ack:         func(context.Context, string, string, M, bool) error { return nil },
	}

	// 1. Unclaimed summary: no item_ms.
	d.claim = func(context.Context, string, string) (M, error) { return nil, nil }
	if claimed, _, _, err := d.deliverClaimed(t.Context(), "c"); err != nil || claimed {
		t.Fatalf("unclaimed = %v %v", claimed, err)
	}

	// 2. Claimed summary with notBefore 4s ago succeeds: wait_ms >= 4000, item_ms ok.
	d.claim = func(context.Context, string, string) (M, error) {
		return M{"count": int64(3), "id": "w1", "notBefore": now.Add(-4 * time.Second).UnixMilli()}, nil
	}
	d.send = func(context.Context, string, string) bool { return true }
	if claimed, sent, failed, err := d.deliverClaimed(t.Context(), "c"); err != nil || !claimed || !sent || failed {
		t.Fatalf("success = %v %v %v %v", claimed, sent, failed, err)
	}

	// 3. Failed send requeues: item_ms error, retries=1.
	d.send = func(context.Context, string, string) bool { return false }
	if claimed, sent, failed, err := d.deliverClaimed(t.Context(), "c"); err != nil || !claimed || sent || !failed {
		t.Fatalf("retry = %v %v %v %v", claimed, sent, failed, err)
	}

	_ = env.DrainTelemetry(context.Background())

	if r, ok := sink.Find("follow-defense.item_ms", "ok"); !ok || r.Count != 1 {
		t.Fatalf("item_ms ok = %+v %v", r, ok)
	}
	if r, ok := sink.Find("follow-defense.item_ms", "error"); !ok || r.Count != 1 {
		t.Fatalf("item_ms error = %+v %v", r, ok)
	}
	if r, ok := sink.Find("follow-defense.wait_ms", "ok"); !ok || r.Count != 2 || r.Sum < 8000 {
		t.Fatalf("wait_ms = %+v %v", r, ok)
	}
	if r, ok := sink.Find("follow-defense.retries", "ok"); !ok || r.Count != 1 {
		t.Fatalf("retries = %+v %v", r, ok)
	}
}
