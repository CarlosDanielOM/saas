package commands

import (
	"context"

	"dimacron/internal/ast"
	"dimacron/internal/core"
	"dimacron/internal/twitch"
)

// Send implements ast.ChatSender.
func (c *Client) Send(ctx context.Context, channel, text string, delivery ast.ChatDelivery) (ast.SendResult, error) {
	return c.SendChat(ctx, channel, text, delivery)
}

// SendChat delivers plain text. The AST delivery engine alone owns
// reference order and draining, even when the main message is blank.
func (c *Client) SendChat(ctx context.Context, channel, text string, delivery ast.ChatDelivery) (ast.SendResult, error) {
	if c.env.HasArg("--dry-run") {
		return ast.SendResult{}, core.ErrDryRun
	}
	result := c.send(ctx, channel, text, "")
	if result.Outcome == twitch.ChatEmpty {
		// sendTwitchChatMessage delegates blank text to deliverAstMessage.
		return c.Delivery.Deliver(ctx, channel, &ast.DeliveryMessage{}, true)
	}
	c.recordChat(channel, delivery, result)
	return ast.SendResult{Error: result.Error, Message: result.Message, Status: result.Status}, nil
}

func (c *Client) recordChat(channel string, delivery ast.ChatDelivery, result twitch.ChatResult) {
	defer func() { recover() }()
	origin := ast.ChatOrigin(delivery.Origin)
	row := ast.ActivityInput{Kind: "bot_message", Name: origin, ChannelID: channel, Text: result.Text, Actor: delivery.Actor, Outcome: "failed", Reason: string(result.Outcome), Data: map[string]any{"origin": origin}}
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
	c.Activity.RecordActivity(row)
}
