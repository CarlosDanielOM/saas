package mediaoptimize

import (
	"errors"
	"time"

	"dimacron/internal/platform"
)

const (
	workerName   = "media-optimize"
	prefix       = "media_optimize"
	batchMetric  = "batch_assets"
	dryRunText   = "media-optimize: check host pressure, then optimize at most one asset per pass"
	mongoCaller  = "MediaOptimizeWorker"
	collection   = "mediaassets"
	backfillColl = "media_optimize_worker_state"
	backfillID   = "backfill"

	maxSafeInteger int64 = 9007199254740991

	maxInputBytes         int64 = 210_000_000
	jobLease                    = 60 * time.Second
	maxAttempts                 = 3
	heartbeatInterval           = 20 * time.Second
	pressureInterval            = 5 * time.Second
	sustainedPressure           = 15 * time.Second
	deletionSweepInterval       = 5 * time.Minute
	deletionGrace               = 10 * time.Minute
	deletionBatchSize           = 20
	mongoOpTimeout              = 5 * time.Second
	deleteKeysTimeout           = 8 * time.Second
	transferTimeout             = 90 * time.Second
	probeTimeout                = 20 * time.Second
	idleDelay                   = 10 * time.Second
	retryDelayFirst             = 10 * time.Minute
	retryDelaySecond            = 60 * time.Minute
	maxErrorRunes               = 2000
)

const backfillLimitError = "MEDIA_OPTIMIZE_BACKFILL_LIMIT must be a non-negative integer"

// Config holds the worker's optional backfill cap. A nil BackfillLimit means
// Infinity (no cap), matching an absent MEDIA_OPTIMIZE_BACKFILL_LIMIT.
type Config struct {
	BackfillLimit *int64
}

func loadConfig(env *platform.Env) (Config, error) {
	var vars platform.Vars = platform.OSVars{}
	if env != nil && env.Vars != nil {
		vars = env.Vars
	}
	raw, present := vars.Lookup("MEDIA_OPTIMIZE_BACKFILL_LIMIT")
	if !present {
		return Config{}, nil
	}
	if raw == "" {
		return Config{}, errors.New(backfillLimitError)
	}
	var value int64
	for index := 0; index < len(raw); index++ {
		char := raw[index]
		if char < '0' || char > '9' {
			return Config{}, errors.New(backfillLimitError)
		}
		digit := int64(char - '0')
		if value > (maxSafeInteger-digit)/10 {
			return Config{}, errors.New(backfillLimitError)
		}
		value = value*10 + digit
	}
	limit := value
	return Config{BackfillLimit: &limit}, nil
}

func passDelay(outcome platform.Outcome) time.Duration {
	if outcome.Events > 0 {
		return 0
	}
	return idleDelay
}
