package semanticmoderation

import (
	"time"

	"dimacron/internal/moderation"
	"dimacron/internal/platform"
)

const (
	workerName  = "semantic-moderation"
	prefix      = "semantic_moderation"
	batchMetric = "batch_decisions"

	dryRunText = "semantic-moderation: dry run"

	mongoCaller = "SemanticModerationWorker"
	cacheCaller = "SemanticModerationWorker"

	loopDelay         = 250 * time.Millisecond
	maintenancePeriod = time.Second
	variationThrottle = time.Second
	maxReviews        = 4

	creditReadTimeout    = 750 * time.Millisecond
	variationJobWindow   = 5 * time.Minute
	variationChunkSize   = 20
	variationMaxCallTime = 60 * time.Second
	variationJobAttempt  = 1

	variationQuotaTTL       = 24 * time.Hour
	variationWordLimit      = 500
	variationDailyJobLimit  = 30
	moderationRetentionDays = moderation.ModerationRetentionDays
)

// Config holds the worker's fixed pacing and retention settings. The baseline
// worker has no environment overrides.
type Config struct {
	LoopDelay          time.Duration
	MaintenancePeriod  time.Duration
	VariationThrottle  time.Duration
	MaxReviews         int
	CreditReadTimeout  time.Duration
	VariationJobWindow time.Duration
	VariationChunkSize int
	VariationMaxCall   time.Duration
	VariationQuotaTTL  time.Duration
	VariationWordLimit int
	VariationJobLimit  int
	Retention          time.Duration
	Watchdog           time.Duration
}

func loadConfig(env *platform.Env) Config {
	return Config{
		LoopDelay:          loopDelay,
		MaintenancePeriod:  maintenancePeriod,
		VariationThrottle:  variationThrottle,
		MaxReviews:         maxReviews,
		CreditReadTimeout:  creditReadTimeout,
		VariationJobWindow: variationJobWindow,
		VariationChunkSize: variationChunkSize,
		VariationMaxCall:   variationMaxCallTime,
		VariationQuotaTTL:  variationQuotaTTL,
		VariationWordLimit: variationWordLimit,
		VariationJobLimit:  variationDailyJobLimit,
		Retention:          time.Duration(moderationRetentionDays) * 24 * time.Hour,
		Watchdog:           0,
	}
}

func hasArg(args []string, flag string) bool {
	for _, arg := range args {
		if arg == flag {
			return true
		}
	}
	return false
}
