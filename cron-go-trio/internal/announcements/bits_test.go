package announcements

import (
	"math"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func int64Ptr(v int64) *int64 { return &v }

func TestBitsRuleSpecificityAndMatching(t *testing.T) {
	rules := []BitsRule{
		{ID: "wide", Enabled: true, Min: 100, Max: int64Ptr(1000), Chat: BitsChatConfig{Mode: BitsChatCustom, Message: "wide"}},
		{ID: "open-low", Enabled: true, Min: 100, Max: nil, Chat: BitsChatConfig{Mode: BitsChatCustom, Message: "open-100"}},
		{ID: "open-high", Enabled: true, Min: 500, Max: nil, Chat: BitsChatConfig{Mode: BitsChatCustom, Message: "open-500"}},
		{ID: "narrow", Enabled: true, Min: 200, Max: int64Ptr(300), Chat: BitsChatConfig{Mode: BitsChatCustom, Message: "narrow"}},
		{ID: "exact", Enabled: true, Min: 250, Max: int64Ptr(250), Chat: BitsChatConfig{Mode: BitsChatCustom, Message: "exact"}},
		{ID: "disabled", Enabled: false, Min: 250, Max: int64Ptr(250), Chat: BitsChatConfig{Mode: BitsChatSilent}},
		{ID: "silent-range", Enabled: true, Min: 1, Max: int64Ptr(50), Chat: BitsChatConfig{Mode: BitsChatSilent}},
		{ID: "default-mode", Enabled: true, Min: 51, Max: int64Ptr(99), Chat: BitsChatConfig{Mode: BitsChatDefault}},
	}

	if got := BitsChatMessage(rules, "fallback", 250); got != "exact" {
		t.Fatalf("250 bits: got %q, want %q", got, "exact")
	}
	if got := BitsChatMessage(rules, "fallback", 251); got != "narrow" {
		t.Fatalf("251 bits: got %q, want %q", got, "narrow")
	}
	if got := BitsChatMessage(rules, "fallback", 500); got != "wide" {
		t.Fatalf("500 bits: got %q, want %q", got, "wide")
	}
	if got := BitsChatMessage(rules, "fallback", 2000); got != "open-500" {
		t.Fatalf("2000 bits (higher open min beats lower): got %q, want %q", got, "open-500")
	}
	if got := BitsChatMessage(rules, "fallback", 25); got != "" {
		t.Fatalf("25 bits (silent): got %q, want empty", got)
	}
	if got := BitsChatMessage(rules, "fallback", 75); got != "fallback" {
		t.Fatalf("75 bits (default mode): got %q, want %q", got, "fallback")
	}

	// Tie in width and min preserves list order.
	tied := []BitsRule{
		{ID: "first", Enabled: true, Min: 10, Max: int64Ptr(20), Chat: BitsChatConfig{Mode: BitsChatCustom, Message: "first"}},
		{ID: "second", Enabled: true, Min: 10, Max: int64Ptr(20), Chat: BitsChatConfig{Mode: BitsChatCustom, Message: "second"}},
	}
	if got := BitsChatMessage(tied, "fallback", 15); got != "first" {
		t.Fatalf("tie order: got %q, want %q", got, "first")
	}

	// Invalid amounts do not match any rule and fall back to default.
	for _, invalid := range []float64{0, -5, 1.5, math.NaN(), math.Inf(1)} {
		if got := MatchBitsRule(rules, invalid); got != nil {
			t.Fatalf("invalid amount %v matched rule %+v", invalid, got)
		}
		if got := BitsChatMessage(rules, "fallback", invalid); got != "fallback" {
			t.Fatalf("invalid amount %v: got %q, want fallback", invalid, got)
		}
	}
}

func TestRulesFromLegacyTiersMultibyteUTF8(t *testing.T) {
	// 4-byte emoji + CJK characters: ensure rune-based truncation, never UTF-16 or mid-rune byte cut.
	longName := strings.Repeat("🎉日", 40)  // 80 runes (> MaxRuleName=60)
	longMsg := strings.Repeat("🚀感謝", 400) // 1200 runes (> MaxRuleMessage=1000)

	tiers := []any{
		bson.M{"id": "custom_id-1", "name": "  " + longName + "  ", "message": longMsg, "min_amount": 5, "max_amount": 500},
		bson.M{"id": "bad id with space", "name": "Camel", "message": "Hola ¡mundo!", "minAmount": 0.2, "maxAmount": 2_000_000},
		bson.M{"name": "SilentJS", "message": "\uFEFF\u3000  ", "min_amount": 1, "max_amount": 4},
		bson.M{"name": "InvalidMissingMax", "message": "skip", "min_amount": 10},
		"not-an-object",
	}

	rules := RulesFromLegacyTiers(tiers)
	if len(rules) != 3 {
		t.Fatalf("got %d rules, want 3", len(rules))
	}

	if rules[0].ID != "custom_id-1" {
		t.Fatalf("rule[0].ID = %q, want custom_id-1", rules[0].ID)
	}
	if !utf8.ValidString(rules[0].Name) || utf8.RuneCountInString(rules[0].Name) != MaxRuleName {
		t.Fatalf("rule[0].Name rune count = %d (valid=%v), want %d", utf8.RuneCountInString(rules[0].Name), utf8.ValidString(rules[0].Name), MaxRuleName)
	}
	if !utf8.ValidString(rules[0].Chat.Message) || utf8.RuneCountInString(rules[0].Chat.Message) != MaxRuleMessage {
		t.Fatalf("rule[0].Chat.Message rune count = %d (valid=%v), want %d", utf8.RuneCountInString(rules[0].Chat.Message), utf8.ValidString(rules[0].Chat.Message), MaxRuleMessage)
	}
	if rules[0].Chat.Mode != BitsChatCustom {
		t.Fatalf("rule[0].Chat.Mode = %q, want custom", rules[0].Chat.Mode)
	}

	// Second tier preserves original index+1 when id is invalid and clamps amounts.
	if rules[1].ID != "legacy-2" || rules[1].Min != 1 || rules[1].Max == nil || *rules[1].Max != MaxBitsAmount {
		t.Fatalf("rule[1] = %+v, want legacy-2 [1..%d]", rules[1], MaxBitsAmount)
	}

	// Third tier with only JS whitespace becomes silent.
	if rules[2].ID != "legacy-3" || rules[2].Chat.Mode != BitsChatSilent || rules[2].Chat.Message != "" {
		t.Fatalf("rule[2] = %+v, want silent mode", rules[2])
	}

	// Cap at MaxBitsRules.
	many := make([]any, 0, MaxBitsRules+10)
	for i := 0; i < MaxBitsRules+10; i++ {
		many = append(many, bson.M{"min_amount": i + 1, "max_amount": i + 1, "message": "m"})
	}
	if capped := RulesFromLegacyTiers(many); len(capped) != MaxBitsRules {
		t.Fatalf("capped len = %d, want %d", len(capped), MaxBitsRules)
	}
}

func TestDecodeStoredBitsRulesAndMessageHelpers(t *testing.T) {
	stored := decodeStoredBitsRules([]any{
		bson.M{
			"id": "r1", "name": "Open", "enabled": true, "min": int32(100), "max": nil,
			"chat": bson.M{"mode": "custom", "message": "¡Gracias 🎉!"}, "alert": true,
		},
		bson.M{
			"id": "r2", "name": "Exact", "enabled": true, "min": float64(50), "max": int64(50),
			"chat": bson.M{"mode": "silent", "message": ""}, "alert": false,
		},
	})
	if len(stored) != 2 {
		t.Fatalf("got %d stored rules, want 2", len(stored))
	}
	if stored[0].Max != nil || stored[0].Min != 100 || stored[0].Chat.Message != "¡Gracias 🎉!" {
		t.Fatalf("stored[0] = %+v", stored[0])
	}
	if stored[1].Max == nil || *stored[1].Max != 50 || stored[1].Chat.Mode != BitsChatSilent {
		t.Fatalf("stored[1] = %+v", stored[1])
	}

	// Bits message extraction (canonical object, legacy string, missing).
	if got := GetBitsMessageText(bson.M{"text": "Hello 日本語 🎉", "fragments": bson.A{}}); got != "Hello 日本語 🎉" {
		t.Fatalf("canonical message = %q", got)
	}
	if got := GetBitsMessageText("Legacy cheer"); got != "Legacy cheer" {
		t.Fatalf("legacy message = %q", got)
	}
	if got := GetBitsMessageText(nil); got != "" {
		t.Fatalf("nil message = %q", got)
	}

	// Anonymous cheer message.
	anonDefault := cheerMessage(&EventsubConfig{Message: ""}, bson.M{"is_anonymous": true, "bits": 250}, nil)
	if anonDefault != "Gracias por los 250 bits Anonimo!" {
		t.Fatalf("anon default = %q", anonDefault)
	}
	anonCustom := cheerMessage(&EventsubConfig{Message: "Custom anon"}, bson.M{"is_anonymous": true, "bits": 250}, stored)
	if anonCustom != "Custom anon" {
		t.Fatalf("anon custom = %q", anonCustom)
	}

	// Legacy bits canonical creation timestamp guard.
	eventTime := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC).UnixMilli()
	if !isCanonicalBitsActiveAt("2026-09-03T11:59:59.000Z", eventTime) {
		t.Fatal("earlier canonical bits should suppress legacy")
	}
	if !isCanonicalBitsActiveAt("2026-09-03T12:00:00.000Z", eventTime) {
		t.Fatal("equal-time canonical bits should suppress legacy")
	}
	if isCanonicalBitsActiveAt("2026-09-03T12:00:01.000Z", eventTime) {
		t.Fatal("later canonical bits must not suppress earlier legacy event")
	}
	if !isCanonicalBitsActiveAt("", eventTime) || !isCanonicalBitsActiveAt("not-a-date", eventTime) {
		t.Fatal("invalid or missing canonical created_at should suppress legacy")
	}
}
