package roles

import (
	"context"
	"testing"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/twitch"
	"dimacron/internal/workertest"
	"github.com/redis/go-redis/v9"
)

func TestTemporaryRolesTelemetryIdleRetryAndSuccess(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 1, 0, 0, time.UTC)
	due := now.Add(-10 * time.Second)
	sink := &workertest.TelemetrySink{}

	env := core.NewEnv(nil)
	env.Vars = core.MapVars{"DRAGONFLY_HOST": "offline"}
	env.Clock = clock{at: now}
	env.NewTelemetryClient = func(*redis.Options) core.TelemetryClient { return sink }
	env.StartTelemetry()
	env.BindWorker("temporary-roles", core.WorkerQueue{})
	defer env.DrainTelemetry(context.Background())

	// 1. Idle tick: only unexpired VIP -> idle_ms, no item_ms.
	idleGrants := grants{
		vip: {{"_id": 1, "userID": "1", "channelID": "7", "expireTimestamp": now.Add(time.Hour)}},
	}
	service := &api{}
	pending := &notices{status: `[]`}
	c := Client{env: env, db: idleGrants, twitch: service, pending: pending, maxAge: time.Minute,
		send: func(context.Context, string, string) error { return nil }}
	if err := c.Tick(t.Context(), 10, "interval"); err != nil {
		t.Fatal(err)
	}

	// 2. Partial failure tick: 1 VIP retryable 429 + 1 moderator success -> retries=1, item_ms ok & error, pass_ms error.
	mixedGrants := grants{
		vip:       {{"_id": 2, "userID": "5", "channelID": "7", "username": "u5", "expireTimestamp": due}},
		moderator: {{"_id": 3, "userID": "6", "channelID": "7", "username": "u6", "expireTimestamp": due}},
	}
	service.vipResult = twitch.RoleResult{Error: true, Status: 429, Message: "try later"}
	service.modResult = twitch.RoleResult{}
	c.db = mixedGrants
	if err := c.Tick(t.Context(), 10, "interval"); err != nil {
		t.Fatal(err)
	}

	// 3. Retry succeeds -> pass_ms ok, items=1.
	service.vipResult = twitch.RoleResult{}
	if err := c.Tick(t.Context(), 10, "interval"); err != nil {
		t.Fatal(err)
	}

	_ = env.DrainTelemetry(context.Background())

	if r, ok := sink.Find("temporary-roles.idle_ms", "ok"); !ok || r.Count != 1 {
		t.Fatalf("idle_ms = %+v %v", r, ok)
	}
	if r, ok := sink.Find("temporary-roles.pass_ms", "error"); !ok || r.Count != 1 {
		t.Fatalf("pass_ms error = %+v %v", r, ok)
	}
	if r, ok := sink.Find("temporary-roles.pass_ms", "ok"); !ok || r.Count != 1 {
		t.Fatalf("pass_ms ok = %+v %v", r, ok)
	}
	if r, ok := sink.Find("temporary-roles.items", "ok"); !ok || r.Count != 1 || r.Sum != 1 {
		t.Fatalf("items = %+v %v", r, ok)
	}
	if r, ok := sink.Find("temporary-roles.item_ms", "ok"); !ok || r.Count != 2 {
		t.Fatalf("item_ms ok = %+v %v", r, ok)
	}
	if r, ok := sink.Find("temporary-roles.item_ms", "error"); !ok || r.Count != 1 {
		t.Fatalf("item_ms error = %+v %v", r, ok)
	}
	if r, ok := sink.Find("temporary-roles.wait_ms", "ok"); !ok || r.Count != 3 || r.Sum < 30000 {
		t.Fatalf("wait_ms = %+v %v", r, ok)
	}
	if r, ok := sink.Find("temporary-roles.retries", "ok"); !ok || r.Count != 1 {
		t.Fatalf("retries = %+v %v", r, ok)
	}
}
