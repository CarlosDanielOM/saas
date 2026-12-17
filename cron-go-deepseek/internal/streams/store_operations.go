package streams

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"dimacron/internal/activity"
	"dimacron/internal/doc"
	"dimacron/internal/integrations/twitch"
	"dimacron/internal/platform"
)

const (
	timerFrequencyUnit = "minutes"
	roleCacheTTL       = 24 * 60 * 60
	ttsSessionEnded    = "tts:session-ended:v1"
)

// Exact Lua scripts from utils/tts/tts_session.util.ts.
const resetTtsSessionLua = `
local previous = redis.call('GET', KEYS[1]) or ''
local waiting = redis.call('ZRANGE', KEYS[2], 0, -1)
local processing = redis.call('GET', KEYS[3])
redis.call('SET', KEYS[1], ARGV[1])
for i = 2, #KEYS do redis.call('DEL', KEYS[i]) end
if processing then table.insert(waiting, processing) end
table.insert(waiting, 1, previous)
return waiting
`

const cleanOldTtsLua = `
for _, key in ipairs(KEYS) do
local raw = redis.call('GET', key)
if raw then
    local ok, item = pcall(cjson.decode, raw)
    if not ok or type(item) ~= 'table' or item.queueSession == nil or item.queueSession == cjson.null or item.queueSession == ARGV[1] then
        redis.call('DEL', key)
    end
end
end
return 1
`

func jsCompatibleValue(value any) any {
	switch typed := value.(type) {
	case bson.ObjectID:
		return typed.Hex()
	case *bson.ObjectID:
		if typed == nil {
			return nil
		}
		return typed.Hex()
	case bson.DateTime:
		return isoMillis(typed.Time())
	case time.Time:
		return isoMillis(typed)
	case *time.Time:
		if typed == nil {
			return nil
		}
		return isoMillis(*typed)
	case bson.Decimal128:
		return doc.Float(typed)
	case bson.A:
		out := make([]any, 0, len(typed))
		for _, item := range typed {
			out = append(out, jsCompatibleValue(item))
		}
		return out
	case []any:
		out := make([]any, 0, len(typed))
		for _, item := range typed {
			out = append(out, jsCompatibleValue(item))
		}
		return out
	case bson.M:
		out := make(map[string]any, len(typed))
		for key, item := range typed {
			out[key] = jsCompatibleValue(item)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(typed))
		for key, item := range typed {
			out[key] = jsCompatibleValue(item)
		}
		return out
	default:
		return value
	}
}

func (b *Backend) scanKeys(ctx context.Context, pattern string) ([]string, error) {
	if b.cache == nil {
		return nil, errors.New("stream cache unavailable")
	}
	out := make([]string, 0)
	var cursor uint64
	for {
		keys, next, err := b.cache.Scan(ctx, cursor, pattern, 100).Result()
		if err != nil {
			return nil, err
		}
		out = append(out, keys...)
		cursor = next
		if cursor == 0 {
			break
		}
	}
	return out, nil
}

func (b *Backend) logOpError(ctx context.Context, function string, channelID string, err error) {
	if b == nil || b.env == nil || b.env.Log == nil {
		return
	}
	fields := map[string]any{"function": function, "channelID": channelID, "error": err.Error()}
	_ = b.env.Log.Log(ctx, platform.LogLevelError, "", function, fields,
		platform.LogOptions{Destination: platform.LogDestinationBoth, ChannelID: channelID})
}

func (b *Backend) LoadChannelTimersIntoCache(ctx context.Context, channelID string) error {
	if b.cache == nil {
		return errors.New("stream cache unavailable")
	}
	cursor, err := b.collection(customTimersCollection).Find(ctx, bson.M{"channelID": channelID, "active": true})
	if err != nil {
		b.logOpError(ctx, "loadChannelTimersIntoCache", channelID, err)
		return err
	}
	timers := make([]bson.M, 0)
	for cursor.Next(ctx) {
		var raw bson.M
		if err := cursor.Decode(&raw); err != nil {
			cursor.Close(ctx)
			b.logOpError(ctx, "loadChannelTimersIntoCache", channelID, err)
			return err
		}
		timers = append(timers, raw)
	}
	if err := cursor.Err(); err != nil {
		cursor.Close(ctx)
		b.logOpError(ctx, "loadChannelTimersIntoCache", channelID, err)
		return err
	}
	cursor.Close(ctx)
	if len(timers) == 0 {
		stale, err := b.cache.HGetAll(ctx, fmt.Sprintf("timer:channel:%s:timers", channelID)).Result()
		if err != nil {
			b.logOpError(ctx, "loadChannelTimersIntoCache", channelID, err)
			return err
		}
		for timerID := range stale {
			_ = b.cache.Del(ctx, fmt.Sprintf("timer:channel:%s:heartbeat:%s", channelID, timerID)).Err()
			_ = b.cache.Del(ctx, fmt.Sprintf("timer:channel:%s:heartbeat-unit:%s", channelID, timerID)).Err()
		}
		if err := b.cache.Del(ctx, fmt.Sprintf("timer:channel:%s:timers", channelID)).Err(); err != nil {
			b.logOpError(ctx, "loadChannelTimersIntoCache", channelID, err)
			return err
		}
		if err := b.cache.SAdd(ctx, "timer:active", channelID).Err(); err != nil {
			b.logOpError(ctx, "loadChannelTimersIntoCache", channelID, err)
			return err
		}
		return nil
	}
	timerMap := make(map[string]any, len(timers))
	timerIDs := make([]string, 0, len(timers))
	for _, timer := range timers {
		timerID := jsToString(doc.Get(timer, "_id"))
		encoded, err := json.Marshal(jsCompatibleValue(timer))
		if err != nil {
			b.logOpError(ctx, "loadChannelTimersIntoCache", channelID, err)
			return err
		}
		timerMap[timerID] = string(encoded)
		timerIDs = append(timerIDs, timerID)
	}
	if err := b.cache.HSet(ctx, fmt.Sprintf("timer:channel:%s:timers", channelID), timerMap).Err(); err != nil {
		b.logOpError(ctx, "loadChannelTimersIntoCache", channelID, err)
		return err
	}
	for _, timerID := range timerIDs {
		heartbeatKey := fmt.Sprintf("timer:channel:%s:heartbeat:%s", channelID, timerID)
		unitKey := fmt.Sprintf("timer:channel:%s:heartbeat-unit:%s", channelID, timerID)
		heartbeatExists, err := b.cache.Exists(ctx, heartbeatKey).Result()
		if err != nil {
			b.logOpError(ctx, "loadChannelTimersIntoCache", channelID, err)
			return err
		}
		unitExists, err := b.cache.Exists(ctx, unitKey).Result()
		if err != nil {
			b.logOpError(ctx, "loadChannelTimersIntoCache", channelID, err)
			return err
		}
		if heartbeatExists == 0 || unitExists == 0 {
			if err := b.cache.Set(ctx, heartbeatKey, "0", 0).Err(); err != nil {
				b.logOpError(ctx, "loadChannelTimersIntoCache", channelID, err)
				return err
			}
			if err := b.cache.Set(ctx, unitKey, timerFrequencyUnit, 0).Err(); err != nil {
				b.logOpError(ctx, "loadChannelTimersIntoCache", channelID, err)
				return err
			}
		}
	}
	if err := b.cache.SAdd(ctx, "timer:active", channelID).Err(); err != nil {
		b.logOpError(ctx, "loadChannelTimersIntoCache", channelID, err)
		return err
	}
	return nil
}

func (b *Backend) UnloadChannelTimersFromCache(ctx context.Context, channelID string) error {
	if b.cache == nil {
		return errors.New("stream cache unavailable")
	}
	if err := b.cache.SRem(ctx, "timer:active", channelID).Err(); err != nil {
		b.logOpError(ctx, "unloadChannelTimersFromCache", channelID, err)
		return err
	}
	timersData, err := b.cache.HGetAll(ctx, fmt.Sprintf("timer:channel:%s:timers", channelID)).Result()
	if err != nil {
		b.logOpError(ctx, "unloadChannelTimersFromCache", channelID, err)
		return err
	}
	for timerID := range timersData {
		_ = b.cache.Del(ctx, fmt.Sprintf("timer:channel:%s:heartbeat:%s", channelID, timerID)).Err()
		_ = b.cache.Del(ctx, fmt.Sprintf("timer:channel:%s:heartbeat-unit:%s", channelID, timerID)).Err()
	}
	if err := b.cache.Del(ctx, fmt.Sprintf("timer:channel:%s:timers", channelID)).Err(); err != nil {
		b.logOpError(ctx, "unloadChannelTimersFromCache", channelID, err)
		return err
	}
	return nil
}

func (b *Backend) helixClient() platform.Twitch {
	if b != nil && b.env != nil && b.env.Twitch != nil {
		return b.env.Twitch
	}
	return twitch.New(b.env)
}

func (b *Backend) GetChannelEditors(ctx context.Context, channelID string, cache bool) (OperationResult, error) {
	if b.cache == nil {
		return OperationResult{Error: true, Message: "Internal server error", Type: "transient"}, nil
	}
	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	query := url.Values{}
	query.Set("broadcaster_id", channelID)
	client := b.helixClient()
	auth := platform.TwitchAuth{Kind: platform.TwitchAuthStreamer, ChannelID: channelID}
	options := twitch.HelixOptions{
		Operation:     "get_channel_editors",
		RequestURL:    "https://api.twitch.tv/helix/channels/editors?" + query.Encode(),
		RequestMethod: http.MethodGet,
	}
	_, usesOptions := client.(helixWithOptionsCaller)
	response, err := executeHelixWithOptions(reqCtx, client, auth, http.MethodGet, "channels/editors", query, nil, options)
	if err != nil {
		var authErr *twitch.AuthError
		if !usesOptions || errors.As(err, &authErr) {
			message := err.Error()
			if message == "" {
				message = "Twitch editor lookup unavailable"
			}
			return OperationResult{Error: true, Message: message, Type: "transient"}, nil
		}
		// executeHelixStreamerRequestWith401Retry propagates transport errors to
		// getChannelEditors' catch block, which reports Internal server error.
		b.logOpError(ctx, "getChannelEditors", channelID, err)
		return OperationResult{Error: true, Message: "Internal server error", Type: "transient"}, nil
	}
	var data map[string]any
	if err := json.Unmarshal(response.Body, &data); err != nil {
		b.logOpError(ctx, "getChannelEditors", channelID, err)
		return OperationResult{Error: true, Message: "Internal server error", Type: "transient"}, nil
	}
	if response.Status < 200 || response.Status >= 300 || jsTruthy(data["error"]) {
		message := doc.String(data, "message")
		if message == "" {
			message = fmt.Sprintf("Twitch editor lookup failed (%d)", response.Status)
		}
		resultType := "transient"
		if response.Status == http.StatusUnauthorized || response.Status == http.StatusForbidden {
			resultType = "auth_required"
		}
		return OperationResult{Error: true, Message: message, Type: resultType}, nil
	}
	rawEditors := doc.Array(data, "data")
	if rawEditors == nil {
		b.logOpError(ctx, "getChannelEditors", channelID, errors.New("invalid editors response"))
		return OperationResult{Error: true, Message: "Internal server error", Type: "transient"}, nil
	}
	type editorRow struct {
		UserID    string
		UserLogin string
		UserName  string
	}
	editors := make([]editorRow, 0, len(rawEditors))
	for _, item := range rawEditors {
		entry := doc.Map(item)
		if entry == nil {
			b.logOpError(ctx, "getChannelEditors", channelID, errors.New("invalid editor entry"))
			return OperationResult{Error: true, Message: "Internal server error", Type: "transient"}, nil
		}
		userNameRaw, ok := entry["user_name"]
		userName, isString := userNameRaw.(string)
		if !ok || !isString {
			b.logOpError(ctx, "getChannelEditors", channelID, errors.New("invalid editor user_name"))
			return OperationResult{Error: true, Message: "Internal server error", Type: "transient"}, nil
		}
		editors = append(editors, editorRow{
			UserID:    doc.String(entry, "user_id"),
			UserLogin: strings.ToLower(userName),
			UserName:  userName,
		})
	}
	if cache {
		editorKey := fmt.Sprintf("twitch:%s:editors", channelID)
		idsKey := fmt.Sprintf("twitch:%s:editors:ids", channelID)
		legacyKey := fmt.Sprintf("%s:channel:editors", channelID)
		if err := b.cache.Del(ctx, editorKey, idsKey, legacyKey).Err(); err != nil {
			b.logOpError(ctx, "getChannelEditors", channelID, err)
			return OperationResult{Error: true, Message: "Internal server error", Type: "transient"}, nil
		}
		for _, editor := range editors {
			if editor.UserLogin != "" {
				if err := b.cache.SAdd(ctx, editorKey, editor.UserLogin).Err(); err != nil {
					b.logOpError(ctx, "getChannelEditors", channelID, err)
					return OperationResult{Error: true, Message: "Internal server error", Type: "transient"}, nil
				}
			}
			if editor.UserID != "" {
				if err := b.cache.SAdd(ctx, idsKey, editor.UserID).Err(); err != nil {
					b.logOpError(ctx, "getChannelEditors", channelID, err)
					return OperationResult{Error: true, Message: "Internal server error", Type: "transient"}, nil
				}
			}
		}
		if err := b.cache.Expire(ctx, editorKey, roleCacheTTL*time.Second).Err(); err != nil && !errors.Is(err, redis.Nil) {
			b.logOpError(ctx, "getChannelEditors", channelID, err)
			return OperationResult{Error: true, Message: "Internal server error", Type: "transient"}, nil
		}
		if err := b.cache.Expire(ctx, idsKey, roleCacheTTL*time.Second).Err(); err != nil && !errors.Is(err, redis.Nil) {
			b.logOpError(ctx, "getChannelEditors", channelID, err)
			return OperationResult{Error: true, Message: "Internal server error", Type: "transient"}, nil
		}
	}
	return OperationResult{Error: false}, nil
}

func adminPermissionsJSON(raw any) string {
	array := doc.Array(raw)
	if array == nil {
		array = bson.A{}
	}
	encoded, err := json.Marshal(jsCompatibleValue(array))
	if err != nil {
		return "[]"
	}
	return string(encoded)
}

func grantsChatAdminRole(raw any) bool {
	for _, item := range doc.Array(raw) {
		if text, ok := item.(string); ok && (text == "*" || text == "chat:admin") {
			return true
		}
	}
	return false
}

func (b *Backend) LoadChannelAdminsIntoCache(ctx context.Context, channelID string) error {
	if b.cache == nil {
		return errors.New("stream cache unavailable")
	}
	cursor, err := b.collection(adminCollection).Find(ctx, bson.M{"channelID": channelID, "actived": true})
	if err != nil {
		b.logOpError(ctx, "loadChannelAdminsIntoCache", channelID, err)
		return err
	}
	admins := make([]bson.M, 0)
	for cursor.Next(ctx) {
		var raw bson.M
		if err := cursor.Decode(&raw); err != nil {
			cursor.Close(ctx)
			b.logOpError(ctx, "loadChannelAdminsIntoCache", channelID, err)
			return err
		}
		admins = append(admins, raw)
	}
	if err := cursor.Err(); err != nil {
		cursor.Close(ctx)
		b.logOpError(ctx, "loadChannelAdminsIntoCache", channelID, err)
		return err
	}
	cursor.Close(ctx)
	canonicalKeys, err := b.scanKeys(ctx, fmt.Sprintf("twitch:%s:admins*", channelID))
	if err != nil {
		b.logOpError(ctx, "loadChannelAdminsIntoCache", channelID, err)
		return err
	}
	legacyKeys, err := b.scanKeys(ctx, fmt.Sprintf("%s:admins*", channelID))
	if err != nil {
		b.logOpError(ctx, "loadChannelAdminsIntoCache", channelID, err)
		return err
	}
	keysToDelete := append(canonicalKeys, legacyKeys...)
	if len(keysToDelete) > 0 {
		if err := b.cache.Del(ctx, keysToDelete...).Err(); err != nil {
			b.logOpError(ctx, "loadChannelAdminsIntoCache", channelID, err)
			return err
		}
	}
	adminsKey := fmt.Sprintf("twitch:%s:admins", channelID)
	adminsIDsKey := fmt.Sprintf("twitch:%s:admins:ids", channelID)
	for _, admin := range admins {
		adminID := doc.String(admin, "adminID")
		adminName := strings.ToLower(doc.String(admin, "adminName"))
		if adminID == "" || adminName == "" {
			continue
		}
		actived := doc.Bool(admin, "actived")
		permissions := doc.Get(admin, "permissions")
		if actived && grantsChatAdminRole(permissions) {
			if err := b.cache.SAdd(ctx, adminsKey, adminName).Err(); err != nil {
				b.logOpError(ctx, "loadChannelAdminsIntoCache", channelID, err)
				return err
			}
			if err := b.cache.SAdd(ctx, adminsIDsKey, adminID).Err(); err != nil {
				b.logOpError(ctx, "loadChannelAdminsIntoCache", channelID, err)
				return err
			}
		}
		detailKey := fmt.Sprintf("twitch:%s:admins:%s", channelID, adminID)
		values := map[string]any{
			"adminID":     adminID,
			"adminName":   adminName,
			"channelID":   channelID,
			"channelName": doc.String(admin, "channelName"),
			"permissions": adminPermissionsJSON(permissions),
			"actived":     strconv.FormatBool(actived),
		}
		if err := b.cache.HSet(ctx, detailKey, values).Err(); err != nil {
			b.logOpError(ctx, "loadChannelAdminsIntoCache", channelID, err)
			return err
		}
	}
	if b.env != nil && b.env.Log != nil {
		_ = b.env.Log.Log(ctx, platform.LogLevelInfo, "", fmt.Sprintf("Loaded %d admins into cache for channel %s", len(admins), channelID), nil,
			platform.LogOptions{Destination: platform.LogDestinationConsole})
	}
	return nil
}

func (b *Backend) UnVIPExpiredUser(ctx context.Context, broadcasterUserID, broadcasterUserLogin string) (*OperationResult, error) {
	cursor, err := b.collection(vipCollection).Find(ctx, bson.M{"channelID": broadcasterUserID, "vip": true})
	if err != nil {
		b.logOpError(ctx, "unVIPExpiredUser", broadcasterUserID, err)
		return &OperationResult{Error: true, Message: "Internal server error", Type: "error"}, nil
	}
	vips := make([]bson.M, 0)
	for cursor.Next(ctx) {
		var raw bson.M
		if err := cursor.Decode(&raw); err != nil {
			cursor.Close(ctx)
			b.logOpError(ctx, "unVIPExpiredUser", broadcasterUserID, err)
			return &OperationResult{Error: true, Message: "Internal server error", Type: "error"}, nil
		}
		vips = append(vips, raw)
	}
	if err := cursor.Err(); err != nil {
		cursor.Close(ctx)
		b.logOpError(ctx, "unVIPExpiredUser", broadcasterUserID, err)
		return &OperationResult{Error: true, Message: "Internal server error", Type: "error"}, nil
	}
	cursor.Close(ctx)
	if len(vips) == 0 {
		return &OperationResult{Error: true, Message: "No VIPs found", Type: "no_vips_found"}, nil
	}
	currentDate := b.now().UnixMilli()
	for _, vip := range vips {
		expireMap := doc.Map(vip, "expireDate")
		if expireMap == nil {
			continue
		}
		yearFloat, yearOK := toNumberJS(expireMap["year"])
		monthFloat, monthOK := toNumberJS(expireMap["month"])
		dayFloat, dayOK := toNumberJS(expireMap["day"])
		if !yearOK || !monthOK || !dayOK ||
			math.IsNaN(yearFloat) || math.IsNaN(monthFloat) || math.IsNaN(dayFloat) {
			continue
		}
		expireMillis := time.Date(int(yearFloat), time.Month(int(monthFloat))+1, int(dayFloat), 0, 0, 0, 0, time.Local).UnixMilli()
		if currentDate > expireMillis {
			userID := doc.String(vip, "userID")
			query := url.Values{}
			query.Set("user_id", userID)
			query.Set("broadcaster_id", broadcasterUserID)
			response, err := b.helixClient().Helix(ctx, platform.TwitchAuth{Kind: platform.TwitchAuthStreamer, ChannelID: broadcasterUserID},
				http.MethodDelete, "channels/vips", query, nil)
			if err != nil || response.Status != http.StatusNoContent {
				b.logOpError(ctx, "unVIPExpiredUser", broadcasterUserID, errors.New("Error removing VIP"))
				return &OperationResult{Error: true, Message: "Error removing VIP", Type: "error_removing_vip"}, nil
			}
			if _, err := b.collection(vipCollection).DeleteOne(ctx, bson.M{"userID": userID, "channelID": broadcasterUserID}); err != nil {
				b.logOpError(ctx, "unVIPExpiredUser", broadcasterUserID, err)
				return &OperationResult{Error: true, Message: "Internal server error", Type: "error"}, nil
			}
		}
	}
	return nil, nil
}

func (b *Backend) ResetRedemptionCost(ctx context.Context, channelID string) (OperationResult, error) {
	failInternal := func(err error) (OperationResult, error) {
		b.logOpError(ctx, "resetRedemptionCost", channelID, err)
		return OperationResult{Error: true, Message: "Internal server error", Type: "error"}, nil
	}
	client := b.twitchClient()
	account, err := client.GetTwitchAccountByID(ctx, channelID)
	if err != nil {
		return failInternal(err)
	}
	if account == nil || account.PlanTier == "free" {
		return OperationResult{Error: true, Message: "Channel not premium", Type: "channel_not_premium"}, nil
	}
	cursor, err := b.collection(redemptionRewardsCollection).Find(ctx, bson.M{"channelID": channelID, "returnToOriginalCost": true})
	if err != nil {
		return failInternal(err)
	}
	rewards := make([]bson.M, 0)
	for cursor.Next(ctx) {
		var raw bson.M
		if err := cursor.Decode(&raw); err != nil {
			cursor.Close(ctx)
			return failInternal(err)
		}
		rewards = append(rewards, raw)
	}
	if err := cursor.Err(); err != nil {
		cursor.Close(ctx)
		return failInternal(err)
	}
	cursor.Close(ctx)
	if len(rewards) == 0 {
		return OperationResult{Error: true, Message: "No rewards found", Type: "no_rewards_found"}, nil
	}
	streamerToken, err := client.GetAccountTokenByID(ctx, channelID, "twitch", "")
	if err != nil || streamerToken == "" {
		if err == nil {
			err = errors.New("Failed to get streamer token")
		}
		b.logOpError(ctx, "resetRedemptionCost", channelID, err)
		return OperationResult{Error: true, Message: "Failed to authenticate", Type: "authentication_error"}, nil
	}
	if b.env == nil || b.env.HTTP == nil {
		return failInternal(errors.New("http client unavailable"))
	}
	for _, reward := range rewards {
		rewardID := doc.String(reward, "rewardID")
		payload := map[string]any{
			"title":  doc.String(reward, "title"),
			"prompt": doc.String(reward, "prompt"),
			"cost":   doc.Get(reward, "originalCost"),
		}
		body, err := json.Marshal(jsCompatibleValue(payload))
		if err != nil {
			return failInternal(err)
		}
		reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		req, err := http.NewRequestWithContext(reqCtx, http.MethodPatch,
			"https://api.domdimabot.com/rewards/"+channelID+"/"+rewardID, strings.NewReader(string(body)))
		if err != nil {
			cancel()
			return failInternal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+streamerToken)
		response, err := b.env.HTTP.Do(req)
		if err != nil {
			cancel()
			return failInternal(err)
		}
		var responseData map[string]any
		decodeErr := json.NewDecoder(response.Body).Decode(&responseData)
		response.Body.Close()
		cancel()
		if decodeErr != nil {
			return failInternal(decodeErr)
		}
		if jsTruthy(responseData["error"]) {
			return OperationResult{Error: true, Message: "Error updating reward", Type: "error_updating_reward"}, nil
		}
	}
	return OperationResult{Error: false, Message: "Costs reset"}, nil
}

func (b *Backend) ResetSumimetro(ctx context.Context, channelID string) error {
	if b.cache == nil {
		return errors.New("stream cache unavailable")
	}
	keys, err := b.scanKeys(ctx, fmt.Sprintf("%s:sumimetro:*", channelID))
	if err != nil {
		b.logOpError(ctx, "resetSumimetro", channelID, err)
		return err
	}
	if len(keys) == 0 {
		return nil
	}
	if err := b.cache.Del(ctx, keys...).Err(); err != nil {
		b.logOpError(ctx, "resetSumimetro", channelID, err)
		return err
	}
	return nil
}

func (b *Backend) ClearChannelCache(ctx context.Context, channelID string) error {
	if b.cache == nil {
		return errors.New("stream cache unavailable")
	}
	if err := b.cache.Del(ctx, fmt.Sprintf("%s:follows:count", channelID)).Err(); err != nil {
		b.logOpError(ctx, "clearChannelCache", channelID, err)
		return err
	}
	if err := b.cache.Del(ctx, fmt.Sprintf("%s:commands", channelID)).Err(); err != nil {
		b.logOpError(ctx, "clearChannelCache", channelID, err)
		return err
	}
	return nil
}

func (b *Backend) speechDirectory(channelID string) string {
	candidates := []string{
		filepath.Join("dist", "server", "routes", "public", "speech", channelID),
		filepath.Join("src", "server", "routes", "public", "speech", channelID),
		filepath.Join("/app", "dist", "server", "routes", "public", "speech", channelID),
		filepath.Join("/app", "src", "server", "routes", "public", "speech", channelID),
	}
	for _, candidate := range candidates {
		if info, err := os.Stat(candidate); err == nil && info.IsDir() {
			return candidate
		}
	}
	return candidates[0]
}

func (b *Backend) ClearSpeechFiles(ctx context.Context, channelID string) error {
	if b.cache == nil {
		return errors.New("stream cache unavailable")
	}
	fail := func(err error) error {
		b.logOpError(ctx, "clearSpeechFiles", channelID, err)
		return err
	}
	channelDir := b.speechDirectory(channelID)
	oldFiles := make([]string, 0)
	if entries, err := os.ReadDir(channelDir); err == nil {
		for _, entry := range entries {
			if !entry.IsDir() {
				oldFiles = append(oldFiles, entry.Name())
			}
		}
	}
	orphanKeys, err := b.scanKeys(ctx, fmt.Sprintf("twitch:%s:tts:queue:data:*", channelID))
	if err != nil {
		return fail(err)
	}
	session := activity.NewUUID()
	keys := []string{
		fmt.Sprintf("twitch:%s:tts:session", channelID),
		fmt.Sprintf("twitch:%s:tts:queue", channelID),
		fmt.Sprintf("twitch:%s:tts:processing", channelID),
		fmt.Sprintf("twitch:%s:tts:connected", channelID),
		fmt.Sprintf("twitch:%s:tts:last_cleanup", channelID),
	}
	keys = append(keys, orphanKeys...)
	result, err := b.cache.Eval(ctx, resetTtsSessionLua, keys, session).Result()
	if err != nil {
		return fail(err)
	}
	previous := ""
	oldIDs := make([]string, 0)
	switch values := result.(type) {
	case []any:
		for index, value := range values {
			text, _ := value.(string)
			if index == 0 {
				previous = text
			} else if text != "" {
				oldIDs = append(oldIDs, text)
			}
		}
	case []string:
		for index, text := range values {
			if index == 0 {
				previous = text
			} else if text != "" {
				oldIDs = append(oldIDs, text)
			}
		}
	}
	seen := make(map[string]bool, len(oldIDs))
	cleanKeys := make([]string, 0, len(oldIDs))
	for _, id := range oldIDs {
		if seen[id] {
			continue
		}
		seen[id] = true
		cleanKeys = append(cleanKeys, fmt.Sprintf("twitch:%s:tts:queue:data:%s", channelID, id))
	}
	for offset := 0; offset < len(cleanKeys); offset += 128 {
		end := offset + 128
		if end > len(cleanKeys) {
			end = len(cleanKeys)
		}
		if err := b.cache.Eval(ctx, cleanOldTtsLua, cleanKeys[offset:end], previous).Err(); err != nil {
			return fail(err)
		}
	}
	for _, name := range oldFiles {
		_ = os.Remove(filepath.Join(channelDir, name))
	}
	_ = os.Remove(channelDir)
	message, err := json.Marshal(struct {
		ChannelID string `json:"channelID"`
		Session   string `json:"session"`
		Timestamp int64  `json:"timestamp"`
	}{ChannelID: channelID, Session: session, Timestamp: b.now().UnixMilli()})
	if err != nil {
		return fail(err)
	}
	if err := b.cache.Publish(ctx, ttsSessionEnded, string(message)).Err(); err != nil {
		return fail(err)
	}
	return nil
}

func (b *Backend) ClearHistory(ctx context.Context, channelID string) error {
	if b.cache == nil {
		return errors.New("stream cache unavailable")
	}
	key := fmt.Sprintf("twitch:%s:chat:history", channelID)
	if err := b.cache.Del(ctx, key).Err(); err != nil {
		b.logOpError(ctx, "clearHistory", channelID, err)
		return err
	}
	return nil
}

func (b *Backend) Now() time.Time { return b.now() }

func (b *Backend) GetAuthSkipReason(ctx context.Context, channelID string) (string, bool, error) {
	var raw bson.M
	err := b.collection(usersCollection).FindOne(ctx, bson.M{
		"accounts": bson.M{"$elemMatch": bson.M{"type": "twitch", "id": channelID}},
	}, options.FindOne().SetProjection(bson.M{
		"accounts.type": 1, "accounts.id": 1, "accounts.actived": 1, "accounts.has_permissions": 1,
	})).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return "", false, fmt.Errorf("Twitch account %s not found", channelID)
	}
	if err != nil {
		return "", false, err
	}
	var account bson.M
	for _, item := range doc.Array(raw, "accounts") {
		candidate := doc.Map(item)
		if candidate == nil {
			continue
		}
		if doc.String(candidate, "type") == "twitch" && doc.String(candidate, "id") == channelID {
			account = candidate
			break
		}
	}
	if account == nil {
		return "", false, fmt.Errorf("Twitch account %s not found", channelID)
	}
	if value, ok := account["actived"].(bool); ok && !value {
		return "account_deactivated", true, nil
	}
	if value, ok := account["has_permissions"].(bool); ok && !value {
		return "permissions_disabled", true, nil
	}
	return "", false, nil
}

func (b *Backend) HasNewerLifecycleEvent(ctx context.Context, event DomainEvent) (bool, error) {
	filter := bson.M{
		"channelID": event.ChannelID,
		"source":    bson.M{"$ne": "twitch-eventsub-test"},
		"type":      bson.M{"$in": []string{"stream.started", "stream.ended"}},
		"$or": bson.A{
			bson.M{"occurredAt": bson.M{"$gt": event.OccurredAt}},
			bson.M{"occurredAt": event.OccurredAt, "_id": bson.M{"$gt": event.ID}},
		},
	}
	return b.exists(ctx, b.collection(domainEventsCollection), filter)
}

func (b *Backend) ReadProgress(ctx context.Context, event DomainEvent) (map[string]StepOutcome, error) {
	var raw bson.M
	err := b.collection(streamOpsReceiptsCollection).FindOne(ctx, bson.M{"_id": event.EventKey}).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return map[string]StepOutcome{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := make(map[string]StepOutcome)
	steps := doc.Map(raw, "steps")
	for step, value := range steps {
		entry := doc.Map(value)
		if entry == nil {
			continue
		}
		out[step] = StepOutcome{
			Status: doc.String(entry, "status"),
			Reason: doc.String(entry, "reason"),
			At:     doc.Time(entry, "at"),
		}
	}
	return out, nil
}

func (b *Backend) WriteProgress(ctx context.Context, event DomainEvent, step string, outcome StepOutcome) error {
	stepDoc := bson.M{"status": outcome.Status, "at": outcome.At}
	if outcome.Reason != "" {
		stepDoc["reason"] = outcome.Reason
	}
	_, err := collectionFor(b.receiptsDurable, b.collection(streamOpsReceiptsCollection)).UpdateOne(ctx,
		bson.M{"_id": event.EventKey},
		bson.M{
			"$setOnInsert": bson.M{"channelID": event.ChannelID, "expiresAt": event.ExpiresAt},
			"$set":         bson.M{"steps." + step: stepDoc},
		}, options.UpdateOne().SetUpsert(true))
	return err
}

func (b *Backend) EnqueueReconciliation(ctx context.Context, channelID string, now time.Time) error {
	_, err := collectionFor(b.reconciliationsDurable, b.collection(streamOpsReconciliationsCollection)).UpdateOne(ctx,
		bson.M{"_id": channelID},
		bson.M{
			"$inc": bson.M{"revision": 1},
			"$set": bson.M{"pending": true, "nextAttemptAt": now},
		}, options.UpdateOne().SetUpsert(true))
	return err
}

func decodeReconciliationRow(raw bson.M) *ReconciliationRow {
	if raw == nil {
		return nil
	}
	row := &ReconciliationRow{
		ID:            doc.String(raw, "_id"),
		Revision:      doc.Int(raw, "revision"),
		LeaseToken:    doc.String(raw, "leaseToken"),
		LeaseUntil:    optionalTimeFromRaw(raw, "leaseUntil"),
		Pending:       doc.Bool(raw, "pending"),
		NextAttemptAt: doc.Time(raw, "nextAttemptAt"),
		LastError:     doc.String(raw, "lastError"),
	}
	if row.ID == "" {
		if value := doc.Get(raw, "_id"); value != nil {
			row.ID = jsToString(value)
		}
	}
	return row
}

func (b *Backend) ClaimReconciliation(ctx context.Context, now time.Time, token string) (*ReconciliationRow, error) {
	var raw bson.M
	err := collectionFor(b.reconciliationsDurable, b.collection(streamOpsReconciliationsCollection)).FindOneAndUpdate(ctx,
		bson.M{
			"pending":       true,
			"nextAttemptAt": bson.M{"$lte": now},
			"$or": bson.A{
				bson.M{"leaseUntil": bson.M{"$exists": false}},
				bson.M{"leaseUntil": bson.M{"$lte": now}},
			},
		},
		bson.M{"$set": bson.M{"leaseToken": token, "leaseUntil": now.Add(5 * time.Minute)}},
		options.FindOneAndUpdate().
			SetSort(bson.D{{Key: "nextAttemptAt", Value: 1}}).
			SetReturnDocument(options.After)).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return decodeReconciliationRow(raw), nil
}

func reconciliationMatch(row ReconciliationRow, token string, now time.Time) bson.M {
	return bson.M{
		"_id":        row.ID,
		"revision":   row.Revision,
		"leaseToken": token,
		"leaseUntil": bson.M{"$gt": now},
	}
}

func (b *Backend) FailReconciliation(ctx context.Context, row ReconciliationRow, token string, failure string, nextAttemptAt, now time.Time) error {
	_, err := collectionFor(b.reconciliationsDurable, b.collection(streamOpsReconciliationsCollection)).UpdateOne(ctx,
		reconciliationMatch(row, token, now),
		bson.M{
			"$set":   bson.M{"lastError": failure, "nextAttemptAt": nextAttemptAt},
			"$unset": bson.M{"leaseToken": "", "leaseUntil": ""},
		})
	return err
}

func (b *Backend) CompleteReconciliation(ctx context.Context, row ReconciliationRow, token string, now time.Time) error {
	_, err := collectionFor(b.reconciliationsDurable, b.collection(streamOpsReconciliationsCollection)).UpdateOne(ctx,
		reconciliationMatch(row, token, now),
		bson.M{
			"$set":   bson.M{"pending": false},
			"$unset": bson.M{"leaseToken": "", "leaseUntil": "", "lastError": ""},
		})
	return err
}

func (b *Backend) ClearReconciliationLease(ctx context.Context, id, token string) error {
	_, err := collectionFor(b.reconciliationsDurable, b.collection(streamOpsReconciliationsCollection)).UpdateOne(ctx,
		bson.M{"_id": id, "leaseToken": token},
		bson.M{"$unset": bson.M{"leaseToken": "", "leaseUntil": ""}})
	return err
}
