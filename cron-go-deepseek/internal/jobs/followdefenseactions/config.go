package followdefenseactions

import "time"

const (
	workerName  = "follow-defense-actions"
	prefix      = "follow_defense_actions"
	batchMetric = "batch_actions"
	mongoCaller = "follow-defense-actions"

	watchdog    = 40 * time.Second
	busyDelay   = 20 * time.Millisecond
	defaultPoll = 250 * time.Millisecond
	fastPoll    = 50 * time.Millisecond
	auditPeriod = time.Second
	dryRunText  = `{"worker":"follow-defense-actions","initialRequestsPerSecond":5,"maximumRequestsPerSecond":10,"adaptivePacing":true,"deadlineMinutes":60}`
)

// Config holds the worker's fixed watchdog. The TypeScript worker has no
// environment overrides.
type Config struct {
	Watchdog time.Duration
}

func loadConfig() Config {
	return Config{Watchdog: watchdog}
}
