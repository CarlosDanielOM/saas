package billing

import (
	"context"
	"encoding/json"
	"maps"
	"math"
	"regexp"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
)

const receiptQueue = "cron:ai-usage-receipts:queue"

func amount(v any) *float64 {
	if p, ok := v.(*float64); ok {
		if p == nil {
			return nil
		}
		v = *p
	}
	n, ok := number(v)
	if !ok || n < 0 {
		return nil
	}
	return &n
}

func ProviderReportedCostUSD(usage map[string]any) *float64 {
	details := object(usage["cost_details"])
	prompt := amount(details["upstream_inference_prompt_cost"])
	completion := amount(details["upstream_inference_completions_cost"])
	if prompt != nil || completion != nil {
		var sum float64
		if prompt != nil {
			sum += *prompt
		}
		if completion != nil {
			sum += *completion
		}
		sum = math.Round(sum*1e12) / 1e12
		return &sum
	}
	if upstream := amount(details["upstream_inference_cost"]); upstream != nil {
		return upstream
	}
	return amount(usage["cost"])
}

func receiptCost(m, details map[string]any) *float64 {
	if v, provided := details["costUsd"]; provided {
		return amount(v)
	}
	if cost := amount(m["cost"]); m["_llm"] != nil && cost != nil && *cost > 0 {
		return cost
	}
	return nil
}

func adjustment(m map[string]any) any {
	if m["entry_kind"] != "adjustment" {
		return nil
	}
	source, operation := m["usage_source"], m["operation"]
	switch {
	case source == "polar_meter_credit":
		return "native_grant"
	case source == "free_credit_reset" || source == "free_credit_reset_worker" || operation == "monthly_reset":
		return "monthly_reset"
	case source == "admin_credit_grant":
		return "manual_grant"
	case source == "credit_pack_purchase" || operation == "purchase_pack":
		return "purchased_pack"
	case operation == "refund":
		return "refund"
	case operation == "correction":
		return "correction"
	case source == "activation":
		return "activation"
	}
	return "other"
}
func safeCategory(category any) string {
	switch category {
	case "tts", "ai_chat", "ai_agent", "memory", "clip_recommendation", "credit_adjustment", "other":
		return category.(string)
	}
	return "uncategorized"
}

var twitchID = regexp.MustCompile("^[0-9]{1,20}$")
var twitchLogin = regexp.MustCompile("^[a-z0-9_]{1,25}$")

func buildReceipt(e Event, channelID string, details map[string]any, at time.Time) map[string]any {
	m := e.Metadata
	if channelID == "" || e.CustomerID == "" {
		return nil
	}
	if _, ok := number(m["credits"]); !ok {
		return nil
	}
	receipt := map[string]any{
		"channelID": channelID, "customerId": e.CustomerID, "id": e.ExternalID, "requestId": m["request_id"],
		"occurredAt": timestamp(at), "entryKind": m["entry_kind"], "category": safeCategory(m["category"]),
		"operation": m["operation"], "source": m["usage_source"], "adjustmentType": adjustment(m),
		"provider": m["provider"], "model": m["model"], "quantity": m["quantity"], "unit": m["unit"],
		"credits": m["credits"], "resourceType": m["resource_type"], "resourceId": m["resource_id"], "itemized": true,
	}
	if cost := receiptCost(m, details); cost != nil {
		receipt["costUsd"] = *cost
	}
	if list, ok := ReceiptDiscount(m["discount"], m["credits_list"], m["credits"]); ok {
		receipt["discount"], receipt["listCredits"] = BrandBannerDiscount, list
	}
	if source := limitText(text(details["source"]), 128); source != "" {
		receipt["source"] = source
		receipt["receiptSource"] = source
	}
	if model := limitText(text(details["model"]), 128); model != "" && receipt["model"] == nil {
		receipt["model"] = model
	}
	if voice := limitText(text(details["voice"]), 128); voice != "" {
		receipt["voice"] = voice
	}
	actor := object(details["actor"])
	if id := text(actor["id"]); twitchID.MatchString(id) {
		receipt["actorId"] = id
	}
	if login := strings.ToLower(text(actor["login"])); twitchLogin.MatchString(login) {
		receipt["actorLogin"] = login
	}
	name := strings.Map(func(r rune) rune {
		if r < 32 || r == 127 {
			return -1
		}
		return r
	}, text(actor["name"]))
	if name = limitText(strings.TrimSpace(name), 64); name != "" {
		receipt["actorName"] = name
	}
	return receipt
}

func (c *Client) EnqueueReceipt(ctx context.Context, receipt map[string]any) error {
	if receipt == nil {
		return nil
	}
	cache, err := c.env.Redis.Client(ctx, "enqueueAiUsageReceipt")
	if err != nil {
		return err
	}
	return c.enqueue(ctx, cache, maps.Clone(receipt))
}

func (c *Client) enqueue(ctx context.Context, cache *redis.Client, receipt map[string]any) error {
	if receipt == nil {
		return nil
	}
	receipt["enqueuedAt"] = timestamp(c.env.Clock.Now())
	raw, err := json.Marshal(receipt)
	if err != nil {
		return err
	}
	return cache.RPush(ctx, receiptQueue, string(raw)).Err()
}
