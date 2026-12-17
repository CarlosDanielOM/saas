package roles

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"dimacron/internal/doc"
	twitchclient "dimacron/internal/integrations/twitch"
	"dimacron/internal/platform"
	"dimacron/internal/wire"
)

const (
	chatSenderID      = "698614112"
	chatMessageOrigin = "system"
)

// BotMessageActivity is the minimal bot_message activity row data produced by
// one chat send, matching activity_command.ts's mapping for sendMessage calls.
type BotMessageActivity struct {
	ChannelID     string
	Text          string
	Origin        string
	Outcome       string
	Reason        string
	MessageID     string
	HTTPStatus    int
	TwitchMessage string
	DurationMs    int64
	HasDuration   bool
}

// ActivityRecorder writes owner activity rows best-effort. Implementations must
// never change the chat send result.
type ActivityRecorder interface {
	RecordBotMessage(ctx context.Context, activity BotMessageActivity)
}

// ChatResult mirrors sendTwitchChatMessage's response fields that callers use.
type ChatResult struct {
	Error         bool
	Message       string
	Status        int
	Type          string
	Reason        string
	Outcome       string // sent | held | rejected | no_token | exception
	MessageID     string
	TwitchMessage string
	Data          any
}

type chatMessageBody struct {
	BroadcasterID string `json:"broadcaster_id"`
	SenderID      string `json:"sender_id"`
	Message       string `json:"message"`
	ForSourceOnly bool   `json:"for_source_only"`
}

// Sender sends system chat messages through the shared Twitch integration and
// records the same bot_message activity rows as send_message.chat.ts.
type Sender struct {
	env      *platform.Env
	activity ActivityRecorder
}

// NewSender creates a chat sender for env.
func NewSender(env *platform.Env, activity ActivityRecorder) *Sender {
	return &Sender{env: env, activity: activity}
}

// SendChatMessage ports sendTwitchChatMessage for plain system messages with
// no special-command parsing (the temporary-role announcements pass no
// context). Provider and decoding failures return the baseline error result
// rather than throwing.
func (s *Sender) SendChatMessage(ctx context.Context, channelID, message string) ChatResult {
	if ctx == nil {
		ctx = context.Background()
	}
	started := s.now()
	if wire.TrimSpace(message) == "" {
		return ChatResult{
			Error:   false,
			Message: "AST message delivered",
			Status:  http.StatusOK,
			Type:    "success",
			Outcome: "sent",
		}
	}
	if s == nil || s.env == nil || s.env.Twitch == nil {
		return s.failException(ctx, channelID, message, "loading", errors.New("Twitch integration is not configured"), started)
	}

	body := chatMessageBody{
		BroadcasterID: channelID,
		SenderID:      chatSenderID,
		Message:       message,
		ForSourceOnly: true,
	}
	response, err := s.env.Twitch.Helix(
		ctx,
		platform.TwitchAuth{Kind: platform.TwitchAuthApp},
		http.MethodPost,
		"chat/messages",
		nil,
		body,
	)
	durationMs := s.now().Sub(started).Milliseconds()
	if err != nil {
		var authErr *twitchclient.AuthError
		if errors.As(err, &authErr) && authErr.Kind == platform.TwitchAuthApp {
			return s.noToken(ctx, channelID, message, authErr, started)
		}
		return s.failException(ctx, channelID, message, "loading", err, started)
	}

	var payload any
	if decodeErr := json.Unmarshal(response.Body, &payload); decodeErr != nil {
		return s.failException(ctx, channelID, message, "loading", decodeErr, started)
	}
	if response.Status < http.StatusOK || response.Status >= http.StatusMultipleChoices {
		if payload == nil {
			return s.failException(ctx, channelID, message, "loading", errors.New("Twitch returned an empty response"), started)
		}
		messageText := doc.String(payload, "message")
		twitchError := doc.String(payload, "error")
		s.log(ctx, platform.LogLevelError, "sendTwitchChatMessage",
			"Twitch rejected the chat message",
			map[string]any{
				"function":       "sendTwitchChatMessage.twitchRejected",
				"channelID":      channelID,
				"sender_id":      chatSenderID,
				"messagePreview": doc.LimitRunes(message, 120),
				"httpStatus":     response.Status,
				"twitchError":    twitchError,
				"twitchMessage":  messageText,
				"tokenSource":    "appToken",
				"timestamp":      isoTimestamp(s.now()),
			},
			channelID,
		)
		result := ChatResult{
			Error:         true,
			Message:       messageText,
			Status:        response.Status,
			Type:          twitchError,
			Outcome:       "rejected",
			TwitchMessage: messageText,
		}
		if s.activity != nil {
			s.activity.RecordBotMessage(ctx, BotMessageActivity{
				ChannelID:     channelID,
				Text:          message,
				Origin:        chatMessageOrigin,
				Outcome:       "failed",
				Reason:        "twitch_rejected",
				HTTPStatus:    response.Status,
				TwitchMessage: messageText,
				DurationMs:    durationMs,
				HasDuration:   true,
			})
		}
		return result
	}

	payloadMap, isObject := payload.(map[string]any)
	if !isObject {
		return s.failException(ctx, channelID, message, "loading", errors.New("Twitch response is not an object"), started)
	}
	rawData, hasData := payloadMap["data"]
	if !hasData || rawData == nil {
		return s.failException(ctx, channelID, message, "loading", errors.New("Twitch response has no data"), started)
	}
	data := doc.Array(payload, "data")
	if len(data) > 0 {
		item := data[0]
		if isSent, ok := doc.Get(item, "is_sent").(bool); ok && !isSent {
			messageID := doc.String(item, "message_id")
			dropMessage := doc.String(item, "drop_reason", "message")
			reason := "Twitch held the message for moderator review (is_sent=false). Bot account may be unverified, new, or triggering AutoMod holds in this channel."
			s.log(ctx, platform.LogLevelError, "sendTwitchChatMessage",
				"Twitch held the chat message for moderation",
				map[string]any{
					"function":        "sendTwitchChatMessage.heldForModeration",
					"channelID":       channelID,
					"sender_id":       chatSenderID,
					"messagePreview":  doc.LimitRunes(message, 120),
					"httpStatus":      response.Status,
					"twitchMessageId": messageID,
					"twitchIsSent":    false,
					"reason":          reason,
					"tokenSource":     "appToken",
					"timestamp":       isoTimestamp(s.now()),
				},
				channelID,
			)
			result := ChatResult{
				Error:         true,
				Message:       "Message held for moderation review by Twitch",
				Status:        response.Status,
				Type:          "held_for_moderation",
				Reason:        reason,
				Outcome:       "held",
				MessageID:     messageID,
				TwitchMessage: dropMessage,
				Data:          item,
			}
			if s.activity != nil {
				s.activity.RecordBotMessage(ctx, BotMessageActivity{
					ChannelID:     channelID,
					Text:          message,
					Origin:        chatMessageOrigin,
					Outcome:       "blocked",
					Reason:        "held_for_moderation",
					MessageID:     messageID,
					TwitchMessage: dropMessage,
					DurationMs:    durationMs,
					HasDuration:   true,
				})
			}
			return result
		}
	}

	messageID := ""
	var firstItem any
	if len(data) > 0 {
		firstItem = data[0]
		messageID = doc.String(firstItem, "message_id")
	}
	if s.activity != nil {
		s.activity.RecordBotMessage(ctx, BotMessageActivity{
			ChannelID:   channelID,
			Text:        message,
			Origin:      chatMessageOrigin,
			Outcome:     "ok",
			MessageID:   messageID,
			DurationMs:  durationMs,
			HasDuration: true,
		})
	}
	return ChatResult{
		Error:     false,
		Message:   "Message sent",
		Status:    response.Status,
		Type:      "success",
		Outcome:   "sent",
		MessageID: messageID,
		Data:      firstItem,
	}
}

func (s *Sender) noToken(ctx context.Context, channelID, message string, authErr *twitchclient.AuthError, started time.Time) ChatResult {
	messageText := "Failed to get Twitch app token"
	if authErr != nil && authErr.Message != "" {
		messageText = authErr.Message
	}
	status := http.StatusInternalServerError
	if authErr != nil && authErr.Status != 0 {
		status = authErr.Status
	}
	s.log(ctx, platform.LogLevelError, "sendTwitchChatMessage",
		"Failed to get Twitch app token",
		map[string]any{
			"function":       "sendTwitchChatMessage.getAppToken",
			"channelID":      channelID,
			"sender_id":      chatSenderID,
			"messagePreview": doc.LimitRunes(message, 120),
			"error":          messageText,
			"timestamp":      isoTimestamp(s.now()),
		},
		channelID,
	)
	if s.activity != nil {
		s.activity.RecordBotMessage(ctx, BotMessageActivity{
			ChannelID: channelID,
			Text:      message,
			Origin:    chatMessageOrigin,
			Outcome:   "failed",
			Reason:    "no_token",
		})
	}
	return ChatResult{
		Error:   true,
		Message: messageText,
		Status:  status,
		Type:    "error",
		Reason:  messageText,
		Outcome: "no_token",
	}
}

func (s *Sender) failException(ctx context.Context, channelID, message, _ string, err error, started time.Time) ChatResult {
	durationMs := s.now().Sub(started).Milliseconds()
	errorText := ""
	if err != nil {
		errorText = err.Error()
	}
	s.log(ctx, platform.LogLevelError, "sendTwitchChatMessage",
		"Error sending Twitch chat message",
		map[string]any{
			"function":       "sendTwitchChatMessage",
			"channelID":      channelID,
			"sender_id":      chatSenderID,
			"messagePreview": doc.LimitRunes(message, 120),
			"error":          errorText,
			"timestamp":      isoTimestamp(s.now()),
		},
		channelID,
	)
	if s != nil && s.activity != nil {
		s.activity.RecordBotMessage(ctx, BotMessageActivity{
			ChannelID:   channelID,
			Text:        message,
			Origin:      chatMessageOrigin,
			Outcome:     "failed",
			Reason:      "exception",
			DurationMs:  durationMs,
			HasDuration: false,
		})
	}
	return ChatResult{
		Error:   true,
		Message: "Error sending Twitch chat message",
		Status:  http.StatusInternalServerError,
		Type:    "error",
		Reason:  errorText,
		Outcome: "exception",
	}
}

func (s *Sender) now() time.Time {
	if s != nil && s.env != nil && s.env.Clock != nil {
		return s.env.Clock.Now()
	}
	return time.Now()
}

func (s *Sender) log(ctx context.Context, level, worker, message string, fields map[string]any, channelID string) {
	if s == nil || s.env == nil || s.env.Log == nil {
		return
	}
	_ = s.env.Log.Log(ctx, level, worker, message, fields, platform.LogOptions{
		Destination: platform.LogDestinationBoth,
		ChannelID:   channelID,
	})
}
