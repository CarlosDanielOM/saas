package domain

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
	"unicode/utf8"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// FixtureEnvelope is the JSON shape used by hand-translated golden fixtures.
// Times are RFC3339Nano UTC strings and ObjectIDs are 24 hex characters.
type FixtureEnvelope struct {
	ID            string         `json:"_id,omitempty"`
	EventKey      string         `json:"eventKey"`
	Source        string         `json:"source"`
	SourceEventID string         `json:"sourceEventId"`
	Type          string         `json:"type"`
	Topic         string         `json:"topic"`
	SchemaVersion int            `json:"schemaVersion,omitempty"`
	OwnerUserID   string         `json:"ownerUserId,omitempty"`
	ChannelID     string         `json:"channelID,omitempty"`
	StreamID      string         `json:"streamID,omitempty"`
	Subject       *Subject       `json:"subject,omitempty"`
	OccurredAt    string         `json:"occurredAt"`
	JournaledAt   string         `json:"journaledAt"`
	Payload       map[string]any `json:"payload"`
	Metadata      map[string]any `json:"metadata,omitempty"`
	ExpiresAt     string         `json:"expiresAt"`
}

// ParseFixtureTime parses an explicit RFC3339Nano timestamp.
func ParseFixtureTime(raw string) (time.Time, error) {
	if raw == "" {
		return time.Time{}, errors.New("fixture time is required")
	}
	parsed, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return time.Time{}, fmt.Errorf("fixture time %q: %w", raw, err)
	}
	return parsed.UTC(), nil
}

// ParseFixtureObjectID parses a 24-character hexadecimal ObjectID.
func ParseFixtureObjectID(raw string) (bson.ObjectID, error) {
	if len(raw) != 24 {
		return bson.NilObjectID, fmt.Errorf("fixture ObjectID %q must be 24 hex characters", raw)
	}
	return bson.ObjectIDFromHex(raw)
}

// Envelope converts a fixture envelope into the runtime type.
func (f *FixtureEnvelope) Envelope() (Envelope, error) {
	if f == nil {
		return Envelope{}, errors.New("fixture envelope is required")
	}
	envelope := Envelope{
		EventKey:      f.EventKey,
		Source:        f.Source,
		SourceEventID: f.SourceEventID,
		Type:          f.Type,
		Topic:         Topic(f.Topic),
		SchemaVersion: f.SchemaVersion,
		OwnerUserID:   f.OwnerUserID,
		ChannelID:     f.ChannelID,
		StreamID:      f.StreamID,
		Subject:       f.Subject,
		Payload:       bson.M(f.Payload),
		Metadata:      bson.M(f.Metadata),
	}
	if envelope.SchemaVersion == 0 {
		envelope.SchemaVersion = 1
	}
	if envelope.Metadata == nil {
		envelope.Metadata = bson.M{}
	}
	if envelope.Payload == nil {
		envelope.Payload = bson.M{}
	}
	if f.ID != "" {
		id, err := ParseFixtureObjectID(f.ID)
		if err != nil {
			return Envelope{}, err
		}
		envelope.ID = id
	}
	var err error
	if envelope.OccurredAt, err = ParseFixtureTime(f.OccurredAt); err != nil {
		return Envelope{}, err
	}
	if envelope.JournaledAt, err = ParseFixtureTime(f.JournaledAt); err != nil {
		return Envelope{}, err
	}
	if envelope.ExpiresAt, err = ParseFixtureTime(f.ExpiresAt); err != nil {
		return Envelope{}, err
	}
	return envelope, nil
}

// LoadFixture decodes one UTF-8 JSON fixture file into out.
func LoadFixture(path string, out any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return ParseFixtureJSON(data, out)
}

// LoadFixtureIn loads a fixture from a directory and file name.
func LoadFixtureIn(dir, name string, out any) error {
	return LoadFixture(filepath.Join(dir, name), out)
}

// ParseFixtureJSON decodes a UTF-8 JSON fixture and rejects trailing values.
func ParseFixtureJSON(data []byte, out any) error {
	if !utf8.Valid(data) {
		return errors.New("fixture must be valid UTF-8")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(out); err != nil {
		return err
	}
	var trailing any
	if err := decoder.Decode(&trailing); err == nil {
		return errors.New("fixture contains multiple JSON values")
	} else if !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}
