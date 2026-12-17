package timer

import (
	"strings"
	"testing"
	"time"

	"dimacron/internal/platform"
)

func TestLoadConfigDefaultsAndClamps(t *testing.T) {
	cfg := loadConfig(&platform.Env{Vars: platform.MapVars{}})
	if cfg.IntervalMS != 60000 || cfg.Interval != 60*time.Second {
		t.Fatalf("interval = %v %s", cfg.IntervalMS, cfg.Interval)
	}
	if cfg.LockKey != "worker:timer:lock" || cfg.LockTTLSeconds != 900 || cfg.LockTTL != 900*time.Second {
		t.Fatalf("lock = %q %v %s", cfg.LockKey, cfg.LockTTLSeconds, cfg.LockTTL)
	}
	if cfg.LockRetryMS != 10000 || cfg.LockRetry != 10*time.Second {
		t.Fatalf("retry = %v %s", cfg.LockRetryMS, cfg.LockRetry)
	}
	if cfg.RunOnStart || cfg.RunOnce || cfg.DryRun {
		t.Fatalf("flags = %+v", cfg)
	}

	cfg = loadConfig(&platform.Env{
		Vars: platform.MapVars{
			"TIMER_WORKER_INTERVAL_MS":      "10",
			"TIMER_WORKER_LOCK_TTL_SECONDS": "1",
			"TIMER_WORKER_LOCK_RETRY_MS":    "1",
			"TIMER_WORKER_RUN_ON_START":     "TRUE",
			"TIMER_WORKER_LOCK_KEY":         "lock:ñ😀",
		},
		Args: []string{"--once", "--dry-run"},
	})
	if cfg.IntervalMS != 60000 || cfg.LockTTLSeconds != 120 || cfg.LockRetryMS != 2000 {
		t.Fatalf("clamped config = %+v", cfg)
	}
	if cfg.RunOnStart || !cfg.RunOnce || !cfg.DryRun || cfg.LockKey != "lock:ñ😀" {
		t.Fatalf("flags/lock = %+v", cfg)
	}

	cfg = loadConfig(&platform.Env{Vars: platform.MapVars{
		"TIMER_WORKER_INTERVAL_MS":      "120000",
		"TIMER_WORKER_LOCK_TTL_SECONDS": "invalid",
		"TIMER_WORKER_LOCK_RETRY_MS":    "2500",
		"TIMER_WORKER_RUN_ON_START":     "true",
		"TIMER_WORKER_LOCK_KEY":         "",
	}})
	if cfg.IntervalMS != 120000 || cfg.Interval != 120*time.Second {
		t.Fatalf("interval override = %+v", cfg)
	}
	if cfg.LockTTLSeconds != 900 || cfg.LockRetryMS != 2500 || !cfg.RunOnStart || cfg.LockKey != "worker:timer:lock" {
		t.Fatalf("fallback config = %+v", cfg)
	}

	cfg = loadConfig(&platform.Env{Vars: platform.MapVars{
		"TIMER_WORKER_INTERVAL_MS":      "",
		"TIMER_WORKER_LOCK_TTL_SECONDS": "NaN",
		"TIMER_WORKER_LOCK_RETRY_MS":    "Infinity",
	}})
	if cfg.IntervalMS != 60000 || cfg.LockTTLSeconds != 900 || cfg.LockRetryMS != 10000 {
		t.Fatalf("empty/nonfinite config = %+v", cfg)
	}

	cfg = loadConfig(&platform.Env{Vars: platform.MapVars{
		"TIMER_WORKER_INTERVAL_MS": "1.5",
	}})
	if cfg.IntervalMS != 60000 {
		t.Fatalf("fractional interval should clamp to minimum: %+v", cfg)
	}
	cfg = loadConfig(&platform.Env{Vars: platform.MapVars{
		"TIMER_WORKER_INTERVAL_MS": "2e5",
	}})
	if cfg.IntervalMS != 200000 {
		t.Fatalf("exponent interval = %v", cfg.IntervalMS)
	}
}

func TestDryRunTextExactJSON(t *testing.T) {
	cfg := loadConfig(&platform.Env{Vars: platform.MapVars{}, Args: []string{"--dry-run"}})
	got := dryRunText(&platform.Env{Vars: platform.MapVars{}}, cfg)
	want := `{
  "mode": "scheduler",
  "dryRun": true,
  "flags": {
    "RUN_ONCE": false,
    "RUN_ON_START": false,
    "DRY_RUN": true
  },
  "intervals": {
    "INTERVAL_MS": 60000,
    "LOCK_TTL_SECONDS": 900,
    "LOCK_RETRY_MS": 10000
  },
  "keys": {
    "LOCK_KEY": "worker:timer:lock",
    "TIMER_ACTIVE_KEY": "timer:active",
    "timerChannelPattern": "timer:channel:{channelID}:timers",
    "timerHeartbeatPattern": "timer:channel:{channelID}:heartbeat:{timerID}",
    "timerHeartbeatUnitPattern": "timer:channel:{channelID}:heartbeat-unit:{timerID}"
  },
  "environment": {
    "NODE_ENV": "undefined",
    "TIMER_WORKER_INTERVAL_MS": "60000 (default)",
    "TIMER_WORKER_RUN_ON_START": "false (default)",
    "TIMER_WORKER_LOCK_KEY": "worker:timer:lock (default)",
    "TIMER_WORKER_LOCK_TTL_SECONDS": "900 (default)",
    "TIMER_WORKER_LOCK_RETRY_MS": "10000 (default)",
    "DRAGONFLY_HOST": "undefined"
  }
}`
	if got != want {
		t.Fatalf("dryRunText mismatch\n--- got ---\n%s\n--- want ---\n%s", got, want)
	}

	env := &platform.Env{
		Vars: platform.MapVars{
			"NODE_ENV":                      "production",
			"TIMER_WORKER_INTERVAL_MS":      "120000",
			"TIMER_WORKER_RUN_ON_START":     "true",
			"TIMER_WORKER_LOCK_KEY":         "lock:ñ😀",
			"TIMER_WORKER_LOCK_TTL_SECONDS": "600",
			"TIMER_WORKER_LOCK_RETRY_MS":    "5000",
			"DRAGONFLY_HOST":                "redis",
		},
		Args: []string{"--once", "--dry-run"},
	}
	cfg = loadConfig(env)
	custom := dryRunText(env, cfg)
	for _, fragment := range []string{
		`"mode": "once"`,
		`"RUN_ONCE": true`,
		`"RUN_ON_START": true`,
		`"DRY_RUN": true`,
		`"INTERVAL_MS": 120000`,
		`"LOCK_TTL_SECONDS": 600`,
		`"LOCK_RETRY_MS": 5000`,
		`"LOCK_KEY": "lock:ñ😀"`,
		`"NODE_ENV": "production"`,
		`"DRAGONFLY_HOST": "redis"`,
	} {
		if !strings.Contains(custom, fragment) {
			t.Fatalf("custom dry run missing %s:\n%s", fragment, custom)
		}
	}
	if strings.Contains(custom, `\u00f1`) || strings.Contains(custom, `\ud83d`) {
		t.Fatalf("dry run escaped UTF-8:\n%s", custom)
	}
}

func TestWorkerIdentity(t *testing.T) {
	if workerName != "timer" || prefix != "timer" || batchMetric != "batch_timers" {
		t.Fatalf("identity = %q %q %q", workerName, prefix, batchMetric)
	}
}
