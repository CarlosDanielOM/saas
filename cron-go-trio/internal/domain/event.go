// Package domain implements retained-journal validation and durable consumer delivery.
package domain

import (
	"context"
	"fmt"
	"time"

	"dimacron/internal/core"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/x/bsonx/bsoncore"
)

type Handler func(context.Context, *core.Env, Event) error

type Event struct {
	ID            bson.ObjectID `bson:"_id"`
	EventKey      string        `bson:"eventKey"`
	Source        string        `bson:"source"`
	SourceEventID string        `bson:"sourceEventId"`
	Type          string        `bson:"type"`
	Topic         string        `bson:"topic"`
	SchemaVersion int           `bson:"schemaVersion"`
	OwnerUserID   string        `bson:"ownerUserId,omitempty"`
	ChannelID     string        `bson:"channelID,omitempty"`
	StreamID      string        `bson:"streamID,omitempty"`
	Subject       bson.M        `bson:"subject,omitempty"`
	OccurredAt    time.Time     `bson:"occurredAt"`
	JournaledAt   time.Time     `bson:"journaledAt"`
	ExpiresAt     time.Time     `bson:"expiresAt"`
	Payload       bson.M        `bson:"payload"`
	Metadata      bson.M        `bson:"metadata"`
	invalid       string
}

// Decode mixed provider data into maps even inside arrays. A malformed provider
// document must reach contract classification, not poison an entire cursor.
func (e *Event) UnmarshalBSON(data []byte) error {
	*e = Event{}
	// Only the last of several contract violations is reported.
	var channel, stream, owner, subject, metadata bool
	err := eachElement(data, func(key []byte, v bsoncore.Value) error {
		optional := func(dst *string, bad *bool) {
			*dst, _ = v.StringValueOK()
			*bad = !text(*dst)
		}
		instant := func(dst *time.Time) {
			*dst = time.Time{}
			if ms, ok := v.DateTimeOK(); ok {
				*dst = bson.DateTime(ms).Time().UTC()
			}
		}
		nested := func(dst *bson.M) error {
			*dst = nil
			if v.Type != bsoncore.TypeEmbeddedDocument {
				return nil
			}
			m, err := decodeDocument(v.Data)
			*dst = m
			return err
		}
		switch string(key) {
		case "_id":
			e.ID, _ = v.ObjectIDOK()
		case "eventKey":
			e.EventKey, _ = v.StringValueOK()
		case "source":
			e.Source, _ = v.StringValueOK()
		case "sourceEventId":
			e.SourceEventID, _ = v.StringValueOK()
		case "type":
			e.Type, _ = v.StringValueOK()
		case "topic":
			e.Topic, _ = v.StringValueOK()
		case "schemaVersion":
			n, ok := integer(v)
			e.SchemaVersion = 0
			if ok && validCount(float64(n), 1) {
				e.SchemaVersion = int(n)
			}
		case "channelID":
			optional(&e.ChannelID, &channel)
		case "streamID":
			optional(&e.StreamID, &stream)
		case "ownerUserId":
			optional(&e.OwnerUserID, &owner)
		case "subject":
			err := nested(&e.Subject)
			subject = e.Subject == nil
			return err
		case "payload":
			return nested(&e.Payload)
		case "metadata":
			err := nested(&e.Metadata)
			metadata = e.Metadata == nil && v.Type != bsoncore.TypeNull
			return err
		case "occurredAt":
			instant(&e.OccurredAt)
		case "journaledAt":
			instant(&e.JournaledAt)
		case "expiresAt":
			instant(&e.ExpiresAt)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if e.Metadata == nil {
		e.Metadata = bson.M{}
	}
	for _, field := range []struct {
		bad  bool
		name string
	}{
		{channel, "channelID"}, {stream, "streamID"}, {owner, "ownerUserId"}, {subject, "subject"}, {metadata, "metadata"},
		{e.OccurredAt.IsZero(), "occurredAt"}, {e.JournaledAt.IsZero(), "journaledAt"}, {e.ExpiresAt.IsZero(), "expiresAt"},
	} {
		if field.bad {
			e.invalid = field.name
		}
	}
	return nil
}

type missing struct{ name string }

func (m *missing) Error() string        { return "Missing prerequisite: " + m.name }
func Missing(prerequisite string) error { return &missing{prerequisite} }

type contractError struct{ field string }

func (e *contractError) Error() string { return "Domain event contract: " + e.field }
func invalid(field string) error       { return &contractError{field} }

type Definition struct {
	ID, Topic   string
	Filter      bson.M
	MaxAge      time.Duration
	AdminReplay bool
	Handler     Handler
}

func (d Definition) policy(e Event, now time.Time) (string, string) {
	if e.SchemaVersion != 1 {
		return "dead", fmt.Sprintf("Unsupported schema version %d for %s", e.SchemaVersion, d.ID)
	}
	if d.MaxAge > 0 {
		if e.OccurredAt.IsZero() || e.JournaledAt.IsZero() {
			return "dead", "Invalid occurrence or journal time for age-limited consumer " + d.ID
		}
		if now.Sub(e.OccurredAt) >= d.MaxAge || now.Sub(e.JournaledAt) >= d.MaxAge {
			return "skipped", fmt.Sprintf("Event exceeds maxEventAgeMs %d for %s", d.MaxAge.Milliseconds(), d.ID)
		}
	}
	return "", ""
}
