package followdefense

import (
	"bytes"
	"encoding/json"
	"math"
	"time"

	"dimacron/internal/platform"
)

const (
	workerName     = "follow-defense"
	prefix         = "follow_defense"
	batchMetric    = "batch_events"
	mongoCaller    = "follow-defense"
	defaultLockKey = "worker:follow-defense:lock"

	defaultIntervalMs      = 1000
	minIntervalMs          = 250
	defaultLockTTLSeconds  = 120
	minLockTTLSeconds      = 30
	defaultLockRetryMs     = 5000
	minLockRetryMs         = 1000
	defaultQueueBatchSize  = 250
	minQueueBatchSize      = 25
	defaultFollowDataTTL   = 24 * 60 * 60
	minFollowDataTTL       = 3600
	defaultRecentRetention = 300
	minRecentRetention     = 60
)

// Config holds the worker's resolved environment settings.
type Config struct {
	Interval               time.Duration
	LockKey                string
	LockTTL                time.Duration
	LockRetry              time.Duration
	QueueBatchSize         int
	FollowDataTTLSeconds   int64
	RecentRetentionSeconds int64
	RunOnce                bool
	NodeEnv                string
}

func varsOf(env *platform.Env) platform.Vars {
	if env != nil && env.Vars != nil {
		return env.Vars
	}
	return platform.OSVars{}
}

func loadConfig(env *platform.Env) (Config, error) {
	var maxDuration = time.Duration(math.MaxInt64)
	interval, err := env.Duration("FOLLOW_DEFENSE_WORKER_INTERVAL_MS", defaultIntervalMs*time.Millisecond, minIntervalMs*time.Millisecond, maxDuration)
	if err != nil {
		return Config{}, err
	}
	lockRetry, err := env.Duration("FOLLOW_DEFENSE_WORKER_LOCK_RETRY_MS", defaultLockRetryMs*time.Millisecond, minLockRetryMs*time.Millisecond, maxDuration)
	if err != nil {
		return Config{}, err
	}
	maxSeconds := int64(math.MaxInt64) / int64(time.Second)
	lockTTLSeconds, err := env.Int("FOLLOW_DEFENSE_WORKER_LOCK_TTL_SECONDS", defaultLockTTLSeconds, minLockTTLSeconds, maxSeconds)
	if err != nil {
		return Config{}, err
	}
	queueBatch, err := env.Int("FOLLOW_DEFENSE_QUEUE_BATCH_SIZE", defaultQueueBatchSize, minQueueBatchSize, math.MaxInt64)
	if err != nil {
		return Config{}, err
	}
	followTTL, err := env.Int("FOLLOW_DEFENSE_FOLLOW_DATA_TTL_SECONDS", defaultFollowDataTTL, minFollowDataTTL, maxSeconds)
	if err != nil {
		return Config{}, err
	}
	recentRetention, err := env.Int("FOLLOW_DEFENSE_RECENT_RETENTION_SECONDS", defaultRecentRetention, minRecentRetention, maxSeconds)
	if err != nil {
		return Config{}, err
	}
	vars := varsOf(env)
	lockKey := vars.Get("FOLLOW_DEFENSE_WORKER_LOCK_KEY")
	if lockKey == "" {
		lockKey = defaultLockKey
	}
	nodeEnv := vars.Get("NODE_ENV")
	if nodeEnv == "" {
		nodeEnv = "development"
	}
	runOnce := false
	if env != nil {
		for _, arg := range env.Args {
			if arg == "--once" {
				runOnce = true
				break
			}
		}
	}
	qb := int(queueBatch)
	if qb < minQueueBatchSize {
		qb = defaultQueueBatchSize
	}
	return Config{
		Interval:               interval,
		LockKey:                lockKey,
		LockTTL:                time.Duration(lockTTLSeconds) * time.Second,
		LockRetry:              lockRetry,
		QueueBatchSize:         qb,
		FollowDataTTLSeconds:   followTTL,
		RecentRetentionSeconds: recentRetention,
		RunOnce:                runOnce,
		NodeEnv:                nodeEnv,
	}, nil
}

// dryRunText matches the legacy follow_defense.worker.ts JSON.stringify(..., null, 2)
// configuration dump key order.
func dryRunText(config Config) string {
	payload := struct {
		Worker  string `json:"worker"`
		Message string `json:"message"`
		Config  struct {
			IntervalMs     float64 `json:"intervalMs"`
			RunOnce        bool    `json:"runOnce"`
			DryRun         bool    `json:"dryRun"`
			LockKey        string  `json:"lockKey"`
			LockTTLSeconds float64 `json:"lockTtlSeconds"`
			LockRetryMs    float64 `json:"lockRetryMs"`
			NodeEnv        string  `json:"nodeEnv"`
		} `json:"config"`
	}{
		Worker:  "follow_defense",
		Message: "Dry run mode - resolved configuration",
	}
	payload.Config.IntervalMs = float64(config.Interval) / float64(time.Millisecond)
	payload.Config.RunOnce = config.RunOnce
	payload.Config.DryRun = true
	payload.Config.LockKey = config.LockKey
	payload.Config.LockTTLSeconds = float64(config.LockTTL) / float64(time.Second)
	payload.Config.LockRetryMs = float64(config.LockRetry) / float64(time.Millisecond)
	payload.Config.NodeEnv = config.NodeEnv
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	_ = encoder.Encode(payload)
	out := buffer.Bytes()
	if len(out) > 0 && out[len(out)-1] == '\n' {
		out = out[:len(out)-1]
	}
	return string(out)
}
