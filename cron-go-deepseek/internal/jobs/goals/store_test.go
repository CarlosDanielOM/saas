package goals

import (
	"context"
	"errors"
	"testing"

	"go.mongodb.org/mongo-driver/v2/mongo"

	"dimacron/internal/ast"
	"dimacron/internal/goals"
	"dimacron/internal/platform"
)

type fakeActionEngine struct {
	calls  int
	req    ast.Request
	result ast.Result
	err    error
}

func (f *fakeActionEngine) Execute(_ context.Context, req ast.Request) (ast.Result, error) {
	f.calls++
	f.req = req
	return f.result, f.err
}

func TestActionRunnerMessageUsesLiteralDelivery(t *testing.T) {
	engine := &fakeActionEngine{}
	runner := newActionRunner(engine)
	ctx := context.Background()
	if err := runner.ExecuteMessageAction(ctx, "channel-ñ", "$(upper literal)"); err != nil {
		t.Fatal(err)
	}
	if engine.calls != 1 {
		t.Fatalf("engine calls = %d", engine.calls)
	}
	if engine.req.Mode != ast.ModeDeliverLiteral || engine.req.Source != "$(upper literal)" ||
		engine.req.Context.ChannelID != "channel-ñ" || !engine.req.Delivery.ChatEnabled ||
		engine.req.LiteralArguments {
		t.Fatalf("message request = %#v", engine.req)
	}
	engine.result = ast.Result{Delivery: ast.DeliveryResult{Error: true, Message: "send failed"}}
	if err := runner.ExecuteMessageAction(ctx, "channel", "text"); err == nil || err.Error() != "Goal action delivery failed" {
		t.Fatalf("delivery error = %v", err)
	}
	want := errors.New("engine failure")
	engine.result = ast.Result{}
	engine.err = want
	if err := runner.ExecuteMessageAction(ctx, "channel", "text"); !errors.Is(err, want) {
		t.Fatalf("engine error = %v", err)
	}
	if err := newActionRunner(nil).ExecuteMessageAction(ctx, "channel", "text"); err == nil {
		t.Fatal("nil engine must fail")
	}
}

func TestActionRunnerASTContextAndDelivery(t *testing.T) {
	engine := &fakeActionEngine{}
	runner := newActionRunner(engine)
	ctx := context.Background()
	if err := runner.ExecuteASTAction(ctx, "channel-ñ", "goal-1", "$(upper ok)", goals.GoalPlanPremium); err != nil {
		t.Fatal(err)
	}
	if engine.calls != 1 {
		t.Fatalf("engine calls = %d", engine.calls)
	}
	request := engine.req
	if request.Mode != ast.ModeExecute || request.Source != "$(upper ok)" ||
		request.Context.ChannelID != "channel-ñ" || request.Context.ScopeType != "goal" ||
		request.Context.ScopeName != "goal-1" || request.Context.UserPlan != ast.Plan("premium") ||
		request.Context.UserLevel == nil || *request.Context.UserLevel != 10 ||
		!request.LiteralArguments || !request.Delivery.ChatEnabled || request.Delivery.Origin != "" {
		t.Fatalf("AST request = %#v", request)
	}
	engine.result = ast.Result{Delivery: ast.DeliveryResult{Error: true}}
	if err := runner.ExecuteASTAction(ctx, "channel", "goal", "$(upper ok)", goals.GoalPlanFree); err == nil || err.Error() != "Goal action delivery failed" {
		t.Fatalf("AST delivery error = %v", err)
	}
	want := errors.New("parse failed")
	engine.result = ast.Result{}
	engine.err = want
	if err := runner.ExecuteASTAction(ctx, "channel", "goal", "$(upper ok)", goals.GoalPlanFree); !errors.Is(err, want) {
		t.Fatalf("AST engine error = %v", err)
	}
	if err := newActionRunner(nil).ExecuteASTAction(ctx, "channel", "goal", "x", goals.GoalPlanFree); err == nil {
		t.Fatal("nil engine must fail")
	}
}

type failingMongo struct{ err error }

func (f failingMongo) Database(context.Context, string) (*mongo.Database, error) {
	return nil, f.err
}

func TestSetupRuntimeFailurePathsAndOnce(t *testing.T) {
	ctx := context.Background()
	if _, err := setupRuntime(ctx, nil, loadConfig()); err == nil {
		t.Fatal("nil env must fail")
	}
	if _, err := setupRuntime(ctx, &platform.Env{}, loadConfig()); err == nil {
		t.Fatal("missing Mongo must fail")
	}
	want := errors.New("mongo unavailable")
	if _, err := setupRuntime(ctx, &platform.Env{Mongo: failingMongo{err: want}}, loadConfig()); !errors.Is(err, want) {
		t.Fatalf("mongo error = %v", err)
	}
	err := Run(ctx, &platform.Env{Args: []string{"--once"}})
	if err == nil || !errors.Is(err, platform.ErrStartupFailed) {
		t.Fatalf("Run startup error = %v", err)
	}
}
