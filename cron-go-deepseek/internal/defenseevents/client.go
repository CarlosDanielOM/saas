// Package defenseevents provides the platform-backed dependencies for the
// raid-history-v1 and follow-defense-v1 domain event handlers. It adapts the
// shared raids and defense feature packages without making the domain package
// import platform clients.
package defenseevents

import (
	"context"
	"errors"

	"dimacron/internal/defense"
	"dimacron/internal/domain"
	"dimacron/internal/platform"
	"dimacron/internal/raids"
)

const mongoCaller = "domain-events"

// Client implements domain.RaidHistoryDeps and domain.FollowDefenseDeps over
// the shared platform environment and feature packages.
type Client struct {
	env *platform.Env
}

// New builds the concrete domain-event dependencies over env. No I/O runs
// until a handler invokes a method.
func New(env *platform.Env) *Client {
	return &Client{env: env}
}

var (
	_ domain.RaidHistoryDeps   = (*Client)(nil)
	_ domain.FollowDefenseDeps = (*Client)(nil)
)

func (c *Client) requireEnv() error {
	if c == nil || c.env == nil {
		return errors.New("defense events: environment is not configured")
	}
	return nil
}

func (c *Client) requireMongo() error {
	if err := c.requireEnv(); err != nil {
		return err
	}
	if c.env.Mongo == nil {
		return errors.New("defense events: Mongo client is not configured")
	}
	return nil
}

// ApplyRaidHistoryEvent delegates to the shared raid analytics effect,
// preserving its validation, deterministic history identity, idempotent
// history insert and summary wakeup.
func (c *Client) ApplyRaidHistoryEvent(ctx context.Context, event domain.RaidHistoryEvent) error {
	if err := c.requireMongo(); err != nil {
		return err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return raids.ApplyRaidAnalyticsEvent(ctx, c.env, raidHistoryDocument(event))
}

// GetStreamer mirrors the production streamer lookup (users.accounts
// $elemMatch twitch/id) and propagates Mongo errors.
func (c *Client) GetStreamer(ctx context.Context, channelID string) (bool, error) {
	if err := c.requireMongo(); err != nil {
		return false, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	db, err := c.env.Mongo.Database(ctx, mongoCaller)
	if err != nil {
		return false, err
	}
	if db == nil {
		return false, errors.New("defense events: Mongo database is not available")
	}
	backend, err := defense.NewPlatformBackend(defense.StoreDependencies{
		Env:      c.env,
		Database: db,
	})
	if err != nil {
		return false, err
	}
	return backend.UserExists(ctx, channelID)
}

// ProcessFollow delegates to the real durable follow-defense detection path,
// including raid membership recording, completion receipt checks, state
// projection, baseline threshold reads and idempotent action enqueue.
func (c *Client) ProcessFollow(ctx context.Context, follow domain.FollowDefenseFollowPayload) error {
	if err := c.requireMongo(); err != nil {
		return err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	config, err := loadFollowDefenseConfig(c.env)
	if err != nil {
		return err
	}
	db, err := c.env.Mongo.Database(ctx, mongoCaller)
	if err != nil {
		return err
	}
	if db == nil {
		return errors.New("defense events: Mongo database is not available")
	}
	clock := platform.ClockOf(c.env)
	actions := newActionQueue(db, clock)
	baseline := &baselineProvider{env: c.env}
	backend, err := defense.NewPlatformBackend(defense.StoreDependencies{
		Env:                  c.env,
		Database:             db,
		Actions:              actions,
		Baseline:             baseline,
		FollowDataTTLSeconds: config.FollowDataTTLSeconds,
	})
	if err != nil {
		return err
	}
	service := defense.NewService(backend, actions, baseline, c.env.Log, clock, defense.ProcessingConfig{
		QueueBatchSize:         config.QueueBatchSize,
		FollowDataTTLSeconds:   config.FollowDataTTLSeconds,
		RecentRetentionSeconds: config.RecentRetentionSeconds,
	})
	return service.ProcessDurableFollowDefenseFollow(ctx, followPayloadFromDomain(follow))
}

// SetRaidMarker delegates to the shared raid-session marker effect, preserving
// session recording, durable marker fencing, state transitions, retention and
// configured carryover authorization.
func (c *Client) SetRaidMarker(ctx context.Context, marker domain.FollowDefenseRaidMarker) error {
	if err := c.requireMongo(); err != nil {
		return err
	}
	if c.env.Cache == nil {
		return errors.New("defense events: cache client is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return raids.ApplyRaidSessionMarker(ctx, c.env, raidMarkerFromDomain(marker))
}
