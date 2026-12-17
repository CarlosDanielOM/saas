// Package domain implements retained-journal validation and durable consumer delivery.
package domain

import (
	"bytes"
	"context"
	"fmt"
	"time"

	"dimacron/internal/core"
	"go.mongodb.org/mongo-driver/v2/bson"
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
	var m bson.M
	dec := bson.NewDecoder(bson.NewDocumentReader(bytes.NewReader(data)))
	dec.DefaultDocumentM()
	if err := dec.Decode(&m); err != nil {
		return err
	}
	*e = Event{}
	e.ID, _ = m["_id"].(bson.ObjectID)
	e.EventKey = str(m["eventKey"])
	e.Source = str(m["source"])
	e.SourceEventID = str(m["sourceEventId"])
	e.Type = str(m["type"])
	e.Topic = str(m["topic"])
	if n, ok := number(m["schemaVersion"]); ok && validCount(n, 1) {
		e.SchemaVersion = int(n)
	}
	e.ChannelID = str(m["channelID"])
	e.OwnerUserID = str(m["ownerUserId"])
	e.StreamID = str(m["streamID"])
	for _, k := range []string{"channelID", "streamID", "ownerUserId"} {
		if v, ok := m[k]; ok && !text(v) {
			e.invalid = k
		}
	}
	e.Subject = doc(m["subject"])
	if has(m, "subject") && e.Subject == nil {
		e.invalid = "subject"
	}
	e.Payload = doc(m["payload"])
	e.Metadata = doc(m["metadata"])
	if e.Metadata == nil {
		if has(m, "metadata") && m["metadata"] != nil {
			e.invalid = "metadata"
		}
		e.Metadata = bson.M{}
	}
	for k, dst := range map[string]*time.Time{"occurredAt": &e.OccurredAt, "journaledAt": &e.JournaledAt, "expiresAt": &e.ExpiresAt} {
		if d, ok := m[k].(bson.DateTime); ok {
			*dst = d.Time().UTC()
		} else {
			e.invalid = k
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
