package ast

import (
	"context"
	"strings"
	"testing"

	"dimacron/internal/platform"
)

func TestNodeGuardsDetectAIAndCommandRefs(t *testing.T) {
	cases := []struct {
		source        string
		hasAI         bool
		hasCommandRef bool
	}{
		{source: "$(timer 5 hello)", hasAI: false, hasCommandRef: false},
		{source: "$(timer 5 $(ai hi))", hasAI: true, hasCommandRef: false},
		{source: "$(timer 5 $(say $(ai hi)))", hasAI: true, hasCommandRef: false},
		{source: "$(timer 5 #(other))", hasAI: false, hasCommandRef: true},
		{source: "$(timer 5 $(say #(other)))", hasAI: false, hasCommandRef: true},
	}
	for _, tc := range cases {
		parsed := Parse(tc.source)
		if parsed.Error != "" {
			t.Fatalf("Parse(%q) error = %q", tc.source, parsed.Error)
		}
		if got := NodeContainsFunction(parsed.Ast, "ai"); got != tc.hasAI {
			t.Fatalf("NodeContainsFunction(%q) = %v, want %v", tc.source, got, tc.hasAI)
		}
		if got := NodeContainsCommandRef(parsed.Ast); got != tc.hasCommandRef {
			t.Fatalf("NodeContainsCommandRef(%q) = %v, want %v", tc.source, got, tc.hasCommandRef)
		}
	}
}

func guardTestRegistry(t *testing.T, providerCalls *int) *Registry {
	t.Helper()
	registry := NewRegistry()
	if err := registry.Register("ai", func(context.Context, *Call, []Value) (Value, error) {
		*providerCalls = *providerCalls + 1
		return "ai-result", nil
	}, FunctionMeta{Description: "ai", Syntax: "ai prompt", Category: "test"}); err != nil {
		t.Fatalf("register ai: %v", err)
	}
	if err := registry.Register("say", func(_ context.Context, _ *Call, args []Value) (Value, error) {
		return strings.Join([]string{}, ""), nil
	}, FunctionMeta{Description: "say", Syntax: "say text", Category: "test"}); err != nil {
		t.Fatalf("register say: %v", err)
	}
	return registry
}

func TestAIToolTimerBlocksDeferredAIRecursionWithoutRestrictingAuthoredTimers(t *testing.T) {
	providerCalls := 0
	registry := guardTestRegistry(t, &providerCalls)
	for _, source := range []string{"$(timer 5 $(ai hi))", "$(timer 5 #(other))"} {
		t.Run("ai tool blocks "+source, func(t *testing.T) {
			ctx := NewContext()
			ctx.BroadcasterID = "123"
			ctx.Platform = "twitch"
			scheduled := 0
			ctx.TimerScheduler = func(context.Context, AstTimerJob, []byte) error {
				scheduled++
				return nil
			}
			parsed := Parse(source)
			if parsed.Error != "" {
				t.Fatalf("Parse error = %q", parsed.Error)
			}
			value, err := EvaluateNode(WithAIToolExecution(context.Background()), parsed.Ast, &Call{Context: ctx}, registry)
			if err != nil {
				t.Fatal(err)
			}
			if jsStringNullish(value) != "timer: ai is not available from the AI tool" {
				t.Fatalf("value = %q", jsStringNullish(value))
			}
			if scheduled != 0 || providerCalls != 0 {
				t.Fatalf("scheduled=%d providerCalls=%d", scheduled, providerCalls)
			}
		})
	}

	t.Run("benign ai tool timer still schedules", func(t *testing.T) {
		ctx := NewContext()
		ctx.BroadcasterID = "123"
		ctx.Platform = "twitch"
		var captured AstTimerJob
		ctx.TimerScheduler = func(_ context.Context, job AstTimerJob, _ []byte) error {
			captured = job
			return nil
		}
		parsed := Parse("$(timer 5 hello)")
		if parsed.Error != "" {
			t.Fatalf("Parse error = %q", parsed.Error)
		}
		value, err := EvaluateNode(WithAIToolExecution(context.Background()), parsed.Ast, &Call{Context: ctx}, registry)
		if err != nil || jsStringNullish(value) != "" {
			t.Fatalf("value=%q err=%v", jsStringNullish(value), err)
		}
		if captured.Body == nil {
			t.Fatal("benign timer was not scheduled")
		}
		bodyValue, err := EvaluateNode(context.Background(), captured.Body, &Call{Context: ctx}, registry)
		if err != nil || jsStringNullish(bodyValue) != "hello" {
			t.Fatalf("body = %q err=%v", jsStringNullish(bodyValue), err)
		}
	})

	t.Run("authored timer with ai still schedules and runs", func(t *testing.T) {
		providerCalls = 0
		ctx := NewContext()
		ctx.BroadcasterID = "123"
		ctx.Platform = "twitch"
		ctx.EnforceFunctionPermissions = false
		var captured AstTimerJob
		ctx.TimerScheduler = func(_ context.Context, job AstTimerJob, _ []byte) error {
			captured = job
			return nil
		}
		parsed := Parse("$(timer 5 $(ai hi))")
		if parsed.Error != "" {
			t.Fatalf("Parse error = %q", parsed.Error)
		}
		value, err := EvaluateNode(context.Background(), parsed.Ast, &Call{Context: ctx}, registry)
		if err != nil || jsStringNullish(value) != "" {
			t.Fatalf("value=%q err=%v", jsStringNullish(value), err)
		}
		if captured.Body == nil {
			t.Fatal("authored timer was not scheduled")
		}
		bodyValue, err := EvaluateNode(context.Background(), captured.Body, &Call{Context: ctx}, registry)
		if err != nil || jsStringNullish(bodyValue) != "ai-result" || providerCalls != 1 {
			t.Fatalf("body=%q providerCalls=%d err=%v", jsStringNullish(bodyValue), providerCalls, err)
		}
	})
}

func TestDeferredCommandRenderCarriesAIToolMarkerIntoTimeoutGuard(t *testing.T) {
	providerCalls := 0
	registry := guardTestRegistry(t, &providerCalls)
	accounts := fakeAccounts{accounts: map[string]*AccountInfo{"123": {ID: "123", Name: "Streamer", PlanTier: PlanPro}}}
	var scheduled []AstTimerJob
	engine, err := NewEngine(&platform.Env{}, Deps{
		Store:    newMemStore(),
		Registry: registry,
		Accounts: accounts,
		TimerScheduler: func(_ context.Context, job AstTimerJob, _ []byte) error {
			scheduled = append(scheduled, job)
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	command := &CommandDocument{
		ID: "cmd1", Cmd: "timer.cmd", Message: "$(timer 5 $(ai hi))",
		Enabled: true, Activation: "command", Count: 1,
	}
	request := CommandRef{
		ChannelID: "123", CommandName: "timer.cmd",
		Authorization: CommandExecutionAuthorization{Origin: "llm", Identity: CreateUserIdentity(1, nil, "", "")},
	}
	rendered, err := engine.RenderCommand(WithAIToolExecution(context.Background()), CommandRenderInput{
		ChannelID: "123", Command: command, Request: request, ExecutionName: "timer.cmd",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rendered.ParsedText, "timer: ai is not available from the AI tool") || len(scheduled) != 0 {
		t.Fatalf("rendered=%q scheduled=%d", rendered.ParsedText, len(scheduled))
	}

	rendered, err = engine.RenderCommand(context.Background(), CommandRenderInput{
		ChannelID: "123", Command: command, Request: request, ExecutionName: "timer.cmd",
	})
	if err != nil {
		t.Fatal(err)
	}
	if rendered.ParsedText != "" || len(scheduled) != 1 {
		t.Fatalf("authored render=%q scheduled=%d", rendered.ParsedText, len(scheduled))
	}
}
