package rouletteactions

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/commands"
	"dimacron/internal/core"
	"dimacron/internal/roulette"
)

var errWinnerActionFailed = errors.New("roulette winner action failed")

func winnerContext(id string, job roulette.WinnerAction, owner *ast.Streamer) ast.SpecialContext {
	plan, name := ast.PlanFree, ""
	if owner != nil {
		plan, name = owner.Plan, owner.Name
	}
	actor := job.Actor
	if actor == nil || actor.UserID == "" {
		actor = &roulette.Actor{UserID: id, UserLogin: name, UserDisplayName: name}
	}
	return ast.SpecialContext{ChannelID: id, ScopeType: "roulette", ScopeName: job.RouletteID,
		UserPlan: plan, UserLevel: ast.Level(10), LiteralArguments: true, Argument: actor.ArgumentText(),
		EventData: map[string]any{"chatter_user_id": actor.UserID, "chatter_user_login": actor.UserLogin, "chatter_user_name": actor.UserDisplayName},
		Variables: map[string]string{"roulette_id": job.RouletteID, "roulette_draw_id": job.DrawID, "roulette_item_id": job.ItemID, "roulette_item": job.Label}}
}

func executor(client *commands.Client) roulette.ExecuteWinner {
	return func(ctx context.Context, id string, job roulette.WinnerAction) error {
		deps, err := client.SpecialDeps(ctx, id, "")
		if err != nil {
			return err
		}
		return deliverWinner(ctx, id, job, deps, client.Engine, client.Delivery)
	}
}

func deliverWinner(ctx context.Context, id string, job roulette.WinnerAction, deps ast.SpecialDeps, engine *ast.Engine, delivery *ast.Delivery) error {
	rendered, err := engine.RenderSpecial(ctx, job.Source, winnerContext(id, job, deps.Streamer), deps)
	if err != nil {
		return err
	}
	sent, err := delivery.Deliver(ctx, id, &ast.DeliveryMessage{ParsedText: rendered.ParsedText, References: rendered.References}, true)
	if err != nil {
		return err
	}
	if sent.Error {
		return errors.New("winner action delivery failed")
	}
	return nil
}

func Run(ctx context.Context, env *core.Env) (err error) {
	if env.HasArg("--dry-run") {
		_, err = fmt.Fprintln(env.Stdout, "roulette-actions: durable, single-claim winner AST execution")
		return err
	}
	db, err := env.Mongo.Database(ctx, "roulette-actions")
	if err != nil {
		return err
	}
	service := roulette.New(db, env)
	client, err := commands.New(env)
	if err != nil {
		return err
	}
	pass := context.WithoutCancel(ctx)
	defer func() {
		closeCtx, cancel := context.WithTimeout(pass, core.CloseTimeout)
		defer cancel()
		err = errors.Join(err, client.Close(closeCtx))
	}()
	execute := executor(client)
	for ctx.Err() == nil {
		endPass := core.BeginWorkerPass(env)
		var items, failed atomic.Int64
		err := service.RunDueActions(pass, ctx, func(execCtx context.Context, id string, job roulette.WinnerAction) error {
			items.Add(1)
			var due time.Time
			if job.DueAt > 0 {
				due = time.UnixMilli(int64(job.DueAt)).UTC()
			}
			endItem := core.BeginWorkerItem(env, due)
			execErr := execute(execCtx, id, job)
			if execErr != nil {
				failed.Add(1)
			}
			endItem(execErr)
			return execErr
		})
		if err != nil {
			endPass(0, err)
			return err
		}
		if failed.Load() > 0 {
			endPass(0, errWinnerActionFailed)
		} else {
			endPass(int(items.Load()), nil)
		}
		if env.HasArg("--once") {
			break
		}
		if err := env.Clock.Sleep(ctx, time.Second); err != nil && ctx.Err() == nil {
			return err
		}
	}
	return nil
}
