package vodcliprecommender

import (
	"bytes"
	"encoding/json"
	"math"
	"time"

	"dimacron/internal/clips"
	"dimacron/internal/platform"
)

const (
	workerName  = "vod-clip-recommender"
	prefix      = "vod_clip_recommender"
	batchMetric = "batch_jobs"

	mongoCaller = "ClipRecommendationsWorker"
	cacheCaller = "ClipRecommendationsWorker"
	logWorker   = "clip_recommendations"

	defaultLockKey = "worker:clip-recommendations:lock"

	releaseTimeout = 5 * time.Second
)

// Config holds the worker's resolved environment configuration and flags.
type Config struct {
	LockKey        string
	LockTTLSeconds int64
	LockTTL        time.Duration
	LockRetryMS    int64
	LockRetry      time.Duration

	QueueBlockTimeout     time.Duration
	JobMaxAttempts        int64
	HeartbeatFailureLimit int64
	RequeueDelay          time.Duration
	JobMaxAgeSeconds      int64

	ReconciliationInterval  time.Duration
	ReconciliationBatchSize int64

	DownloadTimeout        time.Duration
	CommandTimeout         time.Duration
	BillingRetryDelay      time.Duration
	NotificationRetryDelay time.Duration

	RunOnce bool
	DryRun  bool
}

func varsFromEnv(env *platform.Env) platform.Vars {
	if env != nil && env.Vars != nil {
		return env.Vars
	}
	return platform.OSVars{}
}

func hasArg(args []string, flag string) bool {
	for _, arg := range args {
		if arg == flag {
			return true
		}
	}
	return false
}

func loadConfig(env *platform.Env) (Config, error) {
	if env == nil {
		env = &platform.Env{}
	}
	vars := varsFromEnv(env)
	lockKey := vars.Get("CLIP_RECOMMENDATIONS_WORKER_LOCK_KEY")
	if lockKey == "" {
		lockKey = defaultLockKey
	}
	maxSeconds := int64(math.MaxInt64 / int64(time.Second))
	maxMillis := int64(math.MaxInt64 / int64(time.Millisecond))

	lockTTLSeconds, err := env.Int("CLIP_RECOMMENDATIONS_WORKER_LOCK_TTL_SECONDS", 1800, 120, maxSeconds)
	if err != nil {
		return Config{}, err
	}
	lockRetryMS, err := env.Int("CLIP_RECOMMENDATIONS_WORKER_LOCK_RETRY_MS", 10000, 2000, maxMillis)
	if err != nil {
		return Config{}, err
	}
	blockSeconds, err := env.Int("CLIP_RECOMMENDATIONS_QUEUE_BLOCK_TIMEOUT_SECONDS", 5, 1, maxSeconds)
	if err != nil {
		return Config{}, err
	}
	jobMaxAttempts, err := env.Int("CLIP_RECOMMENDATIONS_JOB_MAX_ATTEMPTS", 2, 1, maxMillis)
	if err != nil {
		return Config{}, err
	}
	heartbeatLimit, err := env.Int("CLIP_RECOMMENDATIONS_HEARTBEAT_FAILURE_LIMIT", 3, 2, maxMillis)
	if err != nil {
		return Config{}, err
	}
	requeueDelayMS, err := env.Int("CLIP_RECOMMENDATIONS_REQUEUE_DELAY_MS", 5000, 800, maxMillis)
	if err != nil {
		return Config{}, err
	}
	maxAgeSeconds, err := env.Int("CLIP_RECOMMENDATIONS_JOB_MAX_AGE_SECONDS", 86400, 300, maxSeconds)
	if err != nil {
		return Config{}, err
	}
	reconcileMS, err := env.Int("CLIP_RECOMMENDATIONS_RECONCILIATION_INTERVAL_MS", 900000, 60000, maxMillis)
	if err != nil {
		return Config{}, err
	}
	reconcileBatch, err := env.Int("CLIP_RECOMMENDATIONS_RECONCILIATION_BATCH_SIZE", 25, 1, maxMillis)
	if err != nil {
		return Config{}, err
	}

	maxDuration := time.Duration(math.MaxInt64)
	downloadTimeout, err := env.Duration("CLIP_RECOMMENDATION_DOWNLOAD_TIMEOUT_MS", 3*time.Hour, time.Minute, maxDuration)
	if err != nil {
		return Config{}, err
	}
	commandTimeout, err := env.Duration("CLIP_RECOMMENDATION_FFMPEG_TIMEOUT_MS", 30*time.Minute, time.Minute, maxDuration)
	if err != nil {
		return Config{}, err
	}
	billingRetry, err := env.Duration("CLIP_RECOMMENDATION_BILLING_RETRY_DELAY_MS", 6*time.Hour, time.Minute, maxDuration)
	if err != nil {
		return Config{}, err
	}
	notificationRetry, err := env.Duration("CLIP_RECOMMENDATION_NOTIFICATION_RETRY_DELAY_MS", time.Hour, time.Minute, maxDuration)
	if err != nil {
		return Config{}, err
	}

	return Config{
		LockKey:                 lockKey,
		LockTTLSeconds:          lockTTLSeconds,
		LockTTL:                 time.Duration(lockTTLSeconds) * time.Second,
		LockRetryMS:             lockRetryMS,
		LockRetry:               time.Duration(lockRetryMS) * time.Millisecond,
		QueueBlockTimeout:       time.Duration(blockSeconds) * time.Second,
		JobMaxAttempts:          jobMaxAttempts,
		HeartbeatFailureLimit:   heartbeatLimit,
		RequeueDelay:            time.Duration(requeueDelayMS) * time.Millisecond,
		JobMaxAgeSeconds:        maxAgeSeconds,
		ReconciliationInterval:  time.Duration(reconcileMS) * time.Millisecond,
		ReconciliationBatchSize: reconcileBatch,
		DownloadTimeout:         downloadTimeout,
		CommandTimeout:          commandTimeout,
		BillingRetryDelay:       billingRetry,
		NotificationRetryDelay:  notificationRetry,
		RunOnce:                 hasArg(env.Args, "--once"),
		DryRun:                  hasArg(env.Args, "--dry-run"),
	}, nil
}

func (c Config) workflowConfig() clips.WorkflowConfig {
	return clips.WorkflowConfig{
		DownloadTimeout:        c.DownloadTimeout,
		CommandTimeout:         c.CommandTimeout,
		BillingRetryDelay:      c.BillingRetryDelay,
		NotificationRetryDelay: c.NotificationRetryDelay,
	}
}

type dryRunConfig struct {
	Worker                   string `json:"worker"`
	QueueKey                 string `json:"queueKey"`
	ProcessingKey            string `json:"processingKey"`
	DeadLetterKey            string `json:"deadLetterKey"`
	LockKey                  string `json:"lockKey"`
	Job                      string `json:"job"`
	MaxJobAgeSeconds         int64  `json:"maxJobAgeSeconds"`
	ReconciliationIntervalMs int64  `json:"reconciliationIntervalMs"`
	ReconciliationBatchSize  int64  `json:"reconciliationBatchSize"`
}

// DryRunJSON matches the TS worker's JSON.stringify(..., null, 2) output.
func (c Config) DryRunJSON() string {
	payload := dryRunConfig{
		Worker:                   "clip_recommendations",
		QueueKey:                 clips.ClipRecommendationsQueueKey,
		ProcessingKey:            clips.ClipRecommendationsProcessingKey,
		DeadLetterKey:            clips.ClipRecommendationsDeadLetterKey,
		LockKey:                  c.LockKey,
		Job:                      clips.ClipRecommendationAnalysisJob,
		MaxJobAgeSeconds:         c.JobMaxAgeSeconds,
		ReconciliationIntervalMs: c.ReconciliationInterval.Milliseconds(),
		ReconciliationBatchSize:  c.ReconciliationBatchSize,
	}
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(payload); err != nil {
		return "{}"
	}
	return string(bytes.TrimSuffix(buffer.Bytes(), []byte("\n")))
}
