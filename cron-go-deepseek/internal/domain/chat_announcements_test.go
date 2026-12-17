package domain

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

type chatSendCall struct {
	channelID string
	message   string
	context   *ChatSendMessageContext
}

type chatDepsFake struct {
	calls []string

	streamer    *ChatStreamerState
	streamerErr error
	config      *ChatEventsubConfig
	configErr   error
	configTypes []string
	bitsRules   []ChatBitsRule
	bitsErr     error
	skipLegacy  bool
	skipErr     error
	followCount int64
	followErr   error
	suppress    bool
	suppressErr error
	sendResult  ChatSendResult
	sendErr     error
	sends       []chatSendCall
	commands    bool
	commandsErr error
	language    string
	languageErr error
	newer       bool
	newerErr    error
	alerts      []ChatAlert
	alertErr    error
}

func baseChatDeps() *chatDepsFake {
	return &chatDepsFake{
		streamer: &ChatStreamerState{
			ChatEnabled:         "true",
			Actived:             "true",
			HasPermissions:      "true",
			RefreshToken:        "refresh-token",
			UpToDatePermissions: "true",
		},
		config: &ChatEventsubConfig{
			Enabled:       true,
			Message:       "Configured message",
			Type:          "channel.follow",
			CheerTiers:    []any{},
			HasCheerTiers: true,
		},
		followCount: 4,
		language:    "en",
		commands:    true,
		sendResult:  ChatSendResult{Error: false, Message: "Message sent", Status: 200, Type: "success", Sent: 1},
	}
}

func (f *chatDepsFake) GetStreamer(_ context.Context, channelID string) (*ChatStreamerState, error) {
	f.calls = append(f.calls, "streamer:"+channelID)
	return f.streamer, f.streamerErr
}

func (f *chatDepsFake) GetEventsubConfig(_ context.Context, channelID, originalEventType string) (*ChatEventsubConfig, error) {
	f.calls = append(f.calls, "config:"+channelID+":"+originalEventType)
	f.configTypes = append(f.configTypes, originalEventType)
	return f.config, f.configErr
}

func (f *chatDepsFake) GetBitsRules(_ context.Context, channelID string, _ ChatEventsubConfig) ([]ChatBitsRule, error) {
	f.calls = append(f.calls, "bits:"+channelID)
	return f.bitsRules, f.bitsErr
}

func (f *chatDepsFake) ShouldSkipLegacyBits(_ context.Context, _ Envelope, original string) (bool, error) {
	f.calls = append(f.calls, "legacy:"+original)
	return f.skipLegacy, f.skipErr
}

func (f *chatDepsFake) IncrementFollowCount(_ context.Context, channelID, eventKey string) (int64, error) {
	f.calls = append(f.calls, "count:"+channelID+":"+eventKey)
	return f.followCount, f.followErr
}

func (f *chatDepsFake) ShouldSuppressFollowAlerts(_ context.Context, channelID, eventID string) (bool, error) {
	f.calls = append(f.calls, "suppress:"+channelID+":"+eventID)
	return f.suppress, f.suppressErr
}

func (f *chatDepsFake) SendMessage(_ context.Context, channelID, message string, sendContext *ChatSendMessageContext) (ChatSendResult, error) {
	f.calls = append(f.calls, "send:"+channelID+":"+message)
	f.sends = append(f.sends, chatSendCall{channelID: channelID, message: message, context: sendContext})
	return f.sendResult, f.sendErr
}

func (f *chatDepsFake) HasCommands(_ context.Context, channelID string) (bool, error) {
	f.calls = append(f.calls, "commands:"+channelID)
	return f.commands, f.commandsErr
}

func (f *chatDepsFake) GetLanguage(_ context.Context, channelID string) (string, error) {
	f.calls = append(f.calls, "language:"+channelID)
	return f.language, f.languageErr
}

func (f *chatDepsFake) HasNewerLifecycleEvent(_ context.Context, event Envelope) (bool, error) {
	f.calls = append(f.calls, "newer:"+event.EventKey)
	return f.newer, f.newerErr
}

func (f *chatDepsFake) RecordAlert(_ context.Context, alert ChatAlert) error {
	f.alerts = append(f.alerts, alert)
	return f.alertErr
}

func chatTestEvent(eventType, original string, eventData bson.M, source string) Envelope {
	if source == "" {
		source = "twitch-eventsub"
	}
	payloadEvent := bson.M{"broadcaster_user_id": "channel-1"}
	if eventData == nil {
		eventData = bson.M{}
	}
	merged := bson.M{}
	for key, value := range payloadEvent {
		merged[key] = value
	}
	for key, value := range eventData {
		merged[key] = value
	}
	occurred := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	return Envelope{
		EventKey:      "event:" + original,
		Source:        source,
		SourceEventID: "source:" + original,
		Type:          eventType,
		Topic:         TopicChannel,
		SchemaVersion: 1,
		ChannelID:     "channel-1",
		OccurredAt:    occurred,
		JournaledAt:   occurred,
		Payload:       bson.M{"event": merged},
		Metadata:      bson.M{"originalEventType": original, "durableChatHandled": true},
		ExpiresAt:     occurred.Add(30 * 24 * time.Hour),
	}
}

func TestChatAnnouncementsGuardsDoNotLoadDependenciesOrWriteRows(t *testing.T) {
	for _, testCase := range []struct {
		name  string
		event Envelope
	}{
		{"test source", chatTestEvent("stream.started", "stream.online", nil, "twitch-eventsub-test")},
		{"unsupported type", chatTestEvent("channel.raid.received", "channel.raid", nil, "twitch-eventsub")},
		{"missing durable marker", func() Envelope {
			event := chatTestEvent("stream.started", "stream.online", nil, "twitch-eventsub")
			event.Metadata = bson.M{"originalEventType": "stream.online"}
			return event
		}()},
		{"non-true durable marker", func() Envelope {
			event := chatTestEvent("stream.started", "stream.online", nil, "twitch-eventsub")
			event.Metadata["durableChatHandled"] = "true"
			return event
		}()},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			deps := baseChatDeps()
			if err := NewChatAnnouncementsHandler(deps).Handle(context.Background(), testCase.event); err != nil {
				t.Fatalf("Handle error = %v", err)
			}
			if len(deps.calls) != 0 || len(deps.alerts) != 0 {
				t.Fatalf("calls = %#v alerts = %#v", deps.calls, deps.alerts)
			}
		})
	}
}

func TestChatAnnouncementsMissingChannelAndFilteredRows(t *testing.T) {
	deps := baseChatDeps()
	event := chatTestEvent("channel.follow.received", "channel.follow", nil, "twitch-eventsub")
	event.ChannelID = ""
	if err := NewChatAnnouncementsHandler(deps).Handle(context.Background(), event); err == nil ||
		err.Error() != "Chat announcements require a channel identity" {
		t.Fatalf("missing channel err = %v", err)
	}

	// Unsupported notice and foreign shared-chat copies produce no alert row.
	for _, filtered := range []Envelope{
		chatTestEvent("channel.chat.notification", "channel.chat.notification", bson.M{"notice_type": "resub"}, "twitch-eventsub"),
		chatTestEvent("channel.chat.notification", "channel.chat.notification", bson.M{
			"notice_type": "watch_streak", "source_broadcaster_user_id": "other-channel",
		}, "twitch-eventsub"),
	} {
		deps := baseChatDeps()
		if err := NewChatAnnouncementsHandler(deps).Handle(context.Background(), filtered); err != nil {
			t.Fatalf("filtered error = %v", err)
		}
		if len(deps.calls) != 0 || len(deps.alerts) != 0 {
			t.Fatalf("filtered calls = %#v alerts = %#v", deps.calls, deps.alerts)
		}
	}
}

func TestChatAnnouncementWatchStreakAndModiversaryDefaults(t *testing.T) {
	for _, language := range []string{"en", "es"} {
		for _, message := range []string{"", WatchStreakMessages["en"], WatchStreakMessages["es"]} {
			deps := baseChatDeps()
			deps.language = language
			deps.config = &ChatEventsubConfig{Enabled: true, Message: message, Type: "channel.chat.notification", CheerTiers: []any{}}
			event := chatTestEvent("channel.chat.notification", "channel.chat.notification", bson.M{
				"notice_type": "watch_streak", "chatter_user_name": "Viewer", "watch_streak": bson.M{"streak_count": 5},
			}, "twitch-eventsub")
			if err := NewChatAnnouncementsHandler(deps).Handle(context.Background(), event); err != nil {
				t.Fatalf("Handle error = %v", err)
			}
			if len(deps.sends) != 1 || deps.sends[0].message != WatchStreakMessages[language] {
				t.Fatalf("language=%s input=%q sends=%#v", language, message, deps.sends)
			}
			ctx := deps.sends[0].context
			if ctx == nil || ctx.Effect == nil || ctx.Effect.OriginID != event.EventKey || ctx.EventData["notice_type"] != "watch_streak" {
				t.Fatalf("send context = %#v", ctx)
			}
			if len(deps.alerts) != 1 || deps.alerts[0].Decision.Outcome != "ok" ||
				deps.alerts[0].Data["notice"] != "watch_streak" || deps.alerts[0].Type != "channel.chat.notification" {
				t.Fatalf("alerts = %#v", deps.alerts)
			}
		}
	}

	// Modiversary uses its own localized default and custom message.
	for _, language := range []string{"en", "es"} {
		for _, custom := range []string{"", ModiversaryMessages["en"], ModiversaryMessages["es"], "Custom $(twitch.modiversary)"} {
			deps := baseChatDeps()
			deps.language = language
			deps.config = &ChatEventsubConfig{
				Enabled: true, Message: "Existing custom streak", Type: "channel.chat.notification",
				ModiversaryMessage: custom,
			}
			event := chatTestEvent("channel.chat.notification", "channel.chat.notification", bson.M{
				"notice_type": "modiversary", "modiversary": bson.M{"months": 24},
			}, "twitch-eventsub")
			if err := NewChatAnnouncementsHandler(deps).Handle(context.Background(), event); err != nil {
				t.Fatalf("Handle error = %v", err)
			}
			want := ModiversaryMessages[language]
			if strings.HasPrefix(custom, "Custom") {
				want = custom
			}
			if len(deps.sends) != 1 || deps.sends[0].message != want {
				t.Fatalf("language=%s custom=%q sends=%#v want=%q", language, custom, deps.sends, want)
			}
		}
	}
}

func TestChatAnnouncementNoticeControlsAndLanguageLookup(t *testing.T) {
	falseValue := false
	deps := baseChatDeps()
	deps.config = &ChatEventsubConfig{Enabled: true, Type: "channel.chat.notification", WatchStreakEnabled: &falseValue}
	event := chatTestEvent("channel.chat.notification", "channel.chat.notification", bson.M{"notice_type": "watch_streak"}, "twitch-eventsub")
	if err := NewChatAnnouncementsHandler(deps).Handle(context.Background(), event); err != nil {
		t.Fatalf("Handle error = %v", err)
	}
	if len(deps.sends) != 0 || len(deps.alerts) != 1 || deps.alerts[0].Decision.Reason != "empty_message" {
		t.Fatalf("sends=%#v alerts=%#v", deps.sends, deps.alerts)
	}
	hasLanguage := false
	for _, call := range deps.calls {
		if strings.HasPrefix(call, "language:") {
			hasLanguage = true
		}
	}
	if !hasLanguage {
		t.Fatalf("getLanguage must run before resolving a disabled notice: %#v", deps.calls)
	}
}

func TestChatAnnouncementBitsRulesArgumentsAndAnonymousMessage(t *testing.T) {
	config := &ChatEventsubConfig{
		Enabled: true, Message: "Default cheer", Type: "channel.bits.use",
		CheerTiers: []any{}, HasCheerTiers: true,
	}
	for _, message := range []any{bson.M{"text": "Hello from bits", "fragments": bson.A{}}, "Hello from bits", nil} {
		deps := baseChatDeps()
		deps.config = config
		deps.bitsRules = []ChatBitsRule{{
			ID: "tier-1", Name: "Rias", Enabled: true, Min: 5, Max: int64Ptr(10000),
			Chat: ChatBitsChat{Mode: "custom", Message: "$(tts.fish rias_gremory &t)"}, Alert: true,
		}}
		eventData := bson.M{
			"bits": 5, "user_name": "Viewer", "user_login": "viewer",
		}
		expectedArgument := "Hello from bits"
		if message != nil {
			eventData["message"] = message
		} else {
			expectedArgument = ""
		}
		event := chatTestEvent("channel.bits.received", "channel.bits.use", eventData, "twitch-eventsub")
		if err := NewChatAnnouncementsHandler(deps).Handle(context.Background(), event); err != nil {
			t.Fatalf("Handle error = %v", err)
		}
		if len(deps.sends) != 1 {
			t.Fatalf("sends = %#v", deps.sends)
		}
		send := deps.sends[0]
		if send.message != "$(tts.fish rias_gremory &t)" || send.context.Argument == nil ||
			*send.context.Argument != expectedArgument || !send.context.LiteralArguments {
			t.Fatalf("send = %#v", send)
		}
		if send.context.Variables["bits"] != "5" || send.context.Variables["user"] != "Viewer" ||
			send.context.Variables["userLogin"] != "viewer" {
			t.Fatalf("variables = %#v", send.context.Variables)
		}
		// Default config type fallback is not needed because type is provided.
		if send.context.Effect.ScopeID != "eventsub:channel.bits.use:channel.bits.use" {
			t.Fatalf("scope = %q", send.context.Effect.ScopeID)
		}
	}

	// An empty matching silent rule suppresses the default message.
	deps := baseChatDeps()
	deps.config = &ChatEventsubConfig{Enabled: true, Message: "Default cheer", Type: "channel.bits.use"}
	deps.bitsRules = []ChatBitsRule{{
		ID: "quiet", Enabled: true, Min: 1, Max: int64Ptr(99),
		Chat: ChatBitsChat{Mode: "custom", Message: ""},
	}}
	if err := NewChatAnnouncementsHandler(deps).Handle(context.Background(), chatTestEvent(
		"channel.bits.received", "channel.bits.use", bson.M{"bits": 10}, "twitch-eventsub",
	)); err != nil {
		t.Fatalf("Handle error = %v", err)
	}
	if len(deps.sends) != 0 || len(deps.alerts) != 1 || deps.alerts[0].Decision.Reason != "empty_message" {
		t.Fatalf("sends=%#v alerts=%#v", deps.sends, deps.alerts)
	}

	// Anonymous cheers use the configured message or the Spanish default.
	for _, configMessage := range []string{"", "Custom anonymous"} {
		deps := baseChatDeps()
		deps.config = &ChatEventsubConfig{Enabled: true, Message: configMessage, Type: "channel.bits.use"}
		if err := NewChatAnnouncementsHandler(deps).Handle(context.Background(), chatTestEvent(
			"channel.bits.received", "channel.bits.use", bson.M{"bits": 10, "is_anonymous": true}, "twitch-eventsub",
		)); err != nil {
			t.Fatalf("Handle error = %v", err)
		}
		want := "Gracias por los 10 bits Anonimo!"
		if configMessage != "" {
			want = configMessage
		}
		if len(deps.sends) != 1 || deps.sends[0].message != want {
			t.Fatalf("anonymous sends=%#v want=%q", deps.sends, want)
		}
	}
}

func TestChatAnnouncementLegacyBitsSkipWritesNoAlertRow(t *testing.T) {
	deps := baseChatDeps()
	deps.skipLegacy = true
	event := chatTestEvent("channel.bits.received", "channel.cheer", bson.M{"bits": 100}, "twitch-eventsub")
	if err := NewChatAnnouncementsHandler(deps).Handle(context.Background(), event); err != nil {
		t.Fatalf("Handle error = %v", err)
	}
	if len(deps.alerts) != 0 || len(deps.sends) != 0 {
		t.Fatalf("alerts=%#v sends=%#v", deps.alerts, deps.sends)
	}
	// Legacy suppression is checked before config loading.
	for _, call := range deps.calls {
		if strings.HasPrefix(call, "config:") {
			t.Fatalf("config loaded after legacy skip: %#v", deps.calls)
		}
	}
}

func TestChatAnnouncementFollowCountSuppressionAndEmptyRows(t *testing.T) {
	deps := baseChatDeps()
	deps.config = &ChatEventsubConfig{Enabled: true, Message: "Thanks for following", Type: "channel.follow", TodayFollows: true}
	event := chatTestEvent("channel.follow.received", "channel.follow", bson.M{
		"user_name": "Follower", "user_login": "follower",
	}, "twitch-eventsub")
	if err := NewChatAnnouncementsHandler(deps).Handle(context.Background(), event); err != nil {
		t.Fatalf("Handle error = %v", err)
	}
	if len(deps.sends) != 1 || deps.sends[0].message != "Thanks for following (Follow #4)" {
		t.Fatalf("sends = %#v", deps.sends)
	}
	if deps.sends[0].context.Variables["count"] != "4" ||
		deps.sends[0].context.Variables["user"] != "Follower" ||
		deps.sends[0].context.Variables["userLogin"] != "follower" {
		t.Fatalf("variables = %#v", deps.sends[0].context.Variables)
	}

	// Suppression still increments count and passes the stable event key.
	deps = baseChatDeps()
	deps.suppress = true
	if err := NewChatAnnouncementsHandler(deps).Handle(context.Background(), event); err != nil {
		t.Fatalf("Handle error = %v", err)
	}
	if len(deps.sends) != 0 || len(deps.alerts) != 1 || deps.alerts[0].Decision.Outcome != "skipped" ||
		deps.alerts[0].Decision.Reason != "follow_defense" {
		t.Fatalf("alerts=%#v sends=%#v", deps.alerts, deps.sends)
	}
	foundCount := false
	for _, call := range deps.calls {
		if call == "count:channel-1:event:channel.follow" {
			foundCount = true
		}
	}
	if !foundCount {
		t.Fatalf("follow count not incremented: %#v", deps.calls)
	}

	// Empty alert still increments the follow count but skips suppression.
	deps = baseChatDeps()
	deps.config = &ChatEventsubConfig{Enabled: true, Message: "  ", Type: "channel.follow"}
	if err := NewChatAnnouncementsHandler(deps).Handle(context.Background(), event); err != nil {
		t.Fatalf("Handle error = %v", err)
	}
	if len(deps.alerts) != 1 || deps.alerts[0].Decision.Reason != "empty_message" {
		t.Fatalf("alerts = %#v", deps.alerts)
	}
	for _, call := range deps.calls {
		if strings.HasPrefix(call, "suppress:") {
			t.Fatalf("suppression called for empty message: %#v", deps.calls)
		}
	}
}

func TestChatAnnouncementLifecycleStaleAndOwnerConfigGates(t *testing.T) {
	// Stale online and offline lifecycle events record a skipped row, run the
	// lifecycle guard and never load streamer or send.
	for _, testCase := range []struct {
		eventType string
		original  string
	}{
		{"stream.started", "stream.online"},
		{"stream.ended", "stream.offline"},
	} {
		t.Run("stale "+testCase.eventType, func(t *testing.T) {
			deps := baseChatDeps()
			deps.newer = true
			if err := NewChatAnnouncementsHandler(deps).Handle(context.Background(), chatTestEvent(
				testCase.eventType, testCase.original, nil, "twitch-eventsub",
			)); err != nil {
				t.Fatalf("Handle error = %v", err)
			}
			if len(deps.alerts) != 1 || deps.alerts[0].Decision.Reason != "stale" ||
				deps.alerts[0].Type != testCase.original {
				t.Fatalf("alerts = %#v", deps.alerts)
			}
			if len(deps.sends) != 0 {
				t.Fatalf("stale event sent: %#v", deps.sends)
			}
			sawGuard := false
			for _, call := range deps.calls {
				if strings.HasPrefix(call, "newer:") {
					sawGuard = true
				}
				if strings.HasPrefix(call, "streamer:") {
					t.Fatalf("streamer loaded after stale skip: %#v", deps.calls)
				}
			}
			if !sawGuard {
				t.Fatalf("lifecycle guard not called: %#v", deps.calls)
			}
		})
	}

	// Fresh offline lifecycle events run the guard, and original type mapping
	// drives the config lookup and announcement.
	deps := baseChatDeps()
	if err := NewChatAnnouncementsHandler(deps).Handle(context.Background(), chatTestEvent(
		"stream.ended", "", nil, "twitch-eventsub",
	)); err != nil {
		t.Fatalf("Handle error = %v", err)
	}
	if len(deps.configTypes) != 1 || deps.configTypes[0] != "stream.offline" {
		t.Fatalf("config types = %#v", deps.configTypes)
	}
	if len(deps.sends) != 1 || deps.sends[0].message != "Configured message" {
		t.Fatalf("offline sends = %#v", deps.sends)
	}
	sawGuard := false
	for _, call := range deps.calls {
		if strings.HasPrefix(call, "newer:") {
			sawGuard = true
		}
	}
	if !sawGuard {
		t.Fatalf("offline lifecycle guard not called: %#v", deps.calls)
	}

	// Deleted account produces no row; chat disabled and config disabled rows.
	deps = baseChatDeps()
	deps.streamer = nil
	if err := NewChatAnnouncementsHandler(deps).Handle(context.Background(), chatTestEvent(
		"channel.subscription.received", "channel.subscription.message", nil, "twitch-eventsub",
	)); err != nil {
		t.Fatalf("Handle error = %v", err)
	}
	if len(deps.alerts) != 0 {
		t.Fatalf("deleted account alerts = %#v", deps.alerts)
	}
	deps = baseChatDeps()
	deps.streamer.ChatEnabled = "false"
	if err := NewChatAnnouncementsHandler(deps).Handle(context.Background(), chatTestEvent(
		"stream.started", "stream.online", nil, "twitch-eventsub",
	)); err != nil {
		t.Fatalf("Handle error = %v", err)
	}
	if len(deps.alerts) != 1 || deps.alerts[0].Decision.Reason != "chat_disabled" {
		t.Fatalf("chat disabled alerts = %#v", deps.alerts)
	}
	deps = baseChatDeps()
	deps.config.Enabled = false
	if err := NewChatAnnouncementsHandler(deps).Handle(context.Background(), chatTestEvent(
		"stream.started", "stream.online", nil, "twitch-eventsub",
	)); err != nil {
		t.Fatalf("Handle error = %v", err)
	}
	if len(deps.alerts) != 1 || deps.alerts[0].Decision.Reason != "alert_disabled" {
		t.Fatalf("alert disabled alerts = %#v", deps.alerts)
	}
}

func TestChatAnnouncementEffectProvenanceUsesTwitchEventScope(t *testing.T) {
	deps := baseChatDeps()
	deps.config.ID = "cfg-id"
	deps.config.Type = "channel.follow"
	deps.config.Message = "Hello $(user)"
	event := chatTestEvent("channel.follow.received", "channel.follow", bson.M{
		"user_id": "42", "user_login": "viewer", "user_name": "Viewer",
	}, "twitch-eventsub")
	if err := NewChatAnnouncementsHandler(deps).Handle(context.Background(), event); err != nil {
		t.Fatalf("Handle error = %v", err)
	}
	effect := deps.sends[0].context.Effect
	if effect == nil || effect.OriginKind != "twitch-event" || effect.OriginID != event.EventKey ||
		effect.ScopeID != "eventsub:cfg-id:channel.follow" ||
		effect.OccurredAt != "2026-09-03T12:00:00.000Z" ||
		effect.ActorUserID != "42" || effect.ActorDisplayName != "Viewer" ||
		effect.ChannelID != "channel-1" {
		t.Fatalf("effect = %#v", effect)
	}
	// Fallback actor identity and config type when no IDs are present.
	deps = baseChatDeps()
	deps.config.ID = ""
	deps.config.Type = "channel.follow"
	if err := NewChatAnnouncementsHandler(deps).Handle(context.Background(), chatTestEvent(
		"channel.follow.received", "channel.follow", bson.M{"user_login": "viewer"}, "twitch-eventsub",
	)); err != nil {
		t.Fatalf("Handle error = %v", err)
	}
	fallback := deps.sends[0].context.Effect
	if fallback.ScopeID != "eventsub:channel.follow:channel.follow" ||
		fallback.ActorUserID != "channel-1" || fallback.ActorDisplayName != "" {
		t.Fatalf("fallback effect = %#v", fallback)
	}
	// A test source never reaches this handler; other non-production sources
	// still preserve the baseline no-authority behavior.
	deps = baseChatDeps()
	if err := NewChatAnnouncementsHandler(deps).Handle(context.Background(), chatTestEvent(
		"channel.follow.received", "channel.follow", bson.M{"user_name": "Viewer"}, "other-source",
	)); err != nil {
		t.Fatalf("Handle error = %v", err)
	}
	if deps.sends[0].context.Effect != nil {
		t.Fatalf("non-production source effect = %#v", deps.sends[0].context.Effect)
	}
}

func TestChatAnnouncementSendFailuresAndAlertRows(t *testing.T) {
	event := chatTestEvent("channel.follow.received", "channel.follow", bson.M{
		"user_id": "42", "user_login": "viewer", "user_name": "Viewer",
	}, "twitch-eventsub")

	// Provider error result records failed/send_failed with the error detail and
	// returns the baseline composite error.
	deps := baseChatDeps()
	deps.sendResult = ChatSendResult{Error: true, Message: "provider unavailable"}
	err := NewChatAnnouncementsHandler(deps).Handle(context.Background(), event)
	if err == nil || err.Error() != "Sending channel.follow chat announcement failed: provider unavailable" {
		t.Fatalf("provider err = %v", err)
	}
	if len(deps.alerts) != 1 || deps.alerts[0].Decision.Outcome != "failed" ||
		deps.alerts[0].Decision.Reason != "send_failed" || deps.alerts[0].Decision.ErrorText == nil ||
		*deps.alerts[0].Decision.ErrorText != "provider unavailable" {
		t.Fatalf("failed alerts = %#v", deps.alerts)
	}

	// Online and offline lifecycle provider failures each attempt one send,
	// record one failed row and reject for delivery retry.
	for _, testCase := range []struct {
		eventType string
		original  string
	}{
		{"stream.started", "stream.online"},
		{"stream.ended", "stream.offline"},
	} {
		deps := baseChatDeps()
		deps.sendResult = ChatSendResult{Error: true, Message: "provider unavailable"}
		err := NewChatAnnouncementsHandler(deps).Handle(context.Background(),
			chatTestEvent(testCase.eventType, testCase.original, nil, "twitch-eventsub"))
		want := "Sending " + testCase.original + " chat announcement failed: provider unavailable"
		if err == nil || err.Error() != want {
			t.Fatalf("%s provider err = %v", testCase.eventType, err)
		}
		if len(deps.sends) != 1 || len(deps.alerts) != 1 ||
			deps.alerts[0].Type != testCase.original ||
			deps.alerts[0].Decision.Outcome != "failed" ||
			deps.alerts[0].Decision.Reason != "send_failed" {
			t.Fatalf("%s sends=%#v alerts=%#v", testCase.eventType, deps.sends, deps.alerts)
		}
	}

	// Held-for-moderation result is recorded as blocked and still rejects.
	deps = baseChatDeps()
	deps.sendResult = ChatSendResult{Error: true, Type: "held_for_moderation", Message: "Message held for moderation review by Twitch"}
	err = NewChatAnnouncementsHandler(deps).Handle(context.Background(), event)
	if err == nil || !strings.Contains(err.Error(), "Message held for moderation review by Twitch") {
		t.Fatalf("held err = %v", err)
	}
	if len(deps.alerts) != 1 || deps.alerts[0].Decision.Outcome != "blocked" ||
		deps.alerts[0].Decision.Reason != "held_for_moderation" || deps.alerts[0].Decision.HasError {
		t.Fatalf("held alerts = %#v", deps.alerts)
	}

	// Thrown send error is rethrown as the same error object and noted.
	thrown := errors.New("socket hang up")
	deps = baseChatDeps()
	deps.sendErr = thrown
	err = NewChatAnnouncementsHandler(deps).Handle(context.Background(), event)
	if !errors.Is(err, thrown) {
		t.Fatalf("thrown err = %v", err)
	}
	if len(deps.alerts) != 1 || deps.alerts[0].Decision.Outcome != "failed" ||
		deps.alerts[0].Decision.ErrorText == nil || *deps.alerts[0].Decision.ErrorText != "socket hang up" {
		t.Fatalf("thrown alerts = %#v", deps.alerts)
	}

	// Empty rendered result maps to skipped/empty_message and succeeds.
	deps = baseChatDeps()
	deps.sendResult = ChatSendResult{Error: false, Message: "AST message delivered", Status: 200, Type: "success", Sent: 0}
	if err := NewChatAnnouncementsHandler(deps).Handle(context.Background(), event); err != nil {
		t.Fatalf("empty rendered err = %v", err)
	}
	if len(deps.alerts) != 1 || deps.alerts[0].Decision.Outcome != "skipped" ||
		deps.alerts[0].Decision.Reason != "empty_message" {
		t.Fatalf("empty rendered alerts = %#v", deps.alerts)
	}

	// Dependency errors propagate before any alert row is written.
	deps = baseChatDeps()
	deps.suppressErr = errors.New("cache write failed")
	if err := NewChatAnnouncementsHandler(deps).Handle(context.Background(), event); !errors.Is(err, deps.suppressErr) {
		t.Fatalf("suppress error = %v", err)
	}
	if len(deps.alerts) != 0 {
		t.Fatalf("alerts after dependency error = %#v", deps.alerts)
	}
}

func TestAccountHealthNotificationsLocalizationAndGates(t *testing.T) {
	event := chatTestEvent("stream.started", "stream.online", nil, "twitch-eventsub")

	cases := []struct {
		name     string
		streamer *ChatStreamerState
		language string
		want     string
	}{
		{
			name: "deactivated en",
			streamer: &ChatStreamerState{
				ChatEnabled: "true", Actived: "false", HasPermissions: "false",
			},
			language: "en",
			want:     "Your account got deactivated, please go ahead and reactivate your account on https://domdimabot.com to continue using the bot.",
		},
		{
			name: "deactivated es",
			streamer: &ChatStreamerState{
				ChatEnabled: "true", Actived: "false", HasPermissions: "false",
			},
			language: "es",
			want:     "Tu cuenta fue desactivada. Por favor reactiva tu cuenta en https://domdimabot.com para seguir usando el bot.",
		},
		{
			name: "missing permissions en",
			streamer: &ChatStreamerState{
				ChatEnabled: "true", Actived: "true", HasPermissions: "false",
			},
			language: "en",
			want:     "Your token has expired and the bot does not have permissions to manage your channel, please reauthenticate on the dashboard at https://domdimabot.com.",
		},
		{
			name: "empty refresh token es",
			streamer: &ChatStreamerState{
				ChatEnabled: "true", Actived: "true", HasPermissions: "true", RefreshToken: "",
			},
			language: "es",
			want:     "Tu token ha expirado y el bot no tiene permisos para gestionar tu canal. Por favor vuelve a autenticarte en el dashboard en https://domdimabot.com.",
		},
		{
			name: "new permissions en",
			streamer: &ChatStreamerState{
				ChatEnabled: "true", Actived: "true", HasPermissions: "true",
				RefreshToken: "token", UpToDatePermissions: "false",
			},
			language: "en",
			want:     "There are new features that require new permission access, please reauthenticate to give access to them at https://domdimabot.com.",
		},
		{
			name: "new permissions es",
			streamer: &ChatStreamerState{
				ChatEnabled: "true", Actived: "true", HasPermissions: "true",
				RefreshToken: "token", UpToDatePermissions: "false",
			},
			language: "es",
			want:     "Hay nuevas funciones que requieren nuevos permisos de acceso. Por favor vuelve a autenticarte para darles acceso en https://domdimabot.com.",
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			deps := baseChatDeps()
			deps.streamer = testCase.streamer
			deps.language = testCase.language
			if err := NewAccountHealthNotificationsHandler(deps).Handle(context.Background(), event); err != nil {
				t.Fatalf("Handle error = %v", err)
			}
			if len(deps.sends) != 1 || deps.sends[0].message != testCase.want || deps.sends[0].context != nil {
				t.Fatalf("sends = %#v want %q", deps.sends, testCase.want)
			}
			if len(deps.configTypes) != 1 || deps.configTypes[0] != "stream.online" {
				t.Fatalf("config types = %#v", deps.configTypes)
			}
		})
	}

	// Healthy account, chat disabled, disabled alert, no commands and stale
	// lifecycle events send nothing.
	for _, mutate := range []func(*chatDepsFake){
		func(d *chatDepsFake) {
			d.streamer = &ChatStreamerState{
				ChatEnabled: "true", Actived: "true", HasPermissions: "true",
				RefreshToken: "token", UpToDatePermissions: "true",
			}
		},
		func(d *chatDepsFake) { d.streamer.ChatEnabled = "false" },
		func(d *chatDepsFake) { d.config.Enabled = false },
		func(d *chatDepsFake) { d.commands = false },
		func(d *chatDepsFake) { d.newer = true },
		func(d *chatDepsFake) { d.streamer = nil },
	} {
		deps := baseChatDeps()
		deps.streamer.Actived = "false"
		mutate(deps)
		if err := NewAccountHealthNotificationsHandler(deps).Handle(context.Background(), event); err != nil {
			t.Fatalf("gated Handle error = %v", err)
		}
		if len(deps.sends) != 0 || len(deps.alerts) != 0 {
			t.Fatalf("gated sends=%#v alerts=%#v", deps.sends, deps.alerts)
		}
	}

	// Unsupported source/schema guards and channel identity error.
	deps := baseChatDeps()
	if err := NewAccountHealthNotificationsHandler(deps).Handle(context.Background(), chatTestEvent(
		"stream.started", "stream.online", nil, "twitch-eventsub-test",
	)); err != nil || len(deps.calls) != 0 {
		t.Fatalf("test source err=%v calls=%#v", err, deps.calls)
	}
	missing := event
	missing.ChannelID = ""
	if err := NewAccountHealthNotificationsHandler(deps).Handle(context.Background(), missing); err == nil ||
		err.Error() != "Account-health notifications require a channel identity" {
		t.Fatalf("missing channel err = %v", err)
	}
}

func TestAccountHealthSendFailuresPropagateForRetry(t *testing.T) {
	event := chatTestEvent("stream.started", "stream.online", nil, "twitch-eventsub")
	deps := baseChatDeps()
	deps.streamer = &ChatStreamerState{
		ChatEnabled: "true", Actived: "false", HasPermissions: "false",
	}
	deps.sendResult = ChatSendResult{Error: true, Message: "Twitch unavailable"}
	err := NewAccountHealthNotificationsHandler(deps).Handle(context.Background(), event)
	if err == nil || err.Error() != "Sending account health notification failed: Twitch unavailable" {
		t.Fatalf("send failure err = %v", err)
	}
	deps.sendResult = ChatSendResult{Error: true, Type: ""}
	err = NewAccountHealthNotificationsHandler(deps).Handle(context.Background(), event)
	if err == nil || err.Error() != "Sending account health notification failed: unknown error" {
		t.Fatalf("unknown failure err = %v", err)
	}
	deps.sendErr = errors.New("transport down")
	if err := NewAccountHealthNotificationsHandler(deps).Handle(context.Background(), event); !errors.Is(err, deps.sendErr) {
		t.Fatalf("send thrown err = %v", err)
	}
}

func TestChatNotificationDefaultsMultibyteAndLegacyTiers(t *testing.T) {
	if !IsSupportedChatNotice("watch_streak") || !IsSupportedChatNotice("modiversary") ||
		IsSupportedChatNotice("resub") || IsSupportedChatNotice(5) {
		t.Fatal("supported notice guard mismatch")
	}
	if got := ResolveWatchStreakMessage("Racha de ñ😀 $(twitch.streak)", "es"); got != "Racha de ñ😀 $(twitch.streak)" {
		t.Fatalf("custom multibyte watch streak = %q", got)
	}
	if got := ResolveWatchStreakMessage(WatchStreakMessages["en"], "es"); got != WatchStreakMessages["es"] {
		t.Fatalf("built-in override = %q", got)
	}
	if got := GetBitsMessageText(bson.M{"text": "Hola ñ😀"}); got != "Hola ñ😀" {
		t.Fatalf("bits message text = %q", got)
	}
	if got := GetBitsMessageText(bson.M{"text": 5}); got != "" {
		t.Fatalf("non-string bits message text = %q", got)
	}
	if !IsForeignSharedChatEvent("channel.chat.notification", map[string]any{"source_broadcaster_user_id": "other"}, "channel-1") ||
		IsForeignSharedChatEvent("channel.chat.notification", map[string]any{"source_broadcaster_user_id": "channel-1"}, "channel-1") ||
		IsForeignSharedChatEvent("stream.started", map[string]any{"source_broadcaster_user_id": "other"}, "channel-1") {
		t.Fatal("foreign shared chat event guard mismatch")
	}

	rules := RulesFromLegacyTiers([]any{
		map[string]any{"id": "tier-1", "name": " Nice ", "message": "Nice ñ😀", "minAmount": 69, "maxAmount": 69},
		map[string]any{"id": "tier 2", "name": "Quiet", "message": "", "min_amount": 0, "max_amount": 10},
		map[string]any{"name": "broken"},
	})
	if len(rules) != 2 || rules[0].ID != "tier-1" || rules[0].Name != "Nice" ||
		rules[0].Min != 69 || rules[0].Max == nil || *rules[0].Max != 69 ||
		rules[0].Chat.Mode != "custom" || rules[0].Chat.Message != "Nice ñ😀" {
		t.Fatalf("legacy rules[0] = %#v", rules)
	}
	if rules[1].ID != "legacy-2" || rules[1].Min != 1 || rules[1].Max == nil || *rules[1].Max != 10 ||
		rules[1].Chat.Mode != "silent" || rules[1].Chat.Message != "" {
		t.Fatalf("legacy rules[1] = %#v", rules[1])
	}

	// Multibyte messages clip by runes, never splitting UTF-8.
	long := strings.Repeat("ñ", MaxRuleMessage+3)
	clipped := RulesFromLegacyTiers([]any{map[string]any{
		"min_amount": 1, "max_amount": 2, "message": long,
	}})
	if len(clipped) != 1 || clipped[0].Chat.Message != strings.Repeat("ñ", MaxRuleMessage) {
		t.Fatalf("clipped rune count = %d", len([]rune(clipped[0].Chat.Message)))
	}

	// Most specific enabled rule wins regardless of order; silent returns "",
	// default returns the configured message.
	ruleSet := []ChatBitsRule{
		{ID: "any", Enabled: true, Min: 1, Max: nil, Chat: ChatBitsChat{Mode: "custom", Message: "any"}},
		{ID: "hundreds", Enabled: true, Min: 100, Max: int64Ptr(999), Chat: ChatBitsChat{Mode: "custom", Message: "hundreds"}},
		{ID: "thousand", Enabled: true, Min: 1000, Max: nil, Chat: ChatBitsChat{Mode: "custom", Message: "thousand"}},
		{ID: "nice", Enabled: true, Min: 69, Max: int64Ptr(69), Chat: ChatBitsChat{Mode: "custom", Message: "nice"}},
		{ID: "wide", Enabled: true, Min: 50, Max: int64Ptr(150), Chat: ChatBitsChat{Mode: "custom", Message: "wide"}},
	}
	for bits, want := range map[int]string{69: "nice", 120: "wide", 500: "hundreds", 5000: "thousand", 1: "any"} {
		if rule := MatchBitsRule(ruleSet, bits); rule == nil || rule.ID != want {
			t.Fatalf("bits %d matched %#v want %s", bits, rule, want)
		}
	}
	for _, bad := range []any{0, -5, 1.5, "100", nil} {
		if MatchBitsRule(ruleSet, bad) != nil {
			t.Fatalf("bad bits %#v matched", bad)
		}
	}
	modes := []ChatBitsRule{
		{ID: "custom", Enabled: true, Min: 1, Max: int64Ptr(10), Chat: ChatBitsChat{Mode: "custom", Message: "custom"}},
		{ID: "silent", Enabled: true, Min: 11, Max: int64Ptr(20), Chat: ChatBitsChat{Mode: "silent", Message: ""}},
		{ID: "default", Enabled: true, Min: 21, Max: int64Ptr(30), Chat: ChatBitsChat{Mode: "default", Message: ""}},
	}
	if BitsChatMessage(modes, "Thanks", 5) != "custom" ||
		BitsChatMessage(modes, "Thanks", 15) != "" ||
		BitsChatMessage(modes, "Thanks", 25) != "Thanks" ||
		BitsChatMessage(modes, "Thanks", 99) != "Thanks" {
		t.Fatal("bits message mode mismatch")
	}
}

func int64Ptr(value int64) *int64 {
	copy := value
	return &copy
}
