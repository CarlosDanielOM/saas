// Package registry lists every supervised cron worker in launch order.
package registry

import (
	"dimacron/internal/core"
	"dimacron/internal/jobs/activationreminder"
	"dimacron/internal/jobs/aiusagebackfill"
	"dimacron/internal/jobs/aiusagereceipts"
	"dimacron/internal/jobs/billingemails"
	"dimacron/internal/jobs/chatlogretention"
	"dimacron/internal/jobs/creditgifts"
	"dimacron/internal/jobs/dashboardactivity"
	"dimacron/internal/jobs/domainevents"
	"dimacron/internal/jobs/duel"
	"dimacron/internal/jobs/eventsubreconciliation"
	"dimacron/internal/jobs/followdefense"
	"dimacron/internal/jobs/followdefenseactions"
	"dimacron/internal/jobs/followdefensebaseline"
	"dimacron/internal/jobs/followledger"
	"dimacron/internal/jobs/freecreditreset"
	"dimacron/internal/jobs/goals"
	"dimacron/internal/jobs/growthcommercial"
	"dimacron/internal/jobs/growthdelivery"
	"dimacron/internal/jobs/mediaoptimize"
	"dimacron/internal/jobs/raidanalytics"
	"dimacron/internal/jobs/raidsessions"
	"dimacron/internal/jobs/rouletteactions"
	"dimacron/internal/jobs/roulettecompletion"
	"dimacron/internal/jobs/semanticmoderation"
	"dimacron/internal/jobs/streamactivity"
	"dimacron/internal/jobs/streamanalytics"
	"dimacron/internal/jobs/streammemory"
	"dimacron/internal/jobs/temporaryroles"
	"dimacron/internal/jobs/timer"
	"dimacron/internal/jobs/ttsusage"
	"dimacron/internal/jobs/vodcliprecommender"
	"dimacron/internal/jobs/widgets"
)

// workers mirrors WORKERS in dimabot/src/workers/cron.index.ts: same names,
// order, enable variables and metric prefixes (the TS entry file name without
// ".worker.js"; two entries keep their dashed file names). billing-emails has no TS version.
var workers = [...]core.Worker{
	{Name: "dashboard-activity", Prefix: "dashboard_activity", Run: dashboardactivity.Run},
	{Name: "raid-analytics", Prefix: "raid_analytics", Run: raidanalytics.Run},
	{Name: "stream-activity", Prefix: "stream_activity", Run: streamactivity.Run},
	{Name: "goals", Prefix: "goals", Run: goals.Run},
	{Name: "duel", Prefix: "duel", Run: duel.Run},
	{Name: "widgets", Prefix: "widgets", Run: widgets.Run},
	{Name: "credit-gifts", Prefix: "credit_gifts", Run: creditgifts.Run},
	{Name: "semantic-moderation", Prefix: "semantic_moderation", Run: semanticmoderation.Run},
	{Name: "roulette-actions", Prefix: "roulette-actions", Run: rouletteactions.Run},
	{Name: "roulette-completion", Prefix: "roulette_completion", Run: roulettecompletion.Run},
	{Name: "follow-defense-baseline", Prefix: "follow_defense_baseline", Run: followdefensebaseline.Run},
	{Name: "raid-sessions", Prefix: "raid_sessions", Run: raidsessions.Run},
	{Name: "follow-defense-actions", Prefix: "follow_defense_actions", Run: followdefenseactions.Run},
	{Name: "follow-defense", Prefix: "follow_defense", Run: followdefense.Run},
	{Name: "follow-ledger", Prefix: "follow_ledger", Run: followledger.Run},
	{Name: "stream-analytics", Prefix: "stream_analytics", Run: streamanalytics.Run},
	{Name: "domain-events", Prefix: "domain_events", Run: domainevents.Run},
	{Name: "eventsub-reconciliation", Prefix: "eventsub_reconciliation", EnabledEnv: "EVENTSUB_RECONCILIATION_ENABLED", Run: eventsubreconciliation.Run},
	{Name: "free-credit-reset", Prefix: "free_credit_reset", EnabledEnv: "FREE_CREDIT_RESET_ENABLED", Run: freecreditreset.Run},
	{Name: "ai-usage-receipts", Prefix: "ai_usage_receipts", EnabledEnv: "AI_USAGE_RECEIPTS_ENABLED", Run: aiusagereceipts.Run},
	{Name: "ai-usage-backfill", Prefix: "ai_usage_backfill", EnabledEnv: "AI_USAGE_BACKFILL_ENABLED", Run: aiusagebackfill.Run},
	{Name: "tts-usage", Prefix: "tts_usage", Run: ttsusage.Run},
	{Name: "stream-memory", Prefix: "stream_memory", Run: streammemory.Run},
	{Name: "temporary-roles", Prefix: "temporary_roles", Run: temporaryroles.Run},
	{Name: "timer", Prefix: "timer", Run: timer.Run},
	{Name: "activation-reminder", Prefix: "activation-reminder", Run: activationreminder.Run},
	{Name: "vod-clip-recommender", Prefix: "vod_clip_recommender", Run: vodcliprecommender.Run},
	{Name: "chat-log-retention", Prefix: "chat_log_retention", EnabledEnv: "CHAT_LOG_RETENTION_ENABLED", Run: chatlogretention.Run},
	{Name: "media-optimize", Prefix: "media_optimize", EnabledEnv: "MEDIA_OPTIMIZE_ENABLED", Run: mediaoptimize.Run},
	{Name: "growth-commercial", Prefix: "growth_commercial", EnabledEnv: "GROWTH_COMMERCIAL_ENABLED", Run: growthcommercial.Run},
	{Name: "growth-delivery", Prefix: "growth_delivery", EnabledEnv: "GROWTH_DELIVERY_ENABLED", Run: growthdelivery.Run},
	{Name: "billing-emails", Prefix: "billing_emails", EnabledEnv: "BILLING_EMAILS_ENABLED", Run: billingemails.Run},
}

// All returns a fresh copy of every worker in launch order.
func All() []core.Worker {
	out := make([]core.Worker, len(workers))
	copy(out, workers[:])
	return out
}

// Lookup finds a worker by its exact name.
func Lookup(name string) (core.Worker, bool) {
	for _, w := range workers {
		if w.Name == name {
			return w, true
		}
	}
	return core.Worker{}, false
}
