package commandai

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"time"

	"dimacron/internal/platform"
)

func syncAiCreditExhaustionStatus(ctx context.Context, cache Cache, channelID string, exhausted bool) error {
	keys := []string{"twitch:" + channelID + ":ai:exhaust", channelID + ":ai:exhaust"}
	for _, key := range keys {
		if exhausted {
			if err := cache.Set(ctx, key, "true", 0); err != nil {
				return err
			}
		} else {
			if err := cache.Del(ctx, key); err != nil {
				return err
			}
		}
	}
	return nil
}

func isAiCreditsExhausted(ctx context.Context, deps *Deps, channelID string) (bool, error) {
	if channelID == "" {
		return false, nil
	}
	if deps == nil || deps.Cache == nil {
		return false, errors.New("cache client is not configured")
	}
	cache := deps.Cache
	canonical, err := cache.Exists(ctx, "twitch:"+channelID+":ai:exhaust")
	if err != nil {
		return false, err
	}
	legacy, err := cache.Exists(ctx, channelID+":ai:exhaust")
	if err != nil {
		return false, err
	}
	if canonical == 1 || legacy == 1 {
		if canonical != 1 || legacy != 1 {
			if err := syncAiCreditExhaustionStatus(ctx, cache, channelID, true); err != nil {
				return false, err
			}
		}
		return true, nil
	}
	cached, found, err := cache.Get(ctx, "twitch:"+channelID+":ai:credits")
	if err != nil {
		return false, err
	}
	if !found || cached == "" {
		return false, nil
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(cached), &parsed); err != nil {
		return false, nil
	}
	status, _ := parsed["status"].(string)
	exhausted := status == "exhausted"
	if available, ok := parsed["available"].(bool); ok && available {
		if balance, ok := floatField(parsed, "balance"); ok && balance <= 0 {
			exhausted = true
		}
	}
	if exhausted {
		if err := syncAiCreditExhaustionStatus(ctx, cache, channelID, true); err != nil {
			return false, err
		}
		return true, nil
	}
	return false, nil
}

func generateTimeLeftToNextMonthInSeconds(now time.Time) float64 {
	dayOfMonth := now.Day()
	timeLeft := 30 - dayOfMonth
	timeLeftSeconds := float64(timeLeft*24*3600) -
		float64(now.Hour()*3600) -
		float64(now.Minute()*60) -
		float64(now.Second()) -
		float64(now.Nanosecond()/int(time.Millisecond))
	if timeLeftSeconds < 3600 {
		return 3600
	}
	return timeLeftSeconds
}

func usageActorFromTags(tags ChatMessageTags) map[string]any {
	idText := firstNonEmpty(tags.ChatterUserID, tags.UserID)
	loginText := tags.ChatterUserLogin
	nameText := firstNonEmpty(tags.Username, tags.ChatterUserName)
	if idText == "" && loginText == "" && nameText == "" {
		return nil
	}
	actor := map[string]any{"id": nil, "login": nil, "name": nil}
	if idText != "" {
		actor["id"] = idText
	}
	if loginText != "" {
		actor["login"] = loginText
	}
	if nameText != "" {
		actor["name"] = nameText
	}
	return actor
}

func trackUsage(
	ctx context.Context,
	deps *Deps,
	channelID string,
	streamer Streamer,
	usageData map[string]any,
	model string,
	reason string,
	requestID string,
	parentRequestID string,
	actor map[string]any,
	tally *AiGrowthTally,
) error {
	if usageData == nil || channelID == "" {
		return nil
	}
	tallyAiUsage(tally, usageData, streamer.PolarSHCustomerID != "")
	if deps == nil || deps.Cache == nil {
		return errors.New("cache client is not configured")
	}
	dispatchAIWork(deps, ctx, func(workCtx context.Context) {
		trackUsageSideEffects(workCtx, deps, channelID, streamer, usageData, model, reason, requestID, parentRequestID, actor)
	})
	return nil
}

func trackUsageSideEffects(
	ctx context.Context,
	deps *Deps,
	channelID string,
	streamer Streamer,
	usageData map[string]any,
	model string,
	reason string,
	requestID string,
	parentRequestID string,
	actor map[string]any,
) {
	cacheKey := channelID + ":chatbot:usage"
	usageFields := []struct {
		field string
		value int64
	}{
		{"total_tokens", usageInteger(usageData, "total_tokens")},
		{"prompt_tokens", usageInteger(usageData, "prompt_tokens")},
		{"completion_tokens", usageInteger(usageData, "completion_tokens")},
	}
	cacheFailed := false
	for _, item := range usageFields {
		if _, err := deps.Cache.HIncrBy(ctx, cacheKey, item.field, item.value); err != nil {
			cacheFailed = true
			deps.logError(ctx, "trackUsage", "Cache error tracking AI usage", map[string]any{
				"function": "trackUsage",
				"error":    "Cache error tracking AI usage",
				"err":      boundFieldText(err.Error(), 256),
			}, platform.LogDestinationBoth, channelID)
			break
		}
	}
	if !cacheFailed {
		ttlSeconds := generateTimeLeftToNextMonthInSeconds(deps.rawClock().Now())
		if err := deps.Cache.Expire(ctx, cacheKey, time.Duration(ttlSeconds*float64(time.Second))); err != nil {
			deps.logError(ctx, "trackUsage", "Cache error tracking AI usage", map[string]any{
				"function": "trackUsage",
				"error":    "Cache error tracking AI usage",
				"err":      boundFieldText(err.Error(), 256),
			}, platform.LogDestinationBoth, channelID)
		}
	}

	promptCost, completionCost, _, _ := usageCostDetails(usageData)
	actualCost := promptCost + completionCost
	if math.IsNaN(actualCost) || math.IsInf(actualCost, 0) {
		actualCost = 0
	}

	if streamer.PolarSHCustomerID != "" {
		if deps.Polar == nil {
			deps.logWarn(ctx, "trackUsage", "Polar integration is not configured", map[string]any{
				"function":  "trackUsage",
				"channelID": channelID,
			}, platform.LogDestinationBoth, channelID)
			return
		}
		var receiptCost any
		if reported := providerReportedCostUSD(usageData); reported != nil {
			receiptCost = *reported
		} else {
			receiptCost = nil
		}
		usageMap := map[string]any{
			"requestId":       requestID,
			"parentRequestId": parentRequestID,
			"source":          "chat",
			"provider":        "openrouter",
			"resourceType":    "llm_generation",
			"receipt": map[string]any{
				"actor":   actor,
				"costUsd": receiptCost,
			},
		}
		providerCost := actualCost
		aiUsage := platform.AIUsage{
			CustomerID:      streamer.PolarSHCustomerID,
			ChannelID:       channelID,
			Reason:          reason,
			ProviderCostUSD: &providerCost,
			LLM: &platform.LLMUsage{
				Model:            model,
				PromptTokens:     int(usageInteger(usageData, "prompt_tokens")),
				CompletionTokens: int(usageInteger(usageData, "completion_tokens")),
				TotalTokens:      int(usageInteger(usageData, "total_tokens")),
			},
			Usage: usageMap,
			Mode:  "batch",
		}
		if _, err := deps.Polar.SendAIUsage(ctx, aiUsage); err != nil {
			deps.logWarn(ctx, "trackUsage", "Failed to track PolarSH usage", map[string]any{
				"function":  "trackUsage",
				"channelID": channelID,
				"error":     boundFieldText(err.Error(), 256),
			}, platform.LogDestinationBoth, channelID)
		}
	}
}
