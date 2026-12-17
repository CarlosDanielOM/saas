package functions

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/doc"
	twitchint "dimacron/internal/integrations/twitch"
	"dimacron/internal/platform"
)

type chatSendResult struct {
	Error         bool
	Message       string
	Status        int
	Type          string
	Reason        string
	Outcome       string
	MessageID     string
	TwitchMessage string
	HTTPStatus    int
	DurationMs    int64
	Raw           map[string]any
	IsSent        *bool
	Origin        string
	Actor         ast.Actor
	ReplyTo       string
}

type chatDeliveryOptions struct {
	Origin  string
	Actor   ast.Actor
	ReplyTo string
}

func chatDeliveryOrigin(origin string) string {
	switch origin {
	case "command", "timer", "alert", "ai", "moderation", "follow_defense", "redemption", "system", "bot":
		return origin
	default:
		return "bot"
	}
}

func chatAnnouncementColorToken(raw string) (string, string, bool) {
	fields := chatFields(raw)
	first := ""
	if len(fields) > 0 {
		first = fields[0]
	}
	switch strings.ToLower(first) {
	case "blue", "green", "orange", "purple", "primary":
		return strings.ToLower(first), first, true
	default:
		return "primary", first, false
	}
}

func chatSendAnnouncement(ctx context.Context, env *platform.Env, channelID, message, color string) chatSendResult {
	if env == nil || env.Twitch == nil {
		return chatSendResult{Error: true, Message: "Internal server error", Status: 500, Type: "error"}
	}
	query := url.Values{}
	query.Set("broadcaster_id", channelID)
	query.Set("moderator_id", chatBotAccountID)
	body := struct {
		Message string `json:"message"`
		Color   string `json:"color"`
	}{Message: message, Color: color}
	response, err := twitchDirectHelix(
		ctx,
		env.Twitch,
		platform.TwitchAuth{Kind: platform.TwitchAuthModerator},
		http.MethodPost,
		"chat/announcements",
		query,
		body,
	)
	if err != nil {
		if ctx != nil && ctx.Err() != nil {
			return chatSendResult{Error: true, Message: "Internal server error", Status: 500, Type: "error"}
		}
		var authErr *twitchint.AuthError
		if errors.As(err, &authErr) {
			messageText := authErr.Message
			if messageText == "" {
				messageText = "Internal server error"
			}
			return chatSendResult{Error: true, Message: messageText, Status: 403, Type: "error"}
		}
		logAstError(ctx, env, platform.LogLevelError, "sendAnnouncement", "sendAnnouncement failed", map[string]any{
			"function":    "sendAnnouncement",
			"channelID":   channelID,
			"moderatorID": chatBotAccountID,
			"operation":   "send_announcement",
			"apiEndpoint": "chat/announcements",
			"method":      http.MethodPost,
			"error":       err.Error(),
		})
		return chatSendResult{Error: true, Message: "Internal server error", Status: 500, Type: "error"}
	}
	if response.Status != http.StatusNoContent {
		payload, ok := chatDecodeJSONMap(response.Body)
		if !ok {
			return chatSendResult{Error: true, Message: "Internal server error", Status: 500, Type: "error"}
		}
		messageText := chatJSONFieldString(payload, "message")
		if messageText == "" {
			messageText = "Failed to send announcement"
		}
		return chatSendResult{
			Error:   true,
			Message: messageText,
			Status:  response.Status,
			Type:    chatJSONFieldString(payload, "error"),
		}
	}
	return chatSendResult{Error: false, Message: "Announcement sent"}
}

func chatAnnounceHandler(ctx context.Context, call *ast.Call, args []ast.Value) (ast.Value, error) {
	parts := make([]string, 0, len(args))
	for _, arg := range args {
		parts = append(parts, ValueString(arg))
	}
	raw := chatTrimJS(strings.Join(parts, " "))
	color, first, hasColor := chatAnnouncementColorToken(raw)
	message := raw
	if hasColor && len(first) <= len(raw) {
		message = chatTrimJS(raw[len(first):])
	}
	if message == "" {
		return "Usage: $(announce [blue|green|orange|purple|primary] message)", nil
	}
	if RuneLength(message) > 500 {
		return "announce: message must be at most 500 characters", nil
	}
	channelID := ""
	if call != nil && call.Context != nil {
		channelID = call.Context.BroadcasterID
	}
	var env *platform.Env
	if call != nil {
		env = call.Env
	}
	result := chatSendAnnouncement(ctx, env, channelID, message, color)
	if result.Error {
		return message, nil
	}
	return "", nil
}

func chatNormalizeTarget(value any) string {
	login := chatTrimJS(ValueString(value))
	login = strings.TrimPrefix(login, "@")
	login = strings.ToLower(login)
	if len(login) < 1 || len(login) > 25 {
		return ""
	}
	for i := 0; i < len(login); i++ {
		ch := login[i]
		if (ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9') || ch == '_' {
			continue
		}
		return ""
	}
	return login
}

type chatTargetUserCacheEntry struct {
	User map[string]any
}

func chatLookupUserByLogin(ctx context.Context, env *platform.Env, login string) map[string]any {
	if env == nil || env.Twitch == nil {
		return nil
	}
	query := url.Values{}
	query.Set("login", login)
	response, err := twitchDirectHelix(
		ctx,
		env.Twitch,
		platform.TwitchAuth{Kind: platform.TwitchAuthApp},
		http.MethodGet,
		"users",
		query,
		nil,
	)
	if err != nil {
		if ctx == nil || ctx.Err() == nil {
			logAstError(ctx, env, platform.LogLevelError, "getTwitchUserByLogin", "getTwitchUserByLogin failed", map[string]any{
				"function": "getTwitchUserByLogin",
				"login":    login,
				"error":    err.Error(),
			})
		}
		return nil
	}
	payload, ok := chatDecodeJSONMap(response.Body)
	if !ok {
		return nil
	}
	if response.Status < 200 || response.Status >= 300 || Truthy(payload["error"]) {
		return nil
	}
	items, ok := payload["data"].([]any)
	if !ok || len(items) == 0 {
		return nil
	}
	user, ok := items[0].(map[string]any)
	if !ok || user == nil {
		return nil
	}
	if !Truthy(user["id"]) {
		return nil
	}
	return user
}

func chatTargetUser(ctx context.Context, call *ast.Call, value any) map[string]any {
	login := chatNormalizeTarget(value)
	if login == "" || call == nil || call.Context == nil {
		return nil
	}
	reads := sharedReads(call.Context)
	key := "chat:shoutout:target-user:" + login
	if reads != nil {
		if cached, ok := reads[key]; ok {
			if entry, okEntry := cached.(chatTargetUserCacheEntry); okEntry {
				return entry.User
			}
		}
	}
	user := chatLookupUserByLogin(ctx, call.Env, login)
	if user != nil {
		if id := ValueString(user["id"]); id == "" || !Truthy(user["id"]) {
			user = nil
		}
	}
	if reads != nil {
		reads[key] = chatTargetUserCacheEntry{User: user}
	}
	return user
}

func chatSendShoutout(ctx context.Context, env *platform.Env, channelID, streamerID string) chatSendResult {
	if env == nil || env.Twitch == nil {
		return chatSendResult{Error: true, Message: "Internal server error", Status: 500, Type: "error"}
	}
	query := url.Values{}
	query.Set("from_broadcaster_id", channelID)
	query.Set("to_broadcaster_id", streamerID)
	query.Set("moderator_id", chatBotAccountID)
	response, err := twitchDirectHelix(
		ctx,
		env.Twitch,
		platform.TwitchAuth{Kind: platform.TwitchAuthModerator},
		http.MethodPost,
		"chat/shoutouts",
		query,
		nil,
	)
	if err != nil {
		if ctx != nil && ctx.Err() != nil {
			return chatSendResult{Error: true, Message: "Internal server error", Status: 500, Type: "error"}
		}
		var authErr *twitchint.AuthError
		if errors.As(err, &authErr) {
			messageText := authErr.Message
			if messageText == "" {
				messageText = "Internal server error"
			}
			return chatSendResult{Error: true, Message: messageText, Status: 403, Type: "error"}
		}
		logAstError(ctx, env, platform.LogLevelError, "sendShoutout", "sendShoutout failed", map[string]any{
			"function":    "sendShoutout",
			"channelID":   channelID,
			"streamerID":  streamerID,
			"moderatorID": chatBotAccountID,
			"error":       err.Error(),
		})
		return chatSendResult{Error: true, Message: "Internal server error", Status: 500, Type: "error"}
	}
	if response.Status != http.StatusNoContent {
		payload, ok := chatDecodeJSONMap(response.Body)
		if !ok {
			return chatSendResult{Error: true, Message: "Internal server error", Status: 500, Type: "error"}
		}
		messageText := chatJSONFieldString(payload, "message")
		if messageText == "" {
			messageText = "Failed to send shoutout"
		}
		return chatSendResult{
			Error:   true,
			Message: messageText,
			Status:  response.Status,
			Type:    chatJSONFieldString(payload, "error"),
		}
	}
	return chatSendResult{Error: false, Message: "Shoutout sent"}
}

func chatShoutoutHandler(ctx context.Context, call *ast.Call, args []ast.Value) (ast.Value, error) {
	user := chatTargetUser(ctx, call, Arg(args, 0))
	if user == nil {
		return "", nil
	}
	id := ValueString(user["id"])
	if id == "" {
		return "", nil
	}
	channelID := ""
	var env *platform.Env
	if call != nil {
		env = call.Env
		if call.Context != nil {
			channelID = call.Context.BroadcasterID
		}
	}
	_ = chatSendShoutout(ctx, env, channelID, id)
	return "", nil
}

func chatEventActorFromEventData(eventData map[string]any) ast.Actor {
	if eventData == nil {
		return ast.Actor{}
	}
	textValue := func(keys ...string) string {
		for _, key := range keys {
			value, exists := eventData[key]
			if !exists || value == nil {
				continue
			}
			if text, ok := value.(string); ok && text != "" {
				return text
			}
		}
		return ""
	}
	return ast.Actor{
		ID:    textValue("chatter_user_id", "user_id"),
		Login: textValue("chatter_user_login", "user_login"),
		Name:  textValue("chatter_user_name", "user_name"),
	}
}

func chatBotMessageActivity(channelID, message string, result chatSendResult, at time.Time) ast.ActivityInput {
	origin := chatDeliveryOrigin(result.Origin)
	outcome, reason := "ok", ""
	switch result.Outcome {
	case "sent":
		outcome, reason = "ok", ""
	case "held":
		outcome, reason = "blocked", "held_for_moderation"
	case "rejected":
		outcome, reason = "failed", "twitch_rejected"
	case "no_token":
		outcome, reason = "failed", "no_token"
	case "exception":
		outcome, reason = "failed", "exception"
	default:
		if result.Error {
			outcome, reason = "failed", "error"
		}
	}
	data := map[string]any{"origin": origin}
	if result.MessageID != "" {
		data["messageId"] = result.MessageID
	}
	if result.ReplyTo != "" {
		data["replyTo"] = result.ReplyTo
	}
	if result.Outcome == "rejected" && result.HTTPStatus > 0 {
		data["httpStatus"] = result.HTTPStatus
	}
	if result.TwitchMessage != "" {
		data["twitchMessage"] = result.TwitchMessage
	}
	return ast.ActivityInput{
		Kind:       "bot_message",
		Name:       origin,
		ChannelID:  channelID,
		Outcome:    outcome,
		Reason:     reason,
		Actor:      result.Actor,
		Text:       message,
		Ref:        result.MessageID,
		DurationMs: result.DurationMs,
		Data:       data,
		At:         at,
		Service:    "cron",
	}
}

func chatSendTwitchChatMessage(ctx context.Context, env *platform.Env, channelID, message string) chatSendResult {
	return chatSendTwitchChatMessageWithDelivery(ctx, env, channelID, message, chatDeliveryOptions{})
}

func chatSendTwitchChatMessageWithDelivery(ctx context.Context, env *platform.Env, channelID, message string, options chatDeliveryOptions) chatSendResult {
	origin := chatDeliveryOrigin(options.Origin)
	if chatTrimJS(message) == "" {
		return chatSendResult{
			Error:   false,
			Message: "AST message delivered",
			Status:  200,
			Type:    "success",
			Outcome: "sent",
			Origin:  origin,
			Actor:   options.Actor,
			ReplyTo: options.ReplyTo,
		}
	}
	started := platform.Now(env)
	record := func(result chatSendResult) chatSendResult {
		result.Origin = origin
		result.Actor = options.Actor
		result.ReplyTo = options.ReplyTo
		input := chatBotMessageActivity(channelID, message, result, platform.Now(env))
		chatRecordActivity(ctx, env, input)
		return result
	}
	noToken := func() chatSendResult {
		messageText := "Failed to get Twitch app token"
		logAstError(ctx, env, platform.LogLevelError, "sendTwitchChatMessage", "Failed to get Twitch app token", map[string]any{
			"function":       "sendTwitchChatMessage.getAppToken",
			"channelID":      channelID,
			"sender_id":      chatBotAccountID,
			"messagePreview": doc.LimitRunes(message, 120),
			"error":          messageText,
		})
		return record(chatSendResult{
			Error:   true,
			Message: messageText,
			Status:  500,
			Type:    "error",
			Reason:  messageText,
			Outcome: "no_token",
		})
	}
	if env == nil || env.Twitch == nil {
		return noToken()
	}
	body := map[string]any{
		"broadcaster_id":  channelID,
		"sender_id":       chatBotAccountID,
		"message":         message,
		"for_source_only": true,
	}
	response, err := twitchDirectHelix(
		ctx,
		env.Twitch,
		platform.TwitchAuth{Kind: platform.TwitchAuthApp},
		http.MethodPost,
		"chat/messages",
		nil,
		body,
	)
	if err != nil {
		var authErr *twitchint.AuthError
		if errors.As(err, &authErr) {
			return noToken()
		}
		duration := platform.Now(env).Sub(started).Milliseconds()
		errorText := ""
		if err != nil {
			errorText = err.Error()
		}
		logAstError(ctx, env, platform.LogLevelError, "sendTwitchChatMessage", "Error sending Twitch chat message", map[string]any{
			"function":       "sendTwitchChatMessage",
			"channelID":      channelID,
			"sender_id":      chatBotAccountID,
			"messagePreview": doc.LimitRunes(message, 120),
			"error":          errorText,
		})
		return record(chatSendResult{
			Error:      true,
			Message:    "Error sending Twitch chat message",
			Status:     500,
			Type:       "error",
			Reason:     errorText,
			Outcome:    "exception",
			DurationMs: duration,
		})
	}
	payload, ok := chatDecodeJSONMap(response.Body)
	if !ok {
		duration := platform.Now(env).Sub(started).Milliseconds()
		logAstError(ctx, env, platform.LogLevelError, "sendTwitchChatMessage", "Error sending Twitch chat message", map[string]any{
			"function":       "sendTwitchChatMessage",
			"channelID":      channelID,
			"sender_id":      chatBotAccountID,
			"messagePreview": doc.LimitRunes(message, 120),
			"error":          "invalid Twitch response",
		})
		return record(chatSendResult{
			Error:      true,
			Message:    "Error sending Twitch chat message",
			Status:     500,
			Type:       "error",
			Reason:     "invalid Twitch response",
			Outcome:    "exception",
			DurationMs: duration,
		})
	}
	duration := platform.Now(env).Sub(started).Milliseconds()
	if response.Status < 200 || response.Status > 299 {
		messageValue := chatJSONFieldString(payload, "message")
		if messageValue == "" {
			if _, exists := payload["message"]; !exists {
				messageValue = "undefined"
			}
		}
		twitchMessage := ""
		if raw, exists := payload["message"]; exists {
			if text, okText := raw.(string); okText {
				twitchMessage = text
			}
		}
		logAstError(ctx, env, platform.LogLevelError, "sendTwitchChatMessage", "Twitch rejected the chat message", map[string]any{
			"function":       "sendTwitchChatMessage.twitchRejected",
			"channelID":      channelID,
			"sender_id":      chatBotAccountID,
			"messagePreview": doc.LimitRunes(message, 120),
			"httpStatus":     response.Status,
			"twitchError":    chatJSONFieldString(payload, "error"),
			"twitchMessage":  twitchMessage,
			"tokenSource":    "appToken",
		})
		return record(chatSendResult{
			Error:         true,
			Message:       messageValue,
			Status:        response.Status,
			Type:          chatJSONFieldString(payload, "error"),
			Outcome:       "rejected",
			TwitchMessage: twitchMessage,
			HTTPStatus:    response.Status,
			DurationMs:    duration,
		})
	}
	var firstItem map[string]any
	if rawData, okData := payload["data"].([]any); okData && len(rawData) > 0 {
		if item, okItem := rawData[0].(map[string]any); okItem {
			firstItem = item
		}
	}
	if firstItem != nil {
		if isSent, okBool := firstItem["is_sent"].(bool); okBool && !isSent {
			messageID := chatJSONFieldString(firstItem, "message_id")
			twitchMessage := ""
			if drop, okDrop := firstItem["drop_reason"].(map[string]any); okDrop {
				twitchMessage = chatJSONFieldString(drop, "message")
			}
			reason := "Twitch held the message for moderator review (is_sent=false). Bot account may be unverified, new, or triggering AutoMod holds in this channel."
			logAstError(ctx, env, platform.LogLevelError, "sendTwitchChatMessage", "Twitch held the chat message for moderation", map[string]any{
				"function":        "sendTwitchChatMessage.heldForModeration",
				"channelID":       channelID,
				"sender_id":       chatBotAccountID,
				"messagePreview":  doc.LimitRunes(message, 120),
				"httpStatus":      response.Status,
				"twitchMessageId": messageID,
				"twitchIsSent":    false,
				"reason":          reason,
				"tokenSource":     "appToken",
			})
			isSentValue := false
			return record(chatSendResult{
				Error:         true,
				Message:       "Message held for moderation review by Twitch",
				Status:        response.Status,
				Type:          "held_for_moderation",
				Reason:        reason,
				Outcome:       "held",
				MessageID:     messageID,
				TwitchMessage: twitchMessage,
				HTTPStatus:    response.Status,
				DurationMs:    duration,
				Raw:           firstItem,
				IsSent:        &isSentValue,
			})
		}
	}
	messageID := ""
	if firstItem != nil {
		messageID = chatJSONFieldString(firstItem, "message_id")
	}
	var isSentValue *bool
	if firstItem != nil {
		if flag, okBool := firstItem["is_sent"].(bool); okBool {
			copy := flag
			isSentValue = &copy
		}
	}
	return record(chatSendResult{
		Error:      false,
		Message:    "Message sent",
		Status:     response.Status,
		Type:       "success",
		Outcome:    "sent",
		MessageID:  messageID,
		DurationMs: duration,
		Raw:        firstItem,
		IsSent:     isSentValue,
	})
}

func chatChatSendHandler(ctx context.Context, call *ast.Call, args []ast.Value) (ast.Value, error) {
	if len(args) == 0 {
		return "", nil
	}
	message := chatTrimJS(ValueString(args[0]))
	if message == "" {
		return "", nil
	}
	channelID := ""
	var env *platform.Env
	if call != nil {
		env = call.Env
		if call.Context != nil {
			channelID = call.Context.BroadcasterID
		}
	}
	result := chatSendTwitchChatMessage(ctx, env, channelID, message)
	if result.Error {
		return "chat.send: " + result.Message, nil
	}
	return "", nil
}
