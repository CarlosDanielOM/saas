// Package streamevents wires the stream-timeline-v1, stream-analytics-v1 and
// stream-operations-v1 domain consumers to the shared stream feature logic.
// It is the concrete dependency layer (implementing the domain handler
// interfaces); it never imports the domain-events job package.
package streamevents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"

	"dimacron/internal/doc"
	"dimacron/internal/domain"
	"dimacron/internal/platform"
	"dimacron/internal/streams"
	"dimacron/internal/widgetfeed"
)

const callerName = "stream_analytics"

// eventRuntime is the small stream feature surface the Client needs. The
// production implementation wraps *streams.Service, *streams.Backend and the
// operations adapter; tests inject a pure fake.
type eventRuntime interface {
	ApplyTimeline(ctx context.Context, event streams.DomainEvent) error
	ApplyStreamAnalytics(ctx context.Context, event streams.DomainEvent) error
	ApplyStreamOperations(ctx context.Context, event streams.DomainEvent) error
	EnqueueOperationsReconciliation(ctx context.Context, channelID string) error
	ReconcileCurrentStreamOperations(ctx context.Context, channelID string, revision int64) error
	RecoverStreamOperationsReconciliations(ctx context.Context) error
}

// Client is the concrete dependency implementation for the three stream
// domain-event handlers. It builds its Mongo/cache/queue/growth dependencies
// lazily from the worker environment and performs no I/O in New.
type Client struct {
	env       *platform.Env
	growth    streams.GrowthRecorder
	publisher *widgetfeed.Publisher

	mu      sync.Mutex
	runtime eventRuntime
}

var (
	_ domain.StreamTimelineDeps   = (*Client)(nil)
	_ domain.StreamAnalyticsDeps  = (*Client)(nil)
	_ domain.StreamOperationsDeps = (*Client)(nil)
)

// New constructs a Client bound to env. It performs no network or database
// I/O; the first handler call resolves the lazy platform clients.
func New(env *platform.Env) *Client {
	client := &Client{env: env}
	if env != nil {
		client.growth = streams.NewGrowthRecorder(env)
		client.publisher = widgetfeed.NewEnvPublisher(env)
	}
	return client
}

// newClientWithRuntime is the isolated test seam: it constructs a Client with
// an injected runtime and no external connections.
func newClientWithRuntime(env *platform.Env, runtime eventRuntime) *Client {
	return &Client{env: env, runtime: runtime}
}

func (c *Client) runtimeFor(ctx context.Context) (eventRuntime, error) {
	if c == nil {
		return nil, errors.New("stream events client unavailable")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.runtime != nil {
		return c.runtime, nil
	}
	runtime, cacheReady, err := c.buildRuntime(ctx)
	if err != nil {
		return nil, err
	}
	if cacheReady {
		c.runtime = runtime
	}
	return runtime, nil
}

func (c *Client) buildRuntime(ctx context.Context) (eventRuntime, bool, error) {
	if c == nil || c.env == nil {
		return nil, false, errors.New("stream events environment unavailable")
	}
	if c.env.Mongo == nil {
		return nil, false, errors.New("stream events mongo unavailable")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	db, err := c.env.Mongo.Database(ctx, callerName)
	if err != nil {
		return nil, false, err
	}
	if db == nil {
		return nil, false, errors.New("stream events mongo unavailable")
	}
	var cache redis.UniversalClient
	if c.env.Cache != nil {
		client, cacheErr := c.env.Cache.Client(ctx, callerName)
		if cacheErr == nil && client != nil {
			cache = client
		}
	}
	backend := streams.NewBackend(c.env, db, cache)
	store := widgetRefreshStore{Store: backend, publisher: c.publisher}
	service := streams.NewService(streams.Deps{
		Store:                   store,
		Queues:                  backend,
		Growth:                  c.growth,
		Twitch:                  c.env.Twitch,
		Log:                     c.env.Log,
		Clock:                   envClock(c.env),
		CachedLiveBoardMaxAgeMs: streams.CachedLiveBoardMaxAgeMs(envVars(c.env)),
	})
	operations := &operationsBackend{Backend: backend, env: c.env}
	return &productionRuntime{
		env:        c.env,
		service:    service,
		operations: operations,
		backend:    backend,
	}, cache != nil, nil
}

type clockAdapter struct {
	clock platform.Clock
}

func (c clockAdapter) Now() time.Time {
	if c.clock != nil {
		return c.clock.Now()
	}
	return time.Now()
}

func (c clockAdapter) Sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		if ctx != nil {
			return ctx.Err()
		}
		return nil
	}
	if c.clock != nil {
		return c.clock.Sleep(ctx, d)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func envClock(env *platform.Env) streams.Clock {
	var clock platform.Clock
	if env != nil {
		clock = env.Clock
	}
	return clockAdapter{clock: clock}
}

func envVars(env *platform.Env) platform.Vars {
	if env != nil && env.Vars != nil {
		return env.Vars
	}
	return platform.OSVars{}
}

// widgetRefreshStore preserves the baseline fire-and-forget widget session
// refresh (widgetfeed requestWidgetSessionRefresh) instead of blocking stream
// analytics writes on the pub/sub publish.
type widgetRefreshStore struct {
	streams.Store
	publisher interface {
		RequestWidgetSessionRefresh(channel string)
	}
}

func (s widgetRefreshStore) PublishWidgetSessionRefresh(_ context.Context, channelID string) error {
	if s.publisher != nil {
		s.publisher.RequestWidgetSessionRefresh(channelID)
	}
	return nil
}

type productionRuntime struct {
	env        *platform.Env
	service    *streams.Service
	operations streams.OperationsDependencies
	backend    *streams.Backend
}

func (r *productionRuntime) ApplyTimeline(ctx context.Context, event streams.DomainEvent) error {
	return r.service.ApplyTimelineDomainEvent(ctx, event)
}

func (r *productionRuntime) ApplyStreamAnalytics(ctx context.Context, event streams.DomainEvent) error {
	return r.service.ApplyStreamAnalyticsDomainEvent(ctx, event)
}

func (r *productionRuntime) ApplyStreamOperations(ctx context.Context, event streams.DomainEvent) error {
	return streams.ApplyStreamOperationsDomainEvent(ctx, event, r.operations)
}

func (r *productionRuntime) EnqueueOperationsReconciliation(ctx context.Context, channelID string) error {
	if r.backend == nil {
		return errors.New("stream operations reconciliation store unavailable")
	}
	return r.backend.EnqueueReconciliation(ctx, channelID, r.operations.Now())
}

func (r *productionRuntime) ReconcileCurrentStreamOperations(ctx context.Context, channelID string, revision int64) error {
	return streams.ReconcileCurrentStreamOperations(ctx, channelID, revision, r.operations, func(ctx context.Context, channelID string) (bool, error) {
		return currentStreamIsLive(ctx, r.env, channelID)
	})
}

func (r *productionRuntime) RecoverStreamOperationsReconciliations(ctx context.Context) error {
	return streams.RecoverStreamOperationsReconciliations(ctx, r.backend, r.operations, func(ctx context.Context, channelID string) (bool, error) {
		return currentStreamIsLive(ctx, r.env, channelID)
	})
}

// ApplyTimelineDomainEvent implements domain.StreamTimelineDeps.
func (c *Client) ApplyTimelineDomainEvent(ctx context.Context, event domain.StreamEvent) error {
	ctx = handlerContext(ctx)
	runtime, err := c.runtimeFor(ctx)
	if err != nil {
		return err
	}
	return mapPrerequisiteError(runtime.ApplyTimeline(ctx, toStreamsEvent(event)))
}

// ApplyStreamAnalyticsDomainEvent implements domain.StreamAnalyticsDeps.
func (c *Client) ApplyStreamAnalyticsDomainEvent(ctx context.Context, event domain.StreamEvent) error {
	ctx = handlerContext(ctx)
	runtime, err := c.runtimeFor(ctx)
	if err != nil {
		return err
	}
	return mapPrerequisiteError(runtime.ApplyStreamAnalytics(ctx, toStreamsEvent(event)))
}

// ApplyStreamOperationsDomainEvent implements domain.StreamOperationsDeps.
func (c *Client) ApplyStreamOperationsDomainEvent(ctx context.Context, event domain.StreamEvent) error {
	ctx = handlerContext(ctx)
	runtime, err := c.runtimeFor(ctx)
	if err != nil {
		return err
	}
	return mapPrerequisiteError(runtime.ApplyStreamOperations(ctx, toStreamsEvent(event)))
}

// EnqueueStreamOperationsReconciliation exposes durable current-state
// reconciliation scheduling for authorization restoration callers.
func (c *Client) EnqueueStreamOperationsReconciliation(ctx context.Context, channelID string) error {
	ctx = handlerContext(ctx)
	runtime, err := c.runtimeFor(ctx)
	if err != nil {
		return err
	}
	return runtime.EnqueueOperationsReconciliation(ctx, channelID)
}

// ReconcileCurrentStreamOperations reconciles one channel's current stream
// state using durable per-step receipts.
func (c *Client) ReconcileCurrentStreamOperations(ctx context.Context, channelID string, revision int64) error {
	ctx = handlerContext(ctx)
	runtime, err := c.runtimeFor(ctx)
	if err != nil {
		return err
	}
	return runtime.ReconcileCurrentStreamOperations(ctx, channelID, revision)
}

// RecoverStreamOperationsReconciliations processes up to ten due
// authorization reconciliation requests.
func (c *Client) RecoverStreamOperationsReconciliations(ctx context.Context) error {
	ctx = handlerContext(ctx)
	runtime, err := c.runtimeFor(ctx)
	if err != nil {
		return err
	}
	return runtime.RecoverStreamOperationsReconciliations(ctx)
}

// Close flushes pending widget feed publishes and closes the growth recorder.
func (c *Client) Close(ctx context.Context) error {
	if c == nil {
		return nil
	}
	ctx = handlerContext(ctx)
	if c.publisher != nil {
		c.publisher.Flush()
	}
	if c.growth != nil {
		return c.growth.Close(ctx)
	}
	return nil
}

func handlerContext(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

func toStreamsEvent(event domain.StreamEvent) streams.DomainEvent {
	payload := map[string]any(event.Payload)
	if payload == nil {
		payload = map[string]any{}
	}
	metadata := map[string]any(event.Metadata)
	if metadata == nil {
		metadata = map[string]any{}
	}
	return streams.DomainEvent{
		ID:            event.ID,
		EventKey:      event.EventKey,
		Source:        event.Source,
		SourceEventID: event.SourceEventID,
		Type:          event.Type,
		Topic:         string(event.Topic),
		SchemaVersion: event.SchemaVersion,
		OwnerUserID:   event.OwnerUserID,
		ChannelID:     event.ChannelID,
		StreamID:      event.StreamID,
		OccurredAt:    event.OccurredAt,
		JournaledAt:   event.JournaledAt,
		Payload:       payload,
		Metadata:      metadata,
		ExpiresAt:     event.ExpiresAt,
	}
}

func mapPrerequisiteError(err error) error {
	if err == nil {
		return nil
	}
	var missing *streams.PrerequisiteMissingError
	if errors.As(err, &missing) {
		return &domain.PrerequisiteMissingError{Prerequisite: missing.PrerequisiteValue()}
	}
	return err
}

func currentStreamIsLive(ctx context.Context, env *platform.Env, channelID string) (bool, error) {
	if env == nil || env.Twitch == nil {
		return false, errors.New("Failed to get Twitch app token")
	}
	requestCtx, cancel := context.WithTimeout(handlerContext(ctx), 10*time.Second)
	defer cancel()
	query := url.Values{}
	query.Set("user_id", channelID)
	response, err := env.Twitch.Helix(requestCtx, platform.TwitchAuth{Kind: platform.TwitchAuthApp},
		http.MethodGet, "streams", query, nil)
	if err != nil {
		return false, errors.New("Failed to get Twitch app token")
	}
	if response.Status < 200 || response.Status >= 300 {
		return false, fmt.Errorf("Twitch streams lookup failed (%d)", response.Status)
	}
	var payload any
	if err := json.Unmarshal(response.Body, &payload); err != nil {
		return false, err
	}
	data := doc.Array(payload, "data")
	if data == nil {
		return false, errors.New("Invalid Twitch streams response")
	}
	return len(data) > 0, nil
}
