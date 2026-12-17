package announcements

import (
	"maps"

	"dimacron/internal/ast"
	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// AlertDecision classifies the outcome of processing one chat alert.
type AlertDecision struct {
	Outcome  string // "ok", "skipped", "blocked", "failed"
	Reason   string // e.g. "chat_disabled", "alert_disabled", "follow_defense", "empty_message", "stale", "held_for_moderation", "send_failed"
	Error    string
	HasError bool
}

// AlertSource identifies the EventSub alert being recorded in activity_logs.
type AlertSource struct {
	Type      string
	ChannelID string
	Payload   bson.M
	Ref       string
	Part      string
	HasActor  bool
	Actor     *ast.ActivityActor
	Data      map[string]any
}

// ChatSendDecision maps a chat delivery result to an AlertDecision, matching
// dimabot/src/utils/activity_events.ts.
func ChatSendDecision(result SendResult) AlertDecision {
	if result.Error {
		if result.Type == "held_for_moderation" {
			return AlertDecision{Outcome: "blocked", Reason: "held_for_moderation"}
		}
		errMsg := result.Message
		if errMsg == "" {
			errMsg = result.Type
		}
		return AlertDecision{Outcome: "failed", Reason: "send_failed", Error: errMsg, HasError: true}
	}
	if result.IsSent || result.MessageID != "" || result.Sent > 0 {
		return AlertDecision{Outcome: "ok"}
	}
	return AlertDecision{Outcome: "skipped", Reason: "empty_message"}
}

func activityStr(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case bson.Symbol:
		return string(x)
	}
	if n := doc.Float(v); n != 0 || isNumeric(v) {
		if doc.IsFinite(n) {
			return doc.FormatNumber(n)
		}
	}
	return ""
}

func isNumeric(v any) bool {
	switch v.(type) {
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64:
		return true
	}
	return false
}

func actorFrom(payload bson.M, prefix string) *ast.ActivityActor {
	if payload == nil {
		return nil
	}
	id := activityStr(payload[prefix+"_id"])
	login := activityStr(payload[prefix+"_login"])
	if id == "" && login == "" {
		return nil
	}
	return &ast.ActivityActor{
		ID:    id,
		Login: login,
		Name:  activityStr(payload[prefix+"_name"]),
	}
}

// EventActor extracts the viewer an EventSub alert is about, or nil when none.
func EventActor(eventType string, payload bson.M) *ast.ActivityActor {
	switch eventType {
	case "channel.shoutout.receive", "channel.raid":
		return actorFrom(payload, "from_broadcaster_user")
	case "channel.chat.clear_user_messages", "channel.chat.message_delete":
		return actorFrom(payload, "target_user")
	case "channel.chat.notification":
		if doc.Truthy(payload["chatter_is_anonymous"]) {
			return nil
		}
		return actorFrom(payload, "chatter_user")
	case "channel.update", "channel.chat.clear", "stream.online", "stream.offline":
		return nil
	default:
		if doc.Truthy(payload["is_anonymous"]) {
			return nil
		}
		return actorFrom(payload, "user")
	}
}

// AlertActivity builds an activity_logs row for a chat alert decision.
func AlertActivity(source AlertSource, decision AlertDecision) ast.ActivityInput {
	data := map[string]any{}
	if source.Data != nil {
		maps.Copy(data, source.Data)
	}
	if source.Part != "" {
		data["part"] = source.Part
	}
	if decision.Outcome == "failed" && decision.HasError {
		errText := decision.Error
		if errText == "" {
			errText = "unknown error"
		}
		data["error"] = errText
	}
	reason := decision.Reason
	if decision.Outcome == "ok" {
		reason = ""
	}
	actor := EventActor(source.Type, source.Payload)
	if source.HasActor {
		actor = source.Actor
	}
	dedupeKey := ""
	if source.Ref != "" {
		dedupeKey = source.Ref + ":alert"
		if source.Part != "" {
			dedupeKey += ":" + source.Part
		}
		if decision.Outcome == "failed" || decision.Outcome == "blocked" {
			dedupeKey += ":" + decision.Outcome
		}
	}
	return ast.ActivityInput{
		Kind:      "alert",
		Name:      source.Type,
		ChannelID: source.ChannelID,
		Outcome:   decision.Outcome,
		Reason:    reason,
		Actor:     actor,
		Text:      "",
		Ref:       source.Ref,
		DedupeKey: dedupeKey,
		Data:      data,
	}
}

func recordAlertSafe(rec ast.ActivityRecorder, source AlertSource, decision AlertDecision) {
	if rec == nil {
		return
	}
	defer func() { _ = recover() }()
	rec.RecordActivity(AlertActivity(source, decision))
}
