package widgets

import "time"

const (
	workerName  = "widgets"
	prefix      = "widgets"
	batchMetric = "batch_channels"
	mongoCaller = "widget-completion"
	dryRunText  = "widgets: durable draws and Twitch poll AST; indexed deadlines"
	defaultTick = time.Second
)

// Config holds the worker's fixed settings. The baseline widgets worker has no
// environment switches; it settles indexed due widget state every second.
type Config struct {
	Interval time.Duration
}

func loadConfig() Config {
	return Config{Interval: defaultTick}
}
