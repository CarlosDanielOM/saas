package followledger

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"dimacron/internal/platform"
)

func TestLoadConfigDefaultsAndFlags(t *testing.T) {
	env := &platform.Env{Vars: platform.MapVars{}, Args: []string{"--once", "--dry-run"}}
	cfg, err := loadConfig(env)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.LockTTLSeconds != 86400 || cfg.LockTTL != 24*time.Hour {
		t.Fatalf("lock = %d/%s", cfg.LockTTLSeconds, cfg.LockTTL)
	}
	if cfg.RequestDelayMS != 1000 || cfg.RequestDelay != time.Second {
		t.Fatalf("delay = %d/%s", cfg.RequestDelayMS, cfg.RequestDelay)
	}
	if cfg.WriteBatchSize != 250 {
		t.Fatalf("batch = %d", cfg.WriteBatchSize)
	}
	if cfg.ChannelLockSeconds != 3600 || cfg.ChannelLockTTL != time.Hour {
		t.Fatalf("channel lock = %d/%s", cfg.ChannelLockSeconds, cfg.ChannelLockTTL)
	}
	if cfg.QueueBlockTimeoutSeconds != 5 || cfg.QueueBlockTimeout != 5*time.Second {
		t.Fatalf("queue block = %d/%s", cfg.QueueBlockTimeoutSeconds, cfg.QueueBlockTimeout)
	}
	if cfg.RunOnStart || !cfg.RunOnce || !cfg.DryRun {
		t.Fatalf("flags = %+v", cfg)
	}
}

func TestLoadConfigClampsAndParses(t *testing.T) {
	env := &platform.Env{
		Vars: platform.MapVars{
			"FOLLOW_LEDGER_LOCK_TTL_SECONDS":            "17",
			"FOLLOW_LEDGER_REQUEST_DELAY_MS":            "250",
			"FOLLOW_LEDGER_WRITE_BATCH_SIZE":            "0",
			"FOLLOW_LEDGER_CHANNEL_LOCK_SECONDS":        "50",
			"FOLLOW_LEDGER_QUEUE_BLOCK_TIMEOUT_SECONDS": "0",
			"FOLLOW_LEDGER_RUN_ON_START":                "true",
		},
	}
	cfg, err := loadConfig(env)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.LockTTLSeconds != 17 || cfg.LockTTL != 17*time.Second {
		t.Fatalf("lock = %d/%s", cfg.LockTTLSeconds, cfg.LockTTL)
	}
	if cfg.RequestDelayMS != 1000 || cfg.RequestDelay != time.Second {
		t.Fatalf("delay clamp = %d/%s", cfg.RequestDelayMS, cfg.RequestDelay)
	}
	if cfg.WriteBatchSize != 1 {
		t.Fatalf("batch clamp = %d", cfg.WriteBatchSize)
	}
	if cfg.ChannelLockSeconds != 300 || cfg.ChannelLockTTL != 300*time.Second {
		t.Fatalf("channel lock clamp = %d/%s", cfg.ChannelLockSeconds, cfg.ChannelLockTTL)
	}
	if cfg.QueueBlockTimeoutSeconds != 1 || cfg.QueueBlockTimeout != time.Second {
		t.Fatalf("queue clamp = %d/%s", cfg.QueueBlockTimeoutSeconds, cfg.QueueBlockTimeout)
	}
	if !cfg.RunOnStart || cfg.RunOnce || cfg.DryRun {
		t.Fatalf("flags = %+v", cfg)
	}
	custom, err := loadConfig(&platform.Env{Vars: platform.MapVars{
		"FOLLOW_LEDGER_REQUEST_DELAY_MS":            "2500",
		"FOLLOW_LEDGER_WRITE_BATCH_SIZE":            "42",
		"FOLLOW_LEDGER_CHANNEL_LOCK_SECONDS":        "777",
		"FOLLOW_LEDGER_QUEUE_BLOCK_TIMEOUT_SECONDS": "9",
	}})
	if err != nil {
		t.Fatal(err)
	}
	if custom.RequestDelayMS != 2500 || custom.WriteBatchSize != 42 ||
		custom.ChannelLockSeconds != 777 || custom.QueueBlockTimeoutSeconds != 9 {
		t.Fatalf("custom = %+v", custom)
	}
}

func TestLoadConfigRejectsInvalidValues(t *testing.T) {
	cases := []struct {
		name string
		key  string
		val  string
	}{
		{"invalid integer", "FOLLOW_LEDGER_REQUEST_DELAY_MS", "abc"},
		{"lock zero", "FOLLOW_LEDGER_LOCK_TTL_SECONDS", "0"},
		{"lock negative", "FOLLOW_LEDGER_LOCK_TTL_SECONDS", "-5"},
		{"lock overflow", "FOLLOW_LEDGER_LOCK_TTL_SECONDS", "999999999999999999"},
		{"delay overflow", "FOLLOW_LEDGER_REQUEST_DELAY_MS", "999999999999999999"},
		{"channel overflow", "FOLLOW_LEDGER_CHANNEL_LOCK_SECONDS", "999999999999999999"},
		{"queue overflow", "FOLLOW_LEDGER_QUEUE_BLOCK_TIMEOUT_SECONDS", "999999999999999999"},
		{"batch bad", "FOLLOW_LEDGER_WRITE_BATCH_SIZE", "1.5"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := loadConfig(&platform.Env{Vars: platform.MapVars{tc.key: tc.val}})
			if err == nil {
				t.Fatal("expected error")
			}
			if !strings.Contains(err.Error(), tc.key) {
				t.Fatalf("error %q does not name %s", err, tc.key)
			}
		})
	}
}

func TestDryRunTextJSON(t *testing.T) {
	env := &platform.Env{
		Vars: platform.MapVars{
			"NODE_ENV":                                  "production",
			"FOLLOW_LEDGER_LOCK_TTL_SECONDS":            "90",
			"FOLLOW_LEDGER_REQUEST_DELAY_MS":            "1500",
			"FOLLOW_LEDGER_WRITE_BATCH_SIZE":            "12",
			"FOLLOW_LEDGER_CHANNEL_LOCK_SECONDS":        "600",
			"FOLLOW_LEDGER_QUEUE_BLOCK_TIMEOUT_SECONDS": "8",
			"FOLLOW_LEDGER_RUN_ON_START":                "true",
		},
		Args: []string{"--once", "--dry-run"},
	}
	cfg, err := loadConfig(env)
	if err != nil {
		t.Fatal(err)
	}
	text := dryRunText(cfg, env)
	var decoded map[string]any
	if err := json.Unmarshal([]byte(text), &decoded); err != nil {
		t.Fatalf("dry-run JSON invalid: %v\n%s", err, text)
	}
	if decoded["mode"] != "once" || decoded["dryRun"] != true {
		t.Fatalf("decoded = %#v", decoded)
	}
	flags := decoded["flags"].(map[string]any)
	if flags["RUN_ONCE"] != true || flags["RUN_ON_START"] != true || flags["DRY_RUN"] != true {
		t.Fatalf("flags = %#v", flags)
	}
	intervals := decoded["intervals"].(map[string]any)
	wantIntervals := map[string]float64{
		"LOCK_TTL_SECONDS": 90, "REQUEST_DELAY_MS": 1500, "WRITE_BATCH_SIZE": 12,
		"CHANNEL_LOCK_SECONDS": 600, "QUEUE_BLOCK_TIMEOUT_SECONDS": 8,
	}
	for key, want := range wantIntervals {
		if intervals[key] != want {
			t.Fatalf("interval %s = %v, want %v", key, intervals[key], want)
		}
	}
	keys := decoded["keys"].(map[string]any)
	if keys["LOCK_KEY"] != "worker:follow-ledger:daily:lock" ||
		keys["CHANNEL_LOCK_PREFIX"] != "cron:follow-ledger:running" ||
		keys["CRON_JOBS_QUEUE_KEY"] != "cron:jobs:queue" ||
		keys["CRON_JOBS_DEAD_LETTER_KEY"] != "cron:jobs:dead-letter" ||
		keys["FOLLOW_LEDGER_JOB_NAME"] != "follow-ledger-sync" {
		t.Fatalf("keys = %#v", keys)
	}
	environment := decoded["environment"].(map[string]any)
	if environment["NODE_ENV"] != "production" ||
		environment["FOLLOW_LEDGER_LOCK_TTL_SECONDS"] != "90" ||
		environment["FOLLOW_LEDGER_RUN_ON_START"] != "true" {
		t.Fatalf("environment = %#v", environment)
	}
	if strings.Contains(text, `\u003c`) {
		t.Fatalf("HTML characters were escaped: %s", text)
	}
	if strings.Index(text, `"mode"`) > strings.Index(text, `"dryRun"`) {
		t.Fatalf("top-level JSON order changed: %s", text)
	}

	defaultsText := dryRunText(Config{LockTTLSeconds: 86400, RequestDelayMS: 1000, WriteBatchSize: 250, ChannelLockSeconds: 3600, QueueBlockTimeoutSeconds: 5}, &platform.Env{Vars: platform.MapVars{"NODE_ENV": "<ñ>"}})
	defaultsDecoded := map[string]any{}
	if err := json.Unmarshal([]byte(defaultsText), &defaultsDecoded); err != nil {
		t.Fatalf("defaults dry-run invalid: %v", err)
	}
	envMap := defaultsDecoded["environment"].(map[string]any)
	if envMap["NODE_ENV"] != "<ñ>" || envMap["FOLLOW_LEDGER_LOCK_TTL_SECONDS"] != "86400 (default)" ||
		envMap["FOLLOW_LEDGER_REQUEST_DELAY_MS"] != "1000 (default)" ||
		envMap["FOLLOW_LEDGER_WRITE_BATCH_SIZE"] != "250 (default)" ||
		envMap["FOLLOW_LEDGER_CHANNEL_LOCK_SECONDS"] != "3600 (default)" ||
		envMap["FOLLOW_LEDGER_QUEUE_BLOCK_TIMEOUT_SECONDS"] != "5 (default)" ||
		envMap["FOLLOW_LEDGER_RUN_ON_START"] != "false (default)" {
		t.Fatalf("defaults environment = %#v", envMap)
	}
	noNodeText := dryRunText(Config{}, &platform.Env{Vars: platform.MapVars{}})
	if !strings.Contains(noNodeText, `"NODE_ENV": "undefined"`) {
		t.Fatalf("missing undefined NODE_ENV default: %s", noNodeText)
	}
	if !strings.Contains(noNodeText, `"mode": "scheduler"`) || !strings.Contains(noNodeText, `"DRY_RUN": false`) {
		t.Fatalf("unexpected default mode/flags: %s", noNodeText)
	}
}
