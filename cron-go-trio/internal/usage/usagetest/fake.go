// Package usagetest provides offline fakes for the AI usage queues: an
// in-memory cache that interprets the usage Lua scripts, and a manual clock.
package usagetest

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

// Cache is an in-memory stand-in for the usage queue scripts. Errors maps an
// operation name ("claim", "complete", "fail", "enqueue", "reclaim",
// "release", "extend", "set", "incr", "llen", ...) to an injected failure.
type Cache struct {
	mu     sync.Mutex
	KV     map[string]string
	TTL    map[string]string
	Lists  map[string][]string
	Hashes map[string]map[string]string
	Errors map[string]error
	Calls  []string
}

// NewCache returns an empty fake cache.
func NewCache() *Cache {
	return &Cache{KV: map[string]string{}, TTL: map[string]string{}, Lists: map[string][]string{}, Hashes: map[string]map[string]string{}, Errors: map[string]error{}}
}

func (c *Cache) fail(op string) error {
	c.Calls = append(c.Calls, op)
	return c.Errors[op]
}

func (c *Cache) lpop(key string) (string, bool) {
	list := c.Lists[key]
	if len(list) == 0 {
		return "", false
	}
	c.Lists[key] = list[1:]
	return list[0], true
}

func (c *Cache) rpop(key string) (string, bool) {
	list := c.Lists[key]
	if len(list) == 0 {
		return "", false
	}
	c.Lists[key] = list[:len(list)-1]
	return list[len(list)-1], true
}

func (c *Cache) rpush(key, value string) { c.Lists[key] = append(c.Lists[key], value) }
func (c *Cache) lpush(key, value string) { c.Lists[key] = append([]string{value}, c.Lists[key]...) }

func (c *Cache) lrem(key, value string) int64 {
	list := c.Lists[key]
	for i, item := range list {
		if item == value {
			c.Lists[key] = append(append([]string{}, list[:i]...), list[i+1:]...)
			return 1
		}
	}
	return 0
}

func (c *Cache) hash(key string) map[string]string {
	if c.Hashes[key] == nil {
		c.Hashes[key] = map[string]string{}
	}
	return c.Hashes[key]
}

func text(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	}
	return ""
}

// Eval interprets the known usage scripts by their distinctive commands.
func (c *Cache) Eval(_ context.Context, script string, keys []string, args ...any) *redis.Cmd {
	c.mu.Lock()
	defer c.mu.Unlock()
	arg := func(i int) string { return text(args[i]) }
	switch {
	case strings.Contains(script, "local attempts"):
		if err := c.fail("fail"); err != nil {
			return redis.NewCmdResult(nil, err)
		}
		attempts, _ := strconv.Atoi(c.KV[keys[3]])
		attempts++
		c.KV[keys[3]] = strconv.Itoa(attempts)
		h := c.hash(keys[4])
		failures, _ := strconv.Atoi(h["failures"])
		h["failures"] = strconv.Itoa(failures + 1)
		if c.lrem(keys[0], arg(0)) == 0 {
			return redis.NewCmdResult(int64(0), nil)
		}
		limit, err := strconv.ParseFloat(arg(1), 64)
		if err != nil {
			return redis.NewCmdResult(nil, errors.New("ERR attempt to compare number with nil"))
		}
		if float64(attempts) >= limit {
			c.rpush(keys[2], arg(0))
			delete(c.KV, keys[3])
			return redis.NewCmdResult(int64(2), nil)
		}
		c.rpush(keys[1], arg(0))
		return redis.NewCmdResult(int64(1), nil)
	case strings.Contains(script, "processingSince"):
		if err := c.fail("claim"); err != nil {
			return redis.NewCmdResult(nil, err)
		}
		item, ok := c.lpop(keys[0])
		if !ok {
			return redis.NewCmdResult(nil, redis.Nil)
		}
		c.rpush(keys[1], item)
		c.hash(keys[2])["processingSince"] = arg(0)
		return redis.NewCmdResult(item, nil)
	case strings.Contains(script, "LREM"):
		if err := c.fail("complete"); err != nil {
			return redis.NewCmdResult(nil, err)
		}
		c.lrem(keys[0], arg(0))
		delete(c.KV, keys[1])
		return redis.NewCmdResult(int64(1), nil)
	case strings.Contains(script, "'NX', 'EX'"):
		if err := c.fail("enqueue"); err != nil {
			return redis.NewCmdResult(nil, err)
		}
		if _, exists := c.KV[keys[0]]; exists {
			return redis.NewCmdResult(int64(0), nil)
		}
		c.KV[keys[0]], c.TTL[keys[0]] = arg(0), arg(1)
		c.rpush(keys[1], arg(2))
		return redis.NewCmdResult(int64(1), nil)
	case strings.Contains(script, "RPOP") || strings.Contains(script, "while true"):
		if err := c.fail("reclaim"); err != nil {
			return redis.NewCmdResult(nil, err)
		}
		moved := int64(0)
		for {
			var item string
			var ok bool
			if strings.Contains(script, "RPOP") {
				item, ok = c.rpop(keys[0])
			} else {
				item, ok = c.lpop(keys[0])
			}
			if !ok {
				return redis.NewCmdResult(moved, nil)
			}
			c.lpush(keys[1], item)
			moved++
		}
	case strings.Contains(script, "EXPIRE"):
		if err := c.fail("extend"); err != nil {
			return redis.NewCmdResult(nil, err)
		}
		if c.KV[keys[0]] == arg(0) {
			return redis.NewCmdResult(int64(1), nil)
		}
		return redis.NewCmdResult(int64(0), nil)
	case strings.Contains(script, "'DEL', KEYS[1]"):
		if err := c.fail("release"); err != nil {
			return redis.NewCmdResult(nil, err)
		}
		if value, ok := c.KV[keys[0]]; ok && value == arg(0) {
			delete(c.KV, keys[0])
			return redis.NewCmdResult(int64(1), nil)
		}
		return redis.NewCmdResult(int64(0), nil)
	}
	return redis.NewCmdResult(nil, errors.New("usagetest: unknown script"))
}

// Do supports SET key value [NX] [EX seconds].
func (c *Cache) Do(_ context.Context, args ...any) *redis.Cmd {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(args) < 3 || text(args[0]) != "SET" {
		return redis.NewCmdResult(nil, errors.New("usagetest: unsupported command"))
	}
	if err := c.fail("set"); err != nil {
		return redis.NewCmdResult(nil, err)
	}
	key, value := text(args[1]), text(args[2])
	nx, ttl := false, ""
	for i := 3; i < len(args); i++ {
		switch text(args[i]) {
		case "NX":
			nx = true
		case "EX":
			i++
			ttl = text(args[i])
			if _, err := strconv.Atoi(ttl); err != nil {
				return redis.NewCmdResult(nil, errors.New("ERR value is not an integer or out of range"))
			}
		}
	}
	if _, exists := c.KV[key]; exists && nx {
		return redis.NewCmdResult(nil, redis.Nil)
	}
	c.KV[key], c.TTL[key] = value, ttl
	return redis.NewCmdResult("OK", nil)
}

// Get reads a string key.
func (c *Cache) Get(_ context.Context, key string) *redis.StringCmd {
	c.mu.Lock()
	defer c.mu.Unlock()
	value, ok := c.KV[key]
	if !ok {
		return redis.NewStringResult("", redis.Nil)
	}
	return redis.NewStringResult(value, nil)
}

// Incr increments a counter.
func (c *Cache) Incr(_ context.Context, key string) *redis.IntCmd {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.fail("incr"); err != nil {
		return redis.NewIntResult(0, err)
	}
	n, _ := strconv.ParseInt(c.KV[key], 10, 64)
	n++
	c.KV[key] = strconv.FormatInt(n, 10)
	return redis.NewIntResult(n, nil)
}

// LLen is the list length.
func (c *Cache) LLen(_ context.Context, key string) *redis.IntCmd {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.fail("llen"); err != nil {
		return redis.NewIntResult(0, err)
	}
	return redis.NewIntResult(int64(len(c.Lists[key])), nil)
}

// LIndex reads one list element.
func (c *Cache) LIndex(_ context.Context, key string, index int64) *redis.StringCmd {
	c.mu.Lock()
	defer c.mu.Unlock()
	list := c.Lists[key]
	if index < 0 || index >= int64(len(list)) {
		return redis.NewStringResult("", redis.Nil)
	}
	return redis.NewStringResult(list[index], nil)
}

// HGetAll reads a hash.
func (c *Cache) HGetAll(_ context.Context, key string) *redis.MapStringStringCmd {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := map[string]string{}
	for k, v := range c.Hashes[key] {
		out[k] = v
	}
	return redis.NewMapStringStringResult(out, nil)
}

// HSet writes field/value pairs.
func (c *Cache) HSet(_ context.Context, key string, values ...any) *redis.IntCmd {
	c.mu.Lock()
	defer c.mu.Unlock()
	h := c.hash(key)
	for i := 0; i+1 < len(values); i += 2 {
		h[text(values[i])] = text(values[i+1])
	}
	return redis.NewIntResult(int64(len(values)/2), nil)
}

// List returns a copy of a list.
func (c *Cache) List(key string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.Lists[key]...)
}

// Push appends raw entries to a list.
func (c *Cache) Push(key string, values ...string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.Lists[key] = append(c.Lists[key], values...)
}

// Clock is a manual clock: Sleep advances time, After never fires unless
// Fire is closed.
type Clock struct {
	mu   sync.Mutex
	T    time.Time
	Fire chan time.Time
}

// NewClock starts at t.
func NewClock(t time.Time) *Clock { return &Clock{T: t, Fire: make(chan time.Time)} }

// Now returns the current fake time.
func (c *Clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.T
}

// Sleep advances the fake time.
func (c *Clock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	c.T = c.T.Add(d)
	c.mu.Unlock()
	return nil
}

// After returns the shared Fire channel.
func (c *Clock) After(time.Duration) <-chan time.Time { return c.Fire }
