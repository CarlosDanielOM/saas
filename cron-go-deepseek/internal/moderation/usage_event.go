package moderation

import "dimacron/internal/platform"

// ModerationUsageEvent builds the ai_usage payload for one completed charge.
func ModerationUsageEvent(decision *ModerationDecision) platform.AIUsage {
	charged := decision.Charge.Credits > 0
	costUSD := decision.Cost
	if charged {
		if decision.Charge.BillableCostUSD != nil {
			costUSD = *decision.Charge.BillableCostUSD
		} else {
			costUSD = 0
		}
	}
	credits := int64(0)
	if charged {
		credits = decision.Charge.Credits
	}
	actor := map[string]any{
		"id":   decision.UserID,
		"name": decision.Username,
	}
	if decision.UserLoginPresent || decision.UserLogin != "" {
		actor["login"] = decision.UserLogin
	}
	receipt := map[string]any{
		"actor":   actor,
		"costUsd": decision.Cost,
	}
	usage := map[string]any{
		"requestId":    decision.ID,
		"operation":    "contextual_moderation",
		"category":     "other",
		"source":       "moderation",
		"provider":     "openrouter",
		"resourceType": "llm_generation",
		"resourceId":   decision.MessageID,
		"receipt":      receipt,
	}
	providerCost := costUSD
	chargeCredits := charged
	return platform.AIUsage{
		CustomerID:      decision.Charge.CustomerID,
		ChannelID:       decision.ChannelID,
		EntryID:         decision.Charge.ExternalID,
		Reason:          "contextual_moderation",
		ProviderCostUSD: &providerCost,
		Credits:         credits,
		LLM: &platform.LLMUsage{
			Model:            decision.Model,
			PromptTokens:     int(decision.InputTokens),
			CompletionTokens: 0,
			TotalTokens:      int(decision.InputTokens),
		},
		Usage:         usage,
		Mode:          "cache",
		ChargeCredits: &chargeCredits,
	}
}
