package billing

import (
	"crypto/rand"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"
)

type Grant struct {
	CustomerID, ChannelID, ExternalID, Reason, AdminLogin, Source string
	Credits                                                       float64
}
type LLM struct {
	Model                                       string
	PromptTokens, CompletionTokens, TotalTokens int
}
type Usage struct {
	CustomerID, ChannelID, ExternalID, Reason, Mode string
	Cost                                            float64
	ProviderCost                                    *float64
	Credits                                         *float64
	Characters                                      *int
	LLM                                             *LLM
	NoCharge                                        bool
	// Discount is the logo banner discount input; the zero value never
	// discounts. _cost, LLM and voice cost never change; on the fixed-price
	// branch cost is our price, so it follows the discounted credits.
	Discount    Discount
	Usage       map[string]any
	OnProjected func()
}
type Result struct{ Queued bool }

func uuid() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

func object(v any) map[string]any {
	switch m := v.(type) {
	case map[string]any:
		return m
	case bson.M:
		return map[string]any(m)
	case bson.D:
		out := make(map[string]any, len(m))
		for _, e := range m {
			out[e.Key] = e.Value
		}
		return out
	}
	return nil
}
func text(v any) string { s, _ := v.(string); return strings.TrimSpace(s) }
func first(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
func limitText(s string, n int) string {
	i := 0
	for at := range s {
		if i == n {
			return s[:at]
		}
		i++
	}
	return s
}

type classification struct{ kind, category, operation, source, provider string }

var reasons = map[string]classification{
	"tts_fish":                {"usage", "tts", "synthesize", "tts_queue", "fish"},
	"tts_kokoro":              {"usage", "tts", "synthesize", "tts_queue", "kokoro"},
	"tts_minimax":             {"usage", "tts", "synthesize", "tts_queue", "minimax"},
	"tts_piper":               {"usage", "tts", "synthesize", "tts_queue", "piper"},
	"messages":                {"usage", "ai_chat", "message", "chat", "openrouter"},
	"harness_tools":           {"usage", "ai_chat", "tool_reasoning", "chat", "openrouter"},
	"harness_end":             {"usage", "ai_chat", "final_response", "chat", "openrouter"},
	"planner":                 {"usage", "ai_agent", "plan", "code_execution", "openrouter"},
	"coding_agent":            {"usage", "ai_agent", "generate_code", "code_execution", "openrouter"},
	"stream_summary":          {"usage", "memory", "stream_summary", "stream_offline", "openrouter"},
	"weekly_summary":          {"usage", "memory", "weekly_summary", "weekly_maintenance", "openrouter"},
	"monthly_summary":         {"usage", "memory", "monthly_summary", "monthly_maintenance", "openrouter"},
	"vod_clip_recommendation": {"usage", "clip_recommendation", "analyze_vod", "clip_recommendation", "openrouter"},
	"Free benefits":           {"adjustment", "credit_adjustment", "grant", "activation", "polar"},
}

func (u Usage) context() map[string]any {
	defaults, ok := reasons[u.Reason]
	if !ok {
		defaults = classification{"usage", "other", first(u.Reason, "usage"), "backend", "unknown"}
	}
	input := u.Usage
	id := text(first(u.ExternalID, text(input["entryId"])))
	if id == "" {
		id = "aiu_" + uuid()
	}
	m := map[string]any{
		"schema_version": 1, "pricing_version": "legacy-polar-math-v1", "entry_id": id, "request_id": first(text(input["requestId"]), id),
		"entry_kind": first(text(input["entryKind"]), defaults.kind), "category": first(text(input["category"]), defaults.category),
		"operation": first(text(input["operation"]), defaults.operation), "usage_source": first(text(input["source"]), defaults.source),
		"provider": first(text(input["provider"]), defaults.provider),
	}
	model, unit := text(input["model"]), text(input["unit"])
	quantity := input["quantity"]
	if u.Characters != nil {
		if quantity == nil {
			quantity = *u.Characters
		}
		unit = first(unit, "characters")
	}
	if u.LLM != nil {
		model = first(model, text(u.LLM.Model))
		if quantity == nil {
			quantity = u.LLM.TotalTokens
		}
		unit = first(unit, "tokens")
	}
	if q, ok := number(quantity); ok {
		m["quantity"] = q
	}
	for key, value := range map[string]string{
		"parent_request_id": text(input["parentRequestId"]), "model": model, "unit": unit,
		"channel_id":    first(text(input["channelID"]), text(u.ChannelID)),
		"resource_type": text(input["resourceType"]), "resource_id": text(input["resourceId"]),
	} {
		if value != "" {
			m[key] = value
		}
	}
	return m
}

// Keep the original display precision cap on rounded cents. Very small numbers
// use exponential notation, so leading fractional zeros do not consume the cap.
func roundedCents(usd, scale float64, width int) float64 {
	v := math.Round(usd*100*scale) / scale
	s := strconv.FormatFloat(v, 'f', -1, 64)
	if a := math.Abs(v); (a != 0 && a < 1e-6) || a >= 1e21 {
		s = strings.Replace(strconv.FormatFloat(v, 'e', -1, 64), "e-0", "e-", 1)
	}
	if len(s) <= width {
		return v
	}
	prefix := s[:width]
	for len(prefix) > 0 {
		parsed, err := strconv.ParseFloat(prefix, 64)
		if err == nil {
			return parsed
		}
		prefix = prefix[:len(prefix)-1]
	}
	return v
}

func (u Usage) event() (Event, error) {
	if u.CustomerID == "" {
		return Event{}, errors.New("customerId is required")
	}
	if !finite(u.Cost) || (u.Credits != nil && !finite(*u.Credits)) || (u.ProviderCost != nil && !finite(*u.ProviderCost)) {
		return Event{}, errors.New("nonfinite usage")
	}
	m := u.context()
	m["reason"], m["currency"] = u.Reason, "usd"
	cost, credits := u.Cost, math.Ceil(u.Cost*1000)
	switch {
	case u.LLM != nil:
		llm := u.LLM
		vendor, model := "unknown", "unknown"
		if llm.Model != "" {
			parts := strings.Split(llm.Model, "/")
			vendor = first(parts[0], "unknown")
			model = llm.Model
			if len(parts) > 1 {
				model = first(parts[1], model)
			}
			model, _, _ = strings.Cut(model, ":")
		}
		m["_cost"] = map[string]any{"currency": "usd", "amount": roundedCents(cost, 1e10, 17)}
		m["_llm"] = map[string]any{"vendor": vendor, "model": model, "inputTokens": llm.PromptTokens, "outputTokens": llm.CompletionTokens, "totalTokens": llm.TotalTokens}
		credits = math.Ceil(roundedCents(cost, 1e8, 12) * 1000)
	case u.Credits != nil:
		providerCost := cost
		if u.ProviderCost != nil {
			providerCost = *u.ProviderCost
		}
		m["_cost"] = map[string]any{"currency": "usd", "amount": math.Round(providerCost*100*1e8) / 1e8}
		credits = max(0, math.Ceil(*u.Credits))
		if u.Characters != nil {
			m["characters"] = *u.Characters
		}
	default:
		cost = math.Floor(cost*1e8+0.5) / 1e10
	}
	if u.NoCharge {
		credits = 0
	}
	// One place decides the discount; the Polar event, the local debit and the
	// receipt all read these credits.
	if discounted, list, ok := ResolveDiscount(credits, u.Discount); ok {
		credits = discounted
		if u.LLM == nil && u.Credits == nil {
			cost = math.Floor(discounted/1000*1e8+0.5) / 1e10
		}
		m["discount"], m["discount_bps"], m["credits_list"] = BrandBannerDiscount, BrandBannerDiscountBPS, list
	}
	m["cost"], m["credits"] = cost, credits
	return Event{Name: "ai_usage", CustomerID: u.CustomerID, ExternalID: m["entry_id"].(string), Metadata: m}, nil
}

func (g Grant) event() (Event, error) {
	if g.CustomerID == "" {
		return Event{}, errors.New("customerId is required")
	}
	credits := math.Floor(g.Credits)
	if !finite(credits) || credits <= 0 {
		return Event{}, errors.New("credits must be a positive number")
	}
	source := first(limitText(text(g.Source), 96), "admin_credit_grant")
	u := Usage{ExternalID: g.ExternalID, Reason: g.Reason, Usage: map[string]any{
		"entryKind": "adjustment", "category": "credit_adjustment", "operation": "grant", "source": source, "provider": "polar",
	}}
	m := u.context()
	m["credits"], m["cost"], m["currency"], m["reason"] = -credits, 0.0, "usd", g.Reason
	m["source"], m["adminLogin"] = source, first(g.AdminLogin, "unknown")
	return Event{Name: "ai_usage", CustomerID: g.CustomerID, ExternalID: m["entry_id"].(string), Metadata: m}, nil
}
