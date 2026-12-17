package domainevents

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

// WakeupChannel is the PUB/SUB hint channel. Hints are best-effort and never a
// durable queue.
const WakeupChannel = "domain-events:wakeup:v1"

const (
	defaultWakeupTimeout = 500 * time.Millisecond
	defaultWakeupRetry   = time.Second
	defaultWakeupIdle    = 30 * time.Second
)

// WakeupClient is the dedicated hint connection contract. Each instance is
// destroyed on failure so pending commands are flushed rather than raced.
type WakeupClient interface {
	OnError(handler func())
	Connect(ctx context.Context) error
	Publish(ctx context.Context, channel, message string) error
	Subscribe(ctx context.Context, channel string, listener func()) error
	Destroy()
}

// WakeupOptions configures the bounded wakeup controller. Tests inject
// CreateClient, Schedule and NewTimer to run fully offline.
type WakeupOptions struct {
	OnWake       func()
	CreateClient func() (WakeupClient, error)
	Timeout      time.Duration
	Retry        time.Duration
	Idle         time.Duration
	Enabled      func() bool
	Schedule     func(func())
	NewTimer     func(time.Duration, func()) func()
}

// DomainEventWakeups mirrors the TypeScript hints-only state machine: one
// connection, one in-flight command, one pending bit and one coalesced retry.
type DomainEventWakeups struct {
	mu        sync.Mutex
	options   WakeupOptions
	timeout   time.Duration
	retry     time.Duration
	idle      time.Duration
	stopped   bool
	listening bool
	ready     bool
	busy      bool
	pending   bool
	retryOn   bool
	scheduled bool
	client    WakeupClient

	deadlineStop func()
	idleStop     func()
	retryStop    func()
}

// NewWakeups returns a stopped controller ready for Start/Publish.
func NewWakeups(options WakeupOptions) *DomainEventWakeups {
	if options.Timeout <= 0 {
		options.Timeout = defaultWakeupTimeout
	}
	if options.Retry <= 0 {
		options.Retry = defaultWakeupRetry
	}
	if options.Idle <= 0 {
		options.Idle = defaultWakeupIdle
	}
	if options.Schedule == nil {
		options.Schedule = func(fn func()) { go fn() }
	}
	if options.NewTimer == nil {
		options.NewTimer = func(d time.Duration, fn func()) func() {
			timer := time.AfterFunc(d, fn)
			return func() { timer.Stop() }
		}
	}
	return &DomainEventWakeups{
		options: options,
		timeout: options.Timeout,
		retry:   options.Retry,
		idle:    options.Idle,
	}
}

func (w *DomainEventWakeups) enabled() bool {
	if w.options.Enabled == nil {
		return true
	}
	return w.options.Enabled()
}

// Start begins the subscriber role. Startup never performs Redis I/O on the
// caller stack.
func (w *DomainEventWakeups) Start() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopped || !w.enabled() || w.options.OnWake == nil {
		return
	}
	w.listening = true
	w.scheduleLocked()
}

// Publish marks one pending hint bit; cold client creation is deferred and
// coalesced outside the producer acknowledgement path.
func (w *DomainEventWakeups) Publish() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopped || !w.enabled() || w.retryOn || w.options.OnWake != nil {
		return
	}
	w.pending = true
	if w.idleStop != nil {
		w.idleStop()
		w.idleStop = nil
	}
	w.scheduleLocked()
}

func (w *DomainEventWakeups) scheduleLocked() {
	if w.scheduled || w.stopped || w.retryOn || w.busy {
		return
	}
	w.scheduled = true
	schedule := w.options.Schedule
	schedule(func() {
		w.mu.Lock()
		w.scheduled = false
		w.mu.Unlock()
		w.pump()
	})
}

func (w *DomainEventWakeups) createClient() (client WakeupClient, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("wakeup client creation failed: %v", recovered)
		}
	}()
	if w.options.CreateClient == nil {
		return nil, errors.New("wakeup client factory is not configured")
	}
	return w.options.CreateClient()
}

func (w *DomainEventWakeups) pump() {
	w.mu.Lock()
	if w.stopped || w.busy || w.retryOn {
		w.mu.Unlock()
		return
	}
	if w.client == nil {
		client, err := w.createClient()
		if err != nil || client == nil {
			w.mu.Unlock()
			w.failedNoClient()
			return
		}
		w.client = client
		w.ready = false
		client.OnError(func() { w.clientError(client) })
		w.startRunLocked(client, func(ctx context.Context) error {
			return client.Connect(ctx)
		}, func() {
			w.ready = true
			if w.listening {
				w.startRunLocked(client, func(ctx context.Context) error {
					return client.Subscribe(ctx, WakeupChannel, func() {
						w.hint(client)
					})
				}, func() {})
			} else {
				w.scheduleLocked()
			}
		})
		w.mu.Unlock()
		return
	}
	client := w.client
	if w.ready && w.pending {
		w.pending = false
		w.startRunLocked(client, func(ctx context.Context) error {
			return client.Publish(ctx, WakeupChannel, "1")
		}, func() {
			if w.pending {
				w.scheduleLocked()
			} else {
				w.idleStop = w.options.NewTimer(w.idle, func() { w.idleFire(client) })
			}
		})
	}
	w.mu.Unlock()
}

func (w *DomainEventWakeups) startRunLocked(client WakeupClient, op func(context.Context) error, done func()) {
	w.busy = true
	w.deadlineStop = w.options.NewTimer(w.timeout, func() { w.deadlineFire(client) })
	go func() {
		var err error
		func() {
			defer func() {
				if recovered := recover(); recovered != nil {
					err = fmt.Errorf("wakeup operation failed: %v", recovered)
				}
			}()
			ctx, cancel := context.WithTimeout(context.Background(), w.timeout)
			defer cancel()
			err = op(ctx)
		}()
		w.completeRun(client, err, done)
	}()
}

func (w *DomainEventWakeups) completeRun(client WakeupClient, err error, done func()) {
	w.mu.Lock()
	if w.client != client {
		w.mu.Unlock()
		safeDestroy(client)
		return
	}
	if w.deadlineStop != nil {
		w.deadlineStop()
		w.deadlineStop = nil
	}
	w.busy = false
	if err != nil {
		old := w.resetLocked()
		w.scheduleRetryLocked()
		w.mu.Unlock()
		safeDestroy(old)
		return
	}
	done()
	w.mu.Unlock()
}

func (w *DomainEventWakeups) deadlineFire(client WakeupClient) {
	w.mu.Lock()
	if w.stopped || w.client != client {
		w.mu.Unlock()
		return
	}
	w.deadlineStop = nil
	old := w.resetLocked()
	w.scheduleRetryLocked()
	w.mu.Unlock()
	safeDestroy(old)
}

func (w *DomainEventWakeups) idleFire(client WakeupClient) {
	w.mu.Lock()
	if w.stopped || w.client != client {
		w.mu.Unlock()
		return
	}
	w.idleStop = nil
	old := w.resetLocked()
	w.mu.Unlock()
	safeDestroy(old)
}

func (w *DomainEventWakeups) hint(client WakeupClient) {
	w.mu.Lock()
	if w.client != client || w.stopped {
		w.mu.Unlock()
		return
	}
	onWake := w.options.OnWake
	w.mu.Unlock()
	if onWake != nil {
		onWake()
	}
}

func (w *DomainEventWakeups) clientError(client WakeupClient) {
	w.mu.Lock()
	if w.stopped || w.client != client {
		w.mu.Unlock()
		return
	}
	old := w.resetLocked()
	w.scheduleRetryLocked()
	w.mu.Unlock()
	safeDestroy(old)
}

func (w *DomainEventWakeups) resetLocked() WakeupClient {
	if w.deadlineStop != nil {
		w.deadlineStop()
		w.deadlineStop = nil
	}
	if w.idleStop != nil {
		w.idleStop()
		w.idleStop = nil
	}
	client := w.client
	w.client = nil
	w.ready = false
	w.busy = false
	w.pending = false
	return client
}

func (w *DomainEventWakeups) scheduleRetryLocked() {
	if w.stopped || w.retryOn {
		return
	}
	w.retryOn = true
	w.retryStop = w.options.NewTimer(w.retry, func() {
		w.mu.Lock()
		w.retryOn = false
		w.retryStop = nil
		if w.listening {
			w.scheduleLocked()
		}
		w.mu.Unlock()
	})
}

func (w *DomainEventWakeups) failedNoClient() {
	w.mu.Lock()
	if w.stopped {
		w.mu.Unlock()
		return
	}
	old := w.resetLocked()
	w.scheduleRetryLocked()
	w.mu.Unlock()
	safeDestroy(old)
}

func safeDestroy(client WakeupClient) {
	if client == nil {
		return
	}
	defer func() { _ = recover() }()
	client.Destroy()
}

// Stop cancels timers, destroys the dedicated connection and ignores late
// callbacks.
func (w *DomainEventWakeups) Stop() {
	w.mu.Lock()
	if w.stopped {
		w.mu.Unlock()
		return
	}
	w.stopped = true
	if w.deadlineStop != nil {
		w.deadlineStop()
		w.deadlineStop = nil
	}
	if w.idleStop != nil {
		w.idleStop()
		w.idleStop = nil
	}
	if w.retryStop != nil {
		w.retryStop()
		w.retryStop = nil
	}
	w.retryOn = false
	w.listening = false
	w.scheduled = false
	old := w.client
	w.client = nil
	w.ready = false
	w.busy = false
	w.pending = false
	w.mu.Unlock()
	safeDestroy(old)
}

// NewRedisWakeupClient builds the production dedicated hint connection from
// the shared DRAGONFLY_* variables. It performs no I/O until Connect.
func NewRedisWakeupClient(env *platform.Env, timeout time.Duration) (WakeupClient, error) {
	if timeout <= 0 {
		timeout = defaultWakeupTimeout
	}
	vars := platform.Vars(platform.OSVars{})
	if env != nil && env.Vars != nil {
		vars = env.Vars
	}
	opts, err := wakeupRedisOptions(vars, timeout)
	if err != nil {
		return nil, err
	}
	return &redisWakeupClient{options: opts}, nil
}

func wakeupRedisOptions(vars platform.Vars, timeout time.Duration) (*redis.Options, error) {
	host := strings.TrimSpace(vars.Get("DRAGONFLY_HOST"))
	if host == "" {
		return nil, errors.New("DRAGONFLY_HOST is not set; point it at the cache server (Valkey) host")
	}
	if !validWakeupHost(host) {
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
		Addr:       net.JoinHostPort(normalizeWakeupHost(host), strconv.Itoa(port)),
		Protocol:   2,
		MaxRetries: -1,
		Dialer:     &net.Dialer{Timeout: timeout},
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

func validWakeupHost(host string) bool {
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

func normalizeWakeupHost(host string) string {
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		return host[1 : len(host)-1]
	}
	return host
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
