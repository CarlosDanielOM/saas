package commandai

import (
	"context"
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"
)

func TestExecuteAICommandPromptPersonalityBillingAndGrowth(t *testing.T) {
	h := newTestHarness()
	h.doer.responses = []fakeDoerResponse{{
		status: 200,
		body: h.providerJSON("Hola ñ😀 $100% *ok*", map[string]any{
			"prompt_tokens":     10,
			"completion_tokens": 5,
			"total_tokens":      15,
			"cost_details": map[string]any{
				"upstream_inference_prompt_cost":      0.01,
				"upstream_inference_completions_cost": 0.02,
			},
		}),
	}}
	service := h.service()
	response := service.ExecuteAICommand(context.Background(), h.streamer(), UserContext{Username: "Viewer", UserLevel: 5}, "hola ñ😀", "ast_parser", ExecuteOptions{})
	if response.Error || response.Message != `Hola ñ😀 \$100\% \*ok\*` {
		t.Fatalf("response = %+v", response)
	}
	if len(h.doer.requests) != 1 {
		t.Fatalf("provider calls = %d", len(h.doer.requests))
	}
	request := h.doer.requests[0]
	if request.URL.String() != OpenRouterChatURL || request.Method != "POST" {
		t.Fatalf("request = %s %s", request.Method, request.URL)
	}
	if request.Header.Get("Authorization") != "Bearer fixture-key" || request.Header.Get("X-OpenRouter-Title") != "DomDimaBot" {
		t.Fatalf("headers = %v", request.Header)
	}
	body := decodeRequestBody(t, h.doer.bodies[0])
	if body["model"] != ModelFree || body["max_tokens"].(float64) != 25000 || body["user"] != "ch1" {
		t.Fatalf("body basics = %#v", body)
	}
	if !hasToolName(body, "search") || !hasToolName(body, "AST_PARSER") || !hasToolName(body, "ast_docs") ||
		!hasToolName(body, "chat_summary") || !hasToolName(body, "stream_stats") ||
		!hasToolName(body, "recall_memory") || !hasToolName(body, "create_memory") || hasToolName(body, "code_execution") {
		t.Fatalf("tool definitions = %#v", body["tools"])
	}
	sessionID, _ := body["session_id"].(string)
	traceMap := toMap(body["trace"])
	traceID, _ := traceMap["trace_id"].(string)
	if sessionID == "" || traceID == "" || request.Header.Get("X-Trace-ID") != traceID {
		t.Fatalf("ids session=%q trace=%q header=%q", sessionID, traceID, request.Header.Get("X-Trace-ID"))
	}
	messages := toArray(body["messages"])
	if len(messages) < 3 {
		t.Fatalf("messages = %#v", messages)
	}
	systemMessage := toMap(messages[0])
	systemContent, _ := systemMessage["content"].(string)
	if !strings.Contains(systemContent, "You are a pirate. Answer briefly.") || !strings.Contains(systemContent, "# Actions and memory tools") {
		t.Fatalf("system prompt = %q", systemContent)
	}
	referenceMessage := toMap(messages[1])
	referenceContent, _ := referenceMessage["content"].(string)
	if !strings.Contains(referenceContent, "<stream-state>") || !strings.Contains(referenceContent, `{"isLive":false}`) {
		t.Fatalf("reference prompt = %q", referenceContent)
	}
	latestMessage := toMap(messages[len(messages)-1])
	latestContent, _ := latestMessage["content"].(string)
	var latest map[string]any
	if err := json.Unmarshal([]byte(latestContent), &latest); err != nil {
		t.Fatalf("latest content json: %v %q", err, latestContent)
	}
	if latest["username"] != "Viewer" || latest["badges"] != "" || latest["message"] != "hola ñ😀" {
		t.Fatalf("latest message = %#v", latest)
	}

	// Cache writes and usage hash.
	personalityRaw, ok := h.cache.values["twitch:ch1:chatbot:personality"]
	if !ok || !strings.Contains(personalityRaw, "pirate") || h.cache.ttls["twitch:ch1:chatbot:personality"] != PersonalityTTL {
		t.Fatalf("personality cache = %q ttl=%v", personalityRaw, h.cache.ttls["twitch:ch1:chatbot:personality"])
	}
	lastRaw, ok := h.cache.values["ch1:chatbot:response:last"]
	if !ok || h.cache.ttls["ch1:chatbot:response:last"] != LastResponseTTL {
		t.Fatalf("last response missing ttl=%v", h.cache.ttls["ch1:chatbot:response:last"])
	}
	var lastPayload map[string]any
	if err := json.Unmarshal([]byte(lastRaw), &lastPayload); err != nil {
		t.Fatalf("last response json: %v", err)
	}
	messageData := toMap(lastPayload["messageData"])
	if messageData["content"] != "Hola ñ😀 $100% *ok*" || lastPayload["model"] != ModelFree || lastPayload["timestamp"] != "2026-12-17T12:00:00.000Z" {
		t.Fatalf("last payload = %#v", lastPayload)
	}
	if toMap(lastPayload["usageData"])["total_tokens"].(float64) != 15 {
		t.Fatalf("last usageData = %#v", lastPayload["usageData"])
	}
	usageHash := h.cache.hincr["ch1:chatbot:usage"]
	if usageHash["total_tokens"] != 15 || usageHash["prompt_tokens"] != 10 || usageHash["completion_tokens"] != 5 {
		t.Fatalf("usage hash = %#v", usageHash)
	}
	if got := h.cache.expires["ch1:chatbot:usage"]; got != 1080000*time.Second {
		t.Fatalf("usage expire ttl = %v", got)
	}

	// Polar billing event.
	if len(h.polar.usages) != 1 {
		t.Fatalf("polar usages = %d", len(h.polar.usages))
	}
	usage := h.polar.usages[0]
	if usage.CustomerID != "cust1" || usage.ChannelID != "ch1" || usage.Reason != "harness_end" || usage.Mode != "batch" {
		t.Fatalf("polar usage basics = %#v", usage)
	}
	if usage.ProviderCostUSD == nil || math.Abs(*usage.ProviderCostUSD-0.03) > 1e-9 {
		t.Fatalf("provider cost = %v", usage.ProviderCostUSD)
	}
	if usage.LLM == nil || usage.LLM.Model != ModelFree || usage.LLM.PromptTokens != 10 || usage.LLM.CompletionTokens != 5 || usage.LLM.TotalTokens != 15 {
		t.Fatalf("llm usage = %#v", usage.LLM)
	}
	if usage.Usage["requestId"] != traceID || usage.Usage["parentRequestId"] != sessionID ||
		usage.Usage["source"] != "chat" || usage.Usage["provider"] != "openrouter" || usage.Usage["resourceType"] != "llm_generation" {
		t.Fatalf("usage metadata = %#v", usage.Usage)
	}
	receipt := toMap(usage.Usage["receipt"])
	actor := toMap(receipt["actor"])
	if actor["name"] != "Viewer" || actor["id"] != nil || actor["login"] != nil {
		t.Fatalf("usage actor = %#v", actor)
	}
	if cost, ok := receipt["costUsd"].(float64); !ok || math.Abs(cost-0.03) > 1e-9 {
		t.Fatalf("receipt cost = %#v", receipt["costUsd"])
	}

	// Growth effects.
	if len(h.growth.milestones) != 4 {
		t.Fatalf("growth milestones = %#v", h.growth.milestones)
	}
	requests := h.growth.milestones[0]
	if requests.Type != "module_metric" || requests.Module != "ai" || requests.Metric != "requests" || requests.Value != 1 || requests.Receipt != traceID {
		t.Fatalf("requests milestone = %#v", requests)
	}
	if h.growth.milestones[1].Type != "module_used" || h.growth.milestones[1].Module != "ai" || h.growth.milestones[1].Receipt != traceID {
		t.Fatalf("answered milestone = %#v", h.growth.milestones[1])
	}
	if h.growth.milestones[2].Metric != "tokens" || h.growth.milestones[2].Value != 15 || h.growth.milestones[2].Receipt != traceID {
		t.Fatalf("tokens milestone = %#v", h.growth.milestones[2])
	}
	if h.growth.milestones[3].Metric != "credits" || h.growth.milestones[3].Value != 3000 || h.growth.milestones[3].Receipt != traceID {
		t.Fatalf("credits milestone = %#v", h.growth.milestones[3])
	}
}

func TestAICommandRunsWithDirectRepliesOffAndDisabledTools(t *testing.T) {
	t.Run("structured unsolicited tool calls ignored", func(t *testing.T) {
		h := newTestHarness()
		h.personality.doc["enabled"] = false
		responseBody, err := marshalJSONNoEscape(map[string]any{
			"choices": []any{map[string]any{"message": map[string]any{
				"role":    "assistant",
				"content": "A fresh roast",
				"tool_calls": []any{map[string]any{
					"id": "x", "type": "function",
					"function": map[string]any{"name": "AST_PARSER", "arguments": `{"command":"clear.chat","userlevel":1}`},
				}},
			}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		h.doer.responses = []fakeDoerResponse{{status: 200, body: string(responseBody)}}
		result := h.service().ExecuteAICommand(context.Background(), h.streamer(), UserContext{Username: "Viewer", UserLevel: 1}, "hello", "ast_parser", ExecuteOptions{DisableTools: true})
		if result.Error || result.Message != "A fresh roast" {
			t.Fatalf("result = %+v", result)
		}
		if len(h.doer.requests) != 1 {
			t.Fatalf("provider calls = %d", len(h.doer.requests))
		}
		body := decodeRequestBody(t, h.doer.bodies[0])
		tools := toArray(body["tools"])
		if len(tools) != 0 {
			t.Fatalf("tools = %#v", body["tools"])
		}
	})
	t.Run("DSML markup stripped when tools disabled", func(t *testing.T) {
		h := newTestHarness()
		dsml := `<｜DSML｜tool_calls><｜DSML｜invoke name="AST_PARSER"><｜DSML｜parameter name="command" string="true">clear.chat</｜DSML｜parameter></｜DSML｜invoke></｜DSML｜tool_calls>`
		h.doer.responses = []fakeDoerResponse{{status: 200, body: h.providerJSON("A fresh roast"+dsml, nil)}}
		result := h.service().ExecuteAICommand(context.Background(), h.streamer(), UserContext{Username: "Viewer", UserLevel: 1}, "hello", "ast_parser", ExecuteOptions{DisableTools: true})
		if result.Error || result.Message != "A fresh roast" {
			t.Fatalf("result = %+v", result)
		}
		if len(h.doer.requests) != 1 {
			t.Fatalf("provider calls = %d", len(h.doer.requests))
		}
		body := decodeRequestBody(t, h.doer.bodies[0])
		if len(toArray(body["tools"])) != 0 {
			t.Fatalf("tools = %#v", body["tools"])
		}
	})
	t.Run("tool-only response returns empty text", func(t *testing.T) {
		h := newTestHarness()
		responseBody, err := marshalJSONNoEscape(map[string]any{
			"choices": []any{map[string]any{"message": map[string]any{
				"role":    "assistant",
				"content": nil,
				"tool_calls": []any{map[string]any{
					"id": "x", "type": "function",
					"function": map[string]any{"name": "AST_PARSER", "arguments": `{}`},
				}},
			}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		h.doer.responses = []fakeDoerResponse{{status: 200, body: string(responseBody)}}
		result := h.service().ExecuteAICommand(context.Background(), h.streamer(), UserContext{Username: "Viewer", UserLevel: 1}, "hello", "ast_parser", ExecuteOptions{DisableTools: true})
		if result.Error || result.Message != "" {
			t.Fatalf("result = %+v", result)
		}
	})
}

func TestToolLoopASTPermissionsProvenanceAndRefusals(t *testing.T) {
	h := newTestHarness()
	var astInputs []ASTExecuteInput
	service := NewServiceWithDeps(h.deps, ServiceOptions{
		ASTExecutor: func(_ context.Context, input ASTExecuteInput) (any, error) {
			astInputs = append(astInputs, input)
			return "Error: permission denied - 'ban' requires moderator permissions (userlevel 7), but the requesting user only has userlevel 2. Do not retry this action; explain to the user that someone with the required role has to do it.", nil
		},
	})
	firstBody, err := marshalJSONNoEscape(map[string]any{
		"choices": []any{map[string]any{"message": map[string]any{
			"role":    "assistant",
			"content": nil,
			"tool_calls": []any{
				map[string]any{
					"id": "call1", "type": "function",
					"function": map[string]any{"name": "AST_PARSER", "arguments": `{"command":"ban victim 600","userlevel":9}`},
				},
				map[string]any{
					"id": "call2", "type": "function",
					"function": map[string]any{"name": "code_execution", "arguments": `{"code":"return 1"}`},
				},
			},
		}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	h.doer.responses = []fakeDoerResponse{
		{status: 200, body: string(firstBody)},
		{status: 200, body: h.providerJSON("Done ñ😀", nil)},
	}
	result := service.ExecuteAICommand(context.Background(), h.streamer(), UserContext{Username: "Viewer", UserLevel: 2}, "please ban", "ast_parser", ExecuteOptions{})
	if result.Error || result.Message != "Done ñ😀" {
		t.Fatalf("result = %+v", result)
	}
	if len(astInputs) != 1 {
		t.Fatalf("ast calls = %d", len(astInputs))
	}
	input := astInputs[0]
	if input.ChannelID != "ch1" || input.Username != "Viewer" || input.UserID != "" ||
		input.UserPlan != "pro" || input.UserLevel != 2 || input.IdentityLevel != 2 || len(input.IdentityTags) != 0 ||
		input.StreamerID != "ch1" || input.StreamerName != "Miya" || input.Command != "$(ban victim 600)" {
		t.Fatalf("ast input = %#v", input)
	}
	if len(h.doer.requests) != 2 {
		t.Fatalf("provider calls = %d", len(h.doer.requests))
	}
	secondBody := decodeRequestBody(t, h.doer.bodies[1])
	if len(toArray(secondBody["tools"])) != 7 {
		t.Fatalf("second tools = %#v", secondBody["tools"])
	}
	messages := toArray(secondBody["messages"])
	var call1Content, call2Content string
	for _, raw := range messages {
		message := toMap(raw)
		if message["role"] != "tool" {
			continue
		}
		switch message["tool_call_id"] {
		case "call1":
			call1Content, _ = message["content"].(string)
		case "call2":
			call2Content, _ = message["content"].(string)
		}
	}
	if !strings.Contains(call1Content, "permission denied") || strings.Contains(call1Content, "docs") {
		t.Fatalf("call1 result = %q", call1Content)
	}
	var call2 map[string]any
	if err := json.Unmarshal([]byte(call2Content), &call2); err != nil {
		t.Fatalf("call2 json: %v", err)
	}
	if call2["success"] != false || call2["error"] != "Tool or action unavailable for this request" {
		t.Fatalf("call2 result = %#v", call2)
	}
}

func TestToolLoopASTAttemptBudgetAndMaxToolCalls(t *testing.T) {
	t.Run("AST attempts initial plus one retry", func(t *testing.T) {
		h := newTestHarness()
		callCount := 0
		service := NewServiceWithDeps(h.deps, ServiceOptions{
			ASTExecutor: func(_ context.Context, input ASTExecuteInput) (any, error) {
				callCount++
				return "ok", nil
			},
		})
		toolCalls := make([]any, 0, 3)
		for index := 0; index < 3; index++ {
			toolCalls = append(toolCalls, map[string]any{
				"id": "call" + jsString(index), "type": "function",
				"function": map[string]any{"name": "AST_PARSER", "arguments": `{"command":"ad","userlevel":1}`},
			})
		}
		firstBody, _ := marshalJSONNoEscape(map[string]any{
			"choices": []any{map[string]any{"message": map[string]any{
				"role": "assistant", "content": nil, "tool_calls": toolCalls,
			}}},
		})
		h.doer.responses = []fakeDoerResponse{
			{status: 200, body: string(firstBody)},
			{status: 200, body: h.providerJSON("Finished", nil)},
		}
		result := service.ExecuteAICommand(context.Background(), h.streamer(), UserContext{Username: "Viewer", UserLevel: 5}, "run", "ast_parser", ExecuteOptions{})
		if result.Error || result.Message != "Finished" {
			t.Fatalf("result = %+v", result)
		}
		if callCount != 2 {
			t.Fatalf("ast call count = %d", callCount)
		}
		secondBody := decodeRequestBody(t, h.doer.bodies[1])
		var toolResults []string
		for _, raw := range toArray(secondBody["messages"]) {
			message := toMap(raw)
			if message["role"] == "tool" {
				text, _ := message["content"].(string)
				toolResults = append(toolResults, text)
			}
		}
		if len(toolResults) != 3 {
			t.Fatalf("tool results = %#v", toolResults)
		}
		if !strings.Contains(toolResults[2], "AST command attempts exhausted for this turn") {
			t.Fatalf("third result = %q", toolResults[2])
		}
	})
	t.Run("max tool calls makes final request without tools", func(t *testing.T) {
		h := newTestHarness()
		toolCalls := make([]any, 0, 5)
		for index := 0; index < 5; index++ {
			toolCalls = append(toolCalls, map[string]any{
				"id": "call" + jsString(index), "type": "function",
				"function": map[string]any{"name": "chat_summary", "arguments": `{}`},
			})
		}
		firstBody, _ := marshalJSONNoEscape(map[string]any{
			"choices": []any{map[string]any{"message": map[string]any{
				"role": "assistant", "content": nil, "tool_calls": toolCalls,
			}}},
		})
		h.doer.responses = []fakeDoerResponse{
			{status: 200, body: string(firstBody)},
			{status: 200, body: h.providerJSON("  Final trimmed  ", nil)},
		}
		result := h.service().ExecuteAICommand(context.Background(), h.streamer(), UserContext{Username: "Viewer", UserLevel: 5}, "summarize", "ast_parser", ExecuteOptions{})
		if result.Error || result.Message != "Final trimmed" {
			t.Fatalf("result = %+v", result)
		}
		if len(h.doer.requests) != 2 {
			t.Fatalf("provider calls = %d", len(h.doer.requests))
		}
		if len(h.history.limits) != 4 {
			t.Fatalf("tool executions = %d", len(h.history.limits))
		}
		finalBody := decodeRequestBody(t, h.doer.bodies[1])
		if len(toArray(finalBody["tools"])) != 0 {
			t.Fatalf("final tools = %#v", finalBody["tools"])
		}
	})
}

func TestAICommandExhaustedCreditsAndDirectChatSwitch(t *testing.T) {
	h := newTestHarness()
	h.cache.exists["twitch:ch1:ai:exhaust"] = 1
	h.personality.doc["enabled"] = false
	h.doer.responses = []fakeDoerResponse{{status: 200, body: h.providerJSON("Exhausted response", nil)}}
	result := h.service().ExecuteAICommand(context.Background(), h.streamer(), UserContext{Username: "Viewer", UserLevel: 1}, "hello", "ast_parser", ExecuteOptions{})
	if result.Error || result.Message != "Exhausted response" {
		t.Fatalf("result = %+v", result)
	}
	body := decodeRequestBody(t, h.doer.bodies[0])
	if body["model"] != ModelExhausted {
		t.Fatalf("model = %#v", body["model"])
	}
	if h.cache.values["twitch:ch1:ai:exhaust"] != "true" || h.cache.values["ch1:ai:exhaust"] != "true" {
		t.Fatalf("exhaust sync = %#v", h.cache.values)
	}
	if h.cache.ttls["twitch:ch1:ai:exhaust"] != 0 || h.cache.ttls["ch1:ai:exhaust"] != 0 {
		t.Fatalf("exhaust ttl = %#v", h.cache.ttls)
	}

	direct := newTestHarness()
	direct.personality.doc["enabled"] = false
	response, err := direct.service().Chat(context.Background(), ServiceChatOptions{
		ChannelID: "ch1", Message: "hi", Streamer: direct.streamer(), Invocation: "chat",
		Tags: ChatMessageTags{Username: "Viewer", UserLevel: 1},
	})
	if err != nil || !response.Error || response.Message != "AI chat responses are disabled for this channel" {
		t.Fatalf("direct chat = %+v err=%v", response, err)
	}
	if len(direct.doer.requests) != 0 {
		t.Fatalf("direct chat called provider %d", len(direct.doer.requests))
	}
}
