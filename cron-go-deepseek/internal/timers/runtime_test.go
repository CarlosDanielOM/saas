package timers

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"dimacron/internal/ast"
)

type recordingExecutor struct {
	requests []ast.Request
	result   ast.Result
	err      error
}

func (e *recordingExecutor) Execute(_ context.Context, req ast.Request) (ast.Result, error) {
	e.requests = append(e.requests, req)
	if e.err != nil {
		return ast.Result{}, e.err
	}
	return e.result, nil
}

func TestBuildTimerRequestMirrorsBaselineContextAndDelivery(t *testing.T) {
	options := TimerMessageOptions{
		ChannelID:    "canal-ñ😀",
		StreamerName: "Ñandú😀Streamer",
		TimerName:    "Hidratación😀",
		Message:      "Hola $(user) ñ😀 #(other)",
		PlanTier:     ast.PlanPro,
	}
	request := BuildTimerRequest(options)
	if request.Mode != ast.ModeExecute {
		t.Fatalf("mode = %v, want ModeExecute", request.Mode)
	}
	if request.Source != options.Message {
		t.Fatalf("source = %q, want %q", request.Source, options.Message)
	}
	if request.LiteralArguments {
		t.Fatal("timer requests must not force literal arguments")
	}
	context := request.Context
	if context.Platform != "twitch" || context.ChannelID != options.ChannelID {
		t.Fatalf("platform/channel = %q/%q", context.Platform, context.ChannelID)
	}
	if context.ScopeType != "timer" || context.ScopeName != options.TimerName {
		t.Fatalf("scope = %q/%q", context.ScopeType, context.ScopeName)
	}
	if context.Argument != "" {
		t.Fatalf("argument = %q, want empty", context.Argument)
	}
	if context.UserPlan != ast.PlanPro {
		t.Fatalf("plan = %q, want pro", context.UserPlan)
	}
	if context.UserLevel == nil || *context.UserLevel != 10 {
		t.Fatalf("user level = %v, want 10", context.UserLevel)
	}
	if context.EffectContext != nil {
		t.Fatal("timer request must not carry effect authority")
	}
	login := strings.ToLower(options.StreamerName)
	expectedEventData := map[string]any{
		"chatter_user_id":        options.ChannelID,
		"chatter_user_login":     login,
		"chatter_user_name":      options.StreamerName,
		"broadcaster_user_id":    options.ChannelID,
		"broadcaster_user_login": login,
		"broadcaster_user_name":  options.StreamerName,
		"badges":                 []any{},
	}
	if !reflect.DeepEqual(context.EventData, expectedEventData) {
		t.Fatalf("eventData = %#v, want %#v", context.EventData, expectedEventData)
	}
	if !strings.Contains(context.EventData["chatter_user_login"].(string), "ñandú😀") {
		t.Fatalf("multibyte login lost: %q", context.EventData["chatter_user_login"])
	}
	if request.Delivery.ChatEnabled != true || request.Delivery.Origin != "timer" {
		t.Fatalf("delivery options = %+v", request.Delivery)
	}
	if request.Delivery.ReferencePath != "" || request.Delivery.Actor != (ast.Actor{}) {
		t.Fatalf("delivery extras = %+v", request.Delivery)
	}
}

func TestRenderTimerMessageExecutesAndTrimsParsedText(t *testing.T) {
	executor := &recordingExecutor{result: ast.Result{
		ParsedText: "\uFEFF  Hola ñ😀 \u00A0",
		Delivery:   ast.DeliveryResult{Attempted: true, Message: "AST message delivered", Status: 200, Sent: 1},
	}}
	options := TimerMessageOptions{
		ChannelID:    "chan",
		StreamerName: "streamer",
		TimerName:    "socials",
		Message:      "Hello $(user), #(discord)",
		PlanTier:     ast.PlanFree,
	}
	result, err := RenderTimerMessage(context.Background(), executor, options)
	if err != nil {
		t.Fatalf("RenderTimerMessage error = %v", err)
	}
	if result.ParsedText != "Hola ñ😀" {
		t.Fatalf("parsed text = %q", result.ParsedText)
	}
	if result.Delivery.Sent != 1 || result.Delivery.Error {
		t.Fatalf("delivery = %+v", result.Delivery)
	}
	if len(executor.requests) != 1 {
		t.Fatalf("execute calls = %d", len(executor.requests))
	}
	if executor.requests[0].Source != options.Message {
		t.Fatalf("source = %q, want original template", executor.requests[0].Source)
	}
	if executor.requests[0].Context.ScopeName != "socials" {
		t.Fatalf("scope name = %q", executor.requests[0].Context.ScopeName)
	}
}

func TestRenderTimerMessagePropagatesExecutorErrorsAndRejectsNil(t *testing.T) {
	providerErr := errors.New("proveedor falló ñ😀")
	executor := &recordingExecutor{err: providerErr}
	if _, err := RenderTimerMessage(context.Background(), executor, TimerMessageOptions{ChannelID: "chan"}); !errors.Is(err, providerErr) {
		t.Fatalf("error = %v, want %v", err, providerErr)
	}
	if _, err := RenderTimerMessage(context.Background(), nil, TimerMessageOptions{}); err == nil {
		t.Fatal("nil executor did not error")
	}
}
