package functions

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"dimacron/internal/ast"
	"dimacron/internal/platform"
)

const (
	twitchDefaultClipFetchAmount = 50
	twitchClipCacheTTLHours      = 5
	twitchMaxRandomRerolls       = 1
	twitchShownClipsTTLSeconds   = 24 * 60 * 60
)

type twitchClipRequestData struct {
	ClipID        string  `json:"clipID"`
	StreamerLogin string  `json:"streamerLogin"`
	Duration      float64 `json:"duration"`
	ClipURL       string  `json:"clipUrl"`
	Title         string  `json:"title"`
	Game          string  `json:"game"`
	Streamer      string  `json:"streamer"`
	ProfileImage  string  `json:"profileImage"`
	Description   string  `json:"description"`
	StreamerColor string  `json:"streamerColor"`
	Timestamp     int64   `json:"timestamp"`
}

type twitchClipOptions struct {
	Duration *float64
	Title    *string
}

func twitchParseClipOptions(argument string) twitchClipOptions {
	trimmed := strings.TrimSpace(argument)
	if trimmed == "" {
		return twitchClipOptions{}
	}
	tokens := strings.Fields(trimmed)
	firstToken := ""
	if len(tokens) > 0 {
		firstToken = tokens[0]
	}
	parsedNumber, ok := ParseJavascriptNumber(firstToken)
	isNumber := ok && !math.IsNaN(parsedNumber)
	if !isNumber {
		title := trimmed
		return twitchClipOptions{Title: &title}
	}
	duration := float64(30)
	if parsedNumber >= 5 && parsedNumber <= 60 {
		duration = parsedNumber
	}
	rest := ""
	if len(tokens) > 1 {
		rest = strings.TrimSpace(strings.Join(tokens[1:], " "))
	}
	var title *string
	if rest != "" {
		copy := rest
		title = &copy
	}
	return twitchClipOptions{Duration: &duration, Title: title}
}

func twitchClipItems(value any) []map[string]any {
	switch list := value.(type) {
	case []map[string]any:
		return list
	case []any:
		out := make([]map[string]any, 0, len(list))
		for _, item := range list {
			if mapped, ok := item.(map[string]any); ok && mapped != nil {
				out = append(out, mapped)
			}
		}
		return out
	default:
		return nil
	}
}

func twitchGetChannelClips(ctx context.Context, env *platform.Env, channelID string, amount *int, skipCache bool) twitchAPIResult {
	cacheKey := "twitch:" + channelID + ":clips"
	var cache redis.UniversalClient
	if env != nil && env.Cache != nil {
		client, err := twitchCacheClient(ctx, env, "getChannelClips")
		if err != nil {
			twitchLog(ctx, env, platform.LogLevelError, "getChannelClips", "getChannelClips cache failed", map[string]any{
				"channelID": channelID,
				"error":     err.Error(),
			})
			return twitchAPIResult{Err: true, Message: "Internal server error"}
		}
		cache = client
		if !skipCache {
			cached, err := cache.Get(ctx, cacheKey).Result()
			if err == nil && cached != "" {
				var parsed any
				if decodeErr := json.Unmarshal([]byte(cached), &parsed); decodeErr != nil {
					return twitchAPIResult{Err: true, Message: "Internal server error"}
				}
				items := twitchClipItems(parsed)
				return twitchAPIResult{Message: "Success (from cache)", Items: items}
			}
			if err != nil && !errors.Is(err, redis.Nil) {
				twitchLog(ctx, env, platform.LogLevelError, "getChannelClips", "getChannelClips cache read failed", map[string]any{
					"channelID": channelID,
					"error":     err.Error(),
				})
				return twitchAPIResult{Err: true, Message: "Internal server error"}
			}
		}
	}
	fetchAmount := twitchDefaultClipFetchAmount
	if amount != nil {
		fetchAmount = *amount
	}
	query := url.Values{}
	query.Set("broadcaster_id", channelID)
	if fetchAmount != 0 {
		query.Set("first", strconv.Itoa(fetchAmount))
	}
	response, err := twitchHelixCall(ctx, env, platform.TwitchAuth{Kind: platform.TwitchAuthApp}, http.MethodGet, "clips", query, nil)
	if err != nil {
		twitchLog(ctx, env, platform.LogLevelError, "getChannelClips", "getChannelClips failed", map[string]any{
			"channelID": channelID,
			"error":     err.Error(),
		})
		return twitchAPIResult{Err: true, Message: "Internal server error"}
	}
	payload, decodeErr := twitchDecodeJSONObject(response.Body)
	if decodeErr != nil {
		return twitchAPIResult{Err: true, Message: "Internal server error"}
	}
	if Truthy(twitchErrorField(payload)) {
		status, _ := twitchStatusField(payload)
		return twitchAPIResult{Err: true, Message: twitchMessageField(payload), Status: status, Type: twitchStringField(payload, "error")}
	}
	data := payload["data"]
	if cache != nil {
		encoded, encodeErr := twitchEncodeJSONNoEscape(data)
		if encodeErr != nil {
			return twitchAPIResult{Err: true, Message: "Internal server error"}
		}
		if setErr := cache.Set(ctx, cacheKey, string(encoded), time.Duration(twitchClipCacheTTLHours)*time.Hour).Err(); setErr != nil {
			twitchLog(ctx, env, platform.LogLevelError, "getChannelClips", "getChannelClips cache write failed", map[string]any{
				"channelID": channelID,
				"error":     setErr.Error(),
			})
			return twitchAPIResult{Err: true, Message: "Internal server error"}
		}
	}
	return twitchAPIResult{Message: "Success", Items: twitchClipItems(data)}
}

func twitchCheckClipConnection(ctx context.Context, env *platform.Env, channelID string) bool {
	client, err := twitchCacheClient(ctx, env, "checkClipConnection")
	if err != nil {
		twitchLog(ctx, env, platform.LogLevelError, "checkClipConnection", "checkClipConnection failed", map[string]any{
			"channelID": channelID,
			"error":     err.Error(),
		})
		return false
	}
	connected, err := client.Exists(ctx, "twitch:"+channelID+":clips:connected").Result()
	if err != nil {
		twitchLog(ctx, env, platform.LogLevelError, "checkClipConnection", "checkClipConnection failed", map[string]any{
			"channelID": channelID,
			"error":     err.Error(),
		})
		return false
	}
	return connected == 1
}

func twitchGenerateRandomClipID() string {
	const chars = "0123456789ABCDEF"
	var builder strings.Builder
	for i := 0; i < 6; i++ {
		builder.WriteByte(chars[rand.IntN(len(chars))])
	}
	return builder.String()
}

func twitchRequestClip(ctx context.Context, env *platform.Env, channelID, streamerLogin string, clipData twitchClipRequestData, autoProcess bool) twitchAPIResult {
	if !twitchCheckClipConnection(ctx, env, channelID) {
		return twitchAPIResult{Err: true, Message: "OBS not connected - cannot show clips"}
	}
	client, err := twitchCacheClient(ctx, env, "requestClip")
	if err != nil {
		twitchLog(ctx, env, platform.LogLevelError, "requestClip", "requestClip failed", map[string]any{
			"channelID":     channelID,
			"streamerLogin": streamerLogin,
			"error":         err.Error(),
		})
		return twitchAPIResult{Err: true, Message: "Internal server error"}
	}
	queueLength, err := client.ZCard(ctx, "twitch:"+channelID+":clips:queue").Result()
	if err != nil {
		twitchLog(ctx, env, platform.LogLevelError, "requestClip", "requestClip failed", map[string]any{
			"channelID": channelID,
			"error":     err.Error(),
		})
		return twitchAPIResult{Err: true, Message: "Internal server error"}
	}
	isProcessing, err := client.Exists(ctx, "twitch:"+channelID+":clip:processing").Result()
	if err != nil {
		twitchLog(ctx, env, platform.LogLevelError, "requestClip", "requestClip failed", map[string]any{
			"channelID": channelID,
			"error":     err.Error(),
		})
		return twitchAPIResult{Err: true, Message: "Internal server error"}
	}
	if !autoProcess && (queueLength == 0 || isProcessing == 0) {
		autoProcess = true
	}
	clipID := clipData.ClipID
	if clipID == "" {
		clipID = twitchGenerateRandomClipID()
	}
	clipData.ClipID = clipID
	clipData.Timestamp = platform.Now(env).UnixMilli()
	encoded, err := twitchEncodeJSONNoEscape(clipData)
	if err != nil {
		return twitchAPIResult{Err: true, Message: "Internal server error"}
	}
	if err := client.Set(ctx, "twitch:"+channelID+":clips:queue:data:"+clipID, string(encoded), 0).Err(); err != nil {
		twitchLog(ctx, env, platform.LogLevelError, "requestClip", "requestClip failed", map[string]any{
			"channelID": channelID,
			"error":     err.Error(),
		})
		return twitchAPIResult{Err: true, Message: "Internal server error"}
	}
	if err := client.ZAdd(ctx, "twitch:"+channelID+":clips:queue", redis.Z{Score: float64(clipData.Timestamp), Member: clipID}).Err(); err != nil {
		twitchLog(ctx, env, platform.LogLevelError, "requestClip", "requestClip failed", map[string]any{
			"channelID": channelID,
			"error":     err.Error(),
		})
		return twitchAPIResult{Err: true, Message: "Internal server error"}
	}
	if autoProcess {
		envelope := clipData
		envelope.Timestamp = platform.Now(env).UnixMilli()
		publishEncoded, encodeErr := twitchEncodeJSONNoEscape(envelope)
		if encodeErr != nil {
			return twitchAPIResult{Err: true, Message: "Internal server error"}
		}
		if err := client.Publish(ctx, "twitch:"+channelID+":clip:request", string(publishEncoded)).Err(); err != nil {
			twitchLog(ctx, env, platform.LogLevelError, "requestClip", "requestClip publish failed", map[string]any{
				"channelID": channelID,
				"error":     err.Error(),
			})
			return twitchAPIResult{Err: true, Message: "Internal server error"}
		}
	}
	return twitchAPIResult{Message: "Clip queued successfully", ClipID: clipID}
}

func twitchClipIDValue(clip map[string]any) string {
	if clip == nil {
		return ""
	}
	value, exists := clip["id"]
	if !exists || !Truthy(value) {
		return ""
	}
	return ValueString(value)
}

func twitchClipShownSet(ctx context.Context, client redis.UniversalClient, key string) (map[string]struct{}, bool) {
	members, err := client.SMembers(ctx, key).Result()
	if err != nil {
		return nil, false
	}
	shown := make(map[string]struct{}, len(members))
	for _, member := range members {
		shown[member] = struct{}{}
	}
	return shown, true
}

func twitchRecordShownClip(ctx context.Context, env *platform.Env, targetChannelID, clipID string) {
	if clipID == "" {
		return
	}
	client, err := twitchCacheClient(ctx, env, "showClip:record")
	if err != nil {
		twitchLog(ctx, env, platform.LogLevelError, "showClip", "showClip record failed", map[string]any{
			"targetChannelID": targetChannelID,
			"error":           err.Error(),
		})
		return
	}
	key := "twitch:" + targetChannelID + ":clips:shown"
	if err := client.SAdd(ctx, key, clipID).Err(); err != nil {
		return
	}
	_ = client.Expire(ctx, key, twitchShownClipsTTLSeconds*time.Second).Err()
}

func twitchPickRandomClip(clips []map[string]any) map[string]any {
	if len(clips) == 0 {
		return nil
	}
	return clips[rand.IntN(len(clips))]
}

func twitchShowClip(ctx context.Context, env *platform.Env, channelID string, clipData []map[string]any, streamerData map[string]any, streamerChannelData map[string]any, sendToQueue bool) {
	if clipData == nil || streamerData == nil || streamerChannelData == nil {
		return
	}
	streamerID := twitchStringField(streamerData, "id")
	streamerColor, _, colorOK := twitchGetUserColor(ctx, env, streamerID)
	if !colorOK || streamerColor == "" {
		twitchLog(ctx, env, platform.LogLevelError, "showClip", "showClip failed to get streamer color", map[string]any{
			"channelID":  channelID,
			"streamerID": streamerID,
		})
		return
	}
	targetChannelID := streamerID
	shownKey := "twitch:" + targetChannelID + ":clips:shown"
	effectiveClips := clipData
	if client, err := twitchCacheClient(ctx, env, "showClip:shown"); err == nil {
		shown, ok := twitchClipShownSet(ctx, client, shownKey)
		if ok {
			notShown := make([]map[string]any, 0, len(clipData))
			for _, clip := range clipData {
				id := twitchClipIDValue(clip)
				if id == "" {
					continue
				}
				if _, shownAlready := shown[id]; !shownAlready {
					notShown = append(notShown, clip)
				}
			}
			if len(notShown) == 0 && len(clipData) > 0 {
				if err := client.Del(ctx, shownKey).Err(); err == nil {
					effectiveClips = clipData
				}
			} else if len(notShown) > 0 {
				effectiveClips = notShown
			}
		}
	}
	var selectedClip map[string]any
	if client, err := twitchCacheClient(ctx, env, "showClip:pick"); err == nil {
		shown, ok := twitchClipShownSet(ctx, client, shownKey)
		if !ok {
			selectedClip = twitchPickRandomClip(clipData)
		} else {
			attempts := 0
			for attempts <= twitchMaxRandomRerolls {
				if len(effectiveClips) == 0 {
					effectiveClips = clipData
				}
				if len(effectiveClips) == 0 {
					attempts++
					continue
				}
				candidate := effectiveClips[rand.IntN(len(effectiveClips))]
				if twitchClipIDValue(candidate) == "" {
					attempts++
					continue
				}
				_, recentlyShown := shown[twitchClipIDValue(candidate)]
				if !recentlyShown || attempts == twitchMaxRandomRerolls {
					selectedClip = candidate
					break
				}
				attempts++
			}
			if selectedClip == nil {
				selectedClip = twitchPickRandomClip(clipData)
			}
		}
	} else {
		selectedClip = twitchPickRandomClip(clipData)
	}
	if selectedClip == nil {
		twitchLog(ctx, env, platform.LogLevelError, "showClip", "showClip clip not found", map[string]any{
			"channelID": channelID,
		})
		return
	}
	duration, durationOK := twitchNumber(selectedClip["duration"])
	clipURL := twitchStringField(selectedClip, "url")
	if !durationOK || duration == 0 || clipURL == "" {
		twitchLog(ctx, env, platform.LogLevelError, "showClip", "showClip missing clip duration or URL", map[string]any{
			"channelID": channelID,
		})
		return
	}
	gameData, gameOK := twitchSearchGameByID(ctx, env, twitchStringField(selectedClip, "game_id"))
	gameName := "Unknown Game"
	if gameOK && gameData != nil {
		gameName = twitchStringField(gameData, "name")
	}
	if !twitchCheckClipConnection(ctx, env, channelID) {
		return
	}
	twitchRecordShownClip(ctx, env, targetChannelID, twitchClipIDValue(selectedClip))
	clipID := twitchGenerateRandomClipID()
	request := twitchClipRequestData{
		ClipID:        clipID,
		StreamerLogin: twitchStringField(streamerData, "login"),
		Duration:      duration,
		ClipURL:       clipURL,
		Title:         twitchStringField(streamerChannelData, "title"),
		Game:          gameName,
		Streamer:      twitchStringField(streamerData, "display_name"),
		ProfileImage:  twitchStringField(streamerData, "profile_image_url"),
		Description:   twitchStringField(streamerData, "description"),
		StreamerColor: streamerColor,
		Timestamp:     platform.Now(env).UnixMilli(),
	}
	_ = twitchRequestClip(ctx, env, channelID, twitchStringField(streamerData, "login"), request, sendToQueue)
}

func twitchCreateClip(ctx context.Context, env *platform.Env, channelID string, options twitchClipOptions) twitchAPIResult {
	query := url.Values{}
	query.Set("broadcaster_id", channelID)
	if options.Duration != nil && !math.IsNaN(*options.Duration) {
		query.Set("duration", ValueString(*options.Duration))
	}
	if options.Title != nil && strings.TrimSpace(*options.Title) != "" {
		query.Set("title", strings.TrimSpace(*options.Title))
	}
	response, err := twitchHelixCall(ctx, env, platform.TwitchAuth{Kind: platform.TwitchAuthBot}, http.MethodPost, "clips", query, nil)
	if err != nil {
		if message, _, ok := twitchAuthFailure(err); ok {
			return twitchAPIResult{Err: true, Message: message, Status: 403, Type: "permission_error"}
		}
		twitchLog(ctx, env, platform.LogLevelError, "createClip", "createClip failed", map[string]any{
			"channelID": channelID,
			"error":     err.Error(),
		})
		return twitchAPIResult{Err: true, Message: "Internal server error", Type: "error"}
	}
	if response.Status == http.StatusNotFound {
		return twitchAPIResult{Err: true, Message: "Broadcaster must be live to create a clip", Status: 404, Type: "broadcaster_not_live"}
	}
	if response.Status != http.StatusAccepted {
		payload, decodeErr := twitchDecodeJSONObject(response.Body)
		if decodeErr != nil {
			return twitchAPIResult{Err: true, Message: "Internal server error", Type: "error"}
		}
		return twitchAPIResult{Err: true, Message: twitchMessageField(payload), Status: response.Status, Type: twitchStringField(payload, "error")}
	}
	payload, decodeErr := twitchDecodeJSONObject(response.Body)
	if decodeErr != nil {
		return twitchAPIResult{Err: true, Message: "Internal server error", Type: "error"}
	}
	list := twitchArrayField(payload, "data")
	if len(list) == 0 {
		return twitchAPIResult{Err: true, Message: "Twitch accepted clip request but did not return a clip ID.", Status: 500, Type: "clip_id_missing"}
	}
	clip, _ := list[0].(map[string]any)
	clipID := twitchStringField(clip, "id")
	return twitchAPIResult{Message: "Clip created", Status: 202, Type: "success", ClipID: clipID}
}

func twitchShowClipHandler(ctx context.Context, call *ast.Call, args []ast.Value) (ast.Value, error) {
	var target any
	if len(args) > 0 {
		target = args[0]
	}
	user := twitchTargetUser(ctx, call, target)
	if user == nil {
		return "", nil
	}
	channel := twitchTargetChannel(ctx, call, target)
	clips := twitchGetChannelClips(ctx, call.Env, twitchStringField(user, "id"), nil, false)
	if channel != nil && !clips.Err && len(clips.Items) > 0 {
		twitchShowClip(ctx, call.Env, call.Context.BroadcasterID, clips.Items, user, channel, false)
	}
	return "", nil
}

func twitchCreateClipHandler(ctx context.Context, call *ast.Call, args []ast.Value) (ast.Value, error) {
	rawArgument := twitchRawArgument(args, call.Context.Argument)
	options := twitchParseClipOptions(rawArgument)
	result := twitchCreateClip(ctx, call.Env, call.Context.BroadcasterID, options)
	if result.Err || result.ClipID == "" {
		return "", nil
	}
	return "https://clips.twitch.tv/" + result.ClipID, nil
}

func registerClipFunctions(r *ast.Registry, _ Adapters) error {
	functions := []struct {
		name    string
		handler ast.Handler
		meta    ast.FunctionMeta
	}{
		{
			name:    "show.clip",
			handler: twitchShowClipHandler,
			meta: ast.FunctionMeta{
				Description:  "Best effort: shows a cached selected clip from the target login (optional @) on the overlay. Missing or invalid targets, no clips or disconnected overlay produce no output.",
				Syntax:       "show.clip target",
				Category:     "clip",
				Examples:     []string{"show.clip streamer"},
				MinUserLevel: 7,
				Keywords:     []string{"clip", "overlay", "show clip", "mostrar clip"},
			},
		},
		{
			name:    "create.clip",
			handler: twitchCreateClipHandler,
			meta: ast.FunctionMeta{
				Description:  "Creates a clip of the current stream moment and returns the clip URL. Optional clip title.",
				Syntax:       "create.clip [title]",
				Category:     "clip",
				Examples:     []string{"create.clip", "create.clip Epic win"},
				MinUserLevel: 7,
				Keywords:     []string{"clip", "create clip", "crear clip", "clip this", "momento"},
			},
		},
	}
	for _, fn := range functions {
		if err := r.Register(fn.name, fn.handler, fn.meta); err != nil {
			return err
		}
	}
	return nil
}
