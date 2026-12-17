package ttsusage

import (
	"time"

	"dimacron/internal/tts"
)

const (
	workerName   = "tts-usage"
	prefix       = "tts_usage"
	batchMetric  = "batch_lines"
	dryRunText   = "Voice usage: sends each OpenRouter voice line to Polar once OpenRouter reports what it charged"
	mongoCaller  = "tts-usage"
	pendingTable = "tts_usage_pending"
	defaultBatch = 25
	interval     = 5 * time.Second
	watchdog     = 10 * time.Minute
)

// Config holds the worker's fixed settings. The TS worker has no enable switch
// or environment overrides; billing must not be switchable off.
type Config struct {
	BatchSize     int
	Interval      time.Duration
	LookupTimeout time.Duration
	Watchdog      time.Duration
}

func loadConfig() Config {
	return Config{
		BatchSize:     defaultBatch,
		Interval:      interval,
		LookupTimeout: tts.OpenRouterLookupTimeout,
		Watchdog:      watchdog,
	}
}
