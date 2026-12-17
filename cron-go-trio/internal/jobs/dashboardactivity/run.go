// Package dashboardactivity runs the dashboard-activity worker: bounded
// metadata batches plus cached 7/30-day ranks and insights.
package dashboardactivity

import (
	"context"
	"time"

	"dimacron/internal/activity"
	"dimacron/internal/core"
	"dimacron/internal/twitch"
)

const batchLimit = 500

// Spec builds the worker definition with an injected emote catalog source.
func Spec(env *core.Env, catalogs activity.CatalogFunc) core.Spec {
	return core.Spec{
		Name: "dashboard-activity", Prefix: "dashboard_activity", BatchMetric: "batch_events",
		DryRun:    "Dashboard activity: bounded metadata batches and cached 7/30-day ranks",
		OnFailure: core.Retry,
		// A stalled operation cannot keep running beyond a 60-second projection lease.
		Watchdog: 40 * time.Second,
		Setup: func(stopping context.Context) (core.Runtime, error) {
			if _, err := env.Mongo.Database(stopping, "dashboard-activity"); err != nil {
				return core.Runtime{}, err
			}
			once := env.HasArg("--once")
			return core.Runtime{
				Pass: func(ctx context.Context) (core.Outcome, error) { return pass(ctx, env, catalogs, once) },
				// Either queue can be ready without any projected event, so the count never decides the wait.
				Delay: func(outcome *core.Outcome) time.Duration {
					if outcome != nil && outcome.Ready {
						return 0
					}
					return time.Second
				},
			}, nil
		},
	}
}

func pass(ctx context.Context, env *core.Env, catalogs activity.CatalogFunc, once bool) (core.Outcome, error) {
	events, err := activity.ProjectDashboardActivityBatch(ctx, env, batchLimit)
	if err != nil {
		return core.Outcome{}, err
	}
	refreshed, err := activity.RefreshDashboardActivityOnce(ctx, env, catalogs)
	if err != nil {
		return core.Outcome{}, err
	}
	if refreshed {
		events++
	}
	insights, err := activity.RefreshDashboardInsightsOnce(ctx, env)
	if err != nil {
		return core.Outcome{}, err
	}
	if insights {
		events++
	}
	ready := false
	if !once {
		now := env.Clock.Now()
		if ready, err = activity.DashboardActivityReady(ctx, env, now); err != nil {
			return core.Outcome{}, err
		}
		if !ready {
			if ready, err = activity.DashboardInsightsReady(ctx, env, env.Clock.Now()); err != nil {
				return core.Outcome{}, err
			}
		}
	}
	return core.Outcome{Events: events, Ready: ready}, nil
}

// Run is the dashboard-activity worker entry point.
func Run(ctx context.Context, env *core.Env) error {
	return core.Run(ctx, env, Spec(env, activity.EmoteCatalogs(env, activity.AppHelix(twitch.New(env).WithCaller("dashboard-activity")))))
}
