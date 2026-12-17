package twitch

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"unicode/utf8"
)

func chatHarness(t *testing.T, handler func(int, recordedRequest) (*http.Response, error)) *harness {
	h := newHarness(t)
	h.kv.setStr(appTokenKey, "app-chat-token")
	h.http.handler = handler
	return h
}

func TestSendChatMessageSent(t *testing.T) {
	h := chatHarness(t, func(_ int, req recordedRequest) (*http.Response, error) {
		return jsonResponse(200, `{"data":[{"message_id":"m-1","is_sent":true}]}`), nil
	})
	result := h.c.SendChatMessage(context.Background(), "123", "¡Hola <mundo> & 🐻!", "parent-1")
	if result.Error || result.Outcome != ChatSent || result.MessageID != "m-1" || result.Status != 200 || result.Type != "success" ||
		string(result.Data) != `{"message_id":"m-1","is_sent":true}` {
		t.Fatalf("result %+v", result)
	}
	req := h.http.requests[0]
	wantBody := `{"broadcaster_id":"123","sender_id":"698614112","message":"¡Hola <mundo> & 🐻!","for_source_only":true,"reply_parent_message_id":"parent-1"}`
	if req.URL != HelixBaseURL+"/chat/messages" || req.Method != http.MethodPost || req.Body != wantBody ||
		req.Header.Get("Authorization") != "Bearer app-chat-token" || req.Header.Get("Client-Id") != testClientID {
		t.Fatalf("request %+v", req)
	}
	h.assertNoSecrets("app-chat-token")
}

func TestSendChatMessageWithoutReply(t *testing.T) {
	h := chatHarness(t, func(int, recordedRequest) (*http.Response, error) {
		return jsonResponse(200, `{"data":[{"message_id":"m-2","is_sent":true}]}`), nil
	})
	h.c.SendChatMessage(context.Background(), "1", "hi", "")
	if strings.Contains(h.http.requests[0].Body, "reply_parent_message_id") {
		t.Fatal("reply id must be omitted")
	}
}

func TestSendChatMessageHeld(t *testing.T) {
	h := chatHarness(t, func(int, recordedRequest) (*http.Response, error) {
		return jsonResponse(200, `{"data":[{"message_id":"","is_sent":false,"drop_reason":{"code":"automod","message":"Retenido 🛑"}}]}`), nil
	})
	result := h.c.SendChatMessage(context.Background(), "1", "hi", "")
	if !result.Error || result.Outcome != ChatHeld || result.Type != "held_for_moderation" || result.TwitchMessage != "Retenido 🛑" ||
		result.Message != "Message held for moderation review by Twitch" || result.Reason != heldReason {
		t.Fatalf("result %+v", result)
	}
}

func TestSendChatMessageRejected(t *testing.T) {
	h := chatHarness(t, func(int, recordedRequest) (*http.Response, error) {
		return jsonResponse(403, `{"error":"Forbidden","status":403,"message":"The sender must be a moderator"}`), nil
	})
	long := strings.Repeat("ñ", 130)
	result := h.c.SendChatMessage(context.Background(), "1", long, "")
	if !result.Error || result.Outcome != ChatRejected || result.Status != 403 || result.Type != "Forbidden" ||
		result.Message != "The sender must be a moderator" || result.TwitchMessage != result.Message {
		t.Fatalf("result %+v", result)
	}
	found := false
	for _, entry := range h.kv.diagnostics("logger:twitch:1:error:") {
		if strings.Contains(entry, "twitchRejected") {
			preview := strings.Repeat("ñ", 120)
			if !strings.Contains(entry, `"messagePreview":"`+preview+`"`) || strings.Contains(entry, preview+"ñ") {
				t.Fatalf("preview must keep 120 code points: %s", entry)
			}
			found = true
		}
	}
	if !found {
		t.Fatal("rejection not logged for the channel")
	}
}

func TestSendChatMessageNoToken(t *testing.T) {
	h := newHarness(t)
	h.http.handler = func(int, recordedRequest) (*http.Response, error) { return nil, errors.New("offline") }
	result := h.c.SendChatMessage(context.Background(), "1", "hi", "")
	if !result.Error || result.Outcome != ChatNoToken || result.Status != 500 || result.Message != msgAppTokenFailed {
		t.Fatalf("result %+v", result)
	}
}

func TestSendChatMessageBlankSendsNothing(t *testing.T) {
	h := chatHarness(t, nil)
	result := h.c.SendChatMessage(context.Background(), "1", " \u3000\ufeff\n", "")
	if result.Error || result.Outcome != ChatEmpty || h.http.count() != 0 {
		t.Fatalf("result %+v calls %d", result, h.http.count())
	}
	// U+0085 is not JavaScript whitespace, so it is sent.
	h.http.handler = func(int, recordedRequest) (*http.Response, error) {
		return jsonResponse(200, `{"data":[{"message_id":"m","is_sent":true}]}`), nil
	}
	if result := h.c.SendChatMessage(context.Background(), "1", "\u0085", ""); result.Outcome != ChatSent {
		t.Fatalf("result %+v", result)
	}
}

func TestSendChatMessageExceptions(t *testing.T) {
	h := chatHarness(t, func(int, recordedRequest) (*http.Response, error) {
		return &http.Response{StatusCode: 502, Body: ioNopCloser("<html>bad gateway</html>")}, nil
	})
	result := h.c.SendChatMessage(context.Background(), "1", "hi", "")
	if !result.Error || result.Outcome != ChatException || result.Status != 500 || result.Message != "Error sending Twitch chat message" {
		t.Fatalf("result %+v", result)
	}
	noData := chatHarness(t, func(int, recordedRequest) (*http.Response, error) { return jsonResponse(200, `{}`), nil })
	result = noData.c.SendChatMessage(context.Background(), "1", "hi", "")
	if !result.Error || result.Outcome != ChatSent || result.Status != 500 {
		t.Fatalf("sent-then-throw result %+v", result)
	}
	if !utf8.ValidString(result.Reason) {
		t.Fatal("reason must be UTF-8")
	}
}
