package goals

import (
	"context"
	"errors"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/commands"
	"dimacron/internal/core"
	"dimacron/internal/goals"
)

func Run(ctx context.Context, env *core.Env) error {
	return core.Run(ctx, env, core.Spec{Name: "goals", Prefix: "goals", BatchMetric: "batch", OnFailure: core.Exit,
		DryRun: "goals: completion, fixed deadlines and rolling failures",
		Setup: func(stop context.Context) (core.Runtime, error) {
			client, err := commands.New(env)
			if err != nil {
				return core.Runtime{}, err
			}
			pass, err := goals.New(stop, env, delivery(client.RenderSpecial, client.Delivery))
			if err != nil {
				_ = client.Close(stop)
				return core.Runtime{}, err
			}
			var hints *waker
			if !env.HasArg("--once") {
				hints = listen(stop, env, pass.Watches)
			}
			return core.Runtime{Pass: func(ctx context.Context) (core.Outcome, error) {
				return pass.Refresh(ctx, hints.begin(env.Clock))
			}, Delay: func(o *core.Outcome) time.Duration {
				switch {
				case o == nil:
					return goals.Poll // a failed pass backs off whatever the hints say
				case o.Ready:
					return 0
				}
				return hints.wait(stop, env.Clock, pass.Next())
			}, Close: func(ctx context.Context) error {
				return errors.Join(hints.close(ctx), client.Close(ctx))
			}}, nil
		}})
}

func delivery(render func(context.Context, string, ast.SpecialContext) (ast.SpecialResult, error), sender *ast.Delivery) goals.Deliver {
	return func(ctx context.Context, channel, scope, plan string, action goals.Action) error {
		message := ast.DeliveryMessage{ParsedText: action.Text}
		if action.Type != "message" {
			result, err := render(ctx, action.Text, ast.SpecialContext{ChannelID: channel, ScopeType: "goal", ScopeName: scope, UserPlan: ast.ParsePlan(plan), UserLevel: ast.Level(10), LiteralArguments: true})
			if err != nil {
				return err
			}
			message.ParsedText, message.References = result.ParsedText, result.References
		}
		sent, err := sender.Deliver(ctx, channel, &message, true)
		if err != nil {
			return err
		}
		if sent.Error {
			return errors.New("goal action delivery failed")
		}
		return nil
	}
}
