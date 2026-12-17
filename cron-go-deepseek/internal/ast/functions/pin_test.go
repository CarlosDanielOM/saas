package functions

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"dimacron/internal/ast"
	twitchint "dimacron/internal/integrations/twitch"
	"dimacron/internal/platform"
)

func TestPinArgumentParsingAndValidation(t *testing.T) {
	duration, message := pinParseArguments(nil, " 300 Rules: be kind ")
	if duration == nil || *duration != 300 || message != "Rules: be kind" {
		t.Fatalf("pinParseArguments fallback duration = %v, %q", duration, message)
	}
	duration, message = pinParseArguments([]ast.Value{"300", "Rules:", "be", "kind"}, "")
	if duration == nil || *duration != 300 || message != "Rules: be kind" {
		t.Fatalf("pinParseArguments args = %v, %q", duration, message)
	}
	duration, message = pinParseArguments([]ast.Value{"Giveaway", "ends", "at", "9pm"}, "")
	if duration != nil || message != "Giveaway ends at 9pm" {
		t.Fatalf("pinParseArguments message = %v, %q", duration, message)
	}
	cases := []struct {
		raw      string
		duration int64
		message  string
	}{
		{"29 too short", 0, "29 too short"},
		{"30 ok", 30, "ok"},
		{"1800 ok", 1800, "ok"},
		{"1801 long", 0, "1801 long"},
		{"300abc tail", 300, "tail"},
		{"ñandú mensaje", 0, "ñandú mensaje"},
		{"  600   hola   mundo  ", 600, "hola mundo"},
	}
	for _, tc := range cases {
		gotDuration, gotMessage := pinParseArguments(nil, tc.raw)
		if tc.duration == 0 {
			if gotDuration != nil || gotMessage != tc.message {
				t.Fatalf("pinParseArguments(%q) = %v, %q; want nil, %q", tc.raw, gotDuration, gotMessage, tc.message)
			}
			continue
		}
		if gotDuration == nil || *gotDuration != tc.duration || gotMessage != tc.message {
			t.Fatalf("pinParseArguments(%q) = %v, %q; want %d, %q", tc.raw, gotDuration, gotMessage, tc.duration, tc.message)
		}
	}
	duration, message = pinParseArguments(nil, "")
	if duration != nil || message != "" {
		t.Fatalf("pinParseArguments empty = %v, %q", duration, message)
	}

	if validation := pinValidateDuration(nil); validation != nil {
		t.Fatalf("pinValidateDuration nil = %+v", validation)
	}
	for _, value := range []int64{29, 1801} {
		v := value
		validation := pinValidateDuration(&v)
		if validation == nil || !validation.Error || validation.Status != 400 || validation.Type != "validation_error" ||
			validation.Message != "durationSeconds must be an integer between 30 and 1800" {
			t.Fatalf("pinValidateDuration(%d) = %+v", value, validation)
		}
	}
	for _, value := range []int64{30, 1800} {
		v := value
		if validation := pinValidateDuration(&v); validation != nil {
			t.Fatalf("pinValidateDuration(%d) = %+v", value, validation)
		}
	}
	for _, value := range []string{"", "   "} {
		validation := pinValidateMessageID(value)
		if validation == nil || validation.Message != "messageID is required and must be a non-empty string" ||
			validation.Status != 400 || validation.Type != "validation_error" {
			t.Fatalf("pinValidateMessageID(%q) = %+v", value, validation)
		}
	}
	if validation := pinValidateMessageID(" m1 "); validation != nil {
		t.Fatalf("pinValidateMessageID valid = %+v", validation)
	}
}

func TestPinCreateHandlerAndProviderErrors(t *testing.T) {
	ctx := context.Background()
	clock := newModerationTestClock(1_700_000_000_000)
	astContext := moderationTestContext(7)
	callFor := func(twitch *moderationTestTwitch) *ast.Call {
		return &ast.Call{Env: moderationTestEnv(twitch, &moderationTestCache{client: newModerationTestRedis()}, clock), Context: astContext}
	}

	// Usage when no message remains after a duration prefix.
	value, err := pinCreateHandler(ctx, callFor(&moderationTestTwitch{}), nil)
	if err != nil || value != "Usage: $(pin.create [duration] message) or $(pin [duration] message)" {
		t.Fatalf("pin.create usage = %#v, %v", value, err)
	}
	value, err = pinCreateHandler(ctx, callFor(&moderationTestTwitch{}), []ast.Value{"300"})
	if err != nil || value != "Usage: $(pin.create [duration] message) or $(pin [duration] message)" {
		t.Fatalf("pin.create duration only = %#v, %v", value, err)
	}

	// Send failure from Twitch JSON.
	twitch := &moderationTestTwitch{respond: func(call moderationTestHelixCall) (platform.HelixResponse, error) {
		if call.path == "chat/messages" {
			return moderationTestResponse(500, `{"error":"Internal","message":"nope"}`), nil
		}
		return moderationTestResponse(404, `{"message":"unexpected"}`), nil
	}}
	value, err = pinCreateHandler(ctx, callFor(twitch), []ast.Value{"hola"})
	if err != nil || value != "pin.create: Failed to send message - nope" {
		t.Fatalf("pin.create send provider error = %#v, %v", value, err)
	}
	if len(twitch.recorded()) != 1 || twitch.recorded()[0].path != "chat/messages" {
		t.Fatalf("pin.create send calls = %+v", twitch.recorded())
	}
	// Transport failure.
	twitch = &moderationTestTwitch{respond: func(moderationTestHelixCall) (platform.HelixResponse, error) {
		return platform.HelixResponse{}, errors.New("offline")
	}}
	value, err = pinCreateHandler(ctx, callFor(twitch), []ast.Value{"hola"})
	if err != nil || value != "pin.create: Failed to send message - Error sending Twitch chat message" {
		t.Fatalf("pin.create send transport error = %#v, %v", value, err)
	}
	// Held for moderation.
	twitch = &moderationTestTwitch{respond: func(call moderationTestHelixCall) (platform.HelixResponse, error) {
		return moderationTestResponse(200, `{"data":[{"message_id":"m1","is_sent":false}]}`), nil
	}}
	value, err = pinCreateHandler(ctx, callFor(twitch), []ast.Value{"hola"})
	if err != nil || value != "pin.create: Failed to send message - Message held for moderation review by Twitch" {
		t.Fatalf("pin.create held = %#v, %v", value, err)
	}
	// Missing message id.
	twitch = &moderationTestTwitch{respond: func(call moderationTestHelixCall) (platform.HelixResponse, error) {
		return moderationTestResponse(200, `{"data":[{"is_sent":true}]}`), nil
	}}
	value, err = pinCreateHandler(ctx, callFor(twitch), []ast.Value{"hola"})
	if err != nil || value != "pin.create: Failed to get message ID from sent message" {
		t.Fatalf("pin.create missing id = %#v, %v", value, err)
	}
	// Send success, pin provider failure.
	twitch = &moderationTestTwitch{respond: func(call moderationTestHelixCall) (platform.HelixResponse, error) {
		switch call.path {
		case "chat/messages":
			return moderationTestResponse(200, `{"data":[{"message_id":"msg-1","is_sent":true}]}`), nil
		case "chat/pins":
			return moderationTestResponse(400, `{"error":"Bad Request","message":"pin rejected"}`), nil
		default:
			return moderationTestResponse(404, `{"message":"unexpected"}`), nil
		}
	}}
	value, err = pinCreateHandler(ctx, callFor(twitch), []ast.Value{"300", "Hola", "ñandú", "😀"})
	if err != nil || value != "pin.create: Failed to pin message - pin rejected" {
		t.Fatalf("pin.create pin provider error = %#v, %v", value, err)
	}
	calls := twitch.recorded()
	if len(calls) != 2 {
		t.Fatalf("pin.create calls = %d", len(calls))
	}
	sendBody := moderationTestJSONBody(t, calls[0].body)
	if sendBody["broadcaster_id"] != "chan" || sendBody["sender_id"] != moderationBotAccountID ||
		sendBody["message"] != "Hola ñandú 😀" || sendBody["for_source_only"] != true {
		t.Fatalf("pin.create send body = %#v", sendBody)
	}
	pinCall := calls[1]
	if pinCall.method != http.MethodPut || pinCall.auth.Kind != platform.TwitchAuthBot ||
		pinCall.query.Get("broadcaster_id") != "chan" || pinCall.query.Get("moderator_id") != moderationBotAccountID ||
		pinCall.query.Get("message_id") != "msg-1" || pinCall.query.Get("duration_seconds") != "300" {
		t.Fatalf("pin.create pin call = %+v", pinCall)
	}
	// Empty response on non-204 maps to readTwitchPayload's message.
	twitch = &moderationTestTwitch{respond: func(call moderationTestHelixCall) (platform.HelixResponse, error) {
		switch call.path {
		case "chat/messages":
			return moderationTestResponse(200, `{"data":[{"message_id":"msg-1","is_sent":true}]}`), nil
		case "chat/pins":
			return moderationTestResponse(500, ``), nil
		default:
			return moderationTestResponse(404, `{}`), nil
		}
	}}
	value, err = pinCreateHandler(ctx, callFor(twitch), []ast.Value{"hola"})
	if err != nil || value != "pin.create: Failed to pin message - Twitch API returned an empty response" {
		t.Fatalf("pin.create empty pin response = %#v, %v", value, err)
	}
	// Success, no duration, alias handler shares the create behavior.
	twitch = &moderationTestTwitch{respond: func(call moderationTestHelixCall) (platform.HelixResponse, error) {
		switch call.path {
		case "chat/messages":
			return moderationTestResponse(200, `{"data":[{"message_id":"msg-2","is_sent":true}]}`), nil
		case "chat/pins":
			return moderationTestResponse(204, ``), nil
		default:
			return moderationTestResponse(404, `{}`), nil
		}
	}}
	value, err = pinHandler(ctx, callFor(twitch), []ast.Value{"Only", "message"})
	if err != nil || value != "" {
		t.Fatalf("pin alias success = %#v, %v", value, err)
	}
	calls = twitch.recorded()
	if len(calls) != 2 || calls[1].query.Has("duration_seconds") || calls[1].query.Get("message_id") != "msg-2" {
		t.Fatalf("pin alias call = %+v", calls)
	}
}

func TestPinUpdateAndDeleteHandlers(t *testing.T) {
	ctx := context.Background()
	clock := newModerationTestClock(1_700_000_000_000)
	astContext := moderationTestContext(7)
	callFor := func(twitch *moderationTestTwitch) *ast.Call {
		return &ast.Call{Env: moderationTestEnv(twitch, &moderationTestCache{client: newModerationTestRedis()}, clock), Context: astContext}
	}
	usageValue, err := pinUpdateHandler(ctx, callFor(&moderationTestTwitch{}), nil)
	if err != nil || usageValue != "Usage: $(pin.update duration)" {
		t.Fatalf("pin.update usage = %#v, %v", usageValue, err)
	}
	for _, bad := range []string{"29", "1801", "abc"} {
		value, err := pinUpdateHandler(ctx, callFor(&moderationTestTwitch{}), []ast.Value{bad})
		if err != nil || value != "pin.update: Duration must be between 30 and 1800 seconds" {
			t.Fatalf("pin.update invalid %q = %#v, %v", bad, value, err)
		}
	}

	// No pinned message (including a provider error from the lookup).
	twitch := &moderationTestTwitch{respond: func(call moderationTestHelixCall) (platform.HelixResponse, error) {
		return moderationTestResponse(500, `{"error":"Internal","message":"lookup failed"}`), nil
	}}
	value, err := pinUpdateHandler(ctx, callFor(twitch), []ast.Value{"600"})
	if err != nil || value != "pin.update: No message is currently pinned" {
		t.Fatalf("pin.update lookup failure = %#v, %v", value, err)
	}
	value, err = pinDeleteHandler(ctx, callFor(twitch), nil)
	if err != nil || value != "pin.del: No message is currently pinned" {
		t.Fatalf("pin.del lookup failure = %#v, %v", value, err)
	}
	twitch = &moderationTestTwitch{respond: func(call moderationTestHelixCall) (platform.HelixResponse, error) {
		if call.method == http.MethodGet {
			return moderationTestResponse(200, `{"data":[],"error":false}`), nil
		}
		return moderationTestResponse(404, `{}`), nil
	}}
	value, err = pinUpdateHandler(ctx, callFor(twitch), []ast.Value{"600"})
	if err != nil || value != "pin.update: No message is currently pinned" {
		t.Fatalf("pin.update empty pins = %#v, %v", value, err)
	}

	// Update success verifies GET then PATCH query contract.
	twitch = &moderationTestTwitch{respond: func(call moderationTestHelixCall) (platform.HelixResponse, error) {
		switch {
		case call.method == http.MethodGet && call.path == "chat/pins":
			return moderationTestResponse(200, `{"data":[{"message_id":"m1"}]}`), nil
		case call.method == http.MethodPatch && call.path == "chat/pins":
			return moderationTestResponse(204, ``), nil
		default:
			return moderationTestResponse(404, `{}`), nil
		}
	}}
	value, err = pinUpdateHandler(ctx, callFor(twitch), []ast.Value{"600abc"})
	if err != nil || value != "" {
		t.Fatalf("pin.update success = %#v, %v", value, err)
	}
	calls := twitch.recorded()
	if len(calls) != 2 {
		t.Fatalf("pin.update calls = %d", len(calls))
	}
	if calls[0].method != http.MethodGet || calls[0].query.Get("broadcaster_id") != "chan" ||
		calls[0].query.Get("moderator_id") != moderationBotAccountID || calls[0].query.Has("message_id") {
		t.Fatalf("pin.update GET call = %+v", calls[0])
	}
	patchCall := calls[1]
	if patchCall.method != http.MethodPatch || patchCall.auth.Kind != platform.TwitchAuthBot ||
		patchCall.query.Get("broadcaster_id") != "chan" || patchCall.query.Get("moderator_id") != moderationBotAccountID ||
		patchCall.query.Get("message_id") != "m1" || patchCall.query.Get("duration_seconds") != "600" {
		t.Fatalf("pin.update PATCH call = %+v", patchCall)
	}
	// PATCH provider error.
	twitch = &moderationTestTwitch{respond: func(call moderationTestHelixCall) (platform.HelixResponse, error) {
		if call.method == http.MethodGet {
			return moderationTestResponse(200, `{"data":[{"message_id":"m1"}]}`), nil
		}
		return moderationTestResponse(500, `{"error":"Internal","message":"update failed"}`), nil
	}}
	value, err = pinUpdateHandler(ctx, callFor(twitch), []ast.Value{"600"})
	if err != nil || value != "pin.update: Failed to update pinned message - update failed" {
		t.Fatalf("pin.update provider error = %#v, %v", value, err)
	}
	// Unpin success and error, including alias.
	twitch = &moderationTestTwitch{respond: func(call moderationTestHelixCall) (platform.HelixResponse, error) {
		if call.method == http.MethodGet {
			return moderationTestResponse(200, `{"data":[{"message_id":"m1"}]}`), nil
		}
		if call.method == http.MethodDelete {
			return moderationTestResponse(204, ``), nil
		}
		return moderationTestResponse(404, `{}`), nil
	}}
	value, err = pinDeleteHandler(ctx, callFor(twitch), nil)
	if err != nil || value != "" {
		t.Fatalf("pin.del success = %#v, %v", value, err)
	}
	calls = twitch.recorded()
	deleteCall := calls[len(calls)-1]
	if deleteCall.method != http.MethodDelete || deleteCall.query.Get("message_id") != "m1" ||
		deleteCall.query.Has("duration_seconds") {
		t.Fatalf("pin.del DELETE call = %+v", deleteCall)
	}
	twitch = &moderationTestTwitch{respond: func(call moderationTestHelixCall) (platform.HelixResponse, error) {
		if call.method == http.MethodGet {
			return moderationTestResponse(200, `{"data":[{"message_id":"m1"}]}`), nil
		}
		return moderationTestResponse(500, `{"message":"unpin failed"}`), nil
	}}
	value, err = pinDeleteHandler(ctx, callFor(twitch), nil)
	if err != nil || value != "pin.del: Failed to unpin message - unpin failed" {
		t.Fatalf("pin.del provider error = %#v, %v", value, err)
	}
	// Invalid lookup JSON is treated as no pinned message.
	twitch = &moderationTestTwitch{respond: func(moderationTestHelixCall) (platform.HelixResponse, error) {
		return moderationTestResponse(200, `not json`), nil
	}}
	value, err = pinDeleteHandler(ctx, callFor(twitch), nil)
	if err != nil || value != "pin.del: No message is currently pinned" {
		t.Fatalf("pin.del invalid lookup json = %#v, %v", value, err)
	}
	// Bot auth failure on pin mutation.
	twitch = &moderationTestTwitch{respond: func(call moderationTestHelixCall) (platform.HelixResponse, error) {
		if call.method == http.MethodGet {
			return moderationTestResponse(200, `{"data":[{"message_id":"m1"}]}`), nil
		}
		return platform.HelixResponse{}, &twitchint.AuthError{Kind: platform.TwitchAuthBot, Status: 403, Message: "Bot's account does not have the permissions required"}
	}}
	value, err = pinDeleteHandler(ctx, callFor(twitch), nil)
	if err != nil || value != "pin.del: Failed to unpin message - Bot's account does not have the permissions required" {
		t.Fatalf("pin.del auth error = %#v, %v", value, err)
	}
	// pin.delete alias reports the same pin.del strings.
	value, err = pinDeleteHandler(ctx, callFor(&moderationTestTwitch{respond: func(call moderationTestHelixCall) (platform.HelixResponse, error) {
		if call.method == http.MethodGet {
			return moderationTestResponse(200, `{"data":[]}`), nil
		}
		return moderationTestResponse(404, `{}`), nil
	}}), nil)
	if err != nil || value != "pin.del: No message is currently pinned" {
		t.Fatalf("pin.delete alias = %#v, %v", value, err)
	}
}
