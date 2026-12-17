package freecreditreset

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"dimacron/internal/platform"
)

func TestConfigDefaultsAndDryRun(t *testing.T) {
	cfg, err := loadConfig(&platform.Env{Vars: platform.MapVars{}, Args: []string{"--once"}})
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	if cfg.Interval != time.Hour || cfg.BatchSize != 100 ||
		cfg.LockKey != "worker:free-credit-reset:lock" ||
		cfg.LockTTLSeconds != 1800 || cfg.LockTTL != 30*time.Minute ||
		cfg.Heartbeat != 10*time.Minute || !cfg.RunOnStart || !cfg.Enabled || !cfg.RunOnce {
		t.Fatalf("config = %+v", cfg)
	}
	var dry map[string]any
	if err := json.Unmarshal([]byte(dryRunJSON(cfg)), &dry); err != nil {
		t.Fatalf("dry run JSON: %v", err)
	}
	if dry["worker"] != "free_credit_reset" || dry["message"] != "Dry run mode - resolved configuration" {
		t.Fatalf("dry run header = %v", dry)
	}
	config, ok := dry["config"].(map[string]any)
	if !ok {
		t.Fatalf("dry run config = %T", dry["config"])
	}
	if config["intervalMs"] != float64(3600000) || config["batchSize"] != float64(100) ||
		config["lockKey"] != "worker:free-credit-reset:lock" || config["lockTtlSeconds"] != float64(1800) ||
		config["runOnStart"] != true || config["runOnce"] != true {
		t.Fatalf("dry run config = %+v", config)
	}
	var disabled map[string]any
	if err := json.Unmarshal([]byte(disabledJSON()), &disabled); err != nil {
		t.Fatalf("disabled JSON: %v", err)
	}
	if disabled["worker"] != "free_credit_reset" || disabled["enabled"] != false ||
		!strings.Contains(disabled["message"].(string), "FREE_CREDIT_RESET_ENABLED=false") {
		t.Fatalf("disabled JSON = %+v", disabled)
	}
}

func TestConfigClampsAndOverrides(t *testing.T) {
	cfg, err := loadConfig(&platform.Env{
		Vars: platform.MapVars{
			"FREE_CREDIT_RESET_INTERVAL_MS":      "1",
			"FREE_CREDIT_RESET_BATCH_SIZE":       "9999",
			"FREE_CREDIT_RESET_LOCK_KEY":         "custom:lock",
			"FREE_CREDIT_RESET_LOCK_TTL_SECONDS": "60",
			"FREE_CREDIT_RESET_RUN_ON_START":     "false",
			"FREE_CREDIT_RESET_ENABLED":          "false",
		},
		Args: []string{"--dry-run"},
	})
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	if cfg.Interval != 60*time.Second || cfg.BatchSize != 1000 ||
		cfg.LockKey != "custom:lock" || cfg.LockTTLSeconds != 60 ||
		cfg.LockTTL != time.Minute || cfg.Heartbeat != 20*time.Second ||
		cfg.RunOnStart || cfg.Enabled || cfg.RunOnce {
		t.Fatalf("config = %+v", cfg)
	}
	cfg, err = loadConfig(&platform.Env{Vars: platform.MapVars{
		"FREE_CREDIT_RESET_BATCH_SIZE":       "-5",
		"FREE_CREDIT_RESET_LOCK_TTL_SECONDS": "10",
	}})
	if err != nil {
		t.Fatalf("loadConfig lower clamps: %v", err)
	}
	if cfg.BatchSize != 1 || cfg.LockTTLSeconds != 60 || cfg.Heartbeat != 20*time.Second {
		t.Fatalf("clamped config = %+v", cfg)
	}
	if _, err := loadConfig(&platform.Env{Vars: platform.MapVars{"FREE_CREDIT_RESET_BATCH_SIZE": "abc"}}); err == nil {
		t.Fatal("invalid integer config accepted")
	}
}
