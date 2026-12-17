package domain

import (
	"errors"

	"dimacron/internal/doc"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// BSON returns the persisted domain_event document shape for the envelope.
// Optional identity fields are omitted when absent, matching Mongoose's
// handling of undefined paths, while metadata is always an object.
func (e Envelope) BSON() bson.M {
	metadata := e.Metadata
	if metadata == nil {
		metadata = bson.M{}
	}
	payload := e.Payload
	if payload == nil {
		payload = bson.M{}
	}
	document := bson.M{
		"_id":           e.ID,
		"eventKey":      e.EventKey,
		"source":        e.Source,
		"sourceEventId": e.SourceEventID,
		"type":          e.Type,
		"topic":         string(e.Topic),
		"schemaVersion": e.SchemaVersion,
		"occurredAt":    e.OccurredAt,
		"journaledAt":   e.JournaledAt,
		"payload":       payload,
		"metadata":      metadata,
		"expiresAt":     e.ExpiresAt,
	}
	if e.OwnerUserID != "" {
		document["ownerUserId"] = e.OwnerUserID
	}
	if e.ChannelID != "" {
		document["channelID"] = e.ChannelID
	}
	if e.StreamID != "" {
		document["streamID"] = e.StreamID
	}
	if e.Subject != nil {
		document["subject"] = bson.M{
			"provider": e.Subject.Provider,
			"kind":     e.Subject.Kind,
			"id":       e.Subject.ID,
		}
	}
	return document
}

// EnvelopeFromBSON converts a decoded journal document (BSON document or map)
// into the handler envelope. Missing metadata becomes an empty map.
func EnvelopeFromBSON(raw any) (Envelope, error) {
	document := doc.Map(raw)
	if document == nil {
		return Envelope{}, errors.New("domain event document must be a map")
	}
	envelope := Envelope{
		EventKey:      doc.String(document, "eventKey"),
		Source:        doc.String(document, "source"),
		SourceEventID: doc.String(document, "sourceEventId"),
		Type:          doc.String(document, "type"),
		Topic:         Topic(doc.String(document, "topic")),
		OwnerUserID:   doc.String(document, "ownerUserId"),
		ChannelID:     doc.String(document, "channelID"),
		StreamID:      doc.String(document, "streamID"),
		OccurredAt:    doc.Time(document, "occurredAt"),
		JournaledAt:   doc.Time(document, "journaledAt"),
		Payload:       doc.Map(document, "payload"),
		Metadata:      doc.Map(document, "metadata"),
		ExpiresAt:     doc.Time(document, "expiresAt"),
	}
	if envelope.Metadata == nil {
		envelope.Metadata = bson.M{}
	}
	if id, ok := document["_id"].(bson.ObjectID); ok {
		envelope.ID = id
	} else if idText := doc.String(document, "_id"); idText != "" {
		id, err := bson.ObjectIDFromHex(idText)
		if err != nil {
			return Envelope{}, err
		}
		envelope.ID = id
	}
	if rawVersion, exists := document["schemaVersion"]; exists && rawVersion != nil {
		version, ok := numericInt64(rawVersion)
		if !ok {
			return Envelope{}, errors.New("domain event schemaVersion must be an integer")
		}
		envelope.SchemaVersion = int(version)
	} else {
		envelope.SchemaVersion = 1
	}
	if subject := doc.Map(document, "subject"); subject != nil {
		envelope.Subject = &Subject{
			Provider: doc.String(subject, "provider"),
			Kind:     doc.String(subject, "kind"),
			ID:       doc.String(subject, "id"),
		}
	}
	return envelope, nil
}

// EnsureEnvelopeMetadata returns the envelope with a non-nil metadata map.
func EnsureEnvelopeMetadata(event Envelope) Envelope {
	if event.Metadata == nil {
		event.Metadata = bson.M{}
	}
	if event.Payload == nil {
		event.Payload = bson.M{}
	}
	return event
}
