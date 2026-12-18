package duels

import (
	"context"
	"testing"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/workertest"
	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
)

type fixedClock struct {
	core.RealClock
	now time.Time
}

func (c fixedClock) Now() time.Time { return c.now }

type passStore struct {
	*fakeStore
	dueRows     []channel
	claimed     *channel
	restoreRows []restore
}

func (p *passStore) due(context.Context, float64) ([]channel, error)          { return p.dueRows, nil }
func (p *passStore) claim(context.Context, string, float64) (*channel, error) { return p.claimed, nil }
func (p *passStore) restores(context.Context, float64) ([]restore, error)     { return p.restoreRows, nil }

func TestDuelTelemetryIdleSettleAndRestoreRetry(t *testing.T) {
	now := time.UnixMilli(10000).UTC()
	sink := &workertest.TelemetrySink{}
	env := core.NewEnv(nil)
	env.Vars = core.MapVars{"DRAGONFLY_HOST": "offline"}
	env.Clock = fixedClock{now: now}
	env.NewTelemetryClient = func(*redis.Options) core.TelemetryClient { return sink }
	env.StartTelemetry()
	env.BindWorker("duel", core.WorkerQueue{})
	defer env.DrainTelemetry(context.Background())

	s, m, p, b := setup()
	ps := &passStore{fakeStore: m}
	s.env = env
	s.store = ps
	s.now = func() float64 { return float64(now.UnixMilli()) }

	// 1. Idle pass: idle_ms, no item_ms.
	if err := s.Pass(t.Context(), t.Context()); err != nil {
		t.Fatal(err)
	}

	// 2. Claimed battle settlement with DueAt 1500ms ago: pass_ms ok, items=1, item_ms ok, wait_ms >= 1500.
	dueAt := float64(now.Add(-1500 * time.Millisecond).UnixMilli())
	b.EndsAt = dueAt
	b.TimeoutEnabled = false
	m.receipts = bson.M{"run.announcementAttempted": false, "run.timeoutAttempted": false, "run.phraseIndex": 0}
	ps.dueRows = []channel{{ID: "ch1"}}
	ps.claimed = &channel{ID: "ch1", DueAt: &dueAt, Lease: 31000, Run: b}
	if err := s.Pass(t.Context(), t.Context()); err != nil {
		t.Fatal(err)
	}

	// 3. Moderator restore failure triggers retry: item_ms error, retries=1, pass_ms error.
	ps.dueRows = nil
	ps.claimed = nil
	m.hasLock = true
	p.mod = false
	p.fail = "add"
	ps.restoreRows = []restore{{ID: "r1", Channel: "ch1", User: "u1", DueAt: dueAt}}
	if err := s.Pass(t.Context(), t.Context()); err != nil {
		t.Fatal(err)
	}

	_ = env.DrainTelemetry(context.Background())

	if r, ok := sink.Find("duel.idle_ms", "ok"); !ok || r.Count != 1 {
		t.Fatalf("idle_ms = %+v %v", r, ok)
	}
	if r, ok := sink.Find("duel.pass_ms", "ok"); !ok || r.Count != 1 {
		t.Fatalf("pass_ms ok = %+v %v", r, ok)
	}
	if r, ok := sink.Find("duel.items", "ok"); !ok || r.Count != 1 || r.Sum != 1 {
		t.Fatalf("items = %+v %v", r, ok)
	}
	if r, ok := sink.Find("duel.pass_ms", "error"); !ok || r.Count != 1 {
		t.Fatalf("pass_ms error = %+v %v", r, ok)
	}
	if r, ok := sink.Find("duel.item_ms", "ok"); !ok || r.Count != 1 {
		t.Fatalf("item_ms ok = %+v %v", r, ok)
	}
	if r, ok := sink.Find("duel.item_ms", "error"); !ok || r.Count != 1 {
		t.Fatalf("item_ms error = %+v %v", r, ok)
	}
	if r, ok := sink.Find("duel.wait_ms", "ok"); !ok || r.Count != 2 || r.Sum < 3000 {
		t.Fatalf("wait_ms = %+v %v", r, ok)
	}
	if r, ok := sink.Find("duel.retries", "ok"); !ok || r.Count != 1 {
		t.Fatalf("retries = %+v %v", r, ok)
	}
}
