package ast

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"dimacron/internal/ast/state"
	twitchint "dimacron/internal/integrations/twitch"
	"dimacron/internal/platform"
	"dimacron/internal/wire"
)

// DeliveryMessage is a rendered message plus deferred command references.
type DeliveryMessage struct {
	ParsedText        string
	CommandReferences []CommandRef
}

// DeliveryAdapter delivers a rendered message and its references.
type DeliveryAdapter interface {
	Deliver(ctx context.Context, channelID string, message DeliveryMessage, options DeliveryOptions) (DeliveryResult, error)
}

// ChatSendResult is the outcome of one outer chat message send.
type ChatSendResult struct {
	Error         bool
	Message       string
	Type          string
	Status        int
	Outcome       string // sent, held, rejected, no_token, exception
	MessageID     string
	TwitchMessage string
	HTTPStatus    int
	DurationMs    int64
}

// ChatSender is the chat transport boundary.
type ChatSender interface {
	SendChat(ctx context.Context, channelID, text string, options DeliveryOptions) (ChatSendResult, error)
}

const twitchBotAccountID = "698614112"

// DefaultChatSender sends Twitch chat messages through platform.Twitch using
// the baseline app-token chat/messages request.
type DefaultChatSender struct {
	Env *platform.Env
}

func (s *DefaultChatSender) SendChat(ctx context.Context, channelID, text string, options DeliveryOptions) (ChatSendResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	noToken := ChatSendResult{
		Error:   true,
		Message: "Failed to get Twitch app token",
		Status:  500,
		Type:    "error",
		Outcome: "no_token",
	}
	if s == nil || s.Env == nil || s.Env.Twitch == nil {
		return noToken, nil
	}
	started := time.Now()
	body := map[string]any{
		"broadcaster_id":  channelID,
		"sender_id":       twitchBotAccountID,
		"message":         text,
		"for_source_only": true,
	}
	response, err := s.Env.Twitch.Helix(ctx, platform.TwitchAuth{Kind: platform.TwitchAuthApp}, "POST", "chat/messages", nil, body)
	duration := time.Since(started).Milliseconds()
	if err != nil {
		if ctx.Err() != nil {
			return ChatSendResult{}, ctx.Err()
		}
		var authErr *twitchint.AuthError
		if errors.As(err, &authErr) {
			return noToken, nil
		}
		return ChatSendResult{Error: true, Message: "Error sending Twitch chat message", Status: 500, Type: "error", Outcome: "exception", DurationMs: duration}, nil
	}
	var payload struct {
		Data []struct {
			IsSent     *bool  `json:"is_sent"`
			MessageID  string `json:"message_id"`
			DropReason *struct {
				Message string `json:"message"`
			} `json:"drop_reason"`
		} `json:"data"`
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(response.Body, &payload); err != nil {
		if ctx.Err() != nil {
			return ChatSendResult{}, ctx.Err()
		}
		return ChatSendResult{Error: true, Message: "Error sending Twitch chat message", Status: 500, Type: "error", Outcome: "exception", DurationMs: duration}, nil
	}
	if response.Status < 200 || response.Status > 299 {
		return ChatSendResult{
			Error:      true,
			Message:    payload.Message,
			Status:     response.Status,
			Type:       payload.Error,
			Outcome:    "rejected",
			HTTPStatus: response.Status,
			DurationMs: duration,
		}, nil
	}
	if len(payload.Data) > 0 {
		item := payload.Data[0]
		if item.IsSent != nil && !*item.IsSent {
			twitchMessage := ""
			if item.DropReason != nil {
				twitchMessage = item.DropReason.Message
			}
			return ChatSendResult{
				Error:         true,
				Message:       "Message held for moderation review by Twitch",
				Status:        response.Status,
				Type:          "held_for_moderation",
				Outcome:       "held",
				MessageID:     item.MessageID,
				TwitchMessage: twitchMessage,
				HTTPStatus:    response.Status,
				DurationMs:    duration,
			}, nil
		}
		return ChatSendResult{
			Error:      false,
			Message:    "Message sent",
			Status:     response.Status,
			Type:       "success",
			Outcome:    "sent",
			MessageID:  item.MessageID,
			DurationMs: duration,
		}, nil
	}
	return ChatSendResult{Error: false, Message: "Message sent", Status: response.Status, Type: "success", Outcome: "sent", DurationMs: duration}, nil
}

// DefaultDelivery mirrors ast_command_delivery.ts: it sends the trimmed outer
// message first, stops before refs on send error, then drains refs once in
// authored order and recursively delivers successful reference results.
type DefaultDelivery struct {
	Env      *platform.Env
	Store    state.Store
	Accounts AccountLookup
	Renderer CommandRenderer
	Sender   ChatSender
	Executor CommandReferenceExecutor
	Activity ActivityRecorder
	Clock    platform.Clock
	Logger   platform.Logger
}

// NewDefaultDelivery builds the real default delivery implementation.
func NewDefaultDelivery(env *platform.Env, store state.Store, accounts AccountLookup, renderer CommandRenderer, logger platform.Logger) *DefaultDelivery {
	delivery := &DefaultDelivery{Env: env, Store: store, Accounts: accounts, Renderer: renderer, Logger: logger}
	if env != nil && env.Clock != nil {
		delivery.Clock = env.Clock
	}
	if delivery.Accounts == nil {
		delivery.Accounts = NewDefaultAccountLookup(env)
	}
	if delivery.Sender == nil {
		delivery.Sender = &DefaultChatSender{Env: env}
	}
	if delivery.Executor == nil {
		delivery.Executor = &DefaultReferenceExecutor{
			Env: env, Store: store, Accounts: delivery.Accounts, Renderer: renderer, Clock: delivery.Clock, Logger: logger,
		}
	}
	if delivery.Activity == nil {
		delivery.Activity = NewMongoActivityRecorder(env)
	}
	return delivery
}

func (d *DefaultDelivery) now() time.Time {
	if d.Clock != nil {
		return d.Clock.Now()
	}
	return time.Now()
}

func (d *DefaultDelivery) recordActivity(ctx context.Context, input ActivityInput) {
	if d == nil || d.Activity == nil || !ActivityLogEnabled(d.Env) {
		return
	}
	defer func() { _ = recover() }()
	if ctx == nil {
		ctx = context.Background()
	}
	_ = d.Activity.Record(context.WithoutCancel(ctx), input)
}

func chatOrigin(origin string) string {
	switch origin {
	case "command", "timer", "alert", "ai", "moderation", "follow_defense", "redemption", "system", "bot":
		return origin
	default:
		return "bot"
	}
}

func actorFromStringMap(event map[string]any) Actor {
	textValue := func(keys ...string) string {
		for _, key := range keys {
			if raw, ok := event[key]; ok {
				if value, ok := raw.(string); ok && value != "" {
					return value
				}
			}
		}
		return ""
	}
	id := textValue("chatter_user_id", "user_id")
	login := textValue("chatter_user_login", "user_login")
	name := textValue("chatter_user_name", "user_name")
	if id == "" && login == "" && name == "" {
		return Actor{}
	}
	return Actor{ID: id, Login: login, Name: name}
}

func eventMessageText(event map[string]any) string {
	if event == nil {
		return ""
	}
	if raw, ok := event["message"]; ok {
		if message, ok := raw.(map[string]any); ok {
			if text, ok := message["text"].(string); ok {
				return text
			}
		}
	}
	return ""
}

func eventMessageID(event map[string]any) string {
	if event == nil {
		return ""
	}
	if text, ok := event["message_id"].(string); ok {
		return text
	}
	return ""
}

func resultOutcome(result ChatSendResult) (outcome, reason string) {
	switch result.Outcome {
	case "sent":
		return "ok", ""
	case "held":
		return "blocked", "held_for_moderation"
	case "rejected":
		return "failed", "twitch_rejected"
	case "no_token":
		return "failed", "no_token"
	case "exception":
		return "failed", "exception"
	}
	if !result.Error {
		return "ok", ""
	}
	switch result.Type {
	case "held_for_moderation":
		return "blocked", "held_for_moderation"
	case "no_token":
		return "failed", "no_token"
	}
	if result.HTTPStatus > 0 || result.Status >= 400 {
		return "failed", "twitch_rejected"
	}
	return "failed", "error"
}

func commandResultOutcome(resultType string, failed bool) (string, string, bool) {
	if !failed {
		return "ok", "", true
	}
	switch resultType {
	case "command_not_found":
		return "", "", false
	case "command_cooldown":
		return "skipped", "cooldown", true
	case "command_disabled":
		return "skipped", "disabled", true
	case "permission_denied":
		return "blocked", "permission_denied", true
	default:
		if resultType == "" {
			return "failed", "error", true
		}
		return "failed", resultType, true
	}
}

// Deliver implements DeliveryAdapter.
func (d *DefaultDelivery) Deliver(ctx context.Context, channelID string, message DeliveryMessage, options DeliveryOptions) (DeliveryResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return DeliveryResult{}, err
	}
	references := make([]CommandRef, len(message.CommandReferences))
	copy(references, message.CommandReferences)
	text := wire.TrimSpace(message.ParsedText)
	sentCount := 0
	attempted := false

	if options.ChatEnabled && text != "" {
		attempted = true
		started := d.now()
		sender := d.Sender
		if sender == nil {
			if d.Env != nil {
				sender = &DefaultChatSender{Env: d.Env}
			}
		}
		var sent ChatSendResult
		var err error
		if sender == nil {
			sent = ChatSendResult{Error: true, Message: "Error sending Twitch chat message", Status: 500, Type: "error", Outcome: "exception"}
		} else {
			sent, err = sender.SendChat(ctx, channelID, text, options)
		}
		if err != nil {
			if ctx.Err() != nil {
				return DeliveryResult{}, err
			}
			sent = ChatSendResult{Error: true, Message: "Error sending Twitch chat message", Status: 500, Type: "error", Outcome: "exception"}
		}
		duration := d.now().Sub(started).Milliseconds()
		d.recordBotMessage(ctx, channelID, text, options, sent, duration)
		if sent.Error {
			return DeliveryResult{
				Attempted: true,
				Error:     true,
				Message:   sent.Message,
				Type:      sent.Type,
				Status:    sent.Status,
				Sent:      0,
			}, nil
		}
		sentCount++
	}

	parentPath := options.ReferencePath
	for index, request := range references {
		if err := ctx.Err(); err != nil {
			return DeliveryResult{}, err
		}
		startedAt := d.now()
		path := parentPath + "/" + strconv.Itoa(index)
		recorded := false
		record := func(outcome, reason, errorMessage string) {
			if outcome == "" {
				return
			}
			recorded = true
			input := ActivityInput{
				Kind:       "command",
				Name:       "!" + request.CommandName,
				ChannelID:  request.ChannelID,
				Outcome:    outcome,
				Reason:     reason,
				Actor:      actorFromStringMap(request.EventData),
				Text:       eventMessageText(request.EventData),
				Ref:        eventMessageID(request.EventData),
				DurationMs: d.now().Sub(startedAt).Milliseconds(),
				Service:    "cron",
				At:         d.now(),
			}
			key := path + ":" + strings.ToLower(request.CommandName)
			if input.Ref != "" {
				input.DedupeKey = input.Ref + ":reference:" + key
			}
			if outcome == "failed" && errorMessage != "" {
				input.Data = map[string]any{"trigger": "reference", "error": errorMessage}
			} else {
				input.Data = map[string]any{"trigger": "reference"}
			}
			d.recordActivity(ctx, input)
		}
		executor := d.Executor
		if executor == nil {
			return DeliveryResult{}, nilDefaultDeliveryError()
		}
		result, err := executor.ExecuteReference(ctx, request)
		if err != nil {
			if ctx.Err() != nil {
				return DeliveryResult{}, ctx.Err()
			}
			if !recorded {
				record("failed", "error", wire.TrimSpace(err.Error()))
			}
			continue
		}
		outcome, reason, shouldRecord := commandResultOutcome(result.Type, result.Error)
		if shouldRecord {
			errorMessage := ""
			if outcome == "failed" {
				errorMessage = wire.TrimSpace(result.Message)
			}
			record(outcome, reason, errorMessage)
		}
		if result.Error {
			continue
		}
		childResult, err := d.Deliver(ctx, request.ChannelID, DeliveryMessage{
			ParsedText:        result.Message,
			CommandReferences: result.CommandReferences,
		}, DeliveryOptions{
			ChatEnabled:   options.ChatEnabled,
			Origin:        "command",
			Actor:         actorFromStringMap(request.EventData),
			ReferencePath: path,
		})
		if err != nil {
			if ctx.Err() != nil {
				return DeliveryResult{}, ctx.Err()
			}
			if !recorded {
				record("failed", "error", wire.TrimSpace(err.Error()))
			}
			continue
		}
		if childResult.Attempted {
			attempted = true
		}
		if childResult.Error {
			return DeliveryResult{
				Attempted: true,
				Error:     true,
				Message:   childResult.Message,
				Type:      childResult.Type,
				Status:    childResult.Status,
				Sent:      childResult.Sent,
			}, nil
		}
		sentCount += childResult.Sent
	}
	return DeliveryResult{
		Attempted: attempted,
		Error:     false,
		Message:   "AST message delivered",
		Status:    200,
		Sent:      sentCount,
	}, nil
}

func (d *DefaultDelivery) recordBotMessage(ctx context.Context, channelID, text string, options DeliveryOptions, result ChatSendResult, durationMs int64) {
	origin := chatOrigin(options.Origin)
	outcome, reason := resultOutcome(result)
	data := map[string]any{"origin": origin}
	if result.MessageID != "" {
		data["messageId"] = result.MessageID
	}
	if result.Outcome == "rejected" && result.HTTPStatus > 0 {
		data["httpStatus"] = result.HTTPStatus
	}
	if result.TwitchMessage != "" {
		data["twitchMessage"] = result.TwitchMessage
	}
	d.recordActivity(ctx, ActivityInput{
		Kind:       "bot_message",
		Name:       origin,
		ChannelID:  channelID,
		Outcome:    outcome,
		Reason:     reason,
		Actor:      options.Actor,
		Text:       text,
		Ref:        result.MessageID,
		DurationMs: durationMs,
		Data:       data,
		Service:    "cron",
		At:         d.now(),
	})
}

func nilDefaultDeliveryError() error {
	return defaultDeliveryError{}
}

type defaultDeliveryError struct{}

func (defaultDeliveryError) Error() string { return "ast: nil command reference executor" }
