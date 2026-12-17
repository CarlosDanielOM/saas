package aiusagebackfill

import (
	"encoding/json"
	"math"
	"time"

	"dimacron/internal/backfill"
	"dimacron/internal/platform"
	"dimacron/internal/usage"
)

const (
	workerName    = "ai-usage-backfill"
	prefix        = "ai_usage_backfill"
	batchMetric   = "batch_jobs"
	mongoCaller   = "AiUsageBackfillWorker"
	cacheCaller   = "AiUsageBackfillWorker"
	cleanupWindow = 5 * time.Second

	maxDurationMillis = int64(math.MaxInt64 / int64(time.Millisecond))
	maxDurationSecs   = int64(math.MaxInt64 / int64(time.Second))
	maxOverlapDays    = int64(math.MaxInt64 / int64(24*time.Hour))
)

// Config holds the worker's resolved environment settings.
type Config struct {
	Enabled       bool
	RunOnStart    bool
	RequestDelay  time.Duration
	MaxAttempts   int64
	QueueWait     time.Duration
	SweepLock     time.Duration
	DedupeSeconds int
	Freshness     time.Duration
	OverlapDays   int
}

func loadConfig(env *platform.Env) (Config, error) {
	vars := platform.VarsOf(env)
	requestDelayMS, err := env.Int("AI_USAGE_BACKFILL_REQUEST_DELAY_MS", 1000, 250, maxDurationMillis)
	if err != nil {
		return Config{}, err
	}
	maxAttempts, err := env.Int("AI_USAGE_BACKFILL_MAX_ATTEMPTS", 3, 1, math.MaxInt64)
	if err != nil {
		return Config{}, err
	}
	queueWaitSeconds, err := env.Int("AI_USAGE_BACKFILL_QUEUE_WAIT_SECONDS", 5, 1, maxDurationSecs)
	if err != nil {
		return Config{}, err
	}
	sweepLockSeconds, err := env.Int("AI_USAGE_BACKFILL_SWEEP_LOCK_SECONDS", 86_400, 300, maxDurationSecs)
	if err != nil {
		return Config{}, err
	}
	dedupeSeconds, err := env.Int("AI_USAGE_BACKFILL_DEDUPE_SECONDS", 172_800, 300, maxDurationSecs)
	if err != nil {
		return Config{}, err
	}
	freshnessMS, err := env.Int("AI_USAGE_BACKFILL_FRESHNESS_MS", 86_400_000, 60_000, maxDurationMillis)
	if err != nil {
		return Config{}, err
	}
	overlapDays, err := env.Int("AI_USAGE_BACKFILL_OVERLAP_DAYS", 2, 1, maxOverlapDays)
	if err != nil {
		return Config{}, err
	}
	return Config{
		Enabled:       vars.Get("AI_USAGE_BACKFILL_ENABLED") != "false",
		RunOnStart:    vars.Get("AI_USAGE_BACKFILL_RUN_ON_START") != "false",
		RequestDelay:  time.Duration(requestDelayMS) * time.Millisecond,
		MaxAttempts:   maxAttempts,
		QueueWait:     time.Duration(queueWaitSeconds) * time.Second,
		SweepLock:     time.Duration(sweepLockSeconds) * time.Second,
		DedupeSeconds: int(dedupeSeconds),
		Freshness:     time.Duration(freshnessMS) * time.Millisecond,
		OverlapDays:   int(overlapDays),
	}, nil
}

func syncOptions(cfg Config) usage.BackfillSyncOptions {
	return usage.BackfillSyncOptions{
		OverlapDays: cfg.OverlapDays,
		FreshnessMS: cfg.Freshness.Milliseconds(),
	}
}

// dryRunText matches the worker's exact JSON dry-run line.
func dryRunText(cfg Config) string {
	payload := struct {
		Worker  string `json:"worker"`
		Message string `json:"message"`
		Config  struct {
			RunOnStart     bool  `json:"runOnStart"`
			RequestDelayMs int64 `json:"requestDelayMs"`
			MaxAttempts    int64 `json:"maxAttempts"`
		} `json:"config"`
	}{
		Worker:  backfill.WorkerLabel,
		Message: "Dry run mode - resolved configuration",
	}
	payload.Config.RunOnStart = cfg.RunOnStart
	payload.Config.RequestDelayMs = cfg.RequestDelay.Milliseconds()
	payload.Config.MaxAttempts = cfg.MaxAttempts
	encoded, _ := json.Marshal(payload)
	return string(encoded)
}
