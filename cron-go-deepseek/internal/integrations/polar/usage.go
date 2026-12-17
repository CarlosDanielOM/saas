package polar

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"math"
	"strconv"
	"strings"

	"github.com/redis/go-redis/v9"

	"dimacron/internal/doc"
	"dimacron/internal/platform"
	"dimacron/internal/wire"
)

const (
	aiUsageModeImmediate = "immediate"
	aiUsageModeCache     = "cache"
	aiUsageModeBatch     = "batch"
)

const applyAICreditUsageScript = `
if ARGV[5] == '1' then
    local marked = redis.call('SET', KEYS[4], '1', 'NX', 'EX', ARGV[4])
    if not marked then return 2 end
end
local raw = redis.call('GET', KEYS[1])
if not raw then return 0 end
local ok, data = pcall(cjson.decode, raw)
if not ok or tonumber(data.version) ~= tonumber(ARGV[3]) or data.available == false then return 0 end
local consumed = math.max(0, math.ceil(tonumber(ARGV[1]) or 0))
if consumed == 0 then return 0 end
data.used = math.max(0, (tonumber(data.used) or 0) + consumed)
data.balance = (tonumber(data.balance) or 0) - consumed
data.updatedAt = ARGV[2]
data.status = data.balance <= 0 and 'exhausted' or 'available'
redis.call('SET', KEYS[1], cjson.encode(data), 'EX', ARGV[4])
if data.balance <= 0 then
    redis.call('SET', KEYS[2], 'true')
    redis.call('SET', KEYS[3], 'true')
end
return data.balance <= 0 and 1 or 3
`

// AIGrant requests a fixed credit adjustment (for example the monthly Free
// reset) under the caller's stable external ID.
type AIGrant struct {
	CustomerID string
	ChannelID  string
	Credits    int64
	Reason     string
	ExternalID string
	AdminLogin string
	Source     string
}

// SendAIUsage mirrors ingestPolarSHEvent. Immediate mode ingests directly and
// only projects the local debit/receipt after Polar accepted the event; cache
// and batch modes durably queue and project first, cache stopping there and
// batch flushing under the channel ingest lock. Mode empty defaults to batch.
func (c *Client) SendAIUsage(ctx context.Context, usage platform.AIUsage) (platform.Delivery, error) {
	mode := usage.Mode
	if mode == "" {
		mode = aiUsageModeBatch
	}
	if usage.CustomerID == "" {
		return platform.Delivery{Message: "customerId is required"}, nil
	}
	if (mode == aiUsageModeBatch || mode == aiUsageModeCache) && usage.ChannelID == "" {
		return platform.Delivery{Message: "channelID is required for batch/cache modes"}, nil
	}
	event, eventContext := c.buildAIUsageEvent(usage)
	cache, err := c.cacheClient(ctx, "PolarSH")
	if err != nil {
		c.logError(ctx, "PolarSH", "ingestPolarSHEvent", err, usage.ChannelID, nil)
		return platform.Delivery{Message: safeErrorText(err)}, nil
	}

	if mode == aiUsageModeImmediate {
		result, err := c.ingestEvents(ctx, []queuedEvent{event})
		if err != nil {
			c.logError(ctx, "PolarSH", "ingestPolarSHEvent", err, usage.ChannelID, nil)
			return platform.Delivery{Message: safeErrorText(err)}, nil
		}
		if !result.complete(1) {
			return platform.Delivery{Message: "PolarSH ingest incomplete"}, nil
		}
		c.projectAcceptedUsage(ctx, cache, event, eventContext, usage.ChannelID)
		return platform.Delivery{Recorded: true}, nil
	}

	cacheKey := aiUsageQueueKey(usage.ChannelID)
	lockKey := ingestLockPrefix + usage.ChannelID
	queued := false

	lockValue, err := c.acquireIngestLock(ctx, cache, lockKey)
	if err != nil {
		c.logError(ctx, "PolarSH", "ingestPolarSHEvent", err, usage.ChannelID, nil)
		return platform.Delivery{Message: safeErrorText(err)}, nil
	}
	if lockValue == "" {
		if err := c.queueEvent(ctx, cache, cacheKey, event); err != nil {
			c.logError(ctx, "PolarSH", "ingestPolarSHEvent", errors.New("Failed to queue AI event"), usage.ChannelID, map[string]any{"err": safeErrorText(err)})
			return platform.Delivery{Message: "Failed to queue AI event"}, nil
		}
		queued = true
		c.projectAcceptedUsage(ctx, cache, event, eventContext, usage.ChannelID)
		return platform.Delivery{Recorded: true, Message: "queued (flush in progress)"}, nil
	}

	defer func() {
		c.releaseIngestLock(ctx, cache, lockKey, lockValue)
	}()

	if err := c.queueEvent(ctx, cache, cacheKey, event); err != nil {
		c.logError(ctx, "PolarSH", "ingestPolarSHEvent", err, usage.ChannelID, nil)
		return platform.Delivery{Message: safeErrorText(err)}, nil
	}
	queued = true
	c.projectAcceptedUsage(ctx, cache, event, eventContext, usage.ChannelID)

	if mode == aiUsageModeCache {
		return platform.Delivery{Queued: true}, nil
	}

	flushed, err := c.flushQueuedEvents(ctx, cache, cacheKey, usage.ChannelID)
	if err != nil {
		c.logError(ctx, "PolarSH", "ingestPolarSHEvent", err, usage.ChannelID, nil)
		return platform.Delivery{Recorded: false, Queued: queued, Message: safeErrorText(err)}, nil
	}
	if !flushed.Recorded {
		flushed.Queued = queued
	}
	return flushed, nil
}

// GrantAIUsage sends the fixed credit adjustment event directly to Polar and
// queues its receipt. It mirrors grantPolarAiCredits.
func (c *Client) GrantAIUsage(ctx context.Context, grant AIGrant) (platform.Delivery, error) {
	if grant.CustomerID == "" {
		return platform.Delivery{Message: "customerId is required"}, nil
	}
	if grant.Credits <= 0 {
		return platform.Delivery{Message: "credits must be a positive number"}, nil
	}
	source := doc.LimitRunes(strings.TrimSpace(grant.Source), 96)
	if source == "" {
		source = "admin_credit_grant"
	}
	input := map[string]any{
		"entryId":   grant.ExternalID,
		"requestId": grant.ExternalID,
		"entryKind": "adjustment",
		"category":  "credit_adjustment",
		"operation": "grant",
		"source":    source,
		"provider":  "polar",
	}
	context := createUsageContext(grant.Reason, input)
	adminLogin := grant.AdminLogin
	if adminLogin == "" {
		adminLogin = "unknown"
	}
	metadata := enrichUsageMetadata(map[string]any{
		"credits":    -grant.Credits,
		"cost":       0,
		"currency":   "usd",
		"reason":     grant.Reason,
		"source":     source,
		"adminLogin": adminLogin,
	}, context)
	event := queuedEvent{
		Name:       aiUsageEventName,
		CustomerID: grant.CustomerID,
		ExternalID: context.entryID,
		Metadata:   metadata,
	}
	result, err := c.ingestEvents(ctx, []queuedEvent{event})
	if err != nil {
		c.logError(ctx, "PolarSH", "grantPolarAiCredits", err, "", map[string]any{
			"customerId": grant.CustomerID,
			"credits":    grant.Credits,
		})
		return platform.Delivery{Message: safeErrorText(err)}, nil
	}
	if !result.complete(1) {
		return platform.Delivery{Message: "PolarSH grant credits ingest incomplete"}, nil
	}
	if grant.ChannelID != "" {
		cache, cacheErr := c.cacheClient(ctx, "grantPolarAiCredits")
		if cacheErr == nil {
			credits := float64(-grant.Credits)
			receipt := buildQueuedReceipt(context, grant.ChannelID, grant.CustomerID, credits, nil, c.now())
			if receipt != nil {
				if enqueueErr := c.enqueueReceipt(ctx, cache, receipt); enqueueErr != nil {
					c.logError(ctx, "PolarSH", "grantPolarAiCredits.receipt", enqueueErr, grant.ChannelID, nil)
				}
			}
		} else {
			c.logError(ctx, "PolarSH", "grantPolarAiCredits.receipt", cacheErr, grant.ChannelID, nil)
		}
	}
	return platform.Delivery{Recorded: true}, nil
}

func (c *Client) projectAcceptedUsage(ctx context.Context, cache redis.UniversalClient, event queuedEvent, context usageContext, channelID string) bool {
	credits := float64(doc.Int(event.Metadata, "credits"))
	debited := c.recordAiCreditUsage(ctx, cache, channelID, credits, event.ExternalID)
	if channelID != "" {
		costUSD := receiptCostUSD(event.Metadata, context.receipt)
		receipt := buildQueuedReceipt(context, channelID, event.CustomerID, credits, costUSD, c.now())
		if receipt != nil {
			if err := c.enqueueReceipt(ctx, cache, receipt); err != nil {
				c.logError(ctx, "PolarSH", "projectAcceptedUsage", err, channelID, nil)
			}
		}
	}
	return debited
}

func (c *Client) recordAiCreditUsage(ctx context.Context, cache redis.UniversalClient, channelID string, credits float64, externalID string) bool {
	if channelID == "" || math.IsNaN(credits) || math.IsInf(credits, 0) || credits <= 0 {
		return false
	}
	if cache == nil {
		return false
	}
	markerSuffix := "untracked"
	if externalID != "" {
		sum := sha256.Sum256([]byte(externalID))
		markerSuffix = hex.EncodeToString(sum[:])
	}
	keys := []string{
		"twitch:" + channelID + ":ai:credits",
		"twitch:" + channelID + ":ai:exhaust",
		channelID + ":ai:exhaust",
		"twitch:" + channelID + ":ai:usage-local:" + markerSuffix,
	}
	marked := "0"
	if externalID != "" {
		marked = "1"
	}
	args := []any{
		wire.FormatNumber(credits),
		wire.FormatISO(c.now()),
		strconv.Itoa(creditsCacheSchemaV3),
		strconv.Itoa(aiUsageMarkerTTL),
		marked,
	}
	result, err := cache.Eval(ctx, applyAICreditUsageScript, keys, args...).Result()
	if err != nil {
		c.log(ctx, platform.LogLevelError, "PolarSH", "recordAiCreditUsage: local credit projection failed", map[string]any{
			"channelID": channelID,
			"error":     safeErrorText(err),
		}, channelID)
		return false
	}
	applied, ok := redisInteger(result)
	if !ok {
		return false
	}
	return applied == 1 || applied == 2 || applied == 3
}

func redisInteger(value any) (int64, bool) {
	switch typed := value.(type) {
	case int64:
		return typed, true
	case int:
		return int64(typed), true
	case int32:
		return int64(typed), true
	case uint64:
		return int64(typed), true
	case float64:
		if math.Trunc(typed) != typed {
			return 0, false
		}
		return int64(typed), true
	case string:
		parsed, err := strconv.ParseInt(typed, 10, 64)
		return parsed, err == nil
	case []byte:
		parsed, err := strconv.ParseInt(string(typed), 10, 64)
		return parsed, err == nil
	default:
		return 0, false
	}
}
