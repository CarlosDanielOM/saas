package usage

import (
	"context"
	"errors"
	"strconv"
	"sync/atomic"
	"time"

	"dimacron/internal/wire"
)

const (
	AiUsageLockTTL        = 120 * time.Second
	aiUsageLockHeartbeat  = 30 * time.Second
	aiUsageLockRetry      = 50 * time.Millisecond
	aiUsageLockMaxWait    = 10 * time.Second
	aiUsageLockExtendLua  = "if redis.call('GET', KEYS[1]) == ARGV[1] then return redis.call('EXPIRE', KEYS[1], 120) end return 0"
	aiUsageLockReleaseLua = "if redis.call('GET', KEYS[1]) == ARGV[1] then return redis.call('DEL', KEYS[1]) end return 0"
)

// AiUsageLockKey mirrors the write lock key in ai_usage_lock.ts.
func AiUsageLockKey(channelID, customerID string) string {
	payload, _ := marshalJSON([]string{channelID, customerID})
	return "locks:ai-usage-write:" + wire.SHA256Hex(payload)
}

func evalIsOne(value any) bool {
	switch v := value.(type) {
	case int64:
		return v == 1
	case int:
		return v == 1
	case float64:
		return v == 1
	case string:
		parsed, err := strconv.ParseInt(v, 10, 64)
		return err == nil && parsed == 1
	case []byte:
		parsed, err := strconv.ParseInt(string(v), 10, 64)
		return err == nil && parsed == 1
	default:
		return false
	}
}

// WithAiUsageLock mirrors withAiUsageLock: per channel/customer Redis lease
// with a 10-second acquisition bound, 30-second heartbeat and token release.
func WithAiUsageLock(ctx context.Context, cache Cache, channelID, customerID string, run func(context.Context) error) error {
	if cache == nil {
		return errors.New("AI usage ledger cache is unavailable")
	}
	key := AiUsageLockKey(channelID, customerID)
	owner := newUUID()
	deadline := time.Now().Add(aiUsageLockMaxWait)
	for {
		acquired, err := cache.SetNX(ctx, key, owner, AiUsageLockTTL)
		if err != nil {
			return err
		}
		if acquired {
			break
		}
		if !time.Now().Before(deadline) {
			return errors.New("AI usage ledger busy; retry later")
		}
		timer := time.NewTimer(aiUsageLockRetry)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
	var lost atomic.Bool
	heartbeatCtx, stopHeartbeat := context.WithCancel(context.Background())
	heartbeatDone := make(chan struct{})
	go func() {
		defer close(heartbeatDone)
		ticker := time.NewTicker(aiUsageLockHeartbeat)
		defer ticker.Stop()
		for {
			select {
			case <-heartbeatCtx.Done():
				return
			case <-ticker.C:
				value, err := cache.Eval(heartbeatCtx, aiUsageLockExtendLua, []string{key}, owner)
				if err != nil || !evalIsOne(value) {
					lost.Store(true)
				}
			}
		}
	}()
	resultErr := run(ctx)
	if resultErr == nil && lost.Load() {
		resultErr = errors.New("AI usage ledger lease lost; retry required")
	}
	stopHeartbeat()
	<-heartbeatDone
	released, releaseErr := cache.Eval(ctx, aiUsageLockReleaseLua, []string{key}, owner)
	_ = released
	if releaseErr != nil {
		return releaseErr
	}
	return resultErr
}
