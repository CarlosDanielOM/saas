package announcements

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
)

type fakeDeps struct {
	calls  []string
	alerts []ast.ActivityInput

	getStreamer       func(ctx context.Context, channelID string) (*StreamerState, error)
	getEventsubConfig func(ctx context.Context, channelID, origType string) (*EventsubConfig, error)
	getBitsRules      func(ctx context.Context, channelID string, cfg *EventsubConfig) ([]BitsRule, error)
	shouldSkipLegacy  func(ctx context.Context, event domain.Event, origType string) (bool, error)
	incrementFollow   func(ctx context.Context, channelID, eventKey string) (int64, error)
	shouldSuppress    func(ctx context.Context, channelID, eventID string) (bool, error)
	sendMessage       func(ctx context.Context, channelID, message string, sendCtx *SendContext) (SendResult, error)
	hasCommands       func(ctx context.Context, channelID string) (bool, error)
	getLanguage       func(ctx context.Context, channelID string) (string, error)
	hasNewerLifecycle func(ctx context.Context, event domain.Event) (bool, error)
}

func newFakeDeps() *fakeDeps {
	d := &fakeDeps{}
	d.getStreamer = func(_ context.Context, channelID string) (*StreamerState, error) {
		d.calls = append(d.calls, "streamer:"+channelID)
		return &StreamerState{
			ChatEnabled:         true,
			Actived:             true,
			HasPermissions:      true,
			HasRefreshToken:     true,
			UpToDatePermissions: true,
		}, nil
	}
	d.getEventsubConfig = func(_ context.Context, channelID, origType string) (*EventsubConfig, error) {
		d.calls = append(d.calls, "config:"+channelID+":"+origType)
		cfg := defaultConfig(origType)
		cfg.ID = "cfg-1"
		cfg.Message = "Configured message"
		return cfg, nil
	}
	d.getBitsRules = func(_ context.Context, _ string, cfg *EventsubConfig) ([]BitsRule, error) {
		return RulesFromLegacyTiers(cfg.CheerTiers), nil
	}
	d.shouldSkipLegacy = func(context.Context, domain.Event, string) (bool, error) { return false, nil }
	d.incrementFollow = func(_ context.Context, channelID, eventKey string) (int64, error) {
		d.calls = append(d.calls, "count:"+channelID+":"+eventKey)
		return 4, nil
	}
	d.shouldSuppress = func(_ context.Context, channelID, _ string) (bool, error) {
		d.calls = append(d.calls, "suppress:"+channelID)
		return false, nil
	}
	d.sendMessage = func(_ context.Context, channelID, message string, _ *SendContext) (SendResult, error) {
		d.calls = append(d.calls, "send:"+channelID+":"+message)
		return SendResult{Error: false, Message: "Message sent", Type: "success", Status: 200, IsSent: true, MessageID: "tw-1", Sent: 1}, nil
	}
	d.hasCommands = func(_ context.Context, channelID string) (bool, error) {
		d.calls = append(d.calls, "commands:"+channelID)
		return true, nil
	}
	d.getLanguage = func(_ context.Context, channelID string) (string, error) {
		d.calls = append(d.calls, "language:"+channelID)
		return "en", nil
	}
	d.hasNewerLifecycle = func(context.Context, domain.Event) (bool, error) { return false, nil }
	return d
}

func (d *fakeDeps) GetStreamer(ctx context.Context, channelID string) (*StreamerState, error) {
	return d.getStreamer(ctx, channelID)
}
func (d *fakeDeps) GetEventsubConfig(ctx context.Context, channelID, origType string) (*EventsubConfig, error) {
	return d.getEventsubConfig(ctx, channelID, origType)
}
func (d *fakeDeps) GetBitsRules(ctx context.Context, channelID string, cfg *EventsubConfig) ([]BitsRule, error) {
	return d.getBitsRules(ctx, channelID, cfg)
}
func (d *fakeDeps) ShouldSkipLegacyBits(ctx context.Context, event domain.Event, origType string) (bool, error) {
	return d.shouldSkipLegacy(ctx, event, origType)
}
func (d *fakeDeps) IncrementFollowCount(ctx context.Context, channelID, eventKey string) (int64, error) {
	return d.incrementFollow(ctx, channelID, eventKey)
}
func (d *fakeDeps) ShouldSuppressFollowAlerts(ctx context.Context, channelID, eventID string) (bool, error) {
	return d.shouldSuppress(ctx, channelID, eventID)
}
func (d *fakeDeps) SendMessage(ctx context.Context, channelID, message string, sendCtx *SendContext) (SendResult, error) {
	return d.sendMessage(ctx, channelID, message, sendCtx)
}
func (d *fakeDeps) HasCommands(ctx context.Context, channelID string) (bool, error) {
	return d.hasCommands(ctx, channelID)
}
func (d *fakeDeps) GetLanguage(ctx context.Context, channelID string) (string, error) {
	return d.getLanguage(ctx, channelID)
}
func (d *fakeDeps) HasNewerLifecycleEvent(ctx context.Context, event domain.Event) (bool, error) {
	return d.hasNewerLifecycle(ctx, event)
}
func (d *fakeDeps) RecordAlert(source AlertSource, decision AlertDecision) {
	d.alerts = append(d.alerts, AlertActivity(source, decision))
}

func makeEvent(eventType, origType string, eventData bson.M, source string) domain.Event {
	if source == "" {
		source = sourceTwitchEventsub
	}
	now := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	payload := bson.M{"broadcaster_user_id": "12345"}
	for k, v := range eventData {
		payload[k] = v
	}
	ev := domain.Event{
		ID:            bson.NewObjectID(),
		EventKey:      "event:" + origType,
		Source:        source,
		SourceEventID: "source:" + origType,
		Type:          eventType,
		Topic:         "channel",
		SchemaVersion: 1,
		ChannelID:     "12345",
		OccurredAt:    now,
		JournaledAt:   now,
		ExpiresAt:     now.Add(30 * 24 * time.Hour),
		Payload:       bson.M{"event": payload},
		Metadata:      bson.M{"originalEventType": origType, "durableChatHandled": true},
	}
	if eventType == "stream.started" {
		ev.StreamID = "stream-1"
	}
	return ev
}

func TestChatEligibilityAndForeignGuards(t *testing.T) {
	ctx := context.Background()
	deps := newFakeDeps()

	// Test-source, missing durableChatHandled, and unsupported type never touch dependencies or record alerts.
	if err := ApplyChat(ctx, makeEvent("stream.started", "stream.online", nil, sourceTwitchEventsubTest), deps); err != nil {
		t.Fatal(err)
	}
	noFlag := makeEvent("channel.follow.received", "channel.follow", nil, "")
	delete(noFlag.Metadata, "durableChatHandled")
	if err := ApplyChat(ctx, noFlag, deps); err != nil {
		t.Fatal(err)
	}
	if err := ApplyChat(ctx, makeEvent("channel.raid.received", "channel.raid", nil, ""), deps); err != nil {
		t.Fatal(err)
	}
	// Unsupported chat notices.
	for _, notice := range []string{"resub", "raid", "sub_gift", "announcement", "shared_chat_modiversary"} {
		if err := ApplyChat(ctx, makeEvent("channel.chat.notification", "channel.chat.notification", bson.M{"notice_type": notice}, ""), deps); err != nil {
			t.Fatal(err)
		}
	}
	// Foreign shared-chat notifications (including replay).
	for _, notice := range []string{"watch_streak", "modiversary"} {
		foreign := makeEvent("channel.chat.notification", "channel.chat.notification", bson.M{
			"notice_type": notice, "source_broadcaster_user_id": "99999", "is_source_only": true,
		}, "")
		if err := ApplyChat(ctx, foreign, deps); err != nil {
			t.Fatal(err)
		}
		if err := ApplyChat(ctx, foreign, deps); err != nil {
			t.Fatal(err)
		}
	}
	if len(deps.calls) != 0 || len(deps.alerts) != 0 {
		t.Fatalf("expected no calls or alerts, got calls=%v alerts=%v", deps.calls, deps.alerts)
	}

	// Missing channelID returns an error.
	noChan := makeEvent("channel.follow.received", "channel.follow", nil, "")
	noChan.ChannelID = ""
	if err := ApplyChat(ctx, noChan, deps); err == nil || !strings.Contains(err.Error(), "require a channel identity") {
		t.Fatalf("expected missing channelID error, got %v", err)
	}

	// Local shared-chat origins still announce.
	for _, src := range []any{nil, "", "12345"} {
		localDeps := newFakeDeps()
		ev := makeEvent("channel.chat.notification", "channel.chat.notification", bson.M{
			"notice_type": "watch_streak", "source_broadcaster_user_id": src, "is_source_only": false,
		}, "")
		if err := ApplyChat(ctx, ev, localDeps); err != nil {
			t.Fatal(err)
		}
		if len(localDeps.alerts) != 1 || localDeps.alerts[0].Outcome != "ok" {
			t.Fatalf("local origin %v: alerts=%+v", src, localDeps.alerts)
		}
	}
}

func TestChatNotificationsWatchStreakAndModiversary(t *testing.T) {
	ctx := context.Background()

	// Watch streak defaults follow language for empty or built-in EN/ES templates.
	for _, lang := range []string{"en", "es"} {
		for _, stored := range []string{"", WatchStreakMessages["en"], WatchStreakMessages["es"]} {
			deps := newFakeDeps()
			deps.getLanguage = func(context.Context, string) (string, error) { return lang, nil }
			deps.getEventsubConfig = func(context.Context, string, string) (*EventsubConfig, error) {
				cfg := defaultConfig("channel.chat.notification")
				cfg.Message = stored
				return cfg, nil
			}
			var gotMsg string
			deps.sendMessage = func(_ context.Context, _, message string, sendCtx *SendContext) (SendResult, error) {
				gotMsg = message
				if sendCtx == nil || sendCtx.EventData["notice_type"] != "watch_streak" {
					t.Fatalf("missing eventData on watch_streak sendCtx: %+v", sendCtx)
				}
				return SendResult{IsSent: true, MessageID: "m-1", Sent: 1}, nil
			}
			ev := makeEvent("channel.chat.notification", "channel.chat.notification", bson.M{
				"notice_type": "watch_streak", "chatter_user_name": "Viewer🎉", "watch_streak": bson.M{"streak_count": 5},
			}, "")
			if err := ApplyChat(ctx, ev, deps); err != nil {
				t.Fatal(err)
			}
			if gotMsg != WatchStreakMessages[lang] {
				t.Fatalf("lang=%s stored=%q: got %q, want %q", lang, stored, gotMsg, WatchStreakMessages[lang])
			}
			if len(deps.alerts) != 1 || deps.alerts[0].Data["notice"] != "watch_streak" {
				t.Fatalf("alert row missing notice fact: %+v", deps.alerts)
			}
		}
	}

	// Modiversary defaults, custom multibyte template, and independent notice switches.
	for _, lang := range []string{"en", "es"} {
		for _, modMsg := range []string{"", ModiversaryMessages["en"], ModiversaryMessages["es"], "🎉 ¡Felicidades $(user) por $(twitch.modiversary) meses! 🎊"} {
			deps := newFakeDeps()
			deps.getLanguage = func(context.Context, string) (string, error) { return lang, nil }
			deps.getEventsubConfig = func(context.Context, string, string) (*EventsubConfig, error) {
				cfg := defaultConfig("channel.chat.notification")
				cfg.WatchStreakEnabled = boolPtr(false)
				cfg.ModiversaryMessage = modMsg
				return cfg, nil
			}
			var gotMsg string
			deps.sendMessage = func(_ context.Context, _, message string, _ *SendContext) (SendResult, error) {
				gotMsg = message
				return SendResult{IsSent: true, MessageID: "m-2", Sent: 1}, nil
			}
			ev := makeEvent("channel.chat.notification", "channel.chat.notification", bson.M{
				"notice_type": "modiversary", "modiversary": bson.M{"months": 24},
			}, "")
			if err := ApplyChat(ctx, ev, deps); err != nil {
				t.Fatal(err)
			}
			want := ModiversaryMessages[lang]
			if strings.HasPrefix(modMsg, "🎉") {
				want = modMsg
			}
			if gotMsg != want {
				t.Fatalf("modiversary lang=%s: got %q, want %q", lang, gotMsg, want)
			}
		}
	}

	// Per-notice switch silences only that notice and records empty_message.
	for _, notice := range []string{"watch_streak", "modiversary"} {
		deps := newFakeDeps()
		deps.getEventsubConfig = func(context.Context, string, string) (*EventsubConfig, error) {
			cfg := defaultConfig("channel.chat.notification")
			cfg.WatchStreakEnabled = boolPtr(notice != "watch_streak")
			cfg.ModiversaryEnabled = boolPtr(notice != "modiversary")
			return cfg, nil
		}
		if err := ApplyChat(ctx, makeEvent("channel.chat.notification", "channel.chat.notification", bson.M{"notice_type": notice}, ""), deps); err != nil {
			t.Fatal(err)
		}
		if len(deps.alerts) != 1 || deps.alerts[0].Outcome != "skipped" || deps.alerts[0].Reason != "empty_message" {
			t.Fatalf("disabled %s: alerts=%+v", notice, deps.alerts)
		}
	}
}

func TestChatBitsAnnouncementsAndLegacySuppression(t *testing.T) {
	ctx := context.Background()

	// Legacy bits suppression skips config lookup, skips send, and writes NO alert row.
	legacyDeps := newFakeDeps()
	legacyDeps.shouldSkipLegacy = func(context.Context, domain.Event, string) (bool, error) { return true, nil }
	if err := ApplyChat(ctx, makeEvent("channel.bits.received", "channel.cheer", bson.M{"bits": 100}, ""), legacyDeps); err != nil {
		t.Fatal(err)
	}
	if len(legacyDeps.alerts) != 0 {
		t.Fatalf("suppressed legacy bits wrote alert rows: %+v", legacyDeps.alerts)
	}
	for _, call := range legacyDeps.calls {
		if strings.HasPrefix(call, "config:") || strings.HasPrefix(call, "send:") {
			t.Fatalf("suppressed legacy bits should not load config or send: %v", legacyDeps.calls)
		}
	}

	// Structured object, legacy string, and missing bits viewer message become literal parser arguments.
	for _, rawMsg := range []any{bson.M{"text": "Hola 日本語 🎉", "fragments": bson.A{}}, "Hola 日本語 🎉", nil} {
		deps := newFakeDeps()
		deps.getEventsubConfig = func(_ context.Context, _, origType string) (*EventsubConfig, error) {
			cfg := defaultConfig(origType)
			cfg.Message = "Default &t"
			cfg.CheerTiers = []any{bson.M{"name": "Tier", "message": "$(tts.fish voice &t)", "min_amount": 5, "max_amount": 10000}}
			return cfg, nil
		}
		var captured *SendContext
		var sentTemplate string
		deps.sendMessage = func(_ context.Context, _, message string, sendCtx *SendContext) (SendResult, error) {
			sentTemplate = message
			captured = sendCtx
			return SendResult{IsSent: true, MessageID: "b-1", Sent: 1}, nil
		}
		ev := makeEvent("channel.bits.received", "channel.bits.use", bson.M{
			"bits": 5, "user_id": "77", "user_name": "Viewer🎉", "user_login": "viewer", "message": rawMsg,
		}, "")
		if err := ApplyChat(ctx, ev, deps); err != nil {
			t.Fatal(err)
		}
		if sentTemplate != "$(tts.fish voice &t)" || captured == nil || !captured.HasArgument || !captured.LiteralArguments {
			t.Fatalf("unexpected bits send: template=%q ctx=%+v", sentTemplate, captured)
		}
		wantArg := "Hola 日本語 🎉"
		if rawMsg == nil {
			wantArg = ""
		}
		if captured.Argument != wantArg {
			t.Fatalf("bits argument = %q, want %q", captured.Argument, wantArg)
		}
		if captured.Variables["bits"] != "5" || captured.Variables["user"] != "Viewer🎉" || captured.Variables["userLogin"] != "viewer" {
			t.Fatalf("bits variables = %+v", captured.Variables)
		}
	}

	// Silent matching tier suppresses announcement without falling back to default.
	silentDeps := newFakeDeps()
	silentDeps.getEventsubConfig = func(context.Context, string, string) (*EventsubConfig, error) {
		cfg := defaultConfig("channel.bits.use")
		cfg.Message = "Default cheer"
		cfg.CheerTiers = []any{bson.M{"name": "quiet", "message": "", "min_amount": 1, "max_amount": 99}}
		return cfg, nil
	}
	if err := ApplyChat(ctx, makeEvent("channel.bits.received", "channel.bits.use", bson.M{"bits": 10}, ""), silentDeps); err != nil {
		t.Fatal(err)
	}
	if len(silentDeps.alerts) != 1 || silentDeps.alerts[0].Outcome != "skipped" || silentDeps.alerts[0].Reason != "empty_message" {
		t.Fatalf("silent tier alerts = %+v", silentDeps.alerts)
	}
}

func TestChatFollowDedupeSuppressionAndReplay(t *testing.T) {
	ctx := context.Background()

	// Replay with the same eventKey keeps the same count (simulated Redis Lua deduplication).
	countsByEvent := map[string]int64{}
	var counter int64
	dedupeIncrement := func(_ context.Context, _, eventKey string) (int64, error) {
		if existing, ok := countsByEvent[eventKey]; ok {
			return existing, nil
		}
		counter++
		countsByEvent[eventKey] = counter
		return counter, nil
	}

	deps := newFakeDeps()
	deps.incrementFollow = dedupeIncrement
	deps.getEventsubConfig = func(context.Context, string, string) (*EventsubConfig, error) {
		cfg := defaultConfig("channel.follow")
		cfg.Message = "Thanks for following"
		cfg.TodayFollows = true
		return cfg, nil
	}
	var sentMessages []string
	var sentCounts []string
	deps.sendMessage = func(_ context.Context, _, message string, sendCtx *SendContext) (SendResult, error) {
		sentMessages = append(sentMessages, message)
		sentCounts = append(sentCounts, sendCtx.Variables["count"])
		return SendResult{IsSent: true, MessageID: "f-1", Sent: 1}, nil
	}

	followEv := makeEvent("channel.follow.received", "channel.follow", bson.M{"user_id": "42", "user_name": "Follower", "user_login": "follower"}, "")
	if err := ApplyChat(ctx, followEv, deps); err != nil {
		t.Fatal(err)
	}
	// Replay same event key: count stays 1, never incremented to 2.
	if err := ApplyChat(ctx, followEv, deps); err != nil {
		t.Fatal(err)
	}
	if len(sentMessages) != 2 || sentMessages[0] != "Thanks for following (Follow #1)" || sentMessages[1] != "Thanks for following (Follow #1)" || sentCounts[1] != "1" {
		t.Fatalf("replay follow count drifted: msgs=%v counts=%v", sentMessages, sentCounts)
	}

	// Follow defense suppression counts the follow, receives stable eventKey, skips send, records follow_defense.
	supDeps := newFakeDeps()
	var suppressedIDs []string
	supDeps.shouldSuppress = func(_ context.Context, _, eventID string) (bool, error) {
		suppressedIDs = append(suppressedIDs, eventID)
		return true, nil
	}
	supDeps.sendMessage = func(context.Context, string, string, *SendContext) (SendResult, error) {
		t.Fatal("suppressed follow must not send")
		return SendResult{}, nil
	}
	if err := ApplyChat(ctx, followEv, supDeps); err != nil {
		t.Fatal(err)
	}
	if len(suppressedIDs) != 1 || suppressedIDs[0] != followEv.EventKey {
		t.Fatalf("suppressedIDs = %v, want [%s]", suppressedIDs, followEv.EventKey)
	}
	if len(supDeps.alerts) != 1 || supDeps.alerts[0].Outcome != "skipped" || supDeps.alerts[0].Reason != "follow_defense" {
		t.Fatalf("suppression alert = %+v", supDeps.alerts)
	}

	// Empty (JS whitespace) or disabled follow alert must NOT call follow-defense suppression.
	supDeps.getEventsubConfig = func(context.Context, string, string) (*EventsubConfig, error) {
		cfg := defaultConfig("channel.follow")
		cfg.Message = "\u3000 \uFEFF"
		return cfg, nil
	}
	if err := ApplyChat(ctx, followEv, supDeps); err != nil {
		t.Fatal(err)
	}
	supDeps.getEventsubConfig = func(context.Context, string, string) (*EventsubConfig, error) {
		cfg := defaultConfig("channel.follow")
		cfg.Enabled = false
		cfg.Message = "Follow!"
		return cfg, nil
	}
	if err := ApplyChat(ctx, followEv, supDeps); err != nil {
		t.Fatal(err)
	}
	if len(suppressedIDs) != 1 {
		t.Fatalf("empty/disabled follow alerts must not call suppression, got %v", suppressedIDs)
	}

	// Storage error in follow-defense suppression propagates for retry.
	errDeps := newFakeDeps()
	redisErr := errors.New("redis unavailable")
	errDeps.shouldSuppress = func(context.Context, string, string) (bool, error) { return false, redisErr }
	if err := ApplyChat(ctx, followEv, errDeps); !errors.Is(err, redisErr) {
		t.Fatalf("expected redisErr propagation, got %v", err)
	}
}

func TestChatStaleLifecycleDeletedAccountAndEffectContext(t *testing.T) {
	ctx := context.Background()

	// Stale stream.started skips with stale alert row.
	staleDeps := newFakeDeps()
	staleDeps.hasNewerLifecycle = func(context.Context, domain.Event) (bool, error) { return true, nil }
	if err := ApplyChat(ctx, makeEvent("stream.started", "stream.online", nil, ""), staleDeps); err != nil {
		t.Fatal(err)
	}
	if len(staleDeps.calls) != 0 || len(staleDeps.alerts) != 1 || staleDeps.alerts[0].Reason != "stale" || staleDeps.alerts[0].Name != "stream.online" {
		t.Fatalf("stale stream.started: calls=%v alerts=%+v", staleDeps.calls, staleDeps.alerts)
	}

	// Deleted/missing streamer emits no alert row and does not send.
	delDeps := newFakeDeps()
	delDeps.getStreamer = func(context.Context, string) (*StreamerState, error) { return nil, nil }
	if err := ApplyChat(ctx, makeEvent("channel.follow.received", "channel.follow", nil, ""), delDeps); err != nil {
		t.Fatal(err)
	}
	if len(delDeps.alerts) != 0 || len(delDeps.calls) != 0 {
		t.Fatalf("deleted streamer: calls=%v alerts=%+v", delDeps.calls, delDeps.alerts)
	}

	// Disabled chat emits chat_disabled row; disabled config emits alert_disabled row.
	chatOff := newFakeDeps()
	chatOff.getStreamer = func(context.Context, string) (*StreamerState, error) { return &StreamerState{ChatEnabled: false}, nil }
	if err := ApplyChat(ctx, makeEvent("channel.follow.received", "channel.follow", nil, ""), chatOff); err != nil {
		t.Fatal(err)
	}
	if len(chatOff.alerts) != 1 || chatOff.alerts[0].Reason != "chat_disabled" {
		t.Fatalf("chat_disabled alerts = %+v", chatOff.alerts)
	}

	// Effect context minted for production twitch-eventsub with actor fallback and eventsub scope.
	effDeps := newFakeDeps()
	var capturedEffect *ast.Effect
	effDeps.sendMessage = func(_ context.Context, _, _ string, sendCtx *SendContext) (SendResult, error) {
		capturedEffect = sendCtx.Effect
		return SendResult{IsSent: true, MessageID: "e-1", Sent: 1}, nil
	}
	ev := makeEvent("channel.subscription.received", "channel.subscription.message", bson.M{
		"user_id": "88", "user_name": "日本語ユーザー🎮", "user_login": "jpuser",
	}, sourceTwitchEventsub)
	if err := ApplyChat(ctx, ev, effDeps); err != nil {
		t.Fatal(err)
	}
	if capturedEffect == nil {
		t.Fatal("expected scoped ast.Effect for twitch-eventsub")
	}
	goalAct, ok := capturedEffect.NextGoalContribution("12345")
	if !ok || !goalAct.EventsubConfig || goalAct.Actor.UserID != "88" || goalAct.Actor.DisplayName != "日本語ユーザー🎮" {
		t.Fatalf("unexpected goal effect action: ok=%v action=%+v", ok, goalAct)
	}
	if !strings.HasPrefix(goalAct.ActionKey, "goal:v1:") || goalAct.Origin.Kind != ast.OriginTwitchEvent || goalAct.Origin.ID != ev.EventKey {
		t.Fatalf("unexpected goal action key/origin: %+v", goalAct)
	}

	// Verify subscription config lookup uses metadata.originalEventType.
	foundConfig := false
	for _, c := range effDeps.calls {
		if c == "config:12345:channel.subscription.message" {
			foundConfig = true
		}
	}
	if !foundConfig {
		t.Fatalf("expected config lookup for channel.subscription.message, calls=%v", effDeps.calls)
	}
}

func TestChatProviderFailuresRetriesAndAlertDedupeKeys(t *testing.T) {
	ctx := context.Background()
	ev := makeEvent("channel.follow.received", "channel.follow", bson.M{"user_id": "42", "user_login": "viewer", "user_name": "Viewer"}, "")

	// 1) Refused send -> failed/send_failed + error for retry + distinct :failed dedupe key.
	deps := newFakeDeps()
	attempt := 0
	deps.sendMessage = func(context.Context, string, string, *SendContext) (SendResult, error) {
		attempt++
		if attempt == 1 {
			return SendResult{Error: true, Message: "provider unavailable", Type: "error"}, nil
		}
		return SendResult{Error: false, IsSent: true, MessageID: "tw-retry-ok", Sent: 1}, nil
	}
	err := ApplyChat(ctx, ev, deps)
	if err == nil || !strings.Contains(err.Error(), "Sending channel.follow chat announcement failed: provider unavailable") {
		t.Fatalf("attempt 1 error = %v", err)
	}
	if len(deps.alerts) != 1 || deps.alerts[0].Outcome != "failed" || deps.alerts[0].Reason != "send_failed" || deps.alerts[0].Data["error"] != "provider unavailable" {
		t.Fatalf("attempt 1 alert = %+v", deps.alerts)
	}
	failedKey := deps.alerts[0].DedupeKey

	// 2) Retry succeeds -> writes ok row with distinct dedupe key.
	if err := ApplyChat(ctx, ev, deps); err != nil {
		t.Fatalf("retry error = %v", err)
	}
	if len(deps.alerts) != 2 || deps.alerts[1].Outcome != "ok" || deps.alerts[1].DedupeKey == failedKey {
		t.Fatalf("retry alert = %+v (failedKey=%q)", deps.alerts[1], failedKey)
	}

	// 3) Held for moderation -> blocked/held_for_moderation + distinct :blocked dedupe key + error.
	heldDeps := newFakeDeps()
	heldDeps.sendMessage = func(context.Context, string, string, *SendContext) (SendResult, error) {
		return SendResult{Error: true, Message: heldForModerationMessage, Type: "held_for_moderation"}, nil
	}
	err = ApplyChat(ctx, ev, heldDeps)
	if err == nil || !strings.Contains(err.Error(), heldForModerationMessage) {
		t.Fatalf("held error = %v", err)
	}
	if len(heldDeps.alerts) != 1 || heldDeps.alerts[0].Outcome != "blocked" || heldDeps.alerts[0].Reason != "held_for_moderation" || !strings.HasSuffix(heldDeps.alerts[0].DedupeKey, ":alert:blocked") {
		t.Fatalf("held alert = %+v", heldDeps.alerts)
	}

	// 4) Thrown error (including ErrRequiredGoalContribution) records send_failed and unwraps cleanly.
	throwDeps := newFakeDeps()
	throwDeps.sendMessage = func(context.Context, string, string, *SendContext) (SendResult, error) {
		return SendResult{}, ast.ErrRequiredGoalContribution
	}
	err = ApplyChat(ctx, ev, throwDeps)
	if !errors.Is(err, ast.ErrRequiredGoalContribution) {
		t.Fatalf("expected ErrRequiredGoalContribution, got %v", err)
	}
	if len(throwDeps.alerts) != 1 || throwDeps.alerts[0].Outcome != "failed" || throwDeps.alerts[0].Reason != "send_failed" {
		t.Fatalf("throw alert = %+v", throwDeps.alerts)
	}

	// 5) Template rendered to nothing (no message sent, 0 ref sends) -> skipped/empty_message.
	emptyRender := newFakeDeps()
	emptyRender.sendMessage = func(context.Context, string, string, *SendContext) (SendResult, error) {
		return SendResult{Error: false, Message: "AST message delivered", Type: "success", Sent: 0}, nil
	}
	if err := ApplyChat(ctx, ev, emptyRender); err != nil {
		t.Fatal(err)
	}
	if len(emptyRender.alerts) != 1 || emptyRender.alerts[0].Outcome != "skipped" || emptyRender.alerts[0].Reason != "empty_message" {
		t.Fatalf("empty render alert = %+v", emptyRender.alerts)
	}

	// 6) Reference-only delivery (blank outer text, Sent > 0) -> ok.
	refOnly := newFakeDeps()
	refOnly.sendMessage = func(context.Context, string, string, *SendContext) (SendResult, error) {
		return SendResult{Error: false, Message: "AST message delivered", Type: "success", Sent: 1}, nil
	}
	if err := ApplyChat(ctx, ev, refOnly); err != nil {
		t.Fatal(err)
	}
	if len(refOnly.alerts) != 1 || refOnly.alerts[0].Outcome != "ok" {
		t.Fatalf("ref-only alert = %+v", refOnly.alerts)
	}
}
