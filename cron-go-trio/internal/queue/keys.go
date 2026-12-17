package queue

import (
	"math"

	"dimacron/internal/core"
	"dimacron/internal/doc"
)

// Redis keys and job names, unchanged from the TypeScript producers.
const (
	JobsQueueKey      = "cron:jobs:queue"
	JobsDeadLetterKey = "cron:jobs:dead-letter"
	DedupePrefix      = "cron:jobs:dedupe"
	AcceptedPrefix    = "cron:jobs:accepted"

	StreamMemoryQueueKey      = "cron:stream-memory:queue"
	StreamMemoryProcessingKey = "cron:stream-memory:processing"
	StreamMemoryDeadLetterKey = "cron:stream-memory:dead-letter"
	StreamMemorySummaryJob    = "stream-memory-summary"
	StreamMemoryWeeklyJob     = "memory-maintenance-weekly"
	StreamMemoryMonthlyJob    = "memory-maintenance-monthly"

	ClipQueueKey      = "cron:clip-recommendations:queue"
	ClipProcessingKey = "cron:clip-recommendations:processing"
	ClipDeadLetterKey = "cron:clip-recommendations:dead-letter"
	ClipAnalysisJob   = "clip-recommendation-analysis"

	FollowLedgerJob          = "follow-ledger-sync"
	FollowLedgerDedupePrefix = "follow-ledger-sync"
)

// Environment variables and TypeScript defaults, in seconds.
const (
	envJobsDedupe         = "CRON_JOBS_DEDUPE_SECONDS"
	envSummaryDedupe      = "STREAM_MEMORY_SUMMARY_DEDUPE_SECONDS"
	envWeeklyDedupe       = "STREAM_MEMORY_WEEKLY_DEDUPE_SECONDS"
	envMonthlyDedupe      = "STREAM_MEMORY_MONTHLY_DEDUPE_SECONDS"
	envClipDedupe         = "CLIP_RECOMMENDATIONS_DEDUPE_SECONDS"
	envFollowLedgerDedupe = "FOLLOW_LEDGER_QUEUE_DEDUPE_SECONDS"
	defaultJobsDedupe     = 900
	defaultSummaryDedupe  = 12 * 3600
	defaultWeeklyDedupe   = 7 * 86400
	defaultMonthlyDedupe  = 31 * 86400
	defaultClipDedupe     = 6 * 3600
	defaultFollowDedupe   = 900
	clipRecoveryDedupe    = 3600
	minimumDedupeSeconds  = 60
	publishScanLimit      = 1000
	maxRecoveryBatch      = 100
)

// DedupeKey is getCronJobDedupeKey: "cron:jobs:dedupe:" + trimmed token.
func DedupeKey(token string) string {
	return DedupePrefix + ":" + doc.TrimSpace(token)
}

// durableQueue reports whether a producer write goes through Mongo intents
// (stream-memory jobs and clip analysis) rather than the Redis-only path.
func durableQueue(queueKey, job string) bool {
	switch queueKey {
	case StreamMemoryQueueKey:
		return job == StreamMemorySummaryJob || job == StreamMemoryWeeklyJob || job == StreamMemoryMonthlyJob
	case ClipQueueKey:
		return job == ClipAnalysisJob
	}
	return false
}

// envNumber reads Number(process.env[name] || fallback). An unparseable
// value falls back too (TypeScript produced NaN, which then failed at Redis).
func envNumber(vars core.Vars, name string, fallback float64) float64 {
	if vars == nil {
		return fallback
	}
	raw := vars.Get(name)
	if raw == "" {
		return fallback
	}
	value := doc.StringToNumber(raw)
	if !doc.IsFinite(value) {
		return fallback
	}
	return value
}

// dedupeSeconds is Math.max(60, value) as whole seconds for Redis EX.
func dedupeSeconds(value float64) int64 {
	if !doc.IsFinite(value) {
		return minimumDedupeSeconds
	}
	return int64(math.Max(minimumDedupeSeconds, math.Floor(value)))
}

// legacyDedupeSeconds matches the originating producer's default when a
// Redis payload without a Mongo intent is adopted.
func legacyDedupeSeconds(vars core.Vars, job Job) int64 {
	var configured float64
	switch {
	case job.Job == StreamMemorySummaryJob:
		configured = envNumber(vars, envSummaryDedupe, defaultSummaryDedupe)
	case job.Job == StreamMemoryWeeklyJob:
		configured = envNumber(vars, envWeeklyDedupe, defaultWeeklyDedupe)
	case job.Job == StreamMemoryMonthlyJob:
		configured = envNumber(vars, envMonthlyDedupe, defaultMonthlyDedupe)
	case job.Job == ClipAnalysisJob && doc.String(job.Data, "source") == "recovery":
		configured = clipRecoveryDedupe
	default:
		configured = envNumber(vars, envClipDedupe, defaultClipDedupe)
	}
	return dedupeSeconds(configured)
}
