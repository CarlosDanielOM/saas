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
			pass, err := goals.NewPass(stop, env, delivery(client.RenderSpecial, client.Delivery))
			if err != nil {
				_ = client.Close(stop)
				return core.Runtime{}, err
			}
			return core.Runtime{Pass: pass, Delay: func(*core.Outcome) time.Duration { return 5 * time.Second }, Close: client.Close}, nil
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
