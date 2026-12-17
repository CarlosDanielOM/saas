// Package collections holds the shared MongoDB collection names used by the Go
// cron port. The values are the Mongoose pluralized collection names confirmed
// against the TypeScript schemas and ops fixtures and must not be renamed.
package collections

const (
	DomainEvents           = "domain_events"
	DomainEventDeliveries  = "domain_event_deliveries"
	DomainEventCheckpoints = "domain_event_checkpoints"

	ActivityLogs = "activity_logs"

	RaidAnalyticsHistories = "raid_analytics_histories"
	RaidAnalyticsSummaries = "raid_analytics_summaries"
	RaidSessions           = "raid_sessions"
	RaidFollowers          = "raid_followers"
	RaidModerationRequests = "raid_moderation_requests"

	FollowDefenseActions  = "follow_defense_actions"
	FollowDefenseControls = "follow_defense_controls"

	ModerationChatters        = "moderation_chatters"
	ModerationDecisions       = "moderation_decisions"
	ModerationVariationCaches = "moderation_variation_caches"
	ModerationVariationJobs   = "moderation_variation_jobs"
)
