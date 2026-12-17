package activity

import (
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/doc"
)

// ActivityEmote is one native Twitch emote usage metadata row.
type ActivityEmote struct {
	Key   string
	Label string
	Count float64
}

// ActivityRow is the bounded metadata receipt shape read by both projectors.
type ActivityRow struct {
	ID         string
	ChannelID  string
	SessionID  bson.ObjectID
	OccurredAt time.Time
	ExpiresAt  time.Time
	Kind       string
	Key        string
	Label      string
	Actor      string
	ActorLabel string
	Offset     float64
	Value      float64
	HasValue   bool
	Outcome    string
	Emotes     []ActivityEmote
}

// DecodeActivityRow converts a decoded stream_activities document into the
// neutral row shape. Missing numeric fields keep their zero value; Value keeps
// presence so `row.value ?? 1` can be reproduced.
func DecodeActivityRow(raw bson.M) ActivityRow {
	row := ActivityRow{
		ID:         IDString(doc.Get(raw, "_id")),
		ChannelID:  doc.String(raw, "channelID"),
		SessionID:  AsObjectID(doc.Get(raw, "session_id")),
		OccurredAt: doc.Time(raw, "occurredAt"),
		ExpiresAt:  doc.Time(raw, "expiresAt"),
		Kind:       doc.String(raw, "kind"),
		Key:        doc.String(raw, "key"),
		Label:      doc.String(raw, "label"),
		Actor:      doc.String(raw, "actor"),
		ActorLabel: doc.String(raw, "actorLabel"),
		Offset:     doc.Float(raw, "offset"),
		Outcome:    doc.String(raw, "outcome"),
	}
	if value := doc.Get(raw, "value"); value != nil {
		row.HasValue = true
		row.Value = doc.Float(raw, "value")
	}
	for _, item := range doc.Array(raw, "emotes") {
		emote := doc.Map(item)
		if emote == nil {
			continue
		}
		row.Emotes = append(row.Emotes, ActivityEmote{
			Key:   doc.String(emote, "key"),
			Label: doc.String(emote, "label"),
			Count: doc.Float(emote, "count"),
		})
	}
	return row
}

// DecodeStringIDs copies a BSON array of string identifiers in order.
func DecodeStringIDs(value any) []string {
	items := doc.Array(value)
	if len(items) == 0 {
		return nil
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		out = append(out, IDString(item))
	}
	return out
}

// DecodeObjectIDs copies a BSON array of ObjectIds in order.
func DecodeObjectIDs(value any) []bson.ObjectID {
	items := doc.Array(value)
	if len(items) == 0 {
		return nil
	}
	out := make([]bson.ObjectID, 0, len(items))
	for _, item := range items {
		out = append(out, AsObjectID(item))
	}
	return out
}
