package creditgifts

import (
	"testing"
	"time"
)

func TestConfigConstantsMatchWorkerSource(t *testing.T) {
	cfg := loadConfig()
	if workerName != "credit-gifts" || prefix != "credit_gifts" {
		t.Fatalf("worker identity = %q/%q", workerName, prefix)
	}
	if dryRunText != `{"worker":"credit-gifts"}` {
		t.Fatalf("dryRunText = %q", dryRunText)
	}
	if cfg.Interval != time.Second || cfg.Watchdog != 90*time.Second {
		t.Fatalf("config = %+v, want 1s tick and 90s watchdog", cfg)
	}
}
