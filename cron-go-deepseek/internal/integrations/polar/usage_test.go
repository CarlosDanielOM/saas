package polar

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/platform"
	"dimacron/internal/wire"
)

type decodedIngestRequest struct {
	Events []struct {
		Name       string         `json:"name"`
		CustomerID string         `json:"customer_id"`
		ExternalID string         `json:"external_id"`
		Metadata   map[string]any `json:"metadata"`
	} `json:"events"`
}

func okIngest(response string) func(httpCall) (int, string, error) {
	return func(call httpCall) (int, string, error) {
		var request decodedIngestRequest
		if err := json.Unmarshal(call.Body, &request); err != nil {
			return 500, "", err
		}
		return 200, response, nil
	}
}

func decodeMap(t *testing.T, raw string) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("decode %q: %v", raw, err)
	}
	return out
}

func queueEntries(t *testing.T, redisClient *fakeRedis, key string) []map[string]any {
	t.Helper()
	redisClient.mu.Lock()
	raw := append([]string(nil), redisClient.lists[key]...)
	redisClient.mu.Unlock()
	out := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		out = append(out, decodeMap(t, item))
	}
	return out
}

func receiptEntries(t *testing.T, redisClient *fakeRedis) []map[string]any {
	t.Helper()
	return queueEntries(t, redisClient, receiptQueueKey)
}

func seedAICredits(t *testing.T, redisClient *fakeRedis, channel string, balance, used float64) {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"version":   creditsCacheSchemaV3,
		"available": true,
		"balance":   balance,
		"used":      used,
		"status":    "available",
	})
	if err != nil {
		t.Fatalf("marshal credits: %v", err)
	}
	redisClient.mu.Lock()
	redisClient.strings["twitch:"+channel+":ai:credits"] = string(body)
	redisClient.mu.Unlock()
}

func creditsState(t *testing.T, redisClient *fakeRedis, channel string) map[string]any {
	t.Helper()
	redisClient.mu.Lock()
	raw, ok := redisClient.strings["twitch:"+channel+":ai:credits"]
	redisClient.mu.Unlock()
	if !ok {
		t.Fatalf("credits key for channel %q missing", channel)
	}
	return decodeMap(t, raw)
}

func assertCredits(t *testing.T, redisClient *fakeRedis, channel string, balance, used float64) {
	t.Helper()
	state := creditsState(t, redisClient, channel)
	if state["balance"] != balance || state["used"] != used {
		t.Fatalf("credits = %#v, want balance %v used %v", state, balance, used)
	}
}

func boolPtr(value bool) *bool { return &value }

func TestSendAIUsageFixedVoiceMetadataReceiptAndDebit(t *testing.T) {
	env, redisClient, httpClient, _, logger := defaultTestEnv()
	seedAICredits(t, redisClient, "channel", 1000, 0)
	httpClient.setHandler(okIngest(`{"inserted":1,"duplicates":0}`))
	client := New(env)
	cost := 0.00041
	characters := int64(32)
	delivery, err := client.SendAIUsage(context.Background(), platform.AIUsage{
		CustomerID:      "customer",
		ChannelID:       "channel",
		EntryID:         "entry-1",
		Reason:          "tts_fish",
		ProviderCostUSD: &cost,
		Credits:         48,
		Characters:      &characters,
		Usage: map[string]any{
			"requestId":    "request-é🎮",
			"source":       "chat-command-é🎮",
			"provider":     "fish",
			"resourceType": "speech",
			"resourceId":   "speech-ñ1",
			"receipt": map[string]any{
				"voice":   "voz-ñ🎮",
				"model":   "fish-audio/drama-3",
				"costUsd": 0.00041,
			},
		},
	})
	if err != nil {
		t.Fatalf("SendAIUsage error: %v", err)
	}
	if !delivery.Recorded || delivery.Queued || delivery.Message != "" {
		t.Fatalf("delivery = %+v", delivery)
	}

	calls := httpClient.recorded()
	if len(calls) != 1 {
		t.Fatalf("HTTP calls = %d, want 1", len(calls))
	}
	call := calls[0]
	if call.Method != "POST" || call.URL != "http://polar.test/v1/events/ingest" {
		t.Fatalf("request = %s %s", call.Method, call.URL)
	}
	if call.Auth != "Bearer test-token" || call.ContentType != "application/json" || call.Accept != "application/json" {
		t.Fatalf("headers = auth %q content-type %q accept %q", call.Auth, call.ContentType, call.Accept)
	}
	if !utf8.Valid(call.Body) {
		t.Fatalf("ingest body is not valid UTF-8: %q", call.Body)
	}
	var request decodedIngestRequest
	if err := json.Unmarshal(call.Body, &request); err != nil {
		t.Fatalf("decode request: %v", err)
	}
	if len(request.Events) != 1 {
		t.Fatalf("events = %d", len(request.Events))
	}
	event := request.Events[0]
	if event.Name != "ai_usage" || event.CustomerID != "customer" || event.ExternalID != "entry-1" {
		t.Fatalf("event envelope = %+v", event)
	}
	expected := map[string]any{
		"_cost":           map[string]any{"amount": 0.041, "currency": "usd"},
		"cost":            0.00041,
		"credits":         float64(48),
		"currency":        "usd",
		"reason":          "tts_fish",
		"characters":      float64(32),
		"schema_version":  float64(1),
		"pricing_version": "legacy-polar-math-v1",
		"entry_id":        "entry-1",
		"request_id":      "request-é🎮",
		"entry_kind":      "usage",
		"category":        "tts",
		"operation":       "synthesize",
		"usage_source":    "chat-command-é🎮",
		"provider":        "fish",
		"channel_id":      "channel",
		"quantity":        float64(32),
		"unit":            "characters",
		"resource_type":   "speech",
		"resource_id":     "speech-ñ1",
	}
	if !reflect.DeepEqual(event.Metadata, expected) {
		t.Fatalf("metadata = %#v\nwant %#v", event.Metadata, expected)
	}
	if _, hasModel := event.Metadata["model"]; hasModel {
		t.Fatalf("voice metadata must not include model: %#v", event.Metadata)
	}

	receipts := receiptEntries(t, redisClient)
	if len(receipts) != 1 {
		t.Fatalf("receipts = %d", len(receipts))
	}
	receipt := receipts[0]
	if receipt["channelID"] != "channel" || receipt["customerId"] != "customer" || receipt["id"] != "entry-1" {
		t.Fatalf("receipt identity = %#v", receipt)
	}
	if receipt["credits"] != float64(48) || receipt["costUsd"] != 0.00041 {
		t.Fatalf("receipt accounting = %#v", receipt)
	}
	if receipt["model"] != "fish-audio/drama-3" || receipt["voice"] != "voz-ñ🎮" || receipt["source"] != "chat-command-é🎮" {
		t.Fatalf("receipt details = %#v", receipt)
	}
	if receipt["adjustmentType"] != nil {
		t.Fatalf("unexpected adjustmentType on receipt: %#v", receipt)
	}
	if _, exists := receipt["actorId"]; exists {
		t.Fatalf("unexpected actor on receipt: %#v", receipt)
	}
	if receipt["enqueuedAt"] != "2026-12-17T12:00:00.000Z" || receipt["occurredAt"] != "2026-12-17T12:00:00.000Z" {
		t.Fatalf("receipt timestamps = %#v", receipt)
	}

	sum := sha256.Sum256([]byte("entry-1"))
	markerKey := "twitch:channel:ai:usage-local:" + hex.EncodeToString(sum[:])
	if len(redisClient.evalCalls) != 1 {
		t.Fatalf("eval calls = %d, want 1", len(redisClient.evalCalls))
	}
	eval := redisClient.evalCalls[0]
	if eval.Keys[0] != "twitch:channel:ai:credits" || eval.Keys[1] != "twitch:channel:ai:exhaust" ||
		eval.Keys[2] != "channel:ai:exhaust" || eval.Keys[3] != markerKey {
		t.Fatalf("debit keys = %#v", eval.Keys)
	}
	wantArgs := []any{"48", "2026-12-17T12:00:00.000Z", "3", "2678400", "1"}
	if !reflect.DeepEqual(eval.Args, wantArgs) {
		t.Fatalf("debit args = %#v, want %#v", eval.Args, wantArgs)
	}
	if redisClient.strings[markerKey] != "1" {
		t.Fatalf("marker not written")
	}
	assertCredits(t, redisClient, "channel", 952, 48)
	if _, exists := redisClient.strings[ingestLockPrefix+"channel"]; exists {
		t.Fatalf("ingest lock not released")
	}
	if _, exists := redisClient.lists[aiUsageQueueKey("channel")]; exists {
		t.Fatalf("channel queue not trimmed after successful flush")
	}
	if len(logger.entries) != 0 {
		t.Fatalf("unexpected logs: %#v", logger.entries)
	}
}

func TestSendAIUsageBSONDReceiptFromMongoPreservesDetails(t *testing.T) {
	env, redisClient, httpClient, _, logger := defaultTestEnv()
	seedAICredits(t, redisClient, "channel", 1000, 0)
	httpClient.setHandler(okIngest(`{"inserted":1,"duplicates":0}`))
	client := New(env)
	cost := 0.00041
	characters := int64(32)
	delivery, err := client.SendAIUsage(context.Background(), platform.AIUsage{
		CustomerID:      "customer",
		ChannelID:       "channel",
		EntryID:         "entry-bson",
		Reason:          "tts_fish",
		ProviderCostUSD: &cost,
		Credits:         48,
		Characters:      &characters,
		Usage: map[string]any{
			"requestId":    "request-bson",
			"source":       "chat",
			"provider":     "fish",
			"resourceType": "speech",
			"resourceId":   "speech-bson",
			"receipt": bson.D{
				{Key: "voice", Value: "Voix-é-語-😀"},
				{Key: "model", Value: "fish-audio/drama-3"},
				{Key: "costUsd", Value: 0.00041},
				{Key: "actor", Value: bson.D{
					{Key: "id", Value: "123456789"},
					{Key: "login", Value: "viewer_1"},
					{Key: "name", Value: "Zoë 日本語 😀"},
				}},
			},
		},
	})
	if err != nil || !delivery.Recorded || delivery.Queued || delivery.Message != "" {
		t.Fatalf("delivery = %+v err = %v", delivery, err)
	}
	calls := httpClient.recorded()
	if len(calls) != 1 || !utf8.Valid(calls[0].Body) {
		t.Fatalf("calls = %d body valid UTF-8 = %v", len(calls), len(calls) == 1 && utf8.Valid(calls[0].Body))
	}
	var request decodedIngestRequest
	if err := json.Unmarshal(calls[0].Body, &request); err != nil {
		t.Fatalf("decode request: %v", err)
	}
	if len(request.Events) != 1 {
		t.Fatalf("events = %d", len(request.Events))
	}
	metadata := request.Events[0].Metadata
	if metadata["cost"] != 0.00041 || metadata["_cost"].(map[string]any)["amount"] != 0.041 ||
		metadata["credits"] != float64(48) || metadata["reason"] != "tts_fish" {
		t.Fatalf("metadata accounting = %#v", metadata)
	}
	if _, hasModel := metadata["model"]; hasModel {
		t.Fatalf("voice metadata must not include model: %#v", metadata)
	}
	receipts := receiptEntries(t, redisClient)
	if len(receipts) != 1 {
		t.Fatalf("receipts = %d", len(receipts))
	}
	receipt := receipts[0]
	if receipt["voice"] != "Voix-é-語-😀" || receipt["model"] != "fish-audio/drama-3" ||
		receipt["actorId"] != "123456789" || receipt["actorLogin"] != "viewer_1" || receipt["actorName"] != "Zoë 日本語 😀" {
		t.Fatalf("receipt details = %#v", receipt)
	}
	if receipt["costUsd"] != 0.00041 || receipt["credits"] != float64(48) {
		t.Fatalf("receipt accounting = %#v", receipt)
	}
	if len(logger.entries) != 0 {
		t.Fatalf("unexpected logs: %#v", logger.entries)
	}
}

func TestSendAIUsageLLMMetadata(t *testing.T) {
	env, redisClient, httpClient, _, _ := defaultTestEnv()
	seedAICredits(t, redisClient, "channel", 500, 0)
	httpClient.setHandler(okIngest(`{"inserted":1,"duplicates":0}`))
	client := New(env)
	cost := 0.001234
	delivery, err := client.SendAIUsage(context.Background(), platform.AIUsage{
		CustomerID:      "customer",
		ChannelID:       "channel",
		EntryID:         "entry-llm",
		Reason:          "messages",
		ProviderCostUSD: &cost,
		LLM: &platform.LLMUsage{
			Model:            "openai/test:model",
			PromptTokens:     10,
			CompletionTokens: 5,
			TotalTokens:      15,
		},
	})
	if err != nil || !delivery.Recorded {
		t.Fatalf("delivery=%+v err=%v", delivery, err)
	}
	calls := httpClient.recorded()
	var request decodedIngestRequest
	if err := json.Unmarshal(calls[0].Body, &request); err != nil {
		t.Fatalf("decode: %v", err)
	}
	metadata := request.Events[0].Metadata
	expectedLLM := map[string]any{
		"vendor":       "openai",
		"model":        "test",
		"inputTokens":  float64(10),
		"outputTokens": float64(5),
		"totalTokens":  float64(15),
	}
	if !reflect.DeepEqual(metadata["_llm"], expectedLLM) {
		t.Fatalf("_llm = %#v, want %#v", metadata["_llm"], expectedLLM)
	}
	if !reflect.DeepEqual(metadata["_cost"], map[string]any{"amount": 0.1234, "currency": "usd"}) {
		t.Fatalf("_cost = %#v", metadata["_cost"])
	}
	if metadata["cost"] != 0.001234 || metadata["credits"] != float64(124) {
		t.Fatalf("accounting = %#v", metadata)
	}
	if metadata["entry_kind"] != "usage" || metadata["category"] != "ai_chat" ||
		metadata["operation"] != "message" || metadata["usage_source"] != "chat" ||
		metadata["provider"] != "openrouter" || metadata["model"] != "openai/test:model" ||
		metadata["quantity"] != float64(15) || metadata["unit"] != "tokens" {
		t.Fatalf("usage metadata = %#v", metadata)
	}
	receipts := receiptEntries(t, redisClient)
	if len(receipts) != 1 || receipts[0]["costUsd"] != 0.001234 || receipts[0]["model"] != "openai/test:model" {
		t.Fatalf("receipt = %#v", receipts)
	}
	if redisClient.evalCalls[0].Args[0] != "124" {
		t.Fatalf("debit args = %#v", redisClient.evalCalls[0].Args)
	}
	assertCredits(t, redisClient, "channel", 376, 124)
}

func TestAIUsageAccountingPrecisionAndGenericBranch(t *testing.T) {
	llm := &platform.LLMUsage{Model: "openai/test", PromptTokens: 1, TotalTokens: 1}
	precise := 0.000000123456
	metadata := buildAccountingMetadata(platform.AIUsage{ProviderCostUSD: &precise, LLM: llm, Reason: "messages"})
	if metadata["cost"] != 0.000000123456 {
		t.Fatalf("precise cost = %v", metadata["cost"])
	}
	if metadata["_cost"].(map[string]any)["amount"] != 0.0000123456 || metadata["credits"] != int64(1) {
		t.Fatalf("precise accounting = %#v", metadata)
	}

	tiny := 4e-11
	metadata = buildAccountingMetadata(platform.AIUsage{ProviderCostUSD: &tiny, LLM: llm, Reason: "messages"})
	if metadata["cost"] != 4e-11 || metadata["_cost"].(map[string]any)["amount"] != 4e-9 {
		t.Fatalf("tiny accounting = %#v", metadata)
	}

	ttsCost := 0.0004123456789
	metadata = buildAccountingMetadata(platform.AIUsage{ProviderCostUSD: &ttsCost, Credits: 48, Reason: "tts_fish"})
	if metadata["cost"] != 0.0004123456789 || metadata["_cost"].(map[string]any)["amount"] != 0.04123457 {
		t.Fatalf("tts accounting = %#v", metadata)
	}
	if _, exists := metadata["characters"]; exists {
		t.Fatalf("nil characters should be omitted: %#v", metadata)
	}

	generic := buildAccountingMetadata(platform.AIUsage{Credits: 1, Reason: "mcp_tool"})
	if _, exists := generic["_cost"]; exists {
		t.Fatalf("generic must not include _cost: %#v", generic)
	}
	if generic["cost"] != 0.00001 || generic["credits"] != int64(1) {
		t.Fatalf("generic accounting = %#v", generic)
	}

	grant := buildAccountingMetadata(platform.AIUsage{Credits: -25000, Reason: "Free benefits"})
	if _, exists := grant["_cost"]; exists {
		t.Fatalf("grant must not include _cost: %#v", grant)
	}
	if grant["cost"] != -0.25 || grant["credits"] != int64(-25000) {
		t.Fatalf("grant accounting = %#v", grant)
	}
}

func TestSendAIUsageDurableQueueFlushAndOutage(t *testing.T) {
	env, redisClient, httpClient, _, _ := defaultTestEnv()
	seedAICredits(t, redisClient, "channel", 500, 0)
	httpClient.setHandler(func(call httpCall) (int, string, error) {
		return 503, "down", nil
	})
	client := New(env)
	cost := 0.00041
	characters := int64(32)
	usage := platform.AIUsage{
		CustomerID:      "customer",
		ChannelID:       "channel",
		EntryID:         "entry-outage",
		Reason:          "tts_fish",
		ProviderCostUSD: &cost,
		Credits:         48,
		Characters:      &characters,
	}
	delivery, err := client.SendAIUsage(context.Background(), usage)
	if err != nil {
		t.Fatalf("SendAIUsage error: %v", err)
	}
	if delivery.Recorded || !delivery.Queued || delivery.Message == "" {
		t.Fatalf("outage delivery = %+v", delivery)
	}
	queued := queueEntries(t, redisClient, aiUsageQueueKey("channel"))
	if len(queued) != 1 {
		t.Fatalf("queued events = %d", len(queued))
	}
	if queued[0]["externalId"] != "entry-outage" || queued[0]["customerId"] != "customer" || queued[0]["name"] != "ai_usage" {
		t.Fatalf("queued event = %#v", queued[0])
	}
	metadata := queued[0]["metadata"].(map[string]any)
	if metadata["credits"] != float64(48) || metadata["_cost"].(map[string]any)["amount"] != 0.041 {
		t.Fatalf("queued metadata = %#v", metadata)
	}
	if len(receiptEntries(t, redisClient)) != 1 {
		t.Fatalf("receipt should be projected once while event waits")
	}
	if len(redisClient.evalCalls) != 1 {
		t.Fatalf("local debit calls = %d", len(redisClient.evalCalls))
	}
	assertCredits(t, redisClient, "channel", 452, 48)
	if _, exists := redisClient.strings[ingestLockPrefix+"channel"]; exists {
		t.Fatalf("lock left behind after failed flush")
	}

	httpClient.setHandler(okIngest(`{"inserted":1,"duplicates":0}`))
	flushed, err := client.FlushAIUsage(context.Background(), "channel")
	if err != nil || !flushed.Recorded || flushed.Queued {
		t.Fatalf("flush = %+v err=%v", flushed, err)
	}
	if _, exists := redisClient.lists[aiUsageQueueKey("channel")]; exists {
		t.Fatalf("queue not empty after flush")
	}
	if len(receiptEntries(t, redisClient)) != 1 {
		t.Fatalf("flush must not project a second receipt")
	}
	if len(redisClient.evalCalls) != 1 {
		t.Fatalf("flush must not debit again")
	}
	assertCredits(t, redisClient, "channel", 452, 48)
	calls := httpClient.recorded()
	if len(calls) != 2 {
		t.Fatalf("ingest attempts = %d, want 2", len(calls))
	}
	var request decodedIngestRequest
	if err := json.Unmarshal(calls[1].Body, &request); err != nil {
		t.Fatalf("decode second flush: %v", err)
	}
	if len(request.Events) != 1 || request.Events[0].ExternalID != "entry-outage" {
		t.Fatalf("replayed event = %#v", request)
	}
	if request.Events[0].Metadata["cost"] != 0.00041 || request.Events[0].Metadata["credits"] != float64(48) {
		t.Fatalf("replayed metadata changed: %#v", request.Events[0].Metadata)
	}
	if _, exists := redisClient.strings[ingestLockPrefix+"channel"]; exists {
		t.Fatalf("ingest lock not released after flush")
	}
}

func TestSendAIUsageIncompleteIngestKeepsQueue(t *testing.T) {
	env, redisClient, httpClient, _, logger := defaultTestEnv()
	httpClient.setHandler(okIngest(`{"inserted":0,"duplicates":0}`))
	client := New(env)
	cost := 0.00041
	delivery, err := client.SendAIUsage(context.Background(), platform.AIUsage{
		CustomerID:      "customer",
		ChannelID:       "channel",
		EntryID:         "entry-incomplete",
		Reason:          "tts_fish",
		ProviderCostUSD: &cost,
		Credits:         48,
	})
	if err != nil {
		t.Fatalf("error: %v", err)
	}
	if delivery.Recorded || !delivery.Queued || delivery.Message != "PolarSH ingest incomplete" {
		t.Fatalf("delivery = %+v", delivery)
	}
	if entries := queueEntries(t, redisClient, aiUsageQueueKey("channel")); len(entries) != 1 {
		t.Fatalf("queue must stay intact, got %d", len(entries))
	}
	if len(logger.entries) == 0 || logger.entries[0].Fields["error"] != "PolarSH ingest incomplete" {
		t.Fatalf("expected incomplete ingest log, got %#v", logger.entries)
	}
}

func TestFlushAIUsageMigratesLegacyStringQueue(t *testing.T) {
	env, redisClient, httpClient, _, _ := defaultTestEnv()
	httpClient.setHandler(okIngest(`{"inserted":1,"duplicates":0}`))
	legacy := `[{"name":"ai_usage","customerId":"customer","externalId":"legacy-entry","metadata":{"credits":12,"cost":0.00001,"reason":"messages","schema_version":1}}]`
	redisClient.strings[aiUsageQueueKey("channel")] = legacy
	client := New(env)
	delivery, err := client.FlushAIUsage(context.Background(), "channel")
	if err != nil || !delivery.Recorded {
		t.Fatalf("flush = %+v err=%v", delivery, err)
	}
	if _, exists := redisClient.strings[aiUsageQueueKey("channel")]; exists {
		t.Fatalf("legacy string key was not deleted")
	}
	if _, exists := redisClient.lists[aiUsageQueueKey("channel")]; exists {
		t.Fatalf("legacy event should be trimmed after flush")
	}
	calls := httpClient.recorded()
	if len(calls) != 1 {
		t.Fatalf("HTTP calls = %d", len(calls))
	}
	var request decodedIngestRequest
	if err := json.Unmarshal(calls[0].Body, &request); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(request.Events) != 1 || request.Events[0].ExternalID != "legacy-entry" {
		t.Fatalf("migrated event = %#v", request)
	}
	if request.Events[0].Metadata["credits"] != float64(12) {
		t.Fatalf("metadata lost during migration: %#v", request.Events[0].Metadata)
	}
}

func TestIngestLockContentionQueuesWithoutTouchingForeignLock(t *testing.T) {
	env, redisClient, httpClient, clock, _ := defaultTestEnv()
	lockKey := ingestLockPrefix + "channel"
	redisClient.strings[lockKey] = "other-token"
	client := New(env)
	cost := 0.00041
	delivery, err := client.SendAIUsage(context.Background(), platform.AIUsage{
		CustomerID:      "customer",
		ChannelID:       "channel",
		EntryID:         "entry-locked",
		Reason:          "tts_fish",
		ProviderCostUSD: &cost,
		Credits:         48,
	})
	if err != nil {
		t.Fatalf("error: %v", err)
	}
	if !delivery.Recorded || delivery.Message != "queued (flush in progress)" {
		t.Fatalf("delivery = %+v", delivery)
	}
	if len(httpClient.recorded()) != 0 {
		t.Fatalf("no HTTP request should be made while lock is held")
	}
	if redisClient.strings[lockKey] != "other-token" {
		t.Fatalf("foreign lock changed to %q", redisClient.strings[lockKey])
	}
	if len(queueEntries(t, redisClient, aiUsageQueueKey("channel"))) != 1 {
		t.Fatalf("event was not queued")
	}
	if len(clock.sleeps) == 0 {
		t.Fatalf("expected retry sleeps while acquiring the lock")
	}
	if entries := receiptEntries(t, redisClient); len(entries) != 1 {
		t.Fatalf("receipt was not projected")
	}

	flushed, err := client.FlushAIUsage(context.Background(), "channel")
	if err != nil {
		t.Fatalf("flush error: %v", err)
	}
	if flushed.Recorded || flushed.Message != "Polar flush already in progress" {
		t.Fatalf("flush delivery = %+v", flushed)
	}
	if redisClient.strings[lockKey] != "other-token" {
		t.Fatalf("foreign lock changed during flush refusal")
	}
}

func TestSendAIUsageNegativeGrantDoesNotDebit(t *testing.T) {
	env, redisClient, httpClient, _, _ := defaultTestEnv()
	httpClient.setHandler(okIngest(`{"inserted":1,"duplicates":0}`))
	client := New(env)
	delivery, err := client.SendAIUsage(context.Background(), platform.AIUsage{
		CustomerID: "customer",
		ChannelID:  "channel",
		EntryID:    "grant-entry",
		Reason:     "Free benefits",
		Credits:    -25000,
	})
	if err != nil || !delivery.Recorded {
		t.Fatalf("delivery=%+v err=%v", delivery, err)
	}
	if len(redisClient.evalCalls) != 0 {
		t.Fatalf("negative grant must not call local debit")
	}
	calls := httpClient.recorded()
	var request decodedIngestRequest
	if err := json.Unmarshal(calls[0].Body, &request); err != nil {
		t.Fatalf("decode: %v", err)
	}
	metadata := request.Events[0].Metadata
	if metadata["cost"] != -0.25 || metadata["credits"] != float64(-25000) {
		t.Fatalf("grant accounting = %#v", metadata)
	}
	if metadata["entry_kind"] != "adjustment" || metadata["category"] != "credit_adjustment" ||
		metadata["operation"] != "grant" || metadata["usage_source"] != "activation" ||
		metadata["provider"] != "polar" {
		t.Fatalf("grant usage metadata = %#v", metadata)
	}
	receipts := receiptEntries(t, redisClient)
	if len(receipts) != 1 || receipts[0]["adjustmentType"] != "activation" {
		t.Fatalf("grant receipt = %#v", receipts)
	}
}

func TestGrantAIUsageMetadataReceiptAndValidation(t *testing.T) {
	env, redisClient, httpClient, _, _ := defaultTestEnv()
	httpClient.setHandler(okIngest(`{"inserted":1,"duplicates":0}`))
	client := New(env)
	delivery, err := client.GrantAIUsage(context.Background(), AIGrant{
		CustomerID: "customer",
		ChannelID:  "channel",
		Credits:    5000,
		Reason:     "free_monthly_credit_reset",
		ExternalID: "free-credit-reset-user-2026-09-07",
		Source:     "free_credit_reset_worker",
		AdminLogin: "free-credit-reset-worker",
	})
	if err != nil || !delivery.Recorded {
		t.Fatalf("delivery=%+v err=%v", delivery, err)
	}
	calls := httpClient.recorded()
	var request decodedIngestRequest
	if err := json.Unmarshal(calls[0].Body, &request); err != nil {
		t.Fatalf("decode: %v", err)
	}
	event := request.Events[0]
	if event.ExternalID != "free-credit-reset-user-2026-09-07" || event.CustomerID != "customer" {
		t.Fatalf("grant envelope = %#v", event)
	}
	metadata := event.Metadata
	if metadata["credits"] != float64(-5000) || metadata["cost"] != float64(0) {
		t.Fatalf("grant accounting = %#v", metadata)
	}
	if _, hasCost := metadata["_cost"]; hasCost {
		t.Fatalf("grant must not include _cost: %#v", metadata)
	}
	if metadata["entry_kind"] != "adjustment" || metadata["category"] != "credit_adjustment" ||
		metadata["operation"] != "grant" || metadata["usage_source"] != "free_credit_reset_worker" ||
		metadata["provider"] != "polar" || metadata["source"] != "free_credit_reset_worker" ||
		metadata["adminLogin"] != "free-credit-reset-worker" {
		t.Fatalf("grant metadata = %#v", metadata)
	}
	if len(redisClient.evalCalls) != 0 {
		t.Fatalf("grant must not debit local balance")
	}
	receipts := receiptEntries(t, redisClient)
	if len(receipts) != 1 || receipts[0]["adjustmentType"] != "monthly_reset" || receipts[0]["credits"] != float64(-5000) {
		t.Fatalf("grant receipt = %#v", receipts)
	}

	missing, _ := client.GrantAIUsage(context.Background(), AIGrant{Credits: 10})
	if missing.Recorded || missing.Message != "customerId is required" {
		t.Fatalf("missing customer delivery = %+v", missing)
	}
	zero, _ := client.GrantAIUsage(context.Background(), AIGrant{CustomerID: "c", Credits: 0})
	if zero.Recorded || zero.Message != "credits must be a positive number" {
		t.Fatalf("zero credits delivery = %+v", zero)
	}
}

func TestAIUsageChargeCreditsFalseKeepsCostAndZeroesCredits(t *testing.T) {
	llm := &platform.LLMUsage{Model: "openai/test", PromptTokens: 1, TotalTokens: 1}
	cost := 0.002
	metadata := buildAccountingMetadata(platform.AIUsage{
		ProviderCostUSD: &cost,
		Credits:         200,
		LLM:             llm,
		Reason:          "contextual_moderation",
		ChargeCredits:   boolPtr(false),
	})
	if metadata["cost"] != 0.002 || metadata["credits"] != int64(0) {
		t.Fatalf("included LLM accounting = %#v", metadata)
	}
	if !reflect.DeepEqual(metadata["_cost"], map[string]any{"amount": 0.2, "currency": "usd"}) {
		t.Fatalf("included LLM _cost = %#v", metadata["_cost"])
	}
	if _, exists := metadata["_llm"]; !exists {
		t.Fatalf("included LLM metadata must keep _llm: %#v", metadata)
	}

	characters := int64(12)
	tts := buildAccountingMetadata(platform.AIUsage{
		ProviderCostUSD: &cost,
		Credits:         48,
		Characters:      &characters,
		Reason:          "tts_fish",
		ChargeCredits:   boolPtr(false),
	})
	if tts["cost"] != 0.002 || tts["credits"] != int64(0) || tts["characters"] != int64(12) {
		t.Fatalf("included TTS accounting = %#v", tts)
	}
	if !reflect.DeepEqual(tts["_cost"], map[string]any{"amount": 0.2, "currency": "usd"}) {
		t.Fatalf("included TTS _cost = %#v", tts["_cost"])
	}

	generic := buildAccountingMetadata(platform.AIUsage{
		Credits:       125,
		Reason:        "mcp_tool",
		ChargeCredits: boolPtr(false),
	})
	if generic["cost"] != 0.00125 || generic["credits"] != int64(0) {
		t.Fatalf("included generic accounting = %#v", generic)
	}
	if _, exists := generic["_cost"]; exists {
		t.Fatalf("generic must not include _cost: %#v", generic)
	}

	charged := buildAccountingMetadata(platform.AIUsage{
		ProviderCostUSD: &cost,
		Credits:         48,
		Reason:          "tts_fish",
		ChargeCredits:   boolPtr(true),
	})
	if charged["credits"] != int64(48) {
		t.Fatalf("charged accounting = %#v", charged)
	}
	def := buildAccountingMetadata(platform.AIUsage{
		ProviderCostUSD: &cost,
		Credits:         48,
		Reason:          "tts_fish",
	})
	if def["credits"] != int64(48) {
		t.Fatalf("default chargeCredits accounting = %#v", def)
	}
}

func TestSendAIUsageModeDefaultsAndChannelRequirement(t *testing.T) {
	env, redisClient, httpClient, _, _ := defaultTestEnv()
	client := New(env)
	for _, mode := range []string{"", "batch", "cache"} {
		delivery, err := client.SendAIUsage(context.Background(), platform.AIUsage{
			CustomerID: "customer",
			Mode:       mode,
			Credits:    1,
			Reason:     "mcp_tool",
		})
		if err != nil || delivery.Recorded || delivery.Queued || delivery.Message != "channelID is required for batch/cache modes" {
			t.Fatalf("mode %q delivery = %+v err=%v", mode, delivery, err)
		}
	}
	if len(httpClient.recorded()) != 0 || len(redisClient.evalCalls) != 0 || len(receiptEntries(t, redisClient)) != 0 {
		t.Fatalf("invalid mode call had side effects")
	}
}

func TestSendAIUsageImmediateFailureDoesNotQueueDebitOrReceipt(t *testing.T) {
	usage := platform.AIUsage{
		CustomerID: "customer",
		ChannelID:  "channel",
		EntryID:    "clip-immediate",
		Reason:     "vod_clip_recommendation",
		Credits:    125,
		Mode:       "immediate",
		Usage: map[string]any{
			"requestId":    "clip-immediate",
			"category":     "clip_recommendation",
			"operation":    "analyze_vod",
			"source":       "clip_recommendation",
			"provider":     "openrouter",
			"resourceType": "vod_analysis",
			"resourceId":   "clip-immediate",
		},
	}
	for _, tc := range []struct {
		name    string
		handler func(httpCall) (int, string, error)
		message string
	}{
		{name: "http error", handler: func(httpCall) (int, string, error) { return 503, "down", nil }, message: "Polar API error 503"},
		{name: "incomplete ingest", handler: okIngest(`{"inserted":0,"duplicates":0}`), message: "PolarSH ingest incomplete"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, redisClient, httpClient, _, _ := defaultTestEnv()
			seedAICredits(t, redisClient, "channel", 500, 0)
			httpClient.setHandler(tc.handler)
			client := New(env)
			delivery, err := client.SendAIUsage(context.Background(), usage)
			if err != nil {
				t.Fatalf("SendAIUsage error: %v", err)
			}
			if delivery.Recorded || delivery.Queued || delivery.Message != tc.message {
				t.Fatalf("failed immediate delivery = %+v", delivery)
			}
			if len(httpClient.recorded()) != 1 {
				t.Fatalf("HTTP calls = %d, want 1", len(httpClient.recorded()))
			}
			if _, exists := redisClient.lists[aiUsageQueueKey("channel")]; exists {
				t.Fatalf("immediate failure must not queue")
			}
			if len(redisClient.evalCalls) != 0 || len(receiptEntries(t, redisClient)) != 0 {
				t.Fatalf("immediate failure must not debit or receipt: eval=%d receipts=%d",
					len(redisClient.evalCalls), len(receiptEntries(t, redisClient)))
			}
			sum := sha256.Sum256([]byte(usage.EntryID))
			if _, exists := redisClient.strings["twitch:channel:ai:usage-local:"+hex.EncodeToString(sum[:])]; exists {
				t.Fatalf("immediate failure wrote debit marker")
			}
			assertCredits(t, redisClient, "channel", 500, 0)

			httpClient.setHandler(okIngest(`{"inserted":1,"duplicates":0}`))
			delivery, err = client.SendAIUsage(context.Background(), usage)
			if err != nil || !delivery.Recorded || delivery.Queued || delivery.Message != "" {
				t.Fatalf("successful immediate delivery = %+v err=%v", delivery, err)
			}
			if len(httpClient.recorded()) != 2 {
				t.Fatalf("HTTP calls after retry = %d, want 2", len(httpClient.recorded()))
			}
			if _, exists := redisClient.lists[aiUsageQueueKey("channel")]; exists {
				t.Fatalf("immediate success must not leave queue")
			}
			if len(redisClient.evalCalls) != 1 {
				t.Fatalf("local debit calls = %d, want 1", len(redisClient.evalCalls))
			}
			assertCredits(t, redisClient, "channel", 375, 125)
			receipts := receiptEntries(t, redisClient)
			if len(receipts) != 1 || receipts[0]["id"] != "clip-immediate" || receipts[0]["credits"] != float64(125) {
				t.Fatalf("immediate receipt = %#v", receipts)
			}
			var request decodedIngestRequest
			if err := json.Unmarshal(httpClient.recorded()[1].Body, &request); err != nil {
				t.Fatalf("decode ingest: %v", err)
			}
			metadata := request.Events[0].Metadata
			if metadata["cost"] != 0.00125 || metadata["credits"] != float64(125) {
				t.Fatalf("immediate metadata = %#v", metadata)
			}
			if _, exists := metadata["_cost"]; exists {
				t.Fatalf("generic metadata must not include _cost: %#v", metadata)
			}
		})
	}
}

func TestSendAIUsageImmediateWithoutChannelDoesNotProject(t *testing.T) {
	env, redisClient, httpClient, _, _ := defaultTestEnv()
	httpClient.setHandler(okIngest(`{"inserted":1,"duplicates":0}`))
	client := New(env)
	cost := 0.00008
	characters := int64(4)
	delivery, err := client.SendAIUsage(context.Background(), platform.AIUsage{
		CustomerID:      "customer",
		EntryID:         "immediate-no-channel",
		Reason:          "tts_kokoro",
		ProviderCostUSD: &cost,
		Credits:         4,
		Characters:      &characters,
		Mode:            "immediate",
	})
	if err != nil || !delivery.Recorded || delivery.Queued || delivery.Message != "" {
		t.Fatalf("delivery = %+v err=%v", delivery, err)
	}
	if len(httpClient.recorded()) != 1 {
		t.Fatalf("HTTP calls = %d, want 1", len(httpClient.recorded()))
	}
	if len(redisClient.evalCalls) != 0 || len(receiptEntries(t, redisClient)) != 0 {
		t.Fatalf("no channel must not project: eval=%d receipts=%d", len(redisClient.evalCalls), len(receiptEntries(t, redisClient)))
	}
	if _, exists := redisClient.lists[aiUsageQueueKey("")]; exists {
		t.Fatalf("immediate mode must not queue")
	}
}

func TestSendAIUsageCacheModerationChargeCreditsFalse(t *testing.T) {
	env, redisClient, httpClient, clock, _ := defaultTestEnv()
	seedAICredits(t, redisClient, "channel", 500, 0)
	client := New(env)
	cost := 0.000155
	source := "moderación-é"
	model := "openrouter/模型:tag"
	resourceID := "msg-é🎮"
	usage := platform.AIUsage{
		CustomerID:      "customer",
		ChannelID:       "channel",
		EntryID:         "moderation:dec-included",
		Reason:          "contextual_moderation",
		ProviderCostUSD: &cost,
		Credits:         0,
		LLM: &platform.LLMUsage{
			Model:        model,
			PromptTokens: 150,
			TotalTokens:  150,
		},
		Usage: map[string]any{
			"requestId":    "request-é",
			"category":     "other",
			"operation":    "contextual_moderation",
			"source":       source,
			"provider":     "openrouter",
			"resourceType": "llm_generation",
			"resourceId":   resourceID,
			"receipt": map[string]any{
				"actor":   map[string]any{"id": "42", "login": "Viewer_Name", "name": "Ñandú🎮"},
				"costUsd": cost,
			},
		},
		Mode:          "cache",
		ChargeCredits: boolPtr(false),
	}
	delivery, err := client.SendAIUsage(context.Background(), usage)
	if err != nil || delivery.Recorded || !delivery.Queued || delivery.Message != "" {
		t.Fatalf("cache delivery = %+v err=%v", delivery, err)
	}
	if len(httpClient.recorded()) != 0 {
		t.Fatalf("cache mode must not flush immediately: HTTP calls = %d", len(httpClient.recorded()))
	}
	queueKey := aiUsageQueueKey("channel")
	redisClient.mu.Lock()
	rawQueued := append([]string(nil), redisClient.lists[queueKey]...)
	redisClient.mu.Unlock()
	if len(rawQueued) != 1 || !utf8.ValidString(rawQueued[0]) {
		t.Fatalf("queued cache event = %#v", rawQueued)
	}
	queued := queueEntries(t, redisClient, queueKey)
	expected := map[string]any{
		"_cost":           map[string]any{"amount": 0.0155, "currency": "usd"},
		"_llm":            map[string]any{"vendor": "openrouter", "model": "模型", "inputTokens": float64(150), "outputTokens": float64(0), "totalTokens": float64(150)},
		"cost":            0.000155,
		"credits":         float64(0),
		"currency":        "usd",
		"reason":          "contextual_moderation",
		"schema_version":  float64(1),
		"pricing_version": "legacy-polar-math-v1",
		"entry_id":        "moderation:dec-included",
		"request_id":      "request-é",
		"entry_kind":      "usage",
		"category":        "other",
		"operation":       "contextual_moderation",
		"usage_source":    source,
		"provider":        "openrouter",
		"model":           model,
		"channel_id":      "channel",
		"quantity":        float64(150),
		"unit":            "tokens",
		"resource_type":   "llm_generation",
		"resource_id":     resourceID,
	}
	if !reflect.DeepEqual(queued[0]["metadata"], expected) {
		t.Fatalf("cache metadata = %#v\nwant %#v", queued[0]["metadata"], expected)
	}
	if queued[0]["externalId"] != "moderation:dec-included" || queued[0]["customerId"] != "customer" || queued[0]["name"] != "ai_usage" {
		t.Fatalf("cache event envelope = %#v", queued[0])
	}
	receipts := receiptEntries(t, redisClient)
	if len(receipts) != 1 {
		t.Fatalf("receipts = %d", len(receipts))
	}
	receipt := receipts[0]
	if receipt["id"] != "moderation:dec-included" || receipt["credits"] != float64(0) || receipt["costUsd"] != 0.000155 {
		t.Fatalf("included receipt accounting = %#v", receipt)
	}
	if receipt["actorId"] != "42" || receipt["actorLogin"] != "viewer_name" || receipt["actorName"] != "Ñandú🎮" {
		t.Fatalf("included receipt actor = %#v", receipt)
	}
	if receipt["source"] != source || receipt["model"] != model || receipt["resourceId"] != resourceID ||
		receipt["requestId"] != "request-é" || receipt["unit"] != "tokens" || receipt["quantity"] != float64(150) {
		t.Fatalf("included receipt details = %#v", receipt)
	}
	if receipt["occurredAt"] != wire.FormatISO(clock.now) || receipt["enqueuedAt"] != wire.FormatISO(clock.now) || receipt["adjustmentType"] != nil {
		t.Fatalf("included receipt timestamps = %#v", receipt)
	}
	if len(redisClient.evalCalls) != 0 {
		t.Fatalf("chargeCredits:false must not debit: eval calls = %d", len(redisClient.evalCalls))
	}
	sum := sha256.Sum256([]byte("moderation:dec-included"))
	if _, exists := redisClient.strings["twitch:channel:ai:usage-local:"+hex.EncodeToString(sum[:])]; exists {
		t.Fatalf("chargeCredits:false wrote debit marker")
	}
	assertCredits(t, redisClient, "channel", 500, 0)

	httpClient.setHandler(okIngest(`{"inserted":1,"duplicates":0}`))
	flushed, err := client.FlushAIUsage(context.Background(), "channel")
	if err != nil || !flushed.Recorded || flushed.Queued || flushed.Message != "" {
		t.Fatalf("cache flush = %+v err=%v", flushed, err)
	}
	calls := httpClient.recorded()
	if len(calls) != 1 {
		t.Fatalf("flush HTTP calls = %d, want 1", len(calls))
	}
	var request decodedIngestRequest
	if err := json.Unmarshal(calls[0].Body, &request); err != nil {
		t.Fatalf("decode flush: %v", err)
	}
	if len(request.Events) != 1 || !reflect.DeepEqual(request.Events[0].Metadata, expected) {
		t.Fatalf("flushed event = %#v", request.Events)
	}
	if _, exists := redisClient.lists[queueKey]; exists {
		t.Fatalf("cache queue not empty after flush")
	}
	if len(redisClient.evalCalls) != 0 || len(receiptEntries(t, redisClient)) != 1 {
		t.Fatalf("flush must not debit or duplicate receipt: eval=%d receipts=%d",
			len(redisClient.evalCalls), len(receiptEntries(t, redisClient)))
	}
	assertCredits(t, redisClient, "channel", 500, 0)
}

func TestSendAIUsageCacheChargedLLMComputesAndDebitsCredits(t *testing.T) {
	env, redisClient, httpClient, _, _ := defaultTestEnv()
	seedAICredits(t, redisClient, "channel", 500, 0)
	client := New(env)
	cost := 0.0000155
	delivery, err := client.SendAIUsage(context.Background(), platform.AIUsage{
		CustomerID:      "customer",
		ChannelID:       "channel",
		EntryID:         "moderation:dec-charged",
		Reason:          "contextual_moderation",
		ProviderCostUSD: &cost,
		Credits:         999,
		LLM: &platform.LLMUsage{
			Model:        "openai/gpt-6-luna-decisions",
			PromptTokens: 150,
			TotalTokens:  150,
		},
		Usage: map[string]any{
			"requestId":    "dec-charged",
			"category":     "other",
			"operation":    "contextual_moderation",
			"source":       "moderation",
			"provider":     "openrouter",
			"resourceType": "llm_generation",
			"resourceId":   "msg",
			"receipt":      map[string]any{"costUsd": 0.000155},
		},
		Mode: "cache",
	})
	if err != nil || delivery.Recorded || !delivery.Queued {
		t.Fatalf("delivery = %+v err=%v", delivery, err)
	}
	if len(httpClient.recorded()) != 0 {
		t.Fatalf("cache mode must not flush")
	}
	// 2 credits from cost 0.0000155 USD: 0.00155 cents x 1000 = 1.55 -> ceil 2.
	queued := queueEntries(t, redisClient, aiUsageQueueKey("channel"))
	metadata := queued[0]["metadata"].(map[string]any)
	if metadata["cost"] != 0.0000155 || metadata["credits"] != float64(2) {
		t.Fatalf("charged LLM metadata = %#v", metadata)
	}
	if !reflect.DeepEqual(metadata["_cost"], map[string]any{"amount": 0.00155, "currency": "usd"}) {
		t.Fatalf("charged LLM _cost = %#v", metadata["_cost"])
	}
	if len(redisClient.evalCalls) != 1 || len(receiptEntries(t, redisClient)) != 1 {
		t.Fatalf("charged cache projection eval=%d receipts=%d", len(redisClient.evalCalls), len(receiptEntries(t, redisClient)))
	}
	assertCredits(t, redisClient, "channel", 498, 2)
	receipt := receiptEntries(t, redisClient)[0]
	if receipt["credits"] != float64(2) || receipt["costUsd"] != 0.000155 {
		t.Fatalf("charged receipt = %#v", receipt)
	}
}

func TestSendAIUsageDuplicateEntryDebitsOnce(t *testing.T) {
	env, redisClient, httpClient, _, _ := defaultTestEnv()
	seedAICredits(t, redisClient, "channel", 500, 0)
	httpClient.setHandler(okIngest(`{"inserted":1,"duplicates":0}`))
	client := New(env)
	cost := 0.001234
	usage := platform.AIUsage{
		CustomerID:      "customer",
		ChannelID:       "channel",
		EntryID:         "dedupe-entry",
		Reason:          "messages",
		ProviderCostUSD: &cost,
		LLM:             &platform.LLMUsage{Model: "openai/test", PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15},
		Mode:            "batch",
	}
	for attempt := 0; attempt < 2; attempt++ {
		delivery, err := client.SendAIUsage(context.Background(), usage)
		if err != nil || !delivery.Recorded || delivery.Queued {
			t.Fatalf("attempt %d delivery = %+v err=%v", attempt, delivery, err)
		}
	}
	if len(httpClient.recorded()) != 2 {
		t.Fatalf("HTTP attempts = %d, want 2", len(httpClient.recorded()))
	}
	if len(redisClient.evalCalls) != 2 {
		t.Fatalf("eval calls = %d, want 2", len(redisClient.evalCalls))
	}
	if len(receiptEntries(t, redisClient)) != 2 {
		t.Fatalf("receipts = %d, want 2", len(receiptEntries(t, redisClient)))
	}
	assertCredits(t, redisClient, "channel", 376, 124)
	sum := sha256.Sum256([]byte("dedupe-entry"))
	if redisClient.strings["twitch:channel:ai:usage-local:"+hex.EncodeToString(sum[:])] != "1" {
		t.Fatalf("debit marker missing")
	}
}

func TestBuildQueuedReceiptActorUTF8AndAdjustment(t *testing.T) {
	longName := strings.Repeat("😀", 70) + "\x00\x07"
	nameWithSpaces := "  " + longName + "  "
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	cost := 0.0003
	context := usageContext{
		entryID:    "entry-r",
		requestID:  "request-r",
		entryKind:  "adjustment",
		category:   "bogus",
		operation:  "grant",
		source:     "free_credit_reset_worker",
		provider:   "polar",
		model:      "queue-model",
		quantity:   nil,
		unit:       "characters",
		resourceID: "speech-1",
		receipt: map[string]any{
			"actor":   map[string]any{"id": "42", "login": "Viewer_Name", "name": nameWithSpaces},
			"voice":   "gojo",
			"model":   "receipt-model",
			"source":  "redemption",
			"costUsd": 0.0003,
		},
	}
	document := buildQueuedReceipt(context, "channel", "customer", 48, &cost, now)
	if document == nil {
		t.Fatal("receipt nil")
	}
	if document["adjustmentType"] != "monthly_reset" || document["category"] != "uncategorized" {
		t.Fatalf("classification = %#v", document)
	}
	if document["source"] != "redemption" || document["receiptSource"] != "redemption" {
		t.Fatalf("source fields = %#v", document)
	}
	if document["model"] != "queue-model" || document["voice"] != "gojo" || document["costUsd"] != 0.0003 {
		t.Fatalf("receipt details = %#v", document)
	}
	if document["actorId"] != "42" || document["actorLogin"] != "viewer_name" {
		t.Fatalf("actor identity = %#v", document)
	}
	actorName, ok := document["actorName"].(string)
	if !ok || !utf8.ValidString(actorName) || utf8.RuneCountInString(actorName) != 64 {
		t.Fatalf("actorName = %q (runes %d)", actorName, utf8.RuneCountInString(actorName))
	}
	if document["unit"] != "characters" || document["resourceId"] != "speech-1" {
		t.Fatalf("raw fields = %#v", document)
	}

	// Invalid actor fields are dropped; missing fields become explicit nulls.
	empty := buildQueuedReceipt(usageContext{
		entryID:   "entry-x",
		requestID: "request-x",
		entryKind: "usage",
		category:  "tts",
		operation: "synthesize",
		source:    "tts_queue",
		provider:  "fish",
		receipt: map[string]any{
			"actor": map[string]any{"id": "abc", "login": "Bad-Login", "name": "\x01 \x02"},
		},
	}, "channel", "customer", 1, nil, now)
	if empty == nil {
		t.Fatal("empty receipt nil")
	}
	if empty["quantity"] != nil || empty["unit"] != nil || empty["model"] != nil || empty["adjustmentType"] != nil {
		t.Fatalf("expected null fields: %#v", empty)
	}
	for _, key := range []string{"actorId", "actorLogin", "actorName", "voice", "costUsd", "receiptSource"} {
		if _, exists := empty[key]; exists {
			t.Fatalf("%s should be omitted: %#v", key, empty)
		}
	}
	if buildQueuedReceipt(usageContext{entryKind: "usage"}, "", "customer", 1, nil, now) != nil {
		t.Fatal("receipt without channel must be nil")
	}
}

func TestSafeErrorTextKeepsValidUTF8AndHidesAPIBody(t *testing.T) {
	long := strings.Repeat("é", 400)
	got := safeErrorText(errors.New(long))
	if !utf8.ValidString(got) || len(got) != 512 || !strings.HasPrefix(long, got) {
		t.Fatalf("truncated multibyte error = %q (bytes %d)", got, len(got))
	}
	if short := safeErrorText(errors.New("short")); short != "short" {
		t.Fatalf("short error = %q", short)
	}
	if api := safeErrorText(&APIError{Status: 503, Body: "secret-body"}); api != "Polar API error 503" {
		t.Fatalf("API error text = %q", api)
	}
}
