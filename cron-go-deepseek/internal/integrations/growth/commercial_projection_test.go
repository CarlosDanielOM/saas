package growth

import (
	"math"
	"strings"
	"testing"
	"time"
)

const (
	commercialTestOwner    = "64b7f0c2a1b2c3d4e5f60718"
	commercialTestCustomer = "3f0e2c1a-0000-4000-8000-000000000001"
	commercialTestSub      = "sub_premium_1"
)

var (
	commercialTestOccurred = time.Date(2026, 12, 13, 12, 30, 0, 0, time.UTC)
	commercialTestCutoff   = time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
)

func commercialTestPolar(eventType string, payload map[string]any, overrides ...func(*commercialPolarJournalRow)) commercialPolarJournalRow {
	row := commercialPolarJournalRow{
		ID: "675c2a000000000000000001", Type: eventType, EventKey: "polar-webhook:" + eventType + ":wh_1",
		OccurredAt: commercialTestOccurred, OwnerUserID: commercialTestOwner,
		Subject: map[string]any{"provider": "polar", "kind": "customer", "id": commercialTestCustomer},
		Payload: payload,
	}
	for _, over := range overrides {
		if over != nil {
			over(&row)
		}
	}
	return row
}

func commercialTestPaid(over map[string]any) map[string]any {
	payload := map[string]any{
		"customerId": commercialTestCustomer, "orderId": "ord_1", "status": "paid", "paid": true,
		"productId": commercialProductIDs.Premium, "subscriptionId": commercialTestSub,
		"cadence": "monthly", "periodEnd": "2027-01-13T12:30:00.000Z", "totalAmount": int64(900), "currency": "usd",
	}
	for k, v := range over {
		if v == nil {
			delete(payload, k)
		} else {
			payload[k] = v
		}
	}
	return payload
}

func commercialTestUpdated(over map[string]any) map[string]any {
	payload := map[string]any{
		"customerId": commercialTestCustomer, "subscriptionId": commercialTestSub,
		"productId": commercialProductIDs.Pro, "status": "active", "cadence": "yearly",
		"periodEnd": "2027-12-13T12:30:00.000Z", "amount": int64(9000), "currency": "usd",
	}
	for k, v := range over {
		if v == nil {
			delete(payload, k)
		} else {
			payload[k] = v
		}
	}
	return payload
}

func commercialTestReceipt(over map[string]any) commercialUsageReceiptRow {
	row := commercialUsageReceiptRow{
		ID: "675c2a000000000000000002", ChannelID: "533538623", CustomerID: commercialTestCustomer,
		EntryID: "aiu_1", OccurredAt: commercialTestOccurred, EntryKind: "usage", Category: "ai_chat",
		Operation: "message", Source: "chat", Provider: "openrouter", Model: "openai/gpt",
		Credits: 1234, CostUSD: 0.00041,
	}
	for k, v := range over {
		switch k {
		case "ChannelID":
			row.ChannelID = v.(string)
		case "CustomerID":
			row.CustomerID = v.(string)
		case "EntryID":
			row.EntryID = v.(string)
		case "OccurredAt":
			row.OccurredAt = v
		case "EntryKind":
			row.EntryKind = v.(string)
		case "Category":
			row.Category = v.(string)
		case "Operation":
			row.Operation, _ = v.(string)
		case "Source":
			row.Source, _ = v.(string)
		case "AdjustmentType":
			row.AdjustmentType, _ = v.(string)
		case "Model":
			row.Model, _ = v.(string)
		case "Credits":
			row.Credits = v
		case "CostUSD":
			row.CostUSD = v
		}
	}
	return row
}

func TestCommercialClassifyProducts(t *testing.T) {
	if p := commercialClassifyProduct(commercialProductIDs.Premium); p == nil || p.Kind != "plan" || p.Plan != "premium" {
		t.Fatal("premium product")
	}
	if p := commercialClassifyProduct(commercialProductIDs.Free); p == nil || p.Kind != "free_plan" {
		t.Fatal("free product")
	}
	for _, id := range commercialCreditPackIDs {
		if p := commercialClassifyProduct(id); p == nil || p.Kind != "pack" {
			t.Fatalf("pack %s", id)
		}
	}
	for _, id := range commercialGiftPackProductIDs {
		if p := commercialClassifyProduct(id); p == nil || p.Kind != "gift_purchase" {
			t.Fatalf("gift %s", id)
		}
	}
	for _, id := range commercialGiftPackFulfillmentIDs {
		if p := commercialClassifyProduct(id); p == nil || p.Kind != "gift_fulfillment" {
			t.Fatalf("fulfillment %s", id)
		}
	}
	if commercialClassifyProduct("unknown") != nil || commercialClassifyProduct(nil) != nil {
		t.Fatal("unknown product must be nil")
	}
}

func TestCommercialProjectPolarPaidOrders(t *testing.T) {
	p := commercialProjectPolarRow(commercialTestPolar("billing.order.paid", commercialTestPaid(nil)), commercialTestCutoff)
	if p.Skip != "" || p.Draft == nil || p.Draft.Type != "subscription_paid" || p.Draft.Plan != "premium" ||
		p.Draft.SubscriptionID != commercialTestSub || p.Draft.Cadence != "monthly" ||
		p.Draft.AmountCents == nil || *p.Draft.AmountCents != 900 ||
		p.Draft.PeriodEnd != "2027-01-13T12:30:00.000Z" {
		t.Fatalf("unexpected paid projection: %+v / %+v", p, p.Draft)
	}
	if p.Owner.Kind != "customer" || p.Owner.CustomerID != commercialTestCustomer || p.Owner.OwnerUserID != commercialTestOwner {
		t.Fatalf("owner: %+v", p.Owner)
	}
	if len(p.Receipt) != 2 || p.Receipt[0] != "order" || p.Receipt[1] != "ord_1" {
		t.Fatalf("receipt: %v", p.Receipt)
	}
	// Trial / 100% discount, unpriced, invalid negative.
	if got := commercialProjectPolarRow(commercialTestPolar("billing.order.paid", commercialTestPaid(map[string]any{"totalAmount": int64(0)})), commercialTestCutoff); got.Skip != commercialSkipZeroAmount {
		t.Fatalf("zero order skip = %s", got.Skip)
	}
	if got := commercialProjectPolarRow(commercialTestPolar("billing.order.paid", commercialTestPaid(map[string]any{"totalAmount": nil})), commercialTestCutoff); got.Skip != commercialSkipUnpriced {
		t.Fatalf("missing total skip = %s", got.Skip)
	}
	if got := commercialProjectPolarRow(commercialTestPolar("billing.order.paid", commercialTestPaid(map[string]any{"totalAmount": int64(-5)})), commercialTestCutoff); got.Skip != commercialSkipInvalid {
		t.Fatalf("negative total skip = %s", got.Skip)
	}
	for _, currency := range []any{"eur", nil} {
		got := commercialProjectPolarRow(commercialTestPolar("billing.order.paid", commercialTestPaid(map[string]any{"currency": currency})), commercialTestCutoff)
		if got.Skip != "" || got.Draft == nil || got.Draft.Type != "subscription_paid" || got.Draft.AmountCents != nil {
			t.Fatalf("non-USD currency %v: %+v", currency, got)
		}
	}
	if got := commercialProjectPolarRow(commercialTestPolar("billing.order.paid", commercialTestPaid(map[string]any{"subscriptionId": nil})), commercialTestCutoff); got.Skip != commercialSkipInvalid {
		t.Fatalf("missing subscription skip = %s", got.Skip)
	}
	if got := commercialProjectPolarRow(commercialTestPolar("billing.order.paid", commercialTestPaid(map[string]any{"productId": commercialProductIDs.Free})), commercialTestCutoff); got.Skip != commercialSkipIgnored {
		t.Fatalf("free plan skip = %s", got.Skip)
	}
	if got := commercialProjectPolarRow(commercialTestPolar("billing.order.paid", commercialTestPaid(map[string]any{"customerId": "someone-else"})), commercialTestCutoff); got.Skip != commercialSkipInvalid {
		t.Fatalf("customer mismatch skip = %s", got.Skip)
	}
	later := commercialTestOccurred.Add(time.Hour)
	if got := commercialProjectPolarRow(commercialTestPolar("billing.order.paid", commercialTestPaid(nil)), later); got.Skip != commercialSkipPreCutoff {
		t.Fatalf("pre-cutoff skip = %s", got.Skip)
	}
}

func TestCommercialProjectPolarPacksAndLifecycle(t *testing.T) {
	pack := commercialProjectPolarRow(commercialTestPolar("billing.order.paid", commercialTestPaid(map[string]any{
		"productId": commercialCreditPackIDs[0], "subscriptionId": nil, "cadence": nil, "totalAmount": int64(500),
	})), commercialTestCutoff)
	if pack.Skip != "" || pack.Draft == nil || pack.Draft.Type != "pack_paid" || pack.Draft.AmountCents == nil || *pack.Draft.AmountCents != 500 {
		t.Fatalf("pack projection: %+v %+v", pack, pack.Draft)
	}
	if pack.Receipt[0] != "order" {
		t.Fatalf("pack receipt: %v", pack.Receipt)
	}
	gift := commercialProjectPolarRow(commercialTestPolar("billing.order.paid", commercialTestPaid(map[string]any{
		"productId": commercialGiftPackProductIDs[0], "subscriptionId": nil, "cadence": nil, "totalAmount": int64(400),
	})), commercialTestCutoff)
	if gift.Skip != "" || gift.Draft.Type != "pack_paid" || *gift.Draft.AmountCents != 400 {
		t.Fatalf("gift purchase projection: %+v", gift)
	}
	fulfillment := commercialProjectPolarRow(commercialTestPolar("billing.order.paid", commercialTestPaid(map[string]any{
		"productId": commercialGiftPackFulfillmentIDs[0], "subscriptionId": nil, "cadence": nil, "totalAmount": int64(0),
	})), commercialTestCutoff)
	if fulfillment.Skip != commercialSkipIgnored {
		t.Fatalf("fulfillment skip = %s", fulfillment.Skip)
	}

	updated := commercialProjectPolarRow(commercialTestPolar("billing.subscription.updated", commercialTestUpdated(nil)), commercialTestCutoff)
	if updated.Skip != "" || updated.Draft.Type != "subscription_state" || updated.Draft.Plan != "pro" ||
		updated.Draft.Status != "active" || updated.Draft.Cadence != "yearly" ||
		updated.Draft.AmountCents == nil || *updated.Draft.AmountCents != 9000 {
		t.Fatalf("updated projection: %+v %+v", updated, updated.Draft)
	}
	canceling := commercialProjectPolarRow(commercialTestPolar("billing.subscription.updated", commercialTestUpdated(map[string]any{"cancelAtPeriodEnd": true})), commercialTestCutoff)
	if canceling.Draft.Status != "canceling" {
		t.Fatalf("canceling = %s", canceling.Draft.Status)
	}
	ended := commercialProjectPolarRow(commercialTestPolar("billing.subscription.updated", commercialTestUpdated(map[string]any{
		"status": "canceled", "endedAt": "2026-12-13T12:29:00.000Z",
	})), commercialTestCutoff)
	if ended.Draft.Status != "ended" {
		t.Fatalf("ended = %s", ended.Draft.Status)
	}
	trialing := commercialProjectPolarRow(commercialTestPolar("billing.subscription.updated", commercialTestUpdated(map[string]any{
		"status": "trialing", "amount": int64(0),
	})), commercialTestCutoff)
	if trialing.Draft.Status != "trialing" || trialing.Draft.AmountCents != nil {
		t.Fatalf("trialing projection: %+v %+v", trialing, trialing.Draft)
	}
	if got := commercialProjectPolarRow(commercialTestPolar("billing.subscription.updated", commercialTestUpdated(map[string]any{"status": "incomplete"})), commercialTestCutoff); got.Skip != commercialSkipIgnored {
		t.Fatalf("incomplete skip = %s", got.Skip)
	}
	if got := commercialProjectPolarRow(commercialTestPolar("billing.subscription.updated", commercialTestUpdated(map[string]any{"productId": commercialProductIDs.Free})), commercialTestCutoff); got.Skip != commercialSkipIgnored {
		t.Fatalf("free subscription skip = %s", got.Skip)
	}

	legacyPayload := func(over map[string]any) map[string]any {
		data := map[string]any{
			"id": "sub_2", "customerId": commercialTestCustomer, "productId": commercialProductIDs.Premium,
			"status": "active", "recurringInterval": "month", "recurringIntervalCount": int64(1),
			"amount": int64(900), "currency": "usd", "cancelAtPeriodEnd": false,
			"currentPeriodEnd": "2027-01-13T00:00:00.000Z", "endsAt": nil, "endedAt": nil,
		}
		for k, v := range over {
			data[k] = v
		}
		return map[string]any{"providerData": data}
	}
	revoked := commercialProjectPolarRow(commercialTestPolar("provider.polar.subscription.revoked", legacyPayload(map[string]any{
		"status": "canceled", "endedAt": "2026-12-13T12:30:00.000Z",
	}), func(r *commercialPolarJournalRow) { r.OwnerUserID = nil }), commercialTestCutoff)
	if revoked.Skip != "" || revoked.Draft.Type != "subscription_state" || revoked.Draft.Plan != "premium" ||
		revoked.Draft.Status != "ended" || revoked.Owner.OwnerUserID != "" {
		t.Fatalf("revoked legacy projection: %+v %+v", revoked, revoked.Draft)
	}
	if got := commercialProjectPolarRow(commercialTestPolar("provider.polar.subscription.active", legacyPayload(map[string]any{
		"status": "active", "recurringIntervalCount": int64(3),
	}), nil), commercialTestCutoff); got.Skip != commercialSkipIgnored {
		t.Fatalf("multi interval skip = %s", got.Skip)
	}
	if got := commercialProjectPolarRow(commercialTestPolar("provider.polar.subscription.active", legacyPayload(map[string]any{
		"customerId": "other",
	}), nil), commercialTestCutoff); got.Skip != commercialSkipInvalid {
		t.Fatalf("legacy customer mismatch skip = %s", got.Skip)
	}
	if got := commercialProjectPolarRow(commercialTestPolar("provider.polar.order.refunded", map[string]any{"providerData": map[string]any{"id": "x"}}, nil), commercialTestCutoff); got.Skip != commercialSkipIgnored {
		t.Fatalf("unmapped type skip = %s", got.Skip)
	}
}

func TestCommercialLifecycleStatus(t *testing.T) {
	at := commercialTestOccurred
	later := "2027-01-01T00:00:00.000Z"
	earlier := "2026-12-01T00:00:00.000Z"
	cases := []struct {
		status   any
		cancel   any
		endedAt  any
		period   any
		expected string
	}{
		{"trialing", nil, nil, nil, "trialing"},
		{"trialing", true, nil, nil, "trialing"},
		{"active", nil, nil, nil, "active"},
		{"active", true, nil, later, "canceling"},
		{"past_due", nil, nil, nil, "past_due"},
		{"unpaid", nil, nil, nil, "past_due"},
		{"unpaid", nil, earlier, nil, "ended"},
		{"canceled", nil, earlier, nil, "ended"},
		{"canceled", nil, at, nil, "ended"},
		{"canceled", nil, nil, later, "canceling"},
		{"canceled", nil, later, nil, "canceling"},
		{"canceled", nil, nil, nil, "ended"},
		{"canceled", nil, nil, earlier, "ended"},
		{"incomplete", nil, nil, nil, ""},
		{"incomplete_expired", nil, nil, nil, ""},
		{"mystery", nil, nil, nil, ""},
	}
	for i, tc := range cases {
		got := commercialLifecycleStatus(tc.status, tc.cancel, tc.endedAt, tc.period, at)
		if got != tc.expected {
			t.Fatalf("case %d %q: got %q want %q", i, tc.status, got, tc.expected)
		}
	}
}

func TestCommercialProjectUsageReceipts(t *testing.T) {
	usage := commercialProjectUsageReceipt(commercialTestReceipt(nil), commercialTestCutoff)
	if usage.Skip != "" || usage.Draft.Type != "usage" || usage.Draft.Feature != "ai" || usage.Draft.Credits != 1234 ||
		usage.Draft.CostNanos == nil || *usage.Draft.CostNanos != 410000 {
		t.Fatalf("usage projection: %+v %+v", usage, usage.Draft)
	}
	if usage.Owner.Kind != "channel" || usage.Owner.ChannelID != "533538623" {
		t.Fatalf("usage owner: %+v", usage.Owner)
	}
	if got := commercialProjectUsageReceipt(commercialTestReceipt(map[string]any{"CostUSD": nil, "Category": "tts", "Model": "kokoro-82m/self-hosted", "Credits": int64(0)}), commercialTestCutoff); got.Draft.CostNanos == nil || *got.Draft.CostNanos != 0 || got.Draft.Feature != "tts" {
		t.Fatalf("self-hosted cost: %+v", got.Draft)
	}
	if got := commercialProjectUsageReceipt(commercialTestReceipt(map[string]any{"Credits": "1234"}), commercialTestCutoff); got.Skip != commercialSkipInvalid {
		t.Fatalf("string credits skip = %s", got.Skip)
	}
	if got := commercialProjectUsageReceipt(commercialTestReceipt(map[string]any{"Credits": math.NaN()}), commercialTestCutoff); got.Skip != commercialSkipInvalid {
		t.Fatalf("NaN credits skip = %s", got.Skip)
	}
	if got := commercialProjectUsageReceipt(commercialTestReceipt(map[string]any{"OccurredAt": time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}), commercialTestCutoff); got.Skip != commercialSkipPreCutoff {
		t.Fatalf("backfill skip = %s", got.Skip)
	}
	if got := commercialProjectUsageReceipt(commercialTestReceipt(map[string]any{"ChannelID": commercialBotChannelID}), commercialTestCutoff); got.Skip != commercialSkipBot {
		t.Fatalf("bot skip = %s", got.Skip)
	}
	if got := commercialProjectUsageReceipt(commercialTestReceipt(map[string]any{"CostUSD": nil}), commercialTestCutoff); got.Draft.CostNanos != nil {
		t.Fatal("unknown cost must stay unknown")
	}

	grant := func(adjustmentType any, credits any) commercialProjection {
		return commercialProjectUsageReceipt(commercialTestReceipt(map[string]any{
			"EntryKind": "adjustment", "Category": "credit_adjustment", "AdjustmentType": adjustmentType,
			"Credits": credits, "CostUSD": nil,
		}), commercialTestCutoff)
	}
	gotGrant := grant("purchased_pack", int64(-40000))
	if gotGrant.Draft.Type != "grant" || gotGrant.Draft.Credits != 40000 || gotGrant.Draft.Kind != "pack" {
		t.Fatalf("pack grant: %+v", gotGrant.Draft)
	}
	for _, adjustment := range []string{"subscription_credits", "monthly_reset", "activation"} {
		if g := grant(adjustment, int64(-40000)); g.Draft.Kind != "plan" {
			t.Fatalf("%s grant kind = %s", adjustment, g.Draft.Kind)
		}
	}
	if g := grant("gifted_credits", int64(-7)); g.Draft.Kind != "other" || g.Draft.Credits != 7 {
		t.Fatalf("other grant: %+v", g.Draft)
	}
	if g := grant("correction", int64(250)); g.Draft.Type != "debit" || g.Draft.Credits != 250 {
		t.Fatalf("debit: %+v", g.Draft)
	}
	if g := grant(nil, int64(0)); g.Skip != commercialSkipIgnored {
		t.Fatalf("zero adjustment skip = %s", g.Skip)
	}
	negativeUsage := commercialProjectUsageReceipt(commercialTestReceipt(map[string]any{"Credits": int64(-10), "AdjustmentType": nil}), commercialTestCutoff)
	if negativeUsage.Draft.Type != "grant" || negativeUsage.Draft.Kind != "other" || negativeUsage.Draft.Credits != 10 {
		t.Fatalf("negative usage: %+v", negativeUsage.Draft)
	}
}

func TestCommercialProjectionHelpers(t *testing.T) {
	if commercialUsageFeature(commercialTestReceipt(map[string]any{"Source": "moderation", "Category": "other", "Operation": "contextual_moderation"})) != "moderation" {
		t.Fatal("moderation feature")
	}
	if commercialUsageFeature(commercialTestReceipt(map[string]any{"Source": "", "Category": "clip_recommendation", "Operation": ""})) != "clips" {
		t.Fatal("clips feature")
	}
	if commercialUsageFeature(commercialTestReceipt(map[string]any{"Source": "", "Category": "memory", "Operation": ""})) != "ai" {
		t.Fatal("memory feature")
	}
	if commercialUsageFeature(commercialTestReceipt(map[string]any{"Source": "", "Category": "tts", "Operation": ""})) != "tts" {
		t.Fatal("tts feature")
	}
	if commercialUsageFeature(commercialTestReceipt(map[string]any{"Source": "", "Category": "other", "Operation": ""})) != "other" {
		t.Fatal("other feature")
	}
	if got := commercialCostNanos(commercialTestReceipt(map[string]any{"CostUSD": 0.0, "Model": ""})); got == nil || *got != 0 {
		t.Fatalf("zero cost: %v", got)
	}
	if got := commercialCostNanos(commercialTestReceipt(map[string]any{"CostUSD": 1e6, "Model": ""})); got != nil {
		t.Fatalf("out of range cost must be unknown: %v", got)
	}
	if got := commercialCostNanos(commercialTestReceipt(map[string]any{"CostUSD": -1.0, "Model": ""})); got != nil {
		t.Fatalf("negative cost must be unknown: %v", got)
	}
	if got := commercialCostNanos(commercialTestReceipt(map[string]any{"CostUSD": -1.0, "Model": "kokoro-82m/self-hosted"})); got == nil || *got != 0 {
		t.Fatalf("self-hosted fallback: %v", got)
	}
	if commercialGrantKind("purchased_pack") != "pack" || commercialGrantKind("activation") != "plan" || commercialGrantKind("") != "other" {
		t.Fatal("grant kind helpers")
	}
}

func TestCommercialFinalizeEventNoRawIdentifiers(t *testing.T) {
	ids, err := commercialNewIDs(strings.Repeat("k", 32))
	if err != nil {
		t.Fatal(err)
	}
	owner := commercialOwner{ID: commercialTestOwner, Plan: "free"}
	paid := commercialProjectPolarRow(commercialTestPolar("billing.order.paid", commercialTestPaid(nil)), commercialTestCutoff)
	subEvent, err := commercialFinalizeEvent(paid, owner, ids)
	if err != nil {
		t.Fatal(err)
	}
	if plan, _ := subEvent.StringField("plan"); plan != "premium" {
		t.Fatalf("subscription plan = %q", plan)
	}
	if ref, _ := subEvent.StringField("subscription_ref"); ref == "" {
		t.Fatal("missing subscription_ref")
	}
	wantID, _ := ids.eventID("subscription_paid", "polar", []string{"order", "ord_1"})
	if id, _ := subEvent.StringField("event_id"); id != wantID {
		t.Fatalf("event id = %q want %q", id, wantID)
	}
	replayRow := commercialTestPolar("billing.order.paid", commercialTestPaid(nil), func(r *commercialPolarJournalRow) {
		r.EventKey = "polar-webhook:billing.order.paid:wh_replay"
	})
	replay, err := commercialFinalizeEvent(commercialProjectPolarRow(replayRow, commercialTestCutoff), owner, ids)
	if err != nil {
		t.Fatal(err)
	}
	subBody, _ := subEvent.Body()
	replayBody, _ := replay.Body()
	if subBody != replayBody {
		t.Fatalf("replayed order must keep stable event: %s vs %s", subBody, replayBody)
	}
	usageProjection := commercialProjectUsageReceipt(commercialTestReceipt(nil), commercialTestCutoff)
	usageEvent, err := commercialFinalizeEvent(usageProjection, owner, ids)
	if err != nil {
		t.Fatal(err)
	}
	if plan, _ := usageEvent.StringField("plan"); plan != "free" {
		t.Fatalf("usage plan = %q", plan)
	}
	usageBody, _ := usageEvent.Body()
	for _, raw := range []string{commercialTestOwner, commercialTestCustomer, "533538623", "aiu_1", "openai/gpt"} {
		if strings.Contains(usageBody, raw) || strings.Contains(subBody, raw) {
			t.Fatalf("wire body leaked raw identifier %q: %s", raw, usageBody)
		}
	}
}
