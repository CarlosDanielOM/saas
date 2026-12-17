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
			return core.Runtime{
				Pass: func(ctx context.Context) (core.Outcome, error) {
					events, err := activity.ProjectStreamActivityBatch(ctx, env, batchLimit)
					if err != nil {
						return core.Outcome{}, err
					}
					return core.Outcome{Events: events}, nil
				},
				Delay: func(outcome *core.Outcome) time.Duration { return idle(outcome != nil && outcome.Events > 0) },
				Health: func(ctx context.Context) (core.Health, error) {
					return activity.StreamActivityHealth(ctx, env, env.Clock.Now())
				},
			}, nil
		},
	}
}

// Run is the stream-activity worker entry point.
func Run(ctx context.Context, env *core.Env) error { return core.Run(ctx, env, Spec(env)) }
