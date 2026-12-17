// Package widgetfeed publishes custom widget feed messages and session
// refresh requests to the API's `widget-feed` Redis pub/sub channel. It ports
// dimabot/src/widget_feed/session-refresh.ts, widget_feed/types.ts and the duel
// event side of widget_feed/bot-events.ts.
package widgetfeed

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"dimacron/internal/platform"
)

// WidgetFeedChannel is the Redis pub/sub channel consumed by the API.
const WidgetFeedChannel = "widget-feed"

// PublishTimeout caps one fire-and-forget publish the same way the baseline
// races its publish promise against a two-second timer.
const PublishTimeout = 2 * time.Second

// Transport performs the actual pub/sub publish with a context deadline.
type Transport interface {
	Publish(ctx context.Context, channel, message string) error
}

// Publisher sends widget feed messages without blocking callers and tracks
// pending sends so a worker can flush them before exiting.
type Publisher struct {
	transport Transport
	clock     platform.Clock
	log       platform.Logger
	worker    string
	timeout   time.Duration

	mu      sync.Mutex
	pending map[uint64]chan struct{}
	nextID  uint64
}

// NewPublisher creates a Publisher over a bounded Transport. clock and log may
// be nil; defaults are the real wall clock and no logging.
func NewPublisher(transport Transport, clock platform.Clock, log platform.Logger) *Publisher {
	if clock == nil {
		clock = platform.RealClock{}
	}
	return &Publisher{
		transport: transport,
		clock:     clock,
		log:       log,
		worker:    "widget-feed",
		timeout:   PublishTimeout,
		pending:   make(map[uint64]chan struct{}),
	}
}

// NewEnvPublisher creates the widget feed publisher bound to one worker Env.
// The cache client is acquired lazily on the first publish with the caller
// name used by PubSubManager.init in the baseline.
func NewEnvPublisher(env *platform.Env) *Publisher {
	clock := platform.Clock(platform.RealClock{})
	var log platform.Logger
	if env != nil {
		if env.Clock != nil {
			clock = env.Clock
		}
		log = env.Log
	}
	return NewPublisher(cacheTransport{env: env}, clock, log)
}

type cacheTransport struct {
	env *platform.Env
}

func (t cacheTransport) Publish(ctx context.Context, channel, message string) error {
	if t.env == nil || t.env.Cache == nil {
		return errors.New("widget feed cache client is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	client, err := t.env.Cache.Client(ctx, "PubSubManager:init")
	if err != nil {
		return err
	}
	if client == nil {
		return errors.New("widget feed cache client is nil")
	}
	return client.Publish(ctx, channel, message).Err()
}

type wireMessage struct {
	Channel   string `json:"channel"`
	Type      string `json:"type"`
	Data      any    `json:"data"`
	Timestamp int64  `json:"timestamp"`
}

func marshalJSONNoEscape(value any) ([]byte, error) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	out := buffer.Bytes()
	if len(out) > 0 && out[len(out)-1] == '\n' {
		out = out[:len(out)-1]
	}
	return append([]byte(nil), out...), nil
}

// PublishToWidgets sends one `{channel,type,data,timestamp}` message on
// `widget-feed`. Fire and forget: callers are never blocked, publish errors
// are logged and swallowed, and each send is capped at PublishTimeout.
func (p *Publisher) PublishToWidgets(channel, kind string, data any) {
	if p == nil || p.transport == nil {
		return
	}
	message := wireMessage{
		Channel:   channel,
		Type:      kind,
		Data:      data,
		Timestamp: p.clock.Now().UnixMilli(),
	}
	encoded, err := marshalJSONNoEscape(message)
	if err != nil {
		p.logPublishError(channel, err)
		return
	}

	done := make(chan struct{})
	p.mu.Lock()
	p.nextID++
	id := p.nextID
	p.pending[id] = done
	p.mu.Unlock()

	go p.deliver(id, channel, string(encoded), done)
}

func (p *Publisher) deliver(id uint64, channel, message string, done chan struct{}) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	result := make(chan error, 1)
	go func() {
		result <- p.transport.Publish(ctx, WidgetFeedChannel, message)
	}()

	var publishErr error
	select {
	case publishErr = <-result:
	case <-p.clock.After(p.timeout):
		cancel()
		publishErr = context.DeadlineExceeded
	}
	if publishErr != nil {
		p.logPublishError(channel, publishErr)
	}

	p.mu.Lock()
	delete(p.pending, id)
	close(done)
	p.mu.Unlock()
}

func (p *Publisher) logPublishError(channel string, err error) {
	if p == nil || p.log == nil || err == nil {
		return
	}
	_ = p.log.Log(context.Background(), platform.LogLevelError, p.worker, "PubSubManager.publish", map[string]any{
		"function": "PubSubManager.publish",
		"channel":  channel,
		"error":    err.Error(),
	}, platform.LogOptions{Destination: platform.LogDestinationBoth})
}

// Flush waits for the widget messages that are pending at call time. Every
// message has its own timeout, so the wait is bounded as in the baseline.
func (p *Publisher) Flush() {
	if p == nil {
		return
	}
	p.mu.Lock()
	waiting := make([]chan struct{}, 0, len(p.pending))
	for _, done := range p.pending {
		waiting = append(waiting, done)
	}
	p.mu.Unlock()
	for _, done := range waiting {
		<-done
	}
}

// RequestWidgetSessionRefresh asks the API to send fresh session and goal
// state to the channel's custom widgets.
func (p *Publisher) RequestWidgetSessionRefresh(channel string) {
	p.PublishToWidgets(channel, "session.refresh", struct{}{})
}
