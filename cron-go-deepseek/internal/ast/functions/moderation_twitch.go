package functions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"dimacron/internal/ast"
	"dimacron/internal/doc"
	twitchint "dimacron/internal/integrations/twitch"
	"dimacron/internal/platform"
)

type moderationBanDataBody struct {
	UserID   string `json:"user_id"`
	Duration *int64 `json:"duration,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

type moderationBanRequestBody struct {
	Data moderationBanDataBody `json:"data"`
}

type moderationWarnDataBody struct {
	UserID string `json:"user_id"`
	Reason string `json:"reason"`
}

type moderationWarnRequestBody struct {
	Data moderationWarnDataBody `json:"data"`
}

type moderationEmoteModeBody struct {
	EmoteMode bool `json:"emote_mode"`
}

type moderationChatMessageBody struct {
	BroadcasterID string `json:"broadcaster_id"`
	SenderID      string `json:"sender_id"`
	Message       string `json:"message"`
	ForSourceOnly bool   `json:"for_source_only"`
}

type moderationTwitchRead struct {
	Object  map[string]any
	Error   string
	Message string
	Status  int
	Null    bool
}

func moderationHelix(ctx context.Context, env *platform.Env, auth platform.TwitchAuth, method, path string, query url.Values, body any) (platform.HelixResponse, error) {
	if env == nil || env.Twitch == nil {
		return platform.HelixResponse{}, errors.New("Twitch client is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return env.Twitch.Helix(ctx, auth, method, path, query, body)
}

func moderationAuthError(err error) (*twitchint.AuthError, bool) {
	var authErr *twitchint.AuthError
	if errors.As(err, &authErr) {
		return authErr, true
	}
	return nil, false
}

func moderationAuthMessage(err error) string {
	if authErr, ok := moderationAuthError(err); ok {
		return authErr.Message
	}
	return ""
}

func moderationReadTwitchPayload(body []byte, responseStatus int) moderationTwitchRead {
	if len(body) == 0 {
		return moderationTwitchRead{
			Error:   "empty_response",
			Message: "Twitch API returned an empty response",
			Status:  responseStatus,
		}
	}
	value, err := moderationDecodeJSON(body)
	if err != nil {
		return moderationTwitchRead{
			Error:   "parse_error",
			Message: "Failed to parse Twitch response",
			Status:  responseStatus,
		}
	}
	if value == nil {
		return moderationTwitchRead{Status: responseStatus, Null: true}
	}
	if object, ok := value.(map[string]any); ok {
		return moderationTwitchRead{Object: object, Status: responseStatus}
	}
	return moderationTwitchRead{Object: map[string]any{}, Status: responseStatus}
}

func moderationGetUserByLogin(ctx context.Context, env *platform.Env, login string) moderationUserLookupResult {
	query := moderationQuery("login", login)
	response, err := moderationHelix(ctx, env, platform.TwitchAuth{Kind: platform.TwitchAuthApp}, http.MethodGet, "users", query, nil)
	if err != nil {
		return moderationUserLookupResult{Error: true, Message: moderationInternalErr}
	}
	object, ok := moderationDecodeObject(response.Body)
	if !ok {
		return moderationUserLookupResult{Error: true, Message: moderationInternalErr}
	}
	if response.Status < 200 || response.Status >= 300 || Truthy(object["error"]) {
		message := moderationMessageField(object)
		if message == "" {
			message = moderationStatusText(response.Status)
		}
		status := response.Status
		if parsed, exists := moderationJSONStatus(object); exists {
			status = parsed
		}
		return moderationUserLookupResult{Error: true, Message: message, Status: status}
	}
	items := doc.Array(object, "data")
	if len(items) == 0 {
		return moderationUserLookupResult{Error: true, Message: moderationUserNotFound}
	}
	first, ok := items[0].(map[string]any)
	if !ok {
		return moderationUserLookupResult{Error: false, Message: "Success"}
	}
	return moderationUserLookupResult{
		Error:   false,
		Message: "Success",
		Data: &moderationUserData{
			ID:          doc.String(first, "id"),
			Login:       doc.String(first, "login"),
			DisplayName: doc.String(first, "display_name"),
		},
	}
}

func moderationGetUserByID(ctx context.Context, env *platform.Env, userID string) moderationUserLookupResult {
	query := moderationQuery("id", userID)
	response, err := moderationHelix(ctx, env, platform.TwitchAuth{Kind: platform.TwitchAuthApp}, http.MethodGet, "users", query, nil)
	if err != nil {
		return moderationUserLookupResult{Error: true, Message: moderationInternalErr}
	}
	object, ok := moderationDecodeObject(response.Body)
	if !ok {
		return moderationUserLookupResult{Error: true, Message: moderationInternalErr}
	}
	if Truthy(object["error"]) {
		status, _ := moderationJSONStatus(object)
		return moderationUserLookupResult{
			Error:   true,
			Message: moderationMessageField(object),
			Status:  status,
		}
	}
	items := doc.Array(object, "data")
	if len(items) == 0 {
		return moderationUserLookupResult{Error: true, Message: moderationUserNotFound}
	}
	first, ok := items[0].(map[string]any)
	if !ok {
		return moderationUserLookupResult{Error: false, Message: "Success"}
	}
	return moderationUserLookupResult{
		Error:   false,
		Message: "Success",
		Data: &moderationUserData{
			ID:          doc.String(first, "id"),
			Login:       doc.String(first, "login"),
			DisplayName: doc.String(first, "display_name"),
		},
	}
}

func moderationAddChannelVIP(ctx context.Context, env *platform.Env, channelID, userID string) moderationChannelResult {
	auth := platform.TwitchAuth{Kind: platform.TwitchAuthStreamer, ChannelID: channelID}
	query := moderationQuery("user_id", userID, "broadcaster_id", channelID)
	response, err := moderationHelix(ctx, env, auth, http.MethodPost, "channels/vips", query, nil)
	if err != nil {
		if authErr, ok := moderationAuthError(err); ok {
			message := authErr.Message
			if message == "" {
				message = moderationInternalErr
			}
			return moderationChannelResult{Error: true, Message: message, Status: 403, Type: "permission_error"}
		}
		moderationActionError(ctx, env, "addChannelVIP", "Error in addChannelVIP", map[string]any{
			"function":  "addChannelVIP",
			"channelID": channelID,
			"userID":    userID,
			"error":     err.Error(),
		}, channelID)
		return moderationChannelResult{Error: true, Message: moderationInternalErr, Type: "error"}
	}
	if response.Status != http.StatusNoContent {
		object, ok := moderationDecodeObject(response.Body)
		if !ok {
			return moderationChannelResult{Error: true, Message: moderationInternalErr, Type: "error"}
		}
		status, _ := moderationJSONStatus(object)
		return moderationChannelResult{
			Error:   true,
			Message: moderationMessageField(object),
			Status:  status,
			Type:    moderationErrorField(object),
		}
	}
	return moderationChannelResult{Error: false, Message: "Success", Status: 200}
}

func moderationRemoveChannelVIP(ctx context.Context, env *platform.Env, channelID, userID string) moderationChannelResult {
	auth := platform.TwitchAuth{Kind: platform.TwitchAuthStreamer, ChannelID: channelID}
	query := moderationQuery("user_id", userID, "broadcaster_id", channelID)
	response, err := moderationHelix(ctx, env, auth, http.MethodDelete, "channels/vips", query, nil)
	if err != nil {
		if authErr, ok := moderationAuthError(err); ok {
			message := authErr.Message
			if message == "" {
				message = moderationInternalErr
			}
			return moderationChannelResult{Error: true, Message: message, Status: 403, Type: "permission_error"}
		}
		moderationActionError(ctx, env, "removeChannelVIP", "Error in removeChannelVIP", map[string]any{
			"function":  "removeChannelVIP",
			"channelID": channelID,
			"userID":    userID,
			"error":     err.Error(),
		}, channelID)
		return moderationChannelResult{Error: true, Message: moderationInternalErr, Type: "error"}
	}
	if response.Status != http.StatusNoContent {
		object, ok := moderationDecodeObject(response.Body)
		if !ok {
			return moderationChannelResult{Error: true, Message: moderationInternalErr, Type: "error"}
		}
		status, _ := moderationJSONStatus(object)
		return moderationChannelResult{
			Error:   true,
			Message: moderationMessageField(object),
			Status:  status,
			Type:    moderationErrorField(object),
		}
	}
	return moderationChannelResult{Error: false, Message: "Success", Status: 200}
}

func moderationModeratorsKeys(channelID string) (jsonKey, idsKey, loginsKey, mappingKey string) {
	base := "twitch:" + channelID + ":moderators"
	return base, base + ":ids", base + ":logins", base + ":mapping"
}

func moderationParseModeratorsCache(raw string) (*moderationModeratorsCache, error) {
	var parsed *moderationModeratorsCache
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		return nil, err
	}
	if parsed == nil {
		return nil, errors.New("invalid moderator cache document")
	}
	return parsed, nil
}

func moderationMarshalModeratorsCache(cache moderationModeratorsCache) (string, error) {
	if cache.Data == nil {
		cache.Data = make([]moderationModeratorEntry, 0)
	}
	if cache.IDs == nil {
		cache.IDs = make([]string, 0)
	}
	if cache.Logins == nil {
		cache.Logins = make([]string, 0)
	}
	if cache.DisplayNames == nil {
		cache.DisplayNames = make([]string, 0)
	}
	encoded, err := moderationMarshalJSON(cache)
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}

func moderationCacheGetString(ctx context.Context, client redis.UniversalClient, key string) (string, bool, error) {
	value, err := client.Get(ctx, key).Result()
	if errors.Is(err, redis.Nil) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return value, true, nil
}

func moderationCacheHSetMapping(ctx context.Context, client redis.UniversalClient, key string, mapping []moderationLoginMapping) error {
	if len(mapping) == 0 {
		return nil
	}
	args := make([]any, 0, len(mapping)*2)
	for _, entry := range mapping {
		args = append(args, entry.Login, entry.ID)
	}
	return client.HSet(ctx, key, args...).Err()
}

func moderationUpdateModeratorsCacheAdd(ctx context.Context, client redis.UniversalClient, channelID, userID, login, displayName string) error {
	jsonKey, idsKey, loginsKey, mappingKey := moderationModeratorsKeys(channelID)
	cached, found, err := moderationCacheGetString(ctx, client, jsonKey)
	if err != nil {
		return err
	}
	if !found || cached == "" {
		return nil
	}
	parsed, err := moderationParseModeratorsCache(cached)
	if err != nil {
		return err
	}
	parsed.Data = append(parsed.Data, moderationModeratorEntry{
		UserID:    userID,
		UserLogin: login,
		UserName:  displayName,
	})
	parsed.IDs = append(parsed.IDs, userID)
	parsed.Logins = append(parsed.Logins, login)
	parsed.DisplayNames = append(parsed.DisplayNames, displayName)
	encoded, err := moderationMarshalModeratorsCache(*parsed)
	if err != nil {
		return err
	}
	expiration := time.Duration(moderationTempRoleTTLSeconds) * time.Second
	if err := client.Set(ctx, jsonKey, encoded, expiration).Err(); err != nil {
		return err
	}
	if err := client.SAdd(ctx, idsKey, userID).Err(); err != nil {
		return err
	}
	if err := client.Expire(ctx, idsKey, expiration).Err(); err != nil {
		return err
	}
	if err := client.SAdd(ctx, loginsKey, login).Err(); err != nil {
		return err
	}
	if err := client.Expire(ctx, loginsKey, expiration).Err(); err != nil {
		return err
	}
	if err := client.HSet(ctx, mappingKey, login, userID).Err(); err != nil {
		return err
	}
	return client.Expire(ctx, mappingKey, expiration).Err()
}

func moderationUpdateModeratorsCacheRemove(ctx context.Context, client redis.UniversalClient, channelID, userID string) error {
	jsonKey, idsKey, loginsKey, mappingKey := moderationModeratorsKeys(channelID)
	cached, found, err := moderationCacheGetString(ctx, client, jsonKey)
	if err != nil {
		return err
	}
	if found && cached != "" {
		parsed, err := moderationParseModeratorsCache(cached)
		if err != nil {
			return err
		}
		dataIndex := -1
		for index, entry := range parsed.Data {
			if entry.UserID == userID {
				dataIndex = index
				break
			}
		}
		idsIndex := -1
		for index, id := range parsed.IDs {
			if id == userID {
				idsIndex = index
				break
			}
		}
		if dataIndex != -1 {
			removedLogin := parsed.Data[dataIndex].UserLogin
			loginsIndex := -1
			for index, login := range parsed.Logins {
				if login == removedLogin {
					loginsIndex = index
					break
				}
			}
			parsed.Data = moderationEntrySpliceRemove(parsed.Data, dataIndex)
			parsed.IDs = moderationJSArraySpliceRemove(parsed.IDs, idsIndex)
			if loginsIndex != -1 {
				parsed.Logins = moderationJSArraySpliceRemove(parsed.Logins, loginsIndex)
				parsed.DisplayNames = moderationJSArraySpliceRemove(parsed.DisplayNames, loginsIndex)
			}
			encoded, err := moderationMarshalModeratorsCache(*parsed)
			if err != nil {
				return err
			}
			expiration := time.Duration(moderationTempRoleTTLSeconds) * time.Second
			if err := client.Set(ctx, jsonKey, encoded, expiration).Err(); err != nil {
				return err
			}
			if err := client.SRem(ctx, idsKey, userID).Err(); err != nil {
				return err
			}
			if removedLogin != "" {
				if err := client.SRem(ctx, loginsKey, removedLogin).Err(); err != nil {
					return err
				}
				if err := client.HDel(ctx, mappingKey, removedLogin).Err(); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := client.SRem(ctx, idsKey, userID).Err(); err != nil {
		return err
	}
	if _, err := client.SMembers(ctx, loginsKey).Result(); err != nil {
		return err
	}
	mapping, err := client.HGetAll(ctx, mappingKey).Result()
	if err != nil {
		return err
	}
	for login, id := range mapping {
		if id == userID {
			if err := client.SRem(ctx, loginsKey, login).Err(); err != nil {
				return err
			}
			if err := client.HDel(ctx, mappingKey, login).Err(); err != nil {
				return err
			}
			break
		}
	}
	return nil
}

func moderationAddModerator(ctx context.Context, env *platform.Env, channelID, userID string) moderationAddModeratorResult {
	auth := platform.TwitchAuth{Kind: platform.TwitchAuthStreamer, ChannelID: channelID}
	query := moderationQuery("broadcaster_id", channelID, "user_id", userID)
	response, err := moderationHelix(ctx, env, auth, http.MethodPost, "moderation/moderators", query, nil)
	if err != nil {
		if authErr, ok := moderationAuthError(err); ok {
			message := authErr.Message
			if message == "" {
				message = moderationInternalErr
			}
			return moderationAddModeratorResult{Status: 403, Message: message, Error: "permission_error", Type: "error"}
		}
		moderationActionError(ctx, env, "addModerator", "Error in addModerator", map[string]any{
			"function":  "addModerator",
			"channelID": channelID,
			"userID":    userID,
			"error":     err.Error(),
		}, channelID)
		return moderationAddModeratorResult{Status: 500, Message: moderationInternalErr, Error: err.Error(), Type: "error"}
	}
	if response.Status != http.StatusNoContent {
		object, ok := moderationDecodeObject(response.Body)
		if !ok {
			return moderationAddModeratorResult{Status: 500, Message: moderationInternalErr, Error: "invalid response", Type: "error"}
		}
		return moderationAddModeratorResult{
			Status:  response.Status,
			Message: moderationJSONMessageOr(object, "Failed to add moderator"),
			Error:   moderationErrorField(object),
			Type:    "error",
		}
	}
	userInfo := moderationGetUserByID(ctx, env, userID)
	if !userInfo.Error && userInfo.Data != nil {
		client, cacheErr := moderationCacheClient(ctx, env, "addModerator")
		if cacheErr != nil {
			return moderationAddModeratorResult{Status: 500, Message: moderationInternalErr, Error: cacheErr.Error(), Type: "error"}
		}
		if updateErr := moderationUpdateModeratorsCacheAdd(ctx, client, channelID, userInfo.Data.ID, userInfo.Data.Login, userInfo.Data.DisplayName); updateErr != nil {
			return moderationAddModeratorResult{Status: 500, Message: moderationInternalErr, Error: updateErr.Error(), Type: "error"}
		}
	}
	return moderationAddModeratorResult{Status: 200, Message: "Success"}
}

func moderationRemoveChannelModerator(ctx context.Context, env *platform.Env, channelID, userID string) moderationChannelResult {
	auth := platform.TwitchAuth{Kind: platform.TwitchAuthStreamer, ChannelID: channelID}
	query := moderationQuery("broadcaster_id", channelID, "user_id", userID)
	response, err := moderationHelix(ctx, env, auth, http.MethodDelete, "moderation/moderators", query, nil)
	if err != nil {
		if authErr, ok := moderationAuthError(err); ok {
			message := authErr.Message
			if message == "" {
				message = moderationInternalErr
			}
			return moderationChannelResult{Error: true, Message: message, Status: 403, Type: "permission_error"}
		}
		moderationActionError(ctx, env, "removeChannelModerator", "Error in removeChannelModerator", map[string]any{
			"function":  "removeChannelModerator",
			"channelID": channelID,
			"userID":    userID,
			"error":     err.Error(),
		}, channelID)
		return moderationChannelResult{Error: true, Message: moderationInternalErr, Type: "error"}
	}
	if response.Status != http.StatusNoContent {
		object, ok := moderationDecodeObject(response.Body)
		if !ok {
			return moderationChannelResult{Error: true, Message: moderationInternalErr, Type: "error"}
		}
		status, _ := moderationJSONStatus(object)
		return moderationChannelResult{
			Error:   true,
			Message: moderationMessageField(object),
			Status:  status,
			Type:    moderationErrorField(object),
		}
	}
	client, cacheErr := moderationCacheClient(ctx, env, "removeChannelModerator")
	if cacheErr != nil {
		return moderationChannelResult{Error: true, Message: moderationInternalErr, Type: "error"}
	}
	if updateErr := moderationUpdateModeratorsCacheRemove(ctx, client, channelID, userID); updateErr != nil {
		return moderationChannelResult{Error: true, Message: moderationInternalErr, Type: "error"}
	}
	return moderationChannelResult{Error: false, Message: "Moderator removed", Status: 200, Type: "success"}
}

func moderationClearChat(ctx context.Context, env *platform.Env, channelID string) moderationChannelResult {
	query := moderationQuery("broadcaster_id", channelID, "moderator_id", moderationBotAccountID)
	response, err := moderationHelix(ctx, env, platform.TwitchAuth{Kind: platform.TwitchAuthModerator}, http.MethodDelete, "moderation/chat", query, nil)
	if err != nil {
		if authErr, ok := moderationAuthError(err); ok {
			message := authErr.Message
			if message == "" {
				message = moderationInternalErr
			}
			return moderationChannelResult{Error: true, Message: message, Status: 403, Type: "error"}
		}
		moderationActionError(ctx, env, "clearChat", "Error in clearChat", map[string]any{
			"function":  "clearChat",
			"channelID": channelID,
			"error":     err.Error(),
		}, channelID)
		return moderationChannelResult{Error: true, Message: moderationInternalErr, Status: 500, Type: "error"}
	}
	if response.Status == http.StatusNoContent {
		return moderationChannelResult{Error: false, Message: "Chat cleared", Status: 200}
	}
	object, ok := moderationDecodeObject(response.Body)
	if !ok {
		return moderationChannelResult{Error: true, Message: moderationInternalErr, Status: 500, Type: "error"}
	}
	if Truthy(object["error"]) {
		return moderationChannelResult{Error: true, Message: moderationMessageField(object), Status: 400}
	}
	return moderationChannelResult{Error: false, Message: "Chat cleared", Status: 200}
}

func moderationGetOnlyEmotes(ctx context.Context, env *platform.Env, channelID string) moderationEmoteSettingsResult {
	query := moderationQuery("broadcaster_id", channelID, "moderator_id", moderationBotAccountID)
	response, err := moderationHelix(ctx, env, platform.TwitchAuth{Kind: platform.TwitchAuthModerator}, http.MethodGet, "chat/settings", query, nil)
	if err != nil {
		if authErr, ok := moderationAuthError(err); ok {
			message := authErr.Message
			if message == "" {
				message = moderationInternalErr
			}
			return moderationEmoteSettingsResult{Error: true, Message: message, Status: 403}
		}
		moderationActionError(ctx, env, "getOnlyEmotes", "Error in getOnlyEmotes", map[string]any{
			"function":  "getOnlyEmotes",
			"channelID": channelID,
			"error":     err.Error(),
		}, channelID)
		return moderationEmoteSettingsResult{Error: true, Message: moderationInternalErr, Status: 500, Type: "error"}
	}
	object, ok := moderationDecodeObject(response.Body)
	if !ok {
		return moderationEmoteSettingsResult{Error: true, Message: moderationInternalErr, Status: 500, Type: "error"}
	}
	items := doc.Array(object, "data")
	if len(items) == 0 {
		return moderationEmoteSettingsResult{Error: true, Message: moderationInternalErr, Status: 500, Type: "error"}
	}
	settings, ok := items[0].(map[string]any)
	if !ok {
		return moderationEmoteSettingsResult{Error: true, Message: moderationInternalErr, Status: 500, Type: "error"}
	}
	return moderationEmoteSettingsResult{
		Error:   false,
		Message: "Success",
		Status:  200,
		Data:    doc.Bool(settings, "emote_mode"),
	}
}

func moderationSetOnlyEmotes(ctx context.Context, env *platform.Env, channelID string, emotes bool) moderationSetEmotesResult {
	query := moderationQuery("broadcaster_id", channelID, "moderator_id", moderationBotAccountID)
	body := moderationEmoteModeBody{EmoteMode: emotes}
	response, err := moderationHelix(ctx, env, platform.TwitchAuth{Kind: platform.TwitchAuthModerator}, http.MethodPatch, "chat/settings", query, body)
	if err != nil {
		if authErr, ok := moderationAuthError(err); ok {
			message := authErr.Message
			if message == "" {
				message = moderationInternalErr
			}
			return moderationSetEmotesResult{Error: true, Message: message, Status: 403, Type: "error"}
		}
		moderationActionError(ctx, env, "setOnlyEmotes", "Error in setOnlyEmotes", map[string]any{
			"function":  "setOnlyEmotes",
			"channelID": channelID,
			"emotes":    emotes,
			"error":     err.Error(),
		}, channelID)
		return moderationSetEmotesResult{Error: true, Message: moderationInternalErr, Status: 500, Type: "error"}
	}
	object, ok := moderationDecodeObject(response.Body)
	if !ok {
		return moderationSetEmotesResult{Error: true, Message: moderationInternalErr, Status: 500, Type: "error"}
	}
	if Truthy(object["error"]) {
		status, _ := moderationJSONStatus(object)
		return moderationSetEmotesResult{
			Error:   true,
			Type:    moderationErrorField(object),
			Message: moderationMessageField(object),
			Status:  status,
		}
	}
	rawData, dataExists := object["data"]
	if !dataExists || rawData == nil {
		return moderationSetEmotesResult{Error: true, Message: moderationInternalErr, Status: 500, Type: "error"}
	}
	var settings map[string]any
	if items, ok := rawData.([]any); ok && len(items) > 0 {
		if first, ok := items[0].(map[string]any); ok {
			settings = first
		}
	}
	return moderationSetEmotesResult{
		Error:   false,
		Message: "Success",
		Status:  200,
		Data:    settings,
	}
}

func moderationHeaderNumber(header http.Header, name string) (float64, bool) {
	raw := header.Get(name)
	if strings.TrimSpace(raw) == "" {
		return 0, false
	}
	value, ok := ParseJavascriptNumber(raw)
	if !ok || math.IsNaN(value) || math.IsInf(value, 0) || value < 0 {
		return 0, false
	}
	return value, true
}

func moderationParseDateMs(raw string) (int64, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0, false
	}
	if parsed, err := http.ParseTime(trimmed); err == nil {
		return parsed.UnixMilli(), true
	}
	for _, layout := range []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02T15:04:05.000Z",
		"2006-01-02T15:04:05Z",
		"2006-01-02",
	} {
		if parsed, err := time.Parse(layout, trimmed); err == nil {
			return parsed.UnixMilli(), true
		}
	}
	return 0, false
}

func moderationBanRateLimitHeaders(header http.Header, nowMs int64) (remaining, resetAt, retryAfterMs *float64) {
	if value, ok := moderationHeaderNumber(header, "Ratelimit-Remaining"); ok {
		copy := value
		remaining = &copy
	}
	if value, ok := moderationHeaderNumber(header, "Ratelimit-Reset"); ok {
		ms := value * 1000
		resetAt = &ms
	}
	if value, ok := moderationHeaderNumber(header, "Retry-After"); ok {
		ms := value * 1000
		retryAfterMs = &ms
	} else if raw := header.Get("Retry-After"); raw != "" {
		if date, ok := moderationParseDateMs(raw); ok {
			ms := date - nowMs
			if ms < 0 {
				ms = 0
			}
			retryAfterMs = &ms
		}
	}
	return remaining, resetAt, retryAfterMs
}

func moderationBan(ctx context.Context, env *platform.Env, channelID, userID, moderatorID string, duration *int64, reason string) moderationBanResult {
	data := moderationBanDataBody{UserID: userID}
	if duration != nil && *duration != 0 {
		data.Duration = moderationInt64Pointer(*duration)
	}
	if reason != "" {
		data.Reason = reason
	}
	body := moderationBanRequestBody{Data: data}
	query := moderationQuery("broadcaster_id", channelID, "moderator_id", moderatorID)
	response, err := moderationHelix(ctx, env, platform.TwitchAuth{Kind: platform.TwitchAuthBot}, http.MethodPost, "moderation/bans", query, body)
	if err != nil {
		if authErr, ok := moderationAuthError(err); ok {
			message := authErr.Message
			if message == "" {
				message = moderationInternalErr
			}
			return moderationBanResult{Error: true, Message: message, Status: 403, Type: "permission_error"}
		}
		moderationLog(ctx, env, platform.LogLevelError, "ban", "Error in ban", map[string]any{
			"channelID":   channelID,
			"userID":      userID,
			"moderatorID": moderatorID,
			"duration":    duration,
			"reason":      reason,
			"error":       err.Error(),
		}, platform.LogDestinationConsole, channelID)
		return moderationBanResult{Error: true, Message: moderationInternalErr, Type: "error"}
	}
	remaining, resetAt, retryAfter := moderationBanRateLimitHeaders(response.Header, moderationNowMs(env))
	object := moderationDecodeJSONOrEmpty(response.Body)
	if object == nil {
		return moderationBanResult{Error: true, Message: moderationInternalErr, Type: "error"}
	}
	if response.Status < 200 || response.Status >= 300 || Truthy(object["error"]) {
		message := moderationMessageField(object)
		if message == "" {
			message = moderationStatusText(response.Status)
		}
		if message == "" {
			message = "Twitch ban request failed"
		}
		return moderationBanResult{
			Error:              true,
			Message:            message,
			Status:             response.Status,
			Type:               moderationErrorField(object),
			RateLimitRemaining: remaining,
			RateLimitResetAt:   resetAt,
			RetryAfterMs:       retryAfter,
		}
	}
	var dataOut map[string]any
	if items := doc.Array(object, "data"); len(items) > 0 {
		if first, ok := items[0].(map[string]any); ok {
			dataOut = first
		}
	}
	return moderationBanResult{
		Error:              false,
		Message:            "Success",
		Status:             response.Status,
		Data:               dataOut,
		RateLimitRemaining: remaining,
		RateLimitResetAt:   resetAt,
		RetryAfterMs:       retryAfter,
	}
}

func moderationWarnUser(ctx context.Context, env *platform.Env, channelID, userID, reason string) moderationWarnResult {
	truncated := moderationRuneSlice(reason, 500)
	body := moderationWarnRequestBody{Data: moderationWarnDataBody{UserID: userID, Reason: truncated}}
	query := moderationQuery("broadcaster_id", channelID, "moderator_id", moderationBotAccountID)
	response, err := moderationHelix(ctx, env, platform.TwitchAuth{Kind: platform.TwitchAuthBot}, http.MethodPost, "moderation/warnings", query, body)
	if err != nil {
		if authErr, ok := moderationAuthError(err); ok {
			message := authErr.Message
			if message == "" {
				message = moderationInternalErr
			}
			return moderationWarnResult{Error: true, Message: message, Status: 403, Type: "permission_error"}
		}
		moderationActionError(ctx, env, "warnUser", "Error in warnUser", map[string]any{
			"function":  "warnUser",
			"channelID": channelID,
			"userID":    userID,
			"error":     err.Error(),
		}, channelID)
		return moderationWarnResult{Error: true, Message: moderationInternalErr, Status: 500, Type: "error"}
	}
	object := moderationDecodeJSONOrEmpty(response.Body)
	if object == nil {
		return moderationWarnResult{Error: true, Message: moderationInternalErr, Status: 500, Type: "error"}
	}
	if response.Status < 200 || response.Status >= 300 || Truthy(object["error"]) {
		message := moderationMessageField(object)
		if message == "" {
			message = moderationStatusText(response.Status)
		}
		if message == "" {
			message = "Twitch warn request failed"
		}
		return moderationWarnResult{
			Error:   true,
			Message: message,
			Status:  response.Status,
			Type:    moderationErrorField(object),
		}
	}
	return moderationWarnResult{Error: false, Message: "Warning issued", Status: response.Status}
}

func moderationSendTwitchChatMessage(ctx context.Context, env *platform.Env, channelID, message string) moderationSendChatResult {
	body := moderationChatMessageBody{
		BroadcasterID: channelID,
		SenderID:      moderationBotAccountID,
		Message:       message,
		ForSourceOnly: true,
	}
	response, err := moderationHelix(ctx, env, platform.TwitchAuth{Kind: platform.TwitchAuthApp}, http.MethodPost, "chat/messages", nil, body)
	if err != nil {
		if _, ok := moderationAuthError(err); ok {
			return moderationSendChatResult{Error: true, Message: "Failed to get Twitch app token", Status: 500, Type: "error"}
		}
		return moderationSendChatResult{Error: true, Message: "Error sending Twitch chat message", Status: 500, Type: "error"}
	}
	object, ok := moderationDecodeObject(response.Body)
	if !ok {
		return moderationSendChatResult{Error: true, Message: "Error sending Twitch chat message", Status: 500, Type: "error"}
	}
	if response.Status < 200 || response.Status >= 300 {
		message := "undefined"
		if raw, exists := object["message"]; exists && raw != nil {
			message = ValueString(raw)
		}
		return moderationSendChatResult{
			Error:   true,
			Message: message,
			Status:  response.Status,
			Type:    moderationErrorField(object),
		}
	}
	rawData, dataExists := object["data"]
	if !dataExists || rawData == nil {
		return moderationSendChatResult{Error: true, Message: "Error sending Twitch chat message", Status: 500, Type: "error"}
	}
	var dataOut *moderationSentChatData
	var first map[string]any
	if items := doc.Array(object, "data"); len(items) > 0 {
		if item, ok := items[0].(map[string]any); ok {
			first = item
		}
	}
	if first != nil {
		dataOut = &moderationSentChatData{
			MessageID: doc.String(first, "message_id"),
			Raw:       first,
		}
		if isSentRaw, exists := first["is_sent"]; exists {
			if value, ok := isSentRaw.(bool); ok {
				copy := value
				dataOut.IsSent = &copy
			}
		}
	}
	if dataOut != nil && dataOut.IsSent != nil && !*dataOut.IsSent {
		return moderationSendChatResult{
			Error:   true,
			Message: "Message held for moderation review by Twitch",
			Status:  response.Status,
			Type:    "held_for_moderation",
			Data:    dataOut,
		}
	}
	return moderationSendChatResult{
		Error:   false,
		Message: "Message sent",
		Status:  response.Status,
		Type:    "success",
		Data:    dataOut,
	}
}

func moderationChannelName(ctx context.Context, env *platform.Env, astContext *ast.Context) string {
	if astContext == nil {
		return ""
	}
	if astContext.Streamer != nil && astContext.Streamer.Name != "" {
		return astContext.Streamer.Name
	}
	if env == nil {
		return ""
	}
	account, err := twitchint.New(env).GetTwitchAccountByID(ctx, astContext.BroadcasterID)
	if err != nil || account == nil {
		return ""
	}
	return account.Name
}

func moderationEmoteDisableDelay(raw any) (time.Duration, bool) {
	if raw == nil || !Truthy(raw) {
		return 0, false
	}
	parsed, ok := ParseIntPrefix(strings.ToLower(strings.TrimSpace(ValueString(raw))))
	if !ok {
		return 0, false
	}
	// parseInt returns NaN for non-numeric input and 0 for "0"; negative values
	// are truthy in JavaScript and schedule an immediate timeout.
	if parsed == 0 {
		return 0, false
	}
	if parsed > 0 && parsed > math.MaxInt64/int64(time.Second) {
		parsed = math.MaxInt64 / int64(time.Second)
	}
	return time.Duration(parsed) * time.Second, true
}

func moderationScheduleEmoteDisable(ctx context.Context, env *platform.Env, channelID string, delay time.Duration) {
	if ctx == nil {
		ctx = context.Background()
	}
	clock := platform.Clock(platform.RealClock{})
	if env != nil && env.Clock != nil {
		clock = env.Clock
	}
	var timer <-chan time.Time
	if delay > 0 {
		timer = clock.After(delay)
	}
	go func() {
		if timer != nil {
			select {
			case <-ctx.Done():
				return
			case <-timer:
			}
		}
		if ctx.Err() != nil {
			return
		}
		_, _ = moderationSetOnlyEmotes(ctx, env, channelID, false)
	}()
}

func moderationFormatSeconds(value int64) string {
	return strconv.FormatInt(value, 10)
}

func moderationWarnReasonError() string {
	return "warn: reason must be at most 500 characters"
}

func moderationPermitUsage() string {
	return "Usage: $(permit [user] [seconds]). No arguments permits everyone for 60s; a number permits everyone for that many seconds (1-600); a username permits only that user."
}

func moderationPermitLoginPattern(login string) bool {
	if len(login) < 1 || len(login) > 25 {
		return false
	}
	for index := 0; index < len(login); index++ {
		ch := login[index]
		if (ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9') || ch == '_' {
			continue
		}
		return false
	}
	return true
}

type moderationPermitTarget struct {
	Login   *string
	Seconds int64
}

func moderationParsePermitSeconds(raw string) (int64, bool, bool) {
	if raw == "" {
		return 0, false, false
	}
	for index := 0; index < len(raw); index++ {
		if raw[index] < '0' || raw[index] > '9' {
			return 0, false, false
		}
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || value < 1 || value > 600 {
		return 0, false, true
	}
	return value, true, false
}

// moderationParsePermitArgs returns target, usage error text. The second result
// is the exact baseline error message (empty when parsing succeeded).
func moderationParsePermitArgs(rawArgs []string) (moderationPermitTarget, string) {
	args := make([]string, 0, len(rawArgs))
	for _, raw := range rawArgs {
		trimmed := strings.TrimSpace(raw)
		if trimmed != "" {
			args = append(args, trimmed)
		}
	}
	if len(args) == 0 {
		return moderationPermitTarget{Seconds: 60}, ""
	}
	if len(args) > 2 {
		return moderationPermitTarget{}, moderationPermitUsage()
	}
	first := args[0]
	firstSeconds, firstValid, firstInvalidRange := moderationParsePermitSeconds(first)
	if len(args) == 1 {
		if firstValid {
			return moderationPermitTarget{Seconds: firstSeconds}, ""
		}
		if firstInvalidRange {
			return moderationPermitTarget{}, "Duration must be between 1 and 600 seconds."
		}
		login := moderationNormalizePermitLogin(first)
		if !moderationPermitLoginPattern(login) {
			return moderationPermitTarget{}, moderationPermitUsage()
		}
		return moderationPermitTarget{Login: &login, Seconds: 60}, ""
	}
	login := moderationNormalizePermitLogin(first)
	if firstValid || firstInvalidRange || !moderationPermitLoginPattern(login) {
		return moderationPermitTarget{}, moderationPermitUsage()
	}
	second := args[1]
	seconds, valid, _ := moderationParsePermitSeconds(second)
	if !valid {
		return moderationPermitTarget{}, "Duration must be a number between 1 and 600 seconds."
	}
	return moderationPermitTarget{Login: &login, Seconds: seconds}, ""
}

func moderationPermitUserKey(channelID, login string) string {
	return "moderation:" + channelID + ":permit:user:" + strings.ToLower(login)
}

func moderationPermitChannelKey(channelID string) string {
	return "moderation:" + channelID + ":permit:channel"
}

func moderationGrantPermit(ctx context.Context, env *platform.Env, channelID string, seconds int64, login *string) error {
	client, err := moderationCacheClient(ctx, env, "moderation.grantPermit")
	if err != nil {
		return err
	}
	key := moderationPermitChannelKey(channelID)
	if login != nil && *login != "" {
		key = moderationPermitUserKey(channelID, *login)
	}
	expiresAt := moderationNowMs(env) + seconds*1000
	return client.Set(ctx, key, fmt.Sprintf("%d", expiresAt), time.Duration(seconds)*time.Second).Err()
}

func moderationIsTwitchModeratorByID(ctx context.Context, env *platform.Env, channelID, userID string, skipCache ...bool) moderationModeratorStatus {
	skip := len(skipCache) > 0 && skipCache[0]
	client, err := moderationCacheClient(ctx, env, "isTwitchModeratorById")
	if err != nil {
		return moderationModeratorStatus{Error: true, Message: moderationInternalErr}
	}
	_, idsKey, _, _ := moderationModeratorsKeys(channelID)
	if !skip {
		member, err := client.SIsMember(ctx, idsKey, userID).Result()
		if err != nil {
			return moderationModeratorStatus{Error: true, Message: moderationInternalErr}
		}
		if member {
			return moderationModeratorStatus{IsModerator: true, Message: "User is a moderator"}
		}
		exists, err := client.Exists(ctx, idsKey).Result()
		if err != nil {
			return moderationModeratorStatus{Error: true, Message: moderationInternalErr}
		}
		if exists == 1 {
			return moderationModeratorStatus{IsModerator: false, Message: "User is not a moderator"}
		}
	}
	result := moderationGetChannelModerators(ctx, env, channelID, nil, true)
	if result.Error {
		return moderationModeratorStatus{Error: true, Message: result.Message}
	}
	isModerator := false
	for _, id := range result.IDs {
		if id == userID {
			isModerator = true
			break
		}
	}
	message := "User is not a moderator"
	if isModerator {
		message = "User is a moderator"
	}
	return moderationModeratorStatus{IsModerator: isModerator, Message: message}
}

func moderationGetChannelModerators(ctx context.Context, env *platform.Env, channelID string, userIDs []string, useCache bool) moderationModeratorsResult {
	client, err := moderationCacheClient(ctx, env, "getChannelModerators")
	if err != nil {
		return moderationModeratorsResult{Error: true, Message: moderationInternalErr}
	}
	jsonKey, idsKey, loginsKey, mappingKey := moderationModeratorsKeys(channelID)
	if useCache {
		cached, found, err := moderationCacheGetString(ctx, client, jsonKey)
		if err != nil {
			return moderationModeratorsResult{Error: true, Message: moderationInternalErr}
		}
		if found && cached != "" {
			parsed, err := moderationParseModeratorsCache(cached)
			if err != nil {
				return moderationModeratorsResult{Error: true, Message: moderationInternalErr}
			}
			return moderationModeratorsResult{
				Error:        false,
				Message:      "Success (from cache)",
				Data:         parsed.Data,
				IDs:          parsed.IDs,
				Logins:       parsed.Logins,
				DisplayNames: parsed.DisplayNames,
			}
		}
	}
	auth := platform.TwitchAuth{Kind: platform.TwitchAuthStreamer, ChannelID: channelID}
	query := moderationQuery("broadcaster_id", channelID)
	for _, userID := range userIDs {
		query.Add("user_id", userID)
	}
	response, err := moderationHelix(ctx, env, auth, http.MethodGet, "moderation/moderators", query, nil)
	if err != nil {
		if authErr, ok := moderationAuthError(err); ok {
			message := authErr.Message
			if message == "" {
				message = moderationInternalErr
			}
			return moderationModeratorsResult{Error: true, Message: message, Status: 403}
		}
		moderationActionError(ctx, env, "getChannelModerators", "Error in getChannelModerators", map[string]any{
			"function":  "getChannelModerators",
			"channelID": channelID,
			"userIDs":   userIDs,
			"cache":     useCache,
			"error":     err.Error(),
		}, channelID)
		return moderationModeratorsResult{Error: true, Message: moderationInternalErr}
	}
	object, ok := moderationDecodeObject(response.Body)
	if !ok {
		return moderationModeratorsResult{Error: true, Message: moderationInternalErr}
	}
	if Truthy(object["error"]) {
		status, _ := moderationJSONStatus(object)
		return moderationModeratorsResult{
			Error:   true,
			Message: moderationMessageField(object),
			Status:  status,
		}
	}
	rawData, exists := object["data"]
	items, arrayOK := rawData.([]any)
	if !exists || !arrayOK {
		return moderationModeratorsResult{Error: true, Message: moderationInternalErr}
	}
	if len(items) == 0 {
		empty := moderationModeratorsCache{
			Error:        false,
			Message:      "Success",
			Data:         make([]moderationModeratorEntry, 0),
			IDs:          make([]string, 0),
			Logins:       make([]string, 0),
			DisplayNames: make([]string, 0),
		}
		if useCache {
			encoded, err := moderationMarshalModeratorsCache(empty)
			if err != nil {
				return moderationModeratorsResult{Error: true, Message: moderationInternalErr}
			}
			if err := client.Set(ctx, jsonKey, encoded, time.Duration(moderationTempRoleTTLSeconds)*time.Second).Err(); err != nil {
				return moderationModeratorsResult{Error: true, Message: moderationInternalErr}
			}
			for _, key := range []string{idsKey, loginsKey, mappingKey} {
				if err := client.Del(ctx, key).Err(); err != nil {
					return moderationModeratorsResult{Error: true, Message: moderationInternalErr}
				}
			}
		}
		return moderationModeratorsResult{
			Error:        false,
			Message:      "Success",
			Data:         empty.Data,
			IDs:          empty.IDs,
			Logins:       empty.Logins,
			DisplayNames: empty.DisplayNames,
		}
	}
	entries := make([]moderationModeratorEntry, 0, len(items))
	ids := make([]string, 0, len(items))
	logins := make([]string, 0, len(items))
	displayNames := make([]string, 0, len(items))
	mapping := make([]moderationLoginMapping, 0, len(items))
	for _, item := range items {
		entryMap, ok := item.(map[string]any)
		if !ok {
			return moderationModeratorsResult{Error: true, Message: moderationInternalErr}
		}
		entry := moderationModeratorEntry{
			UserID:    doc.String(entryMap, "user_id"),
			UserLogin: doc.String(entryMap, "user_login"),
			UserName:  doc.String(entryMap, "user_name"),
		}
		entries = append(entries, entry)
		ids = append(ids, entry.UserID)
		logins = append(logins, entry.UserLogin)
		displayNames = append(displayNames, entry.UserName)
		mapping = append(mapping, moderationLoginMapping{Login: entry.UserLogin, ID: entry.UserID})
	}
	result := moderationModeratorsResult{
		Error:        false,
		Message:      "Success",
		Data:         entries,
		IDs:          ids,
		Logins:       logins,
		DisplayNames: displayNames,
	}
	if useCache {
		cached := moderationModeratorsCache{
			Error:        false,
			Message:      "Success",
			Data:         entries,
			IDs:          ids,
			Logins:       logins,
			DisplayNames: displayNames,
		}
		encoded, err := moderationMarshalModeratorsCache(cached)
		if err != nil {
			return moderationModeratorsResult{Error: true, Message: moderationInternalErr}
		}
		expiration := time.Duration(moderationTempRoleTTLSeconds) * time.Second
		if err := client.Set(ctx, jsonKey, encoded, expiration).Err(); err != nil {
			return moderationModeratorsResult{Error: true, Message: moderationInternalErr}
		}
		for _, key := range []string{idsKey, loginsKey, mappingKey} {
			if err := client.Del(ctx, key).Err(); err != nil {
				return moderationModeratorsResult{Error: true, Message: moderationInternalErr}
			}
		}
		if len(ids) > 0 {
			members := make([]any, len(ids))
			for index, id := range ids {
				members[index] = id
			}
			if err := client.SAdd(ctx, idsKey, members...).Err(); err != nil {
				return moderationModeratorsResult{Error: true, Message: moderationInternalErr}
			}
			if err := client.Expire(ctx, idsKey, expiration).Err(); err != nil {
				return moderationModeratorsResult{Error: true, Message: moderationInternalErr}
			}
		}
		if len(logins) > 0 {
			members := make([]any, len(logins))
			for index, login := range logins {
				members[index] = login
			}
			if err := client.SAdd(ctx, loginsKey, members...).Err(); err != nil {
				return moderationModeratorsResult{Error: true, Message: moderationInternalErr}
			}
			if err := client.Expire(ctx, loginsKey, expiration).Err(); err != nil {
				return moderationModeratorsResult{Error: true, Message: moderationInternalErr}
			}
		}
		if len(mapping) > 0 {
			if err := moderationCacheHSetMapping(ctx, client, mappingKey, mapping); err != nil {
				return moderationModeratorsResult{Error: true, Message: moderationInternalErr}
			}
			if err := client.Expire(ctx, mappingKey, expiration).Err(); err != nil {
				return moderationModeratorsResult{Error: true, Message: moderationInternalErr}
			}
		}
	}
	return result
}
