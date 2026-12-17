package gifts

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"testing"

	"dimacron/internal/platform"
)

type fakeTwitch struct {
	calls    int
	auth     platform.TwitchAuth
	method   string
	path     string
	query    url.Values
	body     any
	response platform.HelixResponse
	err      error
}

func (f *fakeTwitch) Helix(_ context.Context, auth platform.TwitchAuth, method, path string, query url.Values, body any) (platform.HelixResponse, error) {
	f.calls++
	f.auth = auth
	f.method = method
	f.path = path
	f.query = query
	f.body = body
	return f.response, f.err
}

func TestTwitchChatSendsBotAnnouncementAndHandlesModeration(t *testing.T) {
	twitch := &fakeTwitch{response: platform.HelixResponse{
		Status: http.StatusOK,
		Body:   []byte(`{"data":[{"is_sent":true,"message_id":"msg-😀"}]}`),
	}}
	env := &platform.Env{Twitch: twitch}
	sender := &twitchChat{env: env}
	result := sender.Send(context.Background(), "422", "🎁 @buyer regaló 40.000 créditos a @recipient. ¡Gracias!")
	if result.Error || result.Type != "success" || result.MessageID != "msg-😀" {
		t.Fatalf("result = %+v", result)
	}
	if twitch.calls != 1 || twitch.auth.Kind != platform.TwitchAuthApp || twitch.method != http.MethodPost || twitch.path != "chat/messages" {
		t.Fatalf("request = %+v", twitch)
	}
	body, ok := twitch.body.(map[string]any)
	if !ok {
		t.Fatalf("body type = %T", twitch.body)
	}
	if body["broadcaster_id"] != "422" || body["sender_id"] != "698614112" ||
		body["for_source_only"] != true || body["message"] != "🎁 @buyer regaló 40.000 créditos a @recipient. ¡Gracias!" {
		t.Fatalf("body = %+v", body)
	}

	twitch.response = platform.HelixResponse{Status: http.StatusOK, Body: []byte(`{"data":[{"is_sent":false,"message_id":"held-1","drop_reason":{"message":"AutoMod"}}]}`)}
	result = sender.Send(context.Background(), "422", "held")
	if !result.Error || result.Type != "held_for_moderation" || result.MessageID != "held-1" {
		t.Fatalf("held result = %+v", result)
	}

	twitch.response = platform.HelixResponse{Status: http.StatusServiceUnavailable, Body: []byte(`{"error":"Provider unavailable","message":"Try again"}`)}
	result = sender.Send(context.Background(), "422", "fail")
	if !result.Error || result.Type != "Provider unavailable" || result.Status != http.StatusServiceUnavailable {
		t.Fatalf("rejected result = %+v", result)
	}

	twitch.err = errors.New("offline")
	result = sender.Send(context.Background(), "422", "offline")
	if !result.Error || result.Type != "error" || result.Status != http.StatusInternalServerError {
		t.Fatalf("transport error result = %+v", result)
	}
}
