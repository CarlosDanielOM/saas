package timer

import (
	"bytes"
	"encoding/json"
	"math"
	"time"

	"dimacron/internal/platform"
	"dimacron/internal/timers"
)

const (
	workerName  = "timer"
	prefix      = "timer"
	batchMetric = "batch_timers"

	mongoCaller = "TimerWorker"
	cacheCaller = "TimerWorker"
	logWorker   = "timer"

	defaultLockKey          = "worker:timer:lock"
	defaultIntervalMS       = 60000.0
	minIntervalMS           = 60000.0
	defaultLockTTLSeconds   = 900.0
	minLockTTLSeconds       = 120.0
	defaultLockRetryMS      = 10000.0
	minLockRetryMS          = 2000.0
	availabilityRetryPeriod = 2 * time.Second
)

// Config holds the timer worker's env settings and forwarded flags.
type Config struct {
	IntervalMS     float64
	Interval       time.Duration
	LockKey        string
	LockTTLSeconds float64
	LockTTL        time.Duration
	LockRetryMS    float64
	LockRetry      time.Duration
	RunOnStart     bool
	RunOnce        bool
	DryRun         bool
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
	if !ok {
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

func loadConfig(env *platform.Env) Config {
	vars := varsOf(env)
	intervalMS := readNumberSetting(vars, "TIMER_WORKER_INTERVAL_MS", defaultIntervalMS, minIntervalMS)
	lockTTLSeconds := readNumberSetting(vars, "TIMER_WORKER_LOCK_TTL_SECONDS", defaultLockTTLSeconds, minLockTTLSeconds)
	lockRetryMS := readNumberSetting(vars, "TIMER_WORKER_LOCK_RETRY_MS", defaultLockRetryMS, minLockRetryMS)
	lockKey := vars.Get("TIMER_WORKER_LOCK_KEY")
	if lockKey == "" {
		lockKey = defaultLockKey
	}
	var args []string
	if env != nil {
		args = env.Args
	}
	return Config{
		IntervalMS:     intervalMS,
		Interval:       millisecondsDuration(intervalMS),
		LockKey:        lockKey,
		LockTTLSeconds: lockTTLSeconds,
		LockTTL:        secondsDuration(lockTTLSeconds),
		LockRetryMS:    lockRetryMS,
		LockRetry:      millisecondsDuration(lockRetryMS),
		RunOnStart:     vars.Get("TIMER_WORKER_RUN_ON_START") == "true",
		RunOnce:        hasArg(args, "--once"),
		DryRun:         hasArg(args, "--dry-run"),
	}
}

type dryRunFlags struct {
	RunOnce    bool `json:"RUN_ONCE"`
	RunOnStart bool `json:"RUN_ON_START"`
	DryRun     bool `json:"DRY_RUN"`
}

type dryRunIntervals struct {
	IntervalMS     float64 `json:"INTERVAL_MS"`
	LockTTLSeconds float64 `json:"LOCK_TTL_SECONDS"`
	LockRetryMS    float64 `json:"LOCK_RETRY_MS"`
}

type dryRunKeys struct {
	LockKey                   string `json:"LOCK_KEY"`
	TimerActiveKey            string `json:"TIMER_ACTIVE_KEY"`
	TimerChannelPattern       string `json:"timerChannelPattern"`
	TimerHeartbeatPattern     string `json:"timerHeartbeatPattern"`
	TimerHeartbeatUnitPattern string `json:"timerHeartbeatUnitPattern"`
}

type dryRunEnvironment struct {
	NodeEnv       string `json:"NODE_ENV"`
	IntervalRaw   string `json:"TIMER_WORKER_INTERVAL_MS"`
	RunOnStartRaw string `json:"TIMER_WORKER_RUN_ON_START"`
	LockKeyRaw    string `json:"TIMER_WORKER_LOCK_KEY"`
	LockTTLRaw    string `json:"TIMER_WORKER_LOCK_TTL_SECONDS"`
	LockRetryRaw  string `json:"TIMER_WORKER_LOCK_RETRY_MS"`
	DragonflyHost string `json:"DRAGONFLY_HOST"`
}

type dryRunConfig struct {
	Mode        string            `json:"mode"`
	DryRun      bool              `json:"dryRun"`
	Flags       dryRunFlags       `json:"flags"`
	Intervals   dryRunIntervals   `json:"intervals"`
	Keys        dryRunKeys        `json:"keys"`
	Environment dryRunEnvironment `json:"environment"`
}

func dryRunText(env *platform.Env, cfg Config) string {
	vars := varsOf(env)
	rawOr := func(key, fallback string) string {
		if value := vars.Get(key); value != "" {
			return value
		}
		return fallback
	}
	mode := "scheduler"
	if cfg.RunOnce {
		mode = "once"
	}
	value := dryRunConfig{
		Mode:   mode,
		DryRun: true,
		Flags: dryRunFlags{
			RunOnce:    cfg.RunOnce,
			RunOnStart: cfg.RunOnStart,
			DryRun:     cfg.DryRun,
		},
		Intervals: dryRunIntervals{
			IntervalMS:     cfg.IntervalMS,
			LockTTLSeconds: cfg.LockTTLSeconds,
			LockRetryMS:    cfg.LockRetryMS,
		},
		Keys: dryRunKeys{
			LockKey:                   cfg.LockKey,
			TimerActiveKey:            timers.TimerActiveKey,
			TimerChannelPattern:       "timer:channel:{channelID}:timers",
			TimerHeartbeatPattern:     "timer:channel:{channelID}:heartbeat:{timerID}",
			TimerHeartbeatUnitPattern: "timer:channel:{channelID}:heartbeat-unit:{timerID}",
		},
		Environment: dryRunEnvironment{
			NodeEnv:       rawOr("NODE_ENV", "undefined"),
			IntervalRaw:   rawOr("TIMER_WORKER_INTERVAL_MS", "60000 (default)"),
			RunOnStartRaw: rawOr("TIMER_WORKER_RUN_ON_START", "false (default)"),
			LockKeyRaw:    rawOr("TIMER_WORKER_LOCK_KEY", "worker:timer:lock (default)"),
			LockTTLRaw:    rawOr("TIMER_WORKER_LOCK_TTL_SECONDS", "900 (default)"),
			LockRetryRaw:  rawOr("TIMER_WORKER_LOCK_RETRY_MS", "10000 (default)"),
			DragonflyHost: rawOr("DRAGONFLY_HOST", "undefined"),
		},
	}
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(value); err != nil {
		return "{}"
	}
	return string(bytes.TrimSuffix(buffer.Bytes(), []byte("\n")))
}
