package goals

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestNormalizeCustomGoalContribution(t *testing.T) {
	occurredAt := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	base := CustomGoalContribution{
		ChannelID:       "123",
		ReceiptIdentity: "scope:receipt",
		ItemKey:         "sticker",
		Quantity:        3,
		OccurredAt:      occurredAt,
	}
	normalized, err := NormalizeCustomGoalContribution(base)
	if err != nil {
		t.Fatalf("NormalizeCustomGoalContribution error: %v", err)
	}
	if normalized.Source != "goals-custom" || normalized.Type != "goal.item.added" || normalized.Topic != "domain" ||
		normalized.SchemaVersion != 1 || normalized.ChannelID != "123" ||
		normalized.Subject.Provider != "goals-custom" || normalized.Subject.Kind != "streaming-account" || normalized.Subject.ID != "123" {
		t.Fatalf("normalized = %#v", normalized)
	}
	if normalized.Payload["itemKey"] != "sticker" || normalized.Payload["quantity"] != float64(3) {
		t.Fatalf("payload = %#v", normalized.Payload)
	}
	if !normalized.OccurredAt.Equal(occurredAt) || normalized.Metadata == nil || len(normalized.Metadata) != 0 {
		t.Fatalf("times/metadata = %#v %#v", normalized.OccurredAt, normalized.Metadata)
	}
	key, err := CustomGoalEventKey(normalized)
	if err != nil || !strings.HasPrefix(key, "goals-custom:") || !strings.HasSuffix(key, ":goal.item.added") {
		t.Fatalf("event key = %q err=%v", key, err)
	}
	otherChannel := base
	otherChannel.ChannelID = "456"
	other, err := NormalizeCustomGoalContribution(otherChannel)
	if err != nil || other.SourceEventID == normalized.SourceEventID {
		t.Fatalf("channel must scope sourceEventId: %#v err=%v", other, err)
	}
	otherItem := base
	otherItem.ItemKey = "other"
	otherItem.Quantity = 2
	otherNormalized, err := NormalizeCustomGoalContribution(otherItem)
	if err != nil || otherNormalized.SourceEventID != normalized.SourceEventID {
		t.Fatalf("item/quantity must not change sourceEventId: %v", err)
	}
	multibyte := base
	multibyte.ReceiptIdentity = "scope:ñandú-😀-receipt"
	first, err := NormalizeCustomGoalContribution(multibyte)
	if err != nil {
		t.Fatalf("multibyte receipt error: %v", err)
	}
	second, err := NormalizeCustomGoalContribution(multibyte)
	if err != nil || first.SourceEventID != second.SourceEventID || !utf8.ValidString(first.SourceEventID) {
		t.Fatalf("multibyte receipt hash unstable: %#v %#v err=%v", first, second, err)
	}
	// 1000 UTF-8 bytes are allowed; more are rejected without UTF-16 emulation.
	exact := base
	exact.ReceiptIdentity = strings.Repeat("a", 1000)
	if _, err := NormalizeCustomGoalContribution(exact); err != nil {
		t.Fatalf("1000 byte receipt rejected: %v", err)
	}
	tooLong := base
	tooLong.ReceiptIdentity = strings.Repeat("a", 1001)
	if _, err := NormalizeCustomGoalContribution(tooLong); err == nil {
		t.Fatal("1001 byte receipt must be rejected")
	}
	emojiLong := base
	emojiLong.ReceiptIdentity = strings.Repeat("😀", 251) // 1004 UTF-8 bytes
	if _, err := NormalizeCustomGoalContribution(emojiLong); err == nil {
		t.Fatal("over-1000-byte multibyte receipt must be rejected")
	}
	emojiFits := base
	emojiFits.ReceiptIdentity = strings.Repeat("😀", 250) // 1000 UTF-8 bytes
	if _, err := NormalizeCustomGoalContribution(emojiFits); err != nil {
		t.Fatalf("1000-byte emoji receipt rejected: %v", err)
	}
	invalid := []CustomGoalContribution{
		{ChannelID: "bad-channel", ReceiptIdentity: "r", ItemKey: "sticker", Quantity: 1, OccurredAt: occurredAt},
		{ChannelID: "123", ReceiptIdentity: "", ItemKey: "sticker", Quantity: 1, OccurredAt: occurredAt},
		{ChannelID: "123", ReceiptIdentity: string([]byte{0xff}), ItemKey: "sticker", Quantity: 1, OccurredAt: occurredAt},
		{ChannelID: "123", ReceiptIdentity: "r", ItemKey: "invalid-key", Quantity: 1, OccurredAt: occurredAt},
		{ChannelID: "123", ReceiptIdentity: "r", ItemKey: "sticker", Quantity: 0, OccurredAt: occurredAt},
		{ChannelID: "123", ReceiptIdentity: "r", ItemKey: "sticker", Quantity: 1_000_000_001, OccurredAt: occurredAt},
		{ChannelID: "123", ReceiptIdentity: "r", ItemKey: "sticker", Quantity: 1},
	}
	for i, input := range invalid {
		if _, err := NormalizeCustomGoalContribution(input); err == nil {
			t.Fatalf("invalid case %d must fail", i)
		}
	}
}
