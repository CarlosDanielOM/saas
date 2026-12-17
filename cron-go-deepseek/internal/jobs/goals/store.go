package goals

import (
	"context"
	"errors"

	"dimacron/internal/ast"
	"dimacron/internal/commands"
	"dimacron/internal/goals"
	"dimacron/internal/platform"
)

type actionEngine interface {
	Execute(ctx context.Context, req ast.Request) (ast.Result, error)
}

type actionRunner struct {
	engine actionEngine
}

func newActionRunner(engine actionEngine) *actionRunner {
	return &actionRunner{engine: engine}
}

// ExecuteMessageAction delivers a goal message literally: the source must not
// enter the AST parser.
func (r *actionRunner) ExecuteMessageAction(ctx context.Context, channelID, text string) error {
	if r == nil || r.engine == nil {
		return errors.New("goals: AST engine is not configured")
	}
	result, err := r.engine.Execute(ctx, ast.Request{
		Mode:    ast.ModeDeliverLiteral,
		Source:  text,
		Context: ast.ContextSpec{ChannelID: channelID},
		Delivery: ast.DeliveryOptions{
			ChatEnabled: true,
		},
	})
	if err != nil {
		return err
	}
	if result.Delivery.Error {
		return errors.New("Goal action delivery failed")
	}
	return nil
}

// ExecuteASTAction renders and delivers a goal AST action with the goal scope,
// the broadcaster's current plan, level 10 and literal arguments.
func (r *actionRunner) ExecuteASTAction(ctx context.Context, channelID, goalID, source string, plan goals.GoalPlan) error {
	if r == nil || r.engine == nil {
		return errors.New("goals: AST engine is not configured")
	}
	level := 10
	result, err := r.engine.Execute(ctx, ast.Request{
		Mode:   ast.ModeExecute,
		Source: source,
		Context: ast.ContextSpec{
			ChannelID: channelID,
			ScopeType: "goal",
			ScopeName: goalID,
			UserPlan:  ast.Plan(plan),
			UserLevel: &level,
		},
		LiteralArguments: true,
		Delivery: ast.DeliveryOptions{
			ChatEnabled: true,
		},
	})
	if err != nil {
		return err
	}
	if result.Delivery.Error {
		return errors.New("Goal action delivery failed")
	}
	return nil
}

func setupRuntime(ctx context.Context, env *platform.Env, cfg Config) (*platform.Runtime, error) {
	if env == nil {
		return nil, errors.New("goals: nil platform env")
	}
	if env.Mongo == nil {
		return nil, errors.New("goals: Mongo client is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if _, err := env.Mongo.Database(ctx, mongoCaller); err != nil {
		return nil, err
	}
	engine, err := commands.New(env)
	if err != nil {
		return nil, err
	}
	client := goals.New(env)
	client.SetActionExecutor(newActionRunner(engine))
	service := NewService(client, cfg)
	return &platform.Runtime{
		Pass:  service.Pass,
		Delay: service.Delay,
	}, nil
}
