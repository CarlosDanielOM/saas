package streams

import (
	"context"
	"net/http"
	"net/url"
	"testing"
	"unicode/utf8"

	"github.com/redis/go-redis/v9"

	"dimacron/internal/platform"
)

// nonNilCache satisfies the Backend's cache presence check without network I/O;
// GetChannelEditors(cache=false) never invokes cache commands.
type nonNilCache struct {
	redis.UniversalClient
}

func TestGetChannelEditorsUsesRetryWrapperOptionsAndUTF8(t *testing.T) {
	ctx := context.Background()
	channelID := "canal-ñ😀"
	wantURL := "https://api.twitch.tv/helix/channels/editors?" + url.Values{"broadcaster_id": {channelID}}.Encode()
	client := &wrapperTwitch{response: platform.HelixResponse{
		Status: http.StatusOK,
		Body:   []byte(`{"data":[{"user_id":"42","user_name":"Editor_Ñ😀"}]}`),
	}}
	backend := &Backend{env: &platform.Env{Twitch: client}, cache: &nonNilCache{}}
	result, err := backend.GetChannelEditors(ctx, channelID, false)
	if err != nil {
		t.Fatalf("GetChannelEditors: %v", err)
	}
	if result.Error {
		t.Fatalf("result = %+v, want success", result)
	}
	if client.helixCalls != 0 || client.optionCalls != 1 {
		t.Fatalf("helix calls=%d options calls=%d, want direct=0 wrapper=1", client.helixCalls, client.optionCalls)
	}
	options := client.options[0]
	if options.DisableRetries {
		t.Fatalf("options = %+v, want retries enabled for baseline wrapper", options)
	}
	if len(options.RetryDelays) != 0 {
		t.Fatalf("retry delays = %v, want integration defaults", options.RetryDelays)
	}
	if options.Operation != "get_channel_editors" || options.RequestMethod != http.MethodGet ||
		options.RequestURL != wantURL || options.Worker != "" || options.Context != nil {
		t.Fatalf("options = %+v, want baseline get_channel_editors attributes", options)
	}
	auth := client.auths[0]
	if auth.Kind != platform.TwitchAuthStreamer || auth.ChannelID != channelID || auth.RejectedAccessToken != "" {
		t.Fatalf("auth = %+v, want streamer auth for channel", auth)
	}
	if client.methods[0] != http.MethodGet || client.paths[0] != "channels/editors" {
		t.Fatalf("request = %s %s, want GET channels/editors", client.methods[0], client.paths[0])
	}
	query := client.queries[0]
	if values := query["broadcaster_id"]; len(values) != 1 || values[0] != channelID || !utf8.ValidString(values[0]) {
		t.Fatalf("query broadcaster_id = %#v, want UTF-8 %q", values, channelID)
	}

	client.response = platform.HelixResponse{
		Status: http.StatusUnauthorized,
		Body:   []byte(`{"message":"No autorizado ñ😀"}`),
	}
	result, err = backend.GetChannelEditors(ctx, channelID, false)
	if err != nil {
		t.Fatalf("unauthorized GetChannelEditors: %v", err)
	}
	if !result.Error || result.Type != "auth_required" || result.Message != "No autorizado ñ😀" {
		t.Fatalf("unauthorized result = %+v", result)
	}

	client.response = platform.HelixResponse{
		Status: http.StatusServiceUnavailable,
		Body:   []byte(`{"error":"ServiceUnavailable","status":503,"message":"Unable to refresh Twitch streamer token"}`),
	}
	result, err = backend.GetChannelEditors(ctx, channelID, false)
	if err != nil {
		t.Fatalf("refresh unavailable GetChannelEditors: %v", err)
	}
	if !result.Error || result.Type != "transient" || result.Message != "Unable to refresh Twitch streamer token" {
		t.Fatalf("refresh unavailable result = %+v", result)
	}
}

func TestGetChannelEditorsFallsBackToDirectHelix(t *testing.T) {
	ctx := context.Background()
	channelID := "canal-ñ😀"
	direct := &fakeTwitch{fn: func(_ context.Context, auth platform.TwitchAuth, method, path string, query url.Values, _ any) (platform.HelixResponse, error) {
		if auth != (platform.TwitchAuth{Kind: platform.TwitchAuthStreamer, ChannelID: channelID}) ||
			method != http.MethodGet || path != "channels/editors" {
			t.Fatalf("direct call auth=%+v method=%s path=%s", auth, method, path)
		}
		if got := query.Get("broadcaster_id"); got != channelID || !utf8.ValidString(got) {
			t.Fatalf("direct broadcaster_id = %q, want UTF-8 %q", got, channelID)
		}
		return platform.HelixResponse{Status: http.StatusOK, Body: []byte(`{"data":[]}`)}, nil
	}}
	backend := &Backend{env: &platform.Env{Twitch: direct}, cache: &nonNilCache{}}
	result, err := backend.GetChannelEditors(ctx, channelID, false)
	if err != nil || result.Error {
		t.Fatalf("result = %+v err=%v", result, err)
	}
	if len(direct.calls) != 1 {
		t.Fatalf("direct calls = %d, want 1", len(direct.calls))
	}
}
