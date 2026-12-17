package functions

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"dimacron/internal/ast"
	twitchint "dimacron/internal/integrations/twitch"
	"dimacron/internal/platform"
)

type chatTestTwitchCall struct {
	auth   platform.TwitchAuth
	method string
	path   string
	query  url.Values
	body   any
}

type chatTestTwitch struct {
	calls      []chatTestTwitchCall
	handler    func(chatTestTwitchCall) (platform.HelixResponse, error)
	token      string
	tokenErr   error
	account    *twitchint.Account
	accountErr error
}

func (f *chatTestTwitch) Helix(_ context.Context, auth platform.TwitchAuth, method, path string, query url.Values, body any) (platform.HelixResponse, error) {
	call := chatTestTwitchCall{auth: auth, method: method, path: path, query: query, body: body}
	f.calls = append(f.calls, call)
	if f.handler != nil {
		return f.handler(call)
	}
	return platform.HelixResponse{Status: http.StatusOK, Body: []byte(`{}`)}, nil
}

func (f *chatTestTwitch) GetAccountTokenByID(context.Context, string, string, string) (string, error) {
	return f.token, f.tokenErr
}

func (f *chatTestTwitch) GetTwitchAccountByID(context.Context, string) (*twitchint.Account, error) {
	return f.account, f.accountErr
}

func chatTestCall(env *platform.Env, channelID string) *ast.Call {
	callContext := ast.NewContext()
	callContext.BroadcasterID = channelID
	return &ast.Call{Env: env, Context: callContext}
}

func chatTestJSONBody(t *testing.T, body any) map[string]any {
	t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatalf("unmarshal body: %v", err)
	}
	return decoded
}

func TestChatAnnounceHandler(t *testing.T) {
	ctx := context.Background()
	twitch := &chatTestTwitch{handler: func(call chatTestTwitchCall) (platform.HelixResponse, error) {
		return platform.HelixResponse{Status: http.StatusNoContent}, nil
	}}
	env := &platform.Env{Twitch: twitch, Vars: platform.MapVars{}}
	call := chatTestCall(env, "chan")
	value, err := chatAnnounceHandler(ctx, call, []ast.Value{"purple", "Hola ñandú 😀"})
	if err != nil || value != "" {
		t.Fatalf("announce = %#v, %v", value, err)
	}
	if len(twitch.calls) != 1 {
		t.Fatalf("calls = %d", len(twitch.calls))
	}
	request := twitch.calls[0]
	if request.auth.Kind != platform.TwitchAuthModerator || request.method != http.MethodPost || request.path != "chat/announcements" {
		t.Fatalf("request = %+v", request)
	}
	if request.query.Get("broadcaster_id") != "chan" || request.query.Get("moderator_id") != chatBotAccountID {
		t.Fatalf("query = %v", request.query)
	}
	body := chatTestJSONBody(t, request.body)
	if body["message"] != "Hola ñandú 😀" || body["color"] != "purple" {
		t.Fatalf("body = %#v", body)
	}

	// Default color and internal spacing are preserved.
	value, err = chatAnnounceHandler(ctx, call, []ast.Value{"Hello  everyone!"})
	if err != nil || value != "" {
		t.Fatalf("default announce = %#v, %v", value, err)
	}
	body = chatTestJSONBody(t, twitch.calls[1].body)
	if body["message"] != "Hello  everyone!" || body["color"] != "primary" {
		t.Fatalf("default body = %#v", body)
	}

	// A failed announcement returns the original message.
	twitch.handler = func(chatTestTwitchCall) (platform.HelixResponse, error) {
		return platform.HelixResponse{Status: http.StatusForbidden, Body: []byte(`{"error":"Forbidden","message":"Fixture denied"}`)}, nil
	}
	value, err = chatAnnounceHandler(ctx, call, []ast.Value{"blue", "Keep me"})
	if err != nil || value != "Keep me" {
		t.Fatalf("failed announce = %#v, %v", value, err)
	}
	value, err = chatAnnounceHandler(ctx, call, []ast.Value{"announcement", "blue", "Keep me"})
	if err != nil || value != "announcement blue Keep me" {
		t.Fatalf("failed announce with non-color first word = %#v, %v", value, err)
	}
	twitch.handler = func(chatTestTwitchCall) (platform.HelixResponse, error) {
		return platform.HelixResponse{}, errors.New("network down")
	}
	value, err = chatAnnounceHandler(ctx, call, []ast.Value{"Keep on error"})
	if err != nil || value != "Keep on error" {
		t.Fatalf("transport failure announce = %#v, %v", value, err)
	}

	// Empty/oversized messages are validated before any send. Length is UTF-8 rune-based.
	twitch.handler = func(chatTestTwitchCall) (platform.HelixResponse, error) {
		return platform.HelixResponse{Status: http.StatusNoContent}, nil
	}
	before := len(twitch.calls)
	for _, source := range []string{"", "purple"} {
		args := []ast.Value{}
		if source != "" {
			args = []ast.Value{source}
		}
		value, err = chatAnnounceHandler(ctx, call, args)
		if err != nil || !strings.HasPrefix(ValueString(value), "Usage: $(announce") {
			t.Fatalf("announce %q = %#v, %v", source, value, err)
		}
	}
	value, _ = chatAnnounceHandler(ctx, call, []ast.Value{strings.Repeat("ñ", 501)})
	if value != "announce: message must be at most 500 characters" {
		t.Fatalf("oversized announce = %#v", value)
	}
	value, _ = chatAnnounceHandler(ctx, call, []ast.Value{strings.Repeat("ñ", 500)})
	if value != "" {
		t.Fatalf("500-rune announce = %#v", value)
	}
	if len(twitch.calls) != before+1 {
		t.Fatalf("validation made sends: %d -> %d", before, len(twitch.calls))
	}
}

func TestChatShoutoutHandler(t *testing.T) {
	ctx := context.Background()
	twitch := &chatTestTwitch{handler: func(call chatTestTwitchCall) (platform.HelixResponse, error) {
		switch call.path {
		case "users":
			if call.query.Get("login") == "alice" {
				return platform.HelixResponse{Status: http.StatusOK, Body: []byte(`{"data":[{"id":"42","login":"alice","display_name":"Alice"}]}`)}, nil
			}
			return platform.HelixResponse{Status: http.StatusOK, Body: []byte(`{"data":[]}`)}, nil
		case "chat/shoutouts":
			return platform.HelixResponse{Status: http.StatusNoContent}, nil
		default:
			return platform.HelixResponse{Status: http.StatusNotFound}, nil
		}
	}}
	env := &platform.Env{Twitch: twitch, Vars: platform.MapVars{}}
	call := chatTestCall(env, "chan")
	value, err := chatShoutoutHandler(ctx, call, []ast.Value{"@Alice"})
	if err != nil || value != "" {
		t.Fatalf("shoutout = %#v, %v", value, err)
	}
	if len(twitch.calls) != 2 {
		t.Fatalf("calls = %d", len(twitch.calls))
	}
	if twitch.calls[0].auth.Kind != platform.TwitchAuthApp || twitch.calls[0].method != http.MethodGet ||
		twitch.calls[0].path != "users" || twitch.calls[0].query.Get("login") != "alice" {
		t.Fatalf("lookup call = %+v", twitch.calls[0])
	}
	shout := twitch.calls[1]
	if shout.auth.Kind != platform.TwitchAuthModerator || shout.method != http.MethodPost || shout.path != "chat/shoutouts" {
		t.Fatalf("shoutout call = %+v", shout)
	}
	if shout.query.Get("from_broadcaster_id") != "chan" || shout.query.Get("to_broadcaster_id") != "42" || shout.query.Get("moderator_id") != chatBotAccountID {
		t.Fatalf("shoutout query = %v", shout.query)
	}

	// Same context reuses the cached login target.
	value, _ = chatShoutoutHandler(ctx, call, []ast.Value{"alice"})
	if value != "" || len(twitch.calls) != 3 || twitch.calls[2].path != "chat/shoutouts" {
		t.Fatalf("cached shoutout calls = %d, %#v", len(twitch.calls), value)
	}

	// Invalid targets and missing users do nothing and never call the native endpoint.
	for _, arg := range []string{"", "@", "not valid", "unknown"} {
		before := len(twitch.calls)
		value, err = chatShoutoutHandler(ctx, call, []ast.Value{arg})
		if err != nil || value != "" {
			t.Fatalf("shoutout %q = %#v, %v", arg, value, err)
		}
		for _, recorded := range twitch.calls[before:] {
			if recorded.path == "chat/shoutouts" {
				t.Fatalf("invalid target %q sent shoutout", arg)
			}
		}
	}

	// Bot credential failures keep the baseline 403 permission result.
	twitch.handler = func(chatTestTwitchCall) (platform.HelixResponse, error) {
		return platform.HelixResponse{}, &twitchint.AuthError{
			Kind:    platform.TwitchAuthBot,
			Status:  403,
			Message: "Bot's account does not have the permissions required",
		}
	}
	result := chatSendShoutout(ctx, env, "chan", "42")
	if !result.Error || result.Status != 403 || result.Type != "error" ||
		result.Message != "Bot's account does not have the permissions required" {
		t.Fatalf("shoutout auth failure = %+v", result)
	}
}

func TestChatSendHandlerAndBotActivity(t *testing.T) {
	ctx := context.Background()
	var mode string
	twitch := &chatTestTwitch{handler: func(chatTestTwitchCall) (platform.HelixResponse, error) {
		switch mode {
		case "ok":
			return platform.HelixResponse{Status: http.StatusOK, Body: []byte(`{"data":[{"is_sent":true,"message_id":"tw-1"}]}`)}, nil
		case "held":
			return platform.HelixResponse{Status: http.StatusOK, Body: []byte(`{"data":[{"is_sent":false,"message_id":"tw-3","drop_reason":{"message":"Held by AutoMod"}}]}`)}, nil
		case "rejected":
			return platform.HelixResponse{Status: http.StatusForbidden, Body: []byte(`{"error":"Forbidden","message":"The sender is banned"}`)}, nil
		case "invalid":
			return platform.HelixResponse{Status: http.StatusInternalServerError, Body: []byte(`not json`)}, nil
		case "auth":
			return platform.HelixResponse{}, &twitchint.AuthError{Kind: platform.TwitchAuthApp, Status: 500, Message: "Failed to get Twitch app token"}
		default:
			return platform.HelixResponse{}, errors.New("network down")
		}
	}}
	env := &platform.Env{Twitch: twitch, Vars: platform.MapVars{}}
	call := chatTestCall(env, "100")

	mode = "ok"
	value, err := chatChatSendHandler(ctx, call, []ast.Value{"Hola ñandú 😀"})
	if err != nil || value != "" {
		t.Fatalf("chat.send = %#v, %v", value, err)
	}
	request := twitch.calls[0]
	if request.auth.Kind != platform.TwitchAuthApp || request.method != http.MethodPost || request.path != "chat/messages" {
		t.Fatalf("chat.send request = %+v", request)
	}
	body := chatTestJSONBody(t, request.body)
	if body["broadcaster_id"] != "100" || body["sender_id"] != chatBotAccountID ||
		body["message"] != "Hola ñandú 😀" || body["for_source_only"] != true {
		t.Fatalf("chat.send body = %#v", body)
	}

	mode = "held"
	value, _ = chatChatSendHandler(ctx, call, []ast.Value{"risky"})
	if value != "chat.send: Message held for moderation review by Twitch" {
		t.Fatalf("held = %#v", value)
	}
	mode = "rejected"
	value, _ = chatChatSendHandler(ctx, call, []ast.Value{"hello"})
	if value != "chat.send: The sender is banned" {
		t.Fatalf("rejected = %#v", value)
	}
	mode = "invalid"
	value, _ = chatChatSendHandler(ctx, call, []ast.Value{"hello"})
	if value != "chat.send: Error sending Twitch chat message" {
		t.Fatalf("invalid = %#v", value)
	}
	mode = "auth"
	value, _ = chatChatSendHandler(ctx, call, []ast.Value{"hello"})
	if value != "chat.send: Failed to get Twitch app token" {
		t.Fatalf("auth = %#v", value)
	}
	mode = "network"
	value, _ = chatChatSendHandler(ctx, call, []ast.Value{"hello"})
	if value != "chat.send: Error sending Twitch chat message" {
		t.Fatalf("network = %#v", value)
	}
	before := len(twitch.calls)
	value, _ = chatChatSendHandler(ctx, call, []ast.Value{"   "})
	if value != "" || len(twitch.calls) != before {
		t.Fatalf("blank chat.send = %#v calls=%d", value, len(twitch.calls))
	}
	value, _ = chatChatSendHandler(ctx, call, nil)
	if value != "" {
		t.Fatalf("missing arg chat.send = %#v", value)
	}

	sent := chatBotMessageActivity("100", "hola ñ", chatSendResult{Outcome: "sent", MessageID: "tw-1", DurationMs: 12}, platform.Now(env))
	if sent.Kind != "bot_message" || sent.Name != "bot" || sent.Outcome != "ok" || sent.Ref != "tw-1" ||
		sent.Text != "hola ñ" || sent.DurationMs != 12 || sent.Data["origin"] != "bot" || sent.Data["messageId"] != "tw-1" {
		t.Fatalf("sent activity = %+v", sent)
	}
	held := chatBotMessageActivity("100", "risky", chatSendResult{Outcome: "held", MessageID: "tw-3", TwitchMessage: "Held by AutoMod", HTTPStatus: 200}, platform.Now(env))
	if held.Outcome != "blocked" || held.Reason != "held_for_moderation" || held.Data["twitchMessage"] != "Held by AutoMod" {
		t.Fatalf("held activity = %+v", held)
	}
	rejected := chatBotMessageActivity("100", "hello", chatSendResult{Outcome: "rejected", HTTPStatus: 403, TwitchMessage: "denied"}, platform.Now(env))
	if rejected.Outcome != "failed" || rejected.Reason != "twitch_rejected" || rejected.Data["httpStatus"] != 403 {
		t.Fatalf("rejected activity = %+v", rejected)
	}
}
