package polar

import (
	"context"
	"encoding/json"
	"math"
	"testing"

	"dimacron/internal/platform"
)

func TestFixedPriceAccountingFractionalIntegerAndInvalid(t *testing.T) {
	price := func(value float64) *float64 { return &value }
	for _, tc := range []struct {
		name       string
		priceCents *float64
		credits    int64
		wantCost   float64
		wantCredit int64
	}{
		{name: "fractional legacy", priceCents: price(2750.5 / 1000), credits: 2751, wantCost: 0.027505, wantCredit: 2751},
		{name: "integer multiple of 50", priceCents: price(2750.0 / 1000), credits: 2750, wantCost: 0.0275, wantCredit: 2750},
		{name: "integer fallback without exact price", credits: 2750, wantCost: 0.0275, wantCredit: 2750},
		{name: "NaN keeps integer fallback", priceCents: price(math.NaN()), credits: 2750, wantCost: 0.0275, wantCredit: 2750},
		{name: "positive infinity keeps integer fallback", priceCents: price(math.Inf(1)), credits: 2750, wantCost: 0.0275, wantCredit: 2750},
		{name: "negative infinity keeps integer fallback", priceCents: price(math.Inf(-1)), credits: 2750, wantCost: 0.0275, wantCredit: 2750},
	} {
		t.Run(tc.name, func(t *testing.T) {
			metadata := buildAccountingMetadata(platform.AIUsage{
				Reason:          "vod_clip_recommendation",
				Credits:         tc.credits,
				FixedPriceCents: tc.priceCents,
			})
			if metadata["cost"] != tc.wantCost || metadata["credits"] != tc.wantCredit ||
				metadata["currency"] != "usd" || metadata["reason"] != "vod_clip_recommendation" {
				t.Fatalf("metadata = %#v", metadata)
			}
			if _, exists := metadata["_cost"]; exists {
				t.Fatalf("fixed-price metadata must not include _cost: %#v", metadata)
			}
			if _, exists := metadata["_llm"]; exists {
				t.Fatalf("fixed-price metadata must not include _llm: %#v", metadata)
			}
		})
	}
}

func TestSendAIUsageImmediateFixedPriceFractionalCredits(t *testing.T) {
	env, redisClient, httpClient, _, _ := defaultTestEnv()
	seedAICredits(t, redisClient, "channel", 5000, 0)
	httpClient.setHandler(okIngest(`{"inserted":1,"duplicates":0}`))
	client := New(env)
	priceCents := 2750.5 / 1000
	delivery, err := client.SendAIUsage(context.Background(), platform.AIUsage{
		CustomerID:      "customer",
		ChannelID:       "channel",
		EntryID:         "clip-fractional",
		Reason:          "vod_clip_recommendation",
		Credits:         2751,
		FixedPriceCents: &priceCents,
		Mode:            "immediate",
		Usage: map[string]any{
			"requestId":    "clip-fractional",
			"category":     "clip_recommendation",
			"operation":    "analyze_vod",
			"source":       "clip_recommendation",
			"provider":     "openrouter",
			"resourceType": "vod_analysis",
			"resourceId":   "clip-fractional",
		},
	})
	if err != nil || !delivery.Recorded || delivery.Queued || delivery.Message != "" {
		t.Fatalf("delivery = %+v err=%v", delivery, err)
	}
	calls := httpClient.recorded()
	if len(calls) != 1 {
		t.Fatalf("HTTP calls = %d, want 1", len(calls))
	}
	var request decodedIngestRequest
	if err := json.Unmarshal(calls[0].Body, &request); err != nil {
		t.Fatalf("decode ingest: %v", err)
	}
	if len(request.Events) != 1 {
		t.Fatalf("events = %d", len(request.Events))
	}
	metadata := request.Events[0].Metadata
	if metadata["cost"] != 0.027505 || metadata["credits"] != float64(2751) {
		t.Fatalf("metadata accounting = %#v", metadata)
	}
	if _, exists := metadata["_cost"]; exists {
		t.Fatalf("fixed-price metadata must not include _cost: %#v", metadata)
	}
	if _, exists := metadata["_llm"]; exists {
		t.Fatalf("fixed-price metadata must not include _llm: %#v", metadata)
	}
	receipts := receiptEntries(t, redisClient)
	if len(receipts) != 1 || receipts[0]["id"] != "clip-fractional" || receipts[0]["credits"] != float64(2751) {
		t.Fatalf("receipt = %#v", receipts)
	}
	if _, exists := receipts[0]["costUsd"]; exists {
		t.Fatalf("fixed-price receipt must not invent a provider cost: %#v", receipts[0])
	}
	if len(redisClient.evalCalls) != 1 {
		t.Fatalf("local debit calls = %d, want 1", len(redisClient.evalCalls))
	}
	assertCredits(t, redisClient, "channel", 2249, 2751)
	if _, exists := redisClient.lists[aiUsageQueueKey("channel")]; exists {
		t.Fatalf("immediate mode must not leave a queue")
	}
}
