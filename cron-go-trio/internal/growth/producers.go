package growth

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"dimacron/internal/doc"
	"dimacron/internal/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func Receipt(parts ...any) string {
	values := make([]string, len(parts))
	for i, p := range parts {
		switch v := p.(type) {
		case nil:
			return ""
		case bson.ObjectID:
			values[i] = v.Hex()
		case float64:
			values[i] = doc.FormatNumber(v)
		default:
			values[i] = fmt.Sprint(v)
		}
		if values[i] == "" {
			return ""
		}
	}
	value := strings.Join(values, "/")
	if !validID(value, 400) {
		return ""
	}
	return value
}

func (c *Client) RecordTimerDelivered(channel string, timerID any, firedAt time.Time) {
	if firedAt.IsZero() {
		return
	}
	if receipt := Receipt(timerID, firedAt.UnixMilli()); receipt != "" {
		c.RecordChannel(channel, M{"type": "module_used", "module": "timers", "receipt": receipt, "occurredAt": firedAt})
	}
}

func (c *Client) RecordModerationApplied(channel, action, reason, initiator, receipt string, occurredAt time.Time) {
	if receipt != "" {
		c.RecordChannel(channel, M{"type": "module_used", "module": "moderation", "action": action, "reason": reason, "initiator": initiator, "outcome": "applied", "receipt": receipt, "occurredAt": occurredAt})
	}
}

func (c *Client) RecordTTSCompleted(channel, speechID, provider, spoken, source string, credits int64) {
	if receipt := Receipt(speechID); receipt != "" {
		c.RecordChannel(channel, ttsCompleted(receipt, provider, spoken, source, credits))
	}
}

func ttsCompleted(receipt, provider, spoken, source string, credits int64) M {
	m := M{"type": "module_used", "module": "tts", "receipt": receipt, "voice_tier": "standard", "input_origin": "unknown"}
	switch provider {
	case "fish":
		m["voice_tier"] = "ai"
	case "minimax":
		m["voice_tier"] = "quality"
	}
	switch source {
	case "chat-command", "redemption":
		m["input_origin"] = "twitch"
	case "ast":
		m["input_origin"] = "creator_template"
	}
	if n := utf8.RuneCountInString(spoken); utf8.ValidString(spoken) && n > 0 && n <= 1e6 {
		m["tts_characters"], m["measured_by"] = n, "cdom"
	}
	if credits > 0 && credits <= 9999999 {
		m["credits_spent"] = credits
	}
	return m
}

func realStream(id string) bool { return validID(id, 400) && !strings.HasPrefix(id, "stream-") }

func fresh(now, at time.Time) bool {
	return !at.IsZero() && now.Sub(at) <= 10*time.Minute && at.Sub(now) <= 2*time.Minute
}

func (c *Client) RecordStreamEnded(channel, streamID string, startedAt, endedAt time.Time, platform ...string) {
	if !realStream(streamID) || startedAt.IsZero() || endedAt.IsZero() || c.env.Clock.Now().Sub(endedAt) > 48*time.Hour {
		return
	}
	seconds := nearest(float64(endedAt.UnixMilli()-startedAt.UnixMilli()) / 1000)
	if seconds >= 1 && seconds <= 604800 {
		c.RecordChannel(channel, M{"type": "stream_ended", "streamId": streamID, "stream_seconds": int(seconds), "occurredAt": endedAt}, platform...)
	}
}

func (c *Client) RecordStreamObserved(channel, streamID string, at time.Time, receipt string, platform ...string) {
	if realStream(streamID) && receipt != "" && fresh(c.env.Clock.Now(), at) {
		c.RecordChannel(channel, M{"type": "stream_observed", "streamId": streamID, "receipt": receipt, "occurredAt": at}, platform...)
	}
}

func (c *Client) RecordStreamConfirmed(channel, streamID string, capturedAt time.Time) {
	c.RecordStreamObserved(channel, streamID, capturedAt, Receipt("helix", capturedAt.UnixMilli()))
}

func (c *Client) RecordOnlineObserved(channel string, event domain.Event) {
	if event.Source != "twitch-eventsub" || event.Type != "stream.started" || event.Metadata["staleRetry"] == true || event.JournaledAt.IsZero() || c.env.Clock.Now().Sub(event.JournaledAt) > 10*time.Minute {
		return
	}
	stream := event.StreamID
	if stream == "" {
		stream = doc.String(event.Payload, "event.id")
	}
	at := doc.Time(text(event.Metadata["messageTimestamp"]))
	if at.IsZero() {
		at = event.JournaledAt
	}
	c.RecordStreamObserved(channel, stream, at, Receipt("online", event.EventKey))
}
