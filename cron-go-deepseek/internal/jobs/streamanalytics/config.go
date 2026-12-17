package streamanalytics

import (
	"encoding/json"
	"math"
	"time"

	"dimacron/internal/platform"
	"dimacron/internal/timers"
)

const (
	workerName  = "stream-analytics"
	prefix      = "stream_analytics"
	batchMetric = "batch_events"

	mongoCaller = "StreamAnalyticsWorker"
	cacheCaller = "StreamAnalyticsWorker"

	defaultLockKey        = "worker:stream-analytics:lock"
	defaultIntervalMS     = 5 * 60 * 1000
	minIntervalMS         = 60 * 1000
	defaultLockTTLSeconds = 900
	minLockTTLSeconds     = 120
	defaultLockRetryMS    = 10 * 1000
	minLockRetryMS        = 2000

	releaseLockTimeout = 5 * time.Second
)

// Config holds resolved stream analytics environment settings and flags.
type Config struct {
	IntervalMS     float64
	Interval       time.Duration
	RunOnStart     bool
	RunOnce        bool
	DryRun         bool
	LockKey        string
	LockTTLSeconds float64
	LockTTL        time.Duration
	LockRetryMS    float64
	LockRetry      time.Duration
	NodeEnv        string
}

func varsOf(env *platform.Env) platform.Vars {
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

func readNumberSetting(vars platform.Vars, key string, fallback, minimum float64) float64 {
	raw, ok := vars.Lookup(key)
	if !ok || raw == "" {
		return fallback
	}
	parsed := timers.ParseJSNumberString(raw)
	if math.IsNaN(parsed) || math.IsInf(parsed, 0) {
		return fallback
	}
	return math.Max(minimum, parsed)
}

func millisecondsDuration(ms float64) time.Duration {
	if ms <= 0 {
		return 0
	}
	if ms > float64(math.MaxInt64)/float64(time.Millisecond) {
		return time.Duration(math.MaxInt64)
	}
	return time.Duration(ms * float64(time.Millisecond))
}

func secondsDuration(seconds float64) time.Duration {
	if seconds <= 0 {
		return 0
	}
	if seconds > float64(math.MaxInt64)/float64(time.Second) {
		return time.Duration(math.MaxInt64)
	}
	return time.Duration(seconds * float64(time.Second))
}

// loadConfig mirrors stream_analytics.worker.ts. Invalid non-finite values use
// the baseline fallback.
func loadConfig(env *platform.Env) Config {
	vars := varsOf(env)
	intervalMS := readNumberSetting(vars, "STREAM_ANALYTICS_INTERVAL_MS", defaultIntervalMS, minIntervalMS)
	lockTTLSeconds := readNumberSetting(vars, "STREAM_ANALYTICS_WORKER_LOCK_TTL_SECONDS", defaultLockTTLSeconds, minLockTTLSeconds)
	lockRetryMS := readNumberSetting(vars, "STREAM_ANALYTICS_WORKER_LOCK_RETRY_MS", defaultLockRetryMS, minLockRetryMS)
	lockKey := vars.Get("STREAM_ANALYTICS_WORKER_LOCK_KEY")
	if lockKey == "" {
		lockKey = defaultLockKey
	}
	var args []string
	if env != nil {
		args = env.Args
	}
	nodeEnv := vars.Get("NODE_ENV")
	if nodeEnv == "" {
		nodeEnv = "development"
	}
	return Config{
		IntervalMS:     intervalMS,
		Interval:       millisecondsDuration(intervalMS),
		RunOnStart:     vars.Get("STREAM_ANALYTICS_RUN_ON_START") != "false",
		RunOnce:        hasArg(args, "--once"),
		DryRun:         hasArg(args, "--dry-run"),
		LockKey:        lockKey,
		LockTTLSeconds: lockTTLSeconds,
		LockTTL:        secondsDuration(lockTTLSeconds),
		LockRetryMS:    lockRetryMS,
		LockRetry:      millisecondsDuration(lockRetryMS),
		NodeEnv:        nodeEnv,
	}
}

type dryRunConfig struct {
	IntervalMS     float64 `json:"intervalMs"`
	RunOnStart     bool    `json:"runOnStart"`
	RunOnce        bool    `json:"runOnce"`
	DryRun         bool    `json:"dryRun"`
	LockKey        string  `json:"lockKey"`
	LockTTLSeconds float64 `json:"lockTtlSeconds"`
	LockRetryMS    float64 `json:"lockRetryMs"`
	NodeEnv        string  `json:"nodeEnv"`
}

type dryRunEnvelope struct {
	Worker  string       `json:"worker"`
	Message string       `json:"message"`
	Config  dryRunConfig `json:"config"`
}

// dryRunText reproduces the exact pretty-printed JSON from the TS worker.
func dryRunText(cfg Config) string {
	encoded, _ := json.MarshalIndent(dryRunEnvelope{
		Worker:  prefix,
		Message: "Dry run mode - resolved configuration",
		Config: dryRunConfig{
			IntervalMS:     cfg.IntervalMS,
			RunOnStart:     cfg.RunOnStart,
			RunOnce:        cfg.RunOnce,
			DryRun:         cfg.DryRun,
			LockKey:        cfg.LockKey,
			LockTTLSeconds: cfg.LockTTLSeconds,
			LockRetryMS:    cfg.LockRetryMS,
			NodeEnv:        cfg.NodeEnv,
		},
	}, "", "  ")
	return string(encoded)
}
