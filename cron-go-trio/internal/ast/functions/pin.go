package functions

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/twitch"
)

const (
	pinMinDurationSeconds = 30
	pinMaxDurationSeconds = 1800
	pinRequestTimeout     = 10 * time.Second
)

type pinChatMessage struct {
	MessageID string `json:"message_id"`
}

type pinListResult struct {
	Error   bool
	Message string
	Status  int
	Type    string
	Data    []pinChatMessage
}

type pinMutationResult struct {
	Error   bool
	Message string
	Status  int
	Type    string
}

type pinBackend interface {
	LogError(message string, fields core.Fields)
	SendChatMessage(ctx context.Context, channelID, message string) twitch.ChatResult
	GetPinnedChatMessage(ctx context.Context, channelID string) pinListResult
	PinChatMessage(ctx context.Context, channelID, messageID string, duration *int) pinMutationResult
	UpdatePinnedChatMessage(ctx context.Context, channelID, messageID string, duration *int) pinMutationResult
	UnpinChatMessage(ctx context.Context, channelID, messageID string) pinMutationResult
}

type pinLiveBackend struct {
	livePlatform
}

func newPinLiveBackend(d Deps) *pinLiveBackend {
	return &pinLiveBackend{livePlatform{deps: d}}
}

func (b *pinLiveBackend) SendChatMessage(ctx context.Context, channelID, message string) twitch.ChatResult {
	client := b.twitchClient()
	if client == nil {
		return twitch.ChatResult{Error: true, Message: "Internal server error", Status: http.StatusInternalServerError, Type: "error"}
	}
	return client.SendChatMessage(ctx, channelID, message, "")
}

type pinHelixPayload struct {
	Data    json.RawMessage `json:"data"`
	Error   string          `json:"error"`
	Message string          `json:"message"`
	Status  int             `json:"status"`
}

func pinReadPayload(resp *twitch.Response) pinHelixPayload {
	if len(resp.Body) == 0 {
		return pinHelixPayload{
			Error:   "empty_response",
			Message: "Twitch API returned an empty response",
			Status:  resp.Status,
		}
	}
	var payload pinHelixPayload
	if err := json.Unmarshal(resp.Body, &payload); err != nil {
		return pinHelixPayload{
			Error:   "parse_error",
			Message: "Failed to parse Twitch response",
			Status:  resp.Status,
		}
	}
	return payload
}

func pinBuildParams(broadcasterID, moderatorID, messageID string, duration *int) url.Values {
	params := url.Values{
		"broadcaster_id": {broadcasterID},
		"moderator_id":   {moderatorID},
	}
	if messageID != "" {
		params.Set("message_id", messageID)
	}
	if duration != nil {
		params.Set("duration_seconds", strconv.Itoa(*duration))
	}
	return params
}

func pinValidateDuration(duration *int) *pinMutationResult {
	if duration == nil {
		return nil
	}
	if *duration < pinMinDurationSeconds || *duration > pinMaxDurationSeconds {
		return &pinMutationResult{
			Error:   true,
			Message: fmt.Sprintf("durationSeconds must be an integer between %d and %d", pinMinDurationSeconds, pinMaxDurationSeconds),
			Status:  http.StatusBadRequest,
			Type:    "validation_error",
		}
	}
	return nil
}

func pinValidateMessageID(messageID string) *pinMutationResult {
	if doc.TrimSpace(messageID) == "" {
		return &pinMutationResult{
			Error:   true,
			Message: "messageID is required and must be a non-empty string",
			Status:  http.StatusBadRequest,
			Type:    "validation_error",
		}
	}
	return nil
}

func (b *pinLiveBackend) botCredential(ctx context.Context, fnName, channelID string) (twitch.Credential, *pinMutationResult) {
	client := b.twitchClient()
	if client == nil {
		return twitch.Credential{}, &pinMutationResult{
			Error:   true,
			Message: "Internal server error",
			Status:  http.StatusInternalServerError,
			Type:    "error",
		}
	}
	cred, err := client.BotCredential(ctx)
	if err != nil {
		msg := moderationAuthMessage(err)
		b.LogError("Failed to get Twitch bot header", core.Fields{
			"function":    fnName,
			"channelID":   channelID,
			"moderatorID": twitch.BotAccountID,
			"operation":   "get_twitch_bot_header",
			"error":       msg,
		})
		return twitch.Credential{}, &pinMutationResult{
			Error:   true,
			Message: msg,
			Status:  http.StatusForbidden,
			Type:    "error",
		}
	}
	return cred, nil
}

func (b *pinLiveBackend) GetPinnedChatMessage(ctx context.Context, channelID string) pinListResult {
	cred, authErr := b.botCredential(ctx, "getPinnedChatMessage", channelID)
	if authErr != nil {
		return pinListResult{Error: true, Message: authErr.Message, Status: authErr.Status, Type: "error"}
	}
	resp, err := b.twitchClient().Helix(ctx, cred, twitch.Request{
		Method:    http.MethodGet,
		Path:      "chat/pins",
		Query:     pinBuildParams(channelID, twitch.BotAccountID, "", nil),
		Operation: "getPinnedChatMessage",
		Timeout:   pinRequestTimeout,
	})
	if err != nil {
		b.LogError("Error getting pinned chat message", core.Fields{
			"function":    "getPinnedChatMessage",
			"channelID":   channelID,
			"moderatorID": twitch.BotAccountID,
			"operation":   "get_pinned_chat_message",
			"apiEndpoint": "chat/pins",
			"method":      http.MethodGet,
			"error":       err.Error(),
		})
		return pinListResult{Error: true, Message: "Internal server error", Status: http.StatusInternalServerError, Type: "error"}
	}
	payload := pinReadPayload(resp)
	if !resp.OK() || payload.Error != "" {
		msg := payload.Message
		if msg == "" {
			msg = "Failed to get pinned chat message"
		}
		b.LogError("Twitch API error getting pinned chat message", core.Fields{
			"function":       "getPinnedChatMessage",
			"channelID":      channelID,
			"moderatorID":    twitch.BotAccountID,
			"operation":      "get_pinned_chat_message",
			"twitchError":    payload.Error,
			"apiEndpoint":    "chat/pins",
			"method":         http.MethodGet,
			"responseStatus": resp.Status,
		})
		return pinListResult{Error: true, Message: msg, Status: resp.Status, Type: payload.Error}
	}
	var messages []pinChatMessage
	if len(payload.Data) > 0 && string(payload.Data) != "null" {
		_ = json.Unmarshal(payload.Data, &messages)
	}
	return pinListResult{
		Error:   false,
		Message: "Pinned chat message retrieved",
		Status:  resp.Status,
		Data:    messages,
	}
}

func (b *pinLiveBackend) mutatePinned(
	ctx context.Context,
	fnName, operation, method, successMsg, failFallback string,
	channelID, messageID string,
	duration *int,
) pinMutationResult {
	if invalid := pinValidateDuration(duration); invalid != nil {
		return *invalid
	}
	if invalid := pinValidateMessageID(messageID); invalid != nil {
		return *invalid
	}
	cred, authErr := b.botCredential(ctx, fnName, channelID)
	if authErr != nil {
		return *authErr
	}
	resp, err := b.twitchClient().Helix(ctx, cred, twitch.Request{
		Method:    method,
		Path:      "chat/pins",
		Query:     pinBuildParams(channelID, twitch.BotAccountID, messageID, duration),
		Operation: fnName,
		Timeout:   pinRequestTimeout,
	})
	if err != nil {
		b.LogError("Error mutating pinned chat message", core.Fields{
			"function":    fnName,
			"channelID":   channelID,
			"moderatorID": twitch.BotAccountID,
			"messageID":   messageID,
			"operation":   operation,
			"apiEndpoint": "chat/pins",
			"method":      method,
			"error":       err.Error(),
		})
		return pinMutationResult{Error: true, Message: "Internal server error", Status: http.StatusInternalServerError, Type: "error"}
	}
	if resp.Status == http.StatusNoContent {
		return pinMutationResult{Error: false, Message: successMsg, Status: http.StatusNoContent, Type: "success"}
	}
	payload := pinReadPayload(resp)
	msg := payload.Message
	if msg == "" {
		msg = failFallback
	}
	b.LogError("Twitch API error mutating pinned chat message", core.Fields{
		"function":       fnName,
		"channelID":      channelID,
		"moderatorID":    twitch.BotAccountID,
		"messageID":      messageID,
		"operation":      operation,
		"twitchError":    payload.Error,
		"apiEndpoint":    "chat/pins",
		"method":         method,
		"responseStatus": resp.Status,
	})
	return pinMutationResult{Error: true, Message: msg, Status: resp.Status, Type: payload.Error}
}

func (b *pinLiveBackend) PinChatMessage(ctx context.Context, channelID, messageID string, duration *int) pinMutationResult {
	return b.mutatePinned(ctx, "pinChatMessage", "pin_chat_message", http.MethodPut,
		"Chat message pinned", "Failed to pin chat message", channelID, messageID, duration)
}

func (b *pinLiveBackend) UpdatePinnedChatMessage(ctx context.Context, channelID, messageID string, duration *int) pinMutationResult {
	return b.mutatePinned(ctx, "updatePinnedChatMessage", "update_pinned_chat_message", http.MethodPatch,
		"Pinned chat message updated", "Failed to update pinned chat message", channelID, messageID, duration)
}

func (b *pinLiveBackend) UnpinChatMessage(ctx context.Context, channelID, messageID string) pinMutationResult {
	return b.mutatePinned(ctx, "unpinChatMessage", "unpin_chat_message", http.MethodDelete,
		"Chat message unpinned", "Failed to unpin chat message", channelID, messageID, nil)
}

func registerPin(r *ast.Registry, d Deps) error {
	return registerPinWithBackend(r, newPinLiveBackend(d))
}

func registerPinWithBackend(r *ast.Registry, b pinBackend) error {
	p := &pinHandlers{backend: b}

	createMeta := ast.Metadata{
		Description:  "Sends a message to chat and pins it. Optional duration in seconds (30-1800) as first argument.",
		Syntax:       "pin.create [duration] message",
		Category:     "pin",
		Examples:     []string{"pin.create Giveaway ends at 9pm", "pin.create 300 Rules: be kind"},
		MinUserLevel: 7,
		Keywords:     []string{"pin message", "pin chat", "fijar mensaje", "mensaje fijado"},
	}
	createAlias := createMeta
	createAlias.AliasOf = "pin.create"

	if err := r.Register("pin", p.pinCreate, &createAlias); err != nil {
		return err
	}
	if err := r.Register("pin.create", p.pinCreate, &createMeta); err != nil {
		return err
	}
	if err := r.Register("pin.update", p.pinUpdate, &ast.Metadata{
		Description:  "Updates the duration of the currently pinned message (30-1800 seconds).",
		Syntax:       "pin.update duration",
		Category:     "pin",
		Examples:     []string{"pin.update 600"},
		MinUserLevel: 7,
		Keywords:     []string{"update pin", "pin duration", "cambiar duracion del pin"},
	}); err != nil {
		return err
	}

	deleteMeta := ast.Metadata{
		Description:  "Unpins the currently pinned chat message.",
		Syntax:       "pin.del",
		Category:     "pin",
		Examples:     []string{"pin.del"},
		MinUserLevel: 7,
		Destructive:  true,
		Keywords:     []string{"unpin", "remove pin", "quitar pin", "desfijar"},
	}
	deleteAlias := deleteMeta
	deleteAlias.AliasOf = "pin.del"
	if err := r.Register("pin.del", p.pinDelete, &deleteMeta); err != nil {
		return err
	}
	return r.Register("pin.delete", p.pinDelete, &deleteAlias)
}

type pinHandlers struct {
	backend pinBackend
}

func pinJoinArgsRaw(args []ast.Value, fallback string) string {
	if len(args) > 0 {
		parts := make([]string, len(args))
		for i, a := range args {
			parts[i] = ast.JSString(a)
		}
		return doc.TrimSpace(strings.Join(parts, " "))
	}
	return doc.TrimSpace(fallback)
}

func pinParseArguments(args []ast.Value, fallback string) (*int, string) {
	rawArgs := pinJoinArgsRaw(args, fallback)
	if rawArgs == "" {
		return nil, ""
	}
	tokens := ast.SplitSpace(rawArgs)
	if len(tokens) == 0 {
		return nil, ""
	}
	if firstNum, ok := moderationParseJSInt10(tokens[0]); ok && firstNum >= pinMinDurationSeconds && firstNum <= pinMaxDurationSeconds {
		return &firstNum, strings.Join(tokens[1:], " ")
	}
	return nil, rawArgs
}

func (p *pinHandlers) currentPinnedMessageID(ctx context.Context, channelID string) string {
	res := p.backend.GetPinnedChatMessage(ctx, channelID)
	if res.Error || len(res.Data) == 0 {
		return ""
	}
	return res.Data[0].MessageID
}

func (p *pinHandlers) pinCreate(c *ast.Call) (ast.Value, error) {
	duration, message := pinParseArguments(c.Args, c.Exec.Argument)
	if message == "" {
		return "Usage: $(pin.create [duration] message) or $(pin [duration] message)", nil
	}
	sendRes := p.backend.SendChatMessage(c.Ctx, c.Exec.BroadcasterID, message)
	if sendRes.Error {
		p.backend.LogError("pin.create failed to send chat message", core.Fields{
			"function":  "pin.create",
			"channelID": c.Exec.BroadcasterID,
			"userID":    c.Exec.UserID,
			"operation": "send_message",
			"error":     sendRes.Message,
		})
		return fmt.Sprintf("pin.create: Failed to send message - %s", sendRes.Message), nil
	}
	if sendRes.MessageID == "" {
		p.backend.LogError("pin.create missing message ID from send result", core.Fields{
			"function":  "pin.create",
			"channelID": c.Exec.BroadcasterID,
			"userID":    c.Exec.UserID,
			"operation": "get_message_id",
			"error":     "No message_id in send result",
		})
		return "pin.create: Failed to get message ID from sent message", nil
	}
	pinRes := p.backend.PinChatMessage(c.Ctx, c.Exec.BroadcasterID, sendRes.MessageID, duration)
	if pinRes.Error {
		p.backend.LogError("pin.create failed to pin chat message", core.Fields{
			"function":  "pin.create",
			"channelID": c.Exec.BroadcasterID,
			"userID":    c.Exec.UserID,
			"messageID": sendRes.MessageID,
			"operation": "pin_message",
			"error":     pinRes.Message,
		})
		return fmt.Sprintf("pin.create: Failed to pin message - %s", pinRes.Message), nil
	}
	return "", nil
}

func (p *pinHandlers) pinUpdate(c *ast.Call) (ast.Value, error) {
	rawArgs := pinJoinArgsRaw(c.Args, c.Exec.Argument)
	if rawArgs == "" {
		return "Usage: $(pin.update duration)", nil
	}
	duration, ok := moderationParseJSInt10(rawArgs)
	if !ok || duration < pinMinDurationSeconds || duration > pinMaxDurationSeconds {
		return fmt.Sprintf("pin.update: Duration must be between %d and %d seconds", pinMinDurationSeconds, pinMaxDurationSeconds), nil
	}
	pinnedID := p.currentPinnedMessageID(c.Ctx, c.Exec.BroadcasterID)
	if pinnedID == "" {
		return "pin.update: No message is currently pinned", nil
	}
	updateRes := p.backend.UpdatePinnedChatMessage(c.Ctx, c.Exec.BroadcasterID, pinnedID, &duration)
	if updateRes.Error {
		p.backend.LogError("pin.update failed to update pinned message", core.Fields{
			"function":  "pin.update",
			"channelID": c.Exec.BroadcasterID,
			"userID":    c.Exec.UserID,
			"messageID": pinnedID,
			"duration":  duration,
			"operation": "update_pinned_message",
			"error":     updateRes.Message,
		})
		return fmt.Sprintf("pin.update: Failed to update pinned message - %s", updateRes.Message), nil
	}
	return "", nil
}

func (p *pinHandlers) pinDelete(c *ast.Call) (ast.Value, error) {
	pinnedID := p.currentPinnedMessageID(c.Ctx, c.Exec.BroadcasterID)
	if pinnedID == "" {
		return "pin.del: No message is currently pinned", nil
	}
	delRes := p.backend.UnpinChatMessage(c.Ctx, c.Exec.BroadcasterID, pinnedID)
	if delRes.Error {
		p.backend.LogError("pin.delete failed to unpin message", core.Fields{
			"function":  "pin.delete",
			"channelID": c.Exec.BroadcasterID,
			"userID":    c.Exec.UserID,
			"messageID": pinnedID,
			"operation": "unpin_message",
			"error":     delRes.Message,
		})
		return fmt.Sprintf("pin.del: Failed to unpin message - %s", delRes.Message), nil
	}
	return "", nil
}
