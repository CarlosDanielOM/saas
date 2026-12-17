package widgets

import (
	"context"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/commands"
	"dimacron/internal/core"
	"dimacron/internal/twitch"
	"dimacron/internal/widgets"
)

func pollContext(channel, pack string) ast.SpecialContext {
	return ast.SpecialContext{
		ChannelID: channel, ScopeType: "widgets", ScopeName: pack, UserPlan: ast.PlanPro,
		UserLevel: ast.Level(10), LiteralArguments: true,
	}
}

func Run(ctx context.Context, env *core.Env) error {
	return core.Run(ctx, env, core.Spec{Name: "widgets", Prefix: "widgets", BatchMetric: "batch_channels", OnFailure: core.Exit,
		DryRun: "widgets: durable draws and Twitch poll AST; indexed deadlines",
		Setup: func(stop context.Context) (core.Runtime, error) {
			client, err := commands.New(env)
			if err != nil {
				return core.Runtime{}, err
			}
			tw := twitch.New(env)
			render := func(ctx context.Context, channel, pack, src string) (string, error) {
				result, err := client.RenderSpecial(ctx, src, pollContext(channel, pack))
				return result.ParsedText, err
			}
			return core.Runtime{
				Pass:  func(ctx context.Context) (core.Outcome, error) { return widgets.Pass(ctx, stop, env, tw, render) },
				Delay: func(*core.Outcome) time.Duration { return time.Second },
				Close: client.Close,
			}, nil
		}})
}
