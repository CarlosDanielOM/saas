package ast

import (
	"context"
	"reflect"
	"testing"

	"dimacron/internal/platform"
)

func TestCommandReferencePropagatesLLMIdentityAndState(t *testing.T) {
	registry := testRegistry(t)
	ctx := NewContext()
	ctx.BroadcasterID = "123"
	ctx.UserID = "42"
	ctx.UserLogin = "viewer"
	ctx.UserDisplayName = "Viewer"
	ctx.EnforceFunctionPermissions = true
	ctx.UserLevel = 7
	ctx.Authorization = &Authorization{
		Origin:   "llm",
		Identity: &UserIdentity{Level: 7, Tags: []string{"mod", "sub"}, UserID: "42", Login: "Viewer"},
	}
	ctx.EventData = map[string]any{"keep": "yes"}
	ctx.CommandRefDepth = 2
	ctx.TimerDepth = 3
	ctx.CommandRefBudget = &RefBudget{Remaining: 50}
	ctx.VisitedCommands = map[string]struct{}{"123:root": {}}
	ctx.EffectContext = ScopeEffect(NewTwitchEffectContext(TwitchEffectInput{
		ChannelID: "123",
		Origin:    EffectOrigin{Kind: "chat-command", ID: "m1", OccurredAt: "2026-01-02T03:04:05Z"},
		Actor:     EffectActor{UserID: "42", DisplayName: "Viewer"},
	}), "123", "command:root")

	parsed := Parse("#(child hello world)")
	if parsed.Error != "" {
		t.Fatalf("Parse error = %q", parsed.Error)
	}
	value, err := EvaluateNode(context.Background(), parsed.Ast, &Call{Context: ctx}, registry)
	if err != nil {
		t.Fatal(err)
	}
	if value != "" || len(ctx.CommandReferences) != 1 {
		t.Fatalf("value = %#v refs = %#v", value, ctx.CommandReferences)
	}
	ref := ctx.CommandReferences[0]
	if ref.ChannelID != "123" || ref.CommandName != "child" || ref.Argument != "hello world" {
		t.Fatalf("ref fields = %#v", ref)
	}
	if ref.EventData["keep"] != "yes" || ref.EventData["chatter_user_id"] != "42" ||
		ref.EventData["chatter_user_login"] != "viewer" || ref.EventData["chatter_user_name"] != "Viewer" {
		t.Fatalf("ref eventData = %#v", ref.EventData)
	}
	if len(ctx.EventData) != 1 {
		t.Fatalf("source eventData mutated = %#v", ctx.EventData)
	}
	if ref.Authorization.Origin != "llm" || ref.Authorization.Identity.Level != 7 ||
		!reflect.DeepEqual(ref.Authorization.Identity.Tags, []string{"mod", "sub", "everyone"}) ||
		ref.Authorization.Identity.UserID != "42" || ref.Authorization.Identity.Login != "viewer" {
		t.Fatalf("ref authorization = %#v", ref.Authorization)
	}
	if ref.EffectContext != nil {
		t.Fatalf("LLM reference carried effect authority: %#v", ref.EffectContext)
	}
	if ref.State == nil || ref.State.CommandRefDepth != 3 || ref.State.TimerDepth != 3 ||
		ref.State.CommandRefBudget == nil || ref.State.CommandRefBudget.Remaining != 49 {
		t.Fatalf("ref state = %#v", ref.State)
	}
	if _, ok := ref.State.VisitedCommands["123:root"]; !ok {
		t.Fatalf("parent visited key missing: %#v", ref.State.VisitedCommands)
	}
	if _, ok := ref.State.VisitedCommands["123:child"]; !ok {
		t.Fatalf("child visited key missing: %#v", ref.State.VisitedCommands)
	}
}

type referenceProbeContext struct {
	broadcasterID string
	userID        string
	userLogin     string
	userName      string
	enforce       bool
	authOrigin    string
	authLevel     int
	authTags      []string
	effectPath    []string
	hasParent     bool
	hasChild      bool
	depth         int
	budget        int
	timerDepth    int
	scopeType     string
	scopeName     string
	commandName   string
	aliases       []string
	argument      string
	count         int
}

func TestReferencedCommandPropagatesContextEffectAndState(t *testing.T) {
	registry := testRegistry(t)
	var captured referenceProbeContext
	if err := registry.Register("ref.probe", func(_ context.Context, call *Call, _ []Value) (Value, error) {
		ctx := call.Context
		captured = referenceProbeContext{
			broadcasterID: ctx.BroadcasterID,
			userID:        ctx.UserID,
			userLogin:     ctx.UserLogin,
			userName:      ctx.UserDisplayName,
			enforce:       ctx.EnforceFunctionPermissions,
			scopeType:     ctx.ScopeType,
			scopeName:     ctx.ScopeName,
			commandName:   ctx.CommandName,
			aliases:       append([]string(nil), ctx.ScopeAliases...),
			argument:      ctx.Argument,
			count:         ctx.Count,
			depth:         ctx.CommandRefDepth,
			timerDepth:    ctx.TimerDepth,
		}
		if ctx.CommandRefBudget != nil {
			captured.budget = ctx.CommandRefBudget.Remaining
		}
		if ctx.Authorization != nil {
			captured.authOrigin = ctx.Authorization.Origin
			if ctx.Authorization.Identity != nil {
				captured.authLevel = ctx.Authorization.Identity.Level
				captured.authTags = append([]string(nil), ctx.Authorization.Identity.Tags...)
			}
		}
		if ctx.EffectContext != nil && ctx.EffectContext.state != nil {
			captured.effectPath = append([]string(nil), ctx.EffectContext.state.path...)
		}
		if ctx.VisitedCommands != nil {
			_, captured.hasParent = ctx.VisitedCommands["123:parent"]
			_, captured.hasChild = ctx.VisitedCommands["123:child"]
		}
		return "seen", nil
	}, FunctionMeta{Description: "probe", Syntax: "ref.probe", Category: "test"}); err != nil {
		t.Fatal(err)
	}

	accounts := fakeAccounts{accounts: map[string]*AccountInfo{"123": {ID: "123", Name: "Streamer", PlanTier: PlanPro}}}
	engine, err := NewEngine(&platform.Env{}, Deps{Store: newMemStore(), Registry: registry, Accounts: accounts})
	if err != nil {
		t.Fatal(err)
	}
	commandStore := &fakeCommandStore{doc: &CommandDocument{
		ID: "cmd2", Name: "Alias", Cmd: "child", Message: "Prefix $(ref.probe &t)",
		Enabled: true, Activation: "command", Cooldown: 0, Count: 3, UserLevel: 1,
	}}
	sender := &fakeSender{}
	activity := &fakeActivity{}
	delivery := &DefaultDelivery{
		Sender:   sender,
		Activity: activity,
		Clock:    newFakeClock(),
		Executor: &DefaultReferenceExecutor{Renderer: engine, Commands: commandStore, Accounts: accounts},
	}
	engine.delivery = delivery

	effect := ScopeEffect(NewTwitchEffectContext(TwitchEffectInput{
		ChannelID: "123",
		Origin:    EffectOrigin{Kind: "chat-command", ID: "m1", OccurredAt: "2026-01-02T03:04:05Z"},
		Actor:     EffectActor{UserID: "42", DisplayName: "Viewer"},
	}), "123", "command:parent")
	refState := &RefState{
		VisitedCommands:  map[string]struct{}{"123:parent": {}},
		CommandRefBudget: &RefBudget{Remaining: 50},
		TimerDepth:       1,
	}
	eventData := map[string]any{
		"chatter_user_id":    "42",
		"chatter_user_login": "viewer",
		"chatter_user_name":  "Viewer",
		"keep":               "yes",
	}
	result, err := engine.Execute(context.Background(), Request{
		Mode:   ModeExecute,
		Source: "Root #(child hello)",
		Context: ContextSpec{
			ChannelID:     "123",
			ScopeType:     "command",
			ScopeName:     "parent",
			EventData:     eventData,
			EffectContext: effect,
			RefState:      refState,
		},
		Delivery: DeliveryOptions{ChatEnabled: true, Origin: "command"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Delivery.Error || !result.Delivery.Attempted || result.Delivery.Sent != 2 ||
		len(sender.calls) != 2 || sender.calls[0].text != "Root" || sender.calls[1].text != "Prefix seen" {
		t.Fatalf("delivery = %#v sender=%#v", result.Delivery, sender.calls)
	}
	if len(result.CommandReferences) != 1 {
		t.Fatalf("result refs = %#v", result.CommandReferences)
	}
	rootRef := result.CommandReferences[0]
	if rootRef.CommandName != "child" || rootRef.Argument != "hello" ||
		rootRef.Authorization.Origin != "authored" ||
		!reflect.DeepEqual(rootRef.Authorization.Identity.Tags, []string{"broadcaster", "everyone"}) {
		t.Fatalf("root ref = %#v", rootRef)
	}
	if rootRef.EffectContext == nil || rootRef.EffectContext.state == nil ||
		!reflect.DeepEqual(rootRef.EffectContext.state.path, []string{"command:parent", "reference:0"}) {
		t.Fatalf("root ref effect = %#v", rootRef.EffectContext)
	}
	if refState.CommandRefBudget.Remaining != 49 || len(eventData) != 4 {
		t.Fatalf("shared state/event mutation: budget=%d eventData=%#v", refState.CommandRefBudget.Remaining, eventData)
	}

	if captured.broadcasterID != "123" || captured.userID != "42" || captured.userLogin != "viewer" ||
		captured.userName != "Viewer" || captured.enforce {
		t.Fatalf("probe identity = %#v", captured)
	}
	if captured.authOrigin != "authored" || captured.authLevel != 10 ||
		!reflect.DeepEqual(captured.authTags, []string{"broadcaster"}) {
		t.Fatalf("probe authorization = %#v", captured)
	}
	if !reflect.DeepEqual(captured.effectPath, []string{"command:parent", "reference:0", "command:cmd2"}) {
		t.Fatalf("probe effect path = %#v", captured.effectPath)
	}
	if !captured.hasParent || !captured.hasChild || captured.depth != 1 || captured.budget != 49 || captured.timerDepth != 1 {
		t.Fatalf("probe ref state = %#v", captured)
	}
	if captured.scopeType != "command" || captured.scopeName != "child" || captured.commandName != "child" ||
		!reflect.DeepEqual(captured.aliases, []string{"Alias"}) || captured.argument != "hello" || captured.count != 3 {
		t.Fatalf("probe scope = %#v", captured)
	}
}
