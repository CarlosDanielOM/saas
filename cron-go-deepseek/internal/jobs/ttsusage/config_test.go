package ttsusage

import (
	"testing"
	"time"
)

func TestConfigMatchesTSWorkerSettings(t *testing.T) {
	cfg := loadConfig()
	if cfg.BatchSize != 25 || cfg.Interval != 5*time.Second ||
		cfg.LookupTimeout != 5*time.Second || cfg.Watchdog != 10*time.Minute {
		t.Fatalf("config = %+v", cfg)
	}
	if workerName != "tts-usage" || prefix != "tts_usage" || batchMetric != "batch_lines" {
		t.Fatalf("spec identity = %q %q %q", workerName, prefix, batchMetric)
	}
	if dryRunText != "Voice usage: sends each OpenRouter voice line to Polar once OpenRouter reports what it charged" {
		t.Fatalf("dry run text = %q", dryRunText)
	}
	if mongoCaller != "tts-usage" || pendingTable != "tts_usage_pending" {
		t.Fatalf("mongo caller/collection = %q %q", mongoCaller, pendingTable)
	}
}
