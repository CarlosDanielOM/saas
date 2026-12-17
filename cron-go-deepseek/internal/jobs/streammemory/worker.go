package streammemory

import (
	"context"
	"time"

	"dimacron/internal/memory"
	"dimacron/internal/platform"
)

func clockFor(env *platform.Env) platform.Clock {
	if env != nil && env.Clock != nil {
		return env.Clock
	}
	return platform.RealClock{}
}

func logWorker(ctx context.Context, env *platform.Env, level, message string, fields map[string]any, destination string) {
	if env == nil || env.Log == nil {
		return
	}
	if destination == "" {
		destination = platform.LogDestinationConsole
	}
	_ = env.Log.Log(ctx, level, "stream_memory", message, fields, platform.LogOptions{
		Destination: destination,
	})
}

// Run is the stream-memory worker entry point. The normal mode consumes one
// durable queue item per loop pass while its scheduler ticks weekly/monthly UTC
// jobs; --once performs the scheduler tick only and releases the worker lock.
func Run(ctx context.Context, env *platform.Env) error {
	cfg, err := loadConfig(env)
	if err != nil {
		return err
	}
	clock := clockFor(env)
	var runningService *Service
	runErr := platform.Run(ctx, env, platform.Spec{
		Name:        workerName,
		Prefix:      prefix,
		BatchMetric: batchMetric,
		DryRun:      dryRunText(cfg, clock.Now()),
		OnFailure:   platform.Exit,
		Watchdog:    0,
		Setup: func(ctx context.Context, env *platform.Env) (*platform.Runtime, error) {
			st, err := newStore(ctx, env)
			if err != nil {
				return nil, err
			}
			memories := memory.NewMemoryService(st, st.Now)
			applyService := memory.NewApplyService(memories)
			contextBuilder := memory.NewContextBuilder(env, st)
			decider := memory.NewDecider(env, st)
			workflowService := memory.NewWorkflowService(env, st, contextBuilder, decider, applyService, memories)
			svc := NewService(st, workflowService, cfg, clock)
			if err := svc.AcquireWorkerLock(ctx); err != nil {
				return nil, err
			}
			logWorker(ctx, env, platform.LogLevelInfo, "Stream memory worker initialized", map[string]any{
				"runOnStart":    cfg.RunOnStart,
				"runOnce":       cfg.RunOnce,
				"queueKey":      memory.StreamMemoryQueueKey,
				"deadLetterKey": memory.StreamMemoryDeadLetterKey,
				"lockKey":       cfg.LockKey,
			}, platform.LogDestinationConsole)
			runningService = svc
			if cfg.RunOnce {
				return &platform.Runtime{
					Pass: func(ctx context.Context) (platform.Outcome, error) {
						count, err := svc.RunOncePass(ctx)
						if err != nil {
							return platform.Outcome{}, err
						}
						return platform.Outcome{Events: count}, nil
					},
					Delay: func(platform.Outcome, error) time.Duration {
						return 0
					},
				}, nil
			}
			if cfg.RunOnStart {
				if err := svc.StartupTick(ctx); err != nil {
					releaseCtx, cancel := context.WithTimeout(context.Background(), releaseLockTimeout)
					_ = svc.ReleaseWorkerLock(releaseCtx)
					cancel()
					runningService = nil
					return nil, err
				}
			}
			svc.ArmRuntime()
			return &platform.Runtime{
				Pass: func(ctx context.Context) (platform.Outcome, error) {
					return svc.Pass(ctx)
				},
				Delay: func(platform.Outcome, error) time.Duration {
					return 0
				},
			}, nil
		},
	})
	if runningService != nil && runningService.lockHeld {
		if ctx.Err() != nil {
			logWorker(context.Background(), env, platform.LogLevelInfo, "Shutting down stream memory worker", map[string]any{
				"signal": "shutdown",
			}, platform.LogDestinationConsole)
		}
		releaseCtx, cancel := context.WithTimeout(context.Background(), releaseLockTimeout)
		releaseErr := runningService.ReleaseWorkerLock(releaseCtx)
		cancel()
		if runErr == nil && releaseErr != nil && ctx.Err() == nil {
			runErr = releaseErr
		}
	}
	return runErr
}
