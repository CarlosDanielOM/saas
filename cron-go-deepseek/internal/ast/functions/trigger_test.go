package functions

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"dimacron/internal/ast"
	twitchint "dimacron/internal/integrations/twitch"
	"dimacron/internal/platform"
)

func chatTestHTTPResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestChatTriggerHelpers(t *testing.T) {
	cases := []struct {
		event map[string]any
		want  string
	}{
		{map[string]any{"message_id": "a1b2c3d4-0000-4000-8000-000000000001"}, "chat:a1b2c3d4-0000-4000-8000-000000000001"},
		{map[string]any{"id": "r-1", "redeemed_at": "2026-12-13T10:00:00Z"}, "redemption:r-1"},
		{map[string]any{"id": "r-1"}, ""},
		{map[string]any{"message_id": "has spaces"}, ""},
		{map[string]any{"message_id": strings.Repeat("x", 101)}, ""},
		{nil, ""},
	}
	for _, tc := range cases {
		if got := chatTriggerRunSource(tc.event); got != tc.want {
			t.Fatalf("triggerRunSource(%#v) = %q, want %q", tc.event, got, tc.want)
		}
	}
	for raw, want := range map[string]bool{"true": true, " FALSE ": false} {
		got, ok := chatParseQueueFlag(raw)
		if !ok || got != want {
			t.Fatalf("parseQueueFlag(%q) = %v,%v", raw, got, ok)
		}
	}
	if _, ok := chatParseQueueFlag("maybe"); ok {
		t.Fatal("maybe parsed as queue flag")
	}
	env := &platform.Env{Vars: platform.MapVars{}}
	if got := chatMediaPlaybackURL(env, "abc"); got != "https://api.domdimabot.com/media/abc" {
		t.Fatalf("unsigned media URL = %q", got)
	}
	secretEnv := &platform.Env{Vars: platform.MapVars{"SECRET_KEY": "secret"}}
	mac := hmac.New(sha256.New, []byte("secret"))
	_, _ = mac.Write([]byte("media:abc"))
	expectedSig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))[:22]
	if got := chatMediaPlaybackURL(secretEnv, "abc"); got != "https://api.domdimabot.com/media/abc?k="+expectedSig {
		t.Fatalf("signed media URL = %q", got)
	}
	if !chatTriggerEnabledFromDoc(map[string]any{}) {
		t.Fatal("missing isEnabled must default to true")
	}
	if chatTriggerEnabledFromDoc(map[string]any{"isEnabled": false}) {
		t.Fatal("disabled trigger treated enabled")
	}
	if got := chatTriggerVolumeFromDoc(map[string]any{}); got != 100 {
		t.Fatalf("default volume = %v", got)
	}
	if got := chatTriggerVolumeFromDoc(map[string]any{"volume": "55"}); got != 55 {
		t.Fatalf("string volume = %v", got)
	}
}

func TestChatSendTriggerHTTPAndTokens(t *testing.T) {
	ctx := context.Background()
	var capturedMethod, capturedURL, capturedAuth, capturedContentType string
	var capturedBody map[string]any
	var httpCalls int
	var httpStatus int
	var httpBody string
	var httpErr error
	doer := platform.DoerFunc(func(request *http.Request) (*http.Response, error) {
		httpCalls++
		capturedMethod = request.Method
		capturedURL = request.URL.String()
		capturedAuth = request.Header.Get("Authorization")
		capturedContentType = request.Header.Get("Content-Type")
		raw, _ := io.ReadAll(request.Body)
		_ = json.Unmarshal(raw, &capturedBody)
		if httpErr != nil {
			return nil, httpErr
		}
		return chatTestHTTPResponse(httpStatus, httpBody), nil
	})
	twitch := &chatTestTwitch{token: "streamer-token"}
	env := &platform.Env{Twitch: twitch, HTTP: doer, Vars: platform.MapVars{}}
	triggerData := map[string]any{
		"triggerId": strings.Repeat("a", 24),
		"name":      "airhorn",
		"url":       "https://example.com/alert.mp3",
		"mediaType": "audio/mpeg",
		"volume":    float64(40),
		"firedBy":   map[string]any{"id": "42", "login": "ada", "name": "Ada"},
	}
	httpStatus = http.StatusOK
	httpBody = `{"error":false,"message":"Trigger sent","status":200}`
	result := chatSendTrigger(ctx, env, "chan", triggerData, true)
	if result.Error || result.Message != "Trigger sent" {
		t.Fatalf("send trigger = %+v", result)
	}
	if httpCalls != 1 || capturedMethod != http.MethodPost || capturedURL != "https://api.domdimabot.com/triggers/chan/send" ||
		capturedAuth != "Bearer streamer-token" || capturedContentType != "application/json" {
		t.Fatalf("HTTP request = %s %s auth=%q ct=%q", capturedMethod, capturedURL, capturedAuth, capturedContentType)
	}
	if capturedBody["queue"] != true || capturedBody["name"] != "airhorn" || capturedBody["url"] != "https://example.com/alert.mp3" ||
		capturedBody["volume"] != float64(40) || capturedBody["triggerId"] != strings.Repeat("a", 24) {
		t.Fatalf("body = %#v", capturedBody)
	}
	if firedBy, ok := capturedBody["firedBy"].(map[string]any); !ok || firedBy["login"] != "ada" {
		t.Fatalf("firedBy = %#v", capturedBody["firedBy"])
	}

	httpStatus = http.StatusConflict
	httpBody = `{"error":true,"message":"No trigger overlay clients connected","status":409}`
	result = chatSendTrigger(ctx, env, "chan", triggerData, false)
	if !result.Error || result.Message != "No trigger overlay clients connected" {
		t.Fatalf("API error = %+v", result)
	}
	httpStatus = http.StatusInternalServerError
	httpBody = `not-json`
	result = chatSendTrigger(ctx, env, "chan", triggerData, false)
	if !result.Error || result.Message != "Internal server error" {
		t.Fatalf("invalid API body = %+v", result)
	}
	httpErr = errors.New("network down")
	result = chatSendTrigger(ctx, env, "chan", triggerData, false)
	if !result.Error || result.Message != "Internal server error" {
		t.Fatalf("transport error = %+v", result)
	}
	httpErr = nil

	// Missing token with a missing/revoked account asks for reauthentication.
	twitch.token = ""
	twitch.account = nil
	beforeCalls := httpCalls
	result = chatSendTrigger(ctx, env, "chan", triggerData, false)
	if !result.Error || result.Message != "I don't have the permissions to perform this action. Please reauthenticate in the dashboard." {
		t.Fatalf("revoked = %+v", result)
	}
	twitch.account = &twitchint.Account{HasPermissions: "false"}
	result = chatSendTrigger(ctx, env, "chan", triggerData, false)
	if !result.Error || !strings.Contains(result.Message, "reauthenticate") {
		t.Fatalf("revoked explicit = %+v", result)
	}
	twitch.account = &twitchint.Account{HasPermissions: "true"}
	result = chatSendTrigger(ctx, env, "chan", triggerData, false)
	if !result.Error || result.Message != "Failed to renew permissions. Please try again later." {
		t.Fatalf("transient token failure = %+v", result)
	}
	if httpCalls != beforeCalls {
		t.Fatalf("token failures made HTTP calls: %d -> %d", beforeCalls, httpCalls)
	}
}

func TestChatTriggerSendHandlerValidationAndGrowthSafety(t *testing.T) {
	ctx := context.Background()
	env := &platform.Env{Vars: platform.MapVars{}}
	call := chatTestCall(env, "chan")
	for _, args := range [][]ast.Value{nil, {"true"}, {"   "}} {
		value, err := chatTriggerSendHandler(ctx, call, args)
		if err != nil || value != "Usage: $(trigger.send trigger_name true|false)" {
			t.Fatalf("trigger usage args=%v => %#v, %v", args, value, err)
		}
	}
	// Missing Mongo is reported as an action failure string rather than a panic.
	value, err := chatTriggerSendHandler(ctx, call, []ast.Value{"airhorn", "true"})
	if err != nil || value != "Internal server error" {
		t.Fatalf("trigger without mongo = %#v, %v", value, err)
	}
	chatRecordTriggerSent(ctx, env, call, "chan", "chat:m1")
	chatRecordTriggerSent(ctx, env, call, "chan", "chat:m1")
	chatRecordTriggerSent(ctx, env, call, "", "chat:m1")
}
