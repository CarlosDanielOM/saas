package freecreditreset

import (
	"encoding/json"
	"time"

	"dimacron/internal/platform"
)

const (
	workerName   = "free-credit-reset"
	prefix       = "free_credit_reset"
	batchMetric  = "batch_users"
	mongoCaller  = "FreeCreditResetWorker"
	cacheCaller  = "FreeCreditResetWorker"
	defaultKey   = "worker:free-credit-reset:lock"
	meterSettle  = 2 * time.Minute
	minInterval  = 60 * time.Second
	maxSeconds   = int64((1<<63 - 1) / int64(time.Second))
	releaseBound = 5 * time.Second
	renewBound   = 5 * time.Second
)

// Config is the resolved runtime configuration from free_credit_reset.worker.ts.
type Config struct {
	Interval       time.Duration
	BatchSize      int64
	LockKey        string
	LockTTL        time.Duration
	LockTTLSeconds int64
	Heartbeat      time.Duration
	RunOnStart     bool
	Enabled        bool
	RunOnce        bool
}

func loadConfig(env *platform.Env) (Config, error) {
	vars := platform.VarsOf(env)
	var args []string
	if env != nil {
		args = env.Args
	}
	interval, err := env.Duration("FREE_CREDIT_RESET_INTERVAL_MS", 60*time.Minute, minInterval, time.Duration(1<<63-1))
	if err != nil {
		return Config{}, err
	}
	batchSize, err := env.Int("FREE_CREDIT_RESET_BATCH_SIZE", 100, 1, 1000)
	if err != nil {
		return Config{}, err
	}
	lockTTLSeconds, err := env.Int("FREE_CREDIT_RESET_LOCK_TTL_SECONDS", 1800, 60, maxSeconds)
	if err != nil {
		return Config{}, err
	}
	lockKey := vars.Get("FREE_CREDIT_RESET_LOCK_KEY")
	if lockKey == "" {
		lockKey = defaultKey
	}
	heartbeatMS := lockTTLSeconds * 1000 / 3
	if heartbeatMS < 5000 {
		heartbeatMS = 5000
	}
	return Config{
		Interval:       interval,
		BatchSize:      batchSize,
		LockKey:        lockKey,
		LockTTL:        time.Duration(lockTTLSeconds) * time.Second,
		LockTTLSeconds: lockTTLSeconds,
		Heartbeat:      time.Duration(heartbeatMS) * time.Millisecond,
		RunOnStart:     vars.Get("FREE_CREDIT_RESET_RUN_ON_START") != "false",
		Enabled:        vars.Get("FREE_CREDIT_RESET_ENABLED") != "false",
		RunOnce:        platform.HasArg(args, "--once"),
	}, nil
}

type dryRunConfig struct {
	IntervalMs     int64  `json:"intervalMs"`
	BatchSize      int64  `json:"batchSize"`
	LockKey        string `json:"lockKey"`
	LockTtlSeconds int64  `json:"lockTtlSeconds"`
	RunOnStart     bool   `json:"runOnStart"`
	RunOnce        bool   `json:"runOnce"`
}

type dryRunOutput struct {
	Worker  string       `json:"worker"`
	Message string       `json:"message"`
	Config  dryRunConfig `json:"config"`
}

func dryRunJSON(cfg Config) string {
	payload, err := json.MarshalIndent(dryRunOutput{
		Worker:  prefix,
		Message: "Dry run mode - resolved configuration",
		Config: dryRunConfig{
			IntervalMs:     cfg.Interval.Milliseconds(),
			BatchSize:      cfg.BatchSize,
			LockKey:        cfg.LockKey,
			LockTtlSeconds: cfg.LockTTLSeconds,
			RunOnStart:     cfg.RunOnStart,
			RunOnce:        cfg.RunOnce,
		},
	}, "", "  ")
	if err != nil {
		return "{}"
	}
	return string(payload)
}

type disabledOutput struct {
	Worker  string `json:"worker"`
	Message string `json:"message"`
	Enabled bool   `json:"enabled"`
}

func disabledJSON() string {
	payload, err := json.MarshalIndent(disabledOutput{
		Worker:  prefix,
		Message: "Free credit reset worker disabled; FREE_CREDIT_RESET_ENABLED=false",
		Enabled: false,
	}, "", "  ")
	if err != nil {
		return "{}"
	}
	return string(payload)
}
