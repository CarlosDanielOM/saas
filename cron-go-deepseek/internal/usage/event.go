package usage

import (
	"strconv"

	"dimacron/internal/wire"
)

// AiUsageActor mirrors AiUsageActor.
type AiUsageActor struct {
	ID    *string `json:"id,omitempty"`
	Login *string `json:"login,omitempty"`
	Name  *string `json:"name,omitempty"`
}

// AiUsageReceiptDetails mirrors AiUsageReceiptDetails.
type AiUsageReceiptDetails struct {
	Actor   *AiUsageActor `json:"actor,omitempty"`
	CostUSD *float64      `json:"costUsd,omitempty"`
	Voice   *string       `json:"voice,omitempty"`
	Model   *string       `json:"model,omitempty"`
	Source  *string       `json:"source,omitempty"`
}

// AiUsageContextInput mirrors AiUsageContextInput.
type AiUsageContextInput struct {
	EntryID         *string                `json:"entryId,omitempty"`
	RequestID       *string                `json:"requestId,omitempty"`
	ParentRequestID *string                `json:"parentRequestId,omitempty"`
	EntryKind       string                 `json:"entryKind,omitempty"`
	Category        string                 `json:"category,omitempty"`
	Operation       *string                `json:"operation,omitempty"`
	Source          *string                `json:"source,omitempty"`
	Provider        *string                `json:"provider,omitempty"`
	Model           *string                `json:"model,omitempty"`
	ChannelID       *string                `json:"channelID,omitempty"`
	Quantity        *float64               `json:"quantity,omitempty"`
	Unit            *string                `json:"unit,omitempty"`
	ResourceType    *string                `json:"resourceType,omitempty"`
	ResourceID      *string                `json:"resourceId,omitempty"`
	Receipt         *AiUsageReceiptDetails `json:"receipt,omitempty"`
}

// AiUsageContext mirrors AiUsageContext.
type AiUsageContext struct {
	SchemaVersion   int                    `json:"schemaVersion"`
	PricingVersion  string                 `json:"pricingVersion"`
	EntryID         string                 `json:"entryId"`
	RequestID       string                 `json:"requestId"`
	ParentRequestID *string                `json:"parentRequestId,omitempty"`
	EntryKind       string                 `json:"entryKind"`
	Category        string                 `json:"category"`
	Operation       string                 `json:"operation"`
	Source          string                 `json:"source"`
	Provider        string                 `json:"provider"`
	Model           *string                `json:"model,omitempty"`
	ChannelID       *string                `json:"channelID,omitempty"`
	Quantity        *float64               `json:"quantity,omitempty"`
	Unit            *string                `json:"unit,omitempty"`
	ResourceType    *string                `json:"resourceType,omitempty"`
	ResourceID      *string                `json:"resourceId,omitempty"`
	Receipt         *AiUsageReceiptDetails `json:"receipt,omitempty"`
}

// PolarUsageMetadataShape mirrors PolarUsageMetadataShape.
type PolarUsageMetadataShape struct {
	SchemaVersion   int      `json:"schema_version"`
	PricingVersion  string   `json:"pricing_version"`
	EntryID         string   `json:"entry_id"`
	RequestID       string   `json:"request_id"`
	ParentRequestID *string  `json:"parent_request_id,omitempty"`
	EntryKind       string   `json:"entry_kind"`
	Category        string   `json:"category"`
	Operation       string   `json:"operation"`
	UsageSource     string   `json:"usage_source"`
	Provider        string   `json:"provider"`
	Model           *string  `json:"model,omitempty"`
	ChannelID       *string  `json:"channel_id,omitempty"`
	Quantity        *float64 `json:"quantity,omitempty"`
	Unit            *string  `json:"unit,omitempty"`
	ResourceType    *string  `json:"resource_type,omitempty"`
	ResourceID      *string  `json:"resource_id,omitempty"`
}

type legacyClassification struct {
	entryKind, category, operation, source, provider string
}

func classifyLegacyReason(reason string) legacyClassification {
	switch reason {
	case "tts_fish", "tts_kokoro", "tts_piper":
		provider := reason
		if len(provider) >= 4 {
			provider = provider[4:]
		}
		return legacyClassification{"usage", "tts", "synthesize", "tts_queue", provider}
	case "messages":
		return legacyClassification{"usage", "ai_chat", "message", "chat", "openrouter"}
	case "harness_tools":
		return legacyClassification{"usage", "ai_chat", "tool_reasoning", "chat", "openrouter"}
	case "harness_end":
		return legacyClassification{"usage", "ai_chat", "final_response", "chat", "openrouter"}
	case "planner":
		return legacyClassification{"usage", "ai_agent", "plan", "code_execution", "openrouter"}
	case "coding_agent":
		return legacyClassification{"usage", "ai_agent", "generate_code", "code_execution", "openrouter"}
	case "stream_summary":
		return legacyClassification{"usage", "memory", "stream_summary", "stream_offline", "openrouter"}
	case "weekly_summary":
		return legacyClassification{"usage", "memory", "weekly_summary", "weekly_maintenance", "openrouter"}
	case "monthly_summary":
		return legacyClassification{"usage", "memory", "monthly_summary", "monthly_maintenance", "openrouter"}
	case "vod_clip_recommendation":
		return legacyClassification{"usage", "clip_recommendation", "analyze_vod", "clip_recommendation", "openrouter"}
	case "Free benefits":
		return legacyClassification{"adjustment", "credit_adjustment", "grant", "activation", "polar"}
	default:
		op := reason
		if op == "" {
			op = "usage"
		}
		return legacyClassification{"usage", "other", op, "backend", "unknown"}
	}
}

func optionalText(value *string) *string {
	if value == nil {
		return nil
	}
	normalized := wire.TrimSpace(*value)
	if normalized == "" {
		return nil
	}
	return &normalized
}

func optionalFinite(value *float64) *float64 {
	if value == nil || *value != *value { // NaN check
		return nil
	}
	if *value > 1.7976931348623157e308 || *value < -1.7976931348623157e308 {
		return nil
	}
	return value
}

func firstNonNil(values ...*string) *string {
	for _, v := range values {
		if v != nil {
			return v
		}
	}
	return nil
}

// CreateAiUsageContext mirrors createAiUsageContext.
func CreateAiUsageContext(reason string, input AiUsageContextInput) AiUsageContext {
	classified := classifyLegacyReason(reason)
	entryCandidate := optionalText(input.EntryID)
	entryID := ""
	if entryCandidate != nil {
		entryID = *entryCandidate
	} else {
		entryID = "aiu_" + newUUID()
	}
	requestID := optionalText(input.RequestID)
	if requestID == nil {
		requestID = &entryID
	}
	entryKind := input.EntryKind
	if entryKind == "" {
		entryKind = classified.entryKind
	}
	category := input.Category
	if category == "" {
		category = classified.category
	}
	operation := optionalText(input.Operation)
	if operation == nil {
		op := classified.operation
		operation = &op
	}
	source := optionalText(input.Source)
	if source == nil {
		src := classified.source
		source = &src
	}
	provider := optionalText(input.Provider)
	if provider == nil {
		prov := classified.provider
		provider = &prov
	}
	return AiUsageContext{
		SchemaVersion:   AIUsageSchemaVersion,
		PricingVersion:  AIUsagePricingVersion,
		EntryID:         entryID,
		RequestID:       *requestID,
		ParentRequestID: optionalText(input.ParentRequestID),
		EntryKind:       entryKind,
		Category:        category,
		Operation:       *operation,
		Source:          *source,
		Provider:        *provider,
		Model:           optionalText(input.Model),
		ChannelID:       optionalText(input.ChannelID),
		Quantity:        optionalFinite(input.Quantity),
		Unit:            input.Unit,
		ResourceType:    input.ResourceType,
		ResourceID:      optionalText(input.ResourceID),
		Receipt:         input.Receipt,
	}
}

// UsageActorFromChatTags mirrors usageActorFromChatTags.
func UsageActorFromChatTags(tags map[string]any) *AiUsageActor {
	if tags == nil {
		return nil
	}
	text := func(value any) *string {
		switch v := value.(type) {
		case string:
			return &v
		case float64:
			return strPtr(wire.FormatNumber(v))
		case int:
			return strPtr(strconv.Itoa(v))
		case int64:
			return strPtr(strconv.FormatInt(v, 10))
		default:
			return nil
		}
	}
	id := firstNonNil(text(tags["chatter_user_id"]), text(tags["userID"]))
	login := text(tags["chatter_user_login"])
	name := firstNonNil(text(tags["username"]), text(tags["chatter_user_name"]))
	nonEmpty := func(v *string) *string {
		if v != nil && *v == "" {
			return nil
		}
		return v
	}
	id, login, name = nonEmpty(id), nonEmpty(login), nonEmpty(name)
	if id == nil && login == nil && name == nil {
		return nil
	}
	return &AiUsageActor{ID: id, Login: login, Name: name}
}

// ToPolarUsageMetadata mirrors toPolarUsageMetadata.
func ToPolarUsageMetadata(ctx AiUsageContext) PolarUsageMetadataShape {
	return PolarUsageMetadataShape{
		SchemaVersion:   ctx.SchemaVersion,
		PricingVersion:  ctx.PricingVersion,
		EntryID:         ctx.EntryID,
		RequestID:       ctx.RequestID,
		ParentRequestID: optionalText(ctx.ParentRequestID),
		EntryKind:       ctx.EntryKind,
		Category:        ctx.Category,
		Operation:       ctx.Operation,
		UsageSource:     ctx.Source,
		Provider:        ctx.Provider,
		Model:           optionalText(ctx.Model),
		ChannelID:       optionalText(ctx.ChannelID),
		Quantity:        optionalFinite(ctx.Quantity),
		Unit:            ctx.Unit,
		ResourceType:    ctx.ResourceType,
		ResourceID:      optionalText(ctx.ResourceID),
	}
}

// EnrichPolarUsageMetadata merges accounting metadata with usage metadata.
func EnrichPolarUsageMetadata(accounting map[string]any, ctx AiUsageContext) map[string]any {
	out := make(map[string]any, len(accounting)+16)
	for key, value := range accounting {
		out[key] = value
	}
	metadata := ToPolarUsageMetadata(ctx)
	// Build keys explicitly to preserve optional omission semantics.
	out["schema_version"] = metadata.SchemaVersion
	out["pricing_version"] = metadata.PricingVersion
	out["entry_id"] = metadata.EntryID
	out["request_id"] = metadata.RequestID
	if metadata.ParentRequestID != nil {
		out["parent_request_id"] = *metadata.ParentRequestID
	}
	out["entry_kind"] = metadata.EntryKind
	out["category"] = metadata.Category
	out["operation"] = metadata.Operation
	out["usage_source"] = metadata.UsageSource
	out["provider"] = metadata.Provider
	if metadata.Model != nil {
		out["model"] = *metadata.Model
	}
	if metadata.ChannelID != nil {
		out["channel_id"] = *metadata.ChannelID
	}
	if metadata.Quantity != nil {
		out["quantity"] = *metadata.Quantity
	}
	if metadata.Unit != nil {
		out["unit"] = *metadata.Unit
	}
	if metadata.ResourceType != nil {
		out["resource_type"] = *metadata.ResourceType
	}
	if metadata.ResourceID != nil {
		out["resource_id"] = *metadata.ResourceID
	}
	return out
}
