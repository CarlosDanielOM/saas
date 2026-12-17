package billing

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/redis/go-redis/v9"
)

type queue struct {
	cache            *redis.Client
	key, lock, token string
}

func (c *Client) acquire(ctx context.Context, cache *redis.Client, id string) (queue, error) {
	q := queue{cache: cache, key: "twitch:" + id + ":ai:polarshevent", lock: "locks:polar-ingest:" + id}
	token := uuid()
	deadline := c.env.Clock.Now().Add(2500 * time.Millisecond)
	for {
		held, err := cache.SetNX(ctx, q.lock, token, 8*time.Second).Result()
		if err != nil {
			return q, err
		}
		if held {
			q.token = token
			return q, nil
		}
		if err := c.env.Clock.Sleep(ctx, 350*time.Millisecond); err != nil {
			return q, err
		}
		if !c.env.Clock.Now().Before(deadline) {
			return q, nil
		}
	}
}

const releaseLock = `
if redis.call("GET", KEYS[1]) == ARGV[1] then
 return redis.call("DEL", KEYS[1])
end
return 0`

func (q queue) release(ctx context.Context) {
	if q.token == "" {
		return
	}
	cleanup, cancel := detachedCacheContext(ctx)
	defer cancel()
	// A missed release expires automatically.
	_ = q.cache.Eval(cleanup, releaseLock, []string{q.lock}, q.token).Err()
}

// An appender can proceed without the lease. Compare the exact legacy string
// before replacing it so competing migrations cannot delete a new list.
// Split JSON in Go to avoid Lua cjson rounding provider costs.
const replaceLegacy = `
if redis.call("TYPE", KEYS[1]).ok ~= "string" then return 1 end
if redis.call("GET", KEYS[1]) ~= ARGV[1] then return 0 end
redis.call("DEL", KEYS[1])
for i=2,#ARGV do redis.call("RPUSH", KEYS[1], ARGV[i]) end
return 1`

func (q queue) migrate(ctx context.Context) error {
	kind, err := q.cache.Type(ctx, q.key).Result()
	if err != nil || kind != "string" {
		return err
	}
	raw, err := q.cache.Get(ctx, q.key).Result()
	if err == redis.Nil {
		return nil
	}
	if err != nil {
		return err
	}
	var old []json.RawMessage
	if json.Unmarshal([]byte(raw), &old) != nil {
		old = nil
	}
	args := make([]any, 1, len(old)+1)
	args[0] = raw
	for _, e := range old {
		args = append(args, string(e))
	}
	ok, err := q.cache.Eval(ctx, replaceLegacy, []string{q.key}, args...).Int64()
	if err != nil {
		return err
	}
	if ok != 1 {
		return errors.New("Polar legacy queue changed during migration")
	}
	return nil
}

// An expired owner must not trim a newer owner's queue. Legacy entries
// may lack external IDs, so never retry delivery from this cleanup path.
const trimConfirmed = `
if redis.call("GET",KEYS[1]) ~= ARGV[1] then return 0 end
redis.call("LTRIM",KEYS[2],ARGV[2],-1)
return 1`

func (c *Client) flush(ctx context.Context, q queue) error {
	raw, err := q.cache.LRange(ctx, q.key, 0, -1).Result()
	if err != nil || len(raw) == 0 {
		return err
	}
	events := make([]Event, 0, len(raw))
	for _, entry := range raw {
		var e Event
		if json.Unmarshal([]byte(entry), &e) == nil && e.Name != "" && e.CustomerID != "" {
			events = append(events, e)
		}
	}
	if _, err := c.send(ctx, events); err != nil {
		return err
	}
	// Once Polar confirms the whole batch, finish the acknowledgement even
	// if the caller stopped. Concurrent appends lie beyond the original prefix.
	cleanup, cancel := detachedCacheContext(ctx)
	defer cancel()
	trimmed, err := q.cache.Eval(cleanup, trimConfirmed, []string{q.lock, q.key}, q.token, len(raw)).Int64()
	if err != nil {
		return err
	}
	if trimmed != 1 {
		return errors.New("Polar flush lost its lock")
	}
	return nil
}

func (c *Client) Flush(ctx context.Context, id string) error {
	if id == "" {
		return errors.New("channelID is required")
	}
	cache, err := c.env.Redis.Client(ctx, "PolarSH")
	if err != nil {
		return err
	}
	q, err := c.acquire(ctx, cache, id)
	if err != nil {
		return err
	}
	if q.token == "" {
		return errors.New("Polar flush already in progress")
	}
	defer q.release(ctx)
	if err := q.migrate(ctx); err != nil {
		return err
	}
	return c.flush(ctx, q)
}
