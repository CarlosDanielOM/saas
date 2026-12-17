package domain

import (
	"context"
	"errors"

	"dimacron/internal/doc"
	"dimacron/internal/wire"
)

const (
	// OverlayInteractionsConsumer is the registry consumer ID for the
	// overlay-interactions-v1 projection.
	OverlayInteractionsConsumer = "overlay-interactions-v1"
	// OverlayInteractionMaxAgeMs is the 24-hour maximum event age from
	// domain_event_consumers.ts; older deliveries are skipped by the engine.
	OverlayInteractionMaxAgeMs int64 = 86_400_000
	// OverlayInteractionsAdminReplay mirrors adminReplay: false.
	OverlayInteractionsAdminReplay = false
)

// OverlayInteractionEvent is the handler-to-effect view of one journaled
// Twitch interaction, hype-train, ad-break or Twitch-goal notification. The
// handler owns the envelope guards and extraction of the EventSub payload and
// occurrence timestamp; the interactions feature package owns parsing,
// ordering, persistence and widget session refreshes.
type OverlayInteractionEvent struct {
	ChannelID        string
	SourceEventID    string
	SubscriptionType string
	Timestamp        string
	Event            map[string]any
}

// OverlayInteractionsDeps is the single effect needed by
// overlay-interactions-v1. internal/interactions.Client implements it
// structurally; the domain package never imports that feature package.
type OverlayInteractionsDeps interface {
	ApplyOverlayInteractionEvent(ctx context.Context, event OverlayInteractionEvent) error
}

type overlayInteractionsHandler struct {
	deps OverlayInteractionsDeps
}

// NewOverlayInteractionsHandler ports the overlay-interactions-v1 consumer
// handler from domain_event_consumers.ts -> overlays/interactions.ts
// applyInteractionEvent.
func NewOverlayInteractionsHandler(deps OverlayInteractionsDeps) Handler {
	return &overlayInteractionsHandler{deps: deps}
}

// OverlayInteractionsPolicy returns the registry policy for the consumer:
// channel schema version 1, 24-hour maximum event age and no admin replay.
func OverlayInteractionsPolicy() DeliveryPolicy {
	return DeliveryPolicy{
		Consumer:       OverlayInteractionsConsumer,
		SchemaVersions: []int{1},
		AdminReplay:    OverlayInteractionsAdminReplay,
		MaxEventAgeMs:  MaxAge(OverlayInteractionMaxAgeMs),
	}
}

func isOverlayInteractionCanonicalType(eventType string) bool {
	for _, canonical := range InteractionEventTypes {
		if canonical == eventType {
			return true
		}
	}
	for _, canonical := range HypeTrainEventTypes {
		if canonical == eventType {
			return true
		}
	}
	for _, canonical := range AdBreakEventTypes {
		if canonical == eventType {
			return true
		}
	}
	for _, canonical := range TwitchGoalEventTypes {
		if canonical == eventType {
			return true
		}
	}
	return false
}

// Handle preserves the baseline guards from applyInteractionEvent and the
// consumer registry: only channel schema-version-1 production Twitch EventSub
// events for the canonical interaction/live-state types are delegated. The
// test source, other sources, missing channel identities and unrelated types
// return nil. Payload extraction rejects malformed events before any I/O;
// parsing, deduplication, persistence and refresh errors propagate unchanged.
func (h *overlayInteractionsHandler) Handle(ctx context.Context, event Envelope) error {
	if event.Topic != TopicChannel || event.SchemaVersion != 1 ||
		event.Source != "twitch-eventsub" || event.ChannelID == "" ||
		!isOverlayInteractionCanonicalType(event.Type) {
		return nil
	}
	if h == nil || h.deps == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	converted, err := OverlayInteractionEventFromEnvelope(event)
	if err != nil {
		return err
	}
	return h.deps.ApplyOverlayInteractionEvent(ctx, converted)
}

// OverlayInteractionEventFromEnvelope extracts the EventSub subscription/event
// payload and the baseline occurrence timestamp:
// String(metadata.messageTimestamp || occurredAt.toISOString()).
func OverlayInteractionEventFromEnvelope(event Envelope) (OverlayInteractionEvent, error) {
	payload := map[string]any(event.Payload)
	subscription := doc.Map(payload, "subscription")
	if subscription == nil {
		return OverlayInteractionEvent{}, errors.New("Invalid overlay interaction payload")
	}
	rawEvent := doc.Map(payload, "event")
	if rawEvent == nil {
		rawEvent = map[string]any{}
	}
	timestamp := ""
	if event.Metadata != nil {
		if value, exists := event.Metadata["messageTimestamp"]; exists {
			if text, ok := value.(string); ok && text != "" {
				timestamp = text
			}
		}
	}
	if timestamp == "" {
		timestamp = wire.FormatISO(event.OccurredAt)
	}
	return OverlayInteractionEvent{
		ChannelID:        event.ChannelID,
		SourceEventID:    event.SourceEventID,
		SubscriptionType: doc.String(subscription, "type"),
		Timestamp:        timestamp,
		Event:            map[string]any(rawEvent),
	}, nil
}
