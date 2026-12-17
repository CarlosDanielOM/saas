package activationreminder

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"dimacron/internal/platform"
)

type testClock struct {
	now   time.Time
	slept []time.Duration
}

func (c *testClock) Now() time.Time { return c.now }
func (c *testClock) After(time.Duration) <-chan time.Time {
	return make(chan time.Time)
}
func (c *testClock) Sleep(ctx context.Context, d time.Duration) error {
	c.slept = append(c.slept, d)
	return nil
}

func TestLoadConfigDefaultsAndClamps(t *testing.T) {
	cfg, err := loadConfig(&platform.Env{Vars: platform.MapVars{}})
	if err != nil {
		t.Fatalf("loadConfig defaults: %v", err)
	}
	if cfg.LockKey != defaultLockKey || cfg.LockTTLSeconds != 3600 || cfg.LockRetryMS != 10000 ||
		cfg.ReminderDays != 3 || cfg.BatchSize != 50 || !cfg.RunOnStart || cfg.RunOnce || cfg.DryRun {
		t.Fatalf("unexpected default config %+v", cfg)
	}

	cfg, err = loadConfig(&platform.Env{
		Vars: platform.MapVars{
			"ACTIVATION_REMINDER_LOCK_KEY":         "custom:key",
			"ACTIVATION_REMINDER_LOCK_TTL_SECONDS": "10",
			"ACTIVATION_REMINDER_LOCK_RETRY_MS":    "100",
			"ACTIVATION_REMINDER_DAYS":             "0",
			"ACTIVATION_REMINDER_BATCH_SIZE":       "-5",
			"ACTIVATION_REMINDER_RUN_ON_START":     "false",
		},
		Args: []string{"--once", "--dry-run"},
	})
	if err != nil {
		t.Fatalf("loadConfig clamps: %v", err)
	}
	if cfg.LockKey != "custom:key" || cfg.LockTTLSeconds != 60 || cfg.LockRetryMS != 2000 ||
		cfg.ReminderDays != 1 || cfg.BatchSize != 1 || cfg.RunOnStart {
		t.Fatalf("unexpected clamped config %+v", cfg)
	}
	if !cfg.RunOnce || !cfg.DryRun {
		t.Fatalf("expected args flags set: %+v", cfg)
	}

	cfg, err = loadConfig(&platform.Env{
		Vars: platform.MapVars{
			"ACTIVATION_REMINDER_LOCK_KEY":     "",
			"ACTIVATION_REMINDER_RUN_ON_START": "FALSE",
		},
	})
	if err != nil {
		t.Fatalf("loadConfig uppercase FALSE: %v", err)
	}
	if cfg.LockKey != defaultLockKey || !cfg.RunOnStart {
		t.Fatalf("empty key must default and only exact false disables run on start: %+v", cfg)
	}

	if _, err := loadConfig(&platform.Env{Vars: platform.MapVars{"ACTIVATION_REMINDER_DAYS": "abc"}}); err == nil {
		t.Fatal("expected invalid integer error")
	}
}

func TestDryRunTextMatchesLegacyConfigQuirk(t *testing.T) {
	env := &platform.Env{
		Vars: platform.MapVars{
			"NODE_ENV":                             "test",
			"ACTIVATION_REMINDER_LOCK_TTL_SECONDS": "0",
			"ACTIVATION_REMINDER_DAYS":             "5",
		},
		Args: []string{"--once"},
	}
	cfg, err := loadConfig(env)
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	text := dryRunText(env, cfg)
	if strings.HasPrefix(text, "\n") || strings.HasSuffix(text, "\n") {
		t.Fatalf("dry-run text must not have wrapper newlines: %q", text)
	}
	var decoded struct {
		Mode   string `json:"mode"`
		DryRun bool   `json:"dryRun"`
		Flags  struct {
			RunOnce    bool `json:"RUN_ONCE"`
			RunOnStart bool `json:"RUN_ON_START"`
			DryRun     bool `json:"DRY_RUN"`
		} `json:"flags"`
		Intervals struct {
			LockTTLSeconds int64 `json:"LOCK_TTL_SECONDS"`
			LockRetryMS    int64 `json:"LOCK_RETRY_MS"`
			ReminderDays   int64 `json:"REMINDER_DAYS"`
			BatchSize      int64 `json:"BATCH_SIZE"`
		} `json:"intervals"`
		Keys struct {
			LockKey string `json:"LOCK_KEY"`
		} `json:"keys"`
		Environment map[string]string `json:"environment"`
	}
	if err := json.Unmarshal([]byte(text), &decoded); err != nil {
		t.Fatalf("dry-run JSON invalid: %v\n%s", err, text)
	}
	if decoded.Mode != "once" || !decoded.DryRun || !decoded.Flags.RunOnce || !decoded.Flags.RunOnStart || !decoded.Flags.DryRun {
		t.Fatalf("unexpected dry-run flags %+v", decoded)
	}
	if decoded.Intervals.LockTTLSeconds != 60 || decoded.Intervals.LockRetryMS != 10000 ||
		decoded.Intervals.ReminderDays != 5 || decoded.Intervals.BatchSize != 50 {
		t.Fatalf("unexpected dry-run intervals %+v", decoded.Intervals)
	}
	if decoded.Keys.LockKey != defaultLockKey {
		t.Fatalf("lock key = %q", decoded.Keys.LockKey)
	}
	if decoded.Environment["NODE_ENV"] != "test" ||
		decoded.Environment["ACTIVATION_REMINDER_LOCK_TTL_SECONDS"] != "0" ||
		decoded.Environment["ACTIVATION_REMINDER_LOCK_RETRY_MS"] != "10000 (default)" ||
		decoded.Environment["ACTIVATION_REMINDER_DAYS"] != "5" ||
		decoded.Environment["ACTIVATION_REMINDER_BATCH_SIZE"] != "50 (default)" ||
		decoded.Environment["ACTIVATION_REMINDER_RUN_ON_START"] != "false (default)" {
		t.Fatalf("unexpected environment map %#v", decoded.Environment)
	}
	order := []string{`"mode"`, `"dryRun"`, `"flags"`, `"intervals"`, `"keys"`, `"environment"`, `"NODE_ENV"`, `"ACTIVATION_REMINDER_LOCK_TTL_SECONDS"`, `"ACTIVATION_REMINDER_RUN_ON_START"`}
	last := -1
	for _, token := range order {
		index := strings.Index(text, token)
		if index <= last {
			t.Fatalf("expected %s after previous key in dry-run JSON:\n%s", token, text)
		}
		last = index
	}
}
