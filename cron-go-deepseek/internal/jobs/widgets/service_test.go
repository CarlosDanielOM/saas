package widgets

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/platform"
	feature "dimacron/internal/widgets"
)

type fakeJobClient struct {
	result feature.SettleResult
	err    error
	calls  int
}

func (f *fakeJobClient) SettleDue(ctx context.Context) (feature.SettleResult, error) {
	if ctx != nil && ctx.Err() != nil {
		return feature.SettleResult{}, ctx.Err()
	}
	f.calls++
	if f.err != nil {
		return feature.SettleResult{}, f.err
	}
	return f.result, nil
}

func TestJobServicePassAndDelay(t *testing.T) {
	if loadConfig().Interval != time.Second {
		t.Fatalf("interval = %v", loadConfig().Interval)
	}
	if dryRunText != "widgets: durable draws and Twitch poll AST; indexed deadlines" {
		t.Fatalf("dryRunText = %q", dryRunText)
	}
	client := &fakeJobClient{result: feature.SettleResult{Events: 3, More: true}}
	svc := NewService(client, loadConfig())
	outcome, err := svc.Pass(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Events != 3 || !outcome.Ready || client.calls != 1 {
		t.Fatalf("outcome = %+v calls = %d", outcome, client.calls)
	}
	if delay := svc.Delay(outcome, nil); delay != 0 {
		t.Fatalf("ready delay = %v", delay)
	}
	idle, err := NewService(&fakeJobClient{result: feature.SettleResult{Events: 1, More: false}}, loadConfig()).Pass(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if delay := svc.Delay(idle, nil); delay != time.Second {
		t.Fatalf("idle delay = %v", delay)
	}
	failure := errors.New("provider ñ😀")
	if _, err := NewService(&fakeJobClient{err: failure}, loadConfig()).Pass(context.Background()); !errors.Is(err, failure) {
		t.Fatalf("client error = %v", err)
	}
	if delay := svc.Delay(platform.Outcome{}, failure); delay != time.Second {
		t.Fatalf("error delay = %v", delay)
	}
	if _, err := NewService(nil, loadConfig()).Pass(context.Background()); err == nil {
		t.Fatal("nil client did not fail")
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := svc.Pass(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled pass error = %v", err)
	}
	if _, err := NewService(client, Config{}).Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
}

type fakeASTExecutor struct {
	requests []ast.Request
	result   ast.Result
	err      error
}

func (f *fakeASTExecutor) Execute(ctx context.Context, req ast.Request) (ast.Result, error) {
	if ctx != nil && ctx.Err() != nil {
		return ast.Result{}, ctx.Err()
	}
	f.requests = append(f.requests, req)
	if f.err != nil {
		return ast.Result{}, f.err
	}
	return f.result, nil
}

func TestASTSpecialRendererRequestShapeAndErrors(t *testing.T) {
	executor := &fakeASTExecutor{result: ast.Result{ParsedText: "Você ñ😀"}}
	renderer := astSpecialRenderer{executor: executor}
	text, err := renderer.RenderSpecial(context.Background(), `$(start.poll "Carta ñ😀;Card 1/Card 2;15;40")`, feature.SpecialContext{
		ChannelID:        "123",
		ScopeType:        "widgets",
		ScopeName:        "dbd-killer-challenge",
		UserPlan:         "pro",
		UserLevel:        10,
		LiteralArguments: true,
	})
	if err != nil || text != "Você ñ😀" {
		t.Fatalf("render = %q err=%v", text, err)
	}
	if len(executor.requests) != 1 {
		t.Fatalf("requests = %d", len(executor.requests))
	}
	request := executor.requests[0]
	if request.Mode != ast.ModeRender || request.Source != `$(start.poll "Carta ñ😀;Card 1/Card 2;15;40")` || !request.LiteralArguments {
		t.Fatalf("request = %+v", request)
	}
	if request.Context.Platform != "twitch" || request.Context.ChannelID != "123" || request.Context.ScopeType != "widgets" ||
		request.Context.ScopeName != "dbd-killer-challenge" || request.Context.UserPlan != ast.PlanPro ||
		request.Context.UserLevel == nil || *request.Context.UserLevel != 10 {
		t.Fatalf("request context = %+v", request.Context)
	}
	providerErr := errors.New("provider ñ😀")
	text, err = (astSpecialRenderer{executor: &fakeASTExecutor{err: providerErr}}).RenderSpecial(context.Background(), "x", feature.SpecialContext{})
	if !errors.Is(err, providerErr) || text != "" {
		t.Fatalf("provider error = %q %v", text, err)
	}
	if _, err := (astSpecialRenderer{}).RenderSpecial(context.Background(), "x", feature.SpecialContext{}); err == nil || !strings.Contains(err.Error(), "AST engine is not configured") {
		t.Fatalf("nil executor error = %v", err)
	}
}

func TestOpenClientValidation(t *testing.T) {
	if _, err := openClient(context.Background(), nil); err == nil {
		t.Fatal("nil env accepted")
	}
	if _, err := openClient(context.Background(), &platform.Env{}); err == nil {
		t.Fatal("nil mongo accepted")
	}
}
