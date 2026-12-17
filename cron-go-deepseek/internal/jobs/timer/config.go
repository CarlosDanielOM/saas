package timer

import (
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

func loadConfig(env *platform.Env) Config {
	vars := platform.VarsOf(env)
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
		Interval:       platform.MillisecondsDuration(intervalMS),
		LockKey:        lockKey,
		LockTTLSeconds: lockTTLSeconds,
		LockTTL:        platform.SecondsDuration(lockTTLSeconds),
		LockRetryMS:    lockRetryMS,
		LockRetry:      platform.MillisecondsDuration(lockRetryMS),
		RunOnStart:     vars.Get("TIMER_WORKER_RUN_ON_START") == "true",
		RunOnce:        platform.HasArg(args, "--once"),
		DryRun:         platform.HasArg(args, "--dry-run"),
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
			NodeEnv:       platform.EnvOr(env, "NODE_ENV", "undefined"),
			IntervalRaw:   platform.EnvOr(env, "TIMER_WORKER_INTERVAL_MS", "60000 (default)"),
			RunOnStartRaw: platform.EnvOr(env, "TIMER_WORKER_RUN_ON_START", "false (default)"),
			LockKeyRaw:    platform.EnvOr(env, "TIMER_WORKER_LOCK_KEY", "worker:timer:lock (default)"),
			LockTTLRaw:    platform.EnvOr(env, "TIMER_WORKER_LOCK_TTL_SECONDS", "900 (default)"),
			LockRetryRaw:  platform.EnvOr(env, "TIMER_WORKER_LOCK_RETRY_MS", "10000 (default)"),
			DragonflyHost: platform.EnvOr(env, "DRAGONFLY_HOST", "undefined"),
		},
	}
	return platform.PrettyJSON(value)
}
