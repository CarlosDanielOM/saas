package goals

import "time"

const (
	workerName  = "goals"
	prefix      = "goals"
	batchMetric = "batch_channels"
	mongoCaller = "goals-completion"
	dryRunText  = "goals: completion, fixed deadlines and rolling failures"
)

// Config holds the worker's fixed settings; the baseline worker has no
// environment overrides and no watchdog.
type Config struct {
	Interval time.Duration
}

func loadConfig() Config {
	return Config{Interval: 5 * time.Second}
}
