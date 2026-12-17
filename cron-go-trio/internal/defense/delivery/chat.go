// Package delivery composes the command renderer and Twitch transport outside
// defense. Command functions can use the defense helpers without a cycle.
package delivery

import (
	"context"
	"errors"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/commands"
	"dimacron/internal/core"
	"dimacron/internal/twitch"
)

const origin = "follow_defense"

type Chat struct {
	env      *core.Env
	commands *commands.Client
}

func New(env *core.Env) (*Chat, error) {
	client, err := commands.New(env)
	if err != nil {
		return nil, err
	}
	return &Chat{env, client}, nil
}

func (c *Chat) Close(ctx context.Context) {
	closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 4*time.Second)
	defer cancel()
	_ = c.commands.Close(closeCtx)
}

// Keep the HTTP status and message for the durable action's retry decision.
// Rendering errors fall back to the original message except required effects.
func (c *Chat) Send(ctx context.Context, channel, message string) twitch.ChatResult {
	rendered, err := c.commands.RenderSpecial(ctx, message, ast.SpecialContext{ChannelID: channel})
	if errors.Is(err, ast.ErrRequiredGoalContribution) {
		return twitch.ChatResult{Error: true, Message: ast.ErrRequiredGoalContribution.Error()}
	}
	if err != nil {
		c.env.Log.Warn("sendTwitchChatMessage.parseSpecialCommands", core.Fields{"function": "sendTwitchChatMessage.parseSpecialCommands"})
	} else {
		message = rendered.ParsedText
	}
	sent, sendErr := c.commands.SendChat(ctx, channel, message, ast.ChatDelivery{Origin: origin})
	if sendErr != nil {
		return twitch.ChatResult{Error: true, Status: 500, Message: "Error sending Twitch chat message"}
	}
	result := twitch.ChatResult{Error: sent.Error, Status: sent.Status, Message: sent.Message}
	if !result.Error && err == nil && len(rendered.References) > 0 {
		_, err = c.commands.Delivery.Deliver(ctx, channel, &ast.DeliveryMessage{References: rendered.References, Origin: origin}, true)
		if err != nil {
			return twitch.ChatResult{Error: true, Status: 500, Message: "Error sending Twitch chat message"}
		}
	}
	return result
}
