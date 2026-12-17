package timer

import (
	"context"
	"fmt"
	"os"
	"time"

	"dimacron/internal/platform"
)

// Run is the timer worker entry point. Availability recovery runs once during
// startup and every two seconds in scheduler mode; the minute-scale worker
// lock protects the recurring chat timer tick.
func Run(ctx context.Context, env *platform.Env) error {
	cfg := loadConfig(env)
	var cleanup func()
	defer func() {
		if cleanup != nil {
			cleanup()
		}
	}()
	return platform.Run(ctx, env, platform.Spec{
		Name:        workerName,
		Prefix:      prefix,
		BatchMetric: batchMetric,
		DryRun:      dryRunText(env, cfg),
		OnFailure:   platform.Exit,
		Setup: func(setupCtx context.Context, env *platform.Env) (*platform.Runtime, error) {
			st, err := openStore(setupCtx, env, cfg)
			if err != nil {
				return nil, err
			}
			if err := st.RecoverAvailability(setupCtx); err != nil {
				st.Log(setupCtx, platform.LogLevelError, "Availability recovery will retry", map[string]any{
					"error": err.Error(),
				}, platform.LogOptions{Destination: platform.LogDestinationConsole})
			}
			stopRecovery := func() {}
			if !cfg.RunOnce {
				stopRecovery = st.StartAvailabilityRecovery(availabilityRetryPeriod)
			}
			cleanup = func() { stopRecovery() }

			if err := st.RefreshAccounts(setupCtx); err != nil {
				if setupCtx.Err() != nil {
					return nil, setupCtx.Err()
				}
			}
			token := fmt.Sprintf("%d-%d", os.Getpid(), st.Now().UnixMilli())
			acquired, err := st.AcquireLock(setupCtx, token, cfg.LockTTL)
			if err != nil {
				return nil, err
			}
			contentionLogged := false
			for !acquired {
				if !contentionLogged {
					contentionLogged = true
					st.Log(setupCtx, platform.LogLevelWarn, "Another timer worker is active. Waiting for lock.", map[string]any{
						"lockKey":   cfg.LockKey,
						"retryInMs": cfg.LockRetryMS,
					}, platform.LogOptions{Destination: platform.LogDestinationConsole})
				}
				clock := platform.Clock(platform.RealClock{})
				if env != nil && env.Clock != nil {
					clock = env.Clock
				}
				if err := clock.Sleep(setupCtx, cfg.LockRetry); err != nil {
					return nil, err
				}
				if setupCtx.Err() != nil {
					return nil, setupCtx.Err()
				}
				acquired, err = st.AcquireLock(setupCtx, token, cfg.LockTTL)
				if err != nil {
					return nil, err
				}
			}
			previousCleanup := cleanup
			cleanup = func() {
				if previousCleanup != nil {
					previousCleanup()
				}
				releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(setupCtx), 5*time.Second)
				defer cancel()
				_ = st.ReleaseLock(releaseCtx, token)
			}
			svc := NewService(st, cfg, token)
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
}
