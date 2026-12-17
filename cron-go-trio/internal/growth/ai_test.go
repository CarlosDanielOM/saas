package growth

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"dimacron/internal/core"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

func TestAIAttribution(t *testing.T) {
	var tally AITally
	tally.Add(M{"total_tokens": 120, "cost_details": M{
		"upstream_inference_prompt_cost": 0.0001, "upstream_inference_completions_cost": 0.00031,
	}}, true)
	tally.Add(M{"total_tokens": 30, "cost_details": M{"upstream_inference_prompt_cost": 1.0}}, false)
	if tally != (AITally{Calls: 2, Tokens: 150, Credits: 41}) {
		t.Fatal(tally)
	}

	c := &Client{key: testKey}
	const channel, owner, stream, id = "channel-55", "owner-22", "streamID-11", "trace-🌕"
	user := M{"_id": owner, "plan_tier": "premium", "accounts": bson.A{M{"type": "twitch", "id": channel, "chat_enabled": true}}}
	events := append([]M{aiMetric(id, "requests", 1)}, aiAnswer(id, epoch, tally.Tokens, tally.Credits)...)
	want := []struct {
		kind, receipt string
		value         any
	}{
		{"module_metric", "ai/requests/" + id, int64(1)},
		{"module_used", "ai/" + id, nil},
		{"module_metric", "ai/tokens/" + id, int64(150)},
		{"module_metric", "ai/credits/" + id, int64(41)},
	}
	if len(events) != len(want) {
		t.Fatal(events)
	}
	for i, m := range events {
		if i > 0 && m["occurredAt"] != epoch {
			t.Fatal("answer timestamps diverged")
		}
		e, _, err := c.event("twitch", channel, stream, m, epoch, user)
		expected := mac(testKey, "event", want[i].kind, "twitch", channel, "", want[i].receipt)[:32]
		if err != nil || e["event_id"] != expected || e["scope"] != "authorized" || e["value"] != want[i].value ||
			e["stream_ref"] != mac(testKey, "stream", "twitch", channel, stream) ||
			(e["plan_at_use"] == "premium") != (want[i].kind == "module_used") {
			t.Fatalf("bad attribution for %d: %v %v", i, e, err)
		}
		body, err := serialize(e)
		if err != nil {
			t.Fatal(err)
		}
		for _, raw := range []string{channel, owner, stream, id} {
			if strings.Contains(body, raw) {
				t.Fatal("raw identifier in AI event")
			}
		}
	}
}

func TestAIAnswerMetricBounds(t *testing.T) {
	for _, value := range []int64{-1, 0, 1_000_000_001} {
		if events := aiAnswer("trace", epoch, value, value); len(events) != 1 || events[0]["type"] != "module_used" {
			t.Fatal(events)
		}
	}
	if events := aiAnswer("trace", epoch, 1_000_000_000, 1); len(events) != 3 {
		t.Fatal(events)
	}
}

type offlineAIMongo struct{ calls atomic.Int32 }

func (m *offlineAIMongo) Database(context.Context, string) (*mongo.Database, error) {
	m.calls.Add(1)
	return nil, errors.New("offline")
}

func TestAIProducerLifecycle(t *testing.T) {
	db := &offlineAIMongo{}
	vars := core.MapVars{"CRON_SUPERVISOR": "true", "GROWTH_HMAC_KEY": testKey}
	dry := New(&core.Env{Args: []string{"--dry-run"}, Vars: vars, Mongo: db})
	dry.RecordAIRequested("55", "trace")
	dry.RecordAIAnswered("55", "trace", 120, 41)
	if err := dry.Close(t.Context()); err != nil || db.calls.Load() != 0 {
		t.Fatal("dry run accessed services", err)
	}

	env := &core.Env{Vars: vars, Clock: fixedClock{}, Log: quiet{}, Mongo: db}
	c := New(env)
	c.RecordAIRequested("55", "bad\nreceipt")
	c.RecordAIAnswered("55", "", 120, 41)
	if c != New(env) || db.calls.Load() != 0 {
		t.Fatal("registration or invalid receipt accessed services")
	}
	c.RecordAIRequested("55", "failed")
	c.RecordAIRequested("55", "answered")
	c.RecordAIAnswered("55", "answered", 120, 41)
	if err := c.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if c.active != 0 || c.health.dropped != 5 {
		t.Fatal("did not drain two requests, one answer and two metrics", c.active, c.health.dropped)
	}
	c.RecordAIRequested("55", "late")
	c.RecordAIAnswered("55", "late", 120, 41)
	if c.active != 0 || c.health.dropped != 5 {
		t.Fatal("accepted late submission")
	}
}
