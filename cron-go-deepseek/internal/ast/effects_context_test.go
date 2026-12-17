package ast

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"dimacron/internal/platform"
)

func scopedTestEffect() *EffectContext {
	effect := NewTwitchEffectContext(TwitchEffectInput{
		ChannelID: "12345",
		Origin: EffectOrigin{
			Kind:       "chat-command",
			ID:         "message-1",
			OccurredAt: "2026-01-02T03:04:05Z",
		},
		Actor: EffectActor{
			UserID:      "42",
			DisplayName: "Viewer",
			Chat: &EffectChat{
				Login:   "viewer",
				Message: "!cmd hi",
				Badges: []EffectBadge{
					{SetID: "moderator", ID: "1", Info: ""},
				},
			},
		},
	})
	if effect == nil {
		panic("expected valid effect")
	}
	scoped := ScopeEffect(effect, "12345", "command:cmd")
	if scoped == nil {
		panic("expected scoped effect")
	}
	return scoped
}

func TestTwitchEffectContextValidation(t *testing.T) {
	valid := TwitchEffectInput{
		ChannelID: "12345",
		Origin:    EffectOrigin{Kind: "twitch-event", ID: "evt-1", OccurredAt: "2026-01-02T03:04:05Z"},
		Actor:     EffectActor{UserID: "42", DisplayName: "Viewer"},
	}
	if NewTwitchEffectContext(valid) == nil {
		t.Fatal("valid event context rejected")
	}
	bad := []TwitchEffectInput{
		{ChannelID: "abc", Origin: valid.Origin, Actor: valid.Actor},
		{ChannelID: "123", Origin: EffectOrigin{Kind: "oauth_desktop", ID: "e", OccurredAt: valid.Origin.OccurredAt}, Actor: valid.Actor},
		{ChannelID: "123", Origin: EffectOrigin{Kind: "twitch-event", ID: " ", OccurredAt: valid.Origin.OccurredAt}, Actor: valid.Actor},
		{ChannelID: "123", Origin: EffectOrigin{Kind: "twitch-event", ID: "e", OccurredAt: "not-a-date"}, Actor: valid.Actor},
		{ChannelID: "123", Origin: valid.Origin, Actor: EffectActor{UserID: " ", DisplayName: "Viewer"}},
	}
	for i, input := range bad {
		if NewTwitchEffectContext(input) != nil {
			t.Fatalf("bad input %d accepted", i)
		}
	}
	// Invalid chat details drop chat but keep the effect authority.
	eventWithBadChat := valid
	eventWithBadChat.Origin.Kind = "chat-command"
	eventWithBadChat.Actor.Chat = &EffectChat{Login: "bad login!", Message: "hi"}
	effect := NewTwitchEffectContext(eventWithBadChat)
	if effect == nil {
		t.Fatal("bad chat should not drop effect")
	}
	scoped := ScopeEffect(effect, "12345", "command:x")
	action, ok := NextPetAction(scoped, "12345")
	if !ok || action.Actor.Chat != nil {
		t.Fatalf("chat sanitization = %#v, %v", action, ok)
	}
}

func TestEffectScopeForkKeysAndBudget(t *testing.T) {
	effect := scopedTestEffect()
	if ScopeEffect(effect, "other", "command:x") != nil {
		t.Fatal("wrong channel scope accepted")
	}
	if ScopeEffect(effect, "12345", "") != nil {
		t.Fatal("empty config id scope accepted")
	}
	if ForkEffect(NewTwitchEffectContext(TwitchEffectInput{
		ChannelID: "12345",
		Origin:    EffectOrigin{Kind: "twitch-event", ID: "e", OccurredAt: "2026-01-02T03:04:05Z"},
		Actor:     EffectActor{UserID: "42", DisplayName: "Viewer"},
	})) != nil {
		t.Fatal("unscoped effect forked")
	}
	pet1, ok := NextPetAction(effect, "12345")
	if !ok || pet1.ActionKey == "" || !strings.HasPrefix(pet1.ActionKey, "pet:v1:") {
		t.Fatalf("pet action = %#v", pet1)
	}
	goal1, ok := NextGoalContribution(effect, "12345")
	if !ok || !strings.HasPrefix(goal1.ActionKey, "goal:v1:") || goal1.EventsubConfig {
		t.Fatalf("goal action = %#v", goal1)
	}
	pet2, _ := NextPetAction(effect, "12345")
	if pet2.ActionKey == pet1.ActionKey {
		t.Fatal("pet action keys repeated")
	}
	// goal counter did not advance pet counter and vice versa.
	expectedPet := "pet:v1:" + sha256Hex(jsStringify([]any{[]string{"command:cmd"}, 0}))
	if pet1.ActionKey != expectedPet {
		t.Fatalf("pet key = %q, want %q", pet1.ActionKey, expectedPet)
	}

	fork0 := ForkEffect(effect)
	fork1 := ForkEffect(effect)
	if fork0 == nil || fork1 == nil {
		t.Fatal("fork failed")
	}
	if fork0.state.path[len(fork0.state.path)-1] != "reference:2" ||
		fork1.state.path[len(fork1.state.path)-1] != "reference:3" {
		t.Fatalf("fork paths = %v %v", fork0.state.path, fork1.state.path)
	}
	// Widget signal budget is shared across scoped/forked copies.
	for i := 0; i < WidgetSignalsPerRun; i++ {
		signal, status := NextWidgetSignal(fork0, "12345")
		if status != "" || signal == nil || !strings.HasPrefix(signal.ActionKey, "signal:v1:") {
			t.Fatalf("signal %d = %#v status %q", i, signal, status)
		}
	}
	if signal, status := NextWidgetSignal(fork1, "12345"); status != "limit" || signal != nil {
		t.Fatalf("signal limit = %#v %q", signal, status)
	}
	if signal, status := NextWidgetSignal(effect, "12345"); status != "limit" {
		t.Fatalf("shared budget = %#v %q", signal, status)
	}
	if signal, status := NextWidgetSignal(nil, "12345"); status != "unavailable" || signal != nil {
		t.Fatalf("nil effect = %#v %q", signal, status)
	}

	serialized, err := json.Marshal(effect)
	if err == nil {
		t.Fatalf("effect serialized: %s", serialized)
	}
	var roundTrip EffectContext
	if err := json.Unmarshal([]byte(`{}`), &roundTrip); err != nil {
		t.Fatal(err)
	}
	if _, ok := NextPetAction(&roundTrip, "12345"); ok {
		t.Fatal("deserialized effect kept authority")
	}
	eventsub := ScopeEffect(NewTwitchEffectContext(TwitchEffectInput{
		ChannelID: "12345",
		Origin:    EffectOrigin{Kind: "twitch-event", ID: "e", OccurredAt: "2026-01-02T03:04:05Z"},
		Actor:     EffectActor{UserID: "42", DisplayName: "Viewer"},
	}), "12345", "eventsub:cfg1:channel.follow")
	goalEvent, ok := NextGoalContribution(eventsub, "12345")
	if !ok || !goalEvent.EventsubConfig {
		t.Fatalf("eventsub goal = %#v", goalEvent)
	}
}

func TestArgumentPlaceholders(t *testing.T) {
	text, vars, errText := ResolveArgumentPlaceholders("Hello &p1 and &t", "one two three", false)
	if errText != "" || text != "Hello one and two three" || len(vars) != 0 {
		t.Fatalf("nonliteral = %q %v %q", text, vars, errText)
	}
	text, vars, errText = ResolveArgumentPlaceholders("&p2 &t", "a b c", true)
	if errText != "" || len(vars) != 2 {
		t.Fatalf("literal = %q %v %q", text, vars, errText)
	}
	if !strings.Contains(text, "%(") || !strings.Contains(text, ") ") {
		t.Fatalf("literal text = %q", text)
	}
	values := make([]string, 0, len(vars))
	for _, value := range vars {
		values = append(values, value)
	}
	if !containsString(values, "b") || !containsString(values, "c") {
		t.Fatalf("literal vars = %#v", vars)
	}
	_, _, errText = ResolveArgumentPlaceholders("&t &p1", "a b", true)
	if errText != "cannot create new &pN after &t" {
		t.Fatalf("invalid order error = %q", errText)
	}
	// Reusing an already-created position after &t is allowed.
	if _, _, errText := ResolveArgumentPlaceholders("&p1 &t &p1", "a b", true); errText != "" {
		t.Fatalf("reused position after &t error = %q", errText)
	}
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func TestResolveAuthoredUserLevelAndContextConstruction(t *testing.T) {
	if got := ResolveAuthoredAstUserLevel(map[string]any{}, nil); got != 10 {
		t.Fatalf("no chatter level = %d", got)
	}
	chatter := map[string]any{"chatter_user_id": "42", "chatter_user_login": "viewer", "chatter_user_name": "Viewer"}
	if got := ResolveAuthoredAstUserLevel(chatter, nil); got != 1 {
		t.Fatalf("viewer level = %d", got)
	}
	mod := map[string]any{
		"chatter_user_id": "42",
		"badges": []any{
			map[string]any{"set_id": "moderator"},
		},
	}
	if got := ResolveAuthoredAstUserLevel(mod, nil); got != 7 {
		t.Fatalf("moderator badge level = %d", got)
	}
	provided := 5
	if got := ResolveAuthoredAstUserLevel(mod, &provided); got != 7 {
		t.Fatalf("provided 5 with mod badge = %d", got)
	}
	provided = 8
	if got := ResolveAuthoredAstUserLevel(mod, &provided); got != 8 {
		t.Fatalf("provided 8 = %d", got)
	}

	accounts := fakeAccounts{accounts: map[string]*AccountInfo{
		"123": {ID: "123", Name: "Streamer", PlanTier: PlanPremium},
	}}
	spec := ContextSpec{
		ChannelID:    "123",
		ScopeName:    " My Timer ",
		ScopeAliases: []string{"My Timer", " x  y ", "default", "x_y"},
		EventData: map[string]any{
			"chatter_user_id":    "42",
			"chatter_user_login": "viewer",
			"chatter_user_name":  "Viewer",
			"bits":               10,
			"cheer":              map[string]any{"bits": 99},
		},
		EventsubData: map[string]any{"name": "ignored"},
		Variables:    map[string]string{"seed": "1"},
		ExtraContext: map[string]any{"custom": "x"},
		UserLevel:    &provided,
		RefState: &RefState{
			VisitedCommands:  map[string]struct{}{"123:other": {}},
			CommandRefDepth:  2,
			CommandRefBudget: &RefBudget{Remaining: 7},
			TimerDepth:       1,
		},
	}
	ctx, err := CreateSpecialContext(context.Background(), accounts, spec, map[string]string{"literal": "two"})
	if err != nil {
		t.Fatal(err)
	}
	if ctx.ScopeType != "command" || ctx.ScopeName != "My_Timer" {
		t.Fatalf("scope = %q %q", ctx.ScopeType, ctx.ScopeName)
	}
	if len(ctx.ScopeAliases) != 1 || ctx.ScopeAliases[0] != "x_y" {
		t.Fatalf("aliases = %#v", ctx.ScopeAliases)
	}
	if ctx.UserDisplayName != "Viewer" || ctx.UserLogin != "viewer" || ctx.UserID != "42" {
		t.Fatalf("chatter = %q %q %q", ctx.UserDisplayName, ctx.UserLogin, ctx.UserID)
	}
	if bits, ok := ctx.ExtraContext["bits"]; !ok || bits != float64(10) {
		t.Fatalf("bits = %#v", ctx.ExtraContext["bits"])
	}
	if _, ok := ctx.ExtraContext["viewers"]; ok {
		t.Fatalf("unexpected viewers key: %#v", ctx.ExtraContext)
	}
	if ctx.UserPlan != PlanPremium || ctx.Streamer == nil || ctx.Streamer.Name != "Streamer" {
		t.Fatalf("plan/streamer = %q %#v", ctx.UserPlan, ctx.Streamer)
	}
	if ctx.Variables["seed"] != "1" || ctx.Variables["literal"] != "two" {
		t.Fatalf("variables = %#v", ctx.Variables)
	}
	if ctx.EnforceFunctionPermissions || ctx.UserLevel != 8 {
		t.Fatalf("permission = %v level=%d", ctx.EnforceFunctionPermissions, ctx.UserLevel)
	}
	if ctx.Authorization == nil || ctx.Authorization.Origin != "authored" ||
		ctx.Authorization.Identity == nil || ctx.Authorization.Identity.Level != 8 ||
		len(ctx.Authorization.Identity.Tags) != 0 {
		t.Fatalf("authorization = %#v", ctx.Authorization)
	}
	if ctx.CommandRefBudget == nil || ctx.CommandRefBudget.Remaining != 7 ||
		ctx.CommandRefDepth != 2 || ctx.TimerDepth != 1 {
		t.Fatalf("ref state = %#v", ctx)
	}
	if _, ok := ctx.VisitedCommands["123:other"]; !ok {
		t.Fatal("visited command missing")
	}

	// No chatter identity gives broadcaster level and broadcaster tag.
	broadcasterCtx, err := CreateSpecialContext(context.Background(), accounts, ContextSpec{ChannelID: "123", ScopeType: "timer", ScopeName: "t"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if broadcasterCtx.UserLevel != 10 || broadcasterCtx.Authorization.Identity == nil ||
		len(broadcasterCtx.Authorization.Identity.Tags) != 1 || broadcasterCtx.Authorization.Identity.Tags[0] != "broadcaster" {
		t.Fatalf("broadcaster auth = %#v", broadcasterCtx.Authorization)
	}
	if broadcasterCtx.UserPlan != PlanPremium {
		t.Fatalf("plan fallback = %q", broadcasterCtx.UserPlan)
	}
}

func TestPlaceholdersThroughEngine(t *testing.T) {
	store := newMemStore()
	registry := testRegistry(t)
	accounts := fakeAccounts{accounts: map[string]*AccountInfo{"123": {ID: "123", Name: "Streamer", PlanTier: PlanPro}}}
	delivery := &recordingDelivery{}
	engine, err := NewEngine(&platform.Env{}, Deps{Store: store, Registry: registry, Accounts: accounts, Delivery: delivery})
	if err != nil {
		t.Fatal(err)
	}
	result, err := engine.Execute(context.Background(), Request{
		Mode:             ModeRender,
		Source:           "Hi $(upper &p1) - &t",
		LiteralArguments: true,
		Context:          ContextSpec{ChannelID: "123", Argument: "one $(probe) three"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.ParsedText != "Hi ONE - $(probe) three" {
		t.Fatalf("literal placeholders = %q", result.ParsedText)
	}
}

type recordingDelivery struct {
	messages []DeliveryMessage
	options  []DeliveryOptions
	result   DeliveryResult
	err      error
}

func (d *recordingDelivery) Deliver(ctx context.Context, channelID string, message DeliveryMessage, options DeliveryOptions) (DeliveryResult, error) {
	if err := ctx.Err(); err != nil {
		return DeliveryResult{}, err
	}
	d.messages = append(d.messages, message)
	d.options = append(d.options, options)
	return d.result, d.err
}
