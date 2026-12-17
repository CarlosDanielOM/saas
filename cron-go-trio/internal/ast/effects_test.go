package ast

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func chatEffect(t *testing.T) *Effect {
	t.Helper()
	e := NewTwitchEffect(EffectInput{
		ChannelID: "123",
		Origin:    EffectOrigin{Kind: OriginChatCommand, ID: "msg-1", OccurredAt: "2026-12-17T10:00:00.000Z"},
		Actor: EffectActor{UserID: "9", DisplayName: "Zoë", Chat: &EffectChat{
			Login: "zoe", Message: "!pet 🐱", Badges: []EffectBadge{{SetID: strings.Repeat("ñ", 100), ID: "1"}},
		}},
	})
	if e == nil {
		t.Fatal("valid effect rejected")
	}
	return e
}

func TestEffectValidation(t *testing.T) {
	valid := EffectInput{ChannelID: "123", Origin: EffectOrigin{Kind: OriginTwitchEvent, ID: "evt", OccurredAt: "2026-12-17T10:00:00Z"}, Actor: EffectActor{UserID: "9"}}
	if NewTwitchEffect(valid) == nil {
		t.Fatal("valid input rejected")
	}
	bad := []func(*EffectInput){
		func(in *EffectInput) { in.ChannelID = "abc" },
		func(in *EffectInput) { in.ChannelID = strings.Repeat("1", 31) },
		func(in *EffectInput) { in.Origin.ID = "  " },
		func(in *EffectInput) { in.Origin.ID = strings.Repeat("é", 201) },
		func(in *EffectInput) { in.Origin.OccurredAt = "yesterday" },
		func(in *EffectInput) { in.Origin.Kind = "webhook" },
		func(in *EffectInput) { in.Actor.UserID = "" },
		func(in *EffectInput) { in.Actor.DisplayName = strings.Repeat("🎉", 101) },
	}
	for i, mutate := range bad {
		in := valid
		mutate(&in)
		if NewTwitchEffect(in) != nil {
			t.Errorf("case %d accepted", i)
		}
	}
	// 100 multibyte runes is within the limit even though it is 400 bytes.
	ok := valid
	ok.Actor.DisplayName = strings.Repeat("🎉", 100)
	if NewTwitchEffect(ok) == nil {
		t.Error("rune limit must count runes, not bytes")
	}
}

func TestEffectKeysAndScopes(t *testing.T) {
	root := chatEffect(t)
	if _, ok := root.NextPetAction("123"); ok {
		t.Error("unscoped effect must not act")
	}
	if root.Fork() != nil || root.Scope("999", "command:1") != nil || root.Scope("123", "") != nil {
		t.Error("fork/scope guards")
	}
	cmd := root.Scope("123", "command:1")
	a0, ok0 := cmd.NextPetAction("123")
	a1, ok1 := cmd.NextPetAction("123")
	if !ok0 || !ok1 ||
		a0.ActionKey != "pet:v1:16bc3290133ee2a0604128c9ec789da11eef8959b0720b3539d3192cebf061d6" ||
		a1.ActionKey != "pet:v1:d699c3a86edba8b2fa7a57bdeaba7f83a49f657bc9fcaa3b5a02f3a7bbe4f125" {
		t.Errorf("pet keys = %s %s", a0.ActionKey, a1.ActionKey)
	}
	if _, ok := cmd.NextPetAction("456"); ok {
		t.Error("other channel must be refused")
	}
	g, _ := cmd.NextGoalContribution("123")
	if g.ActionKey != "goal:v1:16bc3290133ee2a0604128c9ec789da11eef8959b0720b3539d3192cebf061d6" || g.EventsubConfig {
		t.Errorf("goal = %+v", g)
	}
	if len([]rune(a0.Actor.Chat.Badges[0].SetID)) != 80 || a0.Actor.DisplayName != "Zoë" {
		t.Errorf("actor = %+v", a0.Actor.Chat.Badges[0])
	}
	a0.Actor.Chat.Badges[0].ID = "mutated"
	if again, _ := cmd.NextPetAction("123"); again.Actor.Chat.Badges[0].ID != "1" {
		t.Error("actions must copy the actor")
	}

	sig, ok, limit := cmd.NextWidgetSignal("123")
	if !ok || limit || sig.ActionKey != "signal:v1:99ee1e4f8837dce0d73d0855907e1da0ad551c48c05d44e763dcad5f6c6ceab0" {
		t.Errorf("signal = %s %v %v", sig.ActionKey, ok, limit)
	}
	branch := cmd.Fork()
	for i := 1; i < WidgetSignalsPerRun; i++ {
		if _, ok, _ := branch.NextWidgetSignal("123"); !ok {
			t.Fatalf("signal %d refused", i)
		}
	}
	if _, ok, limit := cmd.NextWidgetSignal("123"); ok || !limit {
		t.Error("signal budget must be shared across forks")
	}

	event := NewTwitchEffect(EffectInput{ChannelID: "123", Origin: EffectOrigin{Kind: OriginTwitchEvent, ID: "e", OccurredAt: "2026-12-17"}, Actor: EffectActor{UserID: "9"}})
	fork := event.Scope("123", "eventsub:9").Fork()
	gc, _ := fork.NextGoalContribution("123")
	if gc.ActionKey != "goal:v1:681b73bae9bfa9d4333e1ae0795af06b5797f4506c8118f532401b1f79cce348" || !gc.EventsubConfig {
		t.Errorf("eventsub goal = %+v", gc)
	}

	if _, err := json.Marshal(map[string]any{"effect": cmd}); !errors.Is(err, ErrEffectNotSerializable) {
		t.Errorf("marshal err = %v", err)
	}
	var nilEffect *Effect
	if nilEffect.ChannelID() != "" || nilEffect.Fork() != nil {
		t.Error("nil effect helpers")
	}
}

func TestAuthoredReferencesForkEffects(t *testing.T) {
	te := newTestEngine(t, Options{})
	scoped := chatEffect(t).Scope("123", "command:1")
	res, err := te.RenderSpecial(context.Background(), "#(a) #(a)", SpecialContext{ChannelID: "123", Effect: scoped}, SpecialDeps{})
	if err != nil || len(res.References) != 2 {
		t.Fatalf("refs = %+v %v", res, err)
	}
	k0, _ := res.References[0].Effect.NextPetAction("123")
	k1, _ := res.References[1].Effect.NextPetAction("123")
	if k0.ActionKey == k1.ActionKey || k0.ActionKey == "" {
		t.Errorf("forks must differ: %s %s", k0.ActionKey, k1.ActionKey)
	}
	if !errors.Is(func() error { _, err := json.Marshal(res.References[0]); return err }(), ErrEffectNotSerializable) {
		t.Error("references carrying effects must not serialize")
	}
}

func TestSpecialContextAndPlaceholders(t *testing.T) {
	newID := func() string { return "0123456789abcdef0123456789abcdef" }
	ph := ResolveArgumentPlaceholders("a=&p1 b=&p2 rest=&t &p1", "uno dós tres 🎉", false, newID)
	if ph.Text != "a=uno b=dós rest=tres 🎉 uno" || ph.Error != "" {
		t.Errorf("plain = %+v", ph)
	}
	lit := ResolveArgumentPlaceholders("&p1 &t", "$(x) y", true, newID)
	if lit.Text != "%(cmd_arg_0123456789abcdef0123456789abcdef_0) %(cmd_arg_0123456789abcdef0123456789abcdef_1)" ||
		lit.Variables["cmd_arg_0123456789abcdef0123456789abcdef_0"] != "$(x)" || lit.Variables["cmd_arg_0123456789abcdef0123456789abcdef_1"] != "y" {
		t.Errorf("literal = %+v", lit)
	}
	if bad := ResolveArgumentPlaceholders("&t &p2", "a b", false, newID); bad.Error != "cannot create new &pN after &t" {
		t.Errorf("order error = %+v", bad)
	}
	if same := ResolveArgumentPlaceholders("&pa &tag", "x", false, nil); same.Text != "&pa &tag" {
		t.Errorf("non-placeholders = %q", same.Text)
	}

	event := map[string]any{
		"chatter_user_id": "5", "chatter_user_login": "ana", "chatter_user_name": "Ána",
		"broadcaster_user_id": "123", "bits": float64(0), "cheer": map[string]any{"bits": float64(50)}, "viewers": nil,
		"badges": []any{map[string]any{"set_id": "moderator"}},
	}
	ec := NewSpecialContext(SpecialContext{ChannelID: "123", EventData: event, ScopeName: "  mi   comando ", ScopeAliases: []string{"mi comando", "otro  alias", "otro alias", ""}},
		SpecialDeps{Streamer: &Streamer{ID: "123", Plan: PlanPro}}, map[string]string{"cmd_arg_x_0": "v"})
	if ec.UserID != "5" || ec.UserLogin != "ana" || ec.UserDisplayName != "Ána" || ec.UserPlan != PlanPro ||
		ec.UserLevel != LevelModerator || !ec.SkipFunctionPermissions || ec.Authorization.Origin != "authored" ||
		ec.ScopeName != "mi_comando" || len(ec.ScopeAliases) != 1 || ec.ScopeAliases[0] != "otro_alias" ||
		ec.ExtraContext["bits"] != float64(50) || ec.ExtraContext["viewers"] != float64(0) || ec.Variables["cmd_arg_x_0"] != "v" {
		t.Errorf("special context = %+v extra %v", ec, ec.ExtraContext)
	}

	te := newTestEngine(t, Options{})
	out, err := te.RenderSpecial(context.Background(), `Hola &p1, \$(no) $(count 3) $(say ¿&t!)`, SpecialContext{
		ChannelID: "123", Argument: "Zoë 🎉 fin", Count: 2, UserLevel: Level(1),
	}, SpecialDeps{})
	if err != nil {
		t.Fatal(err)
	}
	if out.ParsedText != "Hola Zoë, $(no) 5 ¿🎉 fin!" || out.Count != 5 || !out.CountModified {
		t.Errorf("render special = %+v", out)
	}
	bad, _ := te.RenderSpecial(context.Background(), "&t &p3", SpecialContext{Argument: "a"}, SpecialDeps{})
	if !strings.HasPrefix(bad.ParsedText, "[Parser error:") {
		t.Errorf("placeholder error = %q", bad.ParsedText)
	}
}

func TestOnSpecialHook(t *testing.T) {
	te := newTestEngine(t, Options{})
	calls := 0
	deps := SpecialDeps{OnSpecial: func(context.Context) { calls++ }}
	if _, err := te.RenderSpecial(context.Background(), "hola &p1", SpecialContext{Argument: "ñ"}, deps); err != nil || calls != 1 {
		t.Errorf("valid render: calls %d err %v", calls, err)
	}
	if res, _ := te.RenderSpecial(context.Background(), "&t &p2", SpecialContext{Argument: "a b"}, deps); calls != 1 || !strings.HasPrefix(res.ParsedText, "[Parser error:") {
		t.Errorf("invalid placeholders must not call the hook: calls %d", calls)
	}
}
