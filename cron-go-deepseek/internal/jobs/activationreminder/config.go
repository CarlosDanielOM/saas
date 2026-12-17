package activationreminder

import (
	"bytes"
	"encoding/json"
	"time"

	"dimacron/internal/platform"
)

const (
	workerName  = "activation-reminder"
	prefix      = "activation_reminder"
	batchMetric = "batch_users"

	mongoCaller = "ActivationReminderWorker"
	cacheCaller = "ActivationReminderWorker"
	logWorker   = "activation_reminder"

	defaultLockKey        = "worker:activation-reminder:lock"
	defaultLockTTLSeconds = int64(3600)
	minLockTTLSeconds     = int64(60)
	defaultLockRetryMS    = int64(10000)
	minLockRetryMS        = int64(2000)
	defaultReminderDays   = int64(3)
	minReminderDays       = int64(1)
	defaultBatchSize      = int64(50)
	minBatchSize          = int64(1)
	maxConfigValue        = int64(1<<31 - 1)

	watchdog = 5 * time.Minute
)

// Config holds the worker's env variables and flags, clamped exactly like the
// TypeScript Math.max rules. LOCK_RETRY_MS is preserved (and reported by
// dry-run) even though the baseline lock acquisition never retries.
type Config struct {
	LockKey        string
	LockTTLSeconds int64
	LockRetryMS    int64
	ReminderDays   int64
	BatchSize      int64
	RunOnStart     bool
	RunOnce        bool
	DryRun         bool
}

func loadConfig(env *platform.Env) (Config, error) {
	vars := platform.VarsOf(env)
	lockKey := vars.Get("ACTIVATION_REMINDER_LOCK_KEY")
	if lockKey == "" {
		lockKey = defaultLockKey
	}
	lockTTL, err := env.Int("ACTIVATION_REMINDER_LOCK_TTL_SECONDS", defaultLockTTLSeconds, minLockTTLSeconds, maxConfigValue)
	if err != nil {
		return Config{}, err
	}
	lockRetry, err := env.Int("ACTIVATION_REMINDER_LOCK_RETRY_MS", defaultLockRetryMS, minLockRetryMS, maxConfigValue)
	if err != nil {
		return Config{}, err
	}
	reminderDays, err := env.Int("ACTIVATION_REMINDER_DAYS", defaultReminderDays, minReminderDays, maxConfigValue)
	if err != nil {
		return Config{}, err
	}
	batchSize, err := env.Int("ACTIVATION_REMINDER_BATCH_SIZE", defaultBatchSize, minBatchSize, maxConfigValue)
	if err != nil {
		return Config{}, err
	}
	var args []string
	if env != nil {
		args = env.Args
	}
	return Config{
		LockKey:        lockKey,
		LockTTLSeconds: lockTTL,
		LockRetryMS:    lockRetry,
		ReminderDays:   reminderDays,
		BatchSize:      batchSize,
		RunOnStart:     vars.Get("ACTIVATION_REMINDER_RUN_ON_START") != "false",
		RunOnce:        platform.HasArg(args, "--once"),
		DryRun:         platform.HasArg(args, "--dry-run"),
	}, nil
}

type dryRunFlags struct {
	RunOnce    bool `json:"RUN_ONCE"`
	RunOnStart bool `json:"RUN_ON_START"`
	DryRun     bool `json:"DRY_RUN"`
}

type dryRunIntervals struct {
	LockTTLSeconds int64 `json:"LOCK_TTL_SECONDS"`
	LockRetryMS    int64 `json:"LOCK_RETRY_MS"`
	ReminderDays   int64 `json:"REMINDER_DAYS"`
	BatchSize      int64 `json:"BATCH_SIZE"`
}

type dryRunKeys struct {
	LockKey string `json:"LOCK_KEY"`
}

type dryRunEnvironment struct {
	NodeEnv       string `json:"NODE_ENV"`
	LockTTL       string `json:"ACTIVATION_REMINDER_LOCK_TTL_SECONDS"`
	LockRetry     string `json:"ACTIVATION_REMINDER_LOCK_RETRY_MS"`
	ReminderDays  string `json:"ACTIVATION_REMINDER_DAYS"`
	BatchSize     string `json:"ACTIVATION_REMINDER_BATCH_SIZE"`
	RunOnStartRaw string `json:"ACTIVATION_REMINDER_RUN_ON_START"`
}

type dryRunConfig struct {
	Mode        string            `json:"mode"`
	DryRun      bool              `json:"dryRun"`
	Flags       dryRunFlags       `json:"flags"`
	Intervals   dryRunIntervals   `json:"intervals"`
	Keys        dryRunKeys        `json:"keys"`
	Environment dryRunEnvironment `json:"environment"`
}

// dryRunText reproduces the legacy runDryRun JSON output, including the
// baseline quirk that ACTIVATION_REMINDER_RUN_ON_START prints
// "false (default)" while the runtime default is true.
func dryRunText(env *platform.Env, cfg Config) string {
	vars := platform.VarsOf(env)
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
	nodeEnv := vars.Get("NODE_ENV")
	if nodeEnv == "" {
		nodeEnv = "undefined"
	}
	value := dryRunConfig{
		Mode:   mode,
		DryRun: true,
		Flags: dryRunFlags{
			RunOnce:    cfg.RunOnce,
			RunOnStart: cfg.RunOnStart,
			DryRun:     true,
		},
		Intervals: dryRunIntervals{
			LockTTLSeconds: cfg.LockTTLSeconds,
			LockRetryMS:    cfg.LockRetryMS,
			ReminderDays:   cfg.ReminderDays,
			BatchSize:      cfg.BatchSize,
		},
		Keys: dryRunKeys{LockKey: cfg.LockKey},
		Environment: dryRunEnvironment{
			NodeEnv:       nodeEnv,
			LockTTL:       rawOr("ACTIVATION_REMINDER_LOCK_TTL_SECONDS", "3600 (default)"),
			LockRetry:     rawOr("ACTIVATION_REMINDER_LOCK_RETRY_MS", "10000 (default)"),
			ReminderDays:  rawOr("ACTIVATION_REMINDER_DAYS", "3 (default)"),
			BatchSize:     rawOr("ACTIVATION_REMINDER_BATCH_SIZE", "50 (default)"),
			RunOnStartRaw: rawOr("ACTIVATION_REMINDER_RUN_ON_START", "false (default)"),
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
