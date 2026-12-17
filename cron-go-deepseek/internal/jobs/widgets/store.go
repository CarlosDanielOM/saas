package widgets

import (
	"context"
	"errors"

	"dimacron/internal/ast"
	"dimacron/internal/commands"
	"dimacron/internal/platform"
	feature "dimacron/internal/widgets"
)

// astExecutor is the narrow Engine boundary used by the special-command
// renderer adapter.
type astExecutor interface {
	Execute(ctx context.Context, req ast.Request) (ast.Result, error)
}

type astSpecialRenderer struct {
	executor astExecutor
}

func (r astSpecialRenderer) RenderSpecial(ctx context.Context, source string, spec feature.SpecialContext) (string, error) {
	if r.executor == nil {
		return "", errors.New("widgets: AST engine is not configured")
	}
	level := spec.UserLevel
	result, err := r.executor.Execute(ctx, ast.Request{
		Mode:   ast.ModeRender,
		Source: source,
		Context: ast.ContextSpec{
			Platform:  "twitch",
			ChannelID: spec.ChannelID,
			ScopeType: spec.ScopeType,
			ScopeName: spec.ScopeName,
			UserPlan:  ast.Plan(spec.UserPlan),
			UserLevel: &level,
		},
		LiteralArguments: spec.LiteralArguments,
	})
	if err != nil {
		return "", err
	}
	return result.ParsedText, nil
}

// openClient mirrors the worker bootstrap: establish the Mongo connection
// under the baseline completion caller and build the shared AST engine for
// poll launches.
func openClient(ctx context.Context, env *platform.Env) (*feature.Client, error) {
	if env == nil {
		return nil, errors.New("widgets: nil environment")
	}
	if env.Mongo == nil {
		return nil, errors.New("widgets: MongoDB client is not configured")
	}
	if _, err := env.Mongo.Database(ctx, mongoCaller); err != nil {
		return nil, err
	}
	engine, err := commands.New(env)
	if err != nil {
		return nil, err
	}
	return feature.NewWithRenderer(env, astSpecialRenderer{executor: engine}), nil
}
