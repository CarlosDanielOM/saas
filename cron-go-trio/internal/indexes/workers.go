package indexes

import "strings"

// Resolve the normalized process flags on first use, after CLI validation or
// lab configuration. A domain child initializes only its own projections.
// Direct worker calls without launch flags use the setup caller label.
func ForWorker(args []string, caller string) []*Schema {
	var worker, consumer string
	for _, arg := range args {
		if name, ok := strings.CutPrefix(arg, "--worker="); ok {
			worker = name
		}
		if id, ok := strings.CutPrefix(arg, "--consumer="); ok {
			consumer = id
		}
	}
	if worker == "domain-events" || worker == "" {
		if consumer != "" {
			return domainConsumer(consumer)
		}
		if id, ok := strings.CutPrefix(caller, "DomainEventsWorker:"); ok {
			return domainConsumer(id)
		}
	}
	if worker == "" {
		worker = caller
	}
	switch worker {
	case "stream-activity":
		return []*Schema{activities, aggregates}
	case "dashboard-activity":
		return []*Schema{activities, dashboardDaily, dashboardSummary, insights, sessions, snapshots}
	case "stream-analytics", "StreamAnalyticsWorker":
		return []*Schema{sessions, snapshots}
	case "stream-memory", "StreamMemoryWorker":
		return []*Schema{sessions}
	case "raid-analytics", "raid-history-v1":
		return []*Schema{raidSummary, raidHistory}
	case "raid-sessions", "follow-defense-v1":
		return []*Schema{raidSessions, raidFollowers, raidRequests, actions, controls}
	case "follow-defense", "follow_defense":
		return []*Schema{hateSources, attackLogs, actions, controls, raidSessions, raidFollowers, raidRequests, variables}
	case "follow-defense-actions":
		return []*Schema{actions, controls, attackLogs, raidRequests, variables}
	case "follow-defense-baseline":
		return []*Schema{follows, sessions, attackLogs}
	case "follow-ledger", "FollowLedgerWorker":
		return []*Schema{follows}
	case "temporary-roles", "TemporaryRolesWorker":
		return []*Schema{moderators}
	case "semantic-moderation", "SemanticModerationWorker":
		return []*Schema{decisions, variationCaches, variationJobs}
	case "ai-usage-receipts", "AiUsageReceiptsWorker", "ai-usage-backfill", "AiUsageBackfillWorker", "PolarPlanProjection":
		return []*Schema{receipts, dailies, ledgerStates, dashboards}
	case "growth-commercial":
		return []*Schema{receipts}
	case "billing-emails":
		return []*Schema{billingEmails}
	case "tts-usage":
		return []*Schema{pendingSpeech}
	case "credit-gifts":
		return []*Schema{gifts}
	case "goals", "goals-completion":
		return []*Schema{follows, subscriptions, variables}
	case "timer", "TimerWorker":
		return []*Schema{commands, rewards, variables}
	case "duel", "duel-completion":
		return []*Schema{duels, results, restores}
	case "widgets", "widget-completion":
		return []*Schema{widgets, variables}
	case "roulette-actions":
		return []*Schema{roulette, variables}
	case "roulette-completion", "roulette-worker":
		return []*Schema{roulette}
	}
	return nil
}

func domainConsumer(id string) []*Schema {
	switch id {
	case "raid-history-v1":
		return []*Schema{raidSummary, raidHistory}
	case "stream-timeline-v1":
		return []*Schema{sessions, markers, activities}
	case "stream-analytics-v1":
		return []*Schema{sessions, subscriptions}
	case "follow-defense-v1":
		return []*Schema{raidSessions, raidFollowers, raidRequests, actions, controls}
	case "polar-plan-v1":
		return []*Schema{receipts, dailies, ledgerStates, dashboards}
	case "polar-gifts-v1":
		return []*Schema{gifts}
	case "chat-announcements-v1":
		return []*Schema{variables}
	case "widget-actions-v1":
		return []*Schema{widgets}
	}
	return nil
}

// Optional features are shared across unrelated jobs. Only prepare them
// when that feature requests the process database.
func ForCaller(caller string) []*Schema {
	switch caller {
	case "AST variables":
		return []*Schema{variables}
	case "AST functions":
		return []*Schema{moderators}
	case "ActivityLog":
		return []*Schema{activityLog}
	case "Availability":
		return []*Schema{commands, rewards}
	case "roulette":
		return []*Schema{roulette}
	case "raid-sessions":
		return []*Schema{raidSessions, raidFollowers, raidRequests, actions, controls}
	case "trackTtsUsage":
		return []*Schema{pendingSpeech}
	case "stream_stats", "growth-producer":
		return []*Schema{sessions}
	}
	return nil
}
