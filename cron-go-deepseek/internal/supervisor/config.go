package supervisor

import (
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"dimacron/internal/platform"
)

const (
	// SHUTDOWN_MS is the grace period before SIGKILL, matching cron.index.ts.
	SHUTDOWN_MS = 25000
	// ShutdownMS is the Go-style alias for SHUTDOWN_MS.
	ShutdownMS = SHUTDOWN_MS

	defaultRestartDelayMs = 5000
	minRestartDelayMs     = 1000
)

const shutdownTimeout = SHUTDOWN_MS * time.Millisecond

type config struct {
	once           bool
	dryRun         bool
	restartDelay   time.Duration
	restartDelayMs float64
}

func resolveConfig(vars platform.Vars, args []string) config {
	rawDelay := ""
	if vars != nil {
		rawDelay = vars.Get("CRON_WORKER_RESTART_DELAY_MS")
	}
	delayMs := parseRestartDelayMs(rawDelay)
	return config{
		once:           slices.Contains(args, "--once"),
		dryRun:         slices.Contains(args, "--dry-run"),
		restartDelay:   time.Duration(delayMs * float64(time.Millisecond)),
		restartDelayMs: delayMs,
	}
}

func parseRestartDelayMs(raw string) float64 {
	if raw == "" {
		return defaultRestartDelayMs
	}
	trimmed := strings.TrimSpace(raw)
	value := 0.0
	if trimmed != "" {
		parsed, err := strconv.ParseFloat(trimmed, 64)
		if err != nil || math.IsNaN(parsed) || math.IsInf(parsed, 0) {
			return defaultRestartDelayMs
		}
		value = parsed
	}
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return defaultRestartDelayMs
	}
	if value < minRestartDelayMs {
		return minRestartDelayMs
	}
	return value
}
