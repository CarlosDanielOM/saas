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
			out   core.Outcome
			err   error
		}
		endPass := core.BeginWorkerPass(env)
		done := make(chan result, 1)
		pass, cancel := context.WithCancel(context.WithoutCancel(ctx))
		go func() {
			delay, out, err := executor.Tick(pass)
			done <- result{delay, out, err}
		}()
		select {
		case <-env.Clock.After(40 * time.Second):
			cancel()
			endPass(0, core.ErrWatchdog)
			core.WorkerWatchdog(env)
			env.Log.Error("Follow defense action watchdog expired", nil)
			return core.ErrWatchdog
		case r := <-done:
			cancel()
			if r.err != nil {
				endPass(0, r.err)
				env.Log.Error("Follow defense action tick failed", core.Fields{"errorCode": fmt.Sprintf("%T", r.err)})
			} else if r.out.Failed {
				endPass(0, core.ErrPassFailed)
			} else {
				endPass(r.out.Events, nil)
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
