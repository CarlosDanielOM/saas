package roles

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	twitchclient "dimacron/internal/integrations/twitch"
	"dimacron/internal/platform"
)

func TestSendChatMessagePostsSystemMessageAndRecordsActivity(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	twitch := &fakeTwitch{resp: helixResponse(200, `{"data":[{"is_sent":true,"message_id":"msg-😀"}]}`)}
	logger := &fakeLogger{}
	activity := &fakeActivity{}
	env := rolesTestEnv(twitch, logger, &fakeClock{now: now}, nil)
	sender := NewSender(env, activity)
	text := "¡Hola ñandú 😀 日本語!"
	result := sender.SendChatMessage(context.Background(), "chan-42", text)
	if result.Error || result.Message != "Message sent" || result.Status != 200 ||
		result.Type != "success" || result.Outcome != "sent" || result.MessageID != "msg-😀" {
		t.Fatalf("result = %+v", result)
	}
	calls := twitch.recorded()
	if len(calls) != 1 {
		t.Fatalf("twitch calls = %d, want 1", len(calls))
	}
	call := calls[0]
	if call.auth != (platform.TwitchAuth{Kind: platform.TwitchAuthApp}) ||
		call.method != "POST" || call.path != "chat/messages" || call.query != nil {
		t.Fatalf("call = %+v", call)
	}
	body, ok := call.body.(chatMessageBody)
	if !ok {
		t.Fatalf("body type = %T", call.body)
	}
	if body.BroadcasterID != "chan-42" || body.SenderID != "698614112" ||
		body.Message != text || !body.ForSourceOnly {
		t.Fatalf("body = %+v", body)
	}
	events := activity.recorded()
	if len(events) != 1 {
		t.Fatalf("activity = %+v", events)
	}
	event := events[0]
	if event.ChannelID != "chan-42" || event.Text != text || event.Origin != "system" ||
		event.Outcome != "ok" || event.Reason != "" || event.MessageID != "msg-😀" ||
		!event.HasDuration || event.DurationMs != 0 {
		t.Fatalf("event = %+v", event)
	}
	if len(logger.records()) != 0 {
		t.Fatalf("unexpected logs = %+v", logger.records())
	}
}

func TestSendChatMessageRejectedAndHeldKeepTwitchMessage(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	t.Run("non-2xx rejected", func(t *testing.T) {
		twitch := &fakeTwitch{resp: helixResponse(400, `{"error":"Bad Request","message":"msg rejected ñandú 😀","status":400}`)}
		logger := &fakeLogger{}
		activity := &fakeActivity{}
		sender := NewSender(rolesTestEnv(twitch, logger, &fakeClock{now: now}, nil), activity)
		result := sender.SendChatMessage(context.Background(), "chan-1", "hola 😀")
		if !result.Error || result.Message != "msg rejected ñandú 😀" || result.Status != 400 ||
			result.Type != "Bad Request" || result.Outcome != "rejected" ||
			result.TwitchMessage != "msg rejected ñandú 😀" {
			t.Fatalf("result = %+v", result)
		}
		events := activity.recorded()
		if len(events) != 1 || events[0].Outcome != "failed" || events[0].Reason != "twitch_rejected" ||
			events[0].HTTPStatus != 400 || events[0].TwitchMessage != "msg rejected ñandú 😀" {
			t.Fatalf("activity = %+v", events)
		}
		logs := logger.records()
		if len(logs) != 1 || logs[0].fields["function"] != "sendTwitchChatMessage.twitchRejected" ||
			logs[0].fields["httpStatus"] != 400 || logs[0].fields["twitchMessage"] != "msg rejected ñandú 😀" {
			t.Fatalf("logs = %+v", logs)
		}
	})
	t.Run("held for moderation", func(t *testing.T) {
		twitch := &fakeTwitch{resp: helixResponse(200, `{"data":[{"is_sent":false,"message_id":"m2","drop_reason":{"message":"Automod 😀"}}]}`)}
		logger := &fakeLogger{}
		activity := &fakeActivity{}
		sender := NewSender(rolesTestEnv(twitch, logger, &fakeClock{now: now}, nil), activity)
		result := sender.SendChatMessage(context.Background(), "chan-1", "risky")
		if !result.Error || result.Message != "Message held for moderation review by Twitch" ||
			result.Status != 200 || result.Type != "held_for_moderation" || result.Outcome != "held" ||
			result.MessageID != "m2" || result.TwitchMessage != "Automod 😀" {
			t.Fatalf("result = %+v", result)
		}
		events := activity.recorded()
		if len(events) != 1 || events[0].Outcome != "blocked" ||
			events[0].Reason != "held_for_moderation" || events[0].MessageID != "m2" ||
			events[0].TwitchMessage != "Automod 😀" {
			t.Fatalf("activity = %+v", events)
		}
		logs := logger.records()
		if len(logs) != 1 || logs[0].fields["function"] != "sendTwitchChatMessage.heldForModeration" ||
			logs[0].fields["twitchMessageId"] != "m2" || logs[0].fields["twitchIsSent"] != false {
			t.Fatalf("logs = %+v", logs)
		}
	})
}

func TestSendChatMessageProviderErrors(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	t.Run("missing app token", func(t *testing.T) {
		twitch := &fakeTwitch{err: &twitchclient.AuthError{
			Kind:    platform.TwitchAuthApp,
			Status:  500,
			Message: "Failed to get Twitch app token",
		}}
		logger := &fakeLogger{}
		activity := &fakeActivity{}
		sender := NewSender(rolesTestEnv(twitch, logger, &fakeClock{now: now}, nil), activity)
		result := sender.SendChatMessage(context.Background(), "chan-1", "hola")
		if !result.Error || result.Message != "Failed to get Twitch app token" ||
			result.Outcome != "no_token" || result.Status != 500 || result.Type != "error" {
			t.Fatalf("result = %+v", result)
		}
		event := activity.recorded()[0]
		if event.Outcome != "failed" || event.Reason != "no_token" {
			t.Fatalf("activity = %+v", event)
		}
		log := logger.records()[0]
		if log.fields["function"] != "sendTwitchChatMessage.getAppToken" ||
			log.fields["error"] != "Failed to get Twitch app token" {
			t.Fatalf("log = %+v", log)
		}
	})
	t.Run("provider transport error", func(t *testing.T) {
		twitch := &fakeTwitch{err: errors.New("network down 😀")}
		logger := &fakeLogger{}
		activity := &fakeActivity{}
		sender := NewSender(rolesTestEnv(twitch, logger, &fakeClock{now: now}, nil), activity)
		result := sender.SendChatMessage(context.Background(), "chan-1", "hola")
		if !result.Error || result.Message != "Error sending Twitch chat message" ||
			result.Outcome != "exception" || result.Reason != "network down 😀" || result.Status != 500 {
			t.Fatalf("result = %+v", result)
		}
		event := activity.recorded()[0]
		if event.Outcome != "failed" || event.Reason != "exception" || event.HasDuration {
			t.Fatalf("activity = %+v", event)
		}
		log := logger.records()[0]
		if log.fields["error"] != "network down 😀" || log.fields["function"] != "sendTwitchChatMessage" {
			t.Fatalf("log = %+v", log)
		}
	})
	t.Run("invalid json response", func(t *testing.T) {
		twitch := &fakeTwitch{resp: helixResponse(200, "not json")}
		logger := &fakeLogger{}
		sender := NewSender(rolesTestEnv(twitch, logger, &fakeClock{now: now}, nil), nil)
		result := sender.SendChatMessage(context.Background(), "chan-1", "hola")
		if !result.Error || result.Outcome != "exception" || !strings.Contains(result.Reason, "invalid character") {
			t.Fatalf("result = %+v", result)
		}
	})
}

func TestSendChatMessagePreviewIsRuneSafe(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	twitch := &fakeTwitch{resp: helixResponse(400, `{"error":"Bad","message":"rejected","status":400}`)}
	logger := &fakeLogger{}
	sender := NewSender(rolesTestEnv(twitch, logger, &fakeClock{now: now}, nil), nil)
	text := strings.Repeat("😀ñ", 100)
	result := sender.SendChatMessage(context.Background(), "chan-1", text)
	if !result.Error {
		t.Fatalf("result = %+v", result)
	}
	body := twitch.recorded()[0].body.(chatMessageBody)
	if body.Message != text {
		t.Fatalf("body message changed")
	}
	preview, _ := logger.records()[0].fields["messagePreview"].(string)
	if !utf8.ValidString(preview) || utf8.RuneCountInString(preview) != 120 {
		t.Fatalf("preview runes=%d valid=%v preview=%q", utf8.RuneCountInString(preview), utf8.ValidString(preview), preview)
	}
}

func TestSendChatMessageEmptyMessageSkipsTwitch(t *testing.T) {
	twitch := &fakeTwitch{}
	sender := NewSender(rolesTestEnv(twitch, &fakeLogger{}, &fakeClock{now: time.Unix(0, 0).UTC()}, nil), nil)
	result := sender.SendChatMessage(context.Background(), "chan-1", "   \n\t")
	if result.Error || result.Message != "AST message delivered" || len(twitch.recorded()) != 0 {
		t.Fatalf("result = %+v calls = %d", result, len(twitch.recorded()))
	}
}
