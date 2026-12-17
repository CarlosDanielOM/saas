package announcements

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/core"
	"dimacron/internal/domain"
	"dimacron/internal/twitch"
	"go.mongodb.org/mongo-driver/v2/bson"
)

const heldForModerationMessage = "Message held for moderation review by Twitch"

type stubSender struct {
	sent   []string
	result func(channelID, message string) twitch.ChatResult
}

func (s *stubSender) SendChatMessage(_ context.Context, channelID, message, _ string) twitch.ChatResult {
	s.sent = append(s.sent, channelID+":"+message)
	if s.result != nil {
		return s.result(channelID, message)
	}
	return twitch.ChatResult{
		Error:     false,
		Message:   "Message sent",
		Status:    200,
		Type:      "success",
		Outcome:   twitch.ChatSent,
		MessageID: "tw-msg",
		Text:      message,
		Data:      json.RawMessage(`{"message_id":"tw-msg","is_sent":true}`),
	}
}

type stubASTSender struct {
	sent []string
	fail bool
}

func (s *stubASTSender) Send(_ context.Context, channelID, text string, _ ast.ChatDelivery) (ast.SendResult, error) {
	s.sent = append(s.sent, channelID+":"+text)
	if s.fail {
		return ast.SendResult{Error: true, Message: heldForModerationMessage, Status: 200}, nil
	}
	return ast.SendResult{Error: false, Message: "Message sent", Status: 200, Sent: 1}, nil
}

type stubRefExecutor struct {
	requests []ast.CommandReferenceRequest
	exec     func(req ast.CommandReferenceRequest) (ast.ReferenceResult, error)
}

func (s *stubRefExecutor) ExecuteReference(_ context.Context, req ast.CommandReferenceRequest) (ast.ReferenceResult, error) {
	s.requests = append(s.requests, req)
	if s.exec != nil {
		return s.exec(req)
	}
	return ast.ReferenceResult{Error: false, Type: "success", Message: "ref:" + req.CommandName + ":" + req.Argument}, nil
}

type stubActivity struct {
	rows []ast.ActivityInput
}

func (s *stubActivity) RecordActivity(in ast.ActivityInput) {
	s.rows = append(s.rows, in)
}

type stubLogger struct {
	warns  []string
	errors []string
}

func (l *stubLogger) Info(string, core.Fields)        {}
func (l *stubLogger) Warn(msg string, _ core.Fields)  { l.warns = append(l.warns, msg) }
func (l *stubLogger) Error(msg string, _ core.Fields) { l.errors = append(l.errors, msg) }

type engineRenderer struct {
	eng *ast.Engine
}

func (r engineRenderer) RenderSpecial(ctx context.Context, text string, sc ast.SpecialContext) (ast.SpecialResult, error) {
	return r.eng.RenderSpecial(ctx, text, sc, ast.SpecialDeps{
		Streamer: &ast.Streamer{ID: sc.ChannelID, Name: "streamer", Plan: ast.PlanPro},
	})
}

func newTestASTEngine(t *testing.T, failGoal bool, failBoom bool) *ast.Engine {
	t.Helper()
	reg := ast.NewRegistry()
	if err := reg.Register("user", func(c *ast.Call) (ast.Value, error) {
		if v, ok := c.Exec.Variables["user"]; ok {
			return v, nil
		}
		return c.Exec.UserDisplayName, nil
	}, nil); err != nil {
		t.Fatal(err)
	}
	if err := reg.Register("goal.add", func(c *ast.Call) (ast.Value, error) {
		if failGoal {
			return nil, ast.ErrRequiredGoalContribution
		}
		act, ok := c.Exec.Effect.NextGoalContribution(c.Exec.BroadcasterID)
		if !ok {
			return "no-effect", nil
		}
		return act.ActionKey, nil
	}, nil); err != nil {
		t.Fatal(err)
	}
	if err := reg.Register("boom", func(c *ast.Call) (ast.Value, error) {
		if failBoom {
			return nil, errors.New("boom failure")
		}
		return "ok", nil
	}, nil); err != nil {
		t.Fatal(err)
	}
	eng, err := ast.NewEngine(nil, ast.Options{Functions: reg})
	if err != nil {
		t.Fatal(err)
	}
	return eng
}

func TestChatDelivererRealASTRenderingReferencesAndEffectContext(t *testing.T) {
	ctx := context.Background()
	eng := newTestASTEngine(t, false, false)

	sender := &stubSender{}
	astSender := &stubASTSender{}
	refExec := &stubRefExecutor{}
	actRec := &stubActivity{}
	log := &stubLogger{}

	del := chatDeliverer{
		renderer: engineRenderer{eng: eng},
		sender:   sender,
		deliverer: &ast.Delivery{
			Send:     astSender,
			Execute:  refExec,
			Activity: actRec,
			Log:      log,
		},
		activity: actRec,
		log:      log,
	}

	effect := ast.NewTwitchEffect(ast.EffectInput{
		ChannelID: "12345",
		Origin: ast.EffectOrigin{
			Kind:       ast.OriginTwitchEvent,
			ID:         "ev-bits-1",
			OccurredAt: "2026-09-03T12:00:00.000Z",
		},
		Actor: ast.EffectActor{UserID: "77", DisplayName: "日本語🎉"},
	}).Scope("12345", "eventsub:cfg-1:channel.bits.use")

	// LiteralArguments keeps viewer text "$(boom)" literal while rendering authored $(user) and queuing #(bonus).
	res, err := del.send(ctx, "12345", "¡Gracias $(user) por &t! #(bonus 🎉)", &SendContext{
		ChannelID:        "12345",
		Effect:           effect,
		EventData:        bson.M{"user_id": "77", "user_name": "日本語🎉", "cheer": bson.M{"bits": 500}},
		EventsubData:     bson.M{"_id": "cfg-1", "type": "channel.bits.use"},
		Argument:         "$(boom) ありがとう",
		HasArgument:      true,
		LiteralArguments: true,
		Variables:        map[string]string{"user": "日本語🎉", "bits": "500"},
		Origin:           "alert",
	})
	if err != nil {
		t.Fatalf("deliver error: %v", err)
	}
	if res.Error || !res.IsSent || res.Sent != 2 {
		t.Fatalf("unexpected send result: %+v", res)
	}
	// The outer send checks trim() for emptiness but posts the rendered
	// text verbatim, including the space before the deferred reference.
	if len(sender.sent) != 1 || sender.sent[0] != "12345:¡Gracias 日本語🎉 por $(boom) ありがとう! " {
		t.Fatalf("main sent = %q", sender.sent)
	}
	if len(refExec.requests) != 1 || refExec.requests[0].CommandName != "bonus" || refExec.requests[0].Argument != "🎉" {
		t.Fatalf("ref requests = %+v", refExec.requests)
	}
	if refExec.requests[0].Effect == nil {
		t.Fatal("expected forked Effect on deferred reference")
	}
	if len(astSender.sent) != 1 || astSender.sent[0] != "12345:ref:bonus:🎉" {
		t.Fatalf("ref sent = %v", astSender.sent)
	}
	// Verify bot_message activity recorded with origin "alert".
	foundBotMsg := false
	for _, row := range actRec.rows {
		if row.Kind == "bot_message" && row.Name == "alert" && row.Outcome == "ok" && row.Ref == "tw-msg" {
			foundBotMsg = true
		}
	}
	if !foundBotMsg {
		t.Fatalf("expected bot_message row for main alert send, rows=%+v", actRec.rows)
	}
}

func TestChatDelivererReferenceOnlyHeldAndErrorPropagation(t *testing.T) {
	ctx := context.Background()

	// 1) Blank outer text with #(bonus) reference still delivers reference and reports Sent=1 (ok).
	eng := newTestASTEngine(t, false, false)
	sender := &stubSender{}
	astSender := &stubASTSender{}
	refExec := &stubRefExecutor{}
	del := chatDeliverer{
		renderer:  engineRenderer{eng: eng},
		sender:    sender,
		deliverer: &ast.Delivery{Send: astSender, Execute: refExec},
	}
	res, err := del.send(ctx, "12345", "   #(bonus hi)   ", &SendContext{ChannelID: "12345", Origin: "alert"})
	if err != nil {
		t.Fatal(err)
	}
	if len(sender.sent) != 0 {
		t.Fatalf("blank outer text must not call main sender, got %v", sender.sent)
	}
	if res.Error || res.Sent != 1 || ChatSendDecision(res).Outcome != "ok" {
		t.Fatalf("reference-only send result = %+v", res)
	}

	// 2) ErrRequiredGoalContribution propagates out of RenderSpecial without sending.
	goalEng := newTestASTEngine(t, true, false)
	goalSender := &stubSender{}
	goalDel := chatDeliverer{renderer: engineRenderer{eng: goalEng}, sender: goalSender}
	_, err = goalDel.send(ctx, "12345", "$(goal.add)", &SendContext{ChannelID: "12345"})
	if !errors.Is(err, ast.ErrRequiredGoalContribution) {
		t.Fatalf("expected ErrRequiredGoalContribution, got %v", err)
	}
	if len(goalSender.sent) != 0 {
		t.Fatalf("must not send after goal failure, got %v", goalSender.sent)
	}

	// 3) Non-goal parse/eval error warns and falls back to raw template text.
	boomEng := newTestASTEngine(t, false, true)
	boomSender := &stubSender{}
	boomLog := &stubLogger{}
	boomDel := chatDeliverer{renderer: engineRenderer{eng: boomEng}, sender: boomSender, log: boomLog}
	res, err = boomDel.send(ctx, "12345", "fallback $(boom)", &SendContext{ChannelID: "12345"})
	if err != nil || res.Error || len(boomLog.warns) != 1 || len(boomSender.sent) != 1 || boomSender.sent[0] != "12345:fallback $(boom)" {
		t.Fatalf("non-goal fallback failed: res=%+v err=%v warns=%v sent=%v", res, err, boomLog.warns, boomSender.sent)
	}

	// 4) Held for moderation stops reference chain and records blocked bot_message.
	heldAct := &stubActivity{}
	heldRefs := &stubRefExecutor{}
	heldSender := &stubSender{
		result: func(_, text string) twitch.ChatResult {
			return twitch.ChatResult{
				Error:         true,
				Message:       heldForModerationMessage,
				Status:        200,
				Type:          "held_for_moderation",
				Outcome:       twitch.ChatHeld,
				MessageID:     "held-1",
				TwitchMessage: "automod",
				Text:          text,
				Duration:      15 * time.Millisecond,
			}
		},
	}
	heldDel := chatDeliverer{
		renderer:  engineRenderer{eng: eng},
		sender:    heldSender,
		deliverer: &ast.Delivery{Send: &stubASTSender{}, Execute: heldRefs, Activity: heldAct},
		activity:  heldAct,
	}
	res, err = heldDel.send(ctx, "12345", "Hello #(bonus)", &SendContext{ChannelID: "12345", Origin: "alert"})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Error || res.Type != "held_for_moderation" || len(heldRefs.requests) != 0 {
		t.Fatalf("held send must stop references: res=%+v refs=%d", res, len(heldRefs.requests))
	}
	if len(heldAct.rows) != 1 || heldAct.rows[0].Outcome != "blocked" || heldAct.rows[0].Reason != "held_for_moderation" {
		t.Fatalf("held bot_message row = %+v", heldAct.rows)
	}

	// 5) Nested bson.M/bson.D/bson.A convert cleanly to plain maps/slices for AST.
	plain := toPlainMap(bson.M{
		"cheer":  bson.M{"bits": int32(100)},
		"reward": bson.D{{Key: "title", Value: "Hydrate 💧"}},
		"items":  bson.A{bson.M{"k": "v"}},
	})
	cheer, ok := plain["cheer"].(map[string]any)
	if !ok || cheer["bits"] != int32(100) {
		t.Fatalf("cheer not converted to plain map: %#v", plain["cheer"])
	}
	reward, ok := plain["reward"].(map[string]any)
	if !ok || reward["title"] != "Hydrate 💧" {
		t.Fatalf("reward not converted to plain map: %#v", plain["reward"])
	}
}

func TestReferenceHoldMapping(t *testing.T) {
	eng := newTestASTEngine(t, false, false)
	for _, tc := range []struct {
		template, resultType, outcome string
	}{
		{"#(bonus) #(later)", "error", "failed"},
		{"outer #(bonus) #(later)", "success", "ok"},
	} {
		t.Run(tc.template, func(t *testing.T) {
			refs := &stubRefExecutor{}
			nested := &stubASTSender{fail: true}
			del := chatDeliverer{
				renderer: engineRenderer{eng: eng}, sender: &stubSender{},
				deliverer: &ast.Delivery{Send: nested, Execute: refs},
			}
			res, err := del.send(t.Context(), "12345", tc.template, &SendContext{ChannelID: "12345"})
			if err != nil || res.Type != tc.resultType || ChatSendDecision(res).Outcome != tc.outcome {
				t.Fatalf("result = %+v, error = %v", res, err)
			}
			if len(refs.requests) != 1 || refs.requests[0].CommandName != "bonus" || len(nested.sent) != 1 {
				t.Fatal("reference chain must stop at the held reply")
			}
		})
	}
}

func TestHealthNotifications(t *testing.T) {
	ctx := context.Background()

	// Eligibility guards: test-source, missing durableChatHandled, stream.ended ignored.
	guardDeps := newFakeDeps()
	if err := ApplyHealth(ctx, makeEvent("stream.started", "stream.online", nil, sourceTwitchEventsubTest), guardDeps); err != nil {
		t.Fatal(err)
	}
	noFlag := makeEvent("stream.started", "stream.online", nil, "")
	delete(noFlag.Metadata, "durableChatHandled")
	if err := ApplyHealth(ctx, noFlag, guardDeps); err != nil {
		t.Fatal(err)
	}
	if err := ApplyHealth(ctx, makeEvent("stream.ended", "stream.offline", nil, ""), guardDeps); err != nil {
		t.Fatal(err)
	}
	if len(guardDeps.calls) != 0 {
		t.Fatalf("ineligible health events made calls: %v", guardDeps.calls)
	}

	// Missing channelID errors.
	noChan := makeEvent("stream.started", "stream.online", nil, "")
	noChan.ChannelID = ""
	if err := ApplyHealth(ctx, noChan, guardDeps); err == nil || !strings.Contains(err.Error(), "require a channel identity") {
		t.Fatalf("expected channelID error, got %v", err)
	}

	// Stale stream.started sends nothing and makes no further calls.
	staleDeps := newFakeDeps()
	staleDeps.hasNewerLifecycle = func(context.Context, domain.Event) (bool, error) { return true, nil }
	if err := ApplyHealth(ctx, makeEvent("stream.started", "stream.online", nil, ""), staleDeps); err != nil {
		t.Fatal(err)
	}
	if len(staleDeps.calls) != 0 {
		t.Fatalf("stale health event made calls: %v", staleDeps.calls)
	}

	// Disabled chat, disabled stream.online config, or no commands suppresses health notification.
	for _, reason := range []string{"chat", "config", "commands", "healthy"} {
		deps := newFakeDeps()
		switch reason {
		case "chat":
			deps.getStreamer = func(context.Context, string) (*StreamerState, error) {
				return &StreamerState{ChatEnabled: false, Actived: false}, nil
			}
		case "config":
			deps.getStreamer = func(context.Context, string) (*StreamerState, error) {
				return &StreamerState{ChatEnabled: true, Actived: false}, nil
			}
			deps.getEventsubConfig = func(context.Context, string, string) (*EventsubConfig, error) {
				cfg := defaultConfig("stream.online")
				cfg.Enabled = false
				return cfg, nil
			}
		case "commands":
			deps.getStreamer = func(context.Context, string) (*StreamerState, error) {
				return &StreamerState{ChatEnabled: true, Actived: false}, nil
			}
			deps.hasCommands = func(context.Context, string) (bool, error) { return false, nil }
		case "healthy":
			// default healthy streamer
		}
		deps.sendMessage = func(context.Context, string, string, *SendContext) (SendResult, error) {
			t.Fatalf("case %s should not send", reason)
			return SendResult{}, nil
		}
		if err := ApplyHealth(ctx, makeEvent("stream.started", "stream.online", nil, ""), deps); err != nil {
			t.Fatalf("case %s error: %v", reason, err)
		}
	}

	// All 3 priority levels localized in EN and ES, sent as plain text (sendCtx == nil).
	cases := []struct {
		name     string
		streamer StreamerState
		lang     string
		wantSub  string
	}{
		{
			name:     "deactivated-es-highest-priority",
			streamer: StreamerState{ChatEnabled: true, Actived: false, HasPermissions: false, HasRefreshToken: false, UpToDatePermissions: false},
			lang:     "es",
			wantSub:  "Tu cuenta fue desactivada.",
		},
		{
			name:     "deactivated-en",
			streamer: StreamerState{ChatEnabled: true, Actived: false, HasPermissions: true, HasRefreshToken: true, UpToDatePermissions: true},
			lang:     "en",
			wantSub:  "Your account got deactivated,",
		},
		{
			name:     "expired-token-es",
			streamer: StreamerState{ChatEnabled: true, Actived: true, HasPermissions: true, HasRefreshToken: false, UpToDatePermissions: false},
			lang:     "es",
			wantSub:  "Tu token ha expirado",
		},
		{
			name:     "no-permissions-en",
			streamer: StreamerState{ChatEnabled: true, Actived: true, HasPermissions: false, HasRefreshToken: true, UpToDatePermissions: false},
			lang:     "en",
			wantSub:  "Your token has expired and the bot does not have permissions",
		},
		{
			name:     "outdated-permissions-es",
			streamer: StreamerState{ChatEnabled: true, Actived: true, HasPermissions: true, HasRefreshToken: true, UpToDatePermissions: false},
			lang:     "es",
			wantSub:  "Hay nuevas funciones que requieren nuevos permisos de acceso.",
		},
		{
			name:     "outdated-permissions-en",
			streamer: StreamerState{ChatEnabled: true, Actived: true, HasPermissions: true, HasRefreshToken: true, UpToDatePermissions: false},
			lang:     "en",
			wantSub:  "There are new features that require new permission access,",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			deps := newFakeDeps()
			s := tc.streamer
			deps.getStreamer = func(context.Context, string) (*StreamerState, error) { return &s, nil }
			deps.getLanguage = func(context.Context, string) (string, error) { return tc.lang, nil }
			var gotMsg string
			deps.sendMessage = func(_ context.Context, _, message string, sendCtx *SendContext) (SendResult, error) {
				if sendCtx != nil {
					t.Fatalf("health notifications must send plain text (nil sendCtx), got %+v", sendCtx)
				}
				gotMsg = message
				return SendResult{IsSent: true, MessageID: "h-1", Sent: 1}, nil
			}
			if err := ApplyHealth(ctx, makeEvent("stream.started", "stream.online", nil, ""), deps); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(gotMsg, tc.wantSub) {
				t.Fatalf("got %q, want substring %q", gotMsg, tc.wantSub)
			}
		})
	}

	// Send failure rejects independently for retry, then succeeds on retry.
	retryDeps := newFakeDeps()
	retryDeps.getStreamer = func(context.Context, string) (*StreamerState, error) {
		return &StreamerState{ChatEnabled: true, Actived: false}, nil
	}
	tries := 0
	retryDeps.sendMessage = func(context.Context, string, string, *SendContext) (SendResult, error) {
		tries++
		if tries == 1 {
			return SendResult{Error: true, Message: "Twitch unavailable"}, nil
		}
		return SendResult{IsSent: true, MessageID: "h-2", Sent: 1}, nil
	}
	ev := makeEvent("stream.started", "stream.online", nil, "")
	if err := ApplyHealth(ctx, ev, retryDeps); err == nil || !strings.Contains(err.Error(), "Sending account health notification failed: Twitch unavailable") {
		t.Fatalf("attempt 1 error = %v", err)
	}
	if err := ApplyHealth(ctx, ev, retryDeps); err != nil {
		t.Fatalf("retry error = %v", err)
	}
}

func TestStoreConfigDecodeAndLifecycleFilter(t *testing.T) {
	oid := bson.NewObjectID()
	cfg := decodeEventsubConfig(bson.M{
		"_id":                oid,
		"message":            "Hola 🎉",
		"watchStreakEnabled": false,
		"todayFollows":       true,
	}, "channel.chat.notification")
	if cfg.ID != oid.Hex() || !cfg.Enabled || cfg.Type != "channel.chat.notification" {
		t.Fatalf("decoded defaults wrong: %+v", cfg)
	}
	if cfg.WatchStreakEnabled == nil || *cfg.WatchStreakEnabled != false {
		t.Fatalf("watchStreakEnabled should be false: %+v", cfg.WatchStreakEnabled)
	}
	if cfg.ModiversaryEnabled == nil || *cfg.ModiversaryEnabled != true {
		t.Fatalf("modiversaryEnabled should default true: %+v", cfg.ModiversaryEnabled)
	}
	if !cfg.TodayFollows || cfg.Message != "Hola 🎉" {
		t.Fatalf("decoded fields wrong: %+v", cfg)
	}

	ev := makeEvent("stream.started", "stream.online", nil, "")
	filter := newerLifecycleFilter(ev)
	if filter["channelID"] != ev.ChannelID {
		t.Fatalf("filter channelID = %v", filter["channelID"])
	}
	orClauses, ok := filter["$or"].(bson.A)
	if !ok || len(orClauses) != 2 {
		t.Fatalf("filter $or = %#v", filter["$or"])
	}
}
