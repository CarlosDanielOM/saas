package usage

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"math"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"

	"dimacron/internal/core"
	"dimacron/internal/doc"
)

// Cache is the subset of *redis.Client the ledger uses.
type Cache interface {
	Eval(ctx context.Context, script string, keys []string, args ...any) *redis.Cmd
	Do(ctx context.Context, args ...any) *redis.Cmd
	Get(ctx context.Context, key string) *redis.StringCmd
	Incr(ctx context.Context, key string) *redis.IntCmd
	LLen(ctx context.Context, key string) *redis.IntCmd
	LIndex(ctx context.Context, key string, index int64) *redis.StringCmd
	HGetAll(ctx context.Context, key string) *redis.MapStringStringCmd
	HSet(ctx context.Context, key string, values ...any) *redis.IntCmd
}

var _ Cache = (*redis.Client)(nil)

// Queue is one durable usage queue (ai_usage_queue_health.ts).
type Queue struct{ Name, Queue, Processing, Dead string }

// HealthKey is the per-queue health hash.
func (q Queue) HealthKey() string { return "ai-usage:queue-health:" + q.Name }

// RetryKey counts failed attempts of one exact raw entry.
func (q Queue) RetryKey(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return q.Queue + ":attempts:" + hex.EncodeToString(sum[:])
}

var (
	ReceiptsQueue  = Queue{"receipts", ReceiptQueueKey, ReceiptProcessingKey, "cron:ai-usage-receipts:queue:dead"}
	BackfillsQueue = Queue{"backfills", BackfillQueueKey, BackfillProcessingKey, BackfillDeadKey}
	// Queues is USAGE_QUEUES, in monitoring order.
	Queues = []Queue{ReceiptsQueue, BackfillsQueue}
)

// Lua scripts, byte for byte as in the TypeScript source.
const (
	ScriptClaim = `
local item = redis.call('LPOP', KEYS[1])
if item then
 redis.call('RPUSH', KEYS[2], item)
 redis.call('HSET', KEYS[3], 'processingSince', ARGV[1])
end
return item`
	ScriptComplete = `redis.call('LREM', KEYS[1], 1, ARGV[1]); redis.call('DEL', KEYS[2]); return 1`
	ScriptFail     = `
local attempts = redis.call('INCR', KEYS[4])
redis.call('EXPIRE', KEYS[4], 604800)
redis.call('HINCRBY', KEYS[5], 'failures', 1)
if redis.call('LREM', KEYS[1], 1, ARGV[1]) == 0 then return 0 end
if attempts >= tonumber(ARGV[2]) then
 redis.call('RPUSH', KEYS[3], ARGV[1]); redis.call('DEL', KEYS[4]); return 2
end
redis.call('RPUSH', KEYS[2], ARGV[1]); return 1`
	ScriptReleaseLock = `
if redis.call('GET', KEYS[1]) == ARGV[1] then return redis.call('DEL', KEYS[1]) end
return 0
`
	scriptLockRelease = "if redis.call('GET', KEYS[1]) == ARGV[1] then return redis.call('DEL', KEYS[1]) end return 0"
	scriptLockExtend  = "if redis.call('GET', KEYS[1]) == ARGV[1] then return redis.call('EXPIRE', KEYS[1], 120) end return 0"
)

// Fail outcomes of FailJob.
const (
	FailNotClaimed = 0 // the entry was no longer in processing
	FailRequeued   = 1
	FailDead       = 2
)

// ClaimJob moves the head of the queue to processing; ok is false when the
// queue is empty.
func ClaimJob(ctx context.Context, cache Cache, q Queue, now time.Time) (string, bool, error) {
	value, err := cache.Eval(ctx, ScriptClaim, []string{q.Queue, q.Processing, q.HealthKey()}, strconv.FormatInt(now.UnixMilli(), 10)).Result()
	if errors.Is(err, redis.Nil) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	raw, ok := value.(string)
	return raw, ok, nil
}

// CompleteJob acknowledges a claimed entry and clears its attempt counter.
func CompleteJob(ctx context.Context, cache Cache, q Queue, raw string) error {
	return cache.Eval(ctx, ScriptComplete, []string{q.Processing, q.RetryKey(raw)}, raw).Err()
}

// FailJob requeues a claimed entry, or dead-letters it once attempts reach
// maxAttempts (invalid entries go to dead letters at once).
func FailJob(ctx context.Context, cache Cache, q Queue, raw string, invalid bool, maxAttempts float64) (int, error) {
	limit := maxAttempts
	if invalid {
		limit = 1
	}
	value, err := cache.Eval(ctx, ScriptFail, []string{q.Processing, q.Queue, q.Dead, q.RetryKey(raw), q.HealthKey()}, raw, doc.FormatNumber(limit)).Int64()
	if err != nil {
		return 0, err
	}
	return int(value), nil
}

// QueueStatus is the health snapshot of one queue.
type QueueStatus struct {
	Queue                                  string
	Pending, Processing, Dead              int64
	OldestAgeSeconds, ProcessingAgeSeconds float64
	Failures                               float64
	Reasons                                []string
	CheckedAt                              time.Time
}

func (s QueueStatus) object() Object {
	return Object{
		{"queue", s.Queue}, {"pending", s.Pending}, {"processing", s.Processing}, {"dead", s.Dead},
		{"oldestAgeSeconds", s.OldestAgeSeconds}, {"processingAgeSeconds", s.ProcessingAgeSeconds},
		{"failures", s.Failures}, {"reasons", s.Reasons}, {"checkedAt", ISO(s.CheckedAt)},
	}
}

// EnvNumber is Number(process.env[key] || fallback).
func EnvNumber(vars core.Vars, key string, fallback float64) float64 {
	if vars != nil {
		if v := vars.Get(key); v != "" {
			return doc.StringToNumber(v)
		}
	}
	return fallback
}

// MonitorQueues is monitorAiUsageQueues: it stores a 300 s snapshot per
// queue and warns at most every 300 s while a queue needs attention.
func MonitorQueues(ctx context.Context, cache Cache, vars core.Vars, log core.Logger, now time.Time) ([]QueueStatus, error) {
	nowMS := float64(now.UnixMilli())
	statuses := make([]QueueStatus, 0, len(Queues))
	for _, q := range Queues {
		key := q.HealthKey()
		pending, err := cache.LLen(ctx, q.Queue).Result()
		if err != nil {
			return nil, err
		}
		processing, err := cache.LLen(ctx, q.Processing).Result()
		if err != nil {
			return nil, err
		}
		dead, err := cache.LLen(ctx, q.Dead).Result()
		if err != nil {
			return nil, err
		}
		oldest, err := cache.LIndex(ctx, q.Queue, 0).Result()
		if err != nil && !errors.Is(err, redis.Nil) {
			return nil, err
		}
		previous, err := cache.HGetAll(ctx, key).Result()
		if err != nil {
			return nil, err
		}
		queuedAt := 0.0
		if oldest == "" {
			oldest = "{}"
		}
		if parsed, ok := parseObject(oldest); ok {
			value, present := parsed["enqueuedAt"]
			if !jsTruthy(value, present) {
				value, present = parsed["requestedAt"]
				if !jsTruthy(value, present) {
					value, present = "", true
				}
			}
			if at, valid := dateFromValue(value, present); valid && at.UnixMilli() != 0 {
				queuedAt = float64(at.UnixMilli())
			}
		}
		orNow := func(field string) float64 {
			v, ok := previous[field]
			n := jsToNumber(v, ok)
			if n == 0 || math.IsNaN(n) {
				return nowMS
			}
			return n
		}
		pendingSince := 0.0
		if pending > 0 {
			pendingSince = orNow("pendingSince")
		}
		oldestAge := 0.0
		if pending > 0 {
			base := queuedAt
			if base == 0 {
				base = pendingSince
			}
			oldestAge = math.Max(0, (nowMS-base)/1000)
		}
		processingAge := 0.0
		if processing > 0 {
			processingAge = math.Max(0, (nowMS-orNow("processingSince"))/1000)
		}
		failures := 0.0
		if v := previous["failures"]; v != "" {
			failures = doc.StringToNumber(v)
		}
		observed := 0.0
		if v := previous["observedFailures"]; v != "" {
			observed = doc.StringToNumber(v)
		}
		reasons := []string{}
		if oldestAge > EnvNumber(vars, "AI_USAGE_QUEUE_MAX_AGE_SECONDS", 900) {
			reasons = append(reasons, "queue_age")
		}
		if processingAge > EnvNumber(vars, "AI_USAGE_PROCESSING_MAX_AGE_SECONDS", 900) {
			reasons = append(reasons, "processing_stalled")
		}
		if dead > 0 {
			reasons = append(reasons, "dead_letters")
		}
		if failures-observed >= EnvNumber(vars, "AI_USAGE_QUEUE_FAILURE_THRESHOLD", 3) {
			reasons = append(reasons, "repeated_failures")
		}
		status := QueueStatus{q.Name, pending, processing, dead, oldestAge, processingAge, failures, reasons, doc.JSTime(now)}
		if err := cache.Do(ctx, "SET", key+":snapshot", StringifyJSON(status.object()), "EX", "300").Err(); err != nil {
			return nil, err
		}
		if err := cache.HSet(ctx, key, "pendingSince", doc.FormatNumber(pendingSince), "observedFailures", doc.FormatNumber(failures)).Err(); err != nil {
			return nil, err
		}
		if len(reasons) > 0 {
			ok, err := setNX(ctx, cache, key+":alert", "1", "300")
			if err != nil {
				return nil, err
			}
			if ok && log != nil {
				fields := core.Fields{"worker": "ai_usage_receipts"}
				for _, f := range status.object() {
					fields[f.Key] = f.Value
				}
				log.Warn("AI usage queue requires attention", fields)
			}
		}
		statuses = append(statuses, status)
	}
	return statuses, nil
}

// setNX is SET key value NX EX seconds; seconds keeps JavaScript's String().
func setNX(ctx context.Context, cache Cache, key, value, seconds string) (bool, error) {
	err := cache.Do(ctx, "SET", key, value, "NX", "EX", seconds).Err()
	if errors.Is(err, redis.Nil) {
		return false, nil
	}
	return err == nil, err
}

// SetNX is the shared SET NX EX helper for worker leases.
func SetNX(ctx context.Context, cache Cache, key, value string, seconds float64) (bool, error) {
	return setNX(ctx, cache, key, value, doc.FormatNumber(seconds))
}

// RenewLease extends a backfill consumer or ledger lease for 120 seconds
// only while the key still belongs to this process.
func RenewLease(ctx context.Context, cache Cache, key, owner string) (bool, error) {
	n, err := cache.Eval(ctx, scriptLockExtend, []string{key}, owner).Int64()
	return n == 1, err
}

// ReleaseLock deletes key only while it still holds owner.
func ReleaseLock(ctx context.Context, cache Cache, key, owner string) (bool, error) {
	n, err := cache.Eval(ctx, ScriptReleaseLock, []string{key}, owner).Int64()
	return n == 1, err
}

// JSString is String(number), for worker configuration echoes.
func JSString(v float64) string { return doc.FormatNumber(v) }
