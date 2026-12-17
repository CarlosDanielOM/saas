package moderation

import (
	"context"
	"errors"
	"math"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
)

const offenseReceiptScript = `
local previous = redis.call('GET', KEYS[2])
if previous then return tonumber(previous) end
local count = redis.call('INCR', KEYS[1])
if count == 1 then redis.call('EXPIRE', KEYS[1], ARGV[1]) end
redis.call('SET', KEYS[2], count, 'EX', 86400)
return count
`

// OffenseKey is the per-user, per-rule offense counter key.
func OffenseKey(channelID, ruleID, userID string) string {
	return "moderation:" + channelID + ":offenses:" + ruleID + ":" + userID
}

// RecordOffense increments the offense counter and optionally dedupes by
// decision receipt id.
func RecordOffense(ctx context.Context, cache redis.UniversalClient, channelID, ruleID, userID string, windowSeconds float64, decisionID string) (int64, error) {
	if cache == nil {
		return 0, errors.New("moderation: cache client is not configured")
	}
	key := OffenseKey(channelID, ruleID, userID)
	ttl := int64(math.Max(60, math.Floor(windowSeconds)))
	if decisionID != "" {
		result, err := cache.Eval(ctx, offenseReceiptScript,
			[]string{key, "moderation:offense-receipt:" + decisionID},
			strconv.FormatInt(ttl, 10),
		).Result()
		if err != nil {
			return 0, err
		}
		value, ok := redisInt(result)
		if !ok {
			return 0, errors.New("moderation: offensive count reply was not numeric")
		}
		return value, nil
	}
	count, err := cache.Incr(ctx, key).Result()
	if err != nil {
		return 0, err
	}
	if count == 1 {
		if err := cache.Expire(ctx, key, time.Duration(ttl)*time.Second).Err(); err != nil {
			return 0, err
		}
	}
	return count, nil
}

// ResolveOffenseStep maps an offense number onto the rule ladder.
func ResolveOffenseStep(rule ModerationRule, offenseNumber int) OffenseStep {
	if offenseNumber <= 1 {
		return rule.FirstOffense
	}
	if offenseNumber == 2 {
		return rule.SecondOffense
	}
	return rule.ThirdOffense
}
