package streamanalytics

import (
	"context"
	"time"

	"dimacron/internal/platform"
)

// Run is the stream-analytics worker entry point. It holds the distributed
// worker lock while reconciling Twitch sessions, recovering authorization
// reconciliations and sampling live viewer snapshots.
func Run(ctx context.Context, env *platform.Env) error {
	cfg := loadConfig(env)
	var svc *Service
	runErr := platform.Run(ctx, env, platform.Spec{
		Name:        workerName,
		Prefix:      prefix,
		BatchMetric: batchMetric,
		DryRun:      dryRunText(cfg),
		OnFailure:   platform.Exit,
		Watchdog:    0,
		Setup: func(ctx context.Context, env *platform.Env) (*platform.Runtime, error) {
			st, err := openStore(ctx, env, cfg)
			if err != nil {
				return nil, err
			}
			svc = NewService(st, cfg)
			if err := st.LoadTwitchAccounts(ctx); err != nil {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				// TwitchStreamers.getTwitchAccountsFromDB logs and returns null.
				st.Log(ctx, platform.LogLevelError, "Failed loading Twitch accounts into cache", map[string]any{
					"error": err.Error(),
				}, platform.LogOptions{Destination: platform.LogDestinationConsole})
			}
			if err := svc.Initialize(ctx); err != nil {
				return nil, err
			}
			svc.LogInitialized(ctx)
			st.ReconcileStartup(ctx)
			return &platform.Runtime{
				Pass: func(ctx context.Context) (platform.Outcome, error) {
					return svc.Pass(ctx)
				},
				Delay: func(outcome platform.Outcome, err error) time.Duration {
					return svc.Delay(outcome, err)
				},
			}, nil
		},
	})
	if svc != nil {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), releaseLockTimeout)
		closeErr := svc.CloseGrowth(cleanupCtx)
		releaseErr := svc.Release(cleanupCtx)
		cancel()
		if closeErr != nil && runErr == nil {
			runErr = closeErr
		}
		if releaseErr != nil && runErr == nil {
			runErr = releaseErr
		}
	}
	return runErr
}
