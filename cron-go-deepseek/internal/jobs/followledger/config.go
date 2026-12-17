package followledger

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"time"

	"dimacron/internal/ledger"
	"dimacron/internal/platform"
	"dimacron/internal/queue"
)

const (
	workerName  = "follow-ledger"
	prefix      = "follow_ledger"
	batchMetric = "batch_channels"

	dailyLockKey      = "worker:follow-ledger:daily:lock"
	channelLockPrefix = "cron:follow-ledger:running"

	channelBusyRequeueDelay = 1500 * time.Millisecond
	queueErrorRetryDelay    = time.Second
	lockCleanupTimeout      = 5 * time.Second

	dailyDefaultTTLSeconds    int64 = 86400
	requestDelayDefaultMS     int64 = 1000
	writeBatchDefaultSize     int64 = 250
	channelLockDefaultSeconds int64 = 3600
	queueBlockDefaultSeconds  int64 = 5
)

// Config holds the parsed worker settings. Durations used by Redis and BLPop
// are derived from the same integer seconds/ms values reported in dry-run.
type Config struct {
	LockTTLSeconds           int64
	LockTTL                  time.Duration
	RequestDelayMS           int64
	RequestDelay             time.Duration
	WriteBatchSize           int64
	ChannelLockSeconds       int64
	ChannelLockTTL           time.Duration
	QueueBlockTimeoutSeconds int64
	QueueBlockTimeout        time.Duration
	RunOnStart               bool
	RunOnce                  bool
	DryRun                   bool
}

type dryRunFlags struct {
	RunOnce    bool `json:"RUN_ONCE"`
	RunOnStart bool `json:"RUN_ON_START"`
	DryRun     bool `json:"DRY_RUN"`
}

type dryRunIntervals struct {
	LockTTLSeconds           int64 `json:"LOCK_TTL_SECONDS"`
	RequestDelayMS           int64 `json:"REQUEST_DELAY_MS"`
	WriteBatchSize           int64 `json:"WRITE_BATCH_SIZE"`
	ChannelLockSeconds       int64 `json:"CHANNEL_LOCK_SECONDS"`
	QueueBlockTimeoutSeconds int64 `json:"QUEUE_BLOCK_TIMEOUT_SECONDS"`
}

type dryRunKeys struct {
	LockKey             string `json:"LOCK_KEY"`
	ChannelLockPrefix   string `json:"CHANNEL_LOCK_PREFIX"`
	CronJobsQueueKey    string `json:"CRON_JOBS_QUEUE_KEY"`
	CronJobsDeadLetter  string `json:"CRON_JOBS_DEAD_LETTER_KEY"`
	FollowLedgerJobName string `json:"FOLLOW_LEDGER_JOB_NAME"`
}

type dryRunEnvironment struct {
	NodeEnv                        string `json:"NODE_ENV"`
	FollowLedgerLockTTLSeconds     string `json:"FOLLOW_LEDGER_LOCK_TTL_SECONDS"`
	FollowLedgerRequestDelayMS     string `json:"FOLLOW_LEDGER_REQUEST_DELAY_MS"`
	FollowLedgerWriteBatchSize     string `json:"FOLLOW_LEDGER_WRITE_BATCH_SIZE"`
	FollowLedgerChannelLockSeconds string `json:"FOLLOW_LEDGER_CHANNEL_LOCK_SECONDS"`
	FollowLedgerQueueBlockSeconds  string `json:"FOLLOW_LEDGER_QUEUE_BLOCK_TIMEOUT_SECONDS"`
	FollowLedgerRunOnStart         string `json:"FOLLOW_LEDGER_RUN_ON_START"`
}

type dryRunConfig struct {
	Mode        string            `json:"mode"`
	DryRun      bool              `json:"dryRun"`
	Flags       dryRunFlags       `json:"flags"`
	Intervals   dryRunIntervals   `json:"intervals"`
	Keys        dryRunKeys        `json:"keys"`
	Environment dryRunEnvironment `json:"environment"`
}

func hasArg(args []string, flag string) bool {
	for _, arg := range args {
		if arg == flag {
			return true
		}
	}
	return false
}

func effectiveEnv(env *platform.Env) *platform.Env {
	if env == nil {
		return &platform.Env{}
	}
	return env
}

func maxDurationSeconds() int64 {
	return math.MaxInt64 / int64(time.Second)
}

func maxDurationMillis() int64 {
	return math.MaxInt64 / int64(time.Millisecond)
}

func loadConfig(env *platform.Env) (Config, error) {
	env = effectiveEnv(env)
	if env.Vars == nil {
		env.Vars = platform.OSVars{}
	}
	cfg := Config{
		RunOnStart: env.Vars.Get("FOLLOW_LEDGER_RUN_ON_START") == "true",
		RunOnce:    hasArg(env.Args, "--once"),
		DryRun:     hasArg(env.Args, "--dry-run"),
	}

	lockSeconds, err := env.Int("FOLLOW_LEDGER_LOCK_TTL_SECONDS", dailyDefaultTTLSeconds, math.MinInt64, math.MaxInt64)
	if err != nil {
		return Config{}, err
	}
	if lockSeconds <= 0 {
		return Config{}, fmt.Errorf("env FOLLOW_LEDGER_LOCK_TTL_SECONDS: must be a positive integer")
	}
	if lockSeconds > maxDurationSeconds() {
		return Config{}, fmt.Errorf("env FOLLOW_LEDGER_LOCK_TTL_SECONDS: duration is out of range")
	}
	cfg.LockTTLSeconds = lockSeconds
	cfg.LockTTL = time.Duration(lockSeconds) * time.Second

	requestDelay, err := env.Int("FOLLOW_LEDGER_REQUEST_DELAY_MS", requestDelayDefaultMS, 1000, math.MaxInt64)
	if err != nil {
		return Config{}, err
	}
	if requestDelay > maxDurationMillis() {
		return Config{}, fmt.Errorf("env FOLLOW_LEDGER_REQUEST_DELAY_MS: duration is out of range")
	}
	cfg.RequestDelayMS = requestDelay
	cfg.RequestDelay = time.Duration(requestDelay) * time.Millisecond

	writeBatch, err := env.Int("FOLLOW_LEDGER_WRITE_BATCH_SIZE", writeBatchDefaultSize, 1, math.MaxInt64)
	if err != nil {
		return Config{}, err
	}
	cfg.WriteBatchSize = writeBatch

	channelLockSeconds, err := env.Int("FOLLOW_LEDGER_CHANNEL_LOCK_SECONDS", channelLockDefaultSeconds, 300, math.MaxInt64)
	if err != nil {
		return Config{}, err
	}
	if channelLockSeconds > maxDurationSeconds() {
		return Config{}, fmt.Errorf("env FOLLOW_LEDGER_CHANNEL_LOCK_SECONDS: duration is out of range")
	}
	cfg.ChannelLockSeconds = channelLockSeconds
	cfg.ChannelLockTTL = time.Duration(channelLockSeconds) * time.Second

	queueBlockSeconds, err := env.Int("FOLLOW_LEDGER_QUEUE_BLOCK_TIMEOUT_SECONDS", queueBlockDefaultSeconds, 1, math.MaxInt64)
	if err != nil {
		return Config{}, err
	}
	if queueBlockSeconds > maxDurationSeconds() {
		return Config{}, fmt.Errorf("env FOLLOW_LEDGER_QUEUE_BLOCK_TIMEOUT_SECONDS: duration is out of range")
	}
	cfg.QueueBlockTimeoutSeconds = queueBlockSeconds
	cfg.QueueBlockTimeout = time.Duration(queueBlockSeconds) * time.Second

	return cfg, nil
}

func envDisplay(env *platform.Env, key, fallback string) string {
	env = effectiveEnv(env)
	if env.Vars == nil {
		return fallback
	}
	value := env.Vars.Get(key)
	if value == "" {
		return fallback
	}
	return value
}

func dryRunText(cfg Config, env *platform.Env) string {
	env = effectiveEnv(env)
	mode := "scheduler"
	if cfg.RunOnce {
		mode = "once"
	}
	payload := dryRunConfig{
		Mode:   mode,
		DryRun: true,
		Flags: dryRunFlags{
			RunOnce:    cfg.RunOnce,
			RunOnStart: cfg.RunOnStart,
			DryRun:     cfg.DryRun,
		},
		Intervals: dryRunIntervals{
			LockTTLSeconds:           cfg.LockTTLSeconds,
			RequestDelayMS:           cfg.RequestDelayMS,
			WriteBatchSize:           cfg.WriteBatchSize,
			ChannelLockSeconds:       cfg.ChannelLockSeconds,
			QueueBlockTimeoutSeconds: cfg.QueueBlockTimeoutSeconds,
		},
		Keys: dryRunKeys{
			LockKey:             dailyLockKey,
			ChannelLockPrefix:   channelLockPrefix,
			CronJobsQueueKey:    queue.CronJobsQueueKey,
			CronJobsDeadLetter:  queue.CronJobsDeadLetterKey,
			FollowLedgerJobName: ledger.JobName,
		},
		Environment: dryRunEnvironment{
			NodeEnv:                        envDisplay(env, "NODE_ENV", "undefined"),
			FollowLedgerLockTTLSeconds:     envDisplay(env, "FOLLOW_LEDGER_LOCK_TTL_SECONDS", "86400 (default)"),
			FollowLedgerRequestDelayMS:     envDisplay(env, "FOLLOW_LEDGER_REQUEST_DELAY_MS", "1000 (default)"),
			FollowLedgerWriteBatchSize:     envDisplay(env, "FOLLOW_LEDGER_WRITE_BATCH_SIZE", "250 (default)"),
			FollowLedgerChannelLockSeconds: envDisplay(env, "FOLLOW_LEDGER_CHANNEL_LOCK_SECONDS", "3600 (default)"),
			FollowLedgerQueueBlockSeconds:  envDisplay(env, "FOLLOW_LEDGER_QUEUE_BLOCK_TIMEOUT_SECONDS", "5 (default)"),
			FollowLedgerRunOnStart:         envDisplay(env, "FOLLOW_LEDGER_RUN_ON_START", "false (default)"),
		},
	}
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(payload); err != nil {
		return "{}"
	}
	encoded := buffer.Bytes()
	if len(encoded) > 0 && encoded[len(encoded)-1] == '\n' {
		encoded = encoded[:len(encoded)-1]
	}
	return string(encoded)
}
