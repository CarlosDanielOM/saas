package defense

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"time"

	"dimacron/internal/doc"
	twitchintegration "dimacron/internal/integrations/twitch"
	"dimacron/internal/platform"
	"dimacron/internal/wire"
)

// ActionLogFunc receives bounded structured diagnostics from Twitch helpers.
// Callers wire it to platform.Logger; nil disables logging.
type ActionLogFunc func(ctx context.Context, level, message string, fields map[string]any)

const actionBanPath = "moderation/bans"
const actionChatPath = "chat/messages"

// ActionBan ports ban(channelID, userID, moderatorID, null, reason, timeout).
// It always uses the moderator credential kind and returns non-2xx responses as
// policy-bearing BanResponse values rather than errors.
func ActionBan(ctx context.Context, twitch platform.Twitch, clock platform.Clock, channelID, userID, moderatorID, reason string, log ActionLogFunc) ActionBanResponse {
	if ctx == nil {
		ctx = context.Background()
	}
	if clock == nil {
		clock = platform.RealClock{}
	}
	failure := ActionBanResponse{Error: true, Message: "Internal server error", Type: "error"}
	if twitch == nil {
		actionReportLog(ctx, log, "Error in ban:", map[string]any{
			"channelID": channelID, "userID": userID, "moderatorID": moderatorID,
			"error": "twitch integration is unavailable",
		})
		return failure
	}
	data := map[string]any{"user_id": userID}
	if reason != "" {
		data["reason"] = reason
	}
	body := map[string]any{"data": data}
	query := url.Values{}
	query.Set("broadcaster_id", channelID)
	query.Set("moderator_id", moderatorID)
	callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	response, err := twitch.Helix(callCtx, platform.TwitchAuth{Kind: platform.TwitchAuthModerator}, http.MethodPost, actionBanPath, query, body)
	if err != nil {
		actionReportLog(ctx, log, "Error in ban:", map[string]any{
			"channelID": channelID, "userID": userID, "moderatorID": moderatorID,
			"error": err.Error(),
		})
		var authErr *twitchintegration.AuthError
		if errors.As(err, &authErr) {
			return ActionBanResponse{
				Error: true, Message: authErr.Message, Status: http.StatusForbidden, Type: "permission_error",
			}
		}
		return failure
	}
	payload := actionDecodeObject(response.Body)
	remaining, resetAt, retryAfter := ActionBanRateLimitHeaders(response.Header, clock.Now().UnixMilli())
	limits := ActionBanResponse{RateLimitRemaining: remaining, RateLimitResetAt: resetAt, RetryAfterMs: retryAfter}
	ok := response.Status >= 200 && response.Status < 300
	jsonError := doc.Get(payload, "error")
	hasError := actionTruthy(jsonError)
	if !ok || hasError {
		message := actionJSONText(doc.Get(payload, "message"))
		if message == "" {
			message = http.StatusText(response.Status)
		}
		if message == "" {
			message = "Twitch ban request failed"
		}
		result := ActionBanResponse{
			Error:              true,
			Message:            message,
			Status:             response.Status,
			RateLimitRemaining: limits.RateLimitRemaining,
			RateLimitResetAt:   limits.RateLimitResetAt,
			RetryAfterMs:       limits.RetryAfterMs,
		}
		if hasError {
			result.Type = actionJSONText(jsonError)
		}
		return result
	}
	return ActionBanResponse{
		Error:              false,
		Message:            "Success",
		Status:             response.Status,
		RateLimitRemaining: limits.RateLimitRemaining,
		RateLimitResetAt:   limits.RateLimitResetAt,
		RetryAfterMs:       limits.RetryAfterMs,
	}
}

// ActionSendChat ports the follow-defense text delivery path of
// sendTwitchChatMessage(channelID, message, null, {channelID}, {origin}).
// Defense announcements are static text; this keeps the app-token chat/messages
// wire shape, for_source_only flag and held/rejected response semantics.
func ActionSendChat(ctx context.Context, twitch platform.Twitch, channelID, message string, log ActionLogFunc) ActionBanResponse {
	if ctx == nil {
		ctx = context.Background()
	}
	failure := ActionBanResponse{Error: true, Message: "Error sending Twitch chat message", Status: http.StatusInternalServerError, Type: "error"}
	if wire.TrimSpace(message) == "" {
		return ActionBanResponse{Error: false, Message: "Message sent", Type: "success"}
	}
	if twitch == nil {
		actionReportLog(ctx, log, "Error sending Twitch chat message", map[string]any{
			"channelID": channelID, "error": "twitch integration is unavailable",
		})
		return failure
	}
	body := map[string]any{
		"broadcaster_id":  channelID,
		"sender_id":       ActionBotAccountID,
		"message":         message,
		"for_source_only": true,
	}
	response, err := twitch.Helix(ctx, platform.TwitchAuth{Kind: platform.TwitchAuthApp}, http.MethodPost, actionChatPath, nil, body)
	if err != nil {
		actionReportLog(ctx, log, "Error sending Twitch chat message", map[string]any{
			"channelID": channelID, "error": err.Error(),
		})
		var authErr *twitchintegration.AuthError
		if errors.As(err, &authErr) && authErr.Kind == platform.TwitchAuthApp {
			return ActionBanResponse{
				Error: true, Message: "Failed to get Twitch app token",
				Status: http.StatusInternalServerError, Type: "error",
			}
		}
		return failure
	}
	payload, decodeErr := actionDecodeJSON(response.Body)
	if decodeErr != nil {
		actionReportLog(ctx, log, "Error sending Twitch chat message", map[string]any{
			"channelID": channelID, "httpStatus": response.Status, "error": decodeErr.Error(),
		})
		return failure
	}
	if response.Status < 200 || response.Status >= 300 {
		actionReportLog(ctx, log, "Error sending Twitch chat message", map[string]any{
			"channelID": channelID, "httpStatus": response.Status,
			"twitchError":   actionJSONText(doc.Get(payload, "error")),
			"twitchMessage": actionJSONText(doc.Get(payload, "message")),
		})
		return ActionBanResponse{
			Error:   true,
			Message: actionJSONText(doc.Get(payload, "message")),
			Status:  response.Status,
			Type:    actionJSONText(doc.Get(payload, "error")),
		}
	}
	first := doc.Map(doc.Array(payload, "data"), "0")
	if first == nil {
		if items := doc.Array(payload, "data"); len(items) > 0 {
			first = doc.Map(items[0])
		}
	}
	if doc.Get(first, "is_sent") == false {
		actionReportLog(ctx, log, "Error sending Twitch chat message", map[string]any{
			"channelID": channelID, "httpStatus": response.Status, "held": true,
		})
		return ActionBanResponse{
			Error:   true,
			Message: "Message held for moderation review by Twitch",
			Status:  response.Status,
			Type:    "held_for_moderation",
		}
	}
	return ActionBanResponse{Error: false, Message: "Message sent", Status: response.Status, Type: "success"}
}

func actionReportLog(ctx context.Context, log ActionLogFunc, message string, fields map[string]any) {
	if log == nil {
		return
	}
	log(ctx, platform.LogLevelError, message, fields)
}

func actionDecodeJSON(body []byte) (any, error) {
	if len(body) == 0 {
		return nil, fmt.Errorf("empty JSON response")
	}
	var value any
	if err := json.Unmarshal(body, &value); err != nil {
		return nil, err
	}
	return value, nil
}

func actionDecodeObject(body []byte) any {
	value, err := actionDecodeJSON(body)
	if err != nil {
		return nil
	}
	return value
}

func actionTruthy(value any) bool {
	switch v := value.(type) {
	case nil:
		return false
	case bool:
		return v
	case string:
		return v != ""
	case float64:
		return v != 0 && !math.IsNaN(v)
	default:
		return true
	}
}

func actionJSONText(value any) string {
	switch v := value.(type) {
	case nil:
		return ""
	case string:
		return v
	case bool:
		if v {
			return "true"
		}
		return "false"
	case float64:
		return wire.FormatNumber(v)
	default:
		return fmt.Sprint(v)
	}
}
