package duel

import (
	"context"
	"errors"
	"fmt"
	"time"

	"dimacron/internal/commands"
	"dimacron/internal/core"
	"dimacron/internal/duels"
)

func Run(ctx context.Context, env *core.Env) (err error) {
	if env.HasArg("--dry-run") {
		_, err = fmt.Fprintln(env.Stdout, "duel: durable battle deadlines, winner announcements and moderator restoration")
		return err
	}
	db, err := env.Mongo.Database(ctx, "duel-completion")
	if err != nil {
		return err
	}
	client, err := commands.New(env)
	if err != nil {
		return err
	}
	service := duels.New(db, env, client)
	pass := context.WithoutCancel(ctx)
	defer func() {
		service.Flush()
		closeCtx, cancel := context.WithTimeout(pass, core.CloseTimeout)
		defer cancel()
		err = errors.Join(err, client.Close(closeCtx))
	}()
	for ctx.Err() == nil {
		if err := service.Pass(pass, ctx); err != nil {
			return err
		}
		if env.HasArg("--once") {
			break
		}
		if err := env.Clock.Sleep(ctx, 500*time.Millisecond); err != nil && ctx.Err() == nil {
			return err
		}
	}
	return nil
}
