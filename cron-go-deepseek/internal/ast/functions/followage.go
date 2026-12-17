package functions

import (
	"context"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"

	"dimacron/internal/ast"
	twitchint "dimacron/internal/integrations/twitch"
	"dimacron/internal/platform"
)

type twitchHelixOptionsCaller interface {
	HelixWithOptions(ctx context.Context, auth platform.TwitchAuth, method, path string, query url.Values, body any, options twitchint.HelixOptions) (platform.HelixResponse, error)
}

func twitchFollowageEventUser(astCtx *ast.Context) string {
	if astCtx == nil {
		return ""
	}
	if astCtx.EventData != nil {
		for _, key := range []string{"chatter_user_name", "chatter_user_login"} {
			if value, ok := astCtx.EventData[key]; ok && Truthy(value) {
				return ValueString(value)
			}
		}
	}
	if astCtx.ExtraContext != nil {
		for _, key := range []string{"userName", "userLogin"} {
			if value, ok := astCtx.ExtraContext[key]; ok && Truthy(value) {
				return ValueString(value)
			}
		}
	}
	if Truthy(astCtx.UserDisplayName) {
		return ValueString(astCtx.UserDisplayName)
	}
	if Truthy(astCtx.UserLogin) {
		return ValueString(astCtx.UserLogin)
	}
	return ""
}

func twitchFollowageTime(value any) (time.Time, bool) {
	text, ok := value.(string)
	if !ok {
		return time.Time{}, false
	}
	parsed, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		return time.Time{}, false
	}
	return parsed, true
}

func twitchFollowageHandler(ctx context.Context, call *ast.Call, args []ast.Value) (ast.Value, error) {
	astCtx := call.Context
	user := ""
	if len(args) > 0 && Truthy(args[0]) {
		user = ValueString(args[0])
	}
	if user == "" && Truthy(astCtx.Argument) {
		user = astCtx.Argument
	}
	if user == "" {
		user = twitchFollowageEventUser(astCtx)
	}
	if user == "" {
		return "", nil
	}
	userResult := twitchGetUserByLogin(ctx, call.Env, strings.ToLower(user))
	if userResult.Err || userResult.Data == nil {
		return "", nil
	}
	userID := twitchStringField(userResult.Data, "id")
	if userID == "" {
		return "", nil
	}
	if astCtx.Streamer == nil {
		if account := twitchGetTwitchAccountByID(ctx, call.Env, astCtx.BroadcasterID); account == nil {
			return "", nil
		}
	}
	query := url.Values{}
	query.Set("broadcaster_id", astCtx.BroadcasterID)
	query.Set("user_id", userID)
	auth := platform.TwitchAuth{Kind: platform.TwitchAuthStreamer, ChannelID: astCtx.BroadcasterID}
	if call.Env == nil || call.Env.Twitch == nil {
		return "", nil
	}
	var response platform.HelixResponse
	var err error
	if optionsCaller, ok := call.Env.Twitch.(twitchHelixOptionsCaller); ok {
		options := twitchint.HelixOptions{
			Worker:        "ast_parser",
			Operation:     "followage_function",
			Context:       map[string]any{"userId": userID},
			RequestMethod: http.MethodGet,
		}
		requestURL := "https://api.twitch.tv/helix/channels/followers?" + query.Encode()
		options.RequestURL = requestURL
		response, err = optionsCaller.HelixWithOptions(ctx, auth, http.MethodGet, "channels/followers", query, nil, options)
	} else {
		response, err = twitchHelixCall(ctx, call.Env, auth, http.MethodGet, "channels/followers", query, nil)
	}
	if err != nil || response.Status == 0 && len(response.Body) == 0 {
		return "", nil
	}
	payload, decodeErr := twitchDecodeJSONObject(response.Body)
	if decodeErr != nil {
		return "", nil
	}
	if Truthy(twitchErrorField(payload)) {
		return "", nil
	}
	list := twitchArrayField(payload, "data")
	if len(list) < 1 {
		return "", nil
	}
	followData, ok := list[0].(map[string]any)
	if !ok || followData == nil {
		return "", nil
	}
	followDate, ok := twitchFollowageTime(followData["followed_at"])
	if !ok {
		return "", nil
	}
	diff := float64(platform.Now(call.Env).Sub(followDate).Milliseconds())
	hour := float64(1000 * 3600)
	day := 24.0
	month := 30.5
	year := 12.0
	hours := math.Floor(diff / hour)
	days := math.Floor(hours / day)
	hours = math.Floor(math.Mod(hours, day))
	months := math.Floor(days / month)
	remainingDays := math.Floor(math.Mod(days, month))
	years := math.Floor(months / year)
	remainingMonths := math.Floor(math.Mod(months, year))
	var builder strings.Builder
	if years > 0 {
		builder.WriteString(ValueString(years))
		builder.WriteString(" years, ")
	}
	if remainingMonths > 0 {
		builder.WriteString(ValueString(remainingMonths))
		builder.WriteString(" months, ")
	}
	if remainingDays > 0 {
		builder.WriteString(ValueString(remainingDays))
		builder.WriteString(" days, ")
	}
	builder.WriteString(ValueString(hours))
	builder.WriteString(" hours")
	return builder.String(), nil
}

func registerFollowageFunctions(r *ast.Registry, _ Adapters) error {
	return r.Register("followage", twitchFollowageHandler, ast.FunctionMeta{
		Description: "Returns how long a user has been following the channel (years, months, days, hours). Defaults to the caller.",
		Syntax:      "followage [username]",
		Category:    "twitch-data",
		Examples:    []string{"followage", "followage someuser"},
		Keywords:    []string{"followage", "follow age", "following since", "cuanto tiempo siguiendo", "antiguedad"},
	})
}
