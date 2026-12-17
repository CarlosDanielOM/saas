package domain

import "dimacron/internal/doc"

// chatAnnouncementEventType reports whether eventType is one of the eight
// Twitch types handled by chat-announcements-v1.
func chatAnnouncementEventType(eventType string) bool {
	switch eventType {
	case "channel.chat.notification",
		"channel.bits.received",
		"channel.follow.received",
		"channel.subscription.received",
		"channel.subscription.gifted",
		"channel.subscription.ended",
		"stream.started",
		"stream.ended":
		return true
	default:
		return false
	}
}

func chatMetadataDurableHandled(event Envelope) bool {
	return doc.Bool(event.Metadata, "durableChatHandled")
}

// chatPayloadEvent ports payloadEvent(event): payload.event when it is a plain
// object, otherwise an empty map.
func chatPayloadEvent(event Envelope) map[string]any {
	record := doc.Map(event.Payload, "event")
	if record == nil {
		return map[string]any{}
	}
	return map[string]any(record)
}

// chatOriginalEventType ports originalEventType(event).
func chatOriginalEventType(event Envelope) string {
	if event.Metadata != nil {
		if value := doc.Get(event.Metadata, "originalEventType"); value != nil {
			original := chatTrim(chatTruthyString(value))
			if original != "" {
				return original
			}
		}
	}
	switch event.Type {
	case "channel.bits.received":
		return "channel.bits.use"
	case "channel.follow.received":
		return "channel.follow"
	case "channel.subscription.received":
		return "channel.subscribe"
	case "channel.subscription.gifted":
		return "channel.subscription.gift"
	case "channel.subscription.ended":
		return "channel.subscription.end"
	case "channel.chat.notification":
		return "channel.chat.notification"
	case "stream.started":
		return "stream.online"
	default:
		return "stream.offline"
	}
}

func chatAlertData(eventType string, rawEvent map[string]any) map[string]any {
	if eventType != "channel.chat.notification" {
		return nil
	}
	return map[string]any{"notice": chatStringOrEmpty(doc.Get(rawEvent, "notice_type"))}
}

func chatSkippedDecision(reason string) ChatAlertDecision {
	return ChatAlertDecision{Outcome: "skipped", Reason: reason}
}

// ChatSendDecision ports chatSendDecision from activity_events.ts using the
// Sent count reported by the AST delivery adapter.
func ChatSendDecision(result ChatSendResult) ChatAlertDecision {
	if result.Error {
		if result.Type == "held_for_moderation" {
			return ChatAlertDecision{Outcome: "blocked", Reason: "held_for_moderation"}
		}
		message := result.Message
		if message == "" {
			message = result.Type
		}
		decision := ChatAlertDecision{Outcome: "failed", Reason: "send_failed", HasError: true}
		trimmed := chatTrim(message)
		if trimmed != "" {
			decision.ErrorText = &trimmed
		}
		return decision
	}
	if result.Sent > 0 {
		return ChatAlertDecision{Outcome: "ok"}
	}
	return ChatAlertDecision{Outcome: "skipped", Reason: "empty_message"}
}

func chatFailedDecisionFromError(err error) ChatAlertDecision {
	decision := ChatAlertDecision{Outcome: "failed", Reason: "send_failed", HasError: true}
	if err != nil {
		message := err.Error()
		if message != "" {
			decision.ErrorText = &message
		}
	}
	return decision
}

// firstTruthyChatString mirrors String(value || fallback) across a list of
// candidate fields: the first truthy value is stringified even when that
// stringification is empty, matching JavaScript's || selection.
func firstTruthyChatString(rawEvent map[string]any, fallback string, keys ...string) string {
	for _, key := range keys {
		if value := doc.Get(rawEvent, key); isTruthy(value) {
			return chatJSString(value)
		}
	}
	return fallback
}
