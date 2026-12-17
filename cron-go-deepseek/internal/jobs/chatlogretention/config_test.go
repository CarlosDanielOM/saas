package chatlogretention

import (
	"testing"
	"time"

	"dimacron/internal/platform"
)

func TestLoadConfigExactEnvironmentSwitches(t *testing.T) {
	cases := []struct {
		name       string
		enabled    string
		runOnStart string
		wantEnable bool
		wantRun    bool
	}{
		{name: "defaults", wantEnable: true, wantRun: false},
		{name: "disabled exact", enabled: "false", wantEnable: false, wantRun: false},
		{name: "disabled casing not exact", enabled: "False", wantEnable: true, wantRun: false},
		{name: "disabled padded not exact", enabled: " false", wantEnable: true, wantRun: false},
		{name: "run exact", enabled: "true", runOnStart: "true", wantEnable: true, wantRun: true},
		{name: "run casing not exact", runOnStart: "TRUE", wantEnable: true, wantRun: false},
		{name: "run padded not exact", runOnStart: " true", wantEnable: true, wantRun: false},
		{name: "run one not exact", runOnStart: "1", wantEnable: true, wantRun: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := &platform.Env{Vars: platform.MapVars{
				"CHAT_LOG_RETENTION_ENABLED":      tc.enabled,
				"CHAT_LOG_RETENTION_RUN_ON_START": tc.runOnStart,
			}}
			cfg := loadConfig(env)
			if cfg.Enabled != tc.wantEnable || cfg.RunOnStart != tc.wantRun {
				t.Fatalf("cfg = %#v", cfg)
			}
			if cfg.IdleWake != 60*time.Second || cfg.Retry != 60*time.Second || cfg.Watchdog != 5*time.Minute {
				t.Fatalf("durations = %#v", cfg)
			}
		})
	}
}

func TestDryRunTextMatchesBaselineJSON(t *testing.T) {
	if got, want := dryRunText(false),
		`{"worker":"chat_log_retention","schedule":"daily at 00:00 UTC","retentionDays":{"free":15,"premium":45,"pro":120},"runOnStart":false}`; got != want {
		t.Fatalf("dryRunText(false) = %s, want %s", got, want)
	}
	if got, want := dryRunText(true),
		`{"worker":"chat_log_retention","schedule":"daily at 00:00 UTC","retentionDays":{"free":15,"premium":45,"pro":120},"runOnStart":true}`; got != want {
		t.Fatalf("dryRunText(true) = %s, want %s", got, want)
	}
	if disabledText != `{"worker":"chat_log_retention","message":"Chat log retention worker disabled","enabled":false}` {
		t.Fatalf("disabledText = %s", disabledText)
	}
}

func TestStateKeysAndTTLsMatchBaseline(t *testing.T) {
	if completedKey != "worker:chat-log-retention:last-completed" {
		t.Fatalf("completedKey = %q", completedKey)
	}
	if got := attemptsKey("2026-12-10"); got != "worker:chat-log-retention:attempts:2026-12-10" {
		t.Fatalf("attemptsKey = %q", got)
	}
	if attemptsTTL != 48*time.Hour || completedTTL != 8*24*time.Hour || maxRunsPerDay != 3 {
		t.Fatalf("state constants = %s/%s/%d", attemptsTTL, completedTTL, maxRunsPerDay)
	}
	if idleWake != time.Minute || retry != time.Minute || watchdog != 5*time.Minute {
		t.Fatalf("pacing constants = %s/%s/%s", idleWake, retry, watchdog)
	}
	if got := isoMillis(time.Date(2026, 12, 10, 0, 0, 0, 123_456_789, time.UTC)); got != "2026-12-10T00:00:00.123Z" {
		t.Fatalf("isoMillis = %q", got)
	}
}
