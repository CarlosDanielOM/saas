package polar

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"

	"github.com/redis/go-redis/v9"

	"dimacron/internal/platform"
	"dimacron/internal/wire"
)

func aiUsageQueueKey(channelID string) string {
	return "twitch:" + channelID + ":ai:polarshevent"
}

func (c *Client) acquireIngestLock(ctx context.Context, cache redis.UniversalClient, lockKey string) (string, error) {
	lockValue := wire.UUIDv4()
	deadline := c.now().Add(ingestLockMaxWait)
	for {
		acquired, err := cache.SetNX(ctx, lockKey, lockValue, ingestLockTTL).Result()
		if err != nil {
			return "", err
		}
		if acquired {
			return lockValue, nil
		}
		if err := c.sleep(ctx, ingestLockRetry); err != nil {
			return "", err
		}
		if !c.now().Before(deadline) {
			break
		}
	}
	return "", nil
}

func (c *Client) releaseIngestLock(ctx context.Context, cache redis.UniversalClient, lockKey, lockValue string) {
	if cache == nil {
		return
	}
	current, err := cache.Get(ctx, lockKey).Result()
	if err != nil {
		// The lock expires on its own (PX TTL); nothing else to do.
		return
	}
	if current == lockValue {
		_ = cache.Del(ctx, lockKey).Err()
	}
}

func decodeJSON(raw string, target any) error {
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		if err == nil {
			return errors.New("unexpected trailing JSON value")
		}
		return err
	}
	return nil
}

func decodeQueuedEvent(raw string) (queuedEvent, bool) {
	var event queuedEvent
	if err := decodeJSON(raw, &event); err != nil {
		return queuedEvent{}, false
	}
	return event, true
}

// migrateLegacyQueueIfNeeded converts the old single JSON-array string into
// the Redis list representation on first access.
func (c *Client) migrateLegacyQueueIfNeeded(ctx context.Context, cache redis.UniversalClient, cacheKey string) error {
	keyType, err := cache.Type(ctx, cacheKey).Result()
	if err != nil {
		return err
	}
	if keyType != "string" {
		return nil
	}
	stored, err := cache.Get(ctx, cacheKey).Result()
	if err != nil && !errors.Is(err, redis.Nil) {
		return err
	}
	var legacy []queuedEvent
	if stored != "" {
		var decoded []queuedEvent
		if err := decodeJSON(stored, &decoded); err == nil {
			legacy = decoded
		}
	}
	if err := cache.Del(ctx, cacheKey).Err(); err != nil {
		return err
	}
	if len(legacy) > 0 {
		values := make([]any, 0, len(legacy))
		for _, event := range legacy {
			body, err := wire.MarshalJSON(event)
			if err != nil {
				return err
			}
			values = append(values, string(body))
		}
		if err := cache.RPush(ctx, cacheKey, values...).Err(); err != nil {
			return err
		}
	}
	return nil
}

func (c *Client) queueEvent(ctx context.Context, cache redis.UniversalClient, cacheKey string, event queuedEvent) error {
	if err := c.migrateLegacyQueueIfNeeded(ctx, cache, cacheKey); err != nil {
		return err
	}
	body, err := wire.MarshalJSON(event)
	if err != nil {
		return err
	}
	return cache.RPush(ctx, cacheKey, string(body)).Err()
}

// flushQueuedEvents sends everything queued at the start of the flush in one
// ingest. Incomplete ingests leave the queue intact for a later retry.
func (c *Client) flushQueuedEvents(ctx context.Context, cache redis.UniversalClient, cacheKey, channelID string) (platform.Delivery, error) {
	pendingRaw, err := cache.LRange(ctx, cacheKey, 0, -1).Result()
	if err != nil {
		return platform.Delivery{}, err
	}
	if len(pendingRaw) == 0 {
		return platform.Delivery{Recorded: true}, nil
	}
	events := make([]queuedEvent, 0, len(pendingRaw))
	for _, raw := range pendingRaw {
		if event, ok := decodeQueuedEvent(raw); ok {
			events = append(events, event)
		}
	}
	if len(events) == 0 {
		if err := cache.Del(ctx, cacheKey).Err(); err != nil {
			return platform.Delivery{}, err
		}
		return platform.Delivery{Recorded: true}, nil
	}
	result, err := c.ingestEvents(ctx, events)
	if err != nil {
		return platform.Delivery{}, err
	}
	if !result.complete(len(events)) {
		c.log(ctx, platform.LogLevelError, "PolarSH", "ingestPolarSHEvent", map[string]any{
			"function": "ingestPolarSHEvent",
			"error":    "PolarSH ingest incomplete",
			"expected": len(events),
			"ingestResult": map[string]any{
				"inserted":   result.Inserted,
				"duplicates": result.Duplicates,
			},
		}, channelID)
		return platform.Delivery{Message: "PolarSH ingest incomplete"}, nil
	}
	// Remove exactly the events sent; events queued during the ingest survive.
	if err := cache.LTrim(ctx, cacheKey, int64(len(pendingRaw)), -1).Err(); err != nil {
		return platform.Delivery{}, err
	}
	return platform.Delivery{Recorded: true}, nil
}

// FlushAIUsage sends a channel's durably queued events now under the channel
// ingest lock. Recorded=true means everything queued when it started is in
// Polar.
func (c *Client) FlushAIUsage(ctx context.Context, channelID string) (platform.Delivery, error) {
	cache, err := c.cacheClient(ctx, "PolarSH")
	if err != nil {
		return platform.Delivery{Message: safeErrorText(err)}, nil
	}
	lockKey := ingestLockPrefix + channelID
	lockValue, err := c.acquireIngestLock(ctx, cache, lockKey)
	if err != nil {
		return platform.Delivery{Message: safeErrorText(err)}, nil
	}
	if lockValue == "" {
		return platform.Delivery{Message: "Polar flush already in progress"}, nil
	}
	defer func() {
		c.releaseIngestLock(ctx, cache, lockKey, lockValue)
	}()
	cacheKey := aiUsageQueueKey(channelID)
	if err := c.migrateLegacyQueueIfNeeded(ctx, cache, cacheKey); err != nil {
		return platform.Delivery{Message: safeErrorText(err)}, nil
	}
	delivery, err := c.flushQueuedEvents(ctx, cache, cacheKey, channelID)
	if err != nil {
		return platform.Delivery{Message: safeErrorText(err)}, nil
	}
	return delivery, nil
}
