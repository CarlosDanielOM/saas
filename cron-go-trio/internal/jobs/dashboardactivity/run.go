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

// Spec builds the worker definition with an injected emote catalog source.
func Spec(env *core.Env, catalogs activity.CatalogFunc) core.Spec {
	return spec(env, catalogs, false)
}

func spec(env *core.Env, catalogs activity.CatalogFunc, batchCatalogs bool) core.Spec {
	return core.Spec{
		Name: "dashboard-activity", Prefix: "dashboard_activity", BatchMetric: "batch_events",
		DryRun:    "Dashboard activity: bounded metadata batches and cached 7/30-day ranks",
		OnFailure: core.Retry,
		// A stalled operation cannot keep running beyond a 60-second projection lease.
		Watchdog: 40 * time.Second,
		Setup: func(stopping context.Context) (core.Runtime, error) {
			dashboard, err := activity.NewDashboard(stopping, env, catalogs, batchCatalogs)
			if err != nil {
				return core.Runtime{}, err
			}

			return core.Runtime{
				Pass: dashboard.Pass,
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

// Run is the dashboard-activity worker entry point.
func Run(ctx context.Context, env *core.Env) error {
	return core.Run(ctx, env, spec(env, activity.EmoteCatalogs(env, activity.AppHelix(twitch.New(env).WithCaller("dashboard-activity"))), true))
}
