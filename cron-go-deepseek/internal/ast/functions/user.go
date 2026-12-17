package functions

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"math/rand/v2"
	"net/url"
	"strings"
	"unicode"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"dimacron/internal/ast"
	twitchint "dimacron/internal/integrations/twitch"
	"dimacron/internal/platform"
)

type userNameFilterPlan struct {
	removeSymbols bool
	removeNumbers bool
}

func getUserName(ctx *ast.Context) string {
	if ctx == nil {
		return ""
	}
	if value, ok := ctx.EventData["chatter_user_name"]; ok && Truthy(value) {
		return ValueString(value)
	}
	if value, ok := ctx.EventData["chatter_user_login"]; ok && Truthy(value) {
		return ValueString(value)
	}
	if value, ok := ctx.ExtraContext["userName"]; ok && Truthy(value) {
		return ValueString(value)
	}
	if value, ok := ctx.ExtraContext["userLogin"]; ok && Truthy(value) {
		return ValueString(value)
	}
	if Truthy(ctx.UserDisplayName) {
		return ctx.UserDisplayName
	}
	if Truthy(ctx.UserLogin) {
		return ctx.UserLogin
	}
	return ""
}

func flattenArgumentTokens(args []ast.Value) []string {
	tokens := make([]string, 0)
	for _, arg := range args {
		var text string
		if s, ok := arg.(string); ok {
			text = s
		} else {
			text = ValueString(arg)
		}
		for _, part := range strings.Fields(strings.TrimSpace(text)) {
			if part != "" {
				tokens = append(tokens, strings.ToLower(part))
			}
		}
	}
	return tokens
}

func parseUserNameFilter(args []ast.Value) *userNameFilterPlan {
	tokens := flattenArgumentTokens(args)
	if len(tokens) < 2 || tokens[0] != "ignore" {
		return nil
	}
	plan := &userNameFilterPlan{}
	optionCount := 0
	for _, token := range tokens[1:] {
		switch token {
		case "symbols":
			plan.removeSymbols = true
		case "numbers":
			plan.removeNumbers = true
		default:
			return nil
		}
		optionCount++
	}
	if optionCount == 0 {
		return nil
	}
	return plan
}

func isLetterMarkOrNumber(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsMark(r) || unicode.IsNumber(r)
}

func applyUserNameFilters(name string, plan userNameFilterPlan) string {
	var filtered strings.Builder
	filtered.Grow(len(name))
	for _, r := range name {
		if plan.removeSymbols && !isLetterMarkOrNumber(r) {
			continue
		}
		if plan.removeNumbers && unicode.IsNumber(r) {
			continue
		}
		filtered.WriteRune(r)
	}
	return filtered.String()
}

func hasLetterOrNumber(text string) bool {
	for _, r := range text {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			return true
		}
	}
	return false
}

func userHandler(_ context.Context, call *ast.Call, args []ast.Value) (ast.Value, error) {
	name := getUserName(call.Context)
	plan := parseUserNameFilter(args)
	if plan == nil {
		return name, nil
	}
	filtered := applyUserNameFilters(name, *plan)
	if !hasLetterOrNumber(filtered) {
		return "viewer", nil
	}
	return filtered, nil
}

func touserHandler(_ context.Context, call *ast.Call, args []ast.Value) (ast.Value, error) {
	ctx := call.Context
	if target := FirstTruthy([]any{Arg(args, 0), ctx.Argument}, nil); target != nil {
		return SanitizeAstInput(target), nil
	}
	return getUserName(ctx), nil
}

func splitRandomUserTokens(args []ast.Value) []string {
	flattened := flattenArgumentTokens(args)
	tokens := make([]string, 0, len(flattened))
	for _, token := range flattened {
		for _, part := range strings.Split(token, ",") {
			if part != "" {
				tokens = append(tokens, part)
			}
		}
	}
	return tokens
}

type randomUserOptions struct {
	unique   bool
	local    bool
	excluded map[string]struct{}
}

func parseRandomUserOptions(args []ast.Value) randomUserOptions {
	tokens := splitRandomUserTokens(args)
	ignoreIndex := -1
	for i, token := range tokens {
		if token == "ignore" {
			ignoreIndex = i
			break
		}
	}
	optionTokens := tokens
	if ignoreIndex >= 0 {
		optionTokens = tokens[:ignoreIndex]
	}
	opts := randomUserOptions{excluded: make(map[string]struct{})}
	for _, token := range optionTokens {
		switch token {
		case "unique":
			opts.unique = true
		case "local":
			opts.local = true
		}
	}
	if ignoreIndex >= 0 {
		for _, name := range tokens[ignoreIndex+1:] {
			opts.excluded[strings.TrimPrefix(name, "@")] = struct{}{}
		}
	}
	return opts
}

type randomUserChatter struct {
	UserID    string `json:"user_id"`
	UserLogin string `json:"user_login"`
	UserName  string `json:"user_name"`
}

type getChattersResult struct {
	err      bool
	message  string
	chatters []randomUserChatter
}

// getChattersForChannel ports functions/chats/get_chatters.chat.ts for the
// randomuser function. It uses the bot moderator credential and Twitch's bot
// account id, never the chatter or streamer id, as moderator_id.
func getChattersForChannel(ctx context.Context, env *platform.Env, channelID string) getChattersResult {
	if env == nil || env.Twitch == nil {
		return getChattersResult{err: true, message: "Internal server error"}
	}
	query := url.Values{}
	query.Set("broadcaster_id", channelID)
	query.Set("moderator_id", "698614112")
	response, err := env.Twitch.Helix(
		ctx,
		platform.TwitchAuth{Kind: platform.TwitchAuthModerator},
		"GET",
		"chat/chatters",
		query,
		nil,
	)
	if err != nil {
		logAstError(ctx, env, platform.LogLevelError, "getChatters", "getChatters failed", map[string]any{
			"function":    "getChatters",
			"channelID":   channelID,
			"moderatorID": channelID,
			"error":       err.Error(),
		})
		var authErr *twitchint.AuthError
		if errors.As(err, &authErr) {
			message := authErr.Message
			if message == "" {
				message = "Internal server error"
			}
			return getChattersResult{err: true, message: message}
		}
		return getChattersResult{err: true, message: "Internal server error"}
	}
	var payload struct {
		Error   any                 `json:"error"`
		Status  int                 `json:"status"`
		Message string              `json:"message"`
		Data    []randomUserChatter `json:"data"`
	}
	if unmarshalErr := json.Unmarshal(response.Body, &payload); unmarshalErr != nil {
		logAstError(ctx, env, platform.LogLevelError, "getChatters", "getChatters failed", map[string]any{
			"function":    "getChatters",
			"channelID":   channelID,
			"moderatorID": channelID,
			"error":       unmarshalErr.Error(),
		})
		return getChattersResult{err: true, message: "Internal server error"}
	}
	if Truthy(payload.Error) {
		return getChattersResult{err: true, message: payload.Message}
	}
	return getChattersResult{message: "Success", chatters: payload.Data}
}

func loadRandomUserBlacklist(ctx context.Context, env *platform.Env, channelID string) ([]string, error) {
	if env == nil || env.Mongo == nil {
		return nil, errors.New("MongoDB adapter is not configured")
	}
	db, err := env.Mongo.Database(ctx, "AST parser")
	if err != nil {
		return nil, err
	}
	if db == nil {
		return nil, errors.New("MongoDB database is unavailable")
	}
	var doc struct {
		Blacklist []string `bson:"blacklist"`
	}
	err = db.Collection("random_user_settings").FindOne(
		ctx,
		bson.M{"channelID": channelID},
		options.FindOne().SetProjection(bson.D{{Key: "blacklist", Value: 1}}),
	).Decode(&doc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return []string{}, nil
	}
	if err != nil {
		return nil, err
	}
	if doc.Blacklist == nil {
		return []string{}, nil
	}
	return doc.Blacklist, nil
}

func ensureRandomUserState(ctx *ast.Context) *ast.RandomUserState {
	if ctx.RandomUserState == nil {
		ctx.RandomUserState = &ast.RandomUserState{Selected: make(map[string]struct{})}
	}
	if ctx.RandomUserState.Selected == nil {
		ctx.RandomUserState.Selected = make(map[string]struct{})
	}
	return ctx.RandomUserState
}

func randomuserHandler(ctx context.Context, call *ast.Call, args []ast.Value) (ast.Value, error) {
	a := call.Context
	opts := parseRandomUserOptions(args)
	state := ensureRandomUserState(a)

	if !opts.local {
		if !state.BlacklistReady {
			state.Blacklist, state.BlacklistErr = loadRandomUserBlacklist(ctx, call.Env, a.BroadcasterID)
			state.BlacklistReady = true
		}
		if state.BlacklistErr != nil {
			return "<unable to load randomuser blacklist>", nil
		}
		for _, name := range state.Blacklist {
			opts.excluded[strings.ToLower(name)] = struct{}{}
		}
	}

	chattersResult := getChattersForChannel(ctx, call.Env, a.BroadcasterID)
	if chattersResult.err {
		return chattersResult.message, nil
	}
	if len(chattersResult.chatters) == 0 && !opts.unique && len(opts.excluded) == 0 {
		if name := getUserName(a); name != "" {
			return name, nil
		}
		return "Unknown", nil
	}

	eligible := make([]randomUserChatter, 0, len(chattersResult.chatters))
	for _, chatter := range chattersResult.chatters {
		login := strings.ToLower(chatter.UserLogin)
		display := strings.ToLower(chatter.UserName)
		identity := login
		if identity == "" {
			identity = display
		}
		if identity == "" {
			continue
		}
		if _, blocked := opts.excluded[login]; blocked {
			continue
		}
		if _, blocked := opts.excluded[display]; blocked {
			continue
		}
		if opts.unique {
			if _, selected := state.Selected[identity]; selected {
				continue
			}
		}
		eligible = append(eligible, chatter)
	}
	if len(eligible) == 0 {
		return "<no eligible chatters>", nil
	}
	index := int(math.Floor(rand.Float64() * float64(len(eligible))))
	if index >= len(eligible) {
		index = len(eligible) - 1
	}
	chosen := eligible[index]
	identity := chosen.UserLogin
	if !Truthy(identity) {
		identity = chosen.UserName
	}
	state.Selected[strings.ToLower(ValueString(identity))] = struct{}{}
	if Truthy(chosen.UserName) {
		return chosen.UserName, nil
	}
	if Truthy(chosen.UserLogin) {
		return chosen.UserLogin, nil
	}
	return "Unknown", nil
}

func registerUserFunctions(r *ast.Registry, _ Adapters) error {
	functions := []struct {
		name    string
		handler ast.Handler
		meta    ast.FunctionMeta
	}{
		{
			name:    "user",
			handler: userHandler,
			meta: ast.FunctionMeta{
				Description: "Returns the username of the caller / current chatter. Optional \"ignore\" filters strip characters from that name: \"symbols\" removes every character that is not a letter, combining mark or number, \"numbers\" removes numeric characters. Both filters can be combined in any order, and the name keeps its casing. Returns \"viewer\" when the filters leave no letters or numbers.",
				Syntax:      "user [ignore [symbols] [numbers]]",
				Category:    "user",
				Examples:    []string{"user", "user ignore symbols", "user ignore numbers", "user ignore symbols numbers"},
				Keywords:    []string{"caller", "username", "who", "usuario", "nombre", "quien", "ignore", "filter", "symbols", "numbers", "filtrar", "simbolos", "numeros"},
			},
		},
		{
			name:    "touser",
			handler: touserHandler,
			meta: ast.FunctionMeta{
				Description: "Returns the target username from the first argument; falls back to the caller when no argument is given.",
				Syntax:      "touser [target]",
				Category:    "user",
				Examples:    []string{"touser", "touser $(randomuser)"},
				Keywords:    []string{"target", "argument", "objetivo", "destinatario"},
			},
		},
		{
			name:    "randomuser",
			handler: randomuserHandler,
			meta: ast.FunctionMeta{
				Description: "Returns a random chatter, excluding the channel blacklist. Use unique to avoid earlier picks in this execution, ignore followed by logins for additional exclusions, or local to replace the shared blacklist with only those exclusions. Returns a placeholder if no eligible chatter remains.",
				Syntax:      "randomuser [unique] [local] [ignore login ...]",
				Category:    "user",
				Examples:    []string{"randomuser", "randomuser unique", "randomuser unique ignore nightbot", "randomuser unique local ignore nightbot"},
				Keywords:    []string{"random chatter", "random viewer", "usuario aleatorio", "alguien random"},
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
