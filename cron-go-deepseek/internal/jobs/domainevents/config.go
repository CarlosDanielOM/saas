package domainevents

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"dimacron/internal/platform"
)

const (
	workerName          = "domain-events"
	workerLogName       = "domain_events"
	workerPrefix        = "domain_events"
	workerBatchMetric   = "batch_events"
	maxSettingMillis    = int64(2_147_483_647)
	millisecondDuration = time.Millisecond
)

// Config holds the exact domain-events environment settings.
type Config struct {
	PollInterval     time.Duration
	BatchSize        int64
	MaxAttempts      int64
	LeaseMs          time.Duration
	ExecutionTimeout time.Duration
	OperationTimeout time.Duration
	LeaseSafety      time.Duration
	ShutdownGrace    time.Duration
	RestartDelay     time.Duration
	WakeupsEnabled   bool
}

// LoadConfig reads and strictly validates DOMAIN_EVENTS_* settings.
func LoadConfig(env *platform.Env) (Config, error) {
	if env == nil {
		return Config{}, errors.New("domain events environment is required")
	}
	vars := env.Vars
	if vars == nil {
		vars = platform.OSVars{}
	}
	pollMs, err := strictInt(env, vars, "DOMAIN_EVENTS_POLL_INTERVAL_MS", 1000, 250, maxSettingMillis)
	if err != nil {
		return Config{}, err
	}
	batchSize, err := strictInt(env, vars, "DOMAIN_EVENTS_BATCH_SIZE", 100, 1, 500)
	if err != nil {
		return Config{}, err
	}
	maxAttempts, err := strictInt(env, vars, "DOMAIN_EVENTS_MAX_ATTEMPTS", 5, 1, maxSettingMillis)
	if err != nil {
		return Config{}, err
	}
	leaseMs, err := strictInt(env, vars, "DOMAIN_EVENTS_LEASE_MS", 60_000, 5000, maxSettingMillis)
	if err != nil {
		return Config{}, err
	}
	executionTimeoutMs, err := strictInt(env, vars, "DOMAIN_EVENTS_EXECUTION_TIMEOUT_MS", 120_000, 1000, maxSettingMillis)
	if err != nil {
		return Config{}, err
	}
	operationTimeoutMs, err := strictInt(env, vars, "DOMAIN_EVENTS_OPERATION_TIMEOUT_MS", 60_000, pollMs+1000, maxSettingMillis)
	if err != nil {
		return Config{}, err
	}
	shutdownGraceMs, err := strictInt(env, vars, "DOMAIN_EVENTS_SHUTDOWN_GRACE_MS", 5000, 100, maxSettingMillis)
	if err != nil {
		return Config{}, err
	}
	restartDelayMs, err := strictInt(env, vars, "DOMAIN_EVENTS_RESTART_DELAY_MS", 1000, 100, maxSettingMillis)
	if err != nil {
		return Config{}, err
	}
	leaseSafetyMs := leaseMs / 6
	if leaseSafetyMs < 500 {
		leaseSafetyMs = 500
	}
	enabled := true
	if value, ok := vars.Lookup("DOMAIN_EVENTS_WAKEUPS_ENABLED"); ok {
		enabled = strings.ToLower(value) != "false"
	}
	return Config{
		PollInterval:     time.Duration(pollMs) * millisecondDuration,
		BatchSize:        batchSize,
		MaxAttempts:      maxAttempts,
		LeaseMs:          time.Duration(leaseMs) * millisecondDuration,
		ExecutionTimeout: time.Duration(executionTimeoutMs) * millisecondDuration,
		OperationTimeout: time.Duration(operationTimeoutMs) * millisecondDuration,
		LeaseSafety:      time.Duration(leaseSafetyMs) * millisecondDuration,
		ShutdownGrace:    time.Duration(shutdownGraceMs) * millisecondDuration,
		RestartDelay:     time.Duration(restartDelayMs) * millisecondDuration,
		WakeupsEnabled:   enabled,
	}, nil
}

func strictInt(env *platform.Env, vars platform.Vars, key string, def, min, max int64) (int64, error) {
	if raw, ok := vars.Lookup(key); ok && strings.TrimSpace(raw) == "" {
		return 0, fmt.Errorf("Invalid %s", key)
	}
	value, err := env.Int(key, def, math.MinInt64, math.MaxInt64)
	if err != nil || value < min || value > max {
		return 0, fmt.Errorf("Invalid %s", key)
	}
	return value, nil
}

// WakeupsEnabled reports the baseline default-on toggle (exact "false", case
// insensitive, disables hints).
func WakeupsEnabled(vars platform.Vars) bool {
	if vars == nil {
		vars = platform.OSVars{}
	}
	value, ok := vars.Lookup("DOMAIN_EVENTS_WAKEUPS_ENABLED")
	if !ok {
		return true
	}
	return strings.ToLower(value) != "false"
}

// ParseConsumerArg validates any --consumer argument and resolves its
// registry definition. Present is true only when a valid consumer was named.
func ParseConsumerArg(args []string) (ConsumerDefinition, bool, error) {
	var consumerArgs []string
	for _, arg := range args {
		if strings.HasPrefix(arg, "--consumer") {
			consumerArgs = append(consumerArgs, arg)
		}
	}
	if len(consumerArgs) == 0 {
		return ConsumerDefinition{}, false, nil
	}
	if len(consumerArgs) != 1 || !strings.HasPrefix(consumerArgs[0], "--consumer=") {
		return ConsumerDefinition{}, false, errors.New("Invalid internal --consumer ID")
	}
	id := strings.TrimPrefix(consumerArgs[0], "--consumer=")
	definition, ok := FindConsumerDefinition(id)
	if !ok {
		return ConsumerDefinition{}, false, errors.New("Invalid internal --consumer ID")
	}
	return definition, true, nil
}

func hasArg(args []string, flag string) bool {
	for _, arg := range args {
		if arg == flag {
			return true
		}
	}
	return false
}

type dryRunConsumer struct {
	Consumer       string   `json:"consumer"`
	Topics         []string `json:"topics"`
	SchemaVersions []int    `json:"schemaVersions"`
}

type dryRunConfig struct {
	PollIntervalMs     int64            `json:"pollIntervalMs"`
	BatchSize          int64            `json:"batchSize"`
	MaxAttempts        int64            `json:"maxAttempts"`
	LeaseMs            int64            `json:"leaseMs"`
	ExecutionTimeoutMs int64            `json:"executionTimeoutMs"`
	OperationTimeoutMs int64            `json:"operationTimeoutMs"`
	LeaseSafetyMs      int64            `json:"leaseSafetyMs"`
	ShutdownGraceMs    int64            `json:"shutdownGraceMs"`
	RestartDelayMs     int64            `json:"restartDelayMs"`
	Isolation          string           `json:"isolation"`
	MaxChildren        int              `json:"maxChildren"`
	Wakeups            string           `json:"wakeups"`
	Consumer           any              `json:"consumer"`
	RunOnce            bool             `json:"runOnce"`
	Consumers          []dryRunConsumer `json:"consumers"`
}

type dryRunDocument struct {
	Worker  string       `json:"worker"`
	Message string       `json:"message"`
	Config  dryRunConfig `json:"config"`
}

func dryRunJSON(cfg Config, consumerID string, hasConsumer bool, runOnce bool) string {
	definitions := DomainEventConsumers()
	consumers := make([]dryRunConsumer, 0, len(definitions))
	for _, definition := range definitions {
		topics := make([]string, 0, len(definition.Topics))
		for _, topic := range definition.Topics {
			topics = append(topics, string(topic))
		}
		consumers = append(consumers, dryRunConsumer{
			Consumer:       definition.Consumer,
			Topics:         topics,
			SchemaVersions: append([]int(nil), definition.SchemaVersions...),
		})
	}
	var consumerValue any
	if hasConsumer {
		consumerValue = consumerID
	}
	wakeups := "redis-hints-with-mongo-polling-fallback"
	if !cfg.WakeupsEnabled {
		wakeups = "mongo-polling-only"
	}
	document := dryRunDocument{
		Worker:  workerLogName,
		Message: "Dry run mode - resolved configuration",
		Config: dryRunConfig{
			PollIntervalMs:     cfg.PollInterval.Milliseconds(),
			BatchSize:          cfg.BatchSize,
			MaxAttempts:        cfg.MaxAttempts,
			LeaseMs:            cfg.LeaseMs.Milliseconds(),
			ExecutionTimeoutMs: cfg.ExecutionTimeout.Milliseconds(),
			OperationTimeoutMs: cfg.OperationTimeout.Milliseconds(),
			LeaseSafetyMs:      cfg.LeaseSafety.Milliseconds(),
			ShutdownGraceMs:    cfg.ShutdownGrace.Milliseconds(),
			RestartDelayMs:     cfg.RestartDelay.Milliseconds(),
			Isolation:          "persistent-child-per-consumer",
			MaxChildren:        len(definitions),
			Wakeups:            wakeups,
			Consumer:           consumerValue,
			RunOnce:            runOnce,
			Consumers:          consumers,
		},
	}
	encoded, err := json.MarshalIndent(document, "", "  ")
	if err != nil {
		return ""
	}
	return string(encoded)
}
