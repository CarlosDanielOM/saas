// Package streamactivity runs the stream-activity worker: bounded 500-event
// projections of the activity outbox into timeline aggregates.
package streamactivity

import (
	"context"
	"time"

	"dimacron/internal/activity"
	"dimacron/internal/core"
)

const batchLimit = 500

// Spec is the worker definition; exported for offline checks.
func Spec(env *core.Env) core.Spec {
	return core.Spec{
		Name: "stream-activity", Prefix: "stream_activity", BatchMetric: "batch_events",
		DryRun: "Stream activity: bounded 500-event batches",
		// A failed batch keeps its checkpoint; a fresh process replays it under the same sequence.
		OnFailure: core.Exit,
		Setup: func(stopping context.Context) (core.Runtime, error) {
			if _, err := env.Mongo.Database(stopping, "stream-activity"); err != nil {
				return core.Runtime{}, err
			}
			idle := core.IdleBackoff()
			projector := activity.NewStreamProjector(env, batchLimit)
			var hints *waker
			if !env.HasArg("--once") {
				hints = listen(stopping, env)
			}
			return core.Runtime{
				Pass: func(ctx context.Context) (core.Outcome, error) {
					hints.begin()
					return projector.Pass(ctx)
				},
				Delay: func(o *core.Outcome) time.Duration {
					switch {
					case o == nil:
						return idle(false)
					case o.Ready:
						return idle(true)
					case hints == nil:
						return idle(o.Events > 0)
					}
					if o.Events > 0 {
						idle(true)
					}
					// Idle polls back off as before; a capture hint ends the wait at once.
					return hints.wait(stopping, env.Clock, idle(false))
				},
				Health: func(ctx context.Context) (core.Health, error) {
					return activity.StreamActivityHealth(ctx, env, env.Clock.Now())
				},
				Close: hints.close,
			}, nil
		},
	}
}

// Run is the stream-activity worker entry point.
func Run(ctx context.Context, env *core.Env) error { return core.Run(ctx, env, Spec(env)) }
