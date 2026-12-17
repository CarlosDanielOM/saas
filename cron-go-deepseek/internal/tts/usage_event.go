package tts

import (
	"context"

	"dimacron/internal/doc"
	"dimacron/internal/platform"
)

// UsageEvent is one voice line's ai_usage event data before the provider cost
// is attached.
type UsageEvent struct {
	CustomerID string
	ChannelID  string
	EntryID    string
	Provider   string
	Credits    int64
	Characters int64
	Usage      map[string]any
}

// AIUsageSender is the narrow Polar surface used to send a voice usage event.
type AIUsageSender interface {
	SendAIUsage(context.Context, platform.AIUsage) (platform.Delivery, error)
}

// SendUsage sends one voice line's ai_usage event: the provider cost stays in
// USD in `cost` and cents in `_cost`, while `credits` is the fixed streamer
// price already stored on the pending row. The receipt gets the same provider
// cost and keeps every other stored detail (voice, model, requester).
func SendUsage(ctx context.Context, polar AIUsageSender, event UsageEvent, costUSD float64) (platform.Delivery, error) {
	usage := make(map[string]any, len(event.Usage)+1)
	for key, value := range event.Usage {
		usage[key] = value
	}
	receipt := map[string]any{}
	// Stored usage rows come back from mongo-driver v2 with nested documents as
	// bson.D; doc.Map accepts those as well as plain and named string maps.
	for key, value := range doc.Map(event.Usage["receipt"]) {
		receipt[key] = value
	}
	receipt["costUsd"] = costUSD
	usage["receipt"] = receipt

	providerCost := costUSD
	characters := event.Characters
	return polar.SendAIUsage(ctx, platform.AIUsage{
		CustomerID:      event.CustomerID,
		ChannelID:       event.ChannelID,
		EntryID:         event.EntryID,
		Reason:          "tts_" + event.Provider,
		ProviderCostUSD: &providerCost,
		Credits:         event.Credits,
		Characters:      &characters,
		Usage:           usage,
	})
}
