package aiusagebackfill

import (
	"strings"
	"testing"
	"time"

	"dimacron/internal/platform"
)

func TestLoadConfigDefaults(t *testing.T) {
	cfg, err := loadConfig(&platform.Env{Vars: platform.MapVars{}})
	if err != nil {
		t.Fatalf("loadConfig() error = %v", err)
	}
	if !cfg.Enabled || !cfg.RunOnStart {
		t.Fatalf("enabled/runOnStart = %v/%v, want true/true", cfg.Enabled, cfg.RunOnStart)
	}
	if cfg.RequestDelay != time.Second || cfg.MaxAttempts != 3 ||
		cfg.QueueWait != 5*time.Second || cfg.SweepLock != 86400*time.Second ||
		cfg.DedupeSeconds != 172800 || cfg.Freshness != 24*time.Hour || cfg.OverlapDays != 2 {
		t.Fatalf("defaults = %+v", cfg)
	}
}

func TestLoadConfigEnabledSwitchesOnlyExactFalse(t *testing.T) {
	for _, value := range []string{"", "FALSE", "False", "0", " true "} {
		cfg, err := loadConfig(&platform.Env{Vars: platform.MapVars{
			"AI_USAGE_BACKFILL_ENABLED":      value,
			"AI_USAGE_BACKFILL_RUN_ON_START": value,
		}})
		if err != nil {
			t.Fatalf("loadConfig(%q) error = %v", value, err)
		}
		if !cfg.Enabled || !cfg.RunOnStart {
			t.Fatalf("value %q disabled the worker: enabled=%v runOnStart=%v", value, cfg.Enabled, cfg.RunOnStart)
		}
	}
	cfg, err := loadConfig(&platform.Env{Vars: platform.MapVars{
		"AI_USAGE_BACKFILL_ENABLED":      "false",
		"AI_USAGE_BACKFILL_RUN_ON_START": "false",
	}})
	if err != nil {
		t.Fatalf("loadConfig(false) error = %v", err)
	}
	if cfg.Enabled || cfg.RunOnStart {
		t.Fatalf("exact false must disable: %+v", cfg)
	}
}

func TestLoadConfigClampsLowValuesAndParsesNumbers(t *testing.T) {
	cfg, err := loadConfig(&platform.Env{Vars: platform.MapVars{
		"AI_USAGE_BACKFILL_REQUEST_DELAY_MS":   "0",
		"AI_USAGE_BACKFILL_MAX_ATTEMPTS":       "0",
		"AI_USAGE_BACKFILL_QUEUE_WAIT_SECONDS": "0",
		"AI_USAGE_BACKFILL_SWEEP_LOCK_SECONDS": "10",
		"AI_USAGE_BACKFILL_DEDUPE_SECONDS":     "0",
		"AI_USAGE_BACKFILL_FRESHNESS_MS":       "1000",
		"AI_USAGE_BACKFILL_OVERLAP_DAYS":       "0",
	}})
	if err != nil {
		t.Fatalf("loadConfig() error = %v", err)
	}
	if cfg.RequestDelay != 250*time.Millisecond || cfg.MaxAttempts != 1 ||
		cfg.QueueWait != time.Second || cfg.SweepLock != 300*time.Second ||
		cfg.DedupeSeconds != 300 || cfg.Freshness != 60_000*time.Millisecond || cfg.OverlapDays != 1 {
		t.Fatalf("clamped config = %+v", cfg)
	}

	cfg, err = loadConfig(&platform.Env{Vars: platform.MapVars{
		"AI_USAGE_BACKFILL_REQUEST_DELAY_MS":   "750",
		"AI_USAGE_BACKFILL_MAX_ATTEMPTS":       "5",
		"AI_USAGE_BACKFILL_QUEUE_WAIT_SECONDS": "2",
		"AI_USAGE_BACKFILL_SWEEP_LOCK_SECONDS": "600",
		"AI_USAGE_BACKFILL_DEDUPE_SECONDS":     "900",
		"AI_USAGE_BACKFILL_FRESHNESS_MS":       "120000",
		"AI_USAGE_BACKFILL_OVERLAP_DAYS":       "3",
	}})
	if err != nil {
		t.Fatalf("loadConfig() error = %v", err)
	}
	if cfg.RequestDelay != 750*time.Millisecond || cfg.MaxAttempts != 5 ||
		cfg.QueueWait != 2*time.Second || cfg.SweepLock != 600*time.Second ||
		cfg.DedupeSeconds != 900 || cfg.Freshness != 120000*time.Millisecond || cfg.OverlapDays != 3 {
		t.Fatalf("configured = %+v", cfg)
	}
	options := syncOptions(cfg)
	if options.OverlapDays != 3 || options.FreshnessMS != 120000 {
		t.Fatalf("syncOptions() = %+v", options)
	}
}

func TestLoadConfigRejectsInvalidNumbers(t *testing.T) {
	keys := []string{
		"AI_USAGE_BACKFILL_REQUEST_DELAY_MS",
		"AI_USAGE_BACKFILL_MAX_ATTEMPTS",
		"AI_USAGE_BACKFILL_QUEUE_WAIT_SECONDS",
		"AI_USAGE_BACKFILL_SWEEP_LOCK_SECONDS",
		"AI_USAGE_BACKFILL_DEDUPE_SECONDS",
		"AI_USAGE_BACKFILL_FRESHNESS_MS",
		"AI_USAGE_BACKFILL_OVERLAP_DAYS",
	}
	for _, key := range keys {
		_, err := loadConfig(&platform.Env{Vars: platform.MapVars{key: "abc"}})
		if err == nil || !strings.Contains(err.Error(), key) {
			t.Fatalf("invalid %s error = %v, want error naming key", key, err)
		}
	}
}

func TestDryRunTextMatchesBaselineJSON(t *testing.T) {
	cfg := Config{
		RunOnStart:   true,
		RequestDelay: time.Second,
		MaxAttempts:  3,
	}
	want := `{"worker":"ai_usage_backfill","message":"Dry run mode - resolved configuration","config":{"runOnStart":true,"requestDelayMs":1000,"maxAttempts":3}}`
	if got := dryRunText(cfg); got != want {
		t.Fatalf("dryRunText() = %s\nwant %s", got, want)
	}
	cfg.RunOnStart = false
	cfg.RequestDelay = 250 * time.Millisecond
	cfg.MaxAttempts = 5
	want = `{"worker":"ai_usage_backfill","message":"Dry run mode - resolved configuration","config":{"runOnStart":false,"requestDelayMs":250,"maxAttempts":5}}`
	if got := dryRunText(cfg); got != want {
		t.Fatalf("dryRunText(custom) = %s\nwant %s", got, want)
	}
}
