package tts

import (
	"context"
	"errors"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/doc"
	"dimacron/internal/platform"
)

type fakePolarSender struct {
	got      platform.AIUsage
	calls    int
	delivery platform.Delivery
	err      error
}

func (f *fakePolarSender) SendAIUsage(_ context.Context, usage platform.AIUsage) (platform.Delivery, error) {
	f.calls++
	f.got = usage
	return f.delivery, f.err
}

type namedUsageMap map[string]any

func TestSendUsagePreservesStoredCountsAndMergesReceipt(t *testing.T) {
	sender := &fakePolarSender{delivery: platform.Delivery{Recorded: true}}
	receipt := namedUsageMap{"voice": "gojo", "model": "fish-audio/drama-3"}
	usage := map[string]any{
		"requestId":    "request-real",
		"source":       "chat",
		"provider":     "fish",
		"quantity":     int64(32),
		"unit":         "characters",
		"resourceType": "speech",
		"resourceId":   "speech-real",
		"receipt":      receipt,
	}
	event := UsageEvent{
		CustomerID: "customer-tts-usage",
		ChannelID:  "900000777",
		EntryID:    "entry-real",
		Provider:   "fish",
		Credits:    48,
		Characters: 32,
		Usage:      usage,
	}

	delivery, err := SendUsage(context.Background(), sender, event, 0.00008)
	if err != nil {
		t.Fatalf("SendUsage error: %v", err)
	}
	if !delivery.Recorded || sender.calls != 1 {
		t.Fatalf("delivery = %+v calls = %d", delivery, sender.calls)
	}
	got := sender.got
	if got.CustomerID != "customer-tts-usage" || got.ChannelID != "900000777" || got.EntryID != "entry-real" {
		t.Fatalf("identity fields = %+v", got)
	}
	if got.Reason != "tts_fish" {
		t.Fatalf("reason = %q, want tts_fish", got.Reason)
	}
	if got.ProviderCostUSD == nil || *got.ProviderCostUSD != 0.00008 {
		t.Fatalf("provider cost = %v, want 0.00008 USD", got.ProviderCostUSD)
	}
	if got.Credits != 48 {
		t.Fatalf("credits = %d, want fixed 48", got.Credits)
	}
	if got.Characters == nil || *got.Characters != 32 {
		t.Fatalf("characters = %v, want stored 32", got.Characters)
	}
	gotReceipt, ok := got.Usage["receipt"].(map[string]any)
	if !ok {
		t.Fatalf("receipt type = %T", got.Usage["receipt"])
	}
	if gotReceipt["voice"] != "gojo" || gotReceipt["model"] != "fish-audio/drama-3" || gotReceipt["costUsd"] != 0.00008 {
		t.Fatalf("receipt = %+v", gotReceipt)
	}
	if got.Usage["quantity"] != int64(32) || got.Usage["unit"] != "characters" || got.Usage["source"] != "chat" {
		t.Fatalf("usage context changed: %+v", got.Usage)
	}
	if _, mutated := receipt["costUsd"]; mutated {
		t.Fatalf("original stored receipt was mutated: %+v", receipt)
	}
	originalReceipt, ok := usage["receipt"].(namedUsageMap)
	if !ok || originalReceipt["costUsd"] != nil {
		t.Fatalf("stored usage receipt was rewritten: %+v", usage["receipt"])
	}
}

func TestSendUsagePreservesMongoV2BSONDReceiptDetails(t *testing.T) {
	sender := &fakePolarSender{delivery: platform.Delivery{Recorded: true}}
	receipt := bson.D{
		{Key: "voice", Value: "Voix-é-語-😀"},
		{Key: "model", Value: "fish-audio/drama-3"},
		{Key: "actor", Value: bson.D{
			{Key: "id", Value: "123456789"},
			{Key: "login", Value: "viewer_1"},
			{Key: "name", Value: "Zoë 日本語 😀"},
		}},
	}
	usage := map[string]any{
		"requestId":    "request-bson",
		"source":       "chat",
		"provider":     "fish",
		"quantity":     int32(32),
		"unit":         "characters",
		"resourceType": "speech",
		"resourceId":   "speech-bson",
		"receipt":      receipt,
	}
	event := UsageEvent{
		CustomerID: "customer-tts-usage",
		ChannelID:  "900000777",
		EntryID:    "entry-bson",
		Provider:   "fish",
		Credits:    48,
		Characters: 32,
		Usage:      usage,
	}

	delivery, err := SendUsage(context.Background(), sender, event, 0.00041)
	if err != nil || !delivery.Recorded || sender.calls != 1 {
		t.Fatalf("delivery = %+v err = %v calls = %d", delivery, err, sender.calls)
	}
	gotReceipt, ok := sender.got.Usage["receipt"].(map[string]any)
	if !ok {
		t.Fatalf("receipt type = %T", sender.got.Usage["receipt"])
	}
	if gotReceipt["voice"] != "Voix-é-語-😀" || gotReceipt["model"] != "fish-audio/drama-3" || gotReceipt["costUsd"] != 0.00041 {
		t.Fatalf("receipt details = %+v", gotReceipt)
	}
	if got := doc.String(gotReceipt, "actor.id"); got != "123456789" {
		t.Fatalf("actor id = %q", got)
	}
	if got := doc.String(gotReceipt, "actor.login"); got != "viewer_1" {
		t.Fatalf("actor login = %q", got)
	}
	if got := doc.String(gotReceipt, "actor.name"); got != "Zoë 日本語 😀" {
		t.Fatalf("actor name = %q", got)
	}
	if len(receipt) != 3 {
		t.Fatalf("original stored receipt mutated: %+v", receipt)
	}
	for _, elem := range receipt {
		if elem.Key == "costUsd" {
			t.Fatalf("original stored receipt gained costUsd: %+v", receipt)
		}
	}
}

func TestSendUsageCreatesReceiptWhenAbsentAndReturnsProviderError(t *testing.T) {
	sender := &fakePolarSender{delivery: platform.Delivery{Recorded: false, Queued: true, Message: "Polar down"}}
	event := UsageEvent{
		CustomerID: "customer",
		ChannelID:  "42",
		EntryID:    "entry",
		Provider:   "kokoro",
		Credits:    7,
		Characters: 100,
		Usage:      map[string]any{"source": "chat"},
	}
	delivery, err := SendUsage(context.Background(), sender, event, 0)
	if err != nil || !delivery.Queued || delivery.Recorded {
		t.Fatalf("delivery = %+v err = %v", delivery, err)
	}
	if sender.got.Reason != "tts_kokoro" {
		t.Fatalf("reason = %q", sender.got.Reason)
	}
	if sender.got.ProviderCostUSD == nil || *sender.got.ProviderCostUSD != 0 {
		t.Fatalf("zero provider cost = %v", sender.got.ProviderCostUSD)
	}
	receipt, ok := sender.got.Usage["receipt"].(map[string]any)
	if !ok || len(receipt) != 1 || receipt["costUsd"] != 0.0 {
		t.Fatalf("receipt = %+v", sender.got.Usage["receipt"])
	}

	sender.err = errors.New("boom")
	if _, err := SendUsage(context.Background(), sender, event, 0.1); err == nil || err.Error() != "boom" {
		t.Fatalf("error = %v, want boom", err)
	}
}
