package growth

import (
	"strings"
	"testing"
	"time"
)

func TestCommercialSerializeClosedVariants(t *testing.T) {
	at := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	base := map[string]any{
		"event_id":    strings.Repeat("c", 32),
		"occurred_at": at,
		"creator_ref": strings.Repeat("a", 64),
	}
	cases := []map[string]any{
		{"type": "subscription_paid", "plan": "premium", "subscription_ref": strings.Repeat("b", 64), "cadence": "monthly", "amount_cents": int64(999), "period_end": at},
		{"type": "subscription_state", "plan": "pro", "subscription_ref": strings.Repeat("b", 64), "status": "canceling", "cadence": "yearly", "amount_cents": int64(9900)},
		{"type": "pack_paid", "plan": "free", "amount_cents": int64(500)},
		{"type": "pack_paid", "plan": "unknown"},
		{"type": "usage", "plan": "free", "feature": "tts", "credits": int64(0), "cost_nanos": int64(0)},
		{"type": "grant", "plan": "premium", "credits": int64(40000), "kind": "pack"},
		{"type": "debit", "plan": "pro", "credits": int64(1)},
	}
	for _, extra := range cases {
		input := map[string]any{}
		for k, v := range base {
			input[k] = v
		}
		for k, v := range extra {
			input[k] = v
		}
		event, err := commercialSerializeEvent(input)
		if err != nil {
			t.Fatalf("serialize %v: %v", extra["type"], err)
		}
		body, err := event.Body()
		if err != nil {
			t.Fatalf("body: %v", err)
		}
		first := `{"event_id":"` + strings.Repeat("c", 32) + `","occurred_at":"2026-12-13T12:00:00.000Z","type":"` + extra["type"].(string) + `","creator_ref":"` + strings.Repeat("a", 64) + `","plan":"` + extra["plan"].(string) + `"`
		if !strings.HasPrefix(body, first) {
			t.Fatalf("unexpected field order: %s", body)
		}
		if extra["type"] == "subscription_paid" {
			v, ok := event.Get("period_end")
			if !ok || v != "2026-12-13T12:00:00.000Z" {
				t.Fatalf("period_end = %v %v", v, ok)
			}
		}
	}
	pack, err := commercialSerializeEvent(map[string]any{
		"event_id": strings.Repeat("c", 32), "occurred_at": "2026-12-13T12:00:00Z", "type": "pack_paid",
		"creator_ref": strings.Repeat("a", 64), "plan": "free",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := pack.Get("amount_cents"); ok {
		t.Fatal("undefined optional field must be omitted")
	}
	s, _ := pack.StringField("occurred_at")
	if s != "2026-12-13T12:00:00Z" {
		t.Fatalf("string timestamp must be preserved, got %q", s)
	}
}

func TestCommercialSerializeRejectsOutsideContract(t *testing.T) {
	ref := strings.Repeat("a", 64)
	id := strings.Repeat("c", 32)
	sub := strings.Repeat("b", 64)
	base := map[string]any{"event_id": id, "occurred_at": "2026-12-13T12:00:00Z", "creator_ref": ref}
	with := func(extra map[string]any) map[string]any {
		out := map[string]any{}
		for k, v := range base {
			out[k] = v
		}
		for k, v := range extra {
			out[k] = v
		}
		return out
	}
	invalid := []struct {
		input map[string]any
		field string
	}{
		{with(map[string]any{"type": "refund", "plan": "free"}), "type"},
		{with(map[string]any{"type": "pack_paid", "plan": "free", "event_id": strings.Repeat("C", 32)}), "event_id"},
		{with(map[string]any{"type": "pack_paid", "plan": "free", "creator_ref": strings.Repeat("a", 63)}), "creator_ref"},
		{with(map[string]any{"type": "pack_paid", "plan": "gold"}), "plan"},
		{with(map[string]any{"type": "subscription_paid", "plan": "free", "subscription_ref": sub, "cadence": "monthly"}), "plan"},
		{with(map[string]any{"type": "subscription_state", "plan": "pro", "subscription_ref": sub, "cadence": "monthly"}), "status"},
		{with(map[string]any{"type": "subscription_state", "plan": "pro", "subscription_ref": sub, "status": "active", "cadence": "weekly"}), "cadence"},
		{with(map[string]any{"type": "subscription_paid", "plan": "pro", "subscription_ref": sub, "cadence": "monthly", "amount_cents": int64(0)}), "amount_cents"},
		{with(map[string]any{"type": "subscription_paid", "plan": "pro", "subscription_ref": sub, "cadence": "monthly", "amount_cents": int64(1000000001)}), "amount_cents"},
		{with(map[string]any{"type": "pack_paid", "plan": "free", "amount_cents": 1.5}), "amount_cents"},
		{with(map[string]any{"type": "usage", "plan": "free", "feature": "tts", "credits": int64(-1)}), "credits"},
		{with(map[string]any{"type": "usage", "plan": "free", "feature": "chat", "credits": int64(1)}), "feature"},
		{with(map[string]any{"type": "usage", "plan": "free", "feature": "ai", "credits": int64(1), "cost_nanos": int64(100000000000001)}), "cost_nanos"},
		{with(map[string]any{"type": "grant", "plan": "free", "credits": int64(0), "kind": "plan"}), "credits"},
		{with(map[string]any{"type": "grant", "plan": "free", "credits": int64(5), "kind": "gift"}), "kind"},
		{with(map[string]any{"type": "debit", "plan": "free", "credits": int64(1000000000001)}), "credits"},
		{with(map[string]any{"type": "debit", "plan": "free", "credits": int64(1), "kind": "pack"}), "kind"},
		{with(map[string]any{"type": "debit", "plan": "free", "credits": int64(1), "channel_id": "123"}), "event"},
		{with(map[string]any{"type": "debit", "plan": "free", "credits": int64(1), "occurred_at": "2026-12-13 12:00"}), "occurred_at"},
	}
	for i, tc := range invalid {
		_, err := commercialSerializeEvent(tc.input)
		validation, ok := err.(*commercialValidationError)
		if !ok || validation.Field != tc.field {
			t.Fatalf("case %d: expected field %s, got %v", i, tc.field, err)
		}
	}
	secretInput := with(map[string]any{"type": "debit", "plan": "free", "credits": int64(1), "secret": "value-xyz"})
	_, err := commercialSerializeEvent(secretInput)
	if err == nil || strings.Contains(err.Error(), "value-xyz") {
		t.Fatalf("error echoed submitted value: %v", err)
	}
}

func TestCommercialIDsDomainSeparatedAndUTF8(t *testing.T) {
	key := strings.Repeat("k", 32)
	ids, err := commercialNewIDs(key)
	if err != nil {
		t.Fatal(err)
	}
	growthIDs, err := NewGrowthIDs(key)
	if err != nil {
		t.Fatal(err)
	}
	owner := "64b7f0c2a1b2c3d4e5f60718"
	wantCreator, _ := growthIDs.CreatorRef(owner)
	creator, err := ids.creatorRef(owner)
	if err != nil || creator != wantCreator {
		t.Fatalf("creator ref mismatch: %q vs %q (%v)", creator, wantCreator, err)
	}
	sub, err := ids.subscriptionRef("sub_1")
	if err != nil || len(sub) != 64 {
		t.Fatalf("subscription ref: %q %v", sub, err)
	}
	other, _ := ids.subscriptionRef("sub_2")
	if sub == other {
		t.Fatal("subscription refs collided")
	}
	eventID, err := ids.eventID("usage", "usage", []string{"receipt", "123", "cus", "aiu_1"})
	if err != nil || len(eventID) != 32 {
		t.Fatalf("event id: %q %v", eventID, err)
	}
	again, _ := ids.eventID("usage", "usage", []string{"receipt", "123", "cus", "aiu_1"})
	if eventID != again {
		t.Fatal("event id not stable")
	}
	boundaryA, _ := ids.eventID("debit", "usage", []string{"ab", "c"})
	boundaryB, _ := ids.eventID("debit", "usage", []string{"a", "bc"})
	if boundaryA == boundaryB {
		t.Fatal("length-prefixed framing must separate boundaries")
	}
	if _, err := ids.eventID("usage", "usage", nil); err == nil {
		t.Fatal("empty receipt parts must fail")
	}
	if _, err := ids.eventID("usage", "usage", []string{""}); err == nil {
		t.Fatal("empty part must fail")
	}
	if _, err := ids.eventID("refund", "usage", []string{"x"}); err == nil {
		t.Fatal("unknown type must fail")
	}
	if _, err := commercialNewIDs("short"); err == nil {
		t.Fatal("short hmac key must fail")
	}
	// Native UTF-8 limits count runes (not UTF-16 units): 1024 four-byte runes
	// are accepted, 1025 rejected, invalid UTF-8 rejected.
	multibyte := strings.Repeat("😀", 1024)
	if _, err := ids.eventID("usage", "usage", []string{multibyte}); err != nil {
		t.Fatalf("1024 UTF-8 runes should be accepted: %v", err)
	}
	if _, err := ids.eventID("usage", "usage", []string{multibyte + "😀"}); err == nil {
		t.Fatal("1025 runes must be rejected")
	}
	if _, err := ids.eventID("usage", "usage", []string{string([]byte{0xff})}); err == nil {
		t.Fatal("invalid UTF-8 must be rejected")
	}
}
