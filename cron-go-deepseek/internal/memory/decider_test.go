package memory

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"strings"
	"testing"

	"dimacron/internal/platform"
)

type fakeDecisionStore struct {
	account        *StreamerAccount
	personality    map[string]any
	accountErr     error
	personalityErr error
}

func (f *fakeDecisionStore) GetStreamerAccount(context.Context, string) (*StreamerAccount, error) {
	return f.account, f.accountErr
}

func (f *fakeDecisionStore) FindPersonality(context.Context, string) (map[string]any, error) {
	return f.personality, f.personalityErr
}

func testSummaryContext() *StreamSummaryContext {
	return &StreamSummaryContext{
		ChannelID: "ch-ñ",
		Session: SessionSummary{
			ID:              "session-1",
			StreamID:        "stream-ñ",
			Channel:         "Canal🎬",
			Status:          "offline",
			StartedAt:       "2026-06-07T18:00:00.000Z",
			EndedAt:         "2026-06-07T22:30:00.000Z",
			DurationMinutes: 270,
			AverageViewers:  142,
			PeakViewers:     318,
			Follows:         12,
			Subs:            4,
			Bits:            850,
			Donations:       25,
		},
		Snapshots:           []SnapshotSummary{{CapturedAt: "2026-06-07T18:30:00.000Z", Viewers: 95, Title: "Título 🎬", GameName: "Juego"}},
		SampledChatMessages: []SampledChatMessage{{Username: "vista_ñ", Message: strings.Repeat("hola café 🎬 ", 12), Timestamp: 1749320400}},
		ExistingMemories:    []ExistingMemorySummary{{MemoryID: "m1", Status: "confirmed", Type: "preference", Confidence: 0.9, Summary: "Café ☕", Content: "Prefiere café ☕"}},
		ArchivedMemories:    []ExistingMemorySummary{},
		Language:            "es",
	}
}

func TestGenerateStreamSummarySuccessAndBilling(t *testing.T) {
	responseContent := `{"summary":{"headline":"Resumen 🎬","recap":"Recap ñ","highlights":["Uno ☕","Dos"]},"actions":[{"action":"create","type":"channel_lore","targetMemoryId":"","summary":"Café ☕","content":"Tradición 🎬","confidence":0.9,"risk":"low","reason":"repetido","evidence":["chat"]}]}`
	responsePayload, _ := json.Marshal(map[string]any{
		"choices": []any{map[string]any{"message": map[string]any{"content": responseContent}}},
		"usage": map[string]any{
			"prompt_tokens":     100,
			"completion_tokens": 50,
			"total_tokens":      150,
			"cost":              0.00041,
			"cost_details": map[string]any{
				"upstream_inference_prompt_cost":      0.0003,
				"upstream_inference_completions_cost": 0.00011,
			},
		},
	})
	requests := 0
	doer := platform.DoerFunc(func(req *http.Request) (*http.Response, error) {
		requests++
		if req.URL.String() != OpenRouterChatURL || req.Method != http.MethodPost {
			t.Fatalf("unexpected request %s %s", req.Method, req.URL)
		}
		if !strings.HasPrefix(req.Header.Get("Authorization"), "Bearer test-key") {
			t.Fatalf("authorization = %q", req.Header.Get("Authorization"))
		}
		body := readRequestBody(t, req)
		if body["model"] != BackgroundModelPro || body["max_tokens"] != float64(ProSummaryMaxTokens) {
			t.Fatalf("model/max_tokens = %#v / %#v", body["model"], body["max_tokens"])
		}
		if body["user"] != "ch-ñ" {
			t.Fatalf("user = %#v", body["user"])
		}
		messages, _ := body["messages"].([]any)
		if len(messages) != 2 {
			t.Fatalf("messages = %#v", body["messages"])
		}
		system := docString(messages[0], "content")
		if !strings.Contains(system, "Spanish") || !strings.Contains(system, "Café ☕") {
			t.Fatalf("system prompt missing language/memory: %s", system)
		}
		userPayload := docString(messages[1], "content")
		var user map[string]any
		if err := json.Unmarshal([]byte(userPayload), &user); err != nil {
			t.Fatalf("user payload invalid: %v", err)
		}
		if user["channelID"] != "ch-ñ" || user["mode"] != "stream_offline" {
			t.Fatalf("user payload = %#v", user)
		}
		return jsonResponse(200, string(responsePayload)), nil
	})
	clock := newTestClock(testFixedTime())
	usageCalls := make([]platform.AIUsage, 0)
	decider := &Decider{
		store: &fakeDecisionStore{
			account: &StreamerAccount{ID: "ch-ñ", Name: "Canal🎬", PlanTier: "pro", PolarSHCustomerID: "cust-1"},
			personality: map[string]any{
				"activeProfileId": "p1",
				"personality":     "Eres amable",
				"profiles":        []any{map[string]any{"profileID": "p1", "personaMode": "original", "tonePreset": "balanced", "personality": "Eres amable 🎬"}},
			},
		},
		http:       doer,
		vars:       platform.MapVars{"OPENROUTER_API_KEY": "test-key"},
		clock:      clock,
		now:        clock.Now,
		maxActions: 24,
		SendUsage: func(_ context.Context, usage platform.AIUsage) error {
			usageCalls = append(usageCalls, usage)
			return nil
		},
	}
	result := decider.GenerateStreamSummaryDecision(context.Background(), testSummaryContext(), "stream_offline")
	if result.Error || result.Output == nil || result.Output.Summary.Headline != "Resumen 🎬" {
		t.Fatalf("result = %+v", result)
	}
	if requests != 1 {
		t.Fatalf("requests = %d", requests)
	}
	if result.Model != BackgroundModelPro || result.UsedFallback {
		t.Fatalf("model/fallback = %q %v", result.Model, result.UsedFallback)
	}
	if len(usageCalls) != 1 {
		t.Fatalf("usage calls = %d", len(usageCalls))
	}
	usage := usageCalls[0]
	if usage.CustomerID != "cust-1" || usage.ChannelID != "ch-ñ" || usage.Reason != "stream_summary" {
		t.Fatalf("usage identity = %+v", usage)
	}
	if usage.ProviderCostUSD == nil || math.Abs(*usage.ProviderCostUSD-0.00041) > 1e-12 {
		t.Fatalf("provider cost = %v", usage.ProviderCostUSD)
	}
	if usage.LLM == nil || usage.LLM.Model != BackgroundModelPro || usage.LLM.PromptTokens != 100 || usage.LLM.CompletionTokens != 50 || usage.LLM.TotalTokens != 150 {
		t.Fatalf("llm = %+v", usage.LLM)
	}
	if usage.Usage["requestId"] != "session-1" || usage.Usage["source"] != "stream_offline" || usage.Usage["provider"] != "openrouter" || usage.Usage["resourceType"] != "llm_generation" || usage.Usage["resourceId"] != "stream-ñ" {
		t.Fatalf("usage metadata = %#v", usage.Usage)
	}
	receipt, _ := usage.Usage["receipt"].(map[string]any)
	if receipt["costUsd"] == nil {
		t.Fatalf("receipt = %#v", usage.Usage["receipt"])
	}
	if cost, ok := jsonNumber(receipt["costUsd"]); !ok || math.Abs(cost-0.00041) > 1e-12 {
		t.Fatalf("receipt cost = %#v", receipt["costUsd"])
	}
}

func TestGenerateStreamSummaryRetriesAndCorrectionFallback(t *testing.T) {
	valid := `{"summary":{"headline":"ok","recap":"r","highlights":[]},"actions":[]}`
	responses := []struct {
		status int
		body   string
	}{
		{400, `{"error":{"message":"bad gateway upstream"}}`},
		{200, `{"choices":[{"message":{"content":"{\"summary\":{\"headline\":\"\",\"recap\":\"r\",\"highlights\":[]},\"actions\":[]}"}}]}`},
		{200, `{"choices":[{"message":{"content":"` + strings.ReplaceAll(valid, `"`, `\"`) + `"}}]}`},
	}
	call := 0
	doer := platform.DoerFunc(func(req *http.Request) (*http.Response, error) {
		index := call
		call++
		if index >= len(responses) {
			index = len(responses) - 1
		}
		if index == 2 {
			body := readRequestBody(t, req)
			messages := body["messages"].([]any)
			system := docString(messages[0], "content")
			if !strings.Contains(system, "CORRECTION FROM PREVIOUS ATTEMPT") {
				t.Fatalf("correction prompt missing: %s", system)
			}
		}
		return jsonResponse(responses[index].status, responses[index].body), nil
	})
	clock := newTestClock(testFixedTime())
	decider := &Decider{
		store: &fakeDecisionStore{account: &StreamerAccount{ID: "ch", PlanTier: "pro"}, personality: map[string]any{}},
		http:  doer,
		vars:  platform.MapVars{},
		clock: clock,
		now:   clock.Now,
	}
	result := decider.GenerateStreamSummaryDecision(context.Background(), testSummaryContext(), "stream_offline")
	if result.Error || result.UsedFallback != true || result.Model != BackgroundModelFallback {
		t.Fatalf("result = %+v", result)
	}
	if call != 3 {
		t.Fatalf("calls = %d", call)
	}
	if len(clock.sleeps) != 0 {
		t.Fatalf("http 400 should not retry inside fetch: sleeps=%v", clock.sleeps)
	}
}

func TestGenerateStreamSummaryRetriesRetryableStatus(t *testing.T) {
	valid := `{"summary":{"headline":"ok","recap":"r","highlights":[]},"actions":[]}`
	call := 0
	doer := platform.DoerFunc(func(req *http.Request) (*http.Response, error) {
		call++
		if call == 1 {
			return jsonResponse(503, `{"error":{"message":"busy"}}`), nil
		}
		return jsonResponse(200, `{"choices":[{"message":{"content":"`+strings.ReplaceAll(valid, `"`, `\"`)+`"}}]}`), nil
	})
	clock := newTestClock(testFixedTime())
	decider := &Decider{
		store: &fakeDecisionStore{account: &StreamerAccount{ID: "ch", PlanTier: "free"}, personality: map[string]any{}},
		http:  doer,
		vars:  platform.MapVars{},
		clock: clock,
		now:   clock.Now,
	}
	result := decider.GenerateStreamSummaryDecision(context.Background(), testSummaryContext(), "weekly_maintenance")
	if result.Error {
		t.Fatalf("result = %+v", result)
	}
	if call != 2 || len(clock.sleeps) != 1 || clock.sleeps[0].Seconds() != 15 {
		t.Fatalf("calls=%d sleeps=%v", call, clock.sleeps)
	}
}

func TestGenerateStreamSummaryProviderErrorsFallbackOutputMultibyte(t *testing.T) {
	doer := platform.DoerFunc(func(req *http.Request) (*http.Response, error) {
		return jsonResponse(400, `{"error":{"message":"provider exploded 💥"}}`), nil
	})
	clock := newTestClock(testFixedTime())
	decider := &Decider{
		store: &fakeDecisionStore{account: &StreamerAccount{ID: "ch", PlanTier: "free"}, personality: map[string]any{}},
		http:  doer,
		vars:  platform.MapVars{},
		clock: clock,
		now:   clock.Now,
	}
	summaryContext := testSummaryContext()
	result := decider.GenerateStreamSummaryDecision(context.Background(), summaryContext, "stream_offline")
	if !result.Error || result.Output == nil {
		t.Fatalf("result = %+v", result)
	}
	if !strings.Contains(result.Message, "Attempts: 1") {
		t.Fatalf("message = %q", result.Message)
	}
	if result.Output.Summary.Headline != "Stream summary for Canal🎬" {
		t.Fatalf("headline = %q", result.Output.Summary.Headline)
	}
	if len(result.Output.Summary.Highlights) != 3 {
		t.Fatalf("highlights = %+v", result.Output.Summary.Highlights)
	}
	started := result.Output.Summary.Highlights[2]
	if !strings.HasPrefix(started, "Chat sample started with vista_ñ: ") {
		t.Fatalf("chat highlight = %q", started)
	}
	if runeLen(started) > runeLen("Chat sample started with vista_ñ: ")+90 {
		t.Fatalf("chat highlight was not rune-limited: %q", started)
	}
	if strings.Contains(started, "\uFFFD") {
		t.Fatalf("multibyte rune split: %q", started)
	}
}

func TestGenerateStreamSummaryMalformedProviderJSON(t *testing.T) {
	doer := platform.DoerFunc(func(req *http.Request) (*http.Response, error) {
		return jsonResponse(200, `not json at all`), nil
	})
	clock := newTestClock(testFixedTime())
	decider := &Decider{
		store: &fakeDecisionStore{account: &StreamerAccount{ID: "ch", PlanTier: "free"}, personality: map[string]any{}},
		http:  doer,
		vars:  platform.MapVars{},
		clock: clock,
		now:   clock.Now,
	}
	result := decider.GenerateStreamSummaryDecision(context.Background(), testSummaryContext(), "stream_offline")
	if !result.Error || result.Output == nil || result.Message == "" {
		t.Fatalf("result = %+v", result)
	}
}

func docString(value any, path ...string) string {
	if object, ok := value.(map[string]any); ok {
		if text, ok := object[path[0]].(string); ok {
			return text
		}
	}
	return ""
}
