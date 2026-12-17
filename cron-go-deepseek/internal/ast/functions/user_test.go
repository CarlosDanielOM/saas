package functions

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"dimacron/internal/ast"
	twitchint "dimacron/internal/integrations/twitch"
	"dimacron/internal/platform"
)

type userFakeTwitch struct {
	calls   int
	auth    platform.TwitchAuth
	method  string
	path    string
	query   url.Values
	body    any
	status  int
	payload []byte
	err     error
}

func (f *userFakeTwitch) Helix(_ context.Context, auth platform.TwitchAuth, method, path string, query url.Values, body any) (platform.HelixResponse, error) {
	f.calls++
	f.auth = auth
	f.method = method
	f.path = path
	f.query = query
	f.body = body
	if f.err != nil {
		return platform.HelixResponse{}, f.err
	}
	status := f.status
	if status == 0 {
		status = 200
	}
	return platform.HelixResponse{Status: status, Header: http.Header{}, Body: f.payload}, nil
}

func userTestCall(t *testing.T, twitch *userFakeTwitch, extra ...string) *ast.Call {
	t.Helper()
	env := &platform.Env{Twitch: twitch}
	ctx := ast.NewContext()
	ctx.BroadcasterID = "channel"
	if len(extra) > 0 {
		ctx.UserDisplayName = extra[0]
	}
	return &ast.Call{Env: env, Context: ctx}
}

func TestUserAndTouserHandlers(t *testing.T) {
	ctx := context.Background()

	c := ast.NewContext()
	call := &ast.Call{Context: c}
	c.EventData = map[string]any{"chatter_user_name": "CDOM201", "chatter_user_login": "cdom_login"}
	value, err := userHandler(ctx, call, nil)
	if err != nil || value != "CDOM201" {
		t.Fatalf("user event display = %#v, %v", value, err)
	}
	c.EventData = map[string]any{"chatter_user_login": "cdom_login"}
	value, _ = userHandler(ctx, call, nil)
	if value != "cdom_login" {
		t.Fatalf("user event login = %#v", value)
	}
	c.EventData = nil
	c.ExtraContext = map[string]any{"userName": "extra_user_name", "userLogin": "extra_user_login"}
	value, _ = userHandler(ctx, call, nil)
	if value != "extra_user_name" {
		t.Fatalf("user extra name = %#v", value)
	}
	c.ExtraContext = map[string]any{"userLogin": "extra_user_login"}
	value, _ = userHandler(ctx, call, nil)
	if value != "extra_user_login" {
		t.Fatalf("user extra login = %#v", value)
	}
	c.ExtraContext = nil
	c.UserDisplayName = "display_name"
	c.UserLogin = "context_login"
	value, _ = userHandler(ctx, call, nil)
	if value != "display_name" {
		t.Fatalf("user display fallback = %#v", value)
	}
	c.UserDisplayName = ""
	value, _ = userHandler(ctx, call, nil)
	if value != "context_login" {
		t.Fatalf("user login fallback = %#v", value)
	}
	c.UserLogin = ""
	value, _ = userHandler(ctx, call, nil)
	if value != "" {
		t.Fatalf("user empty = %#v", value)
	}

	// touser uses the first truthy arg or ctx.Argument, escaping AST sigils.
	c2 := ast.NewContext()
	c2.UserDisplayName = "Viewer"
	call2 := &ast.Call{Context: c2}
	value, _ = touserHandler(ctx, call2, []ast.Value{"the_mighty_$kill%*"})
	if value != `the_mighty_\$kill\%\*` {
		t.Fatalf("touser arg = %#v", value)
	}
	c2.Argument = "Alice_$"
	value, _ = touserHandler(ctx, call2, nil)
	if value != `Alice_\$` {
		t.Fatalf("touser argument fallback = %#v", value)
	}
	c2.Argument = ""
	value, _ = touserHandler(ctx, call2, nil)
	if value != "Viewer" {
		t.Fatalf("touser display fallback = %#v", value)
	}
}

func TestUserIgnoreFilters(t *testing.T) {
	cases := []struct {
		name    string
		args    []ast.Value
		chatter string
		want    string
	}{
		{"raw", nil, "the_mighty_$kill201", "the_mighty_$kill201"},
		{"symbols numbers", []ast.Value{"ignore", "symbols", "numbers"}, "cdom201", "cdom"},
		{"numbers symbols", []ast.Value{"ignore", "numbers", "symbols"}, "the_mighty_$kill201", "themightykill"},
		{"quoted flatten", []ast.Value{"ignore symbols numbers"}, "cdom201", "cdom"},
		{"symbols digits", []ast.Value{"ignore", "symbols"}, "the_mighty_$kill201", "themightykill201"},
		{"symbols emoji", []ast.Value{"ignore", "symbols"}, "a_b c!d😀", "abcd"},
		{"numbers", []ast.Value{"ignore", "numbers"}, "the_mighty_$kill201", "the_mighty_$kill"},
		{"arabic digits", []ast.Value{"ignore", "numbers"}, "cdom٢٣٤", "cdom"},
		{"roman numeral", []ast.Value{"ignore", "numbers"}, "cdomⅫ", "cdom"},
		{"case preserved unicode", []ast.Value{"ignore", "symbols", "numbers"}, "CDOM_201", "CDOM"},
		{"accents", []ast.Value{"ignore", "symbols", "numbers"}, "José_Álvares", "JoséÁlvares"},
		{"combining mark", []ast.Value{"ignore", "symbols", "numbers"}, "Jose\u0301_Á", "Jose\u0301Á"},
		{"upper filter names", []ast.Value{"IGNORE", "SYMBOLS", "NUMBERS"}, "cdom201", "cdom"},
		{"only numbers", []ast.Value{"ignore", "numbers"}, "201", "viewer"},
		{"only symbols", []ast.Value{"ignore", "symbols"}, "!!!", "viewer"},
		{"all filtered", []ast.Value{"ignore", "symbols", "numbers"}, "123_!!!", "viewer"},
		{"missing option", []ast.Value{"ignore"}, "cdom201", "cdom201"},
		{"unknown option", []ast.Value{"ignore", "emojis"}, "cdom201", "cdom201"},
		{"mixed unknown", []ast.Value{"ignore", "symbols", "emojis"}, "cdom201", "cdom201"},
		{"constructor", []ast.Value{"ignore", "constructor"}, "constructor_name", "constructor_name"},
		{"proto", []ast.Value{"ignore", "__proto__"}, "cdom201", "cdom201"},
		{"no ignore", []ast.Value{"symbols", "numbers"}, "cdom201", "cdom201"},
		{"other args", []ast.Value{"cdom201"}, "cdom201", "cdom201"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := ast.NewContext()
			c.EventData = map[string]any{"chatter_user_name": tc.chatter}
			call := &ast.Call{Context: c}
			value, err := userHandler(context.Background(), call, tc.args)
			if err != nil || value != tc.want {
				t.Fatalf("user %v = %#v, %v; want %q", tc.args, value, err, tc.want)
			}
		})
	}

	// A single quoted argument containing multiple filters is flattened.
	plan := parseUserNameFilter([]ast.Value{"ignore symbols numbers"})
	if plan == nil || !plan.removeSymbols || !plan.removeNumbers {
		t.Fatalf("parseUserNameFilter quoted = %+v", plan)
	}
	if plan := parseUserNameFilter([]ast.Value{"ignore"}); plan != nil {
		t.Fatalf("parseUserNameFilter missing options = %+v", plan)
	}
}

func TestRandomUserOptionsParsing(t *testing.T) {
	opts := parseRandomUserOptions([]ast.Value{"unique", "local", "ignore", "@NightBot,ALICE"})
	if !opts.unique || !opts.local {
		t.Fatalf("options = %+v", opts)
	}
	if _, ok := opts.excluded["nightbot"]; !ok {
		t.Fatalf("excluded missing nightbot: %#v", opts.excluded)
	}
	if _, ok := opts.excluded["alice"]; !ok {
		t.Fatalf("excluded missing comma-split alice: %#v", opts.excluded)
	}
	// Options after ignore are exclusion names, matching baseline slicing.
	opts2 := parseRandomUserOptions([]ast.Value{"ignore", "bob", "unique"})
	if opts2.unique {
		t.Fatalf("unique after ignore should not be an option: %+v", opts2)
	}
	if _, ok := opts2.excluded["unique"]; !ok {
		t.Fatalf("unique after ignore should be excluded name: %#v", opts2.excluded)
	}
}

func TestRandomUserSharedBlacklistAndLocal(t *testing.T) {
	ctx := context.Background()
	payload := []byte(`{"data":[{"user_id":"1","user_login":"nightbot","user_name":"Nightbot"},{"user_id":"2","user_login":"alice","user_name":"Alice"}]}`)

	c := ast.NewContext()
	c.BroadcasterID = "channel"
	c.RandomUserState = &ast.RandomUserState{
		Selected:       map[string]struct{}{},
		Blacklist:      []string{"nightbot"},
		BlacklistReady: true,
	}
	twitch := &userFakeTwitch{payload: payload}
	call := &ast.Call{Env: &platform.Env{Twitch: twitch}, Context: c}
	value, err := randomuserHandler(ctx, call, nil)
	if err != nil || value != "Alice" {
		t.Fatalf("randomuser shared blacklist = %#v, %v", value, err)
	}
	// local ignores the cached shared blacklist, leaving Nightbot eligible.
	value, err = randomuserHandler(ctx, call, []ast.Value{"local"})
	if err != nil || (value != "Alice" && value != "Nightbot") {
		t.Fatalf("randomuser local = %#v, %v", value, err)
	}
	// Inline exclusions are matched case-insensitively.
	c.RandomUserState.Selected = map[string]struct{}{}
	c.RandomUserState.Blacklist = []string{}
	value, err = randomuserHandler(ctx, call, []ast.Value{"ignore", "@ALICE"})
	if err != nil || value != "Nightbot" {
		t.Fatalf("randomuser inline ignore = %#v, %v", value, err)
	}

	// Helix request contract: bot moderator auth with fixed moderator_id.
	if twitch.calls == 0 {
		t.Fatal("no Twitch calls recorded")
	}
	if twitch.auth.Kind != platform.TwitchAuthModerator {
		t.Fatalf("auth = %+v", twitch.auth)
	}
	if twitch.method != "GET" || twitch.path != "chat/chatters" {
		t.Fatalf("request = %s %s", twitch.method, twitch.path)
	}
	if twitch.query.Get("broadcaster_id") != "channel" || twitch.query.Get("moderator_id") != "698614112" {
		t.Fatalf("query = %v", twitch.query)
	}
	if twitch.body != nil {
		t.Fatalf("body = %#v, want nil", twitch.body)
	}
}

func TestRandomUserUniqueAndErrorPaths(t *testing.T) {
	ctx := context.Background()
	payload := []byte(`{"data":[{"user_id":"1","user_login":"alice","user_name":"Alice"},{"user_id":"2","user_login":"bob","user_name":"Bob"}]}`)
	c := ast.NewContext()
	c.BroadcasterID = "channel"
	c.RandomUserState = &ast.RandomUserState{Selected: map[string]struct{}{}, BlacklistReady: true}
	twitch := &userFakeTwitch{payload: payload}
	call := &ast.Call{Env: &platform.Env{Twitch: twitch}, Context: c}
	picks := map[string]bool{}
	for i := 0; i < 2; i++ {
		value, err := randomuserHandler(ctx, call, []ast.Value{"unique", "local"})
		if err != nil {
			t.Fatalf("randomuser unique error: %v", err)
		}
		name := ValueString(value)
		if name != "Alice" && name != "Bob" {
			t.Fatalf("randomuser unique pick = %q", name)
		}
		if picks[name] {
			t.Fatalf("randomuser unique repeated %q", name)
		}
		picks[name] = true
	}
	value, err := randomuserHandler(ctx, call, []ast.Value{"unique", "local"})
	if err != nil || value != "<no eligible chatters>" {
		t.Fatalf("randomuser exhausted = %#v, %v", value, err)
	}

	// Empty chatter list with no constraints falls back to the caller.
	c2 := ast.NewContext()
	c2.BroadcasterID = "channel"
	c2.EventData = map[string]any{"chatter_user_name": "Viewer"}
	c2.RandomUserState = &ast.RandomUserState{Selected: map[string]struct{}{}, BlacklistReady: true}
	emptyTwitch := &userFakeTwitch{payload: []byte(`{"data":[]}`)}
	call2 := &ast.Call{Env: &platform.Env{Twitch: emptyTwitch}, Context: c2}
	value, err = randomuserHandler(ctx, call2, nil)
	if err != nil || value != "Viewer" {
		t.Fatalf("randomuser empty fallback = %#v, %v", value, err)
	}
	value, err = randomuserHandler(ctx, call2, []ast.Value{"unique"})
	if err != nil || value != "<no eligible chatters>" {
		t.Fatalf("randomuser empty unique = %#v, %v", value, err)
	}

	// Shared blacklist load failure is cached; local still works.
	c3 := ast.NewContext()
	c3.BroadcasterID = "channel"
	c3.RandomUserState = &ast.RandomUserState{Selected: map[string]struct{}{}}
	call3 := &ast.Call{Env: &platform.Env{Twitch: twitch}, Context: c3}
	// Env.Mongo is nil: loading the blacklist fails.
	value, err = randomuserHandler(ctx, call3, nil)
	if err != nil || value != "<unable to load randomuser blacklist>" {
		t.Fatalf("randomuser blacklist failure = %#v, %v", value, err)
	}
	if !c3.RandomUserState.BlacklistReady || c3.RandomUserState.BlacklistErr == nil {
		t.Fatalf("blacklist failure not cached: %+v", c3.RandomUserState)
	}
	value, err = randomuserHandler(ctx, call3, []ast.Value{"local"})
	if err != nil || (value != "Alice" && value != "Bob") {
		t.Fatalf("randomuser local after blacklist failure = %#v, %v", value, err)
	}

	// Helix error response returns its message.
	errTwitch := &userFakeTwitch{payload: []byte(`{"error":"Unauthorized","status":401,"message":"lookup failed"}`)}
	callErr := &ast.Call{Env: &platform.Env{Twitch: errTwitch}, Context: c3}
	value, err = randomuserHandler(ctx, callErr, []ast.Value{"local"})
	if err != nil || value != "lookup failed" {
		t.Fatalf("randomuser helix error = %#v, %v", value, err)
	}
	// Invalid JSON logs and returns the generic internal error.
	badTwitch := &userFakeTwitch{payload: []byte(`not json`)}
	callBad := &ast.Call{Env: &platform.Env{Twitch: badTwitch}, Context: c3}
	value, err = randomuserHandler(ctx, callBad, []ast.Value{"local"})
	if err != nil || value != "Internal server error" {
		t.Fatalf("randomuser invalid json = %#v, %v", value, err)
	}
	// Transport error returns the generic internal error.
	ioTwitch := &userFakeTwitch{err: errors.New("network down")}
	callIO := &ast.Call{Env: &platform.Env{Twitch: ioTwitch}, Context: c3}
	value, err = randomuserHandler(ctx, callIO, []ast.Value{"local"})
	if err != nil || value != "Internal server error" {
		t.Fatalf("randomuser transport error = %#v, %v", value, err)
	}
	// Missing bot authorization preserves the baseline Twitch message.
	authTwitch := &userFakeTwitch{err: &twitchint.AuthError{Kind: platform.TwitchAuthBot, Status: 403, Message: "Bot's account does not have the permissions required"}}
	callAuth := &ast.Call{Env: &platform.Env{Twitch: authTwitch}, Context: c3}
	value, err = randomuserHandler(ctx, callAuth, []ast.Value{"local"})
	if err != nil || value != "Bot's account does not have the permissions required" {
		t.Fatalf("randomuser auth error = %#v, %v", value, err)
	}
}

func TestGetChattersErrorPayloadAndEmptyBody(t *testing.T) {
	ctx := context.Background()
	twitch := &userFakeTwitch{payload: []byte(`{"error":"Unauthorized","status":401,"message":"lookup failed"}`)}
	result := getChattersForChannel(ctx, &platform.Env{Twitch: twitch}, "channel")
	if !result.err || result.message != "lookup failed" {
		t.Fatalf("getChatters error = %+v", result)
	}
	success := getChattersForChannel(ctx, &platform.Env{Twitch: &userFakeTwitch{payload: []byte(`{"data":[]}`)}}, "channel")
	if success.err || success.message != "Success" || len(success.chatters) != 0 {
		t.Fatalf("getChatters success = %+v", success)
	}
	if strings.Contains(result.message, "{") {
		t.Fatal("unexpected raw payload leak")
	}
}

func TestUserRegistrationMetadata(t *testing.T) {
	registry := ast.NewRegistry()
	if err := registerUserFunctions(registry, Adapters{}); err != nil {
		t.Fatalf("registerUserFunctions: %v", err)
	}
	meta, ok := registry.GetMetadata("user")
	if !ok || meta.Category != "user" {
		t.Fatalf("user metadata = %+v, %v", meta, ok)
	}
	if !strings.Contains(meta.Syntax, "ignore") || !strings.Contains(meta.Description, "symbols") || !strings.Contains(meta.Description, "numbers") {
		t.Fatalf("user metadata missing ignore docs: %+v", meta)
	}
	for _, name := range []string{"touser", "randomuser"} {
		if _, ok := registry.GetMetadata(name); !ok {
			t.Fatalf("missing metadata for %s", name)
		}
	}
}
