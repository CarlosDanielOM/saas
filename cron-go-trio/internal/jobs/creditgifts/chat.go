package creditgifts

import (
	"context"

	"dimacron/internal/ast"
	"dimacron/internal/core"
	"dimacron/internal/gifts"
	"dimacron/internal/twitch"
)

// Gift announcements use the plain app-token path, without parsing, a reply,
// or a streamer chat/online gate. The AST SendResult omits the moderation
// type and message ID that the durable receipt needs.
func giftChat(env *core.Env, activity ast.ActivityRecorder) gifts.SendChat {
	client := twitch.New(env)
	return func(ctx context.Context, channel, text string) gifts.ChatResult {
		if env.HasArg("--dry-run") {
			return gifts.ChatResult{Error: true, Type: "error"}
		}
		result := client.SendChatMessage(ctx, channel, text, "")
		if result.Outcome != twitch.ChatEmpty {
			recordGiftMessage(activity, channel, result)
		}
		return result
	}
}

// A debug row must never turn a completed send into a retry. The recorder
// checks activity enablement and Twitch account ownership before persistence.
func recordGiftMessage(activity ast.ActivityRecorder, channel string, result twitch.ChatResult) {
	defer func() { _ = recover() }()
	row := ast.ActivityInput{
		Kind: "bot_message", Name: "bot", ChannelID: channel, Text: result.Text,
		Outcome: "failed", Reason: string(result.Outcome), Data: map[string]any{"origin": "bot"},
	}
	switch result.Outcome {
	case twitch.ChatSent:
		row.Outcome, row.Reason = "ok", ""
	case twitch.ChatHeld:
		row.Outcome, row.Reason = "blocked", "held_for_moderation"
	case twitch.ChatRejected:
		row.Reason = "twitch_rejected"
		row.Data["httpStatus"] = result.Status
	}
	if result.Outcome == twitch.ChatSent || result.Outcome == twitch.ChatHeld || result.Outcome == twitch.ChatRejected {
		ms := result.Duration.Milliseconds()
		row.DurationMs = &ms
	}
	if result.MessageID != "" {
		row.Ref = result.MessageID
		row.Data["messageId"] = result.MessageID
	}
	if result.TwitchMessage != "" {
		row.Data["twitchMessage"] = result.TwitchMessage
	}
	activity.RecordActivity(row)
}
