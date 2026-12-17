package goals

import (
	"testing"
	"time"
)

func TestWorkerConfiguration(t *testing.T) {
	if workerName != "goals" || prefix != "goals" || batchMetric != "batch_channels" {
		t.Fatalf("worker identity = %q %q %q", workerName, prefix, batchMetric)
	}
	if dryRunText != "goals: completion, fixed deadlines and rolling failures" {
		t.Fatalf("dry run text = %q", dryRunText)
	}
	if loadConfig().Interval != 5*time.Second {
		t.Fatalf("interval = %v", loadConfig().Interval)
	}
}
