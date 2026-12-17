// Package domain holds the shared domain-event contract, event types and pure
// decision helpers used by the cron domain-events engine and its handlers.
//
// The package depends only on the standard library and the MongoDB BSON types.
// It never imports platform clients or event-handler packages.
package domain

import (
	"context"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// Topic is the routing/retention topic of a journaled domain event.
type Topic string

const (
	TopicChannel   Topic = "channel"
	TopicActivity  Topic = "activity"
	TopicTelemetry Topic = "telemetry"
	TopicDomain    Topic = "domain"
)

// DomainEventRetentionSeconds matches the per-topic retention limits from the
// TypeScript domain event types.
var DomainEventRetentionSeconds = map[Topic]int64{
	TopicChannel:   90 * 24 * 60 * 60,
	TopicActivity:  3 * 24 * 60 * 60,
	TopicTelemetry: 7 * 24 * 60 * 60,
	TopicDomain:    90 * 24 * 60 * 60,
}

// Subject identifies the provider-owned identity a domain event is about.
type Subject struct {
	Provider string `bson:"provider" json:"provider"`
	Kind     string `bson:"kind" json:"kind"`
	ID       string `bson:"id" json:"id"`
}

// Envelope is the retained journal row handed to handlers and delivery logic.
//
// Optional string fields are empty when the document has no value or the
// persisted value is null. Metadata is always restored to an empty map when
// absent or null.
type Envelope struct {
	ID            bson.ObjectID `bson:"_id"`
	EventKey      string        `bson:"eventKey"`
	Source        string        `bson:"source"`
	SourceEventID string        `bson:"sourceEventId"`
	Type          string        `bson:"type"`
	Topic         Topic         `bson:"topic"`
	SchemaVersion int           `bson:"schemaVersion"`
	OwnerUserID   string        `bson:"ownerUserId,omitempty"`
	ChannelID     string        `bson:"channelID,omitempty"`
	StreamID      string        `bson:"streamID,omitempty"`
	Subject       *Subject      `bson:"subject,omitempty"`
	OccurredAt    time.Time     `bson:"occurredAt"`
	JournaledAt   time.Time     `bson:"journaledAt"`
	Payload       bson.M        `bson:"payload"`
	Metadata      bson.M        `bson:"metadata"`
	ExpiresAt     time.Time     `bson:"expiresAt"`
}

// Handler executes one domain event delivery. Handlers return
// *PrerequisiteMissingError when required state is not available yet, or
// *ContractError when the event payload is invalid; the engine owns retry
// timing and attempt budgets.
type Handler interface {
	Handle(ctx context.Context, event Envelope) error
}

// PrerequisiteMissingError reports a missing dependency that the delivery
// engine retries without spending the ordinary failed-attempt budget.
type PrerequisiteMissingError struct {
	Prerequisite string
}

func (e *PrerequisiteMissingError) Error() string {
	if e == nil {
		return "Missing prerequisite: "
	}
	return "Missing prerequisite: " + e.Prerequisite
}

// Kind classifies the prerequisite prefix exactly as the delivery engine
// stores it in lastPrerequisiteKind.
func (e *PrerequisiteMissingError) Kind() string {
	if e == nil {
		return "other"
	}
	switch {
	case strings.HasPrefix(e.Prerequisite, "owner:"):
		return "owner"
	case strings.HasPrefix(e.Prerequisite, "subject:"):
		return "subject"
	case strings.HasPrefix(e.Prerequisite, "metric-session:"):
		return "metric"
	default:
		return "other"
	}
}

// ContractError is a permanent event-contract failure. Delivery moves straight
// to dead and refunds the claimed attempt.
type ContractError struct {
	Reason string
}

func (e *ContractError) Error() string {
	if e == nil {
		return "Domain event contract: "
	}
	return "Domain event contract: " + e.Reason
}

// PrerequisiteKind returns the stored prerequisite kind for an error.
func PrerequisiteKind(err error) string {
	if err == nil {
		return ""
	}
	if missing, ok := err.(*PrerequisiteMissingError); ok {
		return missing.Kind()
	}
	type asPrerequisite interface{ Kind() string }
	if missing, ok := err.(asPrerequisite); ok {
		return missing.Kind()
	}
	return ""
}
