package functions

import (
	"context"
	"errors"
	"strings"
	"testing"

	"dimacron/internal/ast"
	"dimacron/internal/platform"
)

func communityTestGoalContext(origin string, level int) *ast.Context {
	ctx := communityTestContext("123")
	ctx.Authorization = &ast.Authorization{
		Origin:   origin,
		Identity: &ast.UserIdentity{Level: level},
	}
	return ctx
}

func TestCommunityGoalsRegistrationAndMetadata(t *testing.T) {
	registry := ast.NewRegistry()
	if err := registerCommunity(registry, Adapters{}); err != nil {
		t.Fatalf("registerCommunity: %v", err)
	}
	meta, ok := registry.GetMetadata("goal.add")
	if !ok {
		t.Fatal("goal.add not registered")
	}
	if meta.Category != "goals" || meta.MinUserLevel != 7 || meta.Syntax != "goal.add item_name quantity [receipt_id]" {
		t.Fatalf("goal.add metadata = %+v", meta)
	}
	if meta.Description != "Record an item on a configured currency goal. This does not charge a customer or verify a sale." {
		t.Fatalf("goal.add description = %q", meta.Description)
	}
	if len(meta.Surfaces) != 1 || meta.Surfaces[0] != "authoring" {
		t.Fatalf("goal.add surfaces = %#v", meta.Surfaces)
	}
	if len(meta.Examples) != 1 || meta.Examples[0] != "goal.add sticker 3" {
		t.Fatalf("goal.add examples = %#v", meta.Examples)
	}
	if len(meta.Keywords) != 4 || meta.Keywords[0] != "goal" {
		t.Fatalf("goal.add keywords = %#v", meta.Keywords)
	}
	if err := registerCommunity(registry, Adapters{}); err == nil {
		t.Fatal("duplicate registerCommunity should fail")
	}
}

func TestCommunityGoalArgumentValidationAndPermissionBranches(t *testing.T) {
	handler, _, ok := func() (ast.Handler, ast.FunctionMeta, bool) {
		r := ast.NewRegistry()
		if err := registerCommunity(r, Adapters{}); err != nil {
			t.Fatalf("registerCommunity: %v", err)
		}
		h, m, found := r.Lookup("goal.add")
		return h, m, found
	}()
	if !ok {
		t.Fatal("goal.add missing")
	}
	ctx := context.Background()
	plainEnv := &platform.Env{}

	c := communityTestContext("123")
	call := &ast.Call{Context: c, Env: plainEnv}
	invalidCases := []struct {
		name string
		args []ast.Value
		want string
	}{
		{"bad item", []ast.Value{"Chest", "3"}, "Error: invalid_goal_contribution"},
		{"bad item dash", []ast.Value{"chest-item", "3"}, "Error: invalid_goal_contribution"},
		{"zero quantity", []ast.Value{"chest", "0"}, "Error: invalid_goal_contribution"},
		{"leading zero", []ast.Value{"chest", "03"}, "Error: invalid_goal_contribution"},
		{"negative", []ast.Value{"chest", "-1"}, "Error: invalid_goal_contribution"},
		{"decimal", []ast.Value{"chest", "1.5"}, "Error: invalid_goal_contribution"},
		{"too big", []ast.Value{"chest", "1000000001"}, "Error: invalid_goal_contribution"},
		{"overflow", []ast.Value{"chest", "9999999999999999999999999"}, "Error: invalid_goal_contribution"},
		{"too many args", []ast.Value{"chest", "3", "receipt", "extra"}, "Error: invalid_goal_contribution"},
		{"long receipt", []ast.Value{"chest", "3", strings.Repeat("r", 201)}, "Error: invalid_goal_receipt"},
		{"blank receipt", []ast.Value{"chest", "3", "   "}, "Error: invalid_goal_receipt"},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			value, err := handler(ctx, call, tc.args)
			if err != nil || value != tc.want {
				t.Fatalf("goal.add(%v) = %#v, %v; want %q", tc.args, value, err, tc.want)
			}
		})
	}

	// Multibyte receipts count runes (UTF-8 native), not UTF-16 code units.
	cMultibyte := communityTestGoalContext("chat", 7)
	cMultibyte.ScopeType = "command"
	cMultibyte.ScopeName = "cmd"
	callMultibyte := &ast.Call{Context: cMultibyte, Env: plainEnv}
	value, err := handler(ctx, callMultibyte, []ast.Value{"chest", "3", strings.Repeat("ñ", 200)})
	if err != nil || value != "Error: goal_contribution_failed" {
		t.Fatalf("200-rune multibyte receipt = %#v, %v", value, err)
	}
	value, err = handler(ctx, callMultibyte, []ast.Value{"chest", "3", strings.Repeat("ñ", 201)})
	if err != nil || value != "Error: invalid_goal_receipt" {
		t.Fatalf("201-rune multibyte receipt = %#v, %v", value, err)
	}

	// Platform and LLM origin reject before parsing arguments.
	cKick := communityTestContext("123")
	cKick.Platform = "kick"
	value, err = handler(ctx, &ast.Call{Context: cKick, Env: plainEnv}, []ast.Value{"bad item", "0"})
	if err != nil || value != "Error: goal_permission_required" {
		t.Fatalf("non-twitch = %#v, %v", value, err)
	}
	cLLM := communityTestContext("123")
	cLLM.Authorization = &ast.Authorization{Origin: "llm", Identity: &ast.UserIdentity{Level: 10}}
	value, err = handler(ctx, &ast.Call{Context: cLLM, Env: plainEnv}, []ast.Value{"chest", "3"})
	if err != nil || value != "Error: goal_permission_required" {
		t.Fatalf("llm origin = %#v, %v", value, err)
	}

	// No effect provenance: trusted chat authority and an explicit receipt/scope are required.
	cForged := communityTestGoalContext("authored", 10)
	cForged.EventData = map[string]any{"badges": []any{map[string]any{"set_id": "moderator"}}}
	value, err = handler(ctx, &ast.Call{Context: cForged, Env: plainEnv}, []ast.Value{"chest", "3"})
	if err != nil || value != "Error: goal_permission_required" {
		t.Fatalf("forged authored = %#v, %v", value, err)
	}
	cLow := communityTestGoalContext("chat", 6)
	value, err = handler(ctx, &ast.Call{Context: cLow, Env: plainEnv}, []ast.Value{"chest", "3", "receipt"})
	if err != nil || value != "Error: goal_permission_required" {
		t.Fatalf("low chat level = %#v, %v", value, err)
	}
	cChat := communityTestGoalContext("chat", 7)
	cChat.ScopeType = ""
	cChat.ScopeName = ""
	value, err = handler(ctx, &ast.Call{Context: cChat, Env: plainEnv}, []ast.Value{"chest", "3"})
	if err != nil || value != "Error: goal_receipt_required" {
		t.Fatalf("missing receipt = %#v, %v", value, err)
	}
	value, err = handler(ctx, &ast.Call{Context: cChat, Env: plainEnv}, []ast.Value{"chest", "3", "receipt"})
	if err != nil || value != "Error: goal_scope_required" {
		t.Fatalf("missing scope = %#v, %v", value, err)
	}
}

func TestCommunityGoalEffectsProvenanceAndProviderErrors(t *testing.T) {
	handler, _, _ := func() (ast.Handler, ast.FunctionMeta, bool) {
		r := ast.NewRegistry()
		if err := registerCommunity(r, Adapters{}); err != nil {
			t.Fatalf("registerCommunity: %v", err)
		}
		h, m, found := r.Lookup("goal.add")
		return h, m, found
	}()
	ctx := context.Background()

	// Chat actor without broadcaster/moderator authority is refused.
	noAuth := communityTestEffect("123", "chat-command", "message-1", "2026-12-17T12:00:00Z", "77", "Viewer")
	cNoAuth := communityTestContext("123")
	cNoAuth.EffectContext = noAuth
	value, err := handler(ctx, &ast.Call{Context: cNoAuth, Env: &platform.Env{}}, []ast.Value{"chest", "3"})
	if err != nil || value != "Error: goal_permission_required" {
		t.Fatalf("unauthorized chat effect = %#v, %v", value, err)
	}

	// Moderator badge grants chat authority; Mongo unavailability maps to the baseline string.
	moderator := communityTestEffect("123", "chat-command", "message-2", "2026-12-17T12:00:00Z", "77", "Mod", "moderator")
	cMod := communityTestContext("123")
	cMod.EffectContext = moderator
	value, err = handler(ctx, &ast.Call{Context: cMod, Env: &platform.Env{}}, []ast.Value{"chest", "3", "sale_42"})
	if err != nil || value != "Error: goal_contribution_failed" {
		t.Fatalf("moderator goal.add with unavailable Mongo = %#v, %v", value, err)
	}

	// Broadcaster actor also grants chat authority.
	broadcaster := communityTestEffect("123", "chat-command", "message-3", "2026-12-17T12:00:00Z", "123", "Streamer")
	cBroadcaster := communityTestContext("123")
	cBroadcaster.EffectContext = broadcaster
	value, err = handler(ctx, &ast.Call{Context: cBroadcaster, Env: &platform.Env{}}, []ast.Value{"chest", "1000000000"})
	if err != nil || value != "Error: goal_contribution_failed" {
		t.Fatalf("broadcaster goal.add = %#v, %v", value, err)
	}

	// A verified EventSub action without a journaled receipt raises the retry exception.
	eventEffect := communityTestEventEffect("123", "eventsub-event-1")
	cEvent := communityTestContext("123")
	cEvent.EffectContext = eventEffect
	value, err = handler(ctx, &ast.Call{Context: cEvent, Env: &platform.Env{}}, []ast.Value{"chest", "3"})
	if value != nil || err == nil {
		t.Fatalf("eventsub journal failure = %#v, %v", value, err)
	}
	var required *communityRequiredGoalContributionError
	if !errors.As(err, &required) || err.Error() != "Required goal contribution could not be journaled" {
		t.Fatalf("eventsub error = %T %v", err, err)
	}

	// Twitch event without EventSub scope is not authorized.
	unscoped := ast.NewTwitchEffectContext(ast.TwitchEffectInput{
		ChannelID: "123",
		Origin:    ast.EffectOrigin{Kind: "twitch-event", ID: "e-1", OccurredAt: "2026-12-17T12:00:00Z"},
		Actor:     ast.EffectActor{UserID: "77", DisplayName: "Eventer"},
	})
	scopedCommand := ast.ScopeEffect(unscoped, "123", "command:cmd")
	cUnscoped := communityTestContext("123")
	cUnscoped.EffectContext = scopedCommand
	value, err = handler(ctx, &ast.Call{Context: cUnscoped, Env: &platform.Env{}}, []ast.Value{"chest", "3"})
	if err != nil || value != "Error: goal_permission_required" {
		t.Fatalf("non-eventsub twitch event = %#v, %v", value, err)
	}

	// Event provenance requires the authored authorization origin.
	cWrongOrigin := communityTestGoalContext("chat", 7)
	cWrongOrigin.EffectContext = eventEffect
	value, err = handler(ctx, &ast.Call{Context: cWrongOrigin, Env: &platform.Env{}}, []ast.Value{"chest", "3"})
	if err != nil || value != "Error: goal_permission_required" {
		t.Fatalf("eventsub with chat authorization = %#v, %v", value, err)
	}
}

func TestCommunityJSONAndGoalHashes(t *testing.T) {
	payload := communityJSONStringify(map[string]any{
		"text": "ñandú 😀 <tag> & \"quoted\"",
	})
	if strings.Contains(payload, `\u`) || strings.Contains(payload, `\u003c`) {
		t.Fatalf("JSON escaped UTF-8/HTML: %s", payload)
	}
	if !strings.Contains(payload, "ñandú 😀 <tag> &") {
		t.Fatalf("JSON lost multibyte content: %s", payload)
	}
}
