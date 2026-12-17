package usage

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"time"

	"dimacron/internal/wire"
)

const claimUsageJobLua = `
local item = redis.call('LPOP', KEYS[1])
if item then
 redis.call('RPUSH', KEYS[2], item)
 redis.call('HSET', KEYS[3], 'processingSince', ARGV[1])
end
return item`

const completeUsageJobLua = `redis.call('LREM', KEYS[1], 1, ARGV[1]); redis.call('DEL', KEYS[2]); return 1`

const failUsageJobLua = `
local attempts = redis.call('INCR', KEYS[4])
redis.call('EXPIRE', KEYS[4], 604800)
redis.call('HINCRBY', KEYS[5], 'failures', 1)
if redis.call('LREM', KEYS[1], 1, ARGV[1]) == 0 then return 0 end
if attempts >= tonumber(ARGV[2]) then
 redis.call('RPUSH', KEYS[3], ARGV[1]); redis.call('DEL', KEYS[4]); return 2
end
redis.call('RPUSH', KEYS[2], ARGV[1]); return 1`

// UsageRetryKey mirrors the attempts key in ai_usage_queue_health.ts.
func UsageRetryKey(queue UsageQueue, raw string) string {
	return queue.Queue + ":attempts:" + wire.SHA256Hex([]byte(raw))
}

func evalString(value any) string {
	switch v := value.(type) {
	case nil:
		return ""
	case string:
		return v
	case []byte:
		return string(v)
	default:
		return fmt.Sprint(v)
	}
}

// ClaimUsageJob moves one item from queue to processing and records
// processingSince. Empty string means the queue is empty.
func ClaimUsageJob(ctx context.Context, cache Cache, queue UsageQueue, now ...time.Time) (string, error) {
	timestamp := time.Now()
	if len(now) > 0 {
		timestamp = now[0]
	}
	value, err := cache.Eval(ctx, claimUsageJobLua, []string{
		queue.Queue, queue.Processing, QueueHealthHashPrefix + queue.Name,
	}, strconv.FormatInt(timestamp.UnixMilli(), 10))
	if err != nil {
		return "", err
	}
	return evalString(value), nil
}

// CompleteUsageJob removes an acknowledged raw payload from processing and
// clears its attempts counter.
func CompleteUsageJob(ctx context.Context, cache Cache, queue UsageQueue, raw string) error {
	_, err := cache.Eval(ctx, completeUsageJobLua, []string{
		queue.Processing, UsageRetryKey(queue, raw),
	}, raw)
	return err
}

// FailUsageJob requeues or dead-letters a failed item exactly as the TS Lua
// script does. invalid=true uses a one-attempt threshold.
func FailUsageJob(ctx context.Context, cache Cache, queue UsageQueue, raw string, invalid bool, maxAttempts ...int) (int64, error) {
	threshold := 3
	if len(maxAttempts) > 0 {
		threshold = maxAttempts[0]
	}
	if invalid {
		threshold = 1
	}
	value, err := cache.Eval(ctx, failUsageJobLua, []string{
		queue.Processing, queue.Queue, queue.Dead, UsageRetryKey(queue, raw),
		QueueHealthHashPrefix + queue.Name,
	}, raw, strconv.Itoa(threshold))
	if err != nil {
		return 0, err
	}
	switch v := value.(type) {
	case int64:
		return v, nil
	case int:
		return int64(v), nil
	case float64:
		return int64(v), nil
	case string:
		parsed, _ := strconv.ParseInt(wire.TrimSpace(v), 10, 64)
		return parsed, nil
	case []byte:
		parsed, _ := strconv.ParseInt(wire.TrimSpace(string(v)), 10, 64)
		return parsed, nil
	default:
		return 0, nil
	}
}

// MonitorConfig configures monitorAiUsageQueues. Nil thresholds use the TS
// defaults (900s, 900s, 3).
type MonitorConfig struct {
	Now                     time.Time
	MaxAgeSeconds           *float64
	ProcessingMaxAgeSeconds *float64
	FailureThreshold        *float64
	Warn                    func(ctx context.Context, status QueueStatus) error
}

func numericFromString(value string) (float64, bool) {
	if wire.TrimSpace(value) == "" {
		return 0, false
	}
	parsed, err := strconv.ParseFloat(wire.TrimSpace(value), 64)
	if err != nil || math.IsNaN(parsed) {
		return 0, false
	}
	return parsed, true
}

// MonitorAiUsageQueues mirrors monitorAiUsageQueues. It updates health hashes,
// writes 5-minute snapshots and sets one alert marker per 5-minute window.
func MonitorAiUsageQueues(ctx context.Context, cache Cache, cfg MonitorConfig) ([]QueueStatus, error) {
	now := cfg.Now
	if now.IsZero() {
		now = time.Now()
	}
	nowMs := now.UnixMilli()
	maxAge := float64(DefaultQueueMaxAgeSeconds)
	if cfg.MaxAgeSeconds != nil {
		maxAge = *cfg.MaxAgeSeconds
	}
	processingMaxAge := float64(DefaultProcessingMaxAgeSecs)
	if cfg.ProcessingMaxAgeSeconds != nil {
		processingMaxAge = *cfg.ProcessingMaxAgeSeconds
	}
	failureThreshold := float64(DefaultFailureThreshold)
	if cfg.FailureThreshold != nil {
		failureThreshold = *cfg.FailureThreshold
	}
	statuses := make([]QueueStatus, 0, len(UsageQueues))
	for _, queue := range UsageQueues {
		healthKey := QueueHealthHashPrefix + queue.Name
		pending, err := cache.LLen(ctx, queue.Queue)
		if err != nil {
			return nil, err
		}
		processing, err := cache.LLen(ctx, queue.Processing)
		if err != nil {
			return nil, err
		}
		dead, err := cache.LLen(ctx, queue.Dead)
		if err != nil {
			return nil, err
		}
		oldest, _, err := cache.LIndex(ctx, queue.Queue, 0)
		if err != nil {
			return nil, err
		}
		previous, err := cache.HGetAll(ctx, healthKey)
		if err != nil {
			return nil, err
		}
		queuedAt := int64(0)
		if oldest != "" {
			var oldestDoc map[string]any
			if err := json.Unmarshal([]byte(oldest), &oldestDoc); err == nil {
				value := oldestDoc["enqueuedAt"]
				if value == nil {
					value = oldestDoc["requestedAt"]
				}
				if parsed, ok := parseDateValue(value); ok {
					queuedAt = parsed.UnixMilli()
				}
			}
		}
		pendingSince := int64(0)
		if pending > 0 {
			if raw, ok := previous["pendingSince"]; ok {
				if parsed, ok := numericFromString(raw); ok && parsed != 0 {
					pendingSince = int64(parsed)
				} else {
					pendingSince = nowMs
				}
			} else {
				pendingSince = nowMs
			}
		}
		oldestAgeSeconds := 0.0
		if pending > 0 {
			base := queuedAt
			if base == 0 {
				base = pendingSince
			}
			age := float64(nowMs-base) / 1000
			if age < 0 {
				age = 0
			}
			oldestAgeSeconds = age
		}
		processingSince := int64(nowMs)
		if raw, ok := previous["processingSince"]; ok {
			if parsed, ok := numericFromString(raw); ok && parsed != 0 {
				processingSince = int64(parsed)
			}
		}
		processingAgeSeconds := 0.0
		if processing > 0 {
			age := float64(nowMs-processingSince) / 1000
			if age < 0 {
				age = 0
			}
			processingAgeSeconds = age
		}
		failures := 0.0
		if raw := previous["failures"]; raw != "" {
			if parsed, err := strconv.ParseFloat(wire.TrimSpace(raw), 64); err == nil && !math.IsNaN(parsed) {
				failures = parsed
			}
		}
		reasons := make([]string, 0)
		if oldestAgeSeconds > maxAge {
			reasons = append(reasons, "queue_age")
		}
		if processingAgeSeconds > processingMaxAge {
			reasons = append(reasons, "processing_stalled")
		}
		if dead > 0 {
			reasons = append(reasons, "dead_letters")
		}
		observedFailures := 0.0
		if raw := previous["observedFailures"]; raw != "" {
			if parsed, err := strconv.ParseFloat(wire.TrimSpace(raw), 64); err == nil && !math.IsNaN(parsed) {
				observedFailures = parsed
			}
		}
		if failures-observedFailures >= failureThreshold {
			reasons = append(reasons, "repeated_failures")
		}
		status := QueueStatus{
			Queue: queue.Name, Pending: pending, Processing: processing, Dead: dead,
			OldestAgeSeconds: oldestAgeSeconds, ProcessingAgeSeconds: processingAgeSeconds,
			Failures: failures, Reasons: reasons, CheckedAt: isoMillis(now),
		}
		payload, err := marshalJSON(status)
		if err != nil {
			return nil, err
		}
		if err := cache.SetEX(ctx, healthKey+QueueHealthSnapshotSuffix, string(payload), QueueHealthSnapshotTTL*time.Second); err != nil {
			return nil, err
		}
		if err := cache.HSet(ctx, healthKey, map[string]any{
			"pendingSince":     strconv.FormatInt(pendingSince, 10),
			"observedFailures": wire.FormatNumber(failures),
		}); err != nil {
			return nil, err
		}
		if len(reasons) > 0 {
			acquired, err := cache.SetNX(ctx, healthKey+QueueHealthAlertSuffix, "1", QueueHealthSnapshotTTL*time.Second)
			if err != nil {
				return nil, err
			}
			if acquired && cfg.Warn != nil {
				if err := cfg.Warn(ctx, status); err != nil {
					return nil, err
				}
			}
		}
		statuses = append(statuses, status)
	}
	return statuses, nil
}
