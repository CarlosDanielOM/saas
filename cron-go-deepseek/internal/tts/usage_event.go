package tts

import (
	"context"
	"reflect"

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
	if existing, ok := stringMap(event.Usage["receipt"]); ok {
		for key, value := range existing {
			receipt[key] = value
		}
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

// stringMap copies any Go map with string keys (including bson.M decoded from
// MongoDB) into a plain map used for the persisted usage context.
func stringMap(value any) (map[string]any, bool) {
	if value == nil {
		return nil, false
	}
	if direct, ok := value.(map[string]any); ok {
		return direct, true
	}
	rv := reflect.ValueOf(value)
	if rv.Kind() != reflect.Map || rv.Type().Key().Kind() != reflect.String {
		return nil, false
	}
	out := make(map[string]any, rv.Len())
	iter := rv.MapRange()
	for iter.Next() {
		out[iter.Key().String()] = iter.Value().Interface()
	}
	return out, true
}
