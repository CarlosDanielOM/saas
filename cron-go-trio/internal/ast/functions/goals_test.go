package functions

import (
	"context"
	"errors"
	"strings"
	"testing"

	"dimacron/internal/ast"
	"dimacron/internal/core"
	"dimacron/internal/goals"
)

func goalEffect(kind, id, path, badge string) *ast.Effect {
	actor := ast.EffectActor{UserID: "999", DisplayName: "Ángela"}
	if kind == ast.OriginChatCommand {
		actor.Chat = &ast.EffectChat{Login: "actor", Message: "!goal", Badges: []ast.EffectBadge{{SetID: badge}}}
	}
	return ast.NewTwitchEffect(ast.EffectInput{ChannelID: "42", Origin: ast.EffectOrigin{Kind: kind, ID: id, OccurredAt: "2026-03-01T10:00:00Z"}, Actor: actor}).Scope("42", path)
}

func TestGoalAuthorizationAndInvocationKeys(t *testing.T) {
	env := &core.Env{Clock: core.RealClock{}}
	reg := ast.NewRegistry()
	if err := registerGoals(reg, Deps{Env: env}); err != nil {
		t.Fatal(err)
	}
	entry, ok := reg.Lookup("goal.add")
	if !ok || entry.Metadata.RequiredLevel() != 7 {
		t.Fatal(entry)
	}
	var calls []goals.Contribution
	handler := goalAdd(env, func(_ context.Context, c goals.Contribution) error { calls = append(calls, c); return nil })
	ec := ast.NewExecutionContext()
	ec.BroadcasterID = "42"
	ec.ScopeName = "promo"
	ec.UserLevel = 10
	ec.SkipFunctionPermissions = true
	ec.Authorization = &ast.Authorization{Origin: "authored", Identity: &ast.AuthorizationIdentity{Level: 10}}
	ec.EventData = map[string]any{"chatter_user_id": "42", "badges": []any{map[string]any{"set_id": "moderator"}}}
	check := func(expected string, args ...ast.Value) {
		t.Helper()
		got, err := handler(&ast.Call{Ctx: t.Context(), Exec: ec, Args: args})
		if err != nil || got != expected {
			t.Fatalf("%v = %v, %v, want %q", args, got, err, expected)
		}
	}
	denied := "Error: goal_permission_required"
	check(denied, "ticket", "1")
	ec.Effect = goalEffect("chat-command", "msg", "command:promo", "viewer")
	check(denied, "ticket", "1")
	ec.Effect = goalEffect("twitch-event", "msg", "command:promo", "")
	check(denied, "ticket", "1")
	ec.Authorization.Origin = "llm"
	ec.Effect = goalEffect("chat-command", "msg", "command:promo", "moderator")
	check(denied, "ticket", "1")
	ec.Authorization.Origin = "authored"
	check("Error: invalid_goal_contribution", "ticket", "01")
	check("Error: invalid_goal_contribution", "ticket", "1000000001")
	check("Error: invalid_goal_receipt", "ticket", "1", strings.Repeat("🎫", 201))
	if len(calls) != 0 {
		t.Fatal(calls)
	}
	for _, id := range []string{"a", "b"} {
		ec.Effect = goalEffect("chat-command", id, "command:promo", "lead_moderator")
		check("", "ticket", "3", " "+strings.Repeat("🎫", 200)+" ")
	}
	if len(calls) != 2 || calls[0].Identity != calls[1].Identity || calls[0].Quantity != 3 || calls[0].OccurredAt.Hour() != 10 {
		t.Fatal(calls)
	}
	ec.Effect = nil
	ec.Authorization = &ast.Authorization{Origin: "chat", Identity: &ast.AuthorizationIdentity{Level: 7}}
	check("Error: goal_receipt_required", "ticket", "3")
	check("", "ticket", "3", "購入<&>")
	if calls[2].Identity != "[\"explicit\",\"command\",\"promo\",\"\",\"購入<&>\"]" {
		t.Fatal(calls[2])
	}
	ec.ScopeName = ""
	check("Error: goal_scope_required", "ticket", "3", "a")
}

func TestGoalDurableRetryAndConflict(t *testing.T) {
	ec := ast.NewExecutionContext()
	ec.BroadcasterID = "42"
	ec.Authorization = &ast.Authorization{Origin: "authored"}
	failure := errors.New("temporary journal failure")
	var keys []string
	handler := goalAdd(&core.Env{}, func(_ context.Context, c goals.Contribution) error {
		keys = append(keys, c.Identity)
		return failure
	})
	invoke := func() (ast.Value, error) {
		ec.Effect = goalEffect("twitch-event", "follow:1", "eventsub:config:channel.follow", "")
		return handler(&ast.Call{Ctx: t.Context(), Exec: ec, Args: []ast.Value{"ticket", float64(3)}})
	}
	if _, err := invoke(); !errors.Is(err, ast.ErrRequiredGoalContribution) {
		t.Fatal(err)
	}
	failure = nil
	if got, err := invoke(); got != "" || err != nil || len(keys) != 2 || keys[0] != keys[1] {
		t.Fatal(got, err, keys)
	}
	for _, failure = range []error{goals.ErrConflict, goals.ErrInvalidContribution} {
		if got, err := invoke(); got != "Error: goal_contribution_failed" || err != nil {
			t.Fatal(got, err)
		}
	}
}
