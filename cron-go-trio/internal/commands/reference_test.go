package commands

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/core"
	"dimacron/internal/twitch"

	"go.mongodb.org/mongo-driver/v2/bson"
)

type fakeCommands struct {
	rows                     map[string]bson.M
	calls                    []string
	fail, blocked, lockError bool
	locks                    []time.Duration
	saved                    float64
}

func (f *fakeCommands) lookup(_ context.Context, channel, name string) (bson.M, error) {
	f.calls = append(f.calls, channel+":"+name)
	if f.fail {
		return nil, errors.New("offline")
	}
	return f.rows[name], nil
}

func (f *fakeCommands) cooldown(_ context.Context, channel, name string, d time.Duration) (bool, error) {
	f.locks = append(f.locks, d)
	if f.lockError {
		return false, errors.New("offline")
	}
	return !f.blocked, nil
}

func (f *fakeCommands) count(_ context.Context, channel, name string, n float64) error {
	f.saved = n
	return errors.New("offline")
}

type captureActivity struct{ rows []ast.ActivityInput }

func (a *captureActivity) RecordActivity(row ast.ActivityInput) { a.rows = append(a.rows, row) }

func offlineClient(t *testing.T, repo repository) *Client {
	t.Helper()
	env := &core.Env{Vars: core.MapVars{"ACTIVITY_LOG_ENABLED": "false"}, Clock: core.RealClock{}}
	c, err := New(env)
	if err != nil {
		t.Fatal(err)
	}
	c.account = func(context.Context, string) (*twitch.Account, error) { return nil, errors.New("offline") }
	c.repo = repo
	t.Cleanup(func() {
		if err := c.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	return c
}

func TestReferenceGatesBeforeCooldown(t *testing.T) {
	row := bson.M{"enabled": false, "userLevel": 7, "cooldown": 1.0001, "message": "ok"}
	store := &fakeCommands{rows: map[string]bson.M{"test": row}}
	c := offlineClient(t, store)
	req := ast.CommandReferenceRequest{ChannelID: "42", CommandName: "test", Authorization: ast.ExecutionAuthorization{Origin: "llm", Identity: ast.NewIdentity(1, nil, "12", "test")}}
	check := func(code string) {
		t.Helper()
		got, err := c.ExecuteReference(t.Context(), req)
		if err != nil || got.Type != code || got.Error != (code != "success") {
			t.Fatalf("%+v %v", got, err)
		}
	}
	check("command_disabled")
	row["enabled"] = true
	check("permission_denied")
	if len(store.locks) != 0 {
		t.Fatal("consumed cooldown before permission")
	}
	req.Authorization.Origin = "authored"
	store.blocked = true
	check("command_cooldown")
	if len(store.locks) != 1 || store.locks[0] != 1001*time.Millisecond {
		t.Fatal(store.locks)
	}
	store.lockError = true
	if _, err := c.ExecuteReference(t.Context(), req); err == nil {
		t.Fatal("cooldown outage allowed execution")
	}
	store.fail = true
	check("command_not_found")
}

func TestReferenceLiteralArgumentCountAndSharedBudget(t *testing.T) {
	store := &fakeCommands{rows: map[string]bson.M{"hello": {"enabled": true, "message": "&p1 $(scount) #(hello) #(world)", "count": 5}}}
	c := offlineClient(t, store)
	budget := ast.NewRefBudget(3)
	req := ast.CommandReferenceRequest{ChannelID: "42", CommandName: "hello", Argument: "$(scount)", Authorization: ast.ExecutionAuthorization{Origin: "llm", Identity: ast.NewIdentity(1, nil, "", "")}, State: ast.ReferenceState{Depth: 1, VisitedCommands: map[string]bool{"42:hello": true}, Budget: budget}}
	got, err := c.ExecuteReference(t.Context(), req)
	if err != nil || got.Error || ast.Trim(got.Message) != "$(scount) 6" || store.saved != 6 || len(got.References) != 1 {
		t.Fatalf("%+v %v count=%v", got, err, store.saved)
	}
	nested := got.References[0]
	if nested.CommandName != "world" || nested.Authorization.Origin != "authored" || nested.State.Budget != budget || budget.Remaining() != 2 || nested.State.Depth != 2 {
		t.Fatalf("%+v", nested)
	}
}

func TestDeliveryRunsEachReferenceOnceAndStopsOnHeldChat(t *testing.T) {
	store := &fakeCommands{rows: map[string]bson.M{
		"first":  {"enabled": true, "message": "星 #(second)"},
		"second": {"enabled": true, "message": "🌕"},
	}}
	c := offlineClient(t, store)
	log := &captureActivity{}
	c.Activity = log
	c.Delivery.Activity = log
	var sent []string
	held := false
	c.send = func(_ context.Context, channel, text, reply string) twitch.ChatResult {
		sent = append(sent, text)
		if held {
			return twitch.ChatResult{Error: true, Text: text, Outcome: twitch.ChatHeld, MessageID: "blocked", TwitchMessage: "held"}
		}
		return twitch.ChatResult{Text: text, Outcome: twitch.ChatSent}
	}
	run := func() ast.SendResult {
		out, err := c.RenderSpecial(t.Context(), "outer #(first)", ast.SpecialContext{ChannelID: "42"})
		if err != nil || len(out.References) != 1 {
			t.Fatal(out, err)
		}
		msg := &ast.DeliveryMessage{ParsedText: out.ParsedText, References: out.References, Origin: "timer"}
		result, err := c.Delivery.Deliver(t.Context(), "42", msg, true)
		if err != nil || len(msg.References) != 0 {
			t.Fatal(result, err)
		}
		return result
	}
	if result := run(); result.Error || result.Sent != 3 || !slices.Equal(sent, []string{"outer", "星", "🌕"}) || !slices.Equal(store.calls, []string{"42:first", "42:second"}) {
		t.Fatal(result, sent, store.calls)
	}
	held = true
	if result := run(); !result.Error || len(store.calls) != 2 {
		t.Fatal(result, store.calls)
	}
	last := log.rows[len(log.rows)-1]
	if last.Reason != "held_for_moderation" || last.Ref != "blocked" {
		t.Fatalf("%+v", last)
	}
}

func TestViewerRejectsWrongIdentity(t *testing.T) {
	for _, test := range []struct {
		body string
		ok   bool
	}{
		{`{"data":[{"id":"123","login":"Viewer"}]}`, true},
		{`{"data":[{"id":"0123","login":"viewer"}]}`, false},
		{`{"data":[{"id":"123","login":"other"}]}`, false},
		{`{"error":"forbidden","data":[]}`, false},
	} {
		_, ok, err := parseViewer(&twitch.Response{Status: 200, Body: []byte(test.body)}, "viewer")
		if err != nil || ok != test.ok {
			t.Fatal(test, ok, err)
		}
	}
}

func TestReferenceScopesVerifiedEffectsAndDropsLLMAuthority(t *testing.T) {
	store := &fakeCommands{rows: map[string]bson.M{"hello": {"_id": "stored", "enabled": true, "message": "#(world)"}}}
	c := offlineClient(t, store)
	effect := ast.NewTwitchEffect(ast.EffectInput{
		ChannelID: "42",
		Origin:    ast.EffectOrigin{Kind: ast.OriginTwitchEvent, ID: "event", OccurredAt: "2026-01-01T00:00:00.000Z"},
		Actor:     ast.EffectActor{UserID: "123", DisplayName: "🌙"},
	})
	if effect == nil {
		t.Fatal("invalid fixture")
	}
	for _, origin := range []string{"authored", "llm"} {
		req := ast.CommandReferenceRequest{ChannelID: "42", CommandName: "hello", Effect: effect.Scope("42", "eventsub:source"), Authorization: ast.ExecutionAuthorization{Origin: origin, Identity: ast.NewIdentity(1, nil, "", "")}}
		got, err := c.ExecuteReference(t.Context(), req)
		if err != nil || got.Error || len(got.References) != 1 {
			t.Fatal(got, err)
		}
		nested := got.References[0].Effect
		if origin == "llm" {
			if nested != nil {
				t.Fatal("LLM inherited verified effects")
			}
		} else {
			if nested == nil {
				t.Fatal("authored reference lost effect")
			}
			action, ok := nested.NextGoalContribution("42")
			expected, _ := effect.Scope("42", "eventsub:source").Scope("42", "command:stored").Fork().NextGoalContribution("42")
			if !ok || !action.EventsubConfig || action.ActionKey != expected.ActionKey {
				t.Fatal(action, expected)
			}
		}
	}
}

func TestDeliveryGatesReferenceBeforeChatAction(t *testing.T) {
	store := &fakeCommands{rows: map[string]bson.M{
		"gated": {"enabled": true, "permissionExpression": bson.M{"role": "mod"}, "cooldown": 5, "message": "$(chat.send 🌙)"},
	}}
	client := offlineClient(t, store)
	rec := &captureActivity{}
	client.Activity = rec
	client.Delivery.Activity = rec
	var sends []string
	client.send = func(_ context.Context, channel, text, reply string) twitch.ChatResult {
		sends = append(sends, text)
		return twitch.ChatResult{Outcome: twitch.ChatRejected, Error: true, Text: text, Message: "rejected", Status: 403}
	}
	request := ast.CommandReferenceRequest{
		ChannelID: "42", CommandName: "gated",
		EventData:     map[string]any{"chatter_user_id": "42", "message_id": "event", "badges": []any{map[string]any{"set_id": "moderator"}}},
		Authorization: ast.ExecutionAuthorization{Origin: "llm", Identity: ast.NewIdentity(1, nil, "12", "viewer")},
	}
	deliver := func(wantError bool) {
		t.Helper()
		msg := &ast.DeliveryMessage{ReferencePath: "chat", References: []ast.CommandReferenceRequest{request}}
		result, err := client.Delivery.Deliver(t.Context(), "42", msg, true)
		if err != nil || result.Error != wantError || len(msg.References) != 0 {
			t.Fatal(result, err, msg.References)
		}
	}
	deliver(false)
	if len(sends) != 0 || len(store.locks) != 0 || len(rec.rows) != 1 ||
		rec.rows[0].Outcome != "blocked" || rec.rows[0].Reason != "permission_denied" ||
		rec.rows[0].DedupeKey != "event:reference:chat/0:gated" {
		t.Fatal(sends, store.locks, rec.rows)
	}
	request.Authorization.Identity = ast.NewIdentity(7, []string{"mod"}, "12", "viewer")
	// A rejected chat.send returns an in-band explanation. Delivery sends
	// that explanation once and propagates its refusal.
	deliver(true)
	if !slices.Equal(sends, []string{"🌙", "chat.send: rejected"}) || len(store.locks) != 1 ||
		len(rec.rows) != 4 || rec.rows[1].Name != "bot" || rec.rows[1].Reason != "twitch_rejected" ||
		rec.rows[2].Name != "!gated" || rec.rows[2].Outcome != "ok" ||
		rec.rows[3].Name != "command" || rec.rows[3].Data["httpStatus"] != 403 {
		t.Fatal(sends, store.locks, rec.rows)
	}
}

func TestBlankChatIsAnEmptyDelivery(t *testing.T) {
	client := offlineClient(t, &fakeCommands{})
	rec := &captureActivity{}
	client.Activity = rec
	client.send = func(context.Context, string, string, string) twitch.ChatResult {
		return twitch.ChatResult{Outcome: twitch.ChatEmpty}
	}
	result, err := client.SendChat(t.Context(), "42", " \uFEFF", ast.ChatDelivery{})
	if err != nil || result.Error || result.Sent != 0 || result.Status != 200 ||
		result.Message != "AST message delivered" || len(rec.rows) != 0 {
		t.Fatal(result, err, rec.rows)
	}
}
