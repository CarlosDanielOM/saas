package dashboardactivity

import (
	"time"

	"dimacron/internal/activity"
)

const (
	workerName  = "dashboard-activity"
	prefix      = "dashboard_activity"
	batchMetric = "batch_events"
	dryRunText  = "Dashboard activity: bounded metadata batches and cached 7/30-day ranks"
	mongoCaller = "dashboard-activity"
)

// Config holds the worker's fixed settings. The TS worker has no environment
// overrides.
type Config struct {
	BatchLimit int
	Watchdog   time.Duration
	IdleDelay  time.Duration
}

func loadConfig() Config {
	return Config{
		BatchLimit: activity.DashboardBatchDefault,
		Watchdog:   40 * time.Second,
		IdleDelay:  time.Second,
	}
}
