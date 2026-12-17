package domainevents

import (
	"context"
	"errors"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"dimacron/internal/platform"

	"github.com/redis/go-redis/v9"
)

// NewRedisWakeupClient builds the production dedicated hint connection from
// the shared DRAGONFLY_* variables. It performs no I/O until Connect.
func NewRedisWakeupClient(env *platform.Env, timeout time.Duration) (WakeupClient, error) {
	if timeout <= 0 {
		timeout = defaultWakeupTimeout
	}
	opts, err := wakeupRedisOptions(platform.VarsOf(env), timeout)
	if err != nil {
		return nil, err
	}
	return &redisWakeupClient{options: opts}, nil
}

func wakeupRedisOptions(vars platform.Vars, timeout time.Duration) (*redis.Options, error) {
	if timeout <= 0 {
		timeout = defaultWakeupTimeout
	}
	if vars == nil {
		vars = platform.OSVars{}
	}
	host := strings.TrimSpace(vars.Get("DRAGONFLY_HOST"))
	if host == "" {
		return nil, errors.New("DRAGONFLY_HOST is not set; point it at the cache server (Valkey) host")
	}
	if !platform.ValidBareHost(host) {
		return nil, errors.New("DRAGONFLY_HOST must be a bare host name or IP address; put the port in DRAGONFLY_PORT")
	}
	rawPort := strings.TrimSpace(vars.Get("DRAGONFLY_PORT"))
	if rawPort == "" {
		rawPort = "6379"
	}
	port, err := strconv.Atoi(rawPort)
	if err != nil || port < 1 || port > 65535 || strings.TrimSpace(rawPort) != rawPort {
		return nil, errors.New("DRAGONFLY_PORT must be a TCP port from 1 to 65535")
	}
	username := strings.TrimSpace(vars.Get("DRAGONFLY_USERNAME"))
	password := vars.Get("DRAGONFLY_PASSWORD")
	opts := &redis.Options{
		Addr:       net.JoinHostPort(platform.NormalizeBareHost(host), strconv.Itoa(port)),
		Protocol:   2,
		MaxRetries: -1,
		Dialer:     (&net.Dialer{Timeout: timeout}).DialContext,
		// No fixed socket timeout: the controller bounds connect, publish and
		// subscribe commands with a 500 ms context while a subscriber's
		// background receive must be able to wait without timing out.
		ReadTimeout:           -1,
		WriteTimeout:          -1,
		ContextTimeoutEnabled: true,
		PoolSize:              1,
	}
	if password != "" {
		if username != "" {
			opts.Username = username
		} else {
			opts.Username = "default"
		}
		opts.Password = password
	} else if username != "" {
		opts.Username = username
		user := username
		opts.OnConnect = func(ctx context.Context, conn *redis.Conn) error {
			return conn.AuthACL(ctx, user, "").Err()
		}
	}
	return opts, nil
}

type redisWakeupClient struct {
	mu        sync.Mutex
	options   *redis.Options
	client    *redis.Client
	pubsub    *redis.PubSub
	onError   func()
	destroyed bool
	closeOnce sync.Once
}

func (c *redisWakeupClient) OnError(handler func()) {
	c.mu.Lock()
	c.onError = handler
	c.mu.Unlock()
}

func (c *redisWakeupClient) isDestroyed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.destroyed
}

func (c *redisWakeupClient) errorHandler() func() {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.onError
}

func (c *redisWakeupClient) Connect(ctx context.Context) error {
	c.mu.Lock()
	if c.destroyed {
		c.mu.Unlock()
		return errors.New("wakeup client is closed")
	}
	if c.client == nil {
		c.client = redis.NewClient(c.options)
	}
	client := c.client
	c.mu.Unlock()
	if err := client.Ping(ctx).Err(); err != nil {
		return err
	}
	return nil
}

func (c *redisWakeupClient) Publish(ctx context.Context, channel, message string) error {
	c.mu.Lock()
	client := c.client
	destroyed := c.destroyed
	c.mu.Unlock()
	if destroyed || client == nil {
		return errors.New("wakeup client is not connected")
	}
	return client.Publish(ctx, channel, message).Err()
}

func (c *redisWakeupClient) Subscribe(ctx context.Context, channel string, listener func()) error {
	c.mu.Lock()
	client := c.client
	destroyed := c.destroyed
	c.mu.Unlock()
	if destroyed || client == nil {
		return errors.New("wakeup client is not connected")
	}
	pubsub := client.Subscribe(ctx)
	if err := pubsub.Subscribe(ctx, channel); err != nil {
		_ = pubsub.Close()
		return err
	}
	if _, err := pubsub.Receive(ctx); err != nil {
		_ = pubsub.Close()
		return err
	}
	c.mu.Lock()
	if c.destroyed {
		c.mu.Unlock()
		_ = pubsub.Close()
		return errors.New("wakeup client is closed")
	}
	c.pubsub = pubsub
	c.mu.Unlock()
	go func() {
		for {
			message, err := pubsub.ReceiveMessage(context.Background())
			if err != nil {
				if !c.isDestroyed() {
					if handler := c.errorHandler(); handler != nil {
						handler()
					}
				}
				return
			}
			if message != nil && message.Channel == channel && listener != nil {
				listener()
			}
		}
	}()
	return nil
}

func (c *redisWakeupClient) Destroy() {
	c.closeOnce.Do(func() {
		c.mu.Lock()
		c.destroyed = true
		pubsub := c.pubsub
		client := c.client
		c.pubsub = nil
		c.client = nil
		c.mu.Unlock()
		if pubsub != nil {
			_ = pubsub.Close()
		}
		if client != nil {
			_ = client.Close()
		}
	})
}
