package gifts

import (
	"fmt"
	"testing"
	"time"

	"dimacron/internal/billing"
	"dimacron/internal/domain"
	"dimacron/internal/wire"
)

func TestBuildAiCreditsDataFromMeterAddsGiftPackToFreeAllowance(t *testing.T) {
	meter := map[string]any{
		"meter_id":       AICreditsMeterID,
		"credited_units": float64(40000),
		"consumed_units": float64(0),
		"balance":        float64(40000),
	}
	data := BuildAiCreditsDataFromMeter(meter, "free", false, "2026-12-17T12:00:00.000Z")
	if data.Version != 3 || data.Used != 0 || data.Limit != 65000 || data.Balance != 65000 ||
		!data.HasCreditPack || !data.Available || data.Status != "available" ||
		data.MeterID != AICreditsMeterID || data.UpdatedAt != "2026-12-17T12:00:00.000Z" {
		t.Fatalf("free pack data = %+v", data)
	}
	paidMeter := map[string]any{"credited_units": float64(40000), "consumed_units": float64(0), "balance": float64(40000)}
	premium := BuildAiCreditsDataFromMeter(paidMeter, "premium", true, "now")
	if premium.Limit != 200000 || premium.Balance != 200000 || premium.HasCreditPack {
		t.Fatalf("premium plan data = %+v", premium)
	}
	// Debt is preserved: a negative balance never rounds up to free credit.
	debt := BuildAiCreditsDataFromMeter(map[string]any{"credited_units": float64(40000), "balance": float64(-5)}, "free", false, "now")
	if debt.Used != 40005 || debt.Limit != 65000 || debt.Balance != 24995 || debt.Status != "available" {
		t.Fatalf("debt data = %+v", debt)
	}
	exhausted := BuildAiCreditsDataFromMeter(map[string]any{"credited_units": float64(0), "consumed_units": float64(30000)}, "free", false, "now")
	if exhausted.Used != 30000 || exhausted.Status != "exhausted" {
		t.Fatalf("exhausted data = %+v", exhausted)
	}
}

func TestIncludesPolarPlanCreditsAndCacheVersion(t *testing.T) {
	if !billing.IncludesPolarPlanCredits(nil) {
		t.Fatal("missing subscriptions should include plan credits")
	}
	if billing.IncludesPolarPlanCredits([]any{}) {
		t.Fatal("empty subscriptions should not include plan credits")
	}
	if !billing.IncludesPolarPlanCredits([]any{map[string]any{"product_id": billing.ProductPremiumID}}) ||
		!billing.IncludesPolarPlanCredits([]any{map[string]any{"productId": billing.ProductProID}}) {
		t.Fatal("paid subscription should include plan credits")
	}
	at := time.Date(2026, 12, 17, 12, 0, 0, 123000000, time.UTC)
	want := fmt.Sprintf("%013d:event-😀", at.UnixMilli())
	if got := domain.PolarPlanCacheVersion(&at, "event-😀"); got != want {
		t.Fatalf("planCacheVersion = %q, want %q", got, want)
	}
	if got := domain.PolarPlanCacheVersion(nil, "x"); got != "" {
		t.Fatalf("empty version = %q", got)
	}
}

func TestParseCachedCreditsPreservesPlanVersionAndStatus(t *testing.T) {
	raw := `{"version":3,"used":1,"hasCreditPack":true,"limit":65000,"balance":64999,"meterId":"` + AICreditsMeterID + `","updatedAt":"2026-12-17T12:00:00.000Z","available":true,"status":"available","__polar_plan_version":"0000000000001:key-ñ"}`
	data, version, ok := parseCachedCredits(raw)
	if !ok || version != "0000000000001:key-ñ" || !data.HasCreditPack || data.Balance != 64999 || data.Used != 1 || data.Status != "available" {
		t.Fatalf("parsed = %+v version=%q ok=%v", data, version, ok)
	}
	if _, _, ok := parseCachedCredits(`{"version":2,"used":0,"limit":1}`); ok {
		t.Fatal("old cache schema should be ignored")
	}
	if _, _, ok := parseCachedCredits(`{"version":3,"used":"x","limit":1}`); ok {
		t.Fatal("non-number used should be ignored")
	}
	if got := wire.FormatISO(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)); got != "2026-12-17T12:00:00.000Z" {
		t.Fatalf("FormatISO = %q", got)
	}
}
