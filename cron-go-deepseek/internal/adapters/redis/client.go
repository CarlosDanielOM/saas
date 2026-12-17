package redis

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"dimacron/internal/platform"

	"github.com/redis/go-redis/v9"
)

const (
	defaultCachePort = 6379
	defaultCaller    = "unknown"
)

// cacheSpanNames maps go-redis command names to the camelCase method names
// used by the TypeScript dragonfly.database.ts proxy.
var cacheSpanNames = map[string]string{
	"get":     "get",
	"set":     "set",
	"hget":    "hGet",
	"hgetall": "hGetAll",
	"hset":    "hSet",
	"exists":  "exists",
	"del":     "del",
	"zadd":    "zAdd",
	"zpopmin": "zPopMin",
	"zcard":   "zCard",
	"lpush":   "lPush",
	"rpush":   "rPush",
	"lpop":    "lPop",
	"rpop":    "rPop",
	"eval":    "eval",
}

// Client implements platform.Cache with one process-wide lazy go-redis client.
// New performs no I/O; the first Client call connects. A failed attempt is
// forgotten so the next call retries.
type Client struct {
	env   *platform.Env
	build func(*redis.Options) redis.UniversalClient

	mu         sync.Mutex
	client     redis.UniversalClient
	connecting chan struct{}
}

// New returns a lazy cache client adapter for env.
func New(env *platform.Env) *Client {
	return &Client{
		env: env,
		build: func(opts *redis.Options) redis.UniversalClient {
			return redis.NewClient(opts)
		},
	}
}

// Client returns the shared cache client, connecting on first use. The caller
// name is kept in the connection success/failure logs.
func (c *Client) Client(ctx context.Context, caller string) (redis.UniversalClient, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if caller == "" {
		caller = defaultCaller
	}
	for {
		c.mu.Lock()
		if client := c.client; client != nil {
			c.mu.Unlock()
			return client, nil
		}
		if wait := c.connecting; wait != nil {
			c.mu.Unlock()
			select {
			case <-wait:
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		wait := make(chan struct{})
		c.connecting = wait
		c.mu.Unlock()

		client, err := c.connect(ctx, caller)

		c.mu.Lock()
		if err == nil {
			c.client = client
		}
		c.connecting = nil
		close(wait)
		c.mu.Unlock()

		if err != nil {
			return nil, err
		}
		return client, nil
	}
}

// Close closes the cached client. It is safe to call before any connection was
// opened and forgets the cached client even when Close returns an error.
func (c *Client) Close(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	for {
		c.mu.Lock()
		if client := c.client; client != nil {
			c.client = nil
			c.mu.Unlock()
			return client.Close()
		}
		if wait := c.connecting; wait != nil {
			c.mu.Unlock()
			select {
			case <-wait:
				continue
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		c.mu.Unlock()
		return nil
	}
}

func (c *Client) connect(ctx context.Context, caller string) (redis.UniversalClient, error) {
	opts, err := cacheOptions(c.env)
	if err != nil {
		logCacheConnection(c.env, ctx, platform.LogLevelError,
			fmt.Sprintf("Error connecting to the cache server (Valkey) from %s", caller), caller)
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		logCacheConnection(c.env, ctx, platform.LogLevelError,
			fmt.Sprintf("Error connecting to the cache server (Valkey) from %s", caller), caller)
		return nil, err
	}
	client := c.build(opts)
	if client == nil {
		err = errors.New("redis: client factory returned nil")
		logCacheConnection(c.env, ctx, platform.LogLevelError,
			fmt.Sprintf("Error connecting to the cache server (Valkey) from %s", caller), caller)
		return nil, err
	}
	client.AddHook(&cacheInstrumentHook{metrics: metricsOf(c.env)})
	if err := client.Ping(ctx).Err(); err != nil {
		_ = client.Close()
		logCacheConnection(c.env, ctx, platform.LogLevelError,
			fmt.Sprintf("Error connecting to the cache server (Valkey) from %s", caller), caller)
		return nil, err
	}
	logCacheConnection(c.env, ctx, platform.LogLevelInfo,
		fmt.Sprintf("Connected to the cache server (Valkey) from %s", caller), caller)
	return client, nil
}

func logCacheConnection(env *platform.Env, ctx context.Context, level, message, caller string) {
	if platform.IsTelemetryOrigin(ctx) {
		return
	}
	platform.LogConnection(env, ctx, level, message, caller)
}

func cacheOptions(env *platform.Env) (*redis.Options, error) {
	vars := platform.VarsOf(env)
	host := strings.TrimSpace(vars.Get("DRAGONFLY_HOST"))
	if host == "" {
		return nil, errors.New("DRAGONFLY_HOST is not set; point it at the cache server (Valkey) host")
	}
	if !validBareHost(host) {
		return nil, errors.New("DRAGONFLY_HOST must be a bare host name or IP address; put the port in DRAGONFLY_PORT")
	}
	rawPort := strings.TrimSpace(vars.Get("DRAGONFLY_PORT"))
	if rawPort == "" {
		rawPort = strconv.Itoa(defaultCachePort)
	}
	port, err := parseCachePort(rawPort)
	if err != nil {
		return nil, err
	}
	username := strings.TrimSpace(vars.Get("DRAGONFLY_USERNAME"))
	password := vars.Get("DRAGONFLY_PASSWORD")

	opts := &redis.Options{
		Addr:     net.JoinHostPort(normalizeCacheHost(host), strconv.Itoa(port)),
		Protocol: 2, // node-redis defaults to RESP2
	}
	if password != "" {
		if username != "" {
			opts.Username = username
		} else {
			// A password alone authenticates the default ACL user.
			opts.Username = "default"
		}
		opts.Password = password
	} else if username != "" {
		opts.Username = username
		// node-redis sends `AUTH <user> ""` for an ACL user without a password.
		user := username
		opts.OnConnect = func(ctx context.Context, conn *redis.Conn) error {
			return conn.AuthACL(ctx, user, "").Err()
		}
	}
	return opts, nil
}

func validBareHost(host string) bool {
	if strings.ContainsAny(host, "/@") {
		return false
	}
	for _, r := range host {
		if unicode.IsSpace(r) {
			return false
		}
	}
	if strings.Count(host, ":") == 1 && !strings.HasPrefix(host, "[") {
		return false
	}
	if strings.HasPrefix(host, "[") && !strings.HasSuffix(host, "]") {
		return false
	}
	return true
}

func normalizeCacheHost(host string) string {
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		return host[1 : len(host)-1]
	}
	return host
}

func parseCachePort(raw string) (int, error) {
	if len(raw) < 1 || len(raw) > 5 {
		return 0, errors.New("DRAGONFLY_PORT must be a TCP port from 1 to 65535")
	}
	port := 0
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if c < '0' || c > '9' {
			return 0, errors.New("DRAGONFLY_PORT must be a TCP port from 1 to 65535")
		}
		port = port*10 + int(c-'0')
	}
	if port < 1 || port > 65535 {
		return 0, errors.New("DRAGONFLY_PORT must be a TCP port from 1 to 65535")
	}
	return port, nil
}

func cacheConfigured(vars platform.Vars) bool {
	if vars == nil {
		return false
	}
	return strings.TrimSpace(vars.Get("DRAGONFLY_HOST")) != ""
}

func metricsOf(env *platform.Env) platform.Metrics {
	if env == nil {
		return nil
	}
	return env.Metrics
}

type cacheInstrumentHook struct {
	metrics platform.Metrics
}

func (h *cacheInstrumentHook) DialHook(next redis.DialHook) redis.DialHook {
	return next
}

func (h *cacheInstrumentHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		if h == nil || h.metrics == nil || cmd == nil || platform.IsTelemetryOrigin(ctx) {
			return next(ctx, cmd)
		}
		spanName, ok := cacheSpanNames[strings.ToLower(cmd.Name())]
		if !ok {
			return next(ctx, cmd)
		}
		started := time.Now()
		err := next(ctx, cmd)
		nilReply := errors.Is(err, redis.Nil)
		outcome := "ok"
		if err != nil && !nilReply {
			outcome = "error"
		}
		elapsed := float64(time.Since(started)) / float64(time.Millisecond)
		h.metrics.Observe("cache", spanName, elapsed, outcome, "")
		recordCacheSpan(ctx, h.metrics, started, elapsed, spanName, outcome)
		if err == nil || nilReply {
			if spanName == "get" || spanName == "hGet" {
				lookup := "hit"
				if nilReply {
					lookup = "miss"
				}
				h.metrics.Observe("cache_lookup", spanName, 0, lookup, "")
			}
		}
		return err
	}
}

func recordCacheSpan(ctx context.Context, metrics platform.Metrics, started time.Time, elapsed float64, name, outcome string) {
	recorder, ok := metrics.(platform.SpanRecorder)
	if !ok {
		return
	}
	if elapsed < 0 {
		elapsed = 0
	}
	recorder.RecordSpan(ctx, platform.SpanEvent{
		At:       started.UnixMilli(),
		Duration: elapsed,
		Kind:     "cache",
		Name:     name,
		Outcome:  outcome,
		Channel:  platform.ChannelFromContext(ctx),
	})
}

func (h *cacheInstrumentHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}
