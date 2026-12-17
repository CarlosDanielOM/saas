package polar

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"

	"dimacron/internal/doc"
	"dimacron/internal/platform"
)

const aiUsageSchemaVersion = 1
const aiUsagePricingVersion = "legacy-polar-math-v1"

type legacyClassification struct {
	entryKind string
	category  string
	operation string
	source    string
	provider  string
}

type usageContext struct {
	schemaVersion  int
	pricingVersion string
	entryID        string
	requestID      string
	parentRequest  string
	entryKind      string
	category       string
	operation      string
	source         string
	provider       string
	model          string
	channelID      string
	quantity       *float64
	unit           string
	resourceType   string
	resourceID     string
	receipt        map[string]any
}

func classifyLegacyReason(reason string) legacyClassification {
	switch reason {
	case "tts_fish", "tts_kokoro", "tts_piper":
		return legacyClassification{entryKind: "usage", category: "tts", operation: "synthesize", source: "tts_queue", provider: reason[4:]}
	case "messages":
		return legacyClassification{entryKind: "usage", category: "ai_chat", operation: "message", source: "chat", provider: "openrouter"}
	case "harness_tools":
		return legacyClassification{entryKind: "usage", category: "ai_chat", operation: "tool_reasoning", source: "chat", provider: "openrouter"}
	case "harness_end":
		return legacyClassification{entryKind: "usage", category: "ai_chat", operation: "final_response", source: "chat", provider: "openrouter"}
	case "planner":
		return legacyClassification{entryKind: "usage", category: "ai_agent", operation: "plan", source: "code_execution", provider: "openrouter"}
	case "coding_agent":
		return legacyClassification{entryKind: "usage", category: "ai_agent", operation: "generate_code", source: "code_execution", provider: "openrouter"}
	case "stream_summary":
		return legacyClassification{entryKind: "usage", category: "memory", operation: "stream_summary", source: "stream_offline", provider: "openrouter"}
	case "weekly_summary":
		return legacyClassification{entryKind: "usage", category: "memory", operation: "weekly_summary", source: "weekly_maintenance", provider: "openrouter"}
	case "monthly_summary":
		return legacyClassification{entryKind: "usage", category: "memory", operation: "monthly_summary", source: "monthly_maintenance", provider: "openrouter"}
	case "vod_clip_recommendation":
		return legacyClassification{entryKind: "usage", category: "clip_recommendation", operation: "analyze_vod", source: "clip_recommendation", provider: "openrouter"}
	case "Free benefits":
		return legacyClassification{entryKind: "adjustment", category: "credit_adjustment", operation: "grant", source: "activation", provider: "polar"}
	default:
		operation := reason
		if operation == "" {
			operation = "usage"
		}
		return legacyClassification{entryKind: "usage", category: "other", operation: operation, source: "backend", provider: "unknown"}
	}
}

func optionalText(value any) string {
	switch v := value.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(v)
	case bool:
		if !v {
			return ""
		}
		return "true"
	case float64:
		if v == 0 || math.IsNaN(v) || math.IsInf(v, 0) {
			return ""
		}
		return formatJSNumber(v)
	case float32:
		return optionalText(float64(v))
	case int:
		if v == 0 {
			return ""
		}
		return strconv.FormatInt(int64(v), 10)
	case int8:
		return optionalText(int(v))
	case int16:
		return optionalText(int(v))
	case int32:
		return optionalText(int64(v))
	case int64:
		if v == 0 {
			return ""
		}
		return strconv.FormatInt(v, 10)
	case uint:
		return optionalText(uint64(v))
	case uint8:
		return optionalText(uint64(v))
	case uint16:
		return optionalText(uint64(v))
	case uint32:
		return optionalText(uint64(v))
	case uint64:
		if v == 0 {
			return ""
		}
		return strconv.FormatUint(v, 10)
	case json.Number:
		return strings.TrimSpace(v.String())
	default:
		// Match doc.String's string-kind handling for named string types.
		if s := doc.String(map[string]any{"v": value}, "v"); s != "" {
			return strings.TrimSpace(s)
		}
		return ""
	}
}

func optionalFinite(value any) (float64, bool) {
	var number float64
	switch v := value.(type) {
	case float64:
		number = v
	case float32:
		number = float64(v)
	case int:
		number = float64(v)
	case int8:
		number = float64(v)
	case int16:
		number = float64(v)
	case int32:
		number = float64(v)
	case int64:
		number = float64(v)
	case uint:
		number = float64(v)
	case uint8:
		number = float64(v)
	case uint16:
		number = float64(v)
	case uint32:
		number = float64(v)
	case uint64:
		number = float64(v)
	case json.Number:
		parsed, err := strconv.ParseFloat(string(v), 64)
		if err != nil {
			return 0, false
		}
		number = parsed
	default:
		return 0, false
	}
	if math.IsNaN(number) || math.IsInf(number, 0) {
		return 0, false
	}
	return number, true
}

func rawTruthyString(value any) bool {
	if s, ok := value.(string); ok {
		return s != ""
	}
	if s := doc.String(map[string]any{"v": value}, "v"); s != "" {
		return true
	}
	return false
}

func createUsageContext(reason string, input map[string]any) usageContext {
	classified := classifyLegacyReason(reason)
	entryID := optionalText(doc.Get(input, "entryId"))
	if entryID == "" {
		entryID = "aiu_" + newUUID()
	}
	requestID := optionalText(doc.Get(input, "requestId"))
	if requestID == "" {
		requestID = entryID
	}
	entryKind := optionalText(doc.Get(input, "entryKind"))
	if entryKind == "" {
		entryKind = classified.entryKind
	}
	category := optionalText(doc.Get(input, "category"))
	if category == "" {
		category = classified.category
	}
	operation := optionalText(doc.Get(input, "operation"))
	if operation == "" {
		operation = classified.operation
	}
	source := optionalText(doc.Get(input, "source"))
	if source == "" {
		source = classified.source
	}
	provider := optionalText(doc.Get(input, "provider"))
	if provider == "" {
		provider = classified.provider
	}
	context := usageContext{
		schemaVersion:  aiUsageSchemaVersion,
		pricingVersion: aiUsagePricingVersion,
		entryID:        entryID,
		requestID:      requestID,
		parentRequest:  optionalText(doc.Get(input, "parentRequestId")),
		entryKind:      entryKind,
		category:       category,
		operation:      operation,
		source:         source,
		provider:       provider,
		model:          optionalText(doc.Get(input, "model")),
		channelID:      optionalText(doc.Get(input, "channelID")),
		resourceID:     optionalText(doc.Get(input, "resourceId")),
	}
	if quantity, ok := optionalFinite(doc.Get(input, "quantity")); ok {
		context.quantity = &quantity
	}
	if unit, ok := doc.Get(input, "unit").(string); ok && unit != "" {
		context.unit = unit
	}
	if resourceType, ok := doc.Get(input, "resourceType").(string); ok && resourceType != "" {
		context.resourceType = resourceType
	}
	if receiptValue := doc.Get(input, "receipt"); receiptValue != nil {
		if receipt := doc.Map(input, "receipt"); receipt != nil {
			context.receipt = map[string]any(receipt)
		}
	}
	return context
}

func (u usageContext) polarMetadata() map[string]any {
	metadata := map[string]any{
		"schema_version":  u.schemaVersion,
		"pricing_version": u.pricingVersion,
		"entry_id":        u.entryID,
		"request_id":      u.requestID,
		"entry_kind":      u.entryKind,
		"category":        u.category,
		"operation":       u.operation,
		"usage_source":    u.source,
		"provider":        u.provider,
	}
	if u.parentRequest != "" {
		metadata["parent_request_id"] = u.parentRequest
	}
	if u.model != "" {
		metadata["model"] = u.model
	}
	if u.channelID != "" {
		metadata["channel_id"] = u.channelID
	}
	if u.quantity != nil {
		metadata["quantity"] = *u.quantity
	}
	if u.unit != "" {
		metadata["unit"] = u.unit
	}
	if u.resourceType != "" {
		metadata["resource_type"] = u.resourceType
	}
	if u.resourceID != "" {
		metadata["resource_id"] = u.resourceID
	}
	return metadata
}

func enrichUsageMetadata(accounting map[string]any, context usageContext) map[string]any {
	for key, value := range context.polarMetadata() {
		accounting[key] = value
	}
	return accounting
}

func buildAccountingMetadata(usage platform.AIUsage) map[string]any {
	var metadata map[string]any
	if usage.LLM != nil {
		costUSD := 0.0
		if usage.ProviderCostUSD != nil {
			costUSD = *usage.ProviderCostUSD
		}
		amountValue := jsRound(costUSD*100*1e10) / 1e10
		amountValue = truncateNumberString(formatJSNumber(amountValue), 17)

		creditCents := jsRound(costUSD*100*1e8) / 1e8
		creditCents = truncateNumberString(formatJSNumber(creditCents), 12)
		credits := int64(math.Ceil(creditCents * 1000))

		vendor := "unknown"
		modelName := "unknown"
		if usage.LLM.Model != "" {
			parts := strings.Split(usage.LLM.Model, "/")
			if len(parts) > 0 && parts[0] != "" {
				vendor = parts[0]
			}
			actualModel := usage.LLM.Model
			if len(parts) > 1 && parts[1] != "" {
				actualModel = parts[1]
			}
			modelName = strings.Split(actualModel, ":")[0]
		}
		metadata = map[string]any{
			"_cost": map[string]any{
				"amount":   amountValue,
				"currency": "usd",
			},
			"_llm": map[string]any{
				"vendor":       vendor,
				"model":        modelName,
				"inputTokens":  int64(usage.LLM.PromptTokens),
				"outputTokens": int64(usage.LLM.CompletionTokens),
				"totalTokens":  int64(usage.LLM.TotalTokens),
			},
			"cost":     costUSD,
			"credits":  credits,
			"currency": "usd",
			"reason":   usage.Reason,
		}
	} else if usage.ProviderCostUSD != nil {
		costUSD := *usage.ProviderCostUSD
		cents := jsRound(costUSD*100*1e8) / 1e8
		credits := usage.Credits
		if credits < 0 {
			credits = 0
		}
		metadata = map[string]any{
			"_cost": map[string]any{
				"amount":   cents,
				"currency": "usd",
			},
			"cost":     costUSD,
			"credits":  credits,
			"currency": "usd",
			"reason":   usage.Reason,
		}
		if usage.Characters != nil {
			metadata["characters"] = *usage.Characters
		}
	} else {
		// Fixed-price charge with no provider cost: `cost` is our price in USD
		// derived from the streamer credits (1 credit = $0.00001).
		costUSD := jsRound((float64(usage.Credits)/1000)*1e8) / 1e10
		metadata = map[string]any{
			"cost":     costUSD,
			"currency": "usd",
			"credits":  usage.Credits,
			"reason":   usage.Reason,
		}
	}
	// chargeCredits:false reports the cost with zero credits: the AI-credits
	// meter and local balance stay untouched while cost/_cost remain.
	if usage.ChargeCredits != nil && !*usage.ChargeCredits {
		metadata["credits"] = int64(0)
	}
	return metadata
}

func (c *Client) buildAIUsageEvent(usage platform.AIUsage) (queuedEvent, usageContext) {
	input := make(map[string]any, len(usage.Usage)+5)
	for key, value := range usage.Usage {
		input[key] = value
	}
	if usage.EntryID != "" {
		input["entryId"] = usage.EntryID
	}
	if !rawTruthyString(usage.Usage["channelID"]) && usage.ChannelID != "" {
		input["channelID"] = usage.ChannelID
	}
	if !rawTruthyString(usage.Usage["model"]) && usage.LLM != nil {
		input["model"] = usage.LLM.Model
	}
	if quantity, exists := usage.Usage["quantity"]; !exists || quantity == nil {
		if usage.Characters != nil {
			input["quantity"] = *usage.Characters
		} else if usage.LLM != nil {
			input["quantity"] = usage.LLM.TotalTokens
		} else {
			delete(input, "quantity")
		}
	}
	if unit, exists := usage.Usage["unit"]; !exists || unit == nil {
		if usage.Characters != nil {
			input["unit"] = "characters"
		} else if usage.LLM != nil {
			input["unit"] = "tokens"
		} else {
			delete(input, "unit")
		}
	}
	context := createUsageContext(usage.Reason, input)
	metadata := enrichUsageMetadata(buildAccountingMetadata(usage), context)
	return queuedEvent{
		Name:       aiUsageEventName,
		CustomerID: usage.CustomerID,
		ExternalID: context.entryID,
		Metadata:   metadata,
	}, context
}
