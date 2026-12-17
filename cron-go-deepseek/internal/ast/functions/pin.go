package functions

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"dimacron/internal/ast"
	"dimacron/internal/doc"
	"dimacron/internal/platform"
)

const (
	pinMinDurationSeconds = int64(30)
	pinMaxDurationSeconds = int64(1800)
)

func pinBuildQuery(broadcasterID, moderatorID, messageID string, duration *int64) url.Values {
	query := url.Values{}
	query.Set("broadcaster_id", broadcasterID)
	query.Set("moderator_id", moderatorID)
	if messageID != "" {
		query.Set("message_id", messageID)
	}
	if duration != nil {
		query.Set("duration_seconds", strconv.FormatInt(*duration, 10))
	}
	return query
}

func pinBotAuthFailureMessage(err error) (string, bool) {
	if authErr, ok := moderationAuthError(err); ok {
		message := authErr.Message
		if message == "" {
			message = "Bot's account does not have the permissions required"
		}
		return message, true
	}
	return "", false
}

func pinGetPinnedChatMessage(ctx context.Context, env *platform.Env, channelID, moderatorID string) moderationPinnedListResult {
	if moderatorID == "" {
		moderatorID = moderationBotAccountID
	}
	query := pinBuildQuery(channelID, moderatorID, "", nil)
	response, err := moderationHelix(ctx, env, platform.TwitchAuth{Kind: platform.TwitchAuthBot}, http.MethodGet, "chat/pins", query, nil)
	if err != nil {
		if message, ok := pinBotAuthFailureMessage(err); ok {
			return moderationPinnedListResult{Error: true, Message: message, Status: 403, Type: "error"}
		}
		moderationLog(ctx, env, platform.LogLevelError, "getPinnedChatMessage", "Error in getPinnedChatMessage", map[string]any{
			"function":    "getPinnedChatMessage",
			"channelID":   channelID,
			"moderatorID": moderatorID,
			"operation":   "get_pinned_chat_message",
			"error":       err.Error(),
		}, platform.LogDestinationBoth, channelID)
		return moderationPinnedListResult{Error: true, Message: moderationInternalErr, Status: 500, Type: "error"}
	}
	read := moderationReadTwitchPayload(response.Body, response.Status)
	if read.Null {
		return moderationPinnedListResult{Error: true, Message: moderationInternalErr, Status: 500, Type: "error"}
	}
	if read.Error != "" {
		moderationLog(ctx, env, platform.LogLevelError, "getPinnedChatMessage", "Error in getPinnedChatMessage", map[string]any{
			"function":    "getPinnedChatMessage",
			"channelID":   channelID,
			"moderatorID": moderatorID,
			"operation":   "get_pinned_chat_message",
			"error":       read.Message,
			"twitchError": read.Error,
		}, platform.LogDestinationBoth, channelID)
		return moderationPinnedListResult{Error: true, Message: read.Message, Status: response.Status, Type: read.Error}
	}
	object := read.Object
	twitchError := moderationErrorField(object)
	if response.Status < 200 || response.Status >= 300 || Truthy(object["error"]) {
		message := moderationMessageField(object)
		if message == "" {
			message = "Failed to get pinned chat message"
		}
		moderationLog(ctx, env, platform.LogLevelError, "getPinnedChatMessage", "Error in getPinnedChatMessage", map[string]any{
			"function":       "getPinnedChatMessage",
			"channelID":      channelID,
			"moderatorID":    moderatorID,
			"operation":      "get_pinned_chat_message",
			"error":          message,
			"twitchError":    twitchError,
			"responseStatus": response.Status,
		}, platform.LogDestinationBoth, channelID)
		return moderationPinnedListResult{Error: true, Message: message, Status: response.Status, Type: twitchError}
	}
	items := doc.Array(object, "data")
	messages := make([]moderationPinnedMessage, 0, len(items))
	for _, item := range items {
		entry, ok := item.(map[string]any)
		if !ok {
			continue
		}
		messages = append(messages, moderationPinnedMessage{
			MessageID: doc.String(entry, "message_id"),
			Raw:       entry,
		})
	}
	return moderationPinnedListResult{
		Error:   false,
		Message: "Pinned chat message retrieved",
		Status:  response.Status,
		Data:    messages,
	}
}

func pinGetCurrentPinnedMessageID(ctx context.Context, env *platform.Env, channelID string) string {
	result := pinGetPinnedChatMessage(ctx, env, channelID, moderationBotAccountID)
	if result.Error || len(result.Data) == 0 {
		return ""
	}
	return result.Data[0].MessageID
}

func pinValidateDuration(duration *int64) *moderationPinnedMutationResult {
	if duration == nil {
		return nil
	}
	if *duration < pinMinDurationSeconds || *duration > pinMaxDurationSeconds {
		return &moderationPinnedMutationResult{
			Error:   true,
			Message: fmt.Sprintf("durationSeconds must be an integer between %d and %d", pinMinDurationSeconds, pinMaxDurationSeconds),
			Status:  400,
			Type:    "validation_error",
		}
	}
	return nil
}

func pinValidateMessageID(messageID string) *moderationPinnedMutationResult {
	if strings.TrimSpace(messageID) == "" {
		return &moderationPinnedMutationResult{
			Error:   true,
			Message: "messageID is required and must be a non-empty string",
			Status:  400,
			Type:    "validation_error",
		}
	}
	return nil
}

func pinReadMutationFailure(read moderationTwitchRead, responseStatus int, fallback string) moderationPinnedMutationResult {
	if read.Null {
		return moderationPinnedMutationResult{Error: true, Message: moderationInternalErr, Status: 500, Type: "error"}
	}
	if read.Error != "" {
		message := read.Message
		if message == "" {
			message = fallback
		}
		return moderationPinnedMutationResult{Error: true, Message: message, Status: responseStatus, Type: read.Error}
	}
	message := moderationMessageField(read.Object)
	if message == "" {
		message = fallback
	}
	return moderationPinnedMutationResult{
		Error:   true,
		Message: message,
		Status:  responseStatus,
		Type:    moderationErrorField(read.Object),
	}
}

func pinChatMessage(ctx context.Context, env *platform.Env, channelID, messageID string, duration *int64) moderationPinnedMutationResult {
	if validation := pinValidateDuration(duration); validation != nil {
		return *validation
	}
	if validation := pinValidateMessageID(messageID); validation != nil {
		return *validation
	}
	query := pinBuildQuery(channelID, moderationBotAccountID, messageID, duration)
	response, err := moderationHelix(ctx, env, platform.TwitchAuth{Kind: platform.TwitchAuthBot}, http.MethodPut, "chat/pins", query, nil)
	if err != nil {
		if message, ok := pinBotAuthFailureMessage(err); ok {
			return moderationPinnedMutationResult{Error: true, Message: message, Status: 403, Type: "error"}
		}
		moderationLog(ctx, env, platform.LogLevelError, "pinChatMessage", "Error in pinChatMessage", map[string]any{
			"function":        "pinChatMessage",
			"channelID":       channelID,
			"moderatorID":     moderationBotAccountID,
			"messageID":       messageID,
			"durationSeconds": duration,
			"operation":       "pin_chat_message",
			"error":           err.Error(),
		}, platform.LogDestinationBoth, channelID)
		return moderationPinnedMutationResult{Error: true, Message: moderationInternalErr, Status: 500, Type: "error"}
	}
	if response.Status == http.StatusNoContent {
		return moderationPinnedMutationResult{Error: false, Message: "Chat message pinned", Status: 204, Type: "success"}
	}
	read := moderationReadTwitchPayload(response.Body, response.Status)
	result := pinReadMutationFailure(read, response.Status, "Failed to pin chat message")
	moderationLog(ctx, env, platform.LogLevelError, "pinChatMessage", "Error in pinChatMessage", map[string]any{
		"function":        "pinChatMessage",
		"channelID":       channelID,
		"moderatorID":     moderationBotAccountID,
		"messageID":       messageID,
		"durationSeconds": duration,
		"operation":       "pin_chat_message",
		"error":           result.Message,
		"responseStatus":  response.Status,
	}, platform.LogDestinationBoth, channelID)
	return result
}

func pinUpdatePinnedChatMessage(ctx context.Context, env *platform.Env, channelID, messageID string, duration *int64) moderationPinnedMutationResult {
	if validation := pinValidateDuration(duration); validation != nil {
		return *validation
	}
	if validation := pinValidateMessageID(messageID); validation != nil {
		return *validation
	}
	query := pinBuildQuery(channelID, moderationBotAccountID, messageID, duration)
	response, err := moderationHelix(ctx, env, platform.TwitchAuth{Kind: platform.TwitchAuthBot}, http.MethodPatch, "chat/pins", query, nil)
	if err != nil {
		if message, ok := pinBotAuthFailureMessage(err); ok {
			return moderationPinnedMutationResult{Error: true, Message: message, Status: 403, Type: "error"}
		}
		moderationLog(ctx, env, platform.LogLevelError, "updatePinnedChatMessage", "Error in updatePinnedChatMessage", map[string]any{
			"function":        "updatePinnedChatMessage",
			"channelID":       channelID,
			"moderatorID":     moderationBotAccountID,
			"messageID":       messageID,
			"durationSeconds": duration,
			"operation":       "update_pinned_chat_message",
			"error":           err.Error(),
		}, platform.LogDestinationBoth, channelID)
		return moderationPinnedMutationResult{Error: true, Message: moderationInternalErr, Status: 500, Type: "error"}
	}
	if response.Status == http.StatusNoContent {
		return moderationPinnedMutationResult{Error: false, Message: "Pinned chat message updated", Status: 204, Type: "success"}
	}
	read := moderationReadTwitchPayload(response.Body, response.Status)
	result := pinReadMutationFailure(read, response.Status, "Failed to update pinned chat message")
	moderationLog(ctx, env, platform.LogLevelError, "updatePinnedChatMessage", "Error in updatePinnedChatMessage", map[string]any{
		"function":        "updatePinnedChatMessage",
		"channelID":       channelID,
		"moderatorID":     moderationBotAccountID,
		"messageID":       messageID,
		"durationSeconds": duration,
		"operation":       "update_pinned_chat_message",
		"error":           result.Message,
		"responseStatus":  response.Status,
	}, platform.LogDestinationBoth, channelID)
	return result
}

func pinUnpinChatMessage(ctx context.Context, env *platform.Env, channelID, messageID string) moderationPinnedMutationResult {
	if validation := pinValidateMessageID(messageID); validation != nil {
		return *validation
	}
	query := pinBuildQuery(channelID, moderationBotAccountID, messageID, nil)
	response, err := moderationHelix(ctx, env, platform.TwitchAuth{Kind: platform.TwitchAuthBot}, http.MethodDelete, "chat/pins", query, nil)
	if err != nil {
		if message, ok := pinBotAuthFailureMessage(err); ok {
			return moderationPinnedMutationResult{Error: true, Message: message, Status: 403, Type: "error"}
		}
		moderationLog(ctx, env, platform.LogLevelError, "unpinChatMessage", "Error in unpinChatMessage", map[string]any{
			"function":    "unpinChatMessage",
			"channelID":   channelID,
			"moderatorID": moderationBotAccountID,
			"messageID":   messageID,
			"operation":   "unpin_chat_message",
			"error":       err.Error(),
		}, platform.LogDestinationBoth, channelID)
		return moderationPinnedMutationResult{Error: true, Message: moderationInternalErr, Status: 500, Type: "error"}
	}
	if response.Status == http.StatusNoContent {
		return moderationPinnedMutationResult{Error: false, Message: "Chat message unpinned", Status: 204, Type: "success"}
	}
	read := moderationReadTwitchPayload(response.Body, response.Status)
	result := pinReadMutationFailure(read, response.Status, "Failed to unpin chat message")
	moderationLog(ctx, env, platform.LogLevelError, "unpinChatMessage", "Error in unpinChatMessage", map[string]any{
		"function":       "unpinChatMessage",
		"channelID":      channelID,
		"moderatorID":    moderationBotAccountID,
		"messageID":      messageID,
		"operation":      "unpin_chat_message",
		"error":          result.Message,
		"responseStatus": response.Status,
	}, platform.LogDestinationBoth, channelID)
	return result
}

func pinParseArguments(args []ast.Value, fallback string) (*int64, string) {
	var raw string
	if len(args) > 0 {
		raw = strings.TrimSpace(JoinArgs(args, 0))
	} else {
		raw = strings.TrimSpace(fallback)
	}
	if raw == "" {
		return nil, ""
	}
	tokens := strings.Fields(raw)
	if len(tokens) == 0 {
		return nil, ""
	}
	first, ok := ParseIntPrefix(tokens[0])
	if ok && first >= pinMinDurationSeconds && first <= pinMaxDurationSeconds {
		duration := first
		return &duration, strings.Join(tokens[1:], " ")
	}
	return nil, raw
}

func pinRawArguments(args []ast.Value, fallback string) string {
	if len(args) > 0 {
		return strings.TrimSpace(JoinArgs(args, 0))
	}
	return strings.TrimSpace(fallback)
}

func pinCreateHandler(ctx context.Context, call *ast.Call, args []ast.Value) (ast.Value, error) {
	if call == nil || call.Context == nil {
		return "Usage: $(pin.create [duration] message) or $(pin [duration] message)", nil
	}
	astContext := call.Context
	duration, message := pinParseArguments(args, astContext.Argument)
	if message == "" {
		return "Usage: $(pin.create [duration] message) or $(pin [duration] message)", nil
	}
	sendResult := moderationSendTwitchChatMessage(ctx, call.Env, astContext.BroadcasterID, message)
	if sendResult.Error {
		moderationLog(ctx, call.Env, platform.LogLevelError, "pin.create", "pin.create failed", map[string]any{
			"function":  "pin.create",
			"channelID": astContext.BroadcasterID,
			"userID":    astContext.UserID,
			"operation": "send_message",
			"error":     sendResult.Message,
		}, platform.LogDestinationBoth, astContext.BroadcasterID)
		return fmt.Sprintf("pin.create: Failed to send message - %s", sendResult.Message), nil
	}
	messageID := ""
	if sendResult.Data != nil {
		messageID = sendResult.Data.MessageID
	}
	if messageID == "" {
		moderationLog(ctx, call.Env, platform.LogLevelError, "pin.create", "pin.create failed", map[string]any{
			"function":  "pin.create",
			"channelID": astContext.BroadcasterID,
			"userID":    astContext.UserID,
			"operation": "get_message_id",
			"error":     "No message_id in send result",
		}, platform.LogDestinationBoth, astContext.BroadcasterID)
		return "pin.create: Failed to get message ID from sent message", nil
	}
	pinResult := pinChatMessage(ctx, call.Env, astContext.BroadcasterID, messageID, duration)
	if pinResult.Error {
		moderationLog(ctx, call.Env, platform.LogLevelError, "pin.create", "pin.create failed", map[string]any{
			"function":  "pin.create",
			"channelID": astContext.BroadcasterID,
			"userID":    astContext.UserID,
			"messageID": messageID,
			"duration":  duration,
			"operation": "pin_message",
			"error":     pinResult.Message,
		}, platform.LogDestinationBoth, astContext.BroadcasterID)
		return fmt.Sprintf("pin.create: Failed to pin message - %s", pinResult.Message), nil
	}
	return "", nil
}

func pinUpdateHandler(ctx context.Context, call *ast.Call, args []ast.Value) (ast.Value, error) {
	if call == nil || call.Context == nil {
		return "Usage: $(pin.update duration)", nil
	}
	astContext := call.Context
	raw := pinRawArguments(args, astContext.Argument)
	if raw == "" {
		return "Usage: $(pin.update duration)", nil
	}
	duration, ok := ParseIntPrefix(raw)
	if !ok || duration < pinMinDurationSeconds || duration > pinMaxDurationSeconds {
		return fmt.Sprintf("pin.update: Duration must be between %d and %d seconds", pinMinDurationSeconds, pinMaxDurationSeconds), nil
	}
	pinnedMessageID := pinGetCurrentPinnedMessageID(ctx, call.Env, astContext.BroadcasterID)
	if pinnedMessageID == "" {
		return "pin.update: No message is currently pinned", nil
	}
	durationValue := duration
	updateResult := pinUpdatePinnedChatMessage(ctx, call.Env, astContext.BroadcasterID, pinnedMessageID, &durationValue)
	if updateResult.Error {
		moderationLog(ctx, call.Env, platform.LogLevelError, "pin.update", "pin.update failed", map[string]any{
			"function":  "pin.update",
			"channelID": astContext.BroadcasterID,
			"userID":    astContext.UserID,
			"messageID": pinnedMessageID,
			"duration":  duration,
			"operation": "update_pinned_message",
			"error":     updateResult.Message,
		}, platform.LogDestinationBoth, astContext.BroadcasterID)
		return fmt.Sprintf("pin.update: Failed to update pinned message - %s", updateResult.Message), nil
	}
	return "", nil
}

func pinDeleteHandler(ctx context.Context, call *ast.Call, _ []ast.Value) (ast.Value, error) {
	if call == nil || call.Context == nil {
		return "pin.del: No message is currently pinned", nil
	}
	astContext := call.Context
	pinnedMessageID := pinGetCurrentPinnedMessageID(ctx, call.Env, astContext.BroadcasterID)
	if pinnedMessageID == "" {
		return "pin.del: No message is currently pinned", nil
	}
	deleteResult := pinUnpinChatMessage(ctx, call.Env, astContext.BroadcasterID, pinnedMessageID)
	if deleteResult.Error {
		moderationLog(ctx, call.Env, platform.LogLevelError, "pin.delete", "pin.delete failed", map[string]any{
			"function":  "pin.delete",
			"channelID": astContext.BroadcasterID,
			"userID":    astContext.UserID,
			"messageID": pinnedMessageID,
			"operation": "unpin_message",
			"error":     deleteResult.Message,
		}, platform.LogDestinationBoth, astContext.BroadcasterID)
		return fmt.Sprintf("pin.del: Failed to unpin message - %s", deleteResult.Message), nil
	}
	return "", nil
}

func pinHandler(ctx context.Context, call *ast.Call, args []ast.Value) (ast.Value, error) {
	return pinCreateHandler(ctx, call, args)
}

func moderationRegisterPinFunctions(r *ast.Registry) error {
	pinCreateMetadata := ast.FunctionMeta{
		Description:  "Sends a message to chat and pins it. Optional duration in seconds (30-1800) as first argument.",
		Syntax:       "pin.create [duration] message",
		Category:     "pin",
		Examples:     []string{"pin.create Giveaway ends at 9pm", "pin.create 300 Rules: be kind"},
		MinUserLevel: 7,
		Keywords:     []string{"pin message", "pin chat", "fijar mensaje", "mensaje fijado"},
	}
	pinAliasMetadata := pinCreateMetadata
	pinAliasMetadata.AliasOf = "pin.create"
	if err := r.Register("pin", pinHandler, pinAliasMetadata); err != nil {
		return err
	}
	if err := r.Register("pin.create", pinCreateHandler, pinCreateMetadata); err != nil {
		return err
	}
	if err := r.Register("pin.update", pinUpdateHandler, ast.FunctionMeta{
		Description:  "Updates the duration of the currently pinned message (30-1800 seconds).",
		Syntax:       "pin.update duration",
		Category:     "pin",
		Examples:     []string{"pin.update 600"},
		MinUserLevel: 7,
		Keywords:     []string{"update pin", "pin duration", "cambiar duracion del pin"},
	}); err != nil {
		return err
	}
	pinDeleteMetadata := ast.FunctionMeta{
		Description:  "Unpins the currently pinned chat message.",
		Syntax:       "pin.del",
		Category:     "pin",
		Examples:     []string{"pin.del"},
		MinUserLevel: 7,
		Destructive:  true,
		Keywords:     []string{"unpin", "remove pin", "quitar pin", "desfijar"},
	}
	if err := r.Register("pin.del", pinDeleteHandler, pinDeleteMetadata); err != nil {
		return err
	}
	pinDeleteAlias := pinDeleteMetadata
	pinDeleteAlias.AliasOf = "pin.del"
	if err := r.Register("pin.delete", pinDeleteHandler, pinDeleteAlias); err != nil {
		return err
	}
	return nil
}
