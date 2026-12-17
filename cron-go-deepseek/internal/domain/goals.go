package domain

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// GoalsDeps is the bounded dependency surface for the two goal consumers.
// internal/goals.Client implements it structurally, so the domain package
// never imports a feature package and the feature never imports this one.
type GoalsDeps interface {
	ApplyChannelGoalEvent(
		ctx context.Context,
		source, channelID, eventKey, eventType, originalEventType string,
		occurredAt, journaledAt, expiresAt time.Time,
		eventPayload any,
	) error
	ApplyCustomGoalEvent(
		ctx context.Context,
		source, eventType, topic, channelID, eventKey string,
		occurredAt, journaledAt, expiresAt time.Time,
		payload bson.M,
	) error
}

type channelGoalsHandler struct {
	deps GoalsDeps
}

// NewChannelGoalsHandler ports the channel-goals-v1 consumer handler from
// goals/service.ts applyGoalEvent.
func NewChannelGoalsHandler(deps GoalsDeps) Handler {
	return &channelGoalsHandler{deps: deps}
}

func (h *channelGoalsHandler) Handle(ctx context.Context, event Envelope) error {
	if event.Source != "twitch-eventsub" || event.Topic != TopicChannel || event.SchemaVersion != 1 || event.ChannelID == "" {
		return nil
	}
	switch event.Type {
	case "channel.follow.received", "channel.subscription.received", "channel.subscription.gifted", "channel.bits.received":
	default:
		return nil
	}
	if h == nil || h.deps == nil {
		return nil
	}
	var rawEvent any
	if event.Payload != nil {
		rawEvent = event.Payload["event"]
	}
	return h.deps.ApplyChannelGoalEvent(
		ctx,
		event.Source,
		event.ChannelID,
		event.EventKey,
		event.Type,
		goalsMetadataString(event.Metadata, "originalEventType"),
		event.OccurredAt,
		event.JournaledAt,
		event.ExpiresAt,
		rawEvent,
	)
}

type goalCustomContributionsHandler struct {
	deps GoalsDeps
}

// NewGoalCustomContributionsHandler ports the goal-custom-contributions-v1
// consumer handler from goals/service.ts applyCustomGoalEvent.
func NewGoalCustomContributionsHandler(deps GoalsDeps) Handler {
	return &goalCustomContributionsHandler{deps: deps}
}

func (h *goalCustomContributionsHandler) Handle(ctx context.Context, event Envelope) error {
	if event.Source != "goals-custom" || event.Type != "goal.item.added" || event.Topic != TopicDomain ||
		event.SchemaVersion != 1 || event.ChannelID == "" {
		return nil
	}
	if h == nil || h.deps == nil {
		return nil
	}
	return h.deps.ApplyCustomGoalEvent(
		ctx,
		event.Source,
		event.Type,
		string(event.Topic),
		event.ChannelID,
		event.EventKey,
		event.OccurredAt,
		event.JournaledAt,
		event.ExpiresAt,
		event.Payload,
	)
}

func goalsMetadataString(metadata bson.M, key string) string {
	if metadata == nil {
		return ""
	}
	value, ok := metadata[key]
	if !ok || value == nil {
		return ""
	}
	// Baseline: String(event.metadata.originalEventType ?? '').
	return chatJSString(value)
}
