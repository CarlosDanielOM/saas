package aiusagereceipts

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"dimacron/internal/platform"
)

// Run is the ai-usage-receipts worker entry point.
func Run(ctx context.Context, env *platform.Env) error {
	var vars platform.Vars
	if env != nil {
		vars = env.Vars
	}
	cfg := LoadConfig(vars)
	if vars != nil && vars.Get("AI_USAGE_RECEIPTS_ENABLED") == "false" {
		_, _ = fmt.Fprintln(os.Stdout, disabledMessage)
		return nil
	}
	return platform.Run(ctx, env, platform.Spec{
		Name:        workerName,
		Prefix:      prefix,
		BatchMetric: batchMetric,
		DryRun:      cfg.DryRunJSON(),
		OnFailure:   platform.Exit,
		Setup: func(setupCtx context.Context, setupEnv *platform.Env) (*platform.Runtime, error) {
			initCtx, cancel := context.WithTimeout(setupCtx, cfg.UnitLimit)
			defer cancel()
			st, err := newStore(initCtx, setupEnv, cfg)
			if err != nil {
				if errors.Is(err, context.DeadlineExceeded) {
					return nil, &UnitTimeoutError{}
				}
				return nil, err
			}
			svc := NewService(st, st, st, cfg, st.now)
			once := setupEnv != nil && platform.HasArg(setupEnv.Args, "--once")
			return &platform.Runtime{
				Pass: func(passCtx context.Context) (platform.Outcome, error) {
					result, err := svc.Pass(passCtx, once)
					if err != nil {
						return platform.Outcome{}, err
					}
					return platform.Outcome{
						Events: result.Events, Failed: result.Failed, Ready: result.Ready,
					}, nil
				},
				Delay: func(outcome platform.Outcome, passErr error) time.Duration {
					if passErr == nil && outcome.Ready {
						return 0
					}
					return cfg.Interval
				},
			}, nil
		},
	})
}
