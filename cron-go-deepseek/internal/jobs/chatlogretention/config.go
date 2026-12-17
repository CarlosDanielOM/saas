package chatlogretention

import (
	"encoding/json"
	"time"

	"dimacron/internal/integrations/qdrant"
	"dimacron/internal/platform"
)

const (
	workerName  = "chat-log-retention"
	prefix      = "chat_log_retention"
	batchMetric = "batch_channels"

	mongoCaller  = "ChatLogRetentionWorker"
	cacheCaller  = "ChatLogRetentionWorker"
	qdrantCaller = "ChatLogRetentionWorker"

	idleWake = 60 * time.Second
	retry    = 60 * time.Second
	watchdog = 5 * 60 * time.Second

	completedKey   = "worker:chat-log-retention:last-completed"
	attemptsPrefix = "worker:chat-log-retention:attempts:"
	attemptsTTL    = 2 * 24 * time.Hour
	completedTTL   = 8 * 24 * time.Hour
	maxRunsPerDay  = 3
)

// Config holds the worker's environment switches and fixed pacing.
type Config struct {
	Enabled    bool
	RunOnStart bool
	IdleWake   time.Duration
	Retry      time.Duration
	Watchdog   time.Duration
}

func loadConfig(env *platform.Env) Config {
	vars := platform.VarsOf(env)
	return Config{
		// The worker is disabled only when the variable is exactly "false".
		Enabled:    vars.Get("CHAT_LOG_RETENTION_ENABLED") != "false",
		RunOnStart: vars.Get("CHAT_LOG_RETENTION_RUN_ON_START") == "true",
		IdleWake:   idleWake,
		Retry:      retry,
		Watchdog:   watchdog,
	}
}

func attemptsKey(day string) string {
	return attemptsPrefix + day
}

// dryRunText matches the worker's exact JSON dry-run description, including
// key order and evaluated runOnStart setting.
func dryRunText(runOnStart bool) string {
	days := map[string]int64{
		"free":    qdrant.ChatLogRetentionDays[qdrant.TierFree],
		"premium": qdrant.ChatLogRetentionDays[qdrant.TierPremium],
		"pro":     qdrant.ChatLogRetentionDays[qdrant.TierPro],
	}
	encoded, _ := json.Marshal(struct {
		Worker        string           `json:"worker"`
		Schedule      string           `json:"schedule"`
		RetentionDays map[string]int64 `json:"retentionDays"`
		RunOnStart    bool             `json:"runOnStart"`
	}{
		Worker:        prefix,
		Schedule:      "daily at 00:00 UTC",
		RetentionDays: days,
		RunOnStart:    runOnStart,
	})
	return string(encoded)
}
