package streamevents

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/platform"
	"dimacron/internal/streams"
)

// nonNilCache satisfies the shared Backend's cache presence check without any
// network I/O; GetChannelEditors(cache=false) never runs cache commands.
type nonNilCache struct {
	redis.UniversalClient
}

func TestAuthSkipReasonFromDocument(t *testing.T) {
	document := bson.M{"accounts": bson.A{
		bson.M{"type": "kick", "id": "canal-ñ😀", "actived": false},
		bson.M{"type": "twitch", "id": "canal-ñ😀", "actived": true, "has_permissions": true},
	}}
	reason, skip, err := authSkipReasonFromDocument(document, "canal-ñ😀")
	if err != nil || skip || reason != "" {
		t.Fatalf("active account reason=%q skip=%v err=%v", reason, skip, err)
	}

	document = bson.M{"accounts": bson.A{bson.M{"type": "twitch", "id": "canal-ñ😀", "actived": false}}}
	reason, skip, err = authSkipReasonFromDocument(document, "canal-ñ😀")
	if err != nil || !skip || reason != "account_deactivated" {
		t.Fatalf("deactivated reason=%q skip=%v err=%v", reason, skip, err)
	}

	document = bson.M{"accounts": bson.A{bson.M{"type": "twitch", "id": "canal-ñ😀", "actived": true, "has_permissions": false}}}
	reason, skip, err = authSkipReasonFromDocument(document, "canal-ñ😀")
	if err != nil || !skip || reason != "permissions_disabled" {
		t.Fatalf("permissions reason=%q skip=%v err=%v", reason, skip, err)
	}

	// Non-boolean flags are not treated as explicit false (strict === false).
	document = bson.M{"accounts": bson.A{bson.M{"type": "twitch", "id": "canal-ñ😀", "actived": "false", "has_permissions": nil}}}
	reason, skip, err = authSkipReasonFromDocument(document, "canal-ñ😀")
	if err != nil || skip || reason != "" {
		t.Fatalf("non-boolean flags reason=%q skip=%v err=%v", reason, skip, err)
	}

	for _, missing := range []bson.M{
		nil,
		{},
		{"accounts": bson.A{bson.M{"type": "twitch", "id": "otro"}}},
	} {
		if _, _, err := authSkipReasonFromDocument(missing, "canal-ñ😀"); err == nil ||
			err.Error() != "Twitch account canal-ñ😀 not found" {
			t.Fatalf("missing account err = %v", err)
		}
	}
}

func TestOperationsBackendGetChannelEditorsProviderResults(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name     string
		response platform.HelixResponse
		err      error
		wantErr  bool
		wantType string
		wantMsg  string
	}{
		{
			name:     "authorization required keeps UTF-8 message",
			response: platform.HelixResponse{Status: http.StatusUnauthorized, Body: []byte(`{"message":"No autorizado ñ😀"}`)},
			wantErr:  true,
			wantType: "auth_required",
			wantMsg:  "No autorizado ñ😀",
		},
		{
			name:     "provider transient error",
			response: platform.HelixResponse{Status: http.StatusServiceUnavailable, Body: []byte(`{"message":"proveedor caído 日本"}`)},
			wantErr:  true,
			wantType: "transient",
			wantMsg:  "proveedor caído 日本",
		},
		{
			name:     "malformed success body",
			response: platform.HelixResponse{Status: http.StatusOK, Body: []byte(`{`)},
			wantErr:  true,
			wantType: "transient",
			wantMsg:  "Internal server error",
		},
		{
			name:     "transport error",
			err:      errors.New("socket down ñ"),
			wantErr:  true,
			wantType: "transient",
			wantMsg:  "socket down ñ",
		},
		{
			name:     "empty editors",
			response: platform.HelixResponse{Status: http.StatusOK, Body: []byte(`{"data":[]}`)},
		},
		{
			name:     "multibyte editors without cache",
			response: platform.HelixResponse{Status: http.StatusOK, Body: []byte(`{"data":[{"user_id":"1","user_name":"Ñandú😀"}]}`)},
		},
	}
	for _, tc := range cases {
		fake := &fakeTwitch{response: tc.response, err: tc.err}
		env := &platform.Env{Twitch: fake}
		ops := &operationsBackend{Backend: streams.NewBackend(env, nil, &nonNilCache{}), env: env}
		result, err := ops.GetChannelEditors(ctx, "canal-ñ😀", false)
		if err != nil {
			t.Fatalf("%s: unexpected error %v", tc.name, err)
		}
		if result.Error != tc.wantErr || result.Type != tc.wantType || result.Message != tc.wantMsg {
			t.Fatalf("%s: result = %+v", tc.name, result)
		}
		if len(fake.calls) != 1 {
			t.Fatalf("%s: calls = %d", tc.name, len(fake.calls))
		}
		call := fake.calls[0]
		if call.auth != (platform.TwitchAuth{Kind: platform.TwitchAuthStreamer, ChannelID: "canal-ñ😀"}) ||
			call.method != http.MethodGet || call.path != "channels/editors" ||
			call.query.Get("broadcaster_id") != "canal-ñ😀" {
			t.Fatalf("%s: call = %#v", tc.name, call)
		}
	}
}

func TestOperationsBackendGetChannelEditorsUsesSharedRetryOptions(t *testing.T) {
	ctx := context.Background()
	client := &optionsTwitch{response: platform.HelixResponse{
		Status: http.StatusOK,
		Body:   []byte(`{"data":[{"user_id":"1","user_name":"Ñandú😀"}]}`),
	}}
	env := &platform.Env{Twitch: client}
	ops := &operationsBackend{Backend: streams.NewBackend(env, nil, &nonNilCache{}), env: env}
	result, err := ops.GetChannelEditors(ctx, "canal-ñ😀", false)
	if err != nil || result.Error {
		t.Fatalf("result = %+v err=%v", result, err)
	}
	if client.helixCalls != 0 || client.optionCalls != 1 {
		t.Fatalf("helix calls=%d options calls=%d, want direct=0 wrapper=1", client.helixCalls, client.optionCalls)
	}
	options := client.options[0]
	if options.Operation != "get_channel_editors" || options.RequestMethod != http.MethodGet ||
		options.DisableRetries || len(options.RetryDelays) != 0 {
		t.Fatalf("options = %+v, want baseline get_channel_editors wrapper options", options)
	}
	wantURL := "https://api.twitch.tv/helix/channels/editors?broadcaster_id=canal-%C3%B1%F0%9F%98%80"
	if options.RequestURL != wantURL {
		t.Fatalf("requestURL = %q, want %q", options.RequestURL, wantURL)
	}
	auth := client.auths[0]
	if auth != (platform.TwitchAuth{Kind: platform.TwitchAuthStreamer, ChannelID: "canal-ñ😀"}) {
		t.Fatalf("auth = %+v, want streamer auth", auth)
	}
}

func TestOperationsBackendGetChannelEditorsNilTwitch(t *testing.T) {
	ops := &operationsBackend{env: &platform.Env{}}
	result, err := ops.GetChannelEditors(context.Background(), "channel-1", false)
	if err != nil || !result.Error || result.Type != "transient" {
		t.Fatalf("result = %+v err = %v", result, err)
	}
}
