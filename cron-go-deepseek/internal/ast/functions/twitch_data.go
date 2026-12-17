package functions

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/redis/go-redis/v9"

	twitchint "dimacron/internal/integrations/twitch"
	"dimacron/internal/platform"
)

type twitchAPIResult struct {
	Err     bool
	Message string
	Status  int
	Type    string
	Data    map[string]any
	Items   []map[string]any
	List    []any
	Total   float64
	ClipID  string
}

func twitchIsLive(ctx context.Context, env *platform.Env, channelID string) (bool, bool) {
	query := url.Values{}
	query.Set("user_id", channelID)
	response, err := twitchHelixCall(ctx, env, platform.TwitchAuth{Kind: platform.TwitchAuthApp}, http.MethodGet, "streams", query, nil)
	if err != nil {
		twitchLog(ctx, env, platform.LogLevelError, "isLive", "isLive failed", map[string]any{
			"operation":   "get_live_status",
			"channelID":   channelID,
			"error":       err.Error(),
			"apiEndpoint": "streams",
		})
		return false, true
	}
	body, decodeErr := twitchDecodeJSONObject(response.Body)
	if decodeErr != nil {
		twitchLog(ctx, env, platform.LogLevelError, "isLive", "isLive failed", map[string]any{
			"operation":   "get_live_status",
			"channelID":   channelID,
			"error":       decodeErr.Error(),
			"apiEndpoint": "streams",
		})
		return false, true
	}
	if Truthy(twitchErrorField(body)) {
		return false, true
	}
	list := twitchArrayField(body, "data")
	return len(list) > 0, false
}

func twitchGetChannelSubscriptions(ctx context.Context, env *platform.Env, channelID string) twitchAPIResult {
	query := url.Values{}
	query.Set("broadcaster_id", channelID)
	response, err := twitchHelixCall(ctx, env, platform.TwitchAuth{Kind: platform.TwitchAuthStreamer, ChannelID: channelID}, http.MethodGet, "subscriptions", query, nil)
	if err != nil {
		if message, status, ok := twitchAuthFailure(err); ok {
			return twitchAPIResult{Err: true, Message: message, Status: 403, Type: "permission_error"}
		}
		twitchLog(ctx, env, platform.LogLevelError, "getChannelSubscriptions", "getChannelSubscriptions failed", map[string]any{
			"channelID": channelID,
			"error":     err.Error(),
		})
		return twitchAPIResult{Err: true, Message: "Internal server error", Type: "error"}
	}
	body, decodeErr := twitchDecodeJSONObject(response.Body)
	if decodeErr != nil {
		twitchLog(ctx, env, platform.LogLevelError, "getChannelSubscriptions", "getChannelSubscriptions failed", map[string]any{
			"channelID": channelID,
			"error":     decodeErr.Error(),
		})
		return twitchAPIResult{Err: true, Message: "Internal server error", Type: "error"}
	}
	if Truthy(twitchErrorField(body)) {
		status, _ := twitchStatusField(body)
		return twitchAPIResult{Err: true, Message: twitchMessageField(body), Status: status, Type: twitchStringField(body, "error")}
	}
	total, _ := twitchNumber(body["total"])
	return twitchAPIResult{Message: "Successfully fetched subscriptions", List: twitchArrayField(body, "data"), Total: total}
}

func twitchGetChannelInformation(ctx context.Context, env *platform.Env, channelID string, saveToCache bool) twitchAPIResult {
	var cache redis.UniversalClient
	hasCache := false
	cacheKey := "channel:data:" + channelID
	if env != nil && env.Cache != nil {
		client, err := twitchCacheClient(ctx, env, "getChannelInformation")
		if err != nil {
			twitchLog(ctx, env, platform.LogLevelError, "getChannelInformation", "getChannelInformation cache failed", map[string]any{
				"channelID": channelID,
				"operation": "get_channel_information",
				"error":     err.Error(),
				"cacheKey":  cacheKey,
			})
			return twitchAPIResult{Err: true, Message: "Internal server error"}
		}
		cache = client
		hasCache = true
		cached, err := cache.Get(ctx, cacheKey).Result()
		if err == nil && cached != "" {
			var data map[string]any
			if decodeErr := json.Unmarshal([]byte(cached), &data); decodeErr != nil {
				twitchLog(ctx, env, platform.LogLevelError, "getChannelInformation", "getChannelInformation cache decode failed", map[string]any{
					"channelID": channelID,
					"operation": "get_channel_information",
					"error":     decodeErr.Error(),
					"cacheKey":  cacheKey,
				})
				return twitchAPIResult{Err: true, Message: "Internal server error"}
			}
			if data == nil {
				data = map[string]any{}
			}
			return twitchAPIResult{Data: data}
		}
		if err != nil && !errors.Is(err, redis.Nil) {
			twitchLog(ctx, env, platform.LogLevelError, "getChannelInformation", "getChannelInformation cache read failed", map[string]any{
				"channelID": channelID,
				"operation": "get_channel_information",
				"error":     err.Error(),
				"cacheKey":  cacheKey,
			})
			return twitchAPIResult{Err: true, Message: "Internal server error"}
		}
	}

	query := url.Values{}
	query.Set("broadcaster_id", channelID)
	response, err := twitchHelixCall(ctx, env, platform.TwitchAuth{Kind: platform.TwitchAuthApp}, http.MethodGet, "channels", query, nil)
	if err != nil {
		twitchLog(ctx, env, platform.LogLevelError, "getChannelInformation", "getChannelInformation failed", map[string]any{
			"channelID": channelID,
			"operation": "get_channel_information",
			"error":     err.Error(),
			"cacheKey":  cacheKey,
		})
		return twitchAPIResult{Err: true, Message: "Internal server error"}
	}
	body, decodeErr := twitchDecodeJSONObject(response.Body)
	if decodeErr != nil {
		twitchLog(ctx, env, platform.LogLevelError, "getChannelInformation", "getChannelInformation failed", map[string]any{
			"channelID": channelID,
			"operation": "get_channel_information",
			"error":     decodeErr.Error(),
			"cacheKey":  cacheKey,
		})
		return twitchAPIResult{Err: true, Message: "Internal server error"}
	}
	if Truthy(twitchErrorField(body)) {
		status, _ := twitchStatusField(body)
		return twitchAPIResult{Err: true, Message: twitchMessageField(body), Status: status}
	}
	list := twitchArrayField(body, "data")
	if len(list) == 0 {
		return twitchAPIResult{Err: true, Message: "Internal server error"}
	}
	channelData, ok := list[0].(map[string]any)
	if !ok || channelData == nil {
		return twitchAPIResult{Err: true, Message: "Internal server error"}
	}
	if saveToCache && hasCache {
		encoded, encodeErr := twitchEncodeJSONNoEscape(channelData)
		if encodeErr != nil {
			return twitchAPIResult{Err: true, Message: "Internal server error"}
		}
		if setErr := cache.Set(ctx, cacheKey, string(encoded), 3*time.Hour).Err(); setErr != nil {
			twitchLog(ctx, env, platform.LogLevelError, "getChannelInformation", "getChannelInformation cache write failed", map[string]any{
				"channelID": channelID,
				"operation": "get_channel_information",
				"error":     setErr.Error(),
				"cacheKey":  cacheKey,
			})
			return twitchAPIResult{Err: true, Message: "Internal server error"}
		}
	}
	return twitchAPIResult{Data: channelData}
}

func twitchGetTwitchFollowers(ctx context.Context, env *platform.Env, channelID string) twitchAPIResult {
	query := url.Values{}
	query.Set("broadcaster_id", channelID)
	response, err := twitchHelixCall(ctx, env, platform.TwitchAuth{Kind: platform.TwitchAuthStreamer, ChannelID: channelID}, http.MethodGet, "channels/followers", query, nil)
	if err != nil {
		if message, _, ok := twitchAuthFailure(err); ok {
			return twitchAPIResult{Err: true, Message: message, Status: 403, Type: "permission_error"}
		}
		twitchLog(ctx, env, platform.LogLevelError, "getTwitchFollowers", "getTwitchFollowers failed", map[string]any{
			"channelID": channelID,
			"error":     err.Error(),
		})
		return twitchAPIResult{Err: true, Message: "Internal server error", Type: "error"}
	}
	body, decodeErr := twitchDecodeJSONObject(response.Body)
	if decodeErr != nil {
		twitchLog(ctx, env, platform.LogLevelError, "getTwitchFollowers", "getTwitchFollowers failed", map[string]any{
			"channelID": channelID,
			"error":     decodeErr.Error(),
		})
		return twitchAPIResult{Err: true, Message: "Internal server error", Type: "error"}
	}
	if Truthy(twitchErrorField(body)) {
		status, _ := twitchStatusField(body)
		return twitchAPIResult{Err: true, Message: twitchMessageField(body), Status: status, Type: twitchStringField(body, "error")}
	}
	total, _ := twitchNumber(body["total"])
	return twitchAPIResult{Message: "Successfully fetched followers", List: twitchArrayField(body, "data"), Total: total}
}

func twitchGetChatters(ctx context.Context, env *platform.Env, channelID string) twitchAPIResult {
	query := url.Values{}
	query.Set("broadcaster_id", channelID)
	query.Set("moderator_id", twitchBotAccountID)
	response, err := twitchHelixCall(ctx, env, platform.TwitchAuth{Kind: platform.TwitchAuthModerator}, http.MethodGet, "chat/chatters", query, nil)
	if err != nil {
		if message, _, ok := twitchAuthFailure(err); ok {
			return twitchAPIResult{Err: true, Message: message, Status: 403, Type: "error"}
		}
		twitchLog(ctx, env, platform.LogLevelError, "getChatters", "getChatters failed", map[string]any{
			"channelID":   channelID,
			"moderatorID": twitchBotAccountID,
			"error":       err.Error(),
		})
		return twitchAPIResult{Err: true, Message: "Internal server error", Status: 500, Type: "error"}
	}
	body, decodeErr := twitchDecodeJSONObject(response.Body)
	if decodeErr != nil {
		twitchLog(ctx, env, platform.LogLevelError, "getChatters", "getChatters failed", map[string]any{
			"channelID":   channelID,
			"moderatorID": twitchBotAccountID,
			"error":       decodeErr.Error(),
		})
		return twitchAPIResult{Err: true, Message: "Internal server error", Status: 500, Type: "error"}
	}
	if Truthy(twitchErrorField(body)) {
		status, _ := twitchStatusField(body)
		return twitchAPIResult{Err: true, Message: twitchMessageField(body), Status: status, Type: twitchStringField(body, "error")}
	}
	return twitchAPIResult{Message: "Success", List: twitchArrayField(body, "data")}
}

func twitchGetUserByLogin(ctx context.Context, env *platform.Env, login string) twitchAPIResult {
	query := url.Values{}
	query.Set("login", login)
	response, err := twitchHelixCall(ctx, env, platform.TwitchAuth{Kind: platform.TwitchAuthApp}, http.MethodGet, "users", query, nil)
	if err != nil {
		twitchLog(ctx, env, platform.LogLevelError, "getTwitchUserByLogin", "getTwitchUserByLogin failed", map[string]any{
			"error": err.Error(),
		})
		return twitchAPIResult{Err: true, Message: "Internal server error"}
	}
	body, decodeErr := twitchDecodeJSONObject(response.Body)
	if decodeErr != nil {
		return twitchAPIResult{Err: true, Message: "Internal server error"}
	}
	if (response.Status != 0 && (response.Status < 200 || response.Status >= 300)) || Truthy(twitchErrorField(body)) {
		message := twitchMessageField(body)
		if message == "" {
			message = twitchHTTPStatusText(response.Status)
		}
		status, hasStatus := twitchStatusField(body)
		if !hasStatus {
			status = response.Status
		}
		return twitchAPIResult{Err: true, Message: message, Status: status}
	}
	list := twitchArrayField(body, "data")
	if len(list) == 0 {
		return twitchAPIResult{Err: true, Message: "User not found"}
	}
	data, _ := list[0].(map[string]any)
	if data == nil {
		data = map[string]any{}
	}
	return twitchAPIResult{Message: "Success", Data: data}
}

func twitchGetTwitchAccountByID(ctx context.Context, env *platform.Env, id string) *twitchint.Account {
	if env == nil || id == "" {
		return nil
	}
	account, err := twitchint.New(env).GetTwitchAccountByID(ctx, id)
	if err != nil {
		if ctx != nil && ctx.Err() != nil {
			return nil
		}
		return nil
	}
	return account
}

func twitchGetUserColor(ctx context.Context, env *platform.Env, userID string) (string, int, bool) {
	query := url.Values{}
	query.Set("user_id", userID)
	response, err := twitchHelixCall(ctx, env, platform.TwitchAuth{Kind: platform.TwitchAuthApp}, http.MethodGet, "chat/color", query, nil)
	if err != nil {
		twitchLog(ctx, env, platform.LogLevelError, "getUserColor", "getUserColor failed", map[string]any{
			"userID": userID,
			"error":  err.Error(),
		})
		return "", 500, false
	}
	body, decodeErr := twitchDecodeJSONObject(response.Body)
	if decodeErr != nil {
		return "", 500, false
	}
	if Truthy(twitchErrorField(body)) {
		status, _ := twitchStatusField(body)
		return "", status, false
	}
	list := twitchArrayField(body, "data")
	if len(list) == 0 {
		return "", 500, false
	}
	userData, ok := list[0].(map[string]any)
	if !ok || userData == nil {
		return "", 500, false
	}
	color := twitchStringField(userData, "color")
	if color == "" {
		return "", 0, false
	}
	return color, 0, true
}
