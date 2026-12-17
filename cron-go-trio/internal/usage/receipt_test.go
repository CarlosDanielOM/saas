package usage

import (
	"strings"
	"testing"
	"time"

	"dimacron/internal/doc"
)

func TestParseQueuedReceiptRejectsMalformedEntries(t *testing.T) {
	for _, raw := range []string{
		"", "not json", "null", "[]", "5", `"text"`, `{"channelID":"1"}`,
		`{"channelID":"1","customerId":"c","id":"e","occurredAt":"yesterday","credits":1}`,
		`{"channelID":"1","customerId":"c","id":"e","occurredAt":"2026-12-01T00:00:00.000Z","credits":"abc"}`,
		`{"channelID":"1","customerId":"c","id":"e","occurredAt":"2026-12-01T00:00:00.000Z"}`,
		`{"channelID":0,"customerId":"c","id":"e","occurredAt":"2026-12-01T00:00:00.000Z","credits":1}`,
		`{"channelID":"1","customerId":"c","id":"e","occurredAt":"2026-12-01T00:00:00.000Z","credits":1} trailing`,
	} {
		if _, ok := ParseQueuedReceipt(raw); ok {
			t.Errorf("accepted malformed receipt %q", raw)
		}
	}
}

func TestParseQueuedReceiptKeepsJavaScriptCoercion(t *testing.T) {
	raw := `{"channelID":123,"customerId":"cus","id":"aiu_1","occurredAt":"2026-12-01T10:00:00.5Z","credits":null,"quantity":null,` +
		`"entryKind":"usage","category":"nope","unit":"bytes","resourceType":"speech","itemized":"true","costUsd":-1}`
	r, ok := ParseQueuedReceipt(raw)
	if !ok {
		t.Fatal("receipt rejected")
	}
	if r.ChannelID != "123" || r.Credits != 0 || r.Quantity == nil || *r.Quantity != 0 {
		t.Fatalf("Number(null) is 0 and String(123) is \"123\": %+v", r)
	}
	if r.OccurredAt != "2026-12-01T10:00:00.500Z" || r.Category != "uncategorized" || r.Unit != nil || *r.ResourceType != "speech" {
		t.Fatalf("normalization differs: %+v", r.Transaction)
	}
	if r.Itemized || r.CostUSD != nil || r.Operation != "usage" || r.Provider != "unknown" || r.AdjustmentType != nil {
		t.Fatalf("defaults differ: %+v", r.Transaction)
	}
}

func TestParseQueuedReceiptClassifiesNegativeCreditsAsAdjustments(t *testing.T) {
	r, ok := ParseQueuedReceipt(`{"channelID":"1","customerId":"c","id":"g","occurredAt":"2026-12-01","credits":-500,"source":"admin_credit_grant"}`)
	if !ok || r.EntryKind != "adjustment" || r.AdjustmentType == nil || *r.AdjustmentType != "manual_grant" {
		t.Fatalf("negative credits = %+v", r.Transaction)
	}
}

func TestReceiptTextLimitsCountCodePoints(t *testing.T) {
	longName := strings.Repeat("ñ", 70) + "\x07"
	longModel := strings.Repeat("😀", 130)
	raw := StringifyJSON(Object{
		{"channelID", "1"}, {"customerId", "c"}, {"id", "e"}, {"occurredAt", "2026-12-01T00:00:00.000Z"}, {"credits", 3},
		{"actorId", " １２３ "}, {"actorLogin", " \u212Aate_\u0130"}, {"actorName", "\x01 " + longName},
		{"model", "  " + longModel}, {"voice", "\u3000Voz árabe ✓\u3000"}, {"receiptSource", "redemption"},
	})
	r, ok := ParseQueuedReceipt(raw)
	if !ok {
		t.Fatal("receipt rejected")
	}
	if r.ActorID != nil {
		t.Fatal("full-width digits are not a Twitch ID")
	}
	if r.ActorLogin != nil {
		t.Fatal("U+0130 lowercases to a combining sequence, which is not a login")
	}
	if r.ActorName == nil || *r.ActorName != strings.Repeat("ñ", 64) {
		t.Fatalf("actor name = %v", r.ActorName)
	}
	if r.Model == nil || *r.Model != strings.Repeat("😀", 128) {
		t.Fatal("model must keep 128 code points")
	}
	if *r.Voice != "Voz árabe ✓" || *r.ReceiptSource != "redemption" {
		t.Fatalf("voice/source = %q %q", *r.Voice, *r.ReceiptSource)
	}
	login, _ := ParseQueuedReceipt(StringifyJSON(Object{{"channelID", "1"}, {"customerId", "c"}, {"id", "e"}, {"occurredAt", "2026-12-01"}, {"credits", 1}, {"actorLogin", "\u212Aate"}}))
	if login.ActorLogin == nil || *login.ActorLogin != "kate" {
		t.Fatal("Kelvin sign lowercases to an ASCII login, as in JavaScript")
	}
}

func TestBuildQueueParseRoundTrip(t *testing.T) {
	quantity, cost := 42.0, 0.00041
	ctx := NewContext("tts_fish", ContextInput{EntryID: "aiu_x", Quantity: &quantity, Unit: "characters", ResourceType: "speech", ResourceID: "s1",
		Receipt: &ReceiptDetails{Actor: Actor{ID: "123", Login: "Viewer", Name: "Viewér"}, Voice: "nova", Model: "fish-3", Source: "redemption"}})
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	built, ok := BuildQueuedReceipt(ReceiptInput{ChannelID: "1", CustomerID: "c", Context: ctx, Credits: 120, CostUSD: &cost}, now)
	if !ok {
		t.Fatal("build failed")
	}
	raw := built.QueueJSON(now)
	want := `{"channelID":"1","customerId":"c","id":"aiu_x","requestId":"aiu_x","occurredAt":"2026-12-01T10:00:00.000Z","entryKind":"usage",` +
		`"category":"tts","operation":"synthesize","source":"redemption","adjustmentType":null,"provider":"fish","model":"fish-3",` +
		`"quantity":42,"unit":"characters","credits":120,"resourceType":"speech","resourceId":"s1","itemized":true,"actorId":"123",` +
		`"actorLogin":"viewer","actorName":"Viewér","voice":"nova","costUsd":0.00041,"receiptSource":"redemption","enqueuedAt":"2026-12-01T10:00:00.000Z"}`
	if raw != want {
		t.Fatalf("queue JSON\n got %s\nwant %s", raw, want)
	}
	parsed, ok := ParseQueuedReceipt(raw)
	if !ok || parsed.ID != "aiu_x" || *parsed.CostUSD != cost || *parsed.ActorLogin != "viewer" || *parsed.Source != "redemption" {
		t.Fatalf("round trip = %+v", parsed)
	}
	if _, ok := BuildQueuedReceipt(ReceiptInput{ChannelID: "", CustomerID: "c", Context: ctx}, now); ok {
		t.Fatal("a receipt needs a channel")
	}
}

func TestReceiptDocumentUsesNodeBSONTypesAndRetention(t *testing.T) {
	r, _ := ParseQueuedReceipt(`{"channelID":"1","customerId":"c","id":"e","occurredAt":"2026-12-01T10:00:00.000Z","credits":12.5,"quantity":7,"source":""}`)
	document, adjustment, expires, err := receiptDocument(r, TierPremium)
	if err != nil || adjustment != nil {
		t.Fatal(err)
	}
	if _, ok := doc.Get(document, "credits").(float64); !ok {
		t.Fatal("fractional credits must be a double")
	}
	if _, ok := doc.Get(document, "quantity").(int32); !ok {
		t.Fatal("integral quantity must be int32")
	}
	if doc.Get(document, "source") != nil || doc.Get(document, "retentionTier") != TierPremium {
		t.Fatal("empty source must be null")
	}
	if want := time.Date(2026, 12, 1+60, 10, 0, 0, 0, time.UTC); !expires.Equal(want) {
		t.Fatalf("expiry = %v, want %v", expires, want)
	}
	if RetentionDays("enterprise") != 30 || RetentionDays(TierPro) != 90 || ValidTier(nil) != TierFree {
		t.Fatal("tier normalization differs")
	}
}

func TestEnrichmentPipelineWrapsValuesInLiteral(t *testing.T) {
	r, _ := ParseQueuedReceipt(`{"channelID":"1","customerId":"c","id":"e","occurredAt":"2026-12-01","credits":1,"voice":"$where","receiptSource":"redemption"}`)
	document, _, _, _ := receiptDocument(r, TierFree)
	pipeline := enrichmentPipeline(document, r.ReceiptSource, time.Unix(0, 0))
	if len(pipeline) != 2 {
		t.Fatalf("pipeline = %v", pipeline)
	}
	none, _, _, _ := receiptDocument(QueuedReceipt{Transaction: Transaction{OccurredAt: "2026-12-01T00:00:00.000Z"}}, TierFree)
	if enrichmentPipeline(none, nil, time.Unix(0, 0)) != nil {
		t.Fatal("nothing to fill means no update")
	}
}

func TestClassifyAdjustment(t *testing.T) {
	cases := []struct {
		in   AdjustmentInput
		want string
	}{
		{AdjustmentInput{EntryKind: "adjustment", AdjustmentType: "refund", Source: "polar_meter_credit"}, "refund"},
		{AdjustmentInput{EntryKind: "adjustment", AdjustmentType: "bogus", Source: "polar_meter_credit"}, "native_grant"},
		{AdjustmentInput{EntryKind: "adjustment", Source: "free_credit_reset_worker"}, "monthly_reset"},
		{AdjustmentInput{EntryKind: "adjustment", Operation: "monthly_reset"}, "monthly_reset"},
		{AdjustmentInput{EntryKind: "adjustment", Source: "admin_credit_grant"}, "manual_grant"},
		{AdjustmentInput{EntryKind: "adjustment", Operation: "purchase_pack"}, "purchased_pack"},
		{AdjustmentInput{EntryKind: "adjustment", Operation: "refund"}, "refund"},
		{AdjustmentInput{EntryKind: "adjustment", Operation: "correction"}, "correction"},
		{AdjustmentInput{EntryKind: "adjustment", Reason: "Free benefits"}, "activation"},
		{AdjustmentInput{EntryKind: "adjustment", Source: 7.0}, "other"},
	}
	for _, c := range cases {
		if got := ClassifyAdjustment(c.in); got == nil || *got != c.want {
			t.Errorf("ClassifyAdjustment(%+v) = %v, want %s", c.in, got, c.want)
		}
	}
	if ClassifyAdjustment(AdjustmentInput{EntryKind: "usage", AdjustmentType: "refund"}) != nil {
		t.Fatal("usage entries have no adjustment type")
	}
}

func TestContextPolarMetadataOrder(t *testing.T) {
	ctx := NewContext("", ContextInput{EntryID: " e ", ParentRequestID: "p", ChannelID: "1"})
	got := StringifyJSON(ctx.PolarMetadata())
	want := `{"schema_version":1,"pricing_version":"legacy-polar-math-v1","entry_id":"e","request_id":"e","parent_request_id":"p",` +
		`"entry_kind":"usage","category":"other","operation":"usage","usage_source":"backend","provider":"unknown","channel_id":"1"}`
	if got != want {
		t.Fatalf("metadata\n got %s\nwant %s", got, want)
	}
	if actor, ok := ActorFromChatTags(map[string]any{"userID": 99.0, "username": ""}); !ok || actor.ID != "99" || actor.Name != nil {
		t.Fatalf("actor = %+v", actor)
	}
}
