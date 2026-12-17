package functions

import (
	"context"
	"strings"

	"dimacron/internal/ast"
)

func twitchNormalizeTarget(value any) string {
	login := strings.TrimSpace(ValueString(value))
	login = strings.TrimPrefix(login, "@")
	login = strings.ToLower(login)
	if len(login) < 1 || len(login) > 25 {
		return ""
	}
	for i := 0; i < len(login); i++ {
		ch := login[i]
		if (ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9') || ch == '_' {
			continue
		}
		return ""
	}
	return login
}

type twitchTargetCacheEntry struct {
	value map[string]any
}

func twitchSharedReads(ctx *ast.Context) map[string]any {
	if ctx == nil {
		return nil
	}
	if ctx.SharedReads == nil {
		ctx.SharedReads = make(map[string]any)
	}
	return ctx.SharedReads
}

func twitchTargetUser(ctx context.Context, call *ast.Call, value any) map[string]any {
	login := twitchNormalizeTarget(value)
	if login == "" || call == nil || call.Context == nil {
		return nil
	}
	reads := twitchSharedReads(call.Context)
	key := "twitch:target:user:" + login
	if reads != nil {
		if cached, ok := reads[key]; ok {
			if entry, ok := cached.(twitchTargetCacheEntry); ok {
				return entry.value
			}
		}
	}
	result := twitchGetUserByLogin(ctx, call.Env, login)
	var user map[string]any
	if !result.Err && result.Data != nil {
		if id, _ := result.Data["id"].(string); id != "" {
			user = result.Data
		}
	}
	if reads != nil {
		reads[key] = twitchTargetCacheEntry{value: user}
	}
	return user
}

func twitchTargetChannel(ctx context.Context, call *ast.Call, value any) map[string]any {
	user := twitchTargetUser(ctx, call, value)
	if user == nil || call == nil || call.Context == nil {
		return nil
	}
	id, _ := user["id"].(string)
	if id == "" {
		return nil
	}
	reads := twitchSharedReads(call.Context)
	key := "twitch:target:channel:" + id
	if reads != nil {
		if cached, ok := reads[key]; ok {
			if entry, ok := cached.(twitchTargetCacheEntry); ok {
				return entry.value
			}
		}
	}
	result := twitchGetChannelInformation(ctx, call.Env, id, true)
	var channel map[string]any
	if !result.Err && result.Data != nil {
		channel = result.Data
	}
	if reads != nil {
		reads[key] = twitchTargetCacheEntry{value: channel}
	}
	return channel
}

func twitchLiveHandler(ctx context.Context, call *ast.Call, _ []ast.Value) (ast.Value, error) {
	channelID := call.Context.BroadcasterID
	live, failed := twitchIsLive(ctx, call.Env, channelID)
	if failed {
		return false, nil
	}
	return live, nil
}

func twitchSubsHandler(ctx context.Context, call *ast.Call, _ []ast.Value) (ast.Value, error) {
	result := twitchGetChannelSubscriptions(ctx, call.Env, call.Context.BroadcasterID)
	if result.Err {
		return "Error fetching subscribers: " + result.Message, nil
	}
	return ValueString(result.Total), nil
}

func twitchTitleHandler(ctx context.Context, call *ast.Call, _ []ast.Value) (ast.Value, error) {
	result := twitchGetChannelInformation(ctx, call.Env, call.Context.BroadcasterID, false)
	if result.Err {
		return "Error fetching channel title: " + result.Message, nil
	}
	title := twitchStringField(result.Data, "title")
	if title == "" {
		return "No title set", nil
	}
	return title, nil
}

func twitchGameHandler(ctx context.Context, call *ast.Call, args []ast.Value) (ast.Value, error) {
	if len(args) > 0 {
		channel := twitchTargetChannel(ctx, call, args[0])
		if channel == nil {
			return "", nil
		}
		return twitchStringField(channel, "game_name"), nil
	}
	if call.Context.ExtraContext != nil {
		if value, ok := call.Context.ExtraContext["game"]; ok && Truthy(value) {
			return ValueString(value), nil
		}
	}
	result := twitchGetChannelInformation(ctx, call.Env, call.Context.BroadcasterID, false)
	if result.Err {
		return "Error fetching game: " + result.Message, nil
	}
	game := twitchStringField(result.Data, "game_name")
	if game == "" {
		return "No game set", nil
	}
	return game, nil
}

func twitchViewersHandler(ctx context.Context, call *ast.Call, _ []ast.Value) (ast.Value, error) {
	if call.Context.ExtraContext != nil {
		if value, ok := call.Context.ExtraContext["viewers"]; ok && value != nil {
			return ValueString(value), nil
		}
	}
	result := twitchGetChatters(ctx, call.Env, call.Context.BroadcasterID)
	if result.Err {
		return result.Message, nil
	}
	return ValueString(len(result.List)), nil
}

func twitchFollowsHandler(ctx context.Context, call *ast.Call, _ []ast.Value) (ast.Value, error) {
	result := twitchGetTwitchFollowers(ctx, call.Env, call.Context.BroadcasterID)
	if result.Err {
		return "Error fetching followers: " + result.Message, nil
	}
	return ValueString(result.Total), nil
}

func twitchChannelHandler(ctx context.Context, call *ast.Call, args []ast.Value) (ast.Value, error) {
	if len(args) > 0 {
		channel := twitchTargetChannel(ctx, call, args[0])
		if channel == nil {
			return "", nil
		}
		return twitchStringField(channel, "broadcaster_name"), nil
	}
	if call.Context.ExtraContext != nil {
		if value, ok := call.Context.ExtraContext["broadcasterName"]; ok && Truthy(value) {
			return ValueString(value), nil
		}
	}
	if call.Context.Streamer != nil {
		name := call.Context.Streamer.Name
		if name == "" {
			return "Unknown", nil
		}
		return name, nil
	}
	account := twitchGetTwitchAccountByID(ctx, call.Env, call.Context.BroadcasterID)
	if account == nil {
		result := twitchGetChannelInformation(ctx, call.Env, call.Context.BroadcasterID, true)
		if result.Err {
			return "Streamer with provided ID does not exist", nil
		}
		name := twitchStringField(result.Data, "broadcaster_name")
		if name == "" {
			return "Unknown", nil
		}
		return name, nil
	}
	if account.Name == "" {
		return "Unknown", nil
	}
	return account.Name, nil
}

func twitchLoginHandler(ctx context.Context, call *ast.Call, args []ast.Value) (ast.Value, error) {
	if len(args) > 0 {
		channel := twitchTargetChannel(ctx, call, args[0])
		if channel == nil {
			return "", nil
		}
		return twitchStringField(channel, "broadcaster_login"), nil
	}
	if call.Context.ExtraContext != nil {
		if value, ok := call.Context.ExtraContext["broadcasterLogin"]; ok && Truthy(value) {
			return ValueString(value), nil
		}
	}
	result := twitchGetChannelInformation(ctx, call.Env, call.Context.BroadcasterID, true)
	if !result.Err {
		if login := twitchStringField(result.Data, "broadcaster_login"); login != "" {
			return login, nil
		}
	}
	var streamerName string
	if call.Context.Streamer != nil {
		streamerName = call.Context.Streamer.Name
	} else if account := twitchGetTwitchAccountByID(ctx, call.Env, call.Context.BroadcasterID); account != nil {
		streamerName = account.Name
	}
	if streamerName != "" {
		return strings.ToLower(streamerName), nil
	}
	return "unknown", nil
}

func registerTwitchDataFunctions(r *ast.Registry, _ Adapters) error {
	functions := []struct {
		name    string
		handler ast.Handler
		meta    ast.FunctionMeta
	}{
		{
			name:    "twitch.live",
			handler: twitchLiveHandler,
			meta: ast.FunctionMeta{
				Description: "Returns true when the channel is live, false when offline or its status cannot be retrieved. Suitable for conditionals.",
				Syntax:      "twitch.live",
				Category:    "twitch-data",
				Examples:    []string{"twitch.live"},
				Keywords:    []string{"live", "online", "offline", "stream status", "en directo"},
			},
		},
		{
			name:    "twitch.subs",
			handler: twitchSubsHandler,
			meta: ast.FunctionMeta{
				Description: "Returns the total subscriber count of the channel.",
				Syntax:      "twitch.subs",
				Category:    "twitch-data",
				Examples:    []string{"twitch.subs"},
				Keywords:    []string{"subscribers", "subs", "suscriptores", "cuantos subs"},
			},
		},
		{
			name:    "twitch.title",
			handler: twitchTitleHandler,
			meta: ast.FunctionMeta{
				Description: "Returns the current stream title.",
				Syntax:      "twitch.title",
				Category:    "twitch-data",
				Examples:    []string{"twitch.title"},
				Keywords:    []string{"title", "stream title", "titulo actual"},
			},
		},
		{
			name:    "twitch.game",
			handler: twitchGameHandler,
			meta: ast.FunctionMeta{
				Description: "Returns the current game/category of the channel or optional target login.",
				Syntax:      "twitch.game [target]",
				Category:    "twitch-data",
				Examples:    []string{"twitch.game"},
				Keywords:    []string{"game", "category", "juego actual", "categoria actual"},
			},
		},
		{
			name:    "twitch.viewers",
			handler: twitchViewersHandler,
			meta: ast.FunctionMeta{
				Description: "Returns the current viewer count.",
				Syntax:      "twitch.viewers",
				Category:    "twitch-data",
				Examples:    []string{"twitch.viewers"},
				Keywords:    []string{"viewers", "espectadores", "cuanta gente", "cuantos viewers"},
			},
		},
		{
			name:    "twitch.follows",
			handler: twitchFollowsHandler,
			meta: ast.FunctionMeta{
				Description: "Returns the total follower count of the channel.",
				Syntax:      "twitch.follows",
				Category:    "twitch-data",
				Examples:    []string{"twitch.follows"},
				Keywords:    []string{"followers", "follows", "seguidores", "cuantos followers"},
			},
		},
		{
			name:    "twitch.channel",
			handler: twitchChannelHandler,
			meta: ast.FunctionMeta{
				Description: "Returns the display name of the channel or optional target login.",
				Syntax:      "twitch.channel [target]",
				Category:    "twitch-data",
				Examples:    []string{"twitch.channel"},
				Keywords:    []string{"channel name", "nombre del canal", "broadcaster name"},
			},
		},
		{
			name:    "twitch.login",
			handler: twitchLoginHandler,
			meta: ast.FunctionMeta{
				Description: "Returns the login name (lowercase, URL-safe) of the channel or optional target login.",
				Syntax:      "twitch.login [target]",
				Category:    "twitch-data",
				Examples:    []string{"twitch.login"},
				Keywords:    []string{"channel login", "login del canal", "username del canal"},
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

// registerTwitch registers the complete Twitch-owned function group:
// channel, twitch, interaction, clip and followage functions.
func registerTwitch(r *ast.Registry, deps Adapters) error {
	groups := []func(*ast.Registry, Adapters) error{
		registerTwitchDataFunctions,
		registerChannelFunctions,
		registerInteractionFunctions,
		registerClipFunctions,
		registerFollowageFunctions,
	}
	for _, register := range groups {
		if err := register(r, deps); err != nil {
			return err
		}
	}
	return nil
}
