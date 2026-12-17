package eventsubreconciliation

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"dimacron/internal/platform"
)

func TestConfigDefaultsMatchWorkerContract(t *testing.T) {
	cfg, err := loadConfig(&platform.Env{Vars: platform.MapVars{}})
	if err != nil {
		t.Fatalf("loadConfig error = %v", err)
	}
	if !cfg.Enabled || !cfg.RunOnStart || cfg.RunOnce {
		t.Fatalf("flags = %+v", cfg)
	}
	if cfg.Interval != 6*time.Hour || cfg.RequestDelay != 250*time.Millisecond || cfg.LockTTL != 3*time.Hour {
		t.Fatalf("durations = %+v", cfg)
	}
	if cfg.MissingGrace != 12*time.Hour || cfg.UnhealthyRatio != 0.25 || cfg.UnhealthyMin != 5 {
		t.Fatalf("grace/breaker = %+v", cfg)
	}
	if cfg.LockKey != "worker:eventsub-reconciliation:lock" {
		t.Fatalf("lock key = %q", cfg.LockKey)
	}
}

func TestConfigClampsEnvValuesAndParsesMultibyteLockKey(t *testing.T) {
	env := &platform.Env{
		Args: []string{"--once"},
		Vars: platform.MapVars{
			envInterval:       "1000",
			envRequestDelay:   "-5",
			envLockKey:        "lock:ñandú-漢字-😀",
			envLockTTL:        "100",
			envMissingGrace:   "1000",
			envUnhealthyRatio: "2",
			envUnhealthyMin:   "0",
			envRunOnStart:     "false",
		},
	}
	cfg, err := loadConfig(env)
	if err != nil {
		t.Fatalf("loadConfig error = %v", err)
	}
	if cfg.Interval != time.Hour {
		t.Fatalf("interval clamp = %v", cfg.Interval)
	}
	if cfg.RequestDelay != 0 {
		t.Fatalf("request delay clamp = %v", cfg.RequestDelay)
	}
	if cfg.LockKey != "lock:ñandú-漢字-😀" || !utf8.ValidString(cfg.LockKey) {
		t.Fatalf("lock key = %q", cfg.LockKey)
	}
	if cfg.LockTTL != 600*time.Second {
		t.Fatalf("lock ttl clamp = %v", cfg.LockTTL)
	}
	if cfg.MissingGrace != time.Minute {
		t.Fatalf("grace clamp = %v", cfg.MissingGrace)
	}
	if cfg.UnhealthyRatio != 1 {
		t.Fatalf("ratio clamp high = %v", cfg.UnhealthyRatio)
	}
	if cfg.UnhealthyMin != 1 {
		t.Fatalf("min count clamp = %d", cfg.UnhealthyMin)
	}
	if cfg.RunOnStart || !cfg.RunOnce {
		t.Fatalf("flags = %+v", cfg)
	}

	zero := &platform.Env{Vars: platform.MapVars{
		envInterval: "0", envRequestDelay: "0", envLockTTL: "0",
		envMissingGrace: "0", envUnhealthyRatio: "-1", envUnhealthyMin: "0",
	}}
	cfg, err = loadConfig(zero)
	if err != nil {
		t.Fatalf("zero loadConfig error = %v", err)
	}
	if cfg.Interval != time.Hour || cfg.RequestDelay != 0 || cfg.LockTTL != 600*time.Second ||
		cfg.MissingGrace != time.Minute || cfg.UnhealthyRatio != 0 || cfg.UnhealthyMin != 1 {
		t.Fatalf("zero cfg = %+v", cfg)
	}
}

func TestConfigRejectsInvalidNumbers(t *testing.T) {
	cases := []struct {
		key string
		val string
	}{
		{envInterval, "abc"},
		{envRequestDelay, "1.5"},
		{envLockTTL, "nan"},
		{envMissingGrace, "x"},
		{envUnhealthyRatio, "abc"},
		{envUnhealthyRatio, "NaN"},
		{envUnhealthyMin, "many"},
	}
	for _, tc := range cases {
		env := &platform.Env{Vars: platform.MapVars{tc.key: tc.val}}
		if _, err := loadConfig(env); err == nil || !strings.Contains(err.Error(), tc.key) {
			t.Fatalf("loadConfig(%s=%q) error = %v", tc.key, tc.val, err)
		}
	}
}

func TestEnabledOnlyWhenNotExactFalse(t *testing.T) {
	for _, value := range []string{"", "true", "False", "0", " false"} {
		if !isEnabled(&platform.Env{Vars: platform.MapVars{envEnabled: value}}) {
			t.Fatalf("enabled for %q should be true", value)
		}
	}
	if isEnabled(&platform.Env{Vars: platform.MapVars{envEnabled: "false"}}) {
		t.Fatal("exact false must disable")
	}
}

func TestDisabledTextExactPrettyJSON(t *testing.T) {
	want := "{\n  \"worker\": \"eventsub_reconciliation\",\n  \"message\": \"EventSub reconciliation worker disabled; EVENTSUB_RECONCILIATION_ENABLED=false\",\n  \"enabled\": false\n}"
	if got := disabledText(); got != want {
		t.Fatalf("disabledText = %q, want %q", got, want)
	}
	var decoded map[string]any
	if err := json.Unmarshal([]byte(disabledText()), &decoded); err != nil {
		t.Fatalf("disabled JSON invalid: %v", err)
	}
	if decoded["worker"] != "eventsub_reconciliation" || decoded["enabled"] != false {
		t.Fatalf("disabled payload = %#v", decoded)
	}
}

func TestDryRunTextResolvedConfigurationAndFlags(t *testing.T) {
	cfg, err := loadConfig(&platform.Env{Vars: platform.MapVars{}})
	if err != nil {
		t.Fatalf("loadConfig error = %v", err)
	}
	raw := dryRunText(cfg)
	var payload map[string]any
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		t.Fatalf("dry run JSON invalid: %v", err)
	}
	if payload["worker"] != "eventsub_reconciliation" || payload["message"] != "Dry run mode - resolved configuration" {
		t.Fatalf("dry run identity = %#v", payload)
	}
	config := payload["config"].(map[string]any)
	if config["intervalMs"] != float64(21600000) ||
		config["requestDelayMs"] != float64(250) ||
		config["missingGraceMs"] != float64(43200000) ||
		config["unhealthyCircuitBreakerRatio"] != 0.25 ||
		config["unhealthyCircuitBreakerMinCount"] != float64(5) ||
		config["lockKey"] != "worker:eventsub-reconciliation:lock" ||
		config["lockTtlSeconds"] != float64(10800) ||
		config["runOnStart"] != true ||
		config["runOnce"] != false {
		t.Fatalf("dry run config = %#v", config)
	}

	cfg.RunOnce = true
	cfg.LockKey = "lock:ñandú"
	rawOnce := dryRunText(cfg)
	if !strings.Contains(rawOnce, `"runOnce": true`) || !strings.Contains(rawOnce, `"lockKey": "lock:ñandú"`) || !utf8.ValidString(rawOnce) {
		t.Fatalf("dry run once/lock = %q", rawOnce)
	}
}

func TestDryRunKeyOrderMatchesBaseline(t *testing.T) {
	cfg := Config{
		Interval:       6 * time.Hour,
		RequestDelay:   250 * time.Millisecond,
		LockKey:        defaultLockKey,
		LockTTL:        3 * time.Hour,
		MissingGrace:   12 * time.Hour,
		UnhealthyRatio: 0.25,
		UnhealthyMin:   5,
		RunOnStart:     true,
	}
	raw := dryRunText(cfg)
	keys := []string{
		`"worker"`, `"message"`, `"config"`,
		`"intervalMs"`, `"requestDelayMs"`, `"missingGraceMs"`,
		`"unhealthyCircuitBreakerRatio"`, `"unhealthyCircuitBreakerMinCount"`,
		`"lockKey"`, `"lockTtlSeconds"`, `"runOnStart"`, `"runOnce"`,
	}
	last := -1
	for _, key := range keys {
		index := strings.Index(raw, key)
		if index < 0 || index < last {
			t.Fatalf("key %s out of order in %s", key, raw)
		}
		last = index
	}
}
