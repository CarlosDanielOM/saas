package twitch

import (
	"context"
	"errors"
	"time"

	"github.com/redis/go-redis/v9"
)

// kv is the cache surface this package uses. redisKV is the production
// adapter; tests use an in-memory fake with the same script semantics.
type kv interface {
	Get(ctx context.Context, key string) (string, bool, error)
	Set(ctx context.Context, key, value string, ttl time.Duration) error
	SetNX(ctx context.Context, key, value string, ttl time.Duration) (bool, error)
	Del(ctx context.Context, keys ...string) error
	Exists(ctx context.Context, key string) (bool, error)
	HGet(ctx context.Context, key, field string) (string, bool, error)
	HGetAll(ctx context.Context, key string) (map[string]string, error)
	HSet(ctx context.Context, key string, pairs ...string) error
	HDel(ctx context.Context, key string, fields ...string) error
	SAdd(ctx context.Context, key string, members ...string) error
	SRem(ctx context.Context, key string, members ...string) error
	SMembers(ctx context.Context, key string) ([]string, error)
	ScanKeys(ctx context.Context, pattern string) ([]string, error)
	// CompareAndDelete deletes key only while it still holds value.
	CompareAndDelete(ctx context.Context, key, value string) error
	// WritePlanAccount is WRITE_PLAN_ACCOUNT_SCRIPT.
	WritePlanAccount(ctx context.Context, fenceKey, dataKey, listKey, version string, pairs []string) (bool, error)
	// CheckPlanAccounts is CHECK_PLAN_ACCOUNTS_SCRIPT; publish "" skips the SET.
	CheckPlanAccounts(ctx context.Context, fenceKeys []string, listKey string, versions []string, publish string) (bool, error)
}

// Scripts copied verbatim from dimabot src/utils/plan_cache_fence.ts.
const writePlanAccountScript = `
local fence = redis.call('GET', KEYS[1])
if fence and fence > ARGV[1] then return 0 end
redis.call('HSET', KEYS[2], unpack(ARGV, 2))
redis.call('DEL', KEYS[3])
return 1
`

const checkPlanAccountsScript = `
for index = 1, #ARGV - 1 do
    local fence = redis.call('GET', KEYS[index])
    if fence and fence > ARGV[index] then return 0 end
end
if ARGV[#ARGV] ~= '' then
    redis.call('SET', KEYS[#KEYS], ARGV[#ARGV], 'EX', 3600)
end
return 1
`

const compareAndDeleteScript = `
if redis.call('GET', KEYS[1]) == ARGV[1] then return redis.call('DEL', KEYS[1]) end
return 0
`

var (
	writePlanAccountLua  = redis.NewScript(writePlanAccountScript)
	checkPlanAccountsLua = redis.NewScript(checkPlanAccountsScript)
	compareAndDeleteLua  = redis.NewScript(compareAndDeleteScript)
)

type redisKV struct{ rdb *redis.Client }

func (r redisKV) Get(ctx context.Context, key string) (string, bool, error) {
	v, err := r.rdb.Get(ctx, key).Result()
	if errors.Is(err, redis.Nil) {
		return "", false, nil
	}
	return v, err == nil, err
}

func (r redisKV) Set(ctx context.Context, key, value string, ttl time.Duration) error {
	return r.rdb.Set(ctx, key, value, ttl).Err()
}

func (r redisKV) SetNX(ctx context.Context, key, value string, ttl time.Duration) (bool, error) {
	return r.rdb.SetNX(ctx, key, value, ttl).Result()
}

func (r redisKV) Del(ctx context.Context, keys ...string) error {
	return r.rdb.Del(ctx, keys...).Err()
}

func (r redisKV) Exists(ctx context.Context, key string) (bool, error) {
	n, err := r.rdb.Exists(ctx, key).Result()
	return n == 1, err
}

func (r redisKV) HGet(ctx context.Context, key, field string) (string, bool, error) {
	v, err := r.rdb.HGet(ctx, key, field).Result()
	if errors.Is(err, redis.Nil) {
		return "", false, nil
	}
	return v, err == nil, err
}

func (r redisKV) HGetAll(ctx context.Context, key string) (map[string]string, error) {
	return r.rdb.HGetAll(ctx, key).Result()
}

func (r redisKV) HSet(ctx context.Context, key string, pairs ...string) error {
	return r.rdb.HSet(ctx, key, stringArgs(pairs)...).Err()
}

func (r redisKV) HDel(ctx context.Context, key string, fields ...string) error {
	return r.rdb.HDel(ctx, key, fields...).Err()
}

func (r redisKV) SAdd(ctx context.Context, key string, members ...string) error {
	return r.rdb.SAdd(ctx, key, stringArgs(members)...).Err()
}

func (r redisKV) SRem(ctx context.Context, key string, members ...string) error {
	return r.rdb.SRem(ctx, key, stringArgs(members)...).Err()
}

func (r redisKV) SMembers(ctx context.Context, key string) ([]string, error) {
	return r.rdb.SMembers(ctx, key).Result()
}

func (r redisKV) ScanKeys(ctx context.Context, pattern string) ([]string, error) {
	var keys []string
	var cursor uint64
	for {
		batch, next, err := r.rdb.Scan(ctx, cursor, pattern, 1000).Result()
		if err != nil {
			return nil, err
		}
		keys = append(keys, batch...)
		if next == 0 {
			return keys, nil
		}
		cursor = next
	}
}

func (r redisKV) CompareAndDelete(ctx context.Context, key, value string) error {
	return compareAndDeleteLua.Run(ctx, r.rdb, []string{key}, value).Err()
}

func (r redisKV) WritePlanAccount(ctx context.Context, fenceKey, dataKey, listKey, version string, pairs []string) (bool, error) {
	args := append([]any{version}, stringArgs(pairs)...)
	n, err := writePlanAccountLua.Run(ctx, r.rdb, []string{fenceKey, dataKey, listKey}, args...).Int64()
	return n == 1, err
}

func (r redisKV) CheckPlanAccounts(ctx context.Context, fenceKeys []string, listKey string, versions []string, publish string) (bool, error) {
	keys := append(append([]string{}, fenceKeys...), listKey)
	args := append(stringArgs(versions), publish)
	n, err := checkPlanAccountsLua.Run(ctx, r.rdb, keys, args...).Int64()
	return n == 1, err
}

func stringArgs(values []string) []any {
	out := make([]any, len(values))
	for i, v := range values {
		out[i] = v
	}
	return out
}
