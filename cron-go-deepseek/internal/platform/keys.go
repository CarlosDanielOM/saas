package platform

import (
	"time"

	"dimacron/internal/collections"
)

// Shared key and collection literals from the TypeScript workers. Job-specific
// lock, queue and state keys stay with the job that owns them; these values are
// shared across packages and must not be renamed.
const (
	LoggerKeyPrefix       = "logger:"
	LoggerDefaultPlatform = "twitch"
	LoggerDefaultChannel  = "global"
	LoggerTTL             = 7 * 24 * time.Hour

	ObservabilityInboxKey    = "observability:v1:inbox"
	ObservabilityOverflowKey = "observability:v1:overflow"

	CronJobsQueueKey      = "cron:jobs:queue"
	CronJobsDeadLetterKey = "cron:jobs:dead-letter"
	CronJobsDedupePrefix  = "cron:jobs:dedupe"

	GrowthHealthCollection              = "growth_health"
	GrowthOutboxCollection              = "growth_outbox"
	GrowthProductOutboxCollection       = "growth_product_outbox"
	GrowthDeliveryPreferencesCollection = "growth_delivery_preferences"
	GrowthCommercialStateCollection     = "growth_commercial_state"

	DomainEventCollection           = collections.DomainEvents
	DomainEventDeliveryCollection   = collections.DomainEventDeliveries
	DomainEventCheckpointCollection = collections.DomainEventCheckpoints

	ASTTimersPendingKey = "ast:timers:pending"
)

// LoggerKey builds the cache log key logger:<platform>:<channelId>:<level>:<logId>.
func LoggerKey(platform, channelID, level, logID string) string {
	return LoggerKeyPrefix + platform + ":" + channelID + ":" + level + ":" + logID
}

// CronJobsDedupeKey builds the cron job dedupe key for one token.
func CronJobsDedupeKey(token string) string {
	return CronJobsDedupePrefix + ":" + token
}

// CronJobsAcceptanceKey builds the automatic session acceptance marker used by
// stream_offline jobs.
func CronJobsAcceptanceKey(job, channelID, sessionID string) string {
	return "cron:jobs:accepted:" + job + ":" + channelID + ":" + sessionID
}

// ASTTimerJobKey builds the per-job Redis key ast:timers:job:<id>.
func ASTTimerJobKey(id string) string {
	return "ast:timers:job:" + id
}

// ASTTimerChannelKey builds the per-channel index ast:timers:channel:<channelID>.
func ASTTimerChannelKey(channelID string) string {
	return "ast:timers:channel:" + channelID
}
