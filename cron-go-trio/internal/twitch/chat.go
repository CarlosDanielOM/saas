package twitch

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"dimacron/internal/core"
)

// ChatOutcome is the activity status of one chat send (recordBotMessage).
type ChatOutcome string

const (
	ChatSent      ChatOutcome = "sent"
	ChatHeld      ChatOutcome = "held"
	ChatRejected  ChatOutcome = "rejected"
	ChatNoToken   ChatOutcome = "no_token"
	ChatException ChatOutcome = "exception"
	ChatEmpty     ChatOutcome = "empty" // blank text: nothing sent
)

const heldReason = "Twitch held the message for moderator review (is_sent=false). Bot account may be unverified, new, or triggering AutoMod holds in this channel."

// ChatResult mirrors sendTwitchChatMessage's return value plus the fields
// its activity row records.
type ChatResult struct {
	Error   bool
	Message string
	Status  int
	Type    string
	Reason  string

	Outcome       ChatOutcome
	MessageID     string
	TwitchMessage string          // Twitch's rejection or drop-reason message
	Text          string          // text that was sent
	Data          json.RawMessage // data[0] of Twitch's answer
	Duration      time.Duration   // Twitch round trip, when a request was made
}

type chatMessageBody struct {
	BroadcasterID        string `json:"broadcaster_id"`
	SenderID             string `json:"sender_id"`
	Message              string `json:"message"`
	ForSourceOnly        bool   `json:"for_source_only"`
	ReplyParentMessageID string `json:"reply_parent_message_id,omitempty"`
}

// SendChatMessage posts plain text to channelID as the bot using the app
// token (sendTwitchChatMessage without the AST parsing step).
func (c *Client) SendChatMessage(ctx context.Context, channelID, message, replyToMessageID string) ChatResult {
	logBase := core.Fields{"channelID": channelID, "sender_id": BotAccountID}
	fields := func(extra core.Fields) core.Fields {
		out := mergeFields(logBase, extra)
		out["timestamp"] = isoTime(c.now().UnixMilli())
		return out
	}
	if jsTrim(message) == "" {
		return ChatResult{Outcome: ChatEmpty, Type: "success", Message: "Nothing to send"}
	}
	token, err := c.AppToken(ctx)
	if err != nil {
		c.record(ctx, levelError, toBoth, channelID, fields(core.Fields{
			"function": "sendTwitchChatMessage.getAppToken", "messagePreview": runePrefix(message, 120), "error": msgAppTokenFailed,
		}))
		return ChatResult{Error: true, Message: msgAppTokenFailed, Status: http.StatusInternalServerError, Type: "error",
			Reason: msgAppTokenFailed, Outcome: ChatNoToken, Text: message}
	}
	exception := func(outcome ChatOutcome, err error) ChatResult {
		c.record(ctx, levelError, toBoth, channelID, fields(core.Fields{
			"function": "sendTwitchChatMessage", "messagePreview": runePrefix(message, 120), "error": c.scrubSecrets(errText(err), token),
		}))
		return ChatResult{Error: true, Message: "Error sending Twitch chat message", Status: http.StatusInternalServerError,
			Type: "error", Reason: c.scrubSecrets(errText(err), token), Outcome: outcome, Text: message}
	}
	cred := Credential{Role: RoleApp, ClientID: c.clientID(), Token: token}
	started := c.now()
	response, err := c.Helix(ctx, cred, Request{Method: http.MethodPost, Path: "chat/messages", JSON: chatMessageBody{
		BroadcasterID: channelID, SenderID: BotAccountID, Message: message, ForSourceOnly: true, ReplyParentMessageID: replyToMessageID,
	}})
	if err != nil {
		return exception(ChatException, err)
	}
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(response.Body, &payload); err != nil {
		return exception(ChatException, err)
	}
	duration := c.now().Sub(started)

	if !response.OK() {
		problem, _ := response.Problem()
		c.record(ctx, levelError, toBoth, channelID, fields(core.Fields{
			"function": "sendTwitchChatMessage.twitchRejected", "messagePreview": runePrefix(message, 120),
			"httpStatus": response.Status, "twitchError": nullable(problem.Error), "twitchMessage": nullable(problem.Message), "tokenSource": "appToken",
		}))
		return ChatResult{Error: true, Message: problem.Message, Status: response.Status, Type: problem.Error,
			Outcome: ChatRejected, TwitchMessage: problem.Message, Text: message, Duration: duration}
	}

	rawData, hasData := payload["data"]
	var items []json.RawMessage
	if hasData && string(rawData) != "null" {
		_ = json.Unmarshal(rawData, &items) // a non-array data has no data[0]
	}
	var first struct {
		MessageID  *string `json:"message_id"`
		IsSent     *bool   `json:"is_sent"`
		DropReason *struct {
			Message *string `json:"message"`
		} `json:"drop_reason"`
	}
	var data json.RawMessage
	if len(items) > 0 {
		data = items[0]
		_ = json.Unmarshal(items[0], &first)
	}
	messageID := ""
	if first.MessageID != nil {
		messageID = *first.MessageID
	}
	if first.IsSent != nil && !*first.IsSent {
		twitchMessage := ""
		if first.DropReason != nil && first.DropReason.Message != nil {
			twitchMessage = *first.DropReason.Message
		}
		c.record(ctx, levelError, toBoth, channelID, fields(core.Fields{
			"function": "sendTwitchChatMessage.heldForModeration", "messagePreview": runePrefix(message, 120),
			"httpStatus": response.Status, "twitchMessageId": nullable(messageID), "twitchIsSent": false,
			"reason": heldReason, "tokenSource": "appToken",
		}))
		return ChatResult{Error: true, Message: "Message held for moderation review by Twitch", Status: response.Status,
			Type: "held_for_moderation", Reason: heldReason, Outcome: ChatHeld, MessageID: messageID,
			TwitchMessage: twitchMessage, Text: message, Data: data, Duration: duration}
	}
	if !hasData || string(rawData) == "null" {
		// TypeScript reads data.data[0] after recording the send and throws.
		result := exception(ChatSent, errors.New("twitch chat response has no data"))
		result.Duration = duration
		return result
	}
	return ChatResult{Message: "Message sent", Status: response.Status, Type: "success", Outcome: ChatSent,
		MessageID: messageID, Text: message, Data: data, Duration: duration}
}
