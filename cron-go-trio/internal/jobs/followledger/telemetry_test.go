package followledger

import (
	"context"
	"testing"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/ledger"
	"dimacron/internal/workertest"
	"github.com/redis/go-redis/v9"
)

type fixedLedgerClock struct {
	clock
	now time.Time
}

func (c *fixedLedgerClock) Now() time.Time { return c.now }

func TestFollowLedgerTelemetryDailyAndQueued(t *testing.T) {
	now := time.Date(2026, 12, 17, 0, 5, 0, 0, time.UTC)
	sink := &workertest.TelemetrySink{}

	r, f := newRunner()
	env := core.NewEnv(nil)
	env.Vars = core.MapVars{"DRAGONFLY_HOST": "offline"}
	env.Clock = &fixedLedgerClock{now: now}
	env.NewTelemetryClient = func(*redis.Options) core.TelemetryClient { return sink }
	env.StartTelemetry()
	env.BindWorker("follow-ledger", core.WorkerQueue{})
	defer env.DrainTelemetry(context.Background())
	r.env = env

	// 1. Daily sweep with 1 channel succeeding.
	r.channels = func(context.Context) ([]string, error) { return []string{"10"}, nil }
	r.syncChannel = func(context.Context, string) ledger.Result {
		return ledger.Result{Stats: ledger.Stats{TotalFromAPI: 5}}
	}
	if err := r.daily(t.Context()); err != nil {
		t.Fatal(err)
	}

	// 2. Queued job with busy channel lock: requeues with retries=1, no item_ms.
	key := channelPrefix + ":42"
	f.owners[key] = "other"
	requestedAt := now.Add(-5 * time.Second).Format(time.RFC3339Nano)
	raw := `{"job":"follow-ledger-sync","id":"j1","channelID":"42","requestedAt":"` + requestedAt + `","dedupeKey":"k1"}`
	if err := r.handle(t.Context(), raw); err != nil {
		t.Fatal(err)
	}

	// 3. Queued job after lock freed: claimed and synced, records wait_ms (~5000ms) and item_ms ok.
	delete(f.owners, key)
	if err := r.handle(t.Context(), raw); err != nil {
		t.Fatal(err)
	}

	_ = env.DrainTelemetry(context.Background())

	if row, ok := sink.Find("follow-ledger.pass_ms", "ok"); !ok || row.Count != 1 {
		t.Fatalf("pass_ms ok = %+v %v", row, ok)
	}
	if row, ok := sink.Find("follow-ledger.items", "ok"); !ok || row.Count != 1 || row.Sum != 1 {
		t.Fatalf("items = %+v %v", row, ok)
	}
	if row, ok := sink.Find("follow-ledger.item_ms", "ok"); !ok || row.Count != 2 {
		t.Fatalf("item_ms ok = %+v %v", row, ok)
	}
	if row, ok := sink.Find("follow-ledger.wait_ms", "ok"); !ok || row.Count != 1 || row.Sum < 5000 {
		t.Fatalf("wait_ms = %+v %v", row, ok)
	}
	if row, ok := sink.Find("follow-ledger.retries", "ok"); !ok || row.Count != 1 {
		t.Fatalf("retries = %+v %v", row, ok)
	}
}
