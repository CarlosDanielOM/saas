package eventsubreconciliation

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"dimacron/internal/platform"
)

const (
	workerName  = "eventsub-reconciliation"
	prefix      = "eventsub_reconciliation"
	batchMetric = "batch_channels"

	logWorker   = "eventsub_reconciliation"
	mongoCaller = "EventsubReconciliationWorker"
	cacheCaller = "EventsubReconciliationWorker"

	defaultInterval       = 6 * time.Hour
	minimumInterval       = time.Hour
	defaultRequestDelay   = 250 * time.Millisecond
	defaultLockKey        = "worker:eventsub-reconciliation:lock"
	defaultLockTTL        = 3 * time.Hour
	minimumLockTTL        = 10 * time.Minute
	defaultMissingGrace   = 12 * time.Hour
	minimumMissingGrace   = time.Minute
	defaultUnhealthyRatio = 0.25
	defaultUnhealthyMin   = int64(5)

	envEnabled        = "EVENTSUB_RECONCILIATION_ENABLED"
	envInterval       = "EVENTSUB_RECONCILIATION_INTERVAL_MS"
	envRequestDelay   = "EVENTSUB_RECONCILIATION_REQUEST_DELAY_MS"
	envLockKey        = "EVENTSUB_RECONCILIATION_LOCK_KEY"
	envLockTTL        = "EVENTSUB_RECONCILIATION_LOCK_TTL_SECONDS"
	envMissingGrace   = "EVENTSUB_RECONCILIATION_MISSING_GRACE_MS"
	envUnhealthyRatio = "EVENTSUB_RECONCILIATION_UNHEALTHY_RATIO"
	envUnhealthyMin   = "EVENTSUB_RECONCILIATION_UNHEALTHY_MIN_COUNT"
	envRunOnStart     = "EVENTSUB_RECONCILIATION_RUN_ON_START"
)

// Config holds the resolved worker settings.
type Config struct {
	Enabled        bool
	Interval       time.Duration
	RequestDelay   time.Duration
	LockKey        string
	LockTTL        time.Duration
	MissingGrace   time.Duration
	UnhealthyRatio float64
	UnhealthyMin   int
	RunOnStart     bool
	RunOnce        bool
}

func varsFor(env *platform.Env) platform.Vars {
	if env != nil && env.Vars != nil {
		return env.Vars
	}
	return platform.OSVars{}
}

func isEnabled(env *platform.Env) bool {
	return varsFor(env).Get(envEnabled) != "false"
}

func argPresent(args []string, flag string) bool {
	for _, arg := range args {
		if arg == flag {
			return true
		}
	}
	return false
}

func parseRatio(raw string, key string) (float64, error) {
	value, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if err != nil || math.IsNaN(value) {
		return 0, fmt.Errorf("env %s: must be a number", key)
	}
	if value < 0 {
		return 0, nil
	}
	if value > 1 {
		return 1, nil
	}
	return value, nil
}

func loadConfig(env *platform.Env) (Config, error) {
	if env == nil {
		env = &platform.Env{}
	}
	cfg := Config{
		Enabled:    isEnabled(env),
		LockKey:    varsFor(env).Get(envLockKey),
		RunOnStart: varsFor(env).Get(envRunOnStart) != "false",
		RunOnce:    argPresent(env.Args, "--once"),
	}
	if cfg.LockKey == "" {
		cfg.LockKey = defaultLockKey
	}
	interval, err := env.Duration(envInterval, defaultInterval, minimumInterval, time.Duration(math.MaxInt64))
	if err != nil {
		return Config{}, err
	}
	cfg.Interval = interval

	delay, err := env.Duration(envRequestDelay, defaultRequestDelay, 0, time.Duration(math.MaxInt64))
	if err != nil {
		return Config{}, err
	}
	cfg.RequestDelay = delay

	maxLockSeconds := int64(math.MaxInt64) / int64(time.Second)
	lockSeconds, err := env.Int(envLockTTL, int64(defaultLockTTL/time.Second), int64(minimumLockTTL/time.Second), maxLockSeconds)
	if err != nil {
		return Config{}, err
	}
	cfg.LockTTL = time.Duration(lockSeconds) * time.Second

	grace, err := env.Duration(envMissingGrace, defaultMissingGrace, minimumMissingGrace, time.Duration(math.MaxInt64))
	if err != nil {
		return Config{}, err
	}
	cfg.MissingGrace = grace

	rawRatio := varsFor(env).Get(envUnhealthyRatio)
	if rawRatio == "" {
		cfg.UnhealthyRatio = defaultUnhealthyRatio
	} else {
		ratio, err := parseRatio(rawRatio, envUnhealthyRatio)
		if err != nil {
			return Config{}, err
		}
		cfg.UnhealthyRatio = ratio
	}
	if cfg.UnhealthyRatio < 0 {
		cfg.UnhealthyRatio = 0
	}
	if cfg.UnhealthyRatio > 1 {
		cfg.UnhealthyRatio = 1
	}

	minCount, err := env.Int(envUnhealthyMin, defaultUnhealthyMin, 1, math.MaxInt32)
	if err != nil {
		return Config{}, err
	}
	cfg.UnhealthyMin = int(minCount)
	return cfg, nil
}

func marshalPretty(value any) string {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(value); err != nil {
		return "{}"
	}
	return strings.TrimSuffix(buffer.String(), "\n")
}

type disabledPayload struct {
	Worker  string `json:"worker"`
	Message string `json:"message"`
	Enabled bool   `json:"enabled"`
}

func disabledText() string {
	return marshalPretty(disabledPayload{
		Worker:  logWorker,
		Message: "EventSub reconciliation worker disabled; EVENTSUB_RECONCILIATION_ENABLED=false",
		Enabled: false,
	})
}

type dryRunConfig struct {
	IntervalMs                      int64   `json:"intervalMs"`
	RequestDelayMs                  int64   `json:"requestDelayMs"`
	MissingGraceMs                  int64   `json:"missingGraceMs"`
	UnhealthyCircuitBreakerRatio    float64 `json:"unhealthyCircuitBreakerRatio"`
	UnhealthyCircuitBreakerMinCount int     `json:"unhealthyCircuitBreakerMinCount"`
	LockKey                         string  `json:"lockKey"`
	LockTtlSeconds                  int64   `json:"lockTtlSeconds"`
	RunOnStart                      bool    `json:"runOnStart"`
	RunOnce                         bool    `json:"runOnce"`
}

type dryRunPayload struct {
	Worker  string       `json:"worker"`
	Message string       `json:"message"`
	Config  dryRunConfig `json:"config"`
}

func dryRunText(cfg Config) string {
	return marshalPretty(dryRunPayload{
		Worker:  logWorker,
		Message: "Dry run mode - resolved configuration",
		Config: dryRunConfig{
			IntervalMs:                      cfg.Interval.Milliseconds(),
			RequestDelayMs:                  cfg.RequestDelay.Milliseconds(),
			MissingGraceMs:                  cfg.MissingGrace.Milliseconds(),
			UnhealthyCircuitBreakerRatio:    cfg.UnhealthyRatio,
			UnhealthyCircuitBreakerMinCount: cfg.UnhealthyMin,
			LockKey:                         cfg.LockKey,
			LockTtlSeconds:                  int64(cfg.LockTTL / time.Second),
			RunOnStart:                      cfg.RunOnStart,
			RunOnce:                         cfg.RunOnce,
		},
	})
}
