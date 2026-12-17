package domain

import (
	"context"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// StreamEvent is the handler-neutral stream domain-event DTO passed to the
// stream feature dependency. Converting the journal Envelope here keeps
// payload/metadata maps out of the domain interfaces while preserving the
// event fields the stream consumers need (identity, source, channel, stream,
// times and BSON maps).
type StreamEvent struct {
	ID            bson.ObjectID
	EventKey      string
	Source        string
	SourceEventID string
	Type          string
	Topic         Topic
	SchemaVersion int
	OwnerUserID   string
	ChannelID     string
	StreamID      string
	OccurredAt    time.Time
	JournaledAt   time.Time
	Payload       map[string]any
	Metadata      map[string]any
	ExpiresAt     time.Time
}

// StreamEventFromEnvelope converts a journaled domain event into the stream
// DTO. Payload and metadata are always non-nil maps so stream handlers can
// read nested fields without special-casing missing documents.
func StreamEventFromEnvelope(event Envelope) StreamEvent {
	payload := map[string]any(event.Payload)
	if payload == nil {
		payload = map[string]any{}
	}
	metadata := map[string]any(event.Metadata)
	if metadata == nil {
		metadata = map[string]any{}
	}
	return StreamEvent{
		ID:            event.ID,
		EventKey:      event.EventKey,
		Source:        event.Source,
		SourceEventID: event.SourceEventID,
		Type:          event.Type,
		Topic:         event.Topic,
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

func streamHandlerContext(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

func streamEventIsChannelV1(event Envelope) bool {
	return event.Topic == TopicChannel && event.SchemaVersion == 1
}

func streamSourceIsTwitchEventSub(source string) bool {
	return source == "twitch-eventsub"
}
