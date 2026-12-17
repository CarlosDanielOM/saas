package aiusagereceipts

import (
	"encoding/json"
	"testing"
	"time"

	"dimacron/internal/platform"
)

func TestLoadConfigDefaultsAndDryRun(t *testing.T) {
	cfg := LoadConfig(platform.MapVars{})
	if cfg.Interval != time.Second || cfg.IntervalMS != 1000 || cfg.BatchSize != 200 ||
		cfg.LockKey != "worker:ai-usage-receipts:lock" || cfg.LockTTLSeconds != 300 ||
		cfg.LockTTL != 300*time.Second || cfg.UnitLimit != 20*time.Second || cfg.MaintenanceAge != 10*time.Second {
		t.Fatalf("unexpected defaults %#v", cfg)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(cfg.DryRunJSON()), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["worker"] != "ai_usage_receipts" || payload["message"] != "Dry run mode - resolved configuration" {
		t.Fatalf("unexpected dry-run payload %#v", payload)
	}
	configMap, ok := payload["config"].(map[string]any)
	if !ok || configMap["intervalMs"] != float64(1000) || configMap["batchSize"] != float64(200) ||
		configMap["lockKey"] != "worker:ai-usage-receipts:lock" || configMap["lockTtlSeconds"] != float64(300) {
		t.Fatalf("unexpected dry-run config %#v", payload["config"])
	}
}

func TestLoadConfigFallbacksAndClamps(t *testing.T) {
	cfg := LoadConfig(platform.MapVars{
		"AI_USAGE_RECEIPTS_INTERVAL_MS":      "100",
		"AI_USAGE_RECEIPTS_BATCH_SIZE":       "2.1",
		"AI_USAGE_RECEIPTS_LOCK_KEY":         "custom:lock",
		"AI_USAGE_RECEIPTS_LOCK_TTL_SECONDS": "5",
	})
	if cfg.Interval != 250*time.Millisecond || cfg.IntervalMS != 250 || cfg.BatchSize != 3 ||
		cfg.LockKey != "custom:lock" || cfg.LockTTLSeconds != 30 || cfg.LockTTL != 30*time.Second {
		t.Fatalf("unexpected clamped config %#v", cfg)
	}
	cfg = LoadConfig(platform.MapVars{
		"AI_USAGE_RECEIPTS_INTERVAL_MS":      "not-a-number",
		"AI_USAGE_RECEIPTS_BATCH_SIZE":       "5000",
		"AI_USAGE_RECEIPTS_LOCK_KEY":         "",
		"AI_USAGE_RECEIPTS_LOCK_TTL_SECONDS": "bad",
	})
	if cfg.Interval != time.Second || cfg.BatchSize != 1000 || cfg.LockKey != "worker:ai-usage-receipts:lock" ||
		cfg.LockTTLSeconds != 300 {
		t.Fatalf("unexpected fallback config %#v", cfg)
	}
	cfg = LoadConfig(platform.MapVars{
		"AI_USAGE_RECEIPTS_INTERVAL_MS":      "   ",
		"AI_USAGE_RECEIPTS_BATCH_SIZE":       "0",
		"AI_USAGE_RECEIPTS_LOCK_TTL_SECONDS": "0",
	})
	if cfg.Interval != 250*time.Millisecond || cfg.BatchSize != 1 || cfg.LockTTLSeconds != 30 {
		t.Fatalf("unexpected zero-value config %#v", cfg)
	}
}
