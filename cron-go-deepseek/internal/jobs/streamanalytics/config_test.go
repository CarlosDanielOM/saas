package streamanalytics

import (
	"strings"
	"testing"
	"time"

	"dimacron/internal/platform"
)

func TestLoadConfigDefaultsAndExactDryRun(t *testing.T) {
	env := &platform.Env{
		Args: []string{"--dry-run", "--once"},
		Vars: platform.MapVars{
			"NODE_ENV": "test-🎬",
		},
	}
	cfg := loadConfig(env)
	if cfg.IntervalMS != 300000 || cfg.Interval != 5*time.Minute {
		t.Fatalf("interval = %v/%v, want 300000/5m", cfg.IntervalMS, cfg.Interval)
	}
	if !cfg.RunOnStart || !cfg.RunOnce || !cfg.DryRun {
		t.Fatalf("flags = %+v, want runOnStart/runOnce/dryRun true", cfg)
	}
	if cfg.LockKey != "worker:stream-analytics:lock" || cfg.LockTTLSeconds != 900 || cfg.LockRetryMS != 10000 {
		t.Fatalf("lock config = %+v", cfg)
	}
	got := dryRunText(cfg)
	want := `{
  "worker": "stream_analytics",
  "message": "Dry run mode - resolved configuration",
  "config": {
    "intervalMs": 300000,
    "runOnStart": true,
    "runOnce": true,
    "dryRun": true,
    "lockKey": "worker:stream-analytics:lock",
    "lockTtlSeconds": 900,
    "lockRetryMs": 10000,
    "nodeEnv": "test-🎬"
  }
}`
	if got != want {
		t.Fatalf("dry-run JSON mismatch:\n%s\nwant:\n%s", got, want)
	}
	if !strings.Contains(got, "test-🎬") {
		t.Fatal("UTF-8 nodeEnv must be preserved")
	}
}

func TestLoadConfigClampsAndFalseOnlyDisablesRunOnStart(t *testing.T) {
	env := &platform.Env{
		Vars: platform.MapVars{
			"STREAM_ANALYTICS_INTERVAL_MS":                  "1000",
			"STREAM_ANALYTICS_RUN_ON_START":                 "false",
			"STREAM_ANALYTICS_WORKER_LOCK_KEY":              "  ",
			"STREAM_ANALYTICS_WORKER_LOCK_TTL_SECONDS":      "10",
			"STREAM_ANALYTICS_WORKER_LOCK_RETRY_MS":         "1",
			"STREAM_ANALYTICS_CACHED_LIVE_BOARD_MAX_AGE_MS": "bad",
		},
	}
	cfg := loadConfig(env)
	if cfg.IntervalMS != 60000 || cfg.Interval != time.Minute {
		t.Fatalf("clamped interval = %v", cfg.Interval)
	}
	if cfg.RunOnStart {
		t.Fatal("exact false must disable run-on-start")
	}
	if cfg.LockTTLSeconds != 120 || cfg.LockRetryMS != 2000 {
		t.Fatalf("clamped lock = %+v", cfg)
	}
	if cfg.LockKey != "  " {
		// process.env.X || default keeps a truthy non-empty value verbatim.
		t.Fatalf("lock key = %q, want the non-empty configured value", cfg.LockKey)
	}
	// Non-false strings keep run-on-start on.
	env.Vars = platform.MapVars{"STREAM_ANALYTICS_RUN_ON_START": "FALSE"}
	if !loadConfig(env).RunOnStart {
		t.Fatal("only exact lowercase false disables run-on-start")
	}
	// Invalid numeric values fall back to baseline defaults.
	env.Vars = platform.MapVars{"STREAM_ANALYTICS_INTERVAL_MS": "nope"}
	if got := loadConfig(env).IntervalMS; got != 300000 {
		t.Fatalf("invalid interval fallback = %v", got)
	}
}
