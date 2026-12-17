package followdefenseactions

import (
	"context"
	"fmt"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/defense"
	"dimacron/internal/defense/delivery"
	"dimacron/internal/growth"
)

func Run(ctx context.Context, env *core.Env) error {
	if env.HasArg("--dry-run") {
		_, err := fmt.Fprintln(env.Stdout, `{"worker":"follow-defense-actions","initialRequestsPerSecond":5,"maximumRequestsPerSecond":10,"adaptivePacing":true,"deadlineMinutes":60}`)
		return err
	}
	chat, err := delivery.New(env)
	if err != nil {
		return err
	}
	defer chat.Close(ctx)
	executor, err := defense.NewExecutor(ctx, env, chat.Send)
	if err != nil {
		return err
	}
	fmt.Fprintln(env.Stdout, "Follow defense action worker ready")
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 4*time.Second)
		defer cancel()
		growth.New(env).Close(closeCtx)
	}()
	for ctx.Err() == nil {
		// Return a fatal error before the 60 s lease expires even when the
		// transport ignores cancellation. The supervisor replaces this process.
		type result struct {
			delay time.Duration
			err   error
		}
		done := make(chan result, 1)
		pass, cancel := context.WithCancel(context.WithoutCancel(ctx))
		go func() {
			delay, err := executor.Tick(pass)
			done <- result{delay, err}
		}()
		select {
		case <-env.Clock.After(40 * time.Second):
			cancel()
			env.Log.Error("Follow defense action watchdog expired", nil)
			return core.ErrWatchdog
		case r := <-done:
			cancel()
			if r.err != nil {
				env.Log.Error("Follow defense action tick failed", core.Fields{"errorCode": fmt.Sprintf("%T", r.err)})
			}
			if env.HasArg("--once") {
				return nil
			}
			if err := env.Clock.Sleep(ctx, r.delay); err != nil && ctx.Err() == nil {
				return err
			}
		}
	}
	return nil
}
