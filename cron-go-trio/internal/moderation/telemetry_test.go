package moderation

import (
	"context"
	"testing"

	"dimacron/internal/core"
	"dimacron/internal/workertest"
	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestModerationChargeRetryTelemetry(t *testing.T) {
	sink := &workertest.TelemetrySink{}
	env := core.NewEnv(nil)
	env.Vars = core.MapVars{"DRAGONFLY_HOST": "offline"}
	env.NewTelemetryClient = func(*redis.Options) core.TelemetryClient { return sink }
	env.StartTelemetry()
	env.BindWorker("semantic-moderation", core.WorkerQueue{})
	defer env.DrainTelemetry(context.Background())

	l := &testLedger{fail: true}
	c := &Client{env: env, billing: l}
	rows := []bson.D{{
		{Key: "_id", Value: "d1"},
		{Key: "channelID", Value: "ch1"},
		{Key: "charge", Value: bson.D{{Key: "credits", Value: float64(10)}, {Key: "billableCostUSD", Value: 0.0001}, {Key: "customerID", Value: "cus_1"}, {Key: "externalID", Value: "moderation:d1"}}},
	}}

	recorded, failed, err := c.recordCounts(t.Context(), rows, func(string) error { return nil })
	if err != nil || recorded != 0 || failed != 1 {
		t.Fatalf("failed recordCounts = %d %d %v", recorded, failed, err)
	}

	l.fail = false
	recorded, failed, err = c.recordCounts(t.Context(), rows, func(string) error { return nil })
	if err != nil || recorded != 1 || failed != 0 {
		t.Fatalf("ok recordCounts = %d %d %v", recorded, failed, err)
	}

	_ = env.DrainTelemetry(context.Background())

	if r, ok := sink.Find("semantic-moderation.retries", "ok"); !ok || r.Count != 1 {
		t.Fatalf("retries = %+v %v", r, ok)
	}
	if !isProviderFailure("unavailable") || !isProviderFailure("rate_limited") || isProviderFailure("completed") || isProviderFailure("plan_required") {
		t.Fatal("unexpected provider failure classification")
	}
}
