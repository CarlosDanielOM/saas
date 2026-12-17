// Package semanticmoderation runs four independent review slots alongside
// a single slower spelling-generation task and a maintenance sweep.
package semanticmoderation

import (
	"context"
	"fmt"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/moderation"
)

type tasks interface {
	Maintain(context.Context) error
	NextDecision(context.Context) error
	NextVariation(context.Context) error
}

func Run(ctx context.Context, env *core.Env) error {
	if env.HasArg("--dry-run") {
		_, err := fmt.Fprintln(env.Stdout, "semantic-moderation: dry run")
		return err
	}
	db, err := env.Mongo.Database(ctx, "SemanticModerationWorker")
	if err != nil {
		return err
	}
	env.Log.Info("semantic-moderation: ready", nil)
	return loop(ctx, env, moderation.New(env, db))
}

const reviewSlots = 4

func loop(stop context.Context, env *core.Env, work tasks) error {
	// Distinct from runWorker: the 250 ms poll refills individual slots
	// without waiting for the slowest claim, or for variation generation.
	ctx, cancel := context.WithCancel(context.WithoutCancel(stop))
	defer cancel()
	// Start the shutdown bound even when a maintenance call is still blocked.
	unwatch := context.AfterFunc(stop, func() {
		select {
		case <-ctx.Done():
		case <-env.Clock.After(20 * time.Second):
			cancel()
		}
	})
	defer unwatch()
	var maintenanceAt, variationAt time.Time
	var active int
	var generating bool
	reviews := make(chan struct{}, reviewSlots)
	variations := make(chan time.Time, 1)
	report := func(message string, err error) {
		if err != nil {
			env.Log.Error(message, nil)
		}
	}
	for stop.Err() == nil {
		if !env.Clock.Now().Before(maintenanceAt) {
			report("semantic-moderation maintenance failed", work.Maintain(ctx))
			maintenanceAt = env.Clock.Now().Add(time.Second)
		}
		if stop.Err() != nil {
			break
		}
		select {
		case variationAt = <-variations:
			generating = false
		default:
		}
		if !generating && !env.Clock.Now().Before(variationAt) {
			generating = true
			go func() {
				report("variation-generation failed", work.NextVariation(ctx))
				variations <- env.Clock.Now().Add(time.Second)
			}()
		}
		// Snapshot completions once per poll. Even an immediately empty queue
		// must not cause another group of claims in this tick.
		for range len(reviews) {
			<-reviews
			active--
		}
		for active < reviewSlots && stop.Err() == nil {
			active++
			go func() {
				report("semantic-moderation review failed", work.NextDecision(ctx))
				reviews <- struct{}{}
			}()
		}
		if env.HasArg("--once") || env.Clock.Sleep(stop, 250*time.Millisecond) != nil {
			break
		}
	}
	// Preserve in-flight requests on stop, with time left for process cleanup.
	for active > 0 || generating {
		select {
		case <-reviews:
			active--
		case <-variations:
			generating = false
		}
	}
	return nil
}
