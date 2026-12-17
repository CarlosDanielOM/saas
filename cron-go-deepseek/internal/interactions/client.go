// Package interactions ports the reusable overlay interactions model and
// persistence from dimabot/src/overlays/{interactions,interaction-model,live-events-model}.ts.
// It backs the overlay-interactions-v1 domain consumer and the API snapshot
// helpers without importing any job package or Node runtime.
package interactions

import (
	"context"
	"errors"
	"sync"
	"time"

	"dimacron/internal/domain"
	"dimacron/internal/goals"
	"dimacron/internal/platform"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// twitchGoalApplier is the shared goals feature dependency for Twitch Creator
// Goal notifications. internal/goals.Client implements it; tests inject a fake.
type twitchGoalApplier interface {
	ApplyTwitchGoalEvent(ctx context.Context, channelID, subscriptionType string, raw map[string]any, at, receipt string) error
}

// Client implements domain.OverlayInteractionsDeps over the shared platform
// environment. Construction performs no I/O.
type Client struct {
	env      *platform.Env
	store    documentStore
	twitch   platform.Twitch
	goals    twitchGoalApplier
	clock    platform.Clock
	hypeMs   time.Duration
	resyncMu sync.Mutex
	hype     map[string]*resyncEntry
	live     map[string]*resyncEntry
}

var _ domain.OverlayInteractionsDeps = (*Client)(nil)

// New builds the lazy overlay interactions dependency for env.
func New(env *platform.Env) *Client {
	client := &Client{
		env:    env,
		store:  newMongoStore(env),
		hypeMs: parseHypeResyncDuration(env),
		goals:  goals.New(env),
	}
	if env != nil {
		client.twitch = env.Twitch
		client.clock = env.Clock
	}
	return client
}

func (c *Client) now() time.Time {
	if c != nil {
		if c.clock != nil {
			return c.clock.Now()
		}
		if c.env != nil && c.env.Clock != nil {
			return c.env.Clock.Now()
		}
	}
	return time.Now()
}

func (c *Client) requireStore() error {
	if c == nil {
		return errors.New("interactions: client is not configured")
	}
	if c.store == nil {
		return errors.New("interactions: store is not configured")
	}
	return nil
}

// ApplyOverlayInteractionEvent mirrors applyInteractionEvent from
// overlays/interactions.ts: hype trains, Twitch goals, ad breaks and
// poll/prediction interactions each dispatch to their baseline reducer and
// persistence document. Provider/persistence errors propagate to delivery
// retry handling.
func (c *Client) ApplyOverlayInteractionEvent(ctx context.Context, event domain.OverlayInteractionEvent) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if c == nil {
		return errors.New("interactions: client is not configured")
	}
	if event.ChannelID == "" {
		return nil
	}
	if err := c.requireStore(); err != nil {
		return err
	}
	raw := map[string]any(event.Event)
	if raw == nil {
		raw = map[string]any{}
	}
	eventType := event.SubscriptionType
	timestamp := event.Timestamp
	receipt := event.SourceEventID

	if _, ok := HypeTrainEventTypes[eventType]; ok {
		train, err := ParseHypeTrain(eventType, raw, timestamp)
		if err != nil {
			return err
		}
		id := event.ChannelID + ":hypetrain"
		return saveLiveState(ctx, c, id, decodeStoredHypeTrain, encodeStoredHypeTrain,
			func(current *StoredHypeTrain) (*StoredHypeTrain, error) {
				return ReduceHypeTrain(current, train, timestamp, receipt), nil
			}, nil)
	}
	if isTwitchGoalEventType(eventType) {
		if c.goals == nil {
			return errors.New("interactions: Twitch goals dependency is not configured")
		}
		return c.goals.ApplyTwitchGoalEvent(ctx, event.ChannelID, eventType, raw, timestamp, receipt)
	}
	if eventType == "channel.ad_break.begin" {
		ad, err := ParseAdBreak(raw)
		if err != nil {
			return err
		}
		id := event.ChannelID + ":adbreak"
		return saveLiveState(ctx, c, id, decodeStoredAdBreak, encodeStoredAdBreak,
			func(current *StoredAdBreak) (*StoredAdBreak, error) {
				return ReduceAdBreak(current, ad, timestamp, receipt), nil
			}, nil)
	}
	state, err := ParseInteraction(eventType, raw, timestamp, receipt)
	if err != nil {
		return err
	}
	return c.saveInteraction(ctx, event.ChannelID, *state)
}

func isTwitchGoalEventType(eventType string) bool {
	switch eventType {
	case "channel.goal.begin", "channel.goal.progress", "channel.goal.end":
		return true
	}
	return false
}

func saveLiveState[T any](
	ctx context.Context,
	client *Client,
	id string,
	decode func(bson.M) *T,
	encode func(*T) bson.M,
	reduce func(*T) (*T, error),
	expected *int,
) error {
	if err := client.requireStore(); err != nil {
		return err
	}
	for attempt := 0; attempt < 12; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		row, err := client.store.Load(ctx, id)
		if err != nil {
			return err
		}
		oldRevision := 0
		var current *T
		if row != nil {
			oldRevision = row.Revision
			if row.State != nil {
				current = decode(row.State)
			}
		}
		if expected != nil && oldRevision != *expected {
			return nil
		}
		next, err := reduce(current)
		if err != nil {
			return err
		}
		if next == nil {
			return nil
		}
		encoded := encode(next)
		if row == nil {
			err := client.store.Create(ctx, id, 1, encoded)
			if err == nil {
				return nil
			}
			if errors.Is(err, errDuplicateKey) {
				continue
			}
			return err
		}
		updated, err := client.store.Update(ctx, id, oldRevision, oldRevision+1, encoded)
		if err != nil {
			return err
		}
		if updated {
			return nil
		}
		if expected != nil {
			return nil
		}
	}
	return errors.New("Concurrent live state update; retry delivery")
}

func (c *Client) saveInteraction(ctx context.Context, channel string, incoming InteractionState) error {
	if err := c.requireStore(); err != nil {
		return err
	}
	id := channel + ":" + string(incoming.Kind)
	for attempt := 0; attempt < 12; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		row, err := c.store.Load(ctx, id)
		if err != nil {
			return err
		}
		var current *InteractionState
		if row != nil && row.State != nil {
			current = decodeInteractionState(row.State)
		}
		next := ReduceInteraction(current, incoming)
		if next == nil {
			return nil
		}
		encoded := encodeInteractionState(next)
		if row == nil {
			err := c.store.Create(ctx, id, next.Revision, encoded)
			if err == nil {
				return nil
			}
			if errors.Is(err, errDuplicateKey) {
				continue
			}
			return err
		}
		updated, err := c.store.Update(ctx, id, row.Revision, next.Revision, encoded)
		if err != nil {
			return err
		}
		if updated {
			return nil
		}
	}
	return errors.New("Concurrent interaction update; retry delivery")
}
