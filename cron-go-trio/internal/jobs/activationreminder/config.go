// Package activationreminder implements the daily activation-reminder cron worker.
package activationreminder

import (
	"encoding/json"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/shared"
)

const (
	defaultLockKey         = "worker:activation-reminder:lock"
	defaultLockTTLSeconds  = 3600
	minLockTTLSeconds      = 60
	defaultLockRetryMs     = 10000
	minLockRetryMs         = 2000
	defaultReminderDays    = 3
	minReminderDays        = 1
	defaultBatchSize       = 50
	minBatchSize           = 1
	lockRefreshEveryNUsers = 10
)

// Config holds parsed runtime settings for the activation-reminder worker.
type Config struct {
	LockKey        string
	LockTTL        time.Duration
	LockTTLSeconds int
	LockRetryMs    int
	ReminderDays   int
	BatchSize      int
	RunOnStart     bool
	RunOnce        bool
	DryRun         bool
}

// LoadConfig reads environment variables and CLI flags matching
// activation-reminder.worker.ts at bb6f4075.
func LoadConfig(env *core.Env) Config {
	var vars core.Vars = core.MapVars{}
	var runOnce, dryRun bool
	if env != nil {
		if env.Vars != nil {
			vars = env.Vars
		}
		runOnce = env.HasArg("--once")
		dryRun = env.HasArg("--dry-run")
	}

	lockKey := vars.Get("ACTIVATION_REMINDER_LOCK_KEY")
	if lockKey == "" {
		lockKey = defaultLockKey
	}
	lockTTLSec := parseClampedInt(vars.Get("ACTIVATION_REMINDER_LOCK_TTL_SECONDS"), defaultLockTTLSeconds, minLockTTLSeconds)
	lockRetryMs := parseClampedInt(vars.Get("ACTIVATION_REMINDER_LOCK_RETRY_MS"), defaultLockRetryMs, minLockRetryMs)
	reminderDays := parseClampedInt(vars.Get("ACTIVATION_REMINDER_DAYS"), defaultReminderDays, minReminderDays)
	batchSize := parseClampedInt(vars.Get("ACTIVATION_REMINDER_BATCH_SIZE"), defaultBatchSize, minBatchSize)

	return Config{
		LockKey:        lockKey,
		LockTTL:        time.Duration(lockTTLSec) * time.Second,
		LockTTLSeconds: lockTTLSec,
		LockRetryMs:    lockRetryMs,
		ReminderDays:   reminderDays,
		BatchSize:      batchSize,
		RunOnStart:     vars.Get("ACTIVATION_REMINDER_RUN_ON_START") != "false",
		RunOnce:        runOnce,
		DryRun:         dryRun,
	}
}

func parseClampedInt(raw string, fallback, minVal int) int {
	if doc.TrimSpace(raw) == "" {
		return max(minVal, fallback)
	}
	parsed := doc.StringToNumber(raw)
	if !doc.IsFinite(parsed) {
		return max(minVal, fallback)
	}
	return max(minVal, int(parsed))
}

// DryRunJSON formats the dry-run configuration report without performing I/O.
func DryRunJSON(env *core.Env, cfg Config) string {
	var vars core.Vars = core.MapVars{}
	if env != nil && env.Vars != nil {
		vars = env.Vars
	}
	mode := "scheduler"
	if cfg.RunOnce {
		mode = "once"
	}
	orDefault := func(key, def string) string {
		if v := vars.Get(key); v != "" {
			return v
		}
		return def
	}
	report := map[string]any{
		"mode":   mode,
		"dryRun": true,
		"flags": map[string]any{
			"RUN_ONCE":     cfg.RunOnce,
			"RUN_ON_START": cfg.RunOnStart,
			"DRY_RUN":      cfg.DryRun,
		},
		"intervals": map[string]any{
			"LOCK_TTL_SECONDS": cfg.LockTTLSeconds,
			"LOCK_RETRY_MS":    cfg.LockRetryMs,
			"REMINDER_DAYS":    cfg.ReminderDays,
			"BATCH_SIZE":       cfg.BatchSize,
		},
		"keys": map[string]any{
			"LOCK_KEY": cfg.LockKey,
		},
		"environment": map[string]any{
			"NODE_ENV":                             orDefault("NODE_ENV", "undefined"),
			"ACTIVATION_REMINDER_LOCK_TTL_SECONDS": orDefault("ACTIVATION_REMINDER_LOCK_TTL_SECONDS", "3600 (default)"),
			"ACTIVATION_REMINDER_LOCK_RETRY_MS":    orDefault("ACTIVATION_REMINDER_LOCK_RETRY_MS", "10000 (default)"),
			"ACTIVATION_REMINDER_DAYS":             orDefault("ACTIVATION_REMINDER_DAYS", "3 (default)"),
			"ACTIVATION_REMINDER_BATCH_SIZE":       orDefault("ACTIVATION_REMINDER_BATCH_SIZE", "50 (default)"),
			"ACTIVATION_REMINDER_RUN_ON_START":     orDefault("ACTIVATION_REMINDER_RUN_ON_START", "false (default)"),
		},
	}
	encoded, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return "{}"
	}
	return string(encoded)
}

// DelayToNextUTCMidnight returns the non-negative duration until the next UTC midnight.
func DelayToNextUTCMidnight(now time.Time) time.Duration {
	delay := shared.NextUTCMidnight(now).Sub(now.UTC())
	if delay < 0 {
		return 0
	}
	return delay
}
