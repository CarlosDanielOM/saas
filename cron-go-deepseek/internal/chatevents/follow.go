package chatevents

import (
	"context"
	"errors"
	"math"
	"strconv"
	"strings"

	"dimacron/internal/defense"
)

const (
	followCountTTLSeconds   = 48 * 60 * 60
	incrementFollowCountLua = `
local existing = redis.call('GET', KEYS[2])
if existing then return tonumber(existing) end
local count = redis.call('INCR', KEYS[1])
redis.call('SET', KEYS[2], tostring(count), 'EX', ARGV[1])
return count
`
)

// IncrementFollowCount ports the 48-hour display numbering Lua: the event
// receipt key is written once with the count and replayed events return it.
func (c *Client) IncrementFollowCount(ctx context.Context, channelID, eventKey string) (int64, error) {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	cache, err := c.cacheClient(ctx, "chatAnnouncementFollowCount")
	if err != nil {
		return 0, err
	}
	keys := []string{
		channelID + ":follows:count",
		channelID + ":follows:event:" + eventKey,
	}
	result, err := cache.Eval(ctx, incrementFollowCountLua, keys, strconv.Itoa(followCountTTLSeconds)).Result()
	if err != nil {
		return 0, err
	}
	count, ok := redisCountValue(result)
	if !ok || count < 1 {
		return 0, errors.New("Failed to assign a durable follow count")
	}
	return count, nil
}

func redisCountValue(value any) (int64, bool) {
	switch typed := value.(type) {
	case int64:
		return typed, true
	case int:
		return int64(typed), true
	case int32:
		return int64(typed), true
	case uint64:
		if typed > math.MaxInt64 {
			return 0, false
		}
		return int64(typed), true
	case string:
		parsed, err := strconv.ParseInt(strings.TrimSpace(typed), 10, 64)
		return parsed, err == nil
	case []byte:
		parsed, err := strconv.ParseInt(strings.TrimSpace(string(typed)), 10, 64)
		return parsed, err == nil
	default:
		return 0, false
	}
}

func (c *Client) defenseService(ctx context.Context) (followSuppressor, error) {
	if c == nil {
		return nil, errors.New("chat announcements: client is not configured")
	}
	c.defenseMu.Lock()
	defer c.defenseMu.Unlock()
	if c.defense != nil {
		return c.defense, nil
	}
	database, err := c.database(ctx, "ChatAnnouncements")
	if err != nil {
		return nil, err
	}
	service, err := defense.NewPlatformService(c.env, database, defense.DefaultProcessingConfig())
	if err != nil {
		return nil, err
	}
	c.defense = service
	return service, nil
}

// ShouldSuppressFollowAlerts delegates to the shared follow-defense service:
// stable event identities write the suppression receipt atomically (and
// propagate storage errors), while an empty identity uses the cached
// settings/state check.
func (c *Client) ShouldSuppressFollowAlerts(ctx context.Context, channelID, eventID string) (bool, error) {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if c != nil && c.suppressor != nil {
		return c.suppressor.ShouldSuppressFollowAlerts(ctx, channelID, eventID)
	}
	service, err := c.defenseService(ctx)
	if err != nil {
		return false, err
	}
	return service.ShouldSuppressFollowAlerts(ctx, channelID, eventID)
}
