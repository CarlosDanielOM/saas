package temporaryroles

import (
	"bytes"
	"encoding/json"
	"fmt"
	"time"

	"dimacron/internal/platform"
)

const (
	workerName  = "temporary-roles"
	prefix      = "temporary_roles"
	batchMetric = "batch_roles"

	mongoCaller = "TemporaryRolesWorker"
	cacheCaller = "TemporaryRolesWorker"
	logWorker   = "temporary_roles"

	vipCollection          = "vips"
	temporaryModCollection = "temporary_moderators"

	defaultLockKey        = "worker:temporary-roles:lock"
	defaultIntervalMS     = int64(60000)
	minIntervalMS         = int64(30000)
	defaultBatchSize      = int64(100)
	minBatchSize          = int64(1)
	defaultLockTTLSeconds = int64(900)
	minLockTTLSeconds     = int64(120)
	defaultLockRetryMS    = int64(10000)
	minLockRetryMS        = int64(2000)
	maxConfigValue        = int64(1<<31 - 1)

	releaseLockTimeout = 5 * time.Second
)

// Config holds the worker's environment switches and bounded settings.
type Config struct {
	IntervalMS     int64
	BatchSize      int64
	LockKey        string
	LockTTLSeconds int64
	LockRetryMS    int64
	RunOnStart     bool
	RunOnce        bool
	DryRun         bool
}

func loadConfig(env *platform.Env) (Config, error) {
	vars := platform.VarsOf(env)
	lockKey := vars.Get("TEMPORARY_ROLES_WORKER_LOCK_KEY")
	if lockKey == "" {
		lockKey = defaultLockKey
	}
	intervalMS, err := env.Int("TEMPORARY_ROLES_INTERVAL_MS", defaultIntervalMS, minIntervalMS, maxConfigValue)
	if err != nil {
		return Config{}, err
	}
	batchSize, err := env.Int("TEMPORARY_ROLES_BATCH_SIZE", defaultBatchSize, minBatchSize, maxConfigValue)
	if err != nil {
		return Config{}, err
	}
	lockTTL, err := env.Int("TEMPORARY_ROLES_WORKER_LOCK_TTL_SECONDS", defaultLockTTLSeconds, minLockTTLSeconds, maxConfigValue)
	if err != nil {
		return Config{}, err
	}
	lockRetry, err := env.Int("TEMPORARY_ROLES_WORKER_LOCK_RETRY_MS", defaultLockRetryMS, minLockRetryMS, maxConfigValue)
	if err != nil {
		return Config{}, err
	}
	var args []string
	if env != nil {
		args = env.Args
	}
	return Config{
		IntervalMS:     intervalMS,
		BatchSize:      batchSize,
		LockKey:        lockKey,
		LockTTLSeconds: lockTTL,
		LockRetryMS:    lockRetry,
		RunOnStart:     vars.Get("TEMPORARY_ROLES_RUN_ON_START") != "false",
		RunOnce:        platform.HasArg(args, "--once"),
		DryRun:         platform.HasArg(args, "--dry-run"),
	}, nil
}

func (c Config) interval() time.Duration {
	return time.Duration(c.IntervalMS) * time.Millisecond
}

func (c Config) lockTTL() time.Duration {
	return time.Duration(c.LockTTLSeconds) * time.Second
}

func (c Config) lockRetry() time.Duration {
	return time.Duration(c.LockRetryMS) * time.Millisecond
}

type dryRunFlags struct {
	RunOnce    bool `json:"RUN_ONCE"`
	RunOnStart bool `json:"RUN_ON_START"`
	DryRun     bool `json:"DRY_RUN"`
}

type dryRunIntervals struct {
	IntervalMS     int64 `json:"INTERVAL_MS"`
	BatchSize      int64 `json:"BATCH_SIZE"`
	LockTTLSeconds int64 `json:"LOCK_TTL_SECONDS"`
	LockRetryMS    int64 `json:"LOCK_RETRY_MS"`
}

type dryRunKeys struct {
	LockKey string `json:"LOCK_KEY"`
}

type dryRunEnvironment struct {
	NodeEnv       string `json:"NODE_ENV"`
	DragonflyHost string `json:"DRAGONFLY_HOST"`
	IntervalMS    string `json:"TEMPORARY_ROLES_INTERVAL_MS"`
	BatchSize     string `json:"TEMPORARY_ROLES_BATCH_SIZE"`
	LockKey       string `json:"TEMPORARY_ROLES_WORKER_LOCK_KEY"`
	LockTTL       string `json:"TEMPORARY_ROLES_WORKER_LOCK_TTL_SECONDS"`
	LockRetry     string `json:"TEMPORARY_ROLES_WORKER_LOCK_RETRY_MS"`
	RunOnStart    string `json:"TEMPORARY_ROLES_RUN_ON_START"`
}

type dryRunConfig struct {
	Worker      string            `json:"worker"`
	Mode        string            `json:"mode"`
	DryRun      bool              `json:"dryRun"`
	Flags       dryRunFlags       `json:"flags"`
	Intervals   dryRunIntervals   `json:"intervals"`
	Keys        dryRunKeys        `json:"keys"`
	Environment dryRunEnvironment `json:"environment"`
}

// dryRunText reproduces the legacy runDryRun JSON description (2-space indent,
// exact key order, raw environment display values and resolved defaults).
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
	dragonflyHost := "(unset)"
	if vars.Get("DRAGONFLY_HOST") != "" {
		dragonflyHost = "(set)"
	}
	value := dryRunConfig{
		Worker: logWorker,
		Mode:   mode,
		DryRun: true,
		Flags: dryRunFlags{
			RunOnce:    cfg.RunOnce,
			RunOnStart: cfg.RunOnStart,
			DryRun:     cfg.DryRun,
		},
		Intervals: dryRunIntervals{
			IntervalMS:     cfg.IntervalMS,
			BatchSize:      cfg.BatchSize,
			LockTTLSeconds: cfg.LockTTLSeconds,
			LockRetryMS:    cfg.LockRetryMS,
		},
		Keys: dryRunKeys{LockKey: cfg.LockKey},
		Environment: dryRunEnvironment{
			NodeEnv:       nodeEnv,
			DragonflyHost: dragonflyHost,
			IntervalMS:    rawOr("TEMPORARY_ROLES_INTERVAL_MS", fmt.Sprintf("%d (default)", cfg.IntervalMS)),
			BatchSize:     rawOr("TEMPORARY_ROLES_BATCH_SIZE", fmt.Sprintf("%d (default)", cfg.BatchSize)),
			LockKey:       rawOr("TEMPORARY_ROLES_WORKER_LOCK_KEY", cfg.LockKey+" (default)"),
			LockTTL:       rawOr("TEMPORARY_ROLES_WORKER_LOCK_TTL_SECONDS", fmt.Sprintf("%d (default)", cfg.LockTTLSeconds)),
			LockRetry:     rawOr("TEMPORARY_ROLES_WORKER_LOCK_RETRY_MS", fmt.Sprintf("%d (default)", cfg.LockRetryMS)),
			RunOnStart:    rawOr("TEMPORARY_ROLES_RUN_ON_START", "true (default)"),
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
