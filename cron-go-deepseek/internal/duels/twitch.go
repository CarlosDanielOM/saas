package duels

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/redis/go-redis/v9"

	"dimacron/internal/ast"
	"dimacron/internal/doc"
	twitchclient "dimacron/internal/integrations/twitch"
	"dimacron/internal/platform"
	"dimacron/internal/roles"
	"dimacron/internal/wire"
)

// EnvTwitch implements Twitch, ChatSender and EditorChecker over platform.Env,
// the shared Twitch and cache adapters and the reusable roles package helpers.
type EnvTwitch struct {
	env     *platform.Env
	remover *roles.Remover
	sender  *roles.Sender
}

// NewEnvTwitch builds the Twitch adapter for one worker Env.
func NewEnvTwitch(env *platform.Env) *EnvTwitch {
	cache := &removeRoleCache{env: env}
	activity := botActivityAdapter{recorder: ast.NewMongoActivityRecorder(env), env: env}
	return &EnvTwitch{
		env:     env,
		remover: roles.NewRemover(env, cache),
		sender:  roles.NewSender(env, activity),
	}
}

func ensureContext(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

func (t *EnvTwitch) logConsoleError(ctx context.Context, function, message string, fields map[string]any) {
	if t == nil || t.env == nil || t.env.Log == nil {
		return
	}
	if fields == nil {
		fields = map[string]any{}
	}
	fields["function"] = function
	_ = t.env.Log.Log(ensureContext(ctx), platform.LogLevelError, "duel", message, fields, platform.LogOptions{
		Destination: platform.LogDestinationConsole,
	})
}

func decodeJSON(body []byte) (any, error) {
	var payload any
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, err
	}
	return payload, nil
}

func marshalJSONNoEscape(value any) ([]byte, error) {
	return wire.MarshalJSON(value)
}

func jsonIntWithFallback(payload any, field string, fallback int) int {
	value := doc.Get(payload, field)
	if value == nil {
		return fallback
	}
	switch value.(type) {
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64:
		return int(doc.Int(value))
	default:
		return fallback
	}
}

func parseTwitchUser(raw map[string]any) *User {
	if raw == nil {
		return nil
	}
	return &User{
		ID:          doc.String(raw, "id"),
		Login:       doc.String(raw, "login"),
		DisplayName: doc.String(raw, "display_name"),
	}
}

// GetUserByLogin ports functions/users/get_user_by_login.users.ts.
func (t *EnvTwitch) GetUserByLogin(ctx context.Context, login string) UserResponse {
	ctx = ensureContext(ctx)
	if t == nil || t.env == nil || t.env.Twitch == nil {
		t.logConsoleError(ctx, "getTwitchUserByLogin", "Error in getTwitchUserByLogin:", map[string]any{"login": login, "error": "Twitch integration is not configured"})
		return UserResponse{Error: true, Message: "Internal server error"}
	}
	query := url.Values{}
	query.Set("login", login)
	response, err := t.env.Twitch.Helix(ctx, platform.TwitchAuth{Kind: platform.TwitchAuthApp}, http.MethodGet, "users", query, nil)
	if err != nil {
		t.logConsoleError(ctx, "getTwitchUserByLogin", "Error in getTwitchUserByLogin:", map[string]any{"login": login, "error": err.Error()})
		return UserResponse{Error: true, Message: "Internal server error"}
	}
	payload, err := decodeJSON(response.Body)
	if err != nil {
		t.logConsoleError(ctx, "getTwitchUserByLogin", "Error in getTwitchUserByLogin:", map[string]any{"login": login, "error": err.Error()})
		return UserResponse{Error: true, Message: "Internal server error"}
	}
	if response.Status < http.StatusOK || response.Status >= http.StatusMultipleChoices || truthy(doc.Get(payload, "error")) {
		message := doc.String(payload, "message")
		if message == "" {
			message = http.StatusText(response.Status)
		}
		return UserResponse{
			Error:   true,
			Message: message,
			Status:  jsonIntWithFallback(payload, "status", response.Status),
		}
	}
	data := doc.Array(payload, "data")
	if len(data) == 0 {
		return UserResponse{Error: true, Message: "User not found"}
	}
	return UserResponse{Error: false, Message: "Success", User: parseTwitchUser(doc.Map(data[0]))}
}

// GetUserByID ports functions/users/get_user_by_id.users.ts.
func (t *EnvTwitch) GetUserByID(ctx context.Context, userID string) UserResponse {
	ctx = ensureContext(ctx)
	if t == nil || t.env == nil || t.env.Twitch == nil {
		t.logConsoleError(ctx, "getTwitchUserById", "Error in getTwitchUserById:", map[string]any{"userID": userID, "error": "Twitch integration is not configured"})
		return UserResponse{Error: true, Message: "Internal server error"}
	}
	query := url.Values{}
	query.Set("id", userID)
	response, err := t.env.Twitch.Helix(ctx, platform.TwitchAuth{Kind: platform.TwitchAuthApp}, http.MethodGet, "users", query, nil)
	if err != nil {
		t.logConsoleError(ctx, "getTwitchUserById", "Error in getTwitchUserById:", map[string]any{"userID": userID, "error": err.Error()})
		return UserResponse{Error: true, Message: "Internal server error"}
	}
	payload, err := decodeJSON(response.Body)
	if err != nil {
		t.logConsoleError(ctx, "getTwitchUserById", "Error in getTwitchUserById:", map[string]any{"userID": userID, "error": err.Error()})
		return UserResponse{Error: true, Message: "Internal server error"}
	}
	if truthy(doc.Get(payload, "error")) {
		return UserResponse{
			Error:   true,
			Message: doc.String(payload, "message"),
			Status:  jsonIntWithFallback(payload, "status", 0),
		}
	}
	data := doc.Array(payload, "data")
	if len(data) == 0 {
		return UserResponse{Error: true, Message: "User not found"}
	}
	return UserResponse{Error: false, Message: "Success", User: parseTwitchUser(doc.Map(data[0]))}
}

// GetChannelModerators ports functions/moderation/get_moderators.moderation.ts
// for the uncached path used by duel completion. The cache client is still
// acquired first, preserving its outage behavior.
func (t *EnvTwitch) GetChannelModerators(ctx context.Context, channelID string, userIDs []string) ModeratorsResponse {
	ctx = ensureContext(ctx)
	if t == nil || t.env == nil || t.env.Cache == nil {
		return ModeratorsResponse{Error: true, Message: "Internal server error"}
	}
	if _, err := t.env.Cache.Client(ctx, "getChannelModerators"); err != nil {
		t.logConsoleError(ctx, "getChannelModerators", "Error in getChannelModerators:", map[string]any{"channelID": channelID, "error": err.Error()})
		return ModeratorsResponse{Error: true, Message: "Internal server error"}
	}
	if t.env.Twitch == nil {
		return ModeratorsResponse{Error: true, Message: "Internal server error"}
	}
	query := url.Values{}
	query.Set("broadcaster_id", channelID)
	for _, userID := range userIDs {
		query.Add("user_id", userID)
	}
	response, err := t.env.Twitch.Helix(ctx, platform.TwitchAuth{Kind: platform.TwitchAuthStreamer, ChannelID: channelID}, http.MethodGet, "moderation/moderators", query, nil)
	if err != nil {
		var authErr *twitchclient.AuthError
		if errors.As(err, &authErr) && authErr.Kind == platform.TwitchAuthStreamer {
			message := authErr.Message
			if message == "" {
				message = err.Error()
			}
			return ModeratorsResponse{Error: true, Message: message, Status: http.StatusForbidden}
		}
		t.logConsoleError(ctx, "getChannelModerators", "Error in getChannelModerators:", map[string]any{"channelID": channelID, "error": err.Error()})
		return ModeratorsResponse{Error: true, Message: "Internal server error"}
	}
	payload, err := decodeJSON(response.Body)
	if err != nil {
		t.logConsoleError(ctx, "getChannelModerators", "Error in getChannelModerators:", map[string]any{"channelID": channelID, "error": err.Error()})
		return ModeratorsResponse{Error: true, Message: "Internal server error"}
	}
	if truthy(doc.Get(payload, "error")) {
		return ModeratorsResponse{
			Error:   true,
			Message: doc.String(payload, "message"),
			Status:  jsonIntWithFallback(payload, "status", 0),
		}
	}
	dataRaw := doc.Get(payload, "data")
	data, ok := dataRaw.([]any)
	if !ok {
		return ModeratorsResponse{Error: true, Message: "Internal server error"}
	}
	if len(data) == 0 {
		return ModeratorsResponse{Error: false, Message: "Success", Data: []Moderator{}}
	}
	moderators := make([]Moderator, 0, len(data))
	for _, item := range data {
		entry := doc.Map(item)
		if entry == nil {
			return ModeratorsResponse{Error: true, Message: "Internal server error"}
		}
		moderators = append(moderators, Moderator{
			UserID:    doc.String(entry, "user_id"),
			UserLogin: doc.String(entry, "user_login"),
			UserName:  doc.String(entry, "user_name"),
		})
	}
	return ModeratorsResponse{Error: false, Message: "Success", Data: moderators}
}

type banRequestBody struct {
	Data banRequestData `json:"data"`
}

type banRequestData struct {
	UserID   string `json:"user_id"`
	Duration int64  `json:"duration,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

// Ban ports functions/moderation/ban.moderation.ts. The moderation action is
// always executed by the bot account and paired with the bot moderator ID.
func (t *EnvTwitch) Ban(ctx context.Context, channelID, userID string, durationSeconds int64, reason string) OperationResponse {
	ctx = ensureContext(ctx)
	if t == nil || t.env == nil || t.env.Twitch == nil {
		return OperationResponse{Error: true, Message: "Internal server error", Type: "error"}
	}
	query := url.Values{}
	query.Set("broadcaster_id", channelID)
	query.Set("moderator_id", TwitchBotAccountID)
	body := banRequestBody{Data: banRequestData{UserID: userID}}
	if durationSeconds != 0 {
		body.Data.Duration = durationSeconds
	}
	if reason != "" {
		body.Data.Reason = reason
	}
	response, err := t.env.Twitch.Helix(
		ctx,
		platform.TwitchAuth{Kind: platform.TwitchAuthModerator},
		http.MethodPost,
		"moderation/bans",
		query,
		body,
	)
	if err != nil {
		var authErr *twitchclient.AuthError
		if errors.As(err, &authErr) {
			message := authErr.Message
			if message == "" {
				message = err.Error()
			}
			return OperationResponse{Error: true, Message: message, Status: http.StatusForbidden, Type: "permission_error"}
		}
		t.logConsoleError(ctx, "ban", "Error in ban:", map[string]any{"channelID": channelID, "userID": userID, "error": err.Error()})
		return OperationResponse{Error: true, Message: "Internal server error", Type: "error"}
	}
	payload, decodeErr := decodeJSON(response.Body)
	if decodeErr != nil {
		payload = map[string]any{}
	}
	if response.Status < http.StatusOK || response.Status >= http.StatusMultipleChoices || truthy(doc.Get(payload, "error")) {
		message := doc.String(payload, "message")
		if message == "" {
			message = http.StatusText(response.Status)
		}
		if message == "" {
			message = "Twitch ban request failed"
		}
		return OperationResponse{
			Error:   true,
			Message: message,
			Status:  response.Status,
			Type:    doc.String(payload, "error"),
		}
	}
	return OperationResponse{Error: false, Message: "Success", Status: response.Status}
}

// RemoveModerator delegates to the shared roles remover so the streamer token
// and moderator cache invalidation match remove_moderator.channel.ts.
func (t *EnvTwitch) RemoveModerator(ctx context.Context, channelID, userID string) OperationResponse {
	ctx = ensureContext(ctx)
	if t == nil || t.remover == nil {
		return OperationResponse{Error: true, Message: "Internal server error", Type: "error"}
	}
	result := t.remover.RemoveModerator(ctx, channelID, userID)
	return OperationResponse{Error: result.Error, Message: result.Message, Status: result.Status, Type: result.Type}
}

// AddModerator ports functions/channels/add_moderator.channel.ts, including
// the conditional moderator cache update when a cached JSON list exists.
func (t *EnvTwitch) AddModerator(ctx context.Context, channelID, userID string) OperationResponse {
	ctx = ensureContext(ctx)
	if t == nil || t.env == nil || t.env.Twitch == nil {
		return OperationResponse{Error: true, Message: "Internal server error", Status: http.StatusInternalServerError, Type: "error"}
	}
	query := url.Values{}
	query.Set("broadcaster_id", channelID)
	query.Set("user_id", userID)
	response, err := t.env.Twitch.Helix(
		ctx,
		platform.TwitchAuth{Kind: platform.TwitchAuthStreamer, ChannelID: channelID},
		http.MethodPost,
		"moderation/moderators",
		query,
		nil,
	)
	if err != nil {
		var authErr *twitchclient.AuthError
		if errors.As(err, &authErr) && authErr.Kind == platform.TwitchAuthStreamer {
			message := authErr.Message
			if message == "" {
				message = err.Error()
			}
			return OperationResponse{Error: true, Message: message, Status: http.StatusForbidden, Type: "permission_error"}
		}
		t.logConsoleError(ctx, "addModerator", "Error in addModerator:", map[string]any{"channelID": channelID, "userID": userID, "error": err.Error()})
		return OperationResponse{Error: true, Message: "Internal server error", Status: http.StatusInternalServerError, Type: "error"}
	}
	if response.Status != http.StatusNoContent {
		payload, decodeErr := decodeJSON(response.Body)
		if decodeErr != nil {
			t.logConsoleError(ctx, "addModerator", "Error in addModerator:", map[string]any{"channelID": channelID, "userID": userID, "error": decodeErr.Error()})
			return OperationResponse{Error: true, Message: "Internal server error", Status: http.StatusInternalServerError, Type: "error"}
		}
		message := doc.String(payload, "message")
		if message == "" {
			message = "Failed to add moderator"
		}
		return OperationResponse{
			Error:   doc.String(payload, "error") != "",
			Message: message,
			Status:  response.Status,
			Type:    "error",
		}
	}
	userInfo := t.GetUserByID(ctx, userID)
	if !userInfo.Error && userInfo.User != nil {
		if err := t.updateModeratorCacheAfterAdd(ctx, channelID, *userInfo.User); err != nil {
			t.logConsoleError(ctx, "addModerator", "Error in addModerator:", map[string]any{"channelID": channelID, "userID": userID, "error": err.Error()})
			return OperationResponse{Error: true, Message: "Internal server error", Status: http.StatusInternalServerError, Type: "error"}
		}
	}
	return OperationResponse{Error: false, Message: "Success", Status: http.StatusOK}
}

func (t *EnvTwitch) updateModeratorCacheAfterAdd(ctx context.Context, channelID string, user User) error {
	if t.env.Cache == nil {
		return errors.New("addModerator: cache is not configured")
	}
	client, err := t.env.Cache.Client(ctx, "addModerator")
	if err != nil {
		return err
	}
	if client == nil {
		return errors.New("addModerator: cache client is nil")
	}
	jsonKey := "twitch:" + channelID + ":moderators"
	idsKey := jsonKey + ":ids"
	loginsKey := jsonKey + ":logins"
	mappingKey := jsonKey + ":mapping"
	cachedJSON, err := client.Get(ctx, jsonKey).Result()
	if errors.Is(err, redis.Nil) {
		return nil
	}
	if err != nil {
		return err
	}
	if cachedJSON == "" {
		return nil
	}
	var parsed any
	if err := json.Unmarshal([]byte(cachedJSON), &parsed); err != nil {
		return err
	}
	parsedMap, ok := parsed.(map[string]any)
	if !ok || parsedMap == nil {
		return errors.New("moderator cache is not an object")
	}
	dataRaw, ok := parsedMap["data"].([]any)
	if !ok {
		return errors.New("moderator cache data is not an array")
	}
	idsRaw, ok := parsedMap["ids"].([]any)
	if !ok {
		return errors.New("moderator cache ids is not an array")
	}
	loginsRaw, ok := parsedMap["logins"].([]any)
	if !ok {
		return errors.New("moderator cache logins is not an array")
	}
	displayNamesRaw, ok := parsedMap["displayNames"].([]any)
	if !ok {
		return errors.New("moderator cache displayNames is not an array")
	}
	newMod := map[string]any{
		"user_id":    user.ID,
		"user_login": user.Login,
		"user_name":  user.DisplayName,
	}
	parsedMap["data"] = append(dataRaw, newMod)
	parsedMap["ids"] = append(idsRaw, user.ID)
	parsedMap["logins"] = append(loginsRaw, user.Login)
	parsedMap["displayNames"] = append(displayNamesRaw, user.DisplayName)
	encoded, err := marshalJSONNoEscape(parsedMap)
	if err != nil {
		return err
	}
	ttl := 7200 * time.Second
	if err := client.Set(ctx, jsonKey, string(encoded), ttl).Err(); err != nil {
		return err
	}
	if err := client.SAdd(ctx, idsKey, user.ID).Err(); err != nil {
		return err
	}
	if err := client.Expire(ctx, idsKey, ttl).Err(); err != nil {
		return err
	}
	if err := client.SAdd(ctx, loginsKey, user.Login).Err(); err != nil {
		return err
	}
	if err := client.Expire(ctx, loginsKey, ttl).Err(); err != nil {
		return err
	}
	if err := client.HSet(ctx, mappingKey, map[string]any{user.Login: user.ID}).Err(); err != nil {
		return err
	}
	if err := client.Expire(ctx, mappingKey, ttl).Err(); err != nil {
		return err
	}
	return nil
}

// IsEditorLogin acquires the `duel-timeout` cache client and checks the
// canonical editor login set (lowercased login).
func (t *EnvTwitch) IsEditorLogin(ctx context.Context, channelID, login string) (bool, error) {
	ctx = ensureContext(ctx)
	if t == nil || t.env == nil || t.env.Cache == nil {
		return false, errors.New("duel-timeout: cache is not configured")
	}
	client, err := t.env.Cache.Client(ctx, "duel-timeout")
	if err != nil {
		return false, err
	}
	if client == nil {
		return false, errors.New("duel-timeout: cache client is nil")
	}
	normalized := lowerLogin(login)
	if normalized == "" {
		return false, nil
	}
	member, err := client.SIsMember(ctx, "twitch:"+channelID+":editors", normalized).Result()
	if err != nil {
		return false, err
	}
	return member, nil
}

// SendChat delegates to the shared roles chat sender for plain system messages.
func (t *EnvTwitch) SendChat(ctx context.Context, channelID, message string) ChatResponse {
	ctx = ensureContext(ctx)
	if t == nil || t.sender == nil {
		return ChatResponse{Error: true, Message: "Error sending Twitch chat message", Status: http.StatusInternalServerError, Type: "error"}
	}
	result := t.sender.SendChatMessage(ctx, channelID, message)
	return ChatResponse{
		Error:   result.Error,
		Message: result.Message,
		Status:  result.Status,
		Type:    result.Type,
		Reason:  result.Reason,
	}
}

type removeRoleCache struct {
	env *platform.Env
}

func (c *removeRoleCache) client(ctx context.Context) (redis.UniversalClient, error) {
	if c == nil || c.env == nil || c.env.Cache == nil {
		return nil, errors.New("removeChannelModerator: cache is not configured")
	}
	ctx = ensureContext(ctx)
	client, err := c.env.Cache.Client(ctx, "removeChannelModerator")
	if err != nil {
		return nil, err
	}
	if client == nil {
		return nil, errors.New("removeChannelModerator: cache client is nil")
	}
	return client, nil
}

func (c *removeRoleCache) Get(ctx context.Context, key string) (string, bool, error) {
	client, err := c.client(ctx)
	if err != nil {
		return "", false, err
	}
	value, err := client.Get(ensureContext(ctx), key).Result()
	if errors.Is(err, redis.Nil) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return value, true, nil
}

func (c *removeRoleCache) Set(ctx context.Context, key, value string, ttl time.Duration) error {
	client, err := c.client(ctx)
	if err != nil {
		return err
	}
	return client.Set(ensureContext(ctx), key, value, ttl).Err()
}

func (c *removeRoleCache) Del(ctx context.Context, key string) error {
	client, err := c.client(ctx)
	if err != nil {
		return err
	}
	return client.Del(ensureContext(ctx), key).Err()
}

func (c *removeRoleCache) RPush(ctx context.Context, key, value string) error {
	client, err := c.client(ctx)
	if err != nil {
		return err
	}
	return client.RPush(ensureContext(ctx), key, value).Err()
}

func (c *removeRoleCache) Expire(ctx context.Context, key string, ttl time.Duration) error {
	client, err := c.client(ctx)
	if err != nil {
		return err
	}
	return client.Expire(ensureContext(ctx), key, ttl).Err()
}

func (c *removeRoleCache) LRange(ctx context.Context, key string) ([]string, error) {
	client, err := c.client(ctx)
	if err != nil {
		return nil, err
	}
	return client.LRange(ensureContext(ctx), key, 0, -1).Result()
}

func (c *removeRoleCache) SRem(ctx context.Context, key string, members ...string) error {
	client, err := c.client(ctx)
	if err != nil {
		return err
	}
	args := make([]any, len(members))
	for index, member := range members {
		args[index] = member
	}
	return client.SRem(ensureContext(ctx), key, args...).Err()
}

func (c *removeRoleCache) SMembers(ctx context.Context, key string) ([]string, error) {
	client, err := c.client(ctx)
	if err != nil {
		return nil, err
	}
	return client.SMembers(ensureContext(ctx), key).Result()
}

func (c *removeRoleCache) HGetAll(ctx context.Context, key string) (map[string]string, error) {
	client, err := c.client(ctx)
	if err != nil {
		return nil, err
	}
	return client.HGetAll(ensureContext(ctx), key).Result()
}

func (c *removeRoleCache) HDel(ctx context.Context, key string, fields ...string) error {
	client, err := c.client(ctx)
	if err != nil {
		return err
	}
	return client.HDel(ensureContext(ctx), key, fields...).Err()
}

type botActivityAdapter struct {
	recorder ast.ActivityRecorder
	env      *platform.Env
}

func (a botActivityAdapter) RecordBotMessage(ctx context.Context, activity roles.BotMessageActivity) {
	if a.recorder == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	data := map[string]any{"origin": activity.Origin}
	if activity.MessageID != "" {
		data["messageId"] = activity.MessageID
	}
	if activity.HTTPStatus > 0 {
		data["httpStatus"] = activity.HTTPStatus
	}
	if activity.TwitchMessage != "" {
		data["twitchMessage"] = activity.TwitchMessage
	}
	at := time.Now()
	if a.env != nil && a.env.Clock != nil {
		at = a.env.Clock.Now()
	}
	input := ast.ActivityInput{
		Kind:       "bot_message",
		Name:       activity.Origin,
		ChannelID:  activity.ChannelID,
		Outcome:    activity.Outcome,
		Reason:     activity.Reason,
		Text:       activity.Text,
		Ref:        activity.MessageID,
		DurationMs: activity.DurationMs,
		Data:       data,
		At:         at,
		Service:    "cron",
	}
	_ = a.recorder.Record(context.WithoutCancel(ctx), input)
}
