package announcements

import (
	"context"
	"encoding/json"
	"errors"

	"dimacron/internal/ast"
	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/twitch"
	"go.mongodb.org/mongo-driver/v2/bson"
)

type messageSender interface {
	SendChatMessage(ctx context.Context, channelID, message, replyToMessageID string) twitch.ChatResult
}

type specialRenderer interface {
	RenderSpecial(ctx context.Context, text string, sc ast.SpecialContext) (ast.SpecialResult, error)
}

type referenceDeliverer interface {
	Deliver(ctx context.Context, channelID string, msg *ast.DeliveryMessage, chatEnabled bool) (ast.SendResult, error)
}

type chatDeliverer struct {
	renderer  specialRenderer
	sender    messageSender
	deliverer referenceDeliverer
	activity  ast.ActivityRecorder
	log       core.Logger
}

// send mirrors dimabot/src/functions/chats/send_message.chat.ts for cron alert
// delivery: optional AST special rendering, plain Twitch chat send via the
// shared Twitch client, bot_message activity recording, and ordered draining of
// deferred #(command) references through ast.Delivery.
func (d chatDeliverer) send(ctx context.Context, channelID, message string, sendCtx *SendContext) (SendResult, error) {
	origin := "alert"
	var actor *ast.ActivityActor
	if sendCtx != nil {
		if sendCtx.Origin != "" {
			origin = sendCtx.Origin
		}
		actor = sendCtx.Actor
	}

	finalMessage := message
	var references []ast.CommandReferenceRequest

	if sendCtx != nil && d.renderer != nil {
		sc := ast.SpecialContext{
			ChannelID:        channelID,
			Effect:           sendCtx.Effect,
			EventData:        toPlainMap(sendCtx.EventData),
			EventsubData:     toPlainMap(sendCtx.EventsubData),
			Variables:        sendCtx.Variables,
			LiteralArguments: sendCtx.LiteralArguments,
		}
		if sendCtx.HasArgument {
			sc.Argument = sendCtx.Argument
		}
		parsed, err := d.renderer.RenderSpecial(ctx, message, sc)
		if err != nil {
			if errors.Is(err, ast.ErrRequiredGoalContribution) {
				return SendResult{}, err
			}
			if ctx.Err() != nil {
				return SendResult{}, ctx.Err()
			}
			if d.log != nil {
				d.log.Warn("sendTwitchChatMessage.parseSpecialCommands failed", core.Fields{
					"channelID": channelID,
					"error":     err.Error(),
				})
			}
		} else {
			finalMessage = parsed.ParsedText
			references = parsed.References
		}
	}

	if doc.TrimSpace(finalMessage) == "" {
		if len(references) == 0 || d.deliverer == nil {
			return SendResult{Error: false, Message: "AST message delivered", Status: 200, Type: "success"}, nil
		}
		delivered, err := d.deliverer.Deliver(ctx, channelID, &ast.DeliveryMessage{
			ParsedText: "",
			References: references,
			Origin:     origin,
			Actor:      actor,
		}, true)
		if err != nil {
			return SendResult{}, err
		}
		resType := "success"
		if delivered.Error {
			// sendTwitchChatMessage overrides the nested type for a blank
			// outer message. Only a direct hold marks the alert blocked.
			resType = "error"
		}
		return SendResult{
			Error:   delivered.Error,
			Message: delivered.Message,
			Status:  delivered.Status,
			Type:    resType,
			Sent:    delivered.Sent,
		}, nil
	}

	twRes := d.sender.SendChatMessage(ctx, channelID, finalMessage, "")
	if twRes.Outcome != twitch.ChatEmpty {
		recordBotMessageSafe(d.activity, channelID, origin, actor, twRes)
	}
	if twRes.Error {
		return SendResult{
			Error:     true,
			Message:   twRes.Message,
			Type:      twRes.Type,
			Status:    twRes.Status,
			MessageID: twRes.MessageID,
		}, nil
	}

	refSent := 0
	if len(references) > 0 && d.deliverer != nil {
		delivered, err := d.deliverer.Deliver(ctx, channelID, &ast.DeliveryMessage{
			ParsedText: "",
			References: references,
			Origin:     origin,
			Actor:      actor,
		}, true)
		if err != nil {
			return SendResult{}, err
		}
		refSent = delivered.Sent
	}

	isSent := twRes.Outcome == twitch.ChatSent && responseIsSent(twRes.Data, twRes.MessageID)
	sentCount := refSent
	if isSent {
		sentCount++
	}
	return SendResult{
		Error:     false,
		Message:   twRes.Message,
		Type:      twRes.Type,
		Status:    twRes.Status,
		IsSent:    isSent,
		MessageID: twRes.MessageID,
		Sent:      sentCount,
	}, nil
}

func responseIsSent(raw json.RawMessage, messageID string) bool {
	if len(raw) > 0 {
		var body struct {
			IsSent    *bool  `json:"is_sent"`
			MessageID string `json:"message_id"`
		}
		if json.Unmarshal(raw, &body) == nil {
			if body.IsSent != nil {
				return *body.IsSent
			}
			if body.MessageID != "" {
				return true
			}
		}
	}
	return messageID != ""
}

func recordBotMessageSafe(rec ast.ActivityRecorder, channelID, origin string, actor *ast.ActivityActor, result twitch.ChatResult) {
	if rec == nil {
		return
	}
	defer func() { _ = recover() }()
	normOrigin := ast.ChatOrigin(origin)
	row := ast.ActivityInput{
		Kind:      "bot_message",
		Name:      normOrigin,
		ChannelID: channelID,
		Text:      result.Text,
		Actor:     actor,
		Outcome:   "failed",
		Reason:    string(result.Outcome),
		Data:      map[string]any{"origin": normOrigin},
	}
	switch result.Outcome {
	case twitch.ChatSent:
		row.Outcome = "ok"
		row.Reason = ""
	case twitch.ChatHeld:
		row.Outcome = "blocked"
		row.Reason = "held_for_moderation"
	case twitch.ChatRejected:
		row.Reason = "twitch_rejected"
		row.Data["httpStatus"] = result.Status
	}
	if result.Outcome == twitch.ChatSent || result.Outcome == twitch.ChatHeld || result.Outcome == twitch.ChatRejected {
		ms := result.Duration.Milliseconds()
		row.DurationMs = &ms
	}
	if result.MessageID != "" {
		row.Data["messageId"] = result.MessageID
		row.Ref = result.MessageID
	}
	if result.TwitchMessage != "" {
		row.Data["twitchMessage"] = result.TwitchMessage
	}
	rec.RecordActivity(row)
}

// toPlainMap converts nested bson.M / bson.D / bson.A values into plain
// map[string]any and []any so AST helpers type-asserting map[string]any succeed.
func toPlainMap(m bson.M) map[string]any {
	if m == nil {
		return nil
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = toPlainValue(v)
	}
	return out
}

func toPlainValue(v any) any {
	switch x := v.(type) {
	case bson.M:
		return toPlainMap(x)
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, item := range x {
			out[k] = toPlainValue(item)
		}
		return out
	case bson.D:
		out := make(map[string]any, len(x))
		for _, elem := range x {
			out[elem.Key] = toPlainValue(elem.Value)
		}
		return out
	case bson.A:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = toPlainValue(item)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = toPlainValue(item)
		}
		return out
	default:
		return v
	}
}
