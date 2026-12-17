package functions

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/platform"
)

func TestFollowageHandlerMultibyteAndDurationFormatting(t *testing.T) {
	ctx := context.Background()
	clock := newTwitchTestClock(time.Date(2026, 11, 17, 20, 0, 0, 0, time.UTC))
	twitch := &twitchTestTwitch{}
	twitch.handler = func(call twitchTestCall) (platform.HelixResponse, error) {
		switch call.Path {
		case "users":
			if call.Query.Get("login") == "ñandú" {
				return twitchTestResponse(200, `{"data":[{"id":"u1","login":"ñandú","display_name":"Ñandú 😀"}]}`), nil
			}
			return twitchTestResponse(200, `{"data":[]}`), nil
		case "channels/followers":
			return twitchTestResponse(200, `{"data":[{"followed_at":"2024-11-17T15:00:00Z"}],"total":1}`), nil
		default:
			return twitchTestResponse(200, `{"data":[]}`), nil
		}
	}
	env := &platform.Env{Twitch: twitch, Clock: clock}
	astCtx := twitchTestContext("ch-ñ")
	astCtx.Streamer = &ast.StreamerData{ID: "ch-ñ", Name: "Streamer"}
	call := &ast.Call{Env: env, Context: astCtx}
	value, err := twitchFollowageHandler(ctx, call, []ast.Value{"Ñandú"})
	if err != nil {
		t.Fatal(err)
	}
	if value != "1 years, 11 months, 28 days, 5 hours" {
		t.Fatalf("followage = %#v", value)
	}
	recorded := twitch.recorded()
	if len(recorded) != 2 {
		t.Fatalf("followage calls = %+v", recorded)
	}
	if recorded[0].Path != "users" || recorded[0].Query.Get("login") != "ñandú" || recorded[0].Auth.Kind != platform.TwitchAuthApp {
		t.Fatalf("user lookup = %+v", recorded[0])
	}
	if recorded[1].Path != "channels/followers" || recorded[1].Method != http.MethodGet ||
		recorded[1].Query.Get("broadcaster_id") != "ch-ñ" || recorded[1].Query.Get("user_id") != "u1" ||
		recorded[1].Auth.Kind != platform.TwitchAuthStreamer || recorded[1].Auth.ChannelID != "ch-ñ" {
		t.Fatalf("followers call = %+v", recorded[1])
	}
}

func TestFollowageFallbacksAndProviderErrors(t *testing.T) {
	ctx := context.Background()
	clock := newTwitchTestClock(time.Date(2026, 11, 17, 20, 0, 0, 0, time.UTC))
	twitch := &twitchTestTwitch{}
	twitch.handler = func(call twitchTestCall) (platform.HelixResponse, error) {
		switch call.Path {
		case "users":
			return twitchTestResponse(200, `{"data":[{"id":"u1","login":"eventuser"}]}`), nil
		case "channels/followers":
			return twitchTestResponse(200, `{"data":[{"followed_at":"2026-11-17T17:30:00Z"}]}`), nil
		default:
			return twitchTestResponse(200, `{"data":[]}`), nil
		}
	}
	env := &platform.Env{Twitch: twitch, Clock: clock}
	astCtx := twitchTestContext("ch")
	astCtx.Streamer = &ast.StreamerData{ID: "ch", Name: "Streamer"}
	astCtx.EventData = map[string]any{"chatter_user_name": "EventUser"}
	call := &ast.Call{Env: env, Context: astCtx}
	value, _ := twitchFollowageHandler(ctx, call, nil)
	if value != "2 hours" {
		t.Fatalf("half-day followage = %#v", value)
	}
	if twitch.recorded()[0].Query.Get("login") != "eventuser" {
		t.Fatalf("event user login = %q", twitch.recorded()[0].Query.Get("login"))
	}

	// Extra-context user fallback and argument-taking precedence.
	twitch.calls = nil
	astCtx.EventData = nil
	astCtx.ExtraContext = map[string]any{"userLogin": "ExtraLogin"}
	value, _ = twitchFollowageHandler(ctx, call, nil)
	if value != "2 hours" || twitch.recorded()[0].Query.Get("login") != "extralogin" {
		t.Fatalf("extra fallback = %#v login=%q", value, twitch.recorded()[0].Query.Get("login"))
	}
	twitch.calls = nil
	astCtx.Argument = "ArgUser"
	value, _ = twitchFollowageHandler(ctx, call, []ast.Value{"FirstArg"})
	if value != "2 hours" || twitch.recorded()[0].Query.Get("login") != "firstarg" {
		t.Fatalf("argument precedence = %#v login=%q", value, twitch.recorded()[0].Query.Get("login"))
	}

	// No user at all returns empty without calls.
	twitch.calls = nil
	emptyCtx := twitchTestContext("ch")
	emptyCtx.Streamer = &ast.StreamerData{ID: "ch", Name: "Streamer"}
	emptyCall := &ast.Call{Env: env, Context: emptyCtx}
	if value, _ := twitchFollowageHandler(ctx, emptyCall, nil); value != "" || len(twitch.recorded()) != 0 {
		t.Fatalf("no user followage = %#v calls=%d", value, len(twitch.recorded()))
	}

	// Missing streamer account after user lookup returns empty before followers.
	twitch.calls = nil
	noStreamerCtx := twitchTestContext("ch")
	noStreamerCtx.Argument = "User"
	noStreamerCall := &ast.Call{Env: env, Context: noStreamerCtx}
	if value, _ := twitchFollowageHandler(ctx, noStreamerCall, nil); value != "" {
		t.Fatalf("missing streamer followage = %#v", value)
	}
	recorded := twitch.recorded()
	if len(recorded) != 1 || recorded[0].Path != "users" {
		t.Fatalf("missing streamer calls = %+v", recorded)
	}

	// Provider errors and malformed payloads return empty.
	for _, body := range []string{
		`{"error":"Forbidden","message":"Denied","status":403}`,
		`{"data":[]}`,
		`{"data":[{"followed_at":"not-a-date"}]}`,
		`not json`,
	} {
		twitch.calls = nil
		twitch.handler = func(call twitchTestCall) (platform.HelixResponse, error) {
			if call.Path == "users" {
				return twitchTestResponse(200, `{"data":[{"id":"u1","login":"eventuser"}]}`), nil
			}
			return twitchTestResponse(200, body), nil
		}
		value, _ := twitchFollowageHandler(ctx, call, nil)
		if value != "" {
			t.Fatalf("provider failure %q => %#v", body, value)
		}
	}

	// User lookup error returns empty without querying followers.
	twitch.calls = nil
	twitch.handler = func(call twitchTestCall) (platform.HelixResponse, error) {
		if call.Path == "users" {
			return twitchTestResponse(503, `{"error":"Unavailable","message":"Denied"}`), nil
		}
		return twitchTestResponse(200, `{"data":[{"followed_at":"2026-11-17T17:30:00Z"}]}`), nil
	}
	if value, _ := twitchFollowageHandler(ctx, call, nil); value != "" || len(twitch.recorded()) != 1 || !strings.Contains(twitch.recorded()[0].Path, "users") {
		t.Fatalf("user failure = %#v calls=%+v", value, twitch.recorded())
	}
}
