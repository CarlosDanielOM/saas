package ast

import (
	"strings"
)

// Command triggers for activity rows.
const (
	TriggerChat      = "chat"
	TriggerKeyword   = "keyword"
	TriggerTimer     = "timer"
	TriggerReference = "reference"
)

// ChatMessageOrigins are the origins a bot chat message can have.
var ChatMessageOrigins = []string{"command", "timer", "alert", "ai", "moderation", "follow_defense", "redemption", "system", "bot"}

// ChatOrigin normalizes an origin; unknown values become "bot".
func ChatOrigin(origin string) string {
	for _, o := range ChatMessageOrigins {
		if o == origin {
			return origin
		}
	}
	return "bot"
}

// ActivityActor is who an activity row is about ("" fields are null).
type ActivityActor struct {
	ID    string `json:"id,omitempty"`
	Login string `json:"login,omitempty"`
	Name  string `json:"name,omitempty"`
}

// ChatDelivery says where a chat message came from and whom it answers.
type ChatDelivery struct {
	Origin string
	Actor  *ActivityActor
}

// ActivityInput is one activity row ("" strings and nil pointers are null).
type ActivityInput struct {
	Kind       string
	Name       string
	ChannelID  string
	Outcome    string
	Reason     string
	Actor      *ActivityActor
	Text       string
	Ref        string
	DurationMs *int64
	DedupeKey  string
	Data       map[string]any
}

// ActivityRecorder buffers activity rows. It must not block or panic the
// caller; RecordCommandActivity also recovers panics.
type ActivityRecorder interface {
	RecordActivity(ActivityInput)
}

func nonEmptyText(v any) string {
	s, _ := v.(string)
	return s
}

// ChatActor is the chatter (or event user) of an event payload; nil when
// there is none.
func ChatActor(event map[string]any) *ActivityActor {
	if event == nil {
		return nil
	}
	pick := func(a, b string) string {
		if s := nonEmptyText(event[a]); s != "" {
			return s
		}
		return nonEmptyText(event[b])
	}
	actor := &ActivityActor{
		ID:    pick("chatter_user_id", "user_id"),
		Login: pick("chatter_user_login", "user_login"),
		Name:  pick("chatter_user_name", "user_name"),
	}
	if actor.ID == "" && actor.Login == "" && actor.Name == "" {
		return nil
	}
	return actor
}

// CommandResult is an outcome and its reason code.
type CommandResult struct {
	Outcome string
	Reason  string
}

// CommandResultOutcome maps a command handler result type. ok is false for
// a missing command, which is not worth a row.
func CommandResultOutcome(resultType string, failed bool) (CommandResult, bool) {
	if !failed {
		return CommandResult{Outcome: "ok"}, true
	}
	switch resultType {
	case "command_not_found":
		return CommandResult{}, false
	case "command_cooldown":
		return CommandResult{Outcome: "skipped", Reason: "cooldown"}, true
	case "command_disabled":
		return CommandResult{Outcome: "skipped", Reason: "disabled"}, true
	case "permission_denied":
		return CommandResult{Outcome: "blocked", Reason: "permission_denied"}, true
	case "":
		return CommandResult{Outcome: "failed", Reason: "error"}, true
	}
	return CommandResult{Outcome: "failed", Reason: resultType}, true
}

// CommandAttempt describes one command run for the activity log.
type CommandAttempt struct {
	CommandResult
	ChannelID  string
	Name       string
	Trigger    string
	Func       string
	Event      map[string]any
	DurationMs *int64
	Key        string
	Data       map[string]any
	Error      string
}

// CommandActivity maps an attempt to its row (pure).
func CommandActivity(a CommandAttempt) ActivityInput {
	var text, messageID string
	if a.Event != nil {
		if msg, ok := a.Event["message"].(map[string]any); ok {
			text = nonEmptyText(msg["text"])
		}
		messageID = nonEmptyText(a.Event["message_id"])
	}
	data := map[string]any{}
	for k, v := range a.Data {
		data[k] = v
	}
	if a.Func != "" {
		data["func"] = a.Func
	}
	data["trigger"] = a.Trigger
	if a.Error != "" {
		data["error"] = a.Error
	}
	in := ActivityInput{
		Kind: "command", Name: a.Name, ChannelID: a.ChannelID,
		Outcome: a.Outcome, Reason: a.Reason, Actor: ChatActor(a.Event),
		Text: text, Ref: messageID, DurationMs: a.DurationMs, Data: data,
	}
	if messageID != "" {
		key := a.Key
		if key == "" {
			key = Lower(a.Name)
		}
		in.DedupeKey = messageID + ":" + a.Trigger + ":" + key
	}
	return in
}

// RecordCommandActivity records an attempt; a debug row never breaks a
// command, so panics and nil recorders are ignored.
func RecordCommandActivity(rec ActivityRecorder, a CommandAttempt) {
	if rec == nil {
		return
	}
	defer func() { _ = recover() }()
	rec.RecordActivity(CommandActivity(a))
}

// ErrorText is the message of a failure for the row's error fact.
func ErrorText(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case error:
		return x.Error()
	case string:
		return strings.TrimSpace(x)
	}
	return ""
}
