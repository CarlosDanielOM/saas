package gifts

import (
	"context"
	"encoding/json"
	"net/http"

	"dimacron/internal/platform"
)

type chatResult struct {
	Error     bool
	Type      string
	Message   string
	Status    int
	MessageID string
}

type chatSender interface {
	Send(ctx context.Context, channelID, message string) chatResult
}

// twitchChat mirrors the plain-text path of sendTwitchChatMessage: app-token
// Helix POST chat/messages as the bot account (698614112), no reply parent,
// for_source_only true, and held_for_moderation when Twitch answers
// is_sent=false.
type twitchChat struct {
	env *platform.Env
}

func (c *twitchChat) Send(ctx context.Context, channelID, message string) chatResult {
	if c == nil || c.env == nil || c.env.Twitch == nil {
		return chatResult{Error: true, Type: "error", Message: "Error sending Twitch chat message", Status: 500}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	body := map[string]any{
		"broadcaster_id":  channelID,
		"sender_id":       GiftBuyerAccountSenderID,
		"message":         message,
		"for_source_only": true,
	}
	response, err := c.env.Twitch.Helix(ctx, platform.TwitchAuth{Kind: platform.TwitchAuthApp}, http.MethodPost, "chat/messages", nil, body)
	if err != nil {
		return chatResult{Error: true, Type: "error", Message: "Error sending Twitch chat message", Status: 500}
	}
	var payload struct {
		Data []struct {
			IsSent    *bool  `json:"is_sent"`
			MessageID string `json:"message_id"`
		} `json:"data"`
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(response.Body, &payload); err != nil {
		return chatResult{Error: true, Type: "error", Message: "Error sending Twitch chat message", Status: 500}
	}
	if response.Status < 200 || response.Status > 299 {
		return chatResult{
			Error:   true,
			Type:    payload.Error,
			Message: payload.Message,
			Status:  response.Status,
		}
	}
	if len(payload.Data) > 0 {
		item := payload.Data[0]
		if item.IsSent != nil && !*item.IsSent {
			return chatResult{
				Error:     true,
				Type:      "held_for_moderation",
				Message:   "Message held for moderation review by Twitch",
				Status:    response.Status,
				MessageID: item.MessageID,
			}
		}
		return chatResult{
			Error:     false,
			Type:      "success",
			Message:   "Message sent",
			Status:    response.Status,
			MessageID: item.MessageID,
		}
	}
	return chatResult{Error: false, Type: "success", Message: "Message sent", Status: response.Status}
}
