package supervisor

import (
	"math"
	"testing"
	"time"

	"dimacron/internal/core"
)

func TestRestartDelayKeepsTSDefaultMinimumAndNumberParsing(t *testing.T) {
	if got := resolveConfig(core.MapVars{}, nil); got != (Config{RestartDelay: 5 * time.Second}) {
		t.Fatalf("default = %+v", got)
	}
	cases := map[string]time.Duration{
		"": 5 * time.Second, "0": time.Second, "-5": time.Second, "500": time.Second, " ": time.Second,
		"1000": time.Second, "7500": 7500 * time.Millisecond, "NaN": 5 * time.Second, "Infinity": 5 * time.Second,
		"-Infinity": 5 * time.Second, "bad": 5 * time.Second, "0x1F40": 8 * time.Second, "0b11": time.Second,
		"1e4": 10 * time.Second, "\u00a07500\n": 7500 * time.Millisecond, "\ufeff2000\u3000": 2 * time.Second,
		"7_500": 5 * time.Second, "1500.5": 1500500 * time.Microsecond, "+2000": 2 * time.Second, ".75e4": 7500 * time.Millisecond,
		"--2000": 5 * time.Second, "-0x10": 5 * time.Second, "0x": 5 * time.Second, "1e": 5 * time.Second,
		"2000ms": 5 * time.Second, "1e999": 5 * time.Second, "1e300": time.Duration(math.MaxInt64), "٣٠٠٠": 5 * time.Second,
	}
	for raw, want := range cases {
		got := resolveConfig(core.MapVars{restartDelayEnv: raw}, nil).RestartDelay
		if got != want {
			t.Errorf("%q: delay = %v, want %v", raw, got, want)
		}
	}
}

func TestModeFlagsAreExact(t *testing.T) {
	got := resolveConfig(core.MapVars{}, []string{"--dry-run", "--once"})
	if !got.Once || !got.DryRun || !got.singleRun() {
		t.Fatalf("flags = %+v", got)
	}
	got = resolveConfig(core.MapVars{}, []string{"--once=1", "--dry-run ", "-once", "--DRY-RUN"})
	if got.Once || got.DryRun || got.singleRun() {
		t.Fatalf("inexact flags were accepted: %+v", got)
	}
	if !(Config{DryRun: true}).singleRun() {
		t.Fatal("a dry run must never restart its children")
	}
}
