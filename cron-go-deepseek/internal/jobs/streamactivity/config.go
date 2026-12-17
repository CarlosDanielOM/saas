package streamactivity

import (
	"time"

	"dimacron/internal/activity"
)

const (
	workerName  = "stream-activity"
	prefix      = "stream_activity"
	batchMetric = "batch_events"
	dryRunText  = "Stream activity: bounded 500-event batches"
	mongoCaller = "stream-activity"
)

// Config holds the worker's fixed settings. The TS worker has no environment
// overrides and no watchdog.
type Config struct {
	BatchLimit int
	Watchdog   time.Duration
}

func loadConfig() Config {
	return Config{
		BatchLimit: activity.StreamBatchDefault,
		Watchdog:   0,
	}
}
