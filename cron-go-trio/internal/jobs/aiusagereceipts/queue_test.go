package aiusagereceipts

import (
	"context"
	"sync"

	"github.com/redis/go-redis/v9"

	"dimacron/internal/usage"
	"dimacron/internal/usage/usagetest"
)

// Model the two receipt-specific scripts on top of the shared queue fake.
// The disposable Valkey lab exercises the actual Lua.
type queueCache struct {
	*usagetest.Cache
	mu                  sync.Mutex
	claims, settlements []int
}

func (c *queueCache) Eval(ctx context.Context, script string, keys []string, args ...any) *redis.Cmd {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch script {
	case claimScript:
		lock, ready, processing := keys[0], keys[1], keys[2]
		limit := args[2].(int)
		c.claims = append(c.claims, limit)
		if err := c.Errors["claim"]; err != nil {
			return redis.NewCmdResult(nil, err)
		}
		if args[3].(bool) {
			if len(c.Lists[ready])+len(c.Lists[processing]) == 0 {
				return redis.NewCmdResult([]any{}, nil)
			}
			if c.KV[lock] != "" {
				return redis.NewCmdResult(nil, redis.Nil)
			}
			c.KV[lock] = args[0].(string)
		} else if c.KV[lock] != args[0] {
			return redis.NewCmdResult(nil, redis.Nil)
		}
		for len(c.Lists[processing]) < limit && len(c.Lists[ready]) > 0 {
			if err := c.Cache.Eval(ctx, usage.ScriptClaim, keys[1:], args[4]).Err(); err != nil {
				return redis.NewCmdResult(nil, err)
			}
		}
		var result []any
		for _, raw := range c.Lists[processing][:min(limit, len(c.Lists[processing]))] {
			result = append(result, raw)
		}
		return redis.NewCmdResult(result, nil)
	case settleScript:
		n := (len(args) - 2) / 2
		c.settlements = append(c.settlements, n)
		if c.KV[keys[0]] != args[0] || len(c.Lists[keys[1]]) < n {
			return redis.NewCmdResult(nil, redis.Nil)
		}
		for i, raw := range c.Lists[keys[1]][:n] {
			if raw != args[1+i*2] {
				return redis.NewCmdResult(nil, redis.Nil)
			}
		}
		result := make([]any, n)
		for i := range result {
			raw, limit := args[1+i*2].(string), args[2+i*2].(int)
			retry, generation := keys[5+i*2], keys[6+i*2]
			switch {
			case limit < 0:
				result[i] = int64(-1)
			case limit == 0:
				if err := c.Cache.Eval(ctx, usage.ScriptComplete, []string{keys[1], retry}, raw).Err(); err != nil {
					return redis.NewCmdResult(nil, err)
				}
				if err := c.Incr(ctx, generation).Err(); err != nil {
					return redis.NewCmdResult(nil, err)
				}
				result[i] = int64(0)
			default:
				failKeys := []string{keys[1], keys[2], keys[3], retry, keys[4]}
				decision, err := c.Cache.Eval(ctx, usage.ScriptFail, failKeys, raw, limit).Int64()
				if err != nil {
					return redis.NewCmdResult(nil, err)
				}
				result[i] = decision
			}
		}
		if args[len(args)-1].(bool) {
			delete(c.KV, keys[0])
		}
		return redis.NewCmdResult(result, nil)
	default:
		return c.Cache.Eval(ctx, script, keys, args...)
	}
}
