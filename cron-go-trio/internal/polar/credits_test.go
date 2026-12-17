package polar

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"dimacron/internal/billing"
	"dimacron/internal/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func jsonKeys(t *testing.T, raw string) []string {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(raw))
	var keys []string
	depth := 0
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch v := tok.(type) {
		case json.Delim:
			if v == '{' {
				depth++
			} else if v == '}' {
				depth--
			}
		case string:
			if depth == 1 && dec.More() {
				keys = append(keys, v)
				_, _ = dec.Token()
			}
		}
	}
	return keys
}

func creditsEvent(key, occurred string, meters, subs bson.A) domain.Event {
	payload := bson.M{"customerId": "cus", "meters": meters}
	if subs != nil {
		payload["activeSubscriptions"], payload["grantedBenefits"] = subs, bson.A{}
	}
	e := event(key, stateChanged, payload)
	e.OccurredAt = at(occurred)
	return e
}

func TestCreditsProjectSnapshotInSourceOrder(t *testing.T) {
	o := owner(t)
	planAt := at("2026-05-01T00:00:00Z")
	o.PlanEventAt, o.PlanEventKey = &planAt, "plan-key"
	h := newHarness(t, o)
	meters := bson.A{bson.M{"meter_id": billing.MeterID, "credited_units": int32(1000), "consumed_units": int64(200), "balance": 800.0}}
	e := creditsEvent("c1", "2026-05-31T12:00:00.250Z", meters, bson.A{})
	if err := h.deps.Credits(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	stored := h.users.users[o.ID].CreditSnapshot
	if stored == nil || stored.EventKey != "c1" || toMap(stored.Meters[0])["includesPlanCredits"] != false {
		t.Fatalf("snapshot = %+v", stored)
	}
	raw := h.cache.kv["twitch:111:ai:credits"]
	want := []string{"version", "used", "hasCreditPack", "limit", "balance", "meterId", "updatedAt", "available", "status", "__polar_plan_version"}
	if got := jsonKeys(t, raw); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("key order %v in %s", got, raw)
	}
	if !strings.Contains(raw, `"updatedAt":"2026-05-31T12:00:00.250Z"`) || !strings.Contains(raw, `"__polar_plan_version":"1777593600000:plan-key"`) {
		t.Fatalf("credits json = %s", raw)
	}
	if h.cache.kv["twitch:111:ai:credits:polar-version"] != "1780228800250:c1" || h.cache.ttl["twitch:111:ai:credits"] != "300" {
		t.Fatalf("version/ttl = %v %v", h.cache.kv, h.cache.ttl)
	}
	if _, ok := h.cache.kv["twitch:222:ai:exhaust"]; ok {
		t.Fatal("available balance must clear exhaustion")
	}
	// A stale delivery persists nothing older and re-projects the newer snapshot.
	old := creditsEvent("c0", "2026-05-30T00:00:00Z", bson.A{bson.M{"meter_id": billing.MeterID, "consumed_units": int32(999999)}}, nil)
	if err := h.deps.Credits(context.Background(), old); err != nil {
		t.Fatal(err)
	}
	if h.users.users[o.ID].CreditSnapshot.EventKey != "c1" || h.cache.kv["twitch:111:ai:credits:polar-version"] != "1780228800250:c1" {
		t.Fatal("older snapshot replaced a newer one")
	}
}

func TestCreditsGuardsAndLegacyMeter(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, owner(t))
	if err := h.deps.Credits(ctx, event("x", stateChanged, bson.M{"customerId": "cus"})); err == nil || err.Error() != "Polar credit snapshot is missing meters" {
		t.Fatalf("missing meters err = %v", err)
	}
	// Free plan, credited units and no plan evidence: keep the live read.
	o := owner(t)
	o.CreditSnapshot = &CreditSnapshot{OccurredAt: at("2026-06-01T00:00:00Z"), EventKey: "n", Meters: bson.A{bson.D{{Key: "meter_id", Value: billing.MeterID}, {Key: "credited_units", Value: int32(500)}}}}
	h = newHarness(t, o)
	if err := h.deps.Credits(ctx, creditsEvent("c", "2026-05-01T00:00:00Z", bson.A{}, nil)); err != nil || h.cache.evals != 0 {
		t.Fatalf("pre-upgrade snapshot projected: %v", err)
	}
	// Legacy usage meter only: exhaustion flags without a credits snapshot.
	h = newHarness(t, owner(t))
	legacy := bson.A{bson.M{"meter_id": LegacyUsageMeterID, "balance": int32(0)}}
	if err := h.deps.Credits(ctx, creditsEvent("l", "2026-05-01T00:00:00Z", legacy, nil)); err != nil {
		t.Fatal(err)
	}
	if h.cache.kv["twitch:111:ai:exhaust"] != "true" || h.cache.kv["111:ai:exhaust"] != "true" {
		t.Fatalf("legacy exhaustion = %v", h.cache.kv)
	}
	if _, ok := h.cache.kv["twitch:111:ai:credits"]; ok {
		t.Fatal("no credits snapshot without the credits meter")
	}
	// A newer plan fence rejects the projection.
	h = newHarness(t, owner(t))
	h.cache.kv[billing.PlanCacheFenceKey("111")] = "9999999999999:z"
	meters := bson.A{bson.M{"meter_id": billing.MeterID, "balance": 5.0}}
	if err := h.deps.Credits(ctx, creditsEvent("f", "2026-05-01T00:00:00Z", meters, nil)); err != nil {
		t.Fatal(err)
	}
	if _, ok := h.cache.kv["twitch:111:ai:credits"]; ok {
		t.Fatal("fenced channel was refilled")
	}
	if h.cache.kv["twitch:222:ai:credits"] == "" {
		t.Fatal("unfenced channel not projected")
	}
}
