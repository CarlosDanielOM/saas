package main

// INJECTED / supplemental in-process check for stream-memory LLM billing.
// This is deliberately separate from the compiled /app/cron CLI cases above and
// does not call lab.Register. It drives the exported production decider path
// memory.NewDecider(env, store).GenerateStreamSummaryDecision (which performs
// the OpenRouter call and recordUsage) into the real polar.New(env).SendAIUsage
// batch path. Only the HTTP Doer is fake (no outbound sockets); the real Polar
// accounting metadata, durable twitch:<channel>:ai:polarshevent Redis queue,
// Lua local debit, receipt projection and FlushAIUsage run over the lab
// Suite's disposable environment. The stream-memory job loop, real OpenRouter
// provider and Qdrant/email workflow are not started.

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"dimacron/internal/integrations/polar"
	"dimacron/internal/memory"
)

const (
	mediaPolarMemoryChannel  = "media-polar-memory-日本語😀-e\u0301"
	mediaPolarMemoryCustomer = "customer-memory-ñ😀"
	mediaPolarMemorySession  = "session-memory-ñ😀"
	mediaPolarMemoryStream   = "stream-memory-日本語😀"
	mediaPolarMemoryModel    = "deepseek/deepseek-v4.1-flash"
	mediaPolarMemoryUsed     = 500.0
	mediaPolarMemoryBalance  = 10000.0
	mediaPolarMemoryCredits  = 124.0
)

type mediaPolarMemoryStore struct {
	account     *memory.StreamerAccount
	personality map[string]any
}

func (s *mediaPolarMemoryStore) GetStreamerAccount(context.Context, string) (*memory.StreamerAccount, error) {
	if s.account == nil {
		return nil, nil
	}
	copied := *s.account
	return &copied, nil
}

func (s *mediaPolarMemoryStore) FindPersonality(context.Context, string) (map[string]any, error) {
	if s.personality == nil {
		return map[string]any{}, nil
	}
	return s.personality, nil
}

func mediaPolarMemoryExpectedMetadata(channel, sessionID, streamID, entryID string) map[string]any {
	// Independent values derived from bb6f4075 stream_summary_decider.ts and
	// polarsh.ts LLM branch: provider cost 0.001234 USD is stored as cost;
	// _cost.amount is cents 0.1234; credits = ceil(round(cost*100*1e8)/1e8 * 1000)
	// = ceil(123.4) = 124; receipt costUsd uses the explicit provider cost_details
	// prompt+completion sum 0.0007+0.0003 = 0.001 USD.
	return map[string]any{
		"schema_version":  float64(1),
		"pricing_version": "legacy-polar-math-v1",
		"entry_id":        entryID,
		"request_id":      sessionID,
		"entry_kind":      "usage",
		"category":        "memory",
		"operation":       "stream_summary",
		"usage_source":    "stream_offline",
		"provider":        "openrouter",
		"model":           mediaPolarMemoryModel,
		"channel_id":      channel,
		"quantity":        float64(150),
		"unit":            "tokens",
		"resource_type":   "llm_generation",
		"resource_id":     streamID,
		"_cost": map[string]any{
			"amount":   0.1234,
			"currency": "usd",
		},
		"_llm": map[string]any{
			"vendor":       "deepseek",
			"model":        "deepseek-v4.1-flash",
			"inputTokens":  float64(100),
			"outputTokens": float64(50),
			"totalTokens":  float64(150),
		},
		"cost":     0.001234,
		"credits":  float64(124),
		"currency": "usd",
		"reason":   "stream_summary",
	}
}

func mediaPolarMemoryExpectedReceipt(channel, customerID, entryID, sessionID, streamID string) map[string]any {
	return map[string]any{
		"channelID":      channel,
		"customerId":     customerID,
		"id":             entryID,
		"requestId":      sessionID,
		"occurredAt":     mediaPolarNowText,
		"entryKind":      "usage",
		"category":       "memory",
		"operation":      "stream_summary",
		"source":         "stream_offline",
		"adjustmentType": nil,
		"provider":       "openrouter",
		"model":          mediaPolarMemoryModel,
		"quantity":       float64(150),
		"unit":           "tokens",
		"credits":        float64(124),
		"resourceType":   "llm_generation",
		"resourceId":     streamID,
		"itemized":       true,
		"costUsd":        0.001,
		"enqueuedAt":     mediaPolarNowText,
	}
}

func mediaPolarStreamMemoryInjected(m *mediaCase) {
	const label = "injected stream-memory LLM usage event queue"
	mediaPolarRememberSecrets(m.s)
	mediaPolarResetState(m, mediaPolarMemoryChannel, "")
	mediaPolarSeedCredits(m, mediaPolarMemoryChannel, mediaPolarMemoryUsed, mediaPolarMemoryBalance)

	summaryContent, err := json.Marshal(map[string]any{
		"summary": map[string]any{
			"headline":   "Resumen ñandú😀",
			"recap":      "Recap e\u0301",
			"highlights": []any{"Uno 你好"},
		},
		"actions": []any{},
	})
	m.noErr(err, "%s marshal OpenRouter content", label)
	openRouterBody, err := json.Marshal(map[string]any{
		"choices": []any{map[string]any{"message": map[string]any{"content": string(summaryContent)}}},
		"usage": map[string]any{
			"prompt_tokens":     100,
			"completion_tokens": 50,
			"total_tokens":      150,
			"cost":              0.001234,
			"cost_details": map[string]any{
				"upstream_inference_prompt_cost":      0.0007,
				"upstream_inference_completions_cost": 0.0003,
			},
		},
	})
	m.noErr(err, "%s marshal OpenRouter response", label)

	clock := newMediaPolarClock()
	logger := &mediaPolarLogger{}
	doer := newMediaPolarFakeDoer()
	env := mediaPolarEnv(m.s, "stream-memory", clock, doer, logger)
	polarClient := polar.New(env)
	env.Polar = polarClient
	store := &mediaPolarMemoryStore{
		account: &memory.StreamerAccount{
			ID:                mediaPolarMemoryChannel,
			Name:              "Streamer 日本語😀",
			PlanTier:          "premium",
			PolarSHCustomerID: mediaPolarMemoryCustomer,
		},
		personality: map[string]any{},
	}
	decider := memory.NewDecider(env, store)
	summaryContext := &memory.StreamSummaryContext{
		ChannelID: mediaPolarMemoryChannel,
		Session: memory.SessionSummary{
			ID:              mediaPolarMemorySession,
			StreamID:        mediaPolarMemoryStream,
			Channel:         "Canal ñandú😀",
			Status:          "offline",
			StartedAt:       "2026-12-17T10:00:00.000Z",
			EndedAt:         "2026-12-17T11:30:00.000Z",
			DurationMinutes: 90,
			AverageViewers:  42,
			PeakViewers:     88,
			Follows:         3,
			Subs:            1,
			Bits:            100,
			Donations:       0,
		},
		Snapshots:           []memory.SnapshotSummary{},
		SampledChatMessages: []memory.SampledChatMessage{{Username: "vista_ñ", Message: "hola 你好", Timestamp: 1}},
		ExistingMemories:    []memory.ExistingMemorySummary{},
		ArchivedMemories:    []memory.ExistingMemorySummary{},
		Language:            "es",
	}

	// OpenRouter succeeds; the first Polar ingest fails with 503. Batch mode has
	// already durably queued the event and projected the local debit/receipt.
	doer.Push(http.StatusOK, string(openRouterBody))
	doer.Push(http.StatusServiceUnavailable, "polar down")
	doer.Push(http.StatusOK, `{"inserted":1,"duplicates":0}`)

	result := decider.GenerateStreamSummaryDecision(m.ctx, summaryContext, "stream_offline")
	m.require(!result.Error && result.Output != nil && !result.UsedFallback && result.Model == mediaPolarMemoryModel,
		"%s decision result=%+v", label, result)
	m.require(result.Output.Summary.Headline == "Resumen ñandú😀" && result.Output.Summary.Recap == "Recap e\u0301",
		"%s decision summary=%+v", label, result.Output.Summary)

	calls := doer.Calls()
	m.require(len(calls) == 2 && doer.Pending() == 1, "%s first HTTP calls=%d pending=%d want 2/1", label, len(calls), doer.Pending())
	openRouterCall := calls[0]
	m.require(openRouterCall.Method == http.MethodPost && openRouterCall.URL == mediaPolarOpenRouterURL,
		"%s OpenRouter request=%s %s", label, openRouterCall.Method, openRouterCall.URL)
	m.require(openRouterCall.Authorization == "Bearer "+mediaPolarOpenRouterKey, "%s OpenRouter Authorization=%q", label, openRouterCall.Authorization)
	m.require(openRouterCall.ContentType == "application/json", "%s OpenRouter Content-Type=%q", label, openRouterCall.ContentType)
	openRouterRequest := mediaPolarDecodeJSONMap(m, openRouterCall.Body, label+" OpenRouter request")
	m.require(openRouterRequest["model"] == mediaPolarMemoryModel, "%s OpenRouter model=%#v", label, openRouterRequest["model"])
	m.require(openRouterRequest["max_tokens"] == float64(256000), "%s OpenRouter max_tokens=%#v want 256000", label, openRouterRequest["max_tokens"])
	m.require(openRouterRequest["user"] == mediaPolarMemoryChannel, "%s OpenRouter user=%#v", label, openRouterRequest["user"])
	messages := mediaAsArray(openRouterRequest["messages"])
	m.require(len(messages) == 2, "%s OpenRouter messages=%d want 2", label, len(messages))
	systemPrompt := mediaString(mediaAsMap(messages[0])["content"])
	m.require(strings.Contains(systemPrompt, "Spanish"), "%s OpenRouter system prompt missing Spanish language", label)

	mediaPolarRequirePolarCall(m, calls[1], label+" queued failed ingest")
	firstEvents := mediaPolarParseIngest(m, calls[1].Body, label+" queued failed ingest")
	m.require(len(firstEvents) == 1 && firstEvents[0].Name == "ai_usage" && firstEvents[0].CustomerID == mediaPolarMemoryCustomer,
		"%s first event envelope=%+v", label, firstEvents)
	entryID := firstEvents[0].ExternalID
	mediaPolarRequireEntryID(m, entryID, label)
	mediaPolarRequireExactMap(m, firstEvents[0].Metadata,
		mediaPolarMemoryExpectedMetadata(mediaPolarMemoryChannel, mediaPolarMemorySession, mediaPolarMemoryStream, entryID),
		label+" queued event metadata")

	queued := mediaPolarEventQueue(m, mediaPolarMemoryChannel)
	m.require(len(queued) == 1, "%s durable event queue length=%d want 1", label, len(queued))
	mediaPolarRequireExactMap(m, queued[0], map[string]any{
		"name":       "ai_usage",
		"customerId": mediaPolarMemoryCustomer,
		"externalId": entryID,
		"metadata":   mediaPolarMemoryExpectedMetadata(mediaPolarMemoryChannel, mediaPolarMemorySession, mediaPolarMemoryStream, entryID),
	}, label+" durable queued event")

	mediaPolarRequireCreditState(m, mediaPolarMemoryChannel, mediaPolarMemoryUsed+mediaPolarMemoryCredits, mediaPolarMemoryBalance-mediaPolarMemoryCredits,
		mediaPolarNowText, true, label+" batch projection")
	mediaPolarRequireMarker(m, mediaPolarMemoryChannel, entryID, true)
	receipts := mediaPolarReceiptList(m)
	m.require(len(receipts) == 1, "%s receipt queue length=%d want 1", label, len(receipts))
	mediaPolarRequireExactMap(m, receipts[0],
		mediaPolarMemoryExpectedReceipt(mediaPolarMemoryChannel, mediaPolarMemoryCustomer, entryID, mediaPolarMemorySession, mediaPolarMemoryStream),
		label+" receipt")
	mediaPolarRequireNoIngestLock(m, mediaPolarMemoryChannel, label+" failed flush")
	mediaPolarRequireNoExhaust(m, mediaPolarMemoryChannel, label+" failed flush")

	// The production flush sends the exact durable event once and trims the
	// queue without projecting a second debit or receipt.
	delivery, err := polarClient.FlushAIUsage(m.ctx, mediaPolarMemoryChannel)
	m.noErr(err, "%s flush AI usage", label)
	m.require(delivery.Recorded && !delivery.Queued && delivery.Message == "", "%s flush delivery=%+v", label, delivery)
	calls = doer.Calls()
	m.require(len(calls) == 3 && doer.Pending() == 0, "%s flush HTTP calls=%d pending=%d want 3/0", label, len(calls), doer.Pending())
	mediaPolarRequirePolarCall(m, calls[2], label+" flush ingest")
	flushEvents := mediaPolarParseIngest(m, calls[2].Body, label+" flush ingest")
	m.require(len(flushEvents) == 1 && flushEvents[0].Name == "ai_usage" &&
		flushEvents[0].CustomerID == mediaPolarMemoryCustomer && flushEvents[0].ExternalID == entryID,
		"%s flush event envelope=%+v", label, flushEvents)
	mediaPolarRequireExactMap(m, flushEvents[0].Metadata,
		mediaPolarMemoryExpectedMetadata(mediaPolarMemoryChannel, mediaPolarMemorySession, mediaPolarMemoryStream, entryID),
		label+" flush event metadata")
	m.require(calls[2].Body == calls[1].Body, "%s flush ingest body changed from queued event", label)

	mediaPolarRequireEventQueueAbsent(m, mediaPolarMemoryChannel, label+" flushed")
	mediaPolarRequireListCount(m, "twitch:"+mediaPolarMemoryChannel+":ai:polarshevent", 0, label+" flushed")
	receipts = mediaPolarReceiptList(m)
	m.require(len(receipts) == 1, "%s flush receipts=%d want 1", label, len(receipts))
	mediaPolarRequireExactMap(m, receipts[0],
		mediaPolarMemoryExpectedReceipt(mediaPolarMemoryChannel, mediaPolarMemoryCustomer, entryID, mediaPolarMemorySession, mediaPolarMemoryStream),
		label+" flush receipt")
	mediaPolarRequireCreditState(m, mediaPolarMemoryChannel, mediaPolarMemoryUsed+mediaPolarMemoryCredits, mediaPolarMemoryBalance-mediaPolarMemoryCredits,
		mediaPolarNowText, true, label+" after flush")
	mediaPolarRequireMarker(m, mediaPolarMemoryChannel, entryID, true)
	mediaPolarRequireNoIngestLock(m, mediaPolarMemoryChannel, label+" flushed")
	mediaPolarRequireNoExhaust(m, mediaPolarMemoryChannel, label+" flushed")

	mediaPolarInjectedPass("stream-memory", "LLM usage durable queue/cost/_cost/credits/debit/receipt and idempotent flush")
}
