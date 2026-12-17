package core

import (
	"context"
	"errors"
	"net"
	"strconv"
	"strings"
	"unicode"

	"github.com/redis/go-redis/v9"
)

type redisProvider struct {
	env    *Env
	client lazy[*redis.Client]
}

// RedisOptions is shared by the process client and dedicated connections.
// Never concatenate credentials into a URL, even for named ACL users.
func RedisOptions(v Vars) (*redis.Options, error) {
	host := strings.TrimSpace(v.Get("DRAGONFLY_HOST"))
	if host == "" {
		return nil, errors.New("DRAGONFLY_HOST is not set")
	}
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = host[1 : len(host)-1]
	}
	if host == "" || strings.ContainsAny(host, "/@[]") || strings.IndexFunc(host, unicode.IsSpace) >= 0 ||
		(strings.Contains(host, ":") && net.ParseIP(host) == nil) {
		return nil, errors.New("DRAGONFLY_HOST must be a bare host name or IP address")
	}
	raw := strings.TrimSpace(v.Get("DRAGONFLY_PORT"))
	if raw == "" {
		raw = "6379"
	}
	port, err := strconv.ParseUint(raw, 10, 16)
	if err != nil || len(raw) > 5 || port == 0 {
		return nil, errors.New("DRAGONFLY_PORT must be a TCP port from 1 to 65535")
	}
	username := strings.TrimSpace(v.Get("DRAGONFLY_USERNAME"))
	password := v.Get("DRAGONFLY_PASSWORD")
	if password != "" && username == "" {
		username = "default"
	}
	opts := &redis.Options{
		Addr: net.JoinHostPort(host, strconv.Itoa(int(port))), Username: username, Password: password,
		Protocol: 2, MaxRetries: -1, ContextTimeoutEnabled: true,
	}
	if username != "" && password == "" {
		// go-redis omits AUTH when the password is empty.
		opts.OnConnect = func(ctx context.Context, c *redis.Conn) error {
			return c.AuthACL(ctx, username, "").Err()
		}
	}
	return opts, nil
}

func (p *redisProvider) Client(ctx context.Context, caller string) (*redis.Client, error) {
	if p.env.HasArg("--dry-run") {
		return nil, ErrDryRun
	}
	return p.client.get(ctx, func() (*redis.Client, error) {
		opts, err := RedisOptions(p.env.Vars)
		if err != nil {
			return nil, err
		}
		client := redis.NewClient(opts)
		if err := client.Ping(ctx).Err(); err != nil {
			_ = client.Close()
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, errors.New("Valkey connection failed")
		}
		startTelemetry(p.env)
		client.AddHook(cacheHook{env: p.env})
		p.env.Log.Info("Connected to the cache server (Valkey)", Fields{"caller": caller})
		return client, nil
	})
}

func (p *redisProvider) close(ctx context.Context) error {
	return p.client.shutdown(ctx, func(c *redis.Client) error { return c.Close() })
}
