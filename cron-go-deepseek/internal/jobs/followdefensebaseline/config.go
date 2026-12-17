package followdefensebaseline

import "time"

const (
	workerName  = "follow-defense-baseline"
	prefix      = "follow_defense_baseline"
	batchMetric = "batch_channels"
	mongoCaller = "follow-defense-baseline"
	watchdog    = 30 * time.Second
	dryRunText  = `{"worker":"follow-defense-baseline"}`
)

// Config holds the worker's fixed timing contract. The TypeScript worker has
// no environment overrides.
type Config struct {
	Watchdog time.Duration
}

func loadConfig() Config {
	return Config{Watchdog: watchdog}
}
