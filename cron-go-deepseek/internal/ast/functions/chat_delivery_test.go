package functions

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/ast"
	twitchint "dimacron/internal/integrations/twitch"
	"dimacron/internal/platform"
)

type reviewActivityRecorder struct {
	mu     sync.Mutex
	inputs []ast.ActivityInput
}

func (r *reviewActivityRecorder) Record(_ context.Context, input ast.ActivityInput) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.inputs = append(r.inputs, input)
	return nil
}

func (r *reviewActivityRecorder) snapshot() []ast.ActivityInput {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]ast.ActivityInput(nil), r.inputs...)
}

func withReviewActivityRecorder(t *testing.T, recorder ast.ActivityRecorder) {
	t.Helper()
	previous := newChatActivityRecorder
	newChatActivityRecorder = func(*platform.Env) ast.ActivityRecorder { return recorder }
	t.Cleanup(func() { newChatActivityRecorder = previous })
}

type reviewTwitchCall struct {
	method  string
	path    string
	auth    platform.TwitchAuth
	options twitchint.HelixOptions
}

type reviewOptionsTwitch struct {
	mu       sync.Mutex
	calls    []reviewTwitchCall
	response platform.HelixResponse
	err      error
	handler  func(reviewTwitchCall) (platform.HelixResponse, error)
}

func (f *reviewOptionsTwitch) record(call reviewTwitchCall) (platform.HelixResponse, error) {
	f.mu.Lock()
	f.calls = append(f.calls, call)
	handler := f.handler
	response, err := f.response, f.err
	f.mu.Unlock()
	if handler != nil {
		return handler(call)
	}
	return response, err
}

func (f *reviewOptionsTwitch) Helix(_ context.Context, auth platform.TwitchAuth, method, path string, query url.Values, body any) (platform.HelixResponse, error) {
	return f.record(reviewTwitchCall{method: method, path: path, auth: auth})
}

func (f *reviewOptionsTwitch) HelixWithOptions(_ context.Context, auth platform.TwitchAuth, method, path string, query url.Values, body any, options twitchint.HelixOptions) (platform.HelixResponse, error) {
	return f.record(reviewTwitchCall{method: method, path: path, auth: auth, options: options})
}

func (f *reviewOptionsTwitch) recorded() []reviewTwitchCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]reviewTwitchCall(nil), f.calls...)
}

func TestRouletteDeleteUsesSharedActivityRecorder(t *testing.T) {
	recorder := &reviewActivityRecorder{}
	withReviewActivityRecorder(t, recorder)
	env := &platform.Env{Vars: platform.MapVars{}, Clock: newModerationTestClock(1_700_000_000_000)}
	astContext := ast.NewContext()
	astContext.BroadcasterID = "chan"
	astContext.UserID = "42"
	astContext.UserLogin = "ViewerÑ"
	astContext.UserDisplayName = "Viewer Ñandú 😀"
	astContext.CommandName = "ruleta"
	astContext.ScopeType = "command"
	selected := bson.M{
		"alias": "rueda",
		"name":  "Rueda ñandú 😀",
		"items": bson.A{bson.M{"label": "Premio"}, bson.M{"label": "Café"}},
	}

	communityRouletteRecordDeleteActivity(context.Background(), env, "chan", astContext, selected)
	inputs := recorder.snapshot()
	if len(inputs) != 1 {
		t.Fatalf("roulette.delete activity rows = %d, want 1", len(inputs))
	}
	input := inputs[0]
	if input.Kind != "system" || input.Name != "roulette.delete" || input.ChannelID != "chan" ||
		input.Actor != (ast.Actor{ID: "42", Login: "ViewerÑ", Name: "Viewer Ñandú 😀"}) ||
		input.Text != "Roulette “Rueda ñandú 😀” (rueda) was deleted by a command" {
		t.Fatalf("roulette.delete input = %+v", input)
	}
	if input.Data["alias"] != "rueda" || input.Data["roulette"] != "Rueda ñandú 😀" ||
		input.Data["prizes"] != 2 || input.Data["command"] != "ruleta" || input.Data["source"] != "command" {
		t.Fatalf("roulette.delete data = %#v", input.Data)
	}

	env.Vars = platform.MapVars{"ACTIVITY_LOG_ENABLED": "false"}
	communityRouletteRecordDeleteActivity(context.Background(), env, "chan", astContext, selected)
	if got := len(recorder.snapshot()); got != 1 {
		t.Fatalf("disabled ACTIVITY_LOG_ENABLED recorded %d rows, want 1", got)
	}
}

func TestDirectTwitchCallsDisableRetriesWhileFollowageKeepsWrapper(t *testing.T) {
	ctx := context.Background()
	fake := &reviewOptionsTwitch{handler: func(call reviewTwitchCall) (platform.HelixResponse, error) {
		switch call.path {
		case "users":
			return twitchTestResponse(200, `{"data":[{"id":"u1","login":"ñandú","display_name":"Ñandú 😀"}]}`), nil
		case "channels/followers":
			return twitchTestResponse(200, `{"data":[{"followed_at":"2026-11-17T18:00:00Z"}]}`), nil
		default:
			return twitchTestResponse(200, `{"data":[]}`), nil
		}
	}}
	env := &platform.Env{Twitch: fake, Vars: platform.MapVars{}, Clock: newTwitchTestClock(clockUTC("2026-11-17T20:00:00Z"))}

	if _, err := twitchHelixCall(ctx, env, platform.TwitchAuth{Kind: platform.TwitchAuthApp}, http.MethodGet, "users", nil, nil); err != nil {
		t.Fatalf("twitchHelixCall: %v", err)
	}
	if _, err := moderationHelix(ctx, env, platform.TwitchAuth{Kind: platform.TwitchAuthStreamer, ChannelID: "ch"}, http.MethodDelete, "channels/vips", nil, nil); err != nil {
		t.Fatalf("moderationHelix: %v", err)
	}
	calls := fake.recorded()
	if len(calls) != 2 {
		t.Fatalf("direct calls = %d, want 2", len(calls))
	}
	for index, call := range calls {
		if !call.options.DisableRetries {
			t.Fatalf("direct call %d options = %+v, want DisableRetries", index, call.options)
		}
	}

	fake.calls = nil
	astContext := twitchTestContext("ch")
	astContext.Streamer = &ast.StreamerData{ID: "ch", Name: "Streamer"}
	value, err := twitchFollowageHandler(ctx, &ast.Call{Env: env, Context: astContext}, []ast.Value{"Ñandú"})
	if err != nil || value != "2 hours" {
		t.Fatalf("followage = %#v, %v", value, err)
	}
	calls = fake.recorded()
	if len(calls) != 2 || calls[0].path != "users" || !calls[0].options.DisableRetries {
		t.Fatalf("followage calls = %+v", calls)
	}
	if calls[1].path != "channels/followers" || calls[1].options.DisableRetries {
		t.Fatalf("followage retry-wrapper call = %+v, want retries enabled", calls[1])
	}
}

func clockUTC(value string) time.Time {
	parsed, _ := time.Parse(time.RFC3339, value)
	return parsed
}

func TestChatSendRecordsEveryBotMessageOutcomeOnce(t *testing.T) {
	ctx := context.Background()
	var mode string
	twitch := &chatTestTwitch{handler: func(chatTestTwitchCall) (platform.HelixResponse, error) {
		switch mode {
		case "sent":
			return platform.HelixResponse{Status: http.StatusOK, Body: []byte(`{"data":[{"is_sent":true,"message_id":"tw-ñ😀"}]}`)}, nil
		case "held":
			return platform.HelixResponse{Status: http.StatusOK, Body: []byte(`{"data":[{"is_sent":false,"message_id":"tw-3","drop_reason":{"message":"Held by AutoMod ñ"}}]}`)}, nil
		case "rejected":
			return platform.HelixResponse{Status: http.StatusForbidden, Body: []byte(`{"error":"Forbidden","message":"The sender is banned ñ"}`)}, nil
		case "auth":
			return platform.HelixResponse{}, &twitchint.AuthError{Kind: platform.TwitchAuthApp, Status: 500, Message: "Failed to get Twitch app token"}
		default:
			return platform.HelixResponse{}, errors.New("network down")
		}
	}}
	recorder := &reviewActivityRecorder{}
	withReviewActivityRecorder(t, recorder)
	logger := &moderationTestLogger{}
	env := &platform.Env{Twitch: twitch, Vars: platform.MapVars{}, Clock: newModerationTestClock(1_700_000_000_000), Log: logger}

	type expectation struct {
		mode        string
		origin      string
		sendOutcome string
		outcome     string
		reason      string
		errorFlag   bool
		message     string
		messageID   string
	}
	cases := []expectation{
		{mode: "sent", origin: "timer", sendOutcome: "sent", outcome: "ok", message: "Message sent", messageID: "tw-ñ😀"},
		{mode: "held", origin: "alert", sendOutcome: "held", outcome: "blocked", reason: "held_for_moderation", errorFlag: true, message: "Message held for moderation review by Twitch", messageID: "tw-3"},
		{mode: "rejected", origin: "bot", sendOutcome: "rejected", outcome: "failed", reason: "twitch_rejected", errorFlag: true, message: "The sender is banned ñ"},
		{mode: "auth", origin: "moderation", sendOutcome: "no_token", outcome: "failed", reason: "no_token", errorFlag: true, message: "Failed to get Twitch app token"},
		{mode: "exception", origin: "system", sendOutcome: "exception", outcome: "failed", reason: "exception", errorFlag: true, message: "Error sending Twitch chat message"},
	}
	for index, tc := range cases {
		mode = tc.mode
		beforeRows := len(recorder.snapshot())
		beforeLogs := len(logger.entries)
		result := chatSendTwitchChatMessageWithDelivery(ctx, env, "100", "Hola ñandú 😀", chatDeliveryOptions{
			Origin: tc.origin,
			Actor:  ast.Actor{ID: "42", Login: "Viewer", Name: "Viewer Ñandú"},
		})
		if result.Error != tc.errorFlag || result.Message != tc.message || result.Outcome != tc.sendOutcome || result.MessageID != tc.messageID {
			t.Fatalf("%s result = %+v", tc.mode, result)
		}
		rows := recorder.snapshot()
		if len(rows) != beforeRows+1 {
			t.Fatalf("%s activity rows = %d, want %d", tc.mode, len(rows), beforeRows+1)
		}
		row := rows[len(rows)-1]
		if row.Kind != "bot_message" || row.Name != tc.origin || row.Outcome != tc.outcome || row.Reason != tc.reason ||
			row.Text != "Hola ñandú 😀" || row.Ref != tc.messageID ||
			row.Actor != (ast.Actor{ID: "42", Login: "Viewer", Name: "Viewer Ñandú"}) {
			t.Fatalf("%s row = %+v", tc.mode, row)
		}
		if row.Data["origin"] != tc.origin {
			t.Fatalf("%s row data origin = %#v", tc.mode, row.Data)
		}
		if tc.messageID != "" {
			if row.Data["messageId"] != tc.messageID {
				t.Fatalf("%s row data messageId = %#v", tc.mode, row.Data)
			}
		} else if _, exists := row.Data["messageId"]; exists {
			t.Fatalf("%s row unexpectedly carries messageId = %#v", tc.mode, row.Data)
		}
		wantLogs := 0
		if tc.errorFlag {
			wantLogs = 1
		}
		if len(logger.entries) != beforeLogs+wantLogs {
			t.Fatalf("%s logs = %d, want %d", tc.mode, len(logger.entries)-beforeLogs, wantLogs)
		}
		if index == 1 {
			if row.Data["twitchMessage"] != "Held by AutoMod ñ" {
				t.Fatalf("held row data = %#v", row.Data)
			}
		}
		if index == 2 {
			if row.Data["httpStatus"] != http.StatusForbidden || row.Data["twitchMessage"] != "The sender is banned ñ" {
				t.Fatalf("rejected row data = %#v", row.Data)
			}
		}
	}
	if got := len(twitch.calls); got != 5 {
		t.Fatalf("chat send HTTP calls = %d, want 5", got)
	}

	env.Vars = platform.MapVars{"ACTIVITY_LOG_ENABLED": "false"}
	mode = "sent"
	beforeRows := len(recorder.snapshot())
	_ = chatSendTwitchChatMessageWithDelivery(ctx, env, "100", "disabled row", chatDeliveryOptions{})
	if got := len(recorder.snapshot()); got != beforeRows {
		t.Fatalf("disabled activity recorded rows: %d -> %d", beforeRows, got)
	}
}

func TestNotificationsUseSharedChatDeliveryAndRecordBotMessages(t *testing.T) {
	ctx := context.Background()
	recorder := &reviewActivityRecorder{}
	withReviewActivityRecorder(t, recorder)
	sendCount := 0
	twitch := &twitchTestTwitch{}
	twitch.handler = func(call twitchTestCall) (platform.HelixResponse, error) {
		switch {
		case call.Method == http.MethodPost && call.Path == "chat/messages":
			sendCount++
			body := call.Body.(map[string]any)
			if body["sender_id"] != chatBotAccountID || body["for_source_only"] != true || body["broadcaster_id"] != "ch-ñ" {
				t.Fatalf("chat body = %#v", body)
			}
			id := "msg-" + strconv.Itoa(sendCount) + "ñ😀"
			return twitchTestResponse(200, `{"data":[{"is_sent":true,"message_id":"`+id+`"}]}`), nil
		case call.Method == http.MethodGet && call.Path == "search/categories":
			return twitchTestResponse(200, `{"data":[{"id":"509658","name":"Just Chatting"}]}`), nil
		case call.Method == http.MethodPatch && call.Path == "channels":
			return twitchTestResponse(204, ""), nil
		case call.Method == http.MethodDelete && call.Path == "raids":
			return twitchTestResponse(204, ""), nil
		case call.Method == http.MethodPut && call.Path == "chat/pins":
			return twitchTestResponse(204, ""), nil
		default:
			t.Fatalf("unexpected notification call %+v", call)
			return twitchTestResponse(404, `{}`), nil
		}
	}
	env := &platform.Env{Twitch: twitch, Vars: platform.MapVars{}, Clock: newModerationTestClock(1_700_000_000_000), Log: &moderationTestLogger{}}
	call := &ast.Call{Env: env, Context: twitchTestContext("ch-ñ")}
	call.Context.UserID = "42"
	call.Context.UserLogin = "Viewer"
	call.Context.UserDisplayName = "Viewer Ñandú"
	call.Context.UserLevel = 7

	if got, err := twitchUnraidHandler(ctx, call, nil); err != nil || got != "" {
		t.Fatalf("unraid = %#v, %v", got, err)
	}
	if got, err := twitchSetTitleHandler(ctx, call, []ast.Value{"Título ñ😀"}); err != nil || got != "" {
		t.Fatalf("set.title = %#v, %v", got, err)
	}
	if got, err := twitchSetGameHandler(ctx, call, []ast.Value{"Just Chatting"}); err != nil || got != "" {
		t.Fatalf("set.game = %#v, %v", got, err)
	}
	if got, err := pinCreateHandler(ctx, call, []ast.Value{"300", "Hola", "ñandú", "😀"}); err != nil || got != "" {
		t.Fatalf("pin.create = %#v, %v", got, err)
	}

	if sendCount != 4 {
		t.Fatalf("chat sends = %d, want 4 (one per notification)", sendCount)
	}
	rows := recorder.snapshot()
	wantTexts := []string{
		"Raid cancelled!",
		"Title updated to: Título ñ😀",
		"Game updated to: Just Chatting",
		"Hola ñandú 😀",
	}
	wantIDs := []string{"msg-1ñ😀", "msg-2ñ😀", "msg-3ñ😀", "msg-4ñ😀"}
	if len(rows) != len(wantTexts) {
		t.Fatalf("bot_message rows = %d, want %d", len(rows), len(wantTexts))
	}
	for index, row := range rows {
		if row.Kind != "bot_message" || row.Name != "bot" || row.Outcome != "ok" || row.Text != wantTexts[index] ||
			row.Ref != wantIDs[index] || row.ChannelID != "ch-ñ" || row.Data["origin"] != "bot" || row.Data["messageId"] != wantIDs[index] {
			t.Fatalf("row %d = %+v data=%#v", index, row, row.Data)
		}
	}
	recorded := twitch.recorded()
	foundPin := false
	for _, request := range recorded {
		if request.Method == http.MethodPut && request.Path == "chat/pins" {
			foundPin = true
			if request.Query.Get("message_id") != wantIDs[3] || request.Query.Get("duration_seconds") != "300" {
				t.Fatalf("pin query = %v", request.Query)
			}
		}
	}
	if !foundPin {
		t.Fatal("pin.create did not pin the message sent through shared delivery")
	}
}
