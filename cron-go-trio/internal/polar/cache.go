package polar

import (
	"context"

	"dimacron/internal/core"
)

// InvalidatePlanScript publishes a persistent monotonic plan fence atomically
// with invalidation, so a credits reader of the old plan cannot refill it.
const InvalidatePlanScript = `
local previous = redis.call('GET', KEYS[1])
if previous and previous > ARGV[1] then return 0 end
redis.call('SET', KEYS[1], ARGV[1])
redis.call('DEL', KEYS[2], KEYS[3], KEYS[4], KEYS[5])
return 1
`

// SyncCreditsScript projects a credit snapshot behind both the plan fence and
// the per-channel Polar snapshot version.
const SyncCreditsScript = `
local currentPlanVersion = redis.call('GET', KEYS[5])
if currentPlanVersion and currentPlanVersion > ARGV[5] then return 0 end
local previous = redis.call('GET', KEYS[4])
if previous and previous > ARGV[1] then return 0 end
redis.call('SET', KEYS[4], ARGV[1])
if ARGV[2] ~= '' then redis.call('SET', KEYS[1], ARGV[2], 'EX', ARGV[4]) end
if ARGV[3] == '1' then
    redis.call('SET', KEYS[2], 'true')
    redis.call('SET', KEYS[3], 'true')
elseif ARGV[3] == '0' then
    redis.call('DEL', KEYS[2], KEYS[3])
end
return 1
`

// Cache is the Valkey surface the projections use. Eval returns the script's
// integer reply.
type Cache interface {
	Eval(ctx context.Context, script string, keys []string, args ...string) (int64, error)
	Del(ctx context.Context, keys ...string) error
}

type redisCache struct {
	env    *core.Env
	caller string
}

func (c redisCache) Eval(ctx context.Context, script string, keys []string, args ...string) (int64, error) {
	client, err := c.env.Redis.Client(ctx, c.caller)
	if err != nil {
		return 0, err
	}
	values := make([]any, len(args))
	for i, a := range args {
		values[i] = a
	}
	return client.Eval(ctx, script, keys, values...).Int64()
}

func (c redisCache) Del(ctx context.Context, keys ...string) error {
	client, err := c.env.Redis.Client(ctx, c.caller)
	if err != nil {
		return err
	}
	return client.Del(ctx, keys...).Err()
}

// NewCache returns the process Valkey adapter tagged with a caller name.
func NewCache(env *core.Env, caller string) Cache { return redisCache{env: env, caller: caller} }

// Cache key builders shared by projections.
func CreditsKey(channelID string) string       { return "twitch:" + channelID + ":ai:credits" }
func ExhaustKey(channelID string) string       { return "twitch:" + channelID + ":ai:exhaust" }
func LegacyExhaustKey(channelID string) string { return channelID + ":ai:exhaust" }
func PolarVersionKey(channelID string) string {
	return "twitch:" + channelID + ":ai:credits:polar-version"
}
func AccountDataKey(channelID string) string { return "accounts:twitch:" + channelID + ":data" }

const AccountsListKey = "twitch:accounts"
