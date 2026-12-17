package aiusagereceipts

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"
	"time"

	"dimacron/internal/platform"
)

const (
	workerName      = "ai-usage-receipts"
	prefix          = "ai_usage_receipts"
	batchMetric     = "batch_receipts"
	mongoCaller     = "AiUsageReceiptsWorker"
	queueName       = "receipts"
	defaultInterval = 1_000.0
	defaultBatch    = 200.0
	defaultLockKey  = "worker:ai-usage-receipts:lock"
	defaultLockTTL  = 300.0
	unitLimit       = 20 * time.Second
	maintenanceAge  = 10 * time.Second
	planCacheTTL    = 60 * time.Second
	disabledMessage = `{"worker":"ai_usage_receipts","message":"AI usage receipts worker disabled","enabled":false}`
)

// Config holds the worker's resolved settings.
type Config struct {
	Interval       time.Duration
	IntervalMS     float64
	BatchSize      int
	LockKey        string
	LockTTLSeconds int64
	LockTTL        time.Duration
	UnitLimit      time.Duration
	MaintenanceAge time.Duration
}

// finiteConfigNumber mirrors the TS finite(value, fallback) helper:
// Number(env || fallback), falling back when the result is not finite.
func finiteConfigNumber(vars platform.Vars, key string, fallback float64) float64 {
	raw := ""
	if vars != nil {
		raw = vars.Get(key)
	}
	if raw == "" {
		return fallback
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0
	}
	parsed, err := strconv.ParseFloat(trimmed, 64)
	if err != nil || math.IsNaN(parsed) || math.IsInf(parsed, 0) {
		return fallback
	}
	return parsed
}

// LoadConfig resolves AI_USAGE_RECEIPTS_* with the exact TS defaults/clamps.
func LoadConfig(vars platform.Vars) Config {
	intervalMS := math.Max(250, finiteConfigNumber(vars, "AI_USAGE_RECEIPTS_INTERVAL_MS", defaultInterval))
	batchValue := finiteConfigNumber(vars, "AI_USAGE_RECEIPTS_BATCH_SIZE", defaultBatch)
	batchSize := int(math.Max(1, math.Min(1_000, math.Ceil(batchValue))))
	lockKey := ""
	if vars != nil {
		lockKey = vars.Get("AI_USAGE_RECEIPTS_LOCK_KEY")
	}
	if lockKey == "" {
		lockKey = defaultLockKey
	}
	lockTTLSecondsFloat := math.Max(30, math.Floor(finiteConfigNumber(vars, "AI_USAGE_RECEIPTS_LOCK_TTL_SECONDS", defaultLockTTL)))
	lockTTLSeconds := int64(lockTTLSecondsFloat)
	if lockTTLSecondsFloat > float64(math.MaxInt64/int64(time.Second)) {
		lockTTLSeconds = math.MaxInt64 / int64(time.Second)
	}
	interval := time.Duration(intervalMS * float64(time.Millisecond))
	if interval <= 0 {
		interval = 250 * time.Millisecond
	}
	return Config{
		Interval:       interval,
		IntervalMS:     intervalMS,
		BatchSize:      batchSize,
		LockKey:        lockKey,
		LockTTLSeconds: lockTTLSeconds,
		LockTTL:        time.Duration(lockTTLSeconds) * time.Second,
		UnitLimit:      unitLimit,
		MaintenanceAge: maintenanceAge,
	}
}

type dryRunConfig struct {
	IntervalMS     float64 `json:"intervalMs"`
	BatchSize      int     `json:"batchSize"`
	LockKey        string  `json:"lockKey"`
	LockTTLSeconds int64   `json:"lockTtlSeconds"`
}

type dryRunPayload struct {
	Worker  string       `json:"worker"`
	Message string       `json:"message"`
	Config  dryRunConfig `json:"config"`
}

// DryRunJSON mirrors the worker's --dry-run description.
func (c Config) DryRunJSON() string {
	payload, err := json.Marshal(dryRunPayload{
		Worker: "ai_usage_receipts", Message: "Dry run mode - resolved configuration",
		Config: dryRunConfig{
			IntervalMS: c.IntervalMS, BatchSize: c.BatchSize,
			LockKey: c.LockKey, LockTTLSeconds: c.LockTTLSeconds,
		},
	})
	if err != nil {
		return `{}`
	}
	return string(payload)
}
