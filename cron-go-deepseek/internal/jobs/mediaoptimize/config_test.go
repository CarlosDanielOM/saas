package mediaoptimize

import (
	"testing"
	"time"

	"dimacron/internal/platform"
)

func TestBackfillLimitParsing(t *testing.T) {
	if cfg, err := loadConfig(nil); err != nil || cfg.BackfillLimit != nil {
		t.Fatalf("nil env config = %+v, %v", cfg, err)
	}
	if cfg, err := loadConfig(&platform.Env{Vars: platform.MapVars{}}); err != nil || cfg.BackfillLimit != nil {
		t.Fatalf("absent limit config = %+v, %v", cfg, err)
	}
	cases := map[string]int64{
		"0":                      0,
		"5":                      5,
		"0005":                   5,
		"9007199254740991":       9007199254740991,
		"0000000000000000000001": 1,
	}
	for raw, expected := range cases {
		cfg, err := loadConfig(&platform.Env{Vars: platform.MapVars{"MEDIA_OPTIMIZE_BACKFILL_LIMIT": raw}})
		if err != nil {
			t.Fatalf("loadConfig(%q): %v", raw, err)
		}
		if cfg.BackfillLimit == nil || *cfg.BackfillLimit != expected {
			t.Fatalf("limit(%q) = %v, want %d", raw, cfg.BackfillLimit, expected)
		}
	}
	for _, raw := range []string{"", "-1", "1.5", " 1", "1 ", "abc", "9007199254740992", "١"} {
		_, err := loadConfig(&platform.Env{Vars: platform.MapVars{"MEDIA_OPTIMIZE_BACKFILL_LIMIT": raw}})
		if err == nil || err.Error() != backfillLimitError {
			t.Fatalf("loadConfig(%q) error = %v", raw, err)
		}
	}
}

func TestDryRunAndDelayConstants(t *testing.T) {
	if dryRunText != "media-optimize: check host pressure, then optimize at most one asset per pass" {
		t.Fatalf("dryRunText = %q", dryRunText)
	}
	if workerName != "media-optimize" || prefix != "media_optimize" || batchMetric != "batch_assets" || mongoCaller != "MediaOptimizeWorker" {
		t.Fatalf("worker constants changed")
	}
	if idleDelay != 10*time.Second || jobLease != 60*time.Second || maxAttempts != 3 || maxInputBytes != 210_000_000 {
		t.Fatalf("job constants changed")
	}
	if got := passDelay(platform.Outcome{Events: 1, Failed: true}); got != 0 {
		t.Fatalf("delay after work = %s", got)
	}
	if got := passDelay(platform.Outcome{Events: 0}); got != 10*time.Second {
		t.Fatalf("idle delay = %s", got)
	}
}
