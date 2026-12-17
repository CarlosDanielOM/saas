package polar

import (
	"context"
	"errors"
	"math"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"dimacron/internal/doc"
	"dimacron/internal/platform"
	"dimacron/internal/wire"
)

func receiptCostUSD(metadata map[string]any, receipt map[string]any) *float64 {
	if receipt != nil {
		if raw, exists := receipt["costUsd"]; exists {
			if number, ok := platform.FiniteNumber(raw); ok && number >= 0 {
				return &number
			}
			return nil
		}
	}
	if _, hasLLM := metadata["_llm"]; hasLLM {
		if cost, ok := metadata["cost"].(float64); ok && !math.IsNaN(cost) && !math.IsInf(cost, 0) && cost > 0 {
			return &cost
		}
	}
	return nil
}

func classifyAdjustment(context usageContext) any {
	if context.entryKind != "adjustment" {
		return nil
	}
	source := context.source
	operation := context.operation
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
	default:
		return "other"
	}
}

func safeReceiptCategory(category string) string {
	switch category {
	case "tts", "ai_chat", "ai_agent", "memory", "clip_recommendation", "credit_adjustment", "other", "uncategorized":
		return category
	default:
		return "uncategorized"
	}
}

func nullableString(value any) *string {
	text, ok := value.(string)
	if !ok {
		return nil
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	text = doc.LimitRunes(text, 128)
	return &text
}

func receiptActor(actorValue any) (*string, *string, *string) {
	actor := doc.Map(map[string]any{"actor": actorValue}, "actor")
	if actor == nil {
		return nil, nil, nil
	}
	var actorID *string
	var actorLogin *string
	var actorName *string

	id := doc.String(actor, "id")
	id = strings.TrimSpace(id)
	if isTwitchID(id) {
		actorID = &id
	}
	login := strings.ToLower(strings.TrimSpace(doc.String(actor, "login")))
	if isTwitchLogin(login) {
		actorLogin = &login
	}
	rawName := doc.String(actor, "name")
	if rawName != "" {
		rawName = stripControlCharacters(rawName)
		rawName = strings.TrimSpace(rawName)
		rawName = doc.LimitRunes(rawName, 64)
		if rawName != "" {
			actorName = &rawName
		}
	}
	return actorID, actorLogin, actorName
}

func isTwitchID(value string) bool {
	if len(value) < 1 || len(value) > 20 {
		return false
	}
	for i := 0; i < len(value); i++ {
		if value[i] < '0' || value[i] > '9' {
			return false
		}
	}
	return true
}

func isTwitchLogin(value string) bool {
	if len(value) < 1 || len(value) > 25 {
		return false
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' {
			continue
		}
		return false
	}
	return true
}

func stripControlCharacters(value string) string {
	var out strings.Builder
	out.Grow(len(value))
	for i := 0; i < len(value); i++ {
		c := value[i]
		if c <= 0x1f || c == 0x7f {
			continue
		}
		out.WriteByte(c)
	}
	return out.String()
}

func receiptFiniteCost(costUSD *float64) *float64 {
	if costUSD == nil {
		return nil
	}
	value := *costUSD
	if math.IsNaN(value) || math.IsInf(value, 0) || value < 0 {
		return nil
	}
	return &value
}

func buildQueuedReceipt(context usageContext, channelID, customerID string, credits float64, costUSD *float64, now time.Time) map[string]any {
	if channelID == "" || customerID == "" || math.IsNaN(credits) || math.IsInf(credits, 0) {
		return nil
	}
	receipt := context.receipt
	var source any
	if value := nullableString(receipt["source"]); value != nil {
		source = *value
	} else {
		source = context.source
	}
	model := context.model
	if model == "" {
		if value := nullableString(receipt["model"]); value != nil {
			model = *value
		}
	}
	var requestID any
	if context.requestID != "" {
		requestID = context.requestID
	}
	var modelValue any
	if model != "" {
		modelValue = model
	}
	var unitValue any
	if context.unit != "" {
		unitValue = context.unit
	}
	var resourceTypeValue any
	if context.resourceType != "" {
		resourceTypeValue = context.resourceType
	}
	var resourceIDValue any
	if context.resourceID != "" {
		resourceIDValue = context.resourceID
	}
	document := map[string]any{
		"channelID":      channelID,
		"customerId":     customerID,
		"id":             context.entryID,
		"requestId":      requestID,
		"occurredAt":     wire.FormatISO(now),
		"entryKind":      context.entryKind,
		"category":       safeReceiptCategory(context.category),
		"operation":      context.operation,
		"source":         source,
		"adjustmentType": classifyAdjustment(context),
		"provider":       context.provider,
		"model":          modelValue,
		"quantity":       floatOrNil(context.quantity),
		"unit":           unitValue,
		"credits":        credits,
		"resourceType":   resourceTypeValue,
		"resourceId":     resourceIDValue,
		"itemized":       true,
	}
	actorID, actorLogin, actorName := receiptActor(receipt["actor"])
	if actorID != nil {
		document["actorId"] = *actorID
	}
	if actorLogin != nil {
		document["actorLogin"] = *actorLogin
	}
	if actorName != nil {
		document["actorName"] = *actorName
	}
	if voice := nullableString(receipt["voice"]); voice != nil {
		document["voice"] = *voice
	}
	if cost := receiptFiniteCost(costUSD); cost != nil {
		document["costUsd"] = *cost
	}
	if receiptSource := nullableString(receipt["source"]); receiptSource != nil {
		document["receiptSource"] = *receiptSource
	}
	return document
}

func floatOrNil(value *float64) any {
	if value == nil {
		return nil
	}
	return *value
}

func (c *Client) enqueueReceipt(ctx context.Context, cache redis.UniversalClient, receipt map[string]any) error {
	if receipt == nil {
		return nil
	}
	if cache == nil {
		return errors.New("Polar cache client is not configured")
	}
	document := make(map[string]any, len(receipt)+1)
	for key, value := range receipt {
		document[key] = value
	}
	document["enqueuedAt"] = wire.FormatISO(c.now())
	body, err := wire.MarshalJSON(document)
	if err != nil {
		return err
	}
	return cache.RPush(ctx, receiptQueueKey, string(body)).Err()
}
