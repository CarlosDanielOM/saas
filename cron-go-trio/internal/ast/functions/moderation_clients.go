package functions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/twitch"
	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const (
	moderationMaxTimeoutSeconds = 604800
	moderationMaxTempRoleDays   = 365
	moderationModCacheTTL       = 7200 * time.Second
	moderationRemodQueueKey     = "twitch:moderation:banmod:restore:queue"
	moderationRemodDataPrefix   = "twitch:moderation:banmod:restore:data:"
	moderationRemodDataTTL      = (moderationMaxTimeoutSeconds + 86400) * time.Second
	moderationRemodBatchSize    = 25
	moderationRemodMaxAttempts  = 5
	moderationRemodRetryDelayMs = 30000
	moderationRemodTickInterval = 2 * time.Second
)

type moderationUser struct {
	ID          string `json:"id"`
	Login       string `json:"login"`
	DisplayName string `json:"display_name"`
}

type moderationUserResult struct {
	Error   bool
	Message string
	Status  int
	Data    *moderationUser
}

type moderationOpResult struct {
	Error   bool
	Message string
	Status  int
	Type    string
}

type moderationModStatus struct {
	Error       bool
	IsModerator bool
	Message     string
}

type moderationEmoteSettingsResult struct {
	Error   bool
	Message string
	Status  int
	Enabled bool
}

type moderationRestoreJob struct {
	JobID     string `json:"jobId"`
	ChannelID string `json:"channelID"`
	UserID    string `json:"userID"`
	UserLogin string `json:"userLogin"`
	Attempts  int    `json:"attempts"`
	ExecuteAt int64  `json:"executeAt"`
}

type moderationTempVIPRecord struct {
	ChannelID       string
	UserID          string
	Username        string
	Channel         string
	DurationDays    int
	Now             time.Time
	ExpireTimestamp time.Time
}

type moderationTempModRecord struct {
	ChannelID       string
	UserID          string
	Username        string
	Channel         string
	DurationDays    int
	Now             time.Time
	ExpireTimestamp time.Time
}

// moderationBackend encapsulates all external Helix, Redis and MongoDB
// operations used by moderation AST functions and the restore worker so
// production uses shared clients while offline tests inject fakes.
type moderationBackend interface {
	Now() time.Time
	After(d time.Duration) <-chan time.Time
	RandIntN(n int) int
	LogInfo(message string, fields core.Fields)
	LogError(message string, fields core.Fields)

	GetChannelName(ctx context.Context, channelID string) string
	GetUserByLogin(ctx context.Context, login string) moderationUserResult
	AddChannelVIP(ctx context.Context, channelID, userID string) moderationOpResult
	RemoveChannelVIP(ctx context.Context, channelID, userID string) twitch.RoleResult
	AddModerator(ctx context.Context, channelID, userID string) moderationOpResult
	RemoveChannelModerator(ctx context.Context, channelID, userID string) twitch.RoleResult
	IsModeratorByID(ctx context.Context, channelID, userID string) moderationModStatus
	Ban(ctx context.Context, channelID, userID, moderatorID string, duration *int, reason string) moderationOpResult
	WarnUser(ctx context.Context, channelID, userID, reason string) moderationOpResult
	ClearChat(ctx context.Context, channelID, moderatorID string) moderationOpResult
	GetOnlyEmotes(ctx context.Context, channelID, moderatorID string) moderationEmoteSettingsResult
	SetOnlyEmotes(ctx context.Context, channelID string, emotes bool, moderatorID string) moderationOpResult

	UpsertTempVIP(ctx context.Context, rec moderationTempVIPRecord) error
	UpsertTempMod(ctx context.Context, rec moderationTempModRecord) error
	GrantPermit(ctx context.Context, channelID string, seconds int, login string) error

	ScheduleRestoreModerator(ctx context.Context, job moderationRestoreJob) error
	DueRestoreJobs(ctx context.Context, nowMs int64, limit int) ([]string, error)
	ClaimRestoreJob(ctx context.Context, jobID string, nowMs int64) (bool, error)
	GetRestoreJob(ctx context.Context, jobID string) (string, bool, error)
	DeleteRestoreJob(ctx context.Context, jobID string) error
	RequeueRestoreJob(ctx context.Context, job moderationRestoreJob) error

	ScheduleTimer(ctx context.Context, delay time.Duration, fn func(context.Context))
}

type moderationLiveBackend struct {
	livePlatform
}

func newModerationLiveBackend(d Deps) *moderationLiveBackend {
	return &moderationLiveBackend{livePlatform{deps: d}}
}

func (b *moderationLiveBackend) After(d time.Duration) <-chan time.Time {
	if b.deps.Env != nil && b.deps.Env.Clock != nil {
		return b.deps.Env.Clock.After(d)
	}
	return time.After(d)
}

func (b *moderationLiveBackend) LogInfo(message string, fields core.Fields) {
	if b.deps.Env != nil && b.deps.Env.Log != nil {
		b.deps.Env.Log.Info(message, fields)
	}
}

func (b *moderationLiveBackend) redisClient(ctx context.Context, caller string) (*redis.Client, error) {
	if b.deps.Env == nil || b.deps.Env.Redis == nil {
		return nil, errors.New("redis provider unavailable")
	}
	return b.deps.Env.Redis.Client(ctx, caller)
}

func (b *moderationLiveBackend) GetChannelName(ctx context.Context, channelID string) string {
	client := b.twitchClient()
	if client == nil {
		return ""
	}
	account, err := client.Account(ctx, channelID)
	if err != nil || account == nil {
		return ""
	}
	return account.Name
}

func (b *moderationLiveBackend) GetUserByLogin(ctx context.Context, login string) moderationUserResult {
	client := b.twitchClient()
	if client == nil {
		return moderationUserResult{Error: true, Message: "Internal server error"}
	}
	cred, err := client.AppCredential(ctx)
	if err != nil {
		b.LogError("Error in getTwitchUserByLogin", core.Fields{"login": login, "error": err.Error()})
		return moderationUserResult{Error: true, Message: "Internal server error"}
	}
	resp, err := client.Helix(ctx, cred, twitch.Request{
		Method:    http.MethodGet,
		Path:      "users",
		Query:     url.Values{"login": {login}},
		Operation: "getTwitchUserByLogin",
	})
	if err != nil {
		b.LogError("Error in getTwitchUserByLogin", core.Fields{"login": login, "error": err.Error()})
		return moderationUserResult{Error: true, Message: "Internal server error"}
	}
	var payload struct {
		Data    []moderationUser `json:"data"`
		Error   string           `json:"error"`
		Message string           `json:"message"`
		Status  int              `json:"status"`
	}
	if err := resp.Decode(&payload); err != nil {
		b.LogError("Error in getTwitchUserByLogin", core.Fields{"login": login, "error": err.Error()})
		return moderationUserResult{Error: true, Message: "Internal server error"}
	}
	if !resp.OK() || payload.Error != "" {
		msg := payload.Message
		if msg == "" {
			msg = http.StatusText(resp.Status)
		}
		status := payload.Status
		if status == 0 {
			status = resp.Status
		}
		return moderationUserResult{Error: true, Message: msg, Status: status}
	}
	if len(payload.Data) == 0 {
		return moderationUserResult{Error: true, Message: "User not found"}
	}
	u := payload.Data[0]
	return moderationUserResult{Error: false, Message: "Success", Data: &u}
}

func (b *moderationLiveBackend) getUserByID(ctx context.Context, userID string) moderationUserResult {
	client := b.twitchClient()
	if client == nil {
		return moderationUserResult{Error: true, Message: "Internal server error"}
	}
	cred, err := client.AppCredential(ctx)
	if err != nil {
		b.LogError("Error in getTwitchUserById", core.Fields{"userID": userID, "error": err.Error()})
		return moderationUserResult{Error: true, Message: "Internal server error"}
	}
	resp, err := client.Helix(ctx, cred, twitch.Request{
		Method:    http.MethodGet,
		Path:      "users",
		Query:     url.Values{"id": {userID}},
		Operation: "getTwitchUserById",
	})
	if err != nil {
		b.LogError("Error in getTwitchUserById", core.Fields{"userID": userID, "error": err.Error()})
		return moderationUserResult{Error: true, Message: "Internal server error"}
	}
	var payload struct {
		Data    []moderationUser `json:"data"`
		Error   string           `json:"error"`
		Message string           `json:"message"`
		Status  int              `json:"status"`
	}
	if err := resp.Decode(&payload); err != nil {
		b.LogError("Error in getTwitchUserById", core.Fields{"userID": userID, "error": err.Error()})
		return moderationUserResult{Error: true, Message: "Internal server error"}
	}
	if !resp.OK() || payload.Error != "" {
		msg := payload.Message
		if msg == "" {
			msg = http.StatusText(resp.Status)
		}
		status := payload.Status
		if status == 0 {
			status = resp.Status
		}
		return moderationUserResult{Error: true, Message: msg, Status: status}
	}
	if len(payload.Data) == 0 {
		return moderationUserResult{Error: true, Message: "User not found"}
	}
	u := payload.Data[0]
	return moderationUserResult{Error: false, Message: "Success", Data: &u}
}

func (b *moderationLiveBackend) AddChannelVIP(ctx context.Context, channelID, userID string) moderationOpResult {
	client := b.twitchClient()
	if client == nil {
		return moderationOpResult{Error: true, Message: "Internal server error", Type: "error"}
	}
	cred, err := client.StreamerCredential(ctx, channelID, "")
	if err != nil {
		return moderationOpResult{Error: true, Message: moderationAuthMessage(err), Status: http.StatusForbidden, Type: "permission_error"}
	}
	resp, err := client.Helix(ctx, cred, twitch.Request{
		Method:    http.MethodPost,
		Path:      "channels/vips",
		Query:     url.Values{"user_id": {userID}, "broadcaster_id": {channelID}},
		Operation: "addChannelVIP",
	})
	if err != nil {
		b.LogError("Error in addChannelVIP", core.Fields{"channelID": channelID, "userID": userID, "error": err.Error()})
		return moderationOpResult{Error: true, Message: "Internal server error", Type: "error"}
	}
	if resp.Status != http.StatusNoContent {
		problem, err := resp.Problem()
		if err != nil {
			b.LogError("Error parsing addChannelVIP response", core.Fields{"channelID": channelID, "userID": userID, "error": err.Error()})
			return moderationOpResult{Error: true, Message: "Internal server error", Type: "error"}
		}
		status := problem.Status
		if status == 0 {
			status = resp.Status
		}
		return moderationOpResult{Error: true, Message: problem.Message, Status: status, Type: problem.Error}
	}
	return moderationOpResult{Error: false, Message: "Success", Status: http.StatusOK}
}

func (b *moderationLiveBackend) RemoveChannelVIP(ctx context.Context, channelID, userID string) twitch.RoleResult {
	client := b.twitchClient()
	if client == nil {
		return twitch.RoleResult{Error: true, Message: "Internal server error", Type: "error"}
	}
	return client.RemoveChannelVIP(ctx, channelID, userID)
}

func (b *moderationLiveBackend) AddModerator(ctx context.Context, channelID, userID string) moderationOpResult {
	client := b.twitchClient()
	if client == nil {
		return moderationOpResult{Error: true, Status: http.StatusInternalServerError, Message: "Internal server error", Type: "error"}
	}
	cred, err := client.StreamerCredential(ctx, channelID, "")
	if err != nil {
		return moderationOpResult{Error: true, Status: http.StatusForbidden, Message: moderationAuthMessage(err), Type: "error"}
	}
	resp, err := client.Helix(ctx, cred, twitch.Request{
		Method:    http.MethodPost,
		Path:      "moderation/moderators",
		Query:     url.Values{"broadcaster_id": {channelID}, "user_id": {userID}},
		Operation: "addModerator",
	})
	if err != nil {
		b.LogError("Error in addModerator", core.Fields{"channelID": channelID, "userID": userID, "error": err.Error()})
		return moderationOpResult{Error: true, Status: http.StatusInternalServerError, Message: "Internal server error", Type: "error"}
	}
	if resp.Status != http.StatusNoContent {
		problem, err := resp.Problem()
		if err != nil {
			b.LogError("Error parsing addModerator response", core.Fields{"channelID": channelID, "userID": userID, "error": err.Error()})
			return moderationOpResult{Error: true, Status: http.StatusInternalServerError, Message: "Internal server error", Type: "error"}
		}
		msg := problem.Message
		if msg == "" {
			msg = "Failed to add moderator"
		}
		return moderationOpResult{Error: true, Status: resp.Status, Message: msg, Type: "error"}
	}

	userInfo := b.getUserByID(ctx, userID)
	if !userInfo.Error && userInfo.Data != nil {
		if err := b.cacheAddedModerator(ctx, channelID, *userInfo.Data); err != nil {
			b.LogError("Error updating moderator cache after addModerator", core.Fields{"channelID": channelID, "userID": userID, "error": err.Error()})
			return moderationOpResult{Error: true, Status: http.StatusInternalServerError, Message: "Internal server error", Type: "error"}
		}
	}
	return moderationOpResult{Error: false, Status: http.StatusOK, Message: "Success"}
}

func (b *moderationLiveBackend) cacheAddedModerator(ctx context.Context, channelID string, user moderationUser) error {
	rdb, err := b.redisClient(ctx, "addModerator")
	if err != nil {
		return err
	}
	jsonKey := "twitch:" + channelID + ":moderators"
	idsKey := jsonKey + ":ids"
	loginsKey := jsonKey + ":logins"
	mappingKey := jsonKey + ":mapping"

	cached, err := rdb.Get(ctx, jsonKey).Result()
	if errors.Is(err, redis.Nil) || cached == "" {
		return nil
	}
	if err != nil {
		return err
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(cached), &payload); err != nil {
		return err
	}
	dataList := doc.Array(payload["data"])
	dataList = append(dataList, map[string]any{
		"user_id":    user.ID,
		"user_login": user.Login,
		"user_name":  user.DisplayName,
	})
	payload["data"] = dataList
	payload["ids"] = append(doc.Array(payload["ids"]), user.ID)
	payload["logins"] = append(doc.Array(payload["logins"]), user.Login)
	payload["displayNames"] = append(doc.Array(payload["displayNames"]), user.DisplayName)

	encoded, err := doc.MarshalString(payload)
	if err != nil {
		return err
	}
	if err := rdb.Set(ctx, jsonKey, encoded, moderationModCacheTTL).Err(); err != nil {
		return err
	}
	if err := rdb.SAdd(ctx, idsKey, user.ID).Err(); err != nil {
		return err
	}
	if err := rdb.Expire(ctx, idsKey, moderationModCacheTTL).Err(); err != nil {
		return err
	}
	if err := rdb.SAdd(ctx, loginsKey, user.Login).Err(); err != nil {
		return err
	}
	if err := rdb.Expire(ctx, loginsKey, moderationModCacheTTL).Err(); err != nil {
		return err
	}
	if err := rdb.HSet(ctx, mappingKey, user.Login, user.ID).Err(); err != nil {
		return err
	}
	return rdb.Expire(ctx, mappingKey, moderationModCacheTTL).Err()
}

func (b *moderationLiveBackend) RemoveChannelModerator(ctx context.Context, channelID, userID string) twitch.RoleResult {
	client := b.twitchClient()
	if client == nil {
		return twitch.RoleResult{Error: true, Message: "Internal server error", Type: "error"}
	}
	return client.RemoveChannelModerator(ctx, channelID, userID)
}

type moderationHelixModerator struct {
	UserID    string `json:"user_id"`
	UserLogin string `json:"user_login"`
	UserName  string `json:"user_name"`
}

func (b *moderationLiveBackend) IsModeratorByID(ctx context.Context, channelID, userID string) moderationModStatus {
	rdb, err := b.redisClient(ctx, "isTwitchModeratorById")
	if err != nil {
		b.LogError("Error in isTwitchModeratorById", core.Fields{"channelID": channelID, "userID": userID, "error": err.Error()})
		return moderationModStatus{Error: true, IsModerator: false, Message: "Internal server error"}
	}
	idsKey := "twitch:" + channelID + ":moderators:ids"
	isMember, err := rdb.SIsMember(ctx, idsKey, userID).Result()
	if err != nil {
		b.LogError("Error in isTwitchModeratorById", core.Fields{"channelID": channelID, "userID": userID, "error": err.Error()})
		return moderationModStatus{Error: true, IsModerator: false, Message: "Internal server error"}
	}
	if isMember {
		return moderationModStatus{Error: false, IsModerator: true, Message: "User is a moderator"}
	}
	exists, err := rdb.Exists(ctx, idsKey).Result()
	if err != nil {
		b.LogError("Error in isTwitchModeratorById", core.Fields{"channelID": channelID, "userID": userID, "error": err.Error()})
		return moderationModStatus{Error: true, IsModerator: false, Message: "Internal server error"}
	}
	if exists == 1 {
		return moderationModStatus{Error: false, IsModerator: false, Message: "User is not a moderator"}
	}

	ids, errMsg, failed := b.getChannelModeratorIDs(ctx, rdb, channelID)
	if failed {
		return moderationModStatus{Error: true, IsModerator: false, Message: errMsg}
	}
	isMod := slices.Contains(ids, userID)
	msg := "User is not a moderator"
	if isMod {
		msg = "User is a moderator"
	}
	return moderationModStatus{Error: false, IsModerator: isMod, Message: msg}
}

func (b *moderationLiveBackend) getChannelModeratorIDs(ctx context.Context, rdb *redis.Client, channelID string) ([]string, string, bool) {
	jsonKey := "twitch:" + channelID + ":moderators"
	idsKey := jsonKey + ":ids"
	loginsKey := jsonKey + ":logins"
	mappingKey := jsonKey + ":mapping"

	if cached, err := rdb.Get(ctx, jsonKey).Result(); err == nil && cached != "" {
		var parsed struct {
			IDs []string `json:"ids"`
		}
		if err := json.Unmarshal([]byte(cached), &parsed); err == nil {
			return parsed.IDs, "", false
		}
	} else if err != nil && !errors.Is(err, redis.Nil) {
		b.LogError("Error reading moderators cache", core.Fields{"channelID": channelID, "error": err.Error()})
		return nil, "Internal server error", true
	}

	client := b.twitchClient()
	if client == nil {
		return nil, "Internal server error", true
	}
	cred, err := client.StreamerCredential(ctx, channelID, "")
	if err != nil {
		return nil, moderationAuthMessage(err), true
	}
	resp, err := client.Helix(ctx, cred, twitch.Request{
		Method:    http.MethodGet,
		Path:      "moderation/moderators",
		Query:     url.Values{"broadcaster_id": {channelID}},
		Operation: "getChannelModerators",
	})
	if err != nil {
		b.LogError("Error in getChannelModerators", core.Fields{"channelID": channelID, "error": err.Error()})
		return nil, "Internal server error", true
	}
	var payload struct {
		Data    []moderationHelixModerator `json:"data"`
		Error   string                     `json:"error"`
		Message string                     `json:"message"`
		Status  int                        `json:"status"`
	}
	if err := resp.Decode(&payload); err != nil {
		b.LogError("Error parsing getChannelModerators response", core.Fields{"channelID": channelID, "error": err.Error()})
		return nil, "Internal server error", true
	}
	if !resp.OK() || payload.Error != "" {
		msg := payload.Message
		if msg == "" {
			msg = http.StatusText(resp.Status)
		}
		return nil, msg, true
	}

	ids := make([]string, 0, len(payload.Data))
	logins := make([]string, 0, len(payload.Data))
	displayNames := make([]string, 0, len(payload.Data))
	mapping := make(map[string]any, len(payload.Data))
	for _, m := range payload.Data {
		ids = append(ids, m.UserID)
		logins = append(logins, m.UserLogin)
		displayNames = append(displayNames, m.UserName)
		mapping[m.UserLogin] = m.UserID
	}

	cachedDoc := map[string]any{
		"error":        false,
		"message":      "Success",
		"data":         payload.Data,
		"ids":          ids,
		"logins":       logins,
		"displayNames": displayNames,
	}
	if payload.Data == nil {
		cachedDoc["data"] = []moderationHelixModerator{}
	}
	encoded, err := doc.MarshalString(cachedDoc)
	if err != nil {
		return nil, "Internal server error", true
	}
	if err := rdb.Set(ctx, jsonKey, encoded, moderationModCacheTTL).Err(); err != nil {
		return nil, "Internal server error", true
	}
	if err := rdb.Del(ctx, idsKey, loginsKey, mappingKey).Err(); err != nil {
		return nil, "Internal server error", true
	}
	if len(ids) > 0 {
		idMembers := make([]any, len(ids))
		for i, id := range ids {
			idMembers[i] = id
		}
		if err := rdb.SAdd(ctx, idsKey, idMembers...).Err(); err != nil {
			return nil, "Internal server error", true
		}
		if err := rdb.Expire(ctx, idsKey, moderationModCacheTTL).Err(); err != nil {
			return nil, "Internal server error", true
		}
	}
	if len(logins) > 0 {
		loginMembers := make([]any, len(logins))
		for i, login := range logins {
			loginMembers[i] = login
		}
		if err := rdb.SAdd(ctx, loginsKey, loginMembers...).Err(); err != nil {
			return nil, "Internal server error", true
		}
		if err := rdb.Expire(ctx, loginsKey, moderationModCacheTTL).Err(); err != nil {
			return nil, "Internal server error", true
		}
	}
	if len(mapping) > 0 {
		if err := rdb.HSet(ctx, mappingKey, mapping).Err(); err != nil {
			return nil, "Internal server error", true
		}
		if err := rdb.Expire(ctx, mappingKey, moderationModCacheTTL).Err(); err != nil {
			return nil, "Internal server error", true
		}
	}
	return ids, "", false
}

func (b *moderationLiveBackend) Ban(ctx context.Context, channelID, userID, moderatorID string, duration *int, reason string) moderationOpResult {
	client := b.twitchClient()
	if client == nil {
		return moderationOpResult{Error: true, Message: "Internal server error", Type: "error"}
	}
	cred, err := client.BotCredential(ctx)
	if err != nil {
		return moderationOpResult{Error: true, Message: moderationAuthMessage(err), Status: http.StatusForbidden, Type: "permission_error"}
	}
	data := map[string]any{"user_id": userID}
	if duration != nil && *duration != 0 {
		data["duration"] = *duration
	}
	if reason != "" {
		data["reason"] = reason
	}
	resp, err := client.Helix(ctx, cred, twitch.Request{
		Method:    http.MethodPost,
		Path:      "moderation/bans",
		Query:     url.Values{"broadcaster_id": {channelID}, "moderator_id": {moderatorID}},
		JSON:      map[string]any{"data": data},
		Operation: "ban",
	})
	if err != nil {
		b.LogError("Error in ban", core.Fields{"channelID": channelID, "userID": userID, "moderatorID": moderatorID, "error": err.Error()})
		return moderationOpResult{Error: true, Message: "Internal server error", Type: "error"}
	}
	var payload struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	_ = resp.Decode(&payload)
	if !resp.OK() || payload.Error != "" {
		msg := payload.Message
		if msg == "" {
			msg = http.StatusText(resp.Status)
		}
		if msg == "" {
			msg = "Twitch ban request failed"
		}
		return moderationOpResult{Error: true, Message: msg, Status: resp.Status, Type: payload.Error}
	}
	return moderationOpResult{Error: false, Message: "Success", Status: resp.Status}
}

func (b *moderationLiveBackend) WarnUser(ctx context.Context, channelID, userID, reason string) moderationOpResult {
	client := b.twitchClient()
	if client == nil {
		return moderationOpResult{Error: true, Message: "Internal server error", Status: http.StatusInternalServerError, Type: "error"}
	}
	cred, err := client.BotCredential(ctx)
	if err != nil {
		return moderationOpResult{Error: true, Message: moderationAuthMessage(err), Status: http.StatusForbidden, Type: "permission_error"}
	}
	resp, err := client.Helix(ctx, cred, twitch.Request{
		Method: http.MethodPost,
		Path:   "moderation/warnings",
		Query:  url.Values{"broadcaster_id": {channelID}, "moderator_id": {twitch.BotAccountID}},
		JSON: map[string]any{
			"data": map[string]any{
				"user_id": userID,
				"reason":  doc.LimitRunes(reason, 500),
			},
		},
		Operation: "warnUser",
	})
	if err != nil {
		b.LogError("Error in warnUser", core.Fields{"channelID": channelID, "userID": userID, "error": err.Error()})
		return moderationOpResult{Error: true, Message: "Internal server error", Status: http.StatusInternalServerError, Type: "error"}
	}
	var payload struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	_ = resp.Decode(&payload)
	if !resp.OK() || payload.Error != "" {
		msg := payload.Message
		if msg == "" {
			msg = http.StatusText(resp.Status)
		}
		if msg == "" {
			msg = "Twitch warn request failed"
		}
		return moderationOpResult{Error: true, Message: msg, Status: resp.Status, Type: payload.Error}
	}
	return moderationOpResult{Error: false, Message: "Warning issued", Status: resp.Status}
}

func (b *moderationLiveBackend) ClearChat(ctx context.Context, channelID, moderatorID string) moderationOpResult {
	client := b.twitchClient()
	if client == nil {
		return moderationOpResult{Error: true, Message: "Internal server error", Status: http.StatusInternalServerError, Type: "error"}
	}
	cred, err := client.ModeratorCredential(ctx, channelID, moderatorID)
	if err != nil {
		return moderationOpResult{Error: true, Message: moderationAuthMessage(err), Status: http.StatusForbidden, Type: "error"}
	}
	resp, err := client.Helix(ctx, cred, twitch.Request{
		Method:    http.MethodDelete,
		Path:      "moderation/chat",
		Query:     url.Values{"broadcaster_id": {channelID}, "moderator_id": {twitch.BotAccountID}},
		Operation: "clearChat",
	})
	if err != nil {
		b.LogError("Error in clearChat", core.Fields{"channelID": channelID, "modID": moderatorID, "error": err.Error()})
		return moderationOpResult{Error: true, Message: "Internal server error", Status: http.StatusInternalServerError, Type: "error"}
	}
	if resp.Status == http.StatusNoContent {
		return moderationOpResult{Error: false, Message: "Chat cleared", Status: http.StatusOK}
	}
	var payload struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	if err := resp.Decode(&payload); err != nil {
		b.LogError("Error parsing clearChat response", core.Fields{"channelID": channelID, "modID": moderatorID, "error": err.Error()})
		return moderationOpResult{Error: true, Message: "Internal server error", Status: http.StatusInternalServerError, Type: "error"}
	}
	if payload.Error != "" {
		return moderationOpResult{Error: true, Message: payload.Message, Status: http.StatusBadRequest}
	}
	return moderationOpResult{Error: false, Message: "Chat cleared", Status: http.StatusOK}
}

func (b *moderationLiveBackend) GetOnlyEmotes(ctx context.Context, channelID, moderatorID string) moderationEmoteSettingsResult {
	client := b.twitchClient()
	if client == nil {
		return moderationEmoteSettingsResult{Error: true, Message: "Internal server error", Status: http.StatusInternalServerError}
	}
	cred, err := client.ModeratorCredential(ctx, channelID, moderatorID)
	if err != nil {
		return moderationEmoteSettingsResult{Error: true, Message: moderationAuthMessage(err), Status: http.StatusForbidden}
	}
	resp, err := client.Helix(ctx, cred, twitch.Request{
		Method:    http.MethodGet,
		Path:      "chat/settings",
		Query:     url.Values{"broadcaster_id": {channelID}, "moderator_id": {twitch.BotAccountID}},
		Operation: "getOnlyEmotes",
	})
	if err != nil {
		b.LogError("Error in getOnlyEmotes", core.Fields{"channelID": channelID, "modID": moderatorID, "error": err.Error()})
		return moderationEmoteSettingsResult{Error: true, Message: "Internal server error", Status: http.StatusInternalServerError}
	}
	var payload struct {
		Data []struct {
			EmoteMode bool `json:"emote_mode"`
		} `json:"data"`
	}
	if err := resp.Decode(&payload); err != nil || len(payload.Data) == 0 {
		b.LogError("Error parsing getOnlyEmotes response", core.Fields{"channelID": channelID, "modID": moderatorID})
		return moderationEmoteSettingsResult{Error: true, Message: "Internal server error", Status: http.StatusInternalServerError}
	}
	return moderationEmoteSettingsResult{Error: false, Message: "Success", Status: http.StatusOK, Enabled: payload.Data[0].EmoteMode}
}

func (b *moderationLiveBackend) SetOnlyEmotes(ctx context.Context, channelID string, emotes bool, moderatorID string) moderationOpResult {
	client := b.twitchClient()
	if client == nil {
		return moderationOpResult{Error: true, Message: "Internal server error", Status: http.StatusInternalServerError, Type: "error"}
	}
	cred, err := client.ModeratorCredential(ctx, channelID, moderatorID)
	if err != nil {
		return moderationOpResult{Error: true, Message: moderationAuthMessage(err), Status: http.StatusForbidden, Type: "error"}
	}
	resp, err := client.Helix(ctx, cred, twitch.Request{
		Method:    http.MethodPatch,
		Path:      "chat/settings",
		Query:     url.Values{"broadcaster_id": {channelID}, "moderator_id": {twitch.BotAccountID}},
		JSON:      map[string]any{"emote_mode": emotes},
		Operation: "setOnlyEmotes",
	})
	if err != nil {
		b.LogError("Error in setOnlyEmotes", core.Fields{"channelID": channelID, "emotes": emotes, "modID": moderatorID, "error": err.Error()})
		return moderationOpResult{Error: true, Message: "Internal server error", Status: http.StatusInternalServerError, Type: "error"}
	}
	var payload struct {
		Error   string `json:"error"`
		Message string `json:"message"`
		Status  int    `json:"status"`
		Data    []any  `json:"data"`
	}
	if err := resp.Decode(&payload); err != nil {
		b.LogError("Error parsing setOnlyEmotes response", core.Fields{"channelID": channelID, "emotes": emotes, "modID": moderatorID, "error": err.Error()})
		return moderationOpResult{Error: true, Message: "Internal server error", Status: http.StatusInternalServerError, Type: "error"}
	}
	if payload.Error != "" {
		return moderationOpResult{Error: true, Type: payload.Error, Message: payload.Message, Status: payload.Status}
	}
	if len(payload.Data) == 0 {
		return moderationOpResult{Error: true, Message: "Internal server error", Status: http.StatusInternalServerError, Type: "error"}
	}
	return moderationOpResult{Error: false, Message: "Success", Status: http.StatusOK}
}

func (b *moderationLiveBackend) UpsertTempVIP(ctx context.Context, rec moderationTempVIPRecord) error {
	if b.deps.Env == nil || b.deps.Env.Mongo == nil {
		return errors.New("mongo provider unavailable")
	}
	db, err := b.deps.Env.Mongo.Database(ctx, "AST functions")
	if err != nil {
		return err
	}
	expireLocal := rec.ExpireTimestamp.In(time.Local)
	nowLocal := rec.Now.In(time.Local)
	filter := bson.M{"channelID": rec.ChannelID, "userID": rec.UserID}
	update := bson.M{
		"$set": bson.M{
			"username": rec.Username,
			"channel":  rec.Channel,
			"duration": int32(rec.DurationDays),
			"vip":      true,
			"expireDate": bson.M{
				"day":   int32(expireLocal.Day()),
				"month": int32(expireLocal.Month() - 1),
				"year":  int32(expireLocal.Year()),
			},
			"expireTimestamp": doc.JSTime(rec.ExpireTimestamp),
			"date": bson.M{
				"day":   int32(nowLocal.Day()),
				"month": int32(nowLocal.Month() - 1),
				"year":  int32(nowLocal.Year()),
			},
		},
		"$setOnInsert": bson.M{
			"createdAt": doc.JSTime(rec.Now),
		},
	}
	_, err = db.Collection("vips").UpdateOne(ctx, filter, update, options.UpdateOne().SetUpsert(true))
	return err
}

func (b *moderationLiveBackend) UpsertTempMod(ctx context.Context, rec moderationTempModRecord) error {
	if b.deps.Env == nil || b.deps.Env.Mongo == nil {
		return errors.New("mongo provider unavailable")
	}
	db, err := b.deps.Env.Mongo.Database(ctx, "AST functions")
	if err != nil {
		return err
	}
	filter := bson.M{"channelID": rec.ChannelID, "userID": rec.UserID}
	update := bson.M{
		"$set": bson.M{
			"username":        rec.Username,
			"channel":         rec.Channel,
			"durationDays":    int32(rec.DurationDays),
			"expireTimestamp": doc.JSTime(rec.ExpireTimestamp),
		},
		"$setOnInsert": bson.M{
			"createdAt": doc.JSTime(rec.Now),
		},
	}
	_, err = db.Collection("temporary_moderators").UpdateOne(ctx, filter, update, options.UpdateOne().SetUpsert(true))
	return err
}

func (b *moderationLiveBackend) GrantPermit(ctx context.Context, channelID string, seconds int, login string) error {
	rdb, err := b.redisClient(ctx, "moderation.grantPermit")
	if err != nil {
		return err
	}
	key := moderationPermitChannelKey(channelID)
	if login != "" {
		key = moderationPermitUserKey(channelID, login)
	}
	expiresAt := b.Now().UnixMilli() + int64(seconds)*1000
	return rdb.Set(ctx, key, strconv.FormatInt(expiresAt, 10), time.Duration(seconds)*time.Second).Err()
}

func (b *moderationLiveBackend) ScheduleRestoreModerator(ctx context.Context, job moderationRestoreJob) error {
	rdb, err := b.redisClient(ctx, "scheduleRestoreModerator")
	if err != nil {
		return err
	}
	encoded, err := doc.MarshalString(job)
	if err != nil {
		return err
	}
	dataKey := moderationRemodDataPrefix + job.JobID
	if err := rdb.Set(ctx, dataKey, encoded, moderationRemodDataTTL).Err(); err != nil {
		return err
	}
	return rdb.ZAdd(ctx, moderationRemodQueueKey, redis.Z{
		Score:  float64(job.ExecuteAt),
		Member: job.JobID,
	}).Err()
}

func (b *moderationLiveBackend) DueRestoreJobs(ctx context.Context, nowMs int64, limit int) ([]string, error) {
	rdb, err := b.redisClient(ctx, "processRestoreModeratorJobs")
	if err != nil {
		return nil, err
	}
	return rdb.ZRangeByScore(ctx, moderationRemodQueueKey, &redis.ZRangeBy{
		Min: "0", Max: strconv.FormatInt(nowMs, 10), Count: int64(limit),
	}).Result()
}

// A competing bot or cron process can remove this job and put it back
// with a future retry score between the range read and this claim.
const claimRestoreScript = `
local score = redis.call('ZSCORE', KEYS[1], ARGV[1])
if not score or tonumber(score) > tonumber(ARGV[2]) or tonumber(score) < 0 then return 0 end
return redis.call('ZREM', KEYS[1], ARGV[1])`

func (b *moderationLiveBackend) ClaimRestoreJob(ctx context.Context, jobID string, nowMs int64) (bool, error) {
	rdb, err := b.redisClient(ctx, "processRestoreModeratorJobs")
	if err != nil {
		return false, err
	}
	removed, err := rdb.Eval(ctx, claimRestoreScript, []string{moderationRemodQueueKey}, jobID, nowMs).Int64()
	return removed == 1, err
}

func (b *moderationLiveBackend) GetRestoreJob(ctx context.Context, jobID string) (string, bool, error) {
	rdb, err := b.redisClient(ctx, "processRestoreModeratorJobs")
	if err != nil {
		return "", false, err
	}
	raw, err := rdb.Get(ctx, moderationRemodDataPrefix+jobID).Result()
	if errors.Is(err, redis.Nil) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return raw, true, nil
}

func (b *moderationLiveBackend) DeleteRestoreJob(ctx context.Context, jobID string) error {
	rdb, err := b.redisClient(ctx, "processRestoreModeratorJobs")
	if err != nil {
		return err
	}
	return rdb.Del(ctx, moderationRemodDataPrefix+jobID).Err()
}

func (b *moderationLiveBackend) RequeueRestoreJob(ctx context.Context, job moderationRestoreJob) error {
	return b.ScheduleRestoreModerator(ctx, job)
}

func (b *moderationLiveBackend) ScheduleTimer(ctx context.Context, delay time.Duration, fn func(context.Context)) {
	if delay < 0 {
		delay = 0
	}
	baseCtx := context.WithoutCancel(ctx)
	go func() {
		<-b.After(delay)
		runCtx, cancel := context.WithTimeout(baseCtx, 15*time.Second)
		defer cancel()
		fn(runCtx)
	}()
}

func moderationAuthMessage(err error) string {
	if err == nil {
		return "Authentication error"
	}
	var auth *twitch.AuthError
	if errors.As(err, &auth) && auth.Message != "" {
		return auth.Message
	}
	return err.Error()
}

func moderationPermitUserKey(channelID, login string) string {
	return "moderation:" + channelID + ":permit:user:" + strings.ToLower(login)
}

func moderationPermitChannelKey(channelID string) string {
	return "moderation:" + channelID + ":permit:channel"
}

func moderationBase36Token(randIntN func(int) int, length int) string {
	const alphabet = "0123456789abcdefghijklmnopqrstuvwxyz"
	var b strings.Builder
	b.Grow(length)
	for range length {
		b.WriteByte(alphabet[randIntN(len(alphabet))])
	}
	return b.String()
}

func moderationCreateRestoreJobID(channelID, userID string, nowMs int64, randIntN func(int) int) string {
	return fmt.Sprintf("%s:%s:%d:%s", channelID, userID, nowMs, moderationBase36Token(randIntN, 6))
}
