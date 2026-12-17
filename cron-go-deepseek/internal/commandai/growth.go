package commandai

import (
	"context"

	"dimacron/internal/integrations/growth"
)

// AiGrowthTally mirrors AiGrowthTally from growth_producers.ts.
type AiGrowthTally struct {
	Calls   int64
	Tokens  int64
	Credits int64
}

func newAiGrowthTally() *AiGrowthTally {
	return &AiGrowthTally{}
}

func llmCreditsForCost(costUSD float64) int64 {
	return growth.LLMCreditsForCost(costUSD)
}

func tallyAiUsage(tally *AiGrowthTally, usage map[string]any, charged bool) {
	if tally == nil || usage == nil {
		return
	}
	tally.Calls += 1
	tokenValue := jsNumber(usage["total_tokens"])
	if isSafeInteger(tokenValue) && tokenValue > 0 {
		tally.Tokens += int64(tokenValue)
	}
	if charged {
		prompt, completion, hasPrompt, hasCompletion := usageCostDetails(usage)
		if hasPrompt || hasCompletion {
			cost := prompt + completion
			tally.Credits += llmCreditsForCost(cost)
		}
	}
}

func safeRecordGrowth(ctx context.Context, deps *Deps, channelID string, milestone growth.Milestone) {
	if deps == nil || deps.Growth == nil || channelID == "" {
		return
	}
	dispatchAIWork(deps, ctx, func(workCtx context.Context) {
		defer func() {
			_ = recover()
		}()
		deps.Growth.RecordChannel(workCtx, channelID, milestone, "twitch")
	})
}

func recordAiRequested(ctx context.Context, deps *Deps, channelID, requestID string) {
	if channelID == "" {
		return
	}
	receipt, ok := growth.GrowthReceipt(requestID)
	if !ok {
		return
	}
	safeRecordGrowth(ctx, deps, channelID, growth.Milestone{
		Type:    "module_metric",
		Module:  "ai",
		Metric:  "requests",
		Value:   1,
		Receipt: receipt,
	})
}

func positiveMetric(value int64) int64 {
	if value >= 1 && value <= 1_000_000_000 {
		return value
	}
	return 0
}

func recordAiAnswered(ctx context.Context, deps *Deps, channelID, requestID string, tally *AiGrowthTally) {
	receipt, ok := growth.GrowthReceipt(requestID)
	if !ok {
		return
	}
	occurredAt := deps.rawClock().Now()
	safeRecordGrowth(ctx, deps, channelID, growth.Milestone{
		Type:       "module_used",
		Module:     "ai",
		Receipt:    receipt,
		OccurredAt: occurredAt,
	})
	if tally == nil {
		return
	}
	if amount := positiveMetric(tally.Tokens); amount > 0 {
		safeRecordGrowth(ctx, deps, channelID, growth.Milestone{
			Type:       "module_metric",
			Module:     "ai",
			Metric:     "tokens",
			Value:      amount,
			Receipt:    receipt,
			OccurredAt: occurredAt,
		})
	}
	if amount := positiveMetric(tally.Credits); amount > 0 {
		safeRecordGrowth(ctx, deps, channelID, growth.Milestone{
			Type:       "module_metric",
			Module:     "ai",
			Metric:     "credits",
			Value:      amount,
			Receipt:    receipt,
			OccurredAt: occurredAt,
		})
	}
}
