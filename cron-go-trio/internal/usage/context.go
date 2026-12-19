package usage

import "dimacron/internal/doc"

// Usage context (ai_usage_event.ts). Empty strings mean "not set".
const (
	SchemaVersion  = 1
	PricingVersion = "legacy-polar-math-v1"
)

// ReceiptDetails are receipt-only facts; they never reach Polar.
type ReceiptDetails struct {
	Actor   Actor
	CostUSD *float64
	Voice   any // string or nil
	Model   any
	Source  any
}

// ContextInput is AiUsageContextInput.
type ContextInput struct {
	EntryID, RequestID, ParentRequestID, EntryKind, Category, Operation, Source, Provider, Model, ChannelID string
	Quantity                                                                                                *float64
	Unit, ResourceType, ResourceID                                                                          string
	Receipt                                                                                                 *ReceiptDetails
}

// Context is AiUsageContext.
type Context struct {
	SchemaVersion                                    int
	PricingVersion                                   string
	EntryID, RequestID, ParentRequestID              string
	EntryKind, Category, Operation, Source, Provider string
	Model, ChannelID                                 string
	Quantity                                         *float64
	Unit, ResourceType, ResourceID                   string
	Receipt                                          *ReceiptDetails
}

type classification struct{ entryKind, category, operation, source, provider string }

func classifyLegacyReason(reason string) classification {
	switch reason {
	case "tts_fish", "tts_kokoro", "tts_minimax", "tts_piper":
		return classification{"usage", "tts", "synthesize", "tts_queue", reason[4:]}
	case "messages":
		return classification{"usage", "ai_chat", "message", "chat", "openrouter"}
	case "harness_tools":
		return classification{"usage", "ai_chat", "tool_reasoning", "chat", "openrouter"}
	case "harness_end":
		return classification{"usage", "ai_chat", "final_response", "chat", "openrouter"}
	case "planner":
		return classification{"usage", "ai_agent", "plan", "code_execution", "openrouter"}
	case "coding_agent":
		return classification{"usage", "ai_agent", "generate_code", "code_execution", "openrouter"}
	case "stream_summary":
		return classification{"usage", "memory", "stream_summary", "stream_offline", "openrouter"}
	case "weekly_summary":
		return classification{"usage", "memory", "weekly_summary", "weekly_maintenance", "openrouter"}
	case "monthly_summary":
		return classification{"usage", "memory", "monthly_summary", "monthly_maintenance", "openrouter"}
	case "vod_clip_recommendation":
		return classification{"usage", "clip_recommendation", "analyze_vod", "clip_recommendation", "openrouter"}
	case "Free benefits":
		return classification{"adjustment", "credit_adjustment", "grant", "activation", "polar"}
	}
	operation := reason
	if operation == "" {
		operation = "usage"
	}
	return classification{"usage", "other", operation, "backend", "unknown"}
}

// NewUUID returns a random version 4 UUID (crypto.randomUUID).
func NewUUID() string { return doc.NewUUID() }

// NewContext is createAiUsageContext.
func NewContext(reason string, in ContextInput) Context {
	c := classifyLegacyReason(reason)
	pick := func(value, fallback string) string {
		if v := doc.TrimSpace(value); v != "" {
			return v
		}
		return fallback
	}
	entryID := pick(in.EntryID, "aiu_"+NewUUID())
	ctx := Context{
		SchemaVersion: SchemaVersion, PricingVersion: PricingVersion,
		EntryID: entryID, RequestID: pick(in.RequestID, entryID), ParentRequestID: doc.TrimSpace(in.ParentRequestID),
		EntryKind: in.EntryKind, Category: in.Category,
		Operation: pick(in.Operation, c.operation), Source: pick(in.Source, c.source), Provider: pick(in.Provider, c.provider),
		Model: doc.TrimSpace(in.Model), ChannelID: doc.TrimSpace(in.ChannelID),
		Unit: in.Unit, ResourceType: in.ResourceType, ResourceID: doc.TrimSpace(in.ResourceID), Receipt: in.Receipt,
	}
	if ctx.EntryKind == "" {
		ctx.EntryKind = c.entryKind
	}
	if ctx.Category == "" {
		ctx.Category = c.category
	}
	if in.Quantity != nil && doc.IsFinite(*in.Quantity) {
		q := *in.Quantity
		ctx.Quantity = &q
	}
	return ctx
}

// PolarMetadata is toPolarUsageMetadata, in key order.
func (c Context) PolarMetadata() Object {
	o := Object{
		{"schema_version", c.SchemaVersion}, {"pricing_version", c.PricingVersion},
		{"entry_id", c.EntryID}, {"request_id", c.RequestID},
	}
	if c.ParentRequestID != "" {
		o = append(o, Field{"parent_request_id", c.ParentRequestID})
	}
	o = append(o, Field{"entry_kind", c.EntryKind}, Field{"category", c.Category}, Field{"operation", c.Operation},
		Field{"usage_source", c.Source}, Field{"provider", c.Provider})
	if c.Model != "" {
		o = append(o, Field{"model", c.Model})
	}
	if c.ChannelID != "" {
		o = append(o, Field{"channel_id", c.ChannelID})
	}
	if c.Quantity != nil {
		o = append(o, Field{"quantity", *c.Quantity})
	}
	if c.Unit != "" {
		o = append(o, Field{"unit", c.Unit})
	}
	if c.ResourceType != "" {
		o = append(o, Field{"resource_type", c.ResourceType})
	}
	if c.ResourceID != "" {
		o = append(o, Field{"resource_id", c.ResourceID})
	}
	return o
}

// ActorFromChatTags is usageActorFromChatTags; ok is false when empty.
func ActorFromChatTags(tags map[string]any) (Actor, bool) {
	if tags == nil {
		return Actor{}, false
	}
	text := func(key string) any {
		switch v := tags[key].(type) {
		case string:
			if v != "" {
				return v
			}
		case float64, int, int32, int64:
			if s := jsToString(v); s != "" {
				return s
			}
		}
		return nil
	}
	first := func(a, b any) any {
		if a != nil {
			return a
		}
		return b
	}
	actor := Actor{
		ID:    first(text("chatter_user_id"), text("userID")),
		Login: text("chatter_user_login"),
		Name:  first(text("username"), text("chatter_user_name")),
	}
	return actor, actor.ID != nil || actor.Login != nil || actor.Name != nil
}
