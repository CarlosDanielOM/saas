package chatevents

import (
	"context"

	"dimacron/internal/ast"
	"dimacron/internal/domain"
)

// activityStr mirrors the activity_events.ts str helper: strings stay as-is,
// numeric values use JavaScript number stringification, everything else is ”.
func activityStr(value any) string {
	if text, ok := value.(string); ok {
		return text
	}
	if number, ok := numericValue(value); ok {
		return jsNumberString(number)
	}
	return ""
}

func actorFromEvent(event map[string]any, prefix string) ast.Actor {
	id := activityStr(event[prefix+"_id"])
	login := activityStr(event[prefix+"_login"])
	if id == "" && login == "" {
		return ast.Actor{}
	}
	return ast.Actor{
		ID:    id,
		Login: login,
		Name:  activityStr(event[prefix+"_name"]),
	}
}

// eventActor ports eventActor(type, payload) from activity_events.ts.
func eventActor(eventType string, payload map[string]any) ast.Actor {
	if payload == nil {
		payload = map[string]any{}
	}
	switch eventType {
	case "channel.shoutout.receive", "channel.raid":
		return actorFromEvent(payload, "from_broadcaster_user")
	case "channel.chat.clear_user_messages", "channel.chat.message_delete":
		return actorFromEvent(payload, "target_user")
	case "channel.chat.notification":
		if jsTruthy(payload["chatter_is_anonymous"]) {
			return ast.Actor{}
		}
		return actorFromEvent(payload, "chatter_user")
	case "channel.update", "channel.chat.clear", "stream.online", "stream.offline":
		return ast.Actor{}
	default:
		if jsTruthy(payload["is_anonymous"]) {
			return ast.Actor{}
		}
		return actorFromEvent(payload, "user")
	}
}

// buildAlertActivity ports alertActivity for chat announcement alerts: the
// alert row never carries template text, failed/blocked attempts get their own
// dedupe key, and the optional decision error is stored as data.error (nil
// when JS errorText produced null).
func buildAlertActivity(alert domain.ChatAlert) ast.ActivityInput {
	ref := alert.Ref
	dedupeKey := ""
	if ref != "" {
		dedupeKey = ref + ":alert"
		if alert.Decision.Outcome == "failed" || alert.Decision.Outcome == "blocked" {
			dedupeKey += ":" + alert.Decision.Outcome
		}
	}
	var data map[string]any
	if alert.Data != nil || alert.Decision.HasError {
		data = make(map[string]any, len(alert.Data)+1)
		for key, value := range alert.Data {
			data[key] = value
		}
		if alert.Decision.HasError {
			if alert.Decision.ErrorText != nil {
				data["error"] = *alert.Decision.ErrorText
			} else {
				data["error"] = nil
			}
		}
	}
	return ast.ActivityInput{
		Kind:      "alert",
		Name:      alert.Type,
		ChannelID: alert.ChannelID,
		Outcome:   alert.Decision.Outcome,
		Reason:    alert.Decision.Reason,
		Actor:     eventActor(alert.Type, alert.Payload),
		Ref:       ref,
		DedupeKey: dedupeKey,
		Text:      "",
		Data:      data,
		Service:   "cron",
	}
}

// RecordAlert writes one best-effort alert row to activity_logs. The handler
// ignores the returned error, matching recordActivity's never-throw contract.
func (c *Client) RecordAlert(ctx context.Context, alert domain.ChatAlert) error {
	if c == nil {
		return nil
	}
	recorder := c.activity
	if recorder == nil {
		recorder = ast.NewMongoActivityRecorder(c.env)
	}
	return recorder.Record(normalizeContext(ctx), buildAlertActivity(alert))
}
