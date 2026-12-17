package supervisor

import (
	"testing"
	"time"
)

func TestParseRestartDelayAndFlags(t *testing.T) {
	cases := []struct {
		raw  string
		want time.Duration
	}{
		{"", 5 * time.Second},
		{"   ", time.Second},
		{"0", time.Second},
		{"999", time.Second},
		{"1000", time.Second},
		{"2500", 2500 * time.Millisecond},
		{"1500.5", 1500*time.Millisecond + 500*time.Microsecond},
		{"abc", 5 * time.Second},
		{"NaN", 5 * time.Second},
		{"Infinity", 5 * time.Second},
		{"-5", time.Second},
		{"1e3", time.Second},
	}
	for _, tc := range cases {
		cfg := resolveConfig(fakeVars{values: map[string]string{"CRON_WORKER_RESTART_DELAY_MS": tc.raw}}, nil)
		if cfg.restartDelay != tc.want {
			t.Errorf("raw %q: restartDelay = %v, want %v", tc.raw, cfg.restartDelay, tc.want)
		}
		if cfg.once || cfg.dryRun {
			t.Errorf("raw %q: unexpected flags once=%v dryRun=%v", tc.raw, cfg.once, cfg.dryRun)
		}
	}

	cfg := resolveConfig(fakeVars{}, []string{"--dry-run", "--once", "--other"})
	if !cfg.once || !cfg.dryRun {
		t.Fatalf("flags: once=%v dryRun=%v, want true/true", cfg.once, cfg.dryRun)
	}
	cfg = resolveConfig(fakeVars{}, []string{"--once=false"})
	if cfg.once || cfg.dryRun {
		t.Fatalf("exact-match flags: once=%v dryRun=%v, want false/false", cfg.once, cfg.dryRun)
	}
}
