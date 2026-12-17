package aiusagebackfill

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync/atomic"
	"time"

	"dimacron/internal/backfill"
	"dimacron/internal/platform"
)

var errConsumerLeaseLost = errors.New("AI usage backfill consumer lease lost")

type lifecycleStore interface {
	backfill.Dependencies
	AcquireConsumer(ctx context.Context, token string, ttl time.Duration) (bool, error)
	RenewConsumer(ctx context.Context, token string, ttl time.Duration) (bool, error)
	ReleaseConsumer(ctx context.Context, token string) error
	ReclaimProcessing(ctx context.Context) error
}

var _ lifecycleStore = (*store)(nil)

type storeFactory func(ctx context.Context, env *platform.Env, cfg Config) (lifecycleStore, error)

func openStore(ctx context.Context, env *platform.Env, cfg Config) (lifecycleStore, error) {
	if env == nil || env.Mongo == nil {
		return nil, errors.New("AI usage backfill Mongo client is unavailable")
	}
	if env.Cache == nil {
		return nil, errors.New("AI usage backfill cache client is unavailable")
	}
	db, err := env.Mongo.Database(ctx, mongoCaller)
	if err != nil {
		return nil, err
	}
	if db == nil {
		return nil, errors.New("AI usage backfill Mongo database is unavailable")
	}
	client, err := env.Cache.Client(ctx, cacheCaller)
	if err != nil {
		return nil, err
	}
	if client == nil {
		return nil, errors.New("AI usage backfill cache client is unavailable")
	}
	return newStore(env, db, client, cfg), nil
}

type runState struct {
	store            lifecycleStore
	acquiredConsumer bool
	consumerToken    string
	heartbeatFailed  atomic.Bool
}

func logDisabled(ctx context.Context, env *platform.Env) {
	if env == nil || env.Log == nil {
		return
	}
	_ = env.Log.Log(ctx, platform.LogLevelInfo, backfill.WorkerLabel,
		"AI usage backfill worker disabled", nil,
		platform.LogOptions{Destination: platform.LogDestinationConsole})
}

func noopRuntime() *platform.Runtime {
	return &platform.Runtime{
		Pass: func(context.Context) (platform.Outcome, error) {
			return platform.Outcome{}, nil
		},
		Delay: func(platform.Outcome, error) time.Duration {
			return 0
		},
	}
}

func setupRuntime(
	ctx context.Context,
	env *platform.Env,
	cfg Config,
	cancel context.CancelFunc,
	state *runState,
	factory storeFactory,
) (*platform.Runtime, error) {
	st, err := factory(ctx, env, cfg)
	if err != nil {
		return nil, err
	}
	state.store = st

	once := env != nil && platform.HasArg(env.Args, "--once")
	token := fmt.Sprintf("%d-%d", os.Getpid(), st.Now().UnixMilli())
	acquired, err := st.AcquireConsumer(ctx, token, backfill.ConsumerTTL)
	if err != nil {
		return nil, err
	}
	for !acquired {
		if once || ctx.Err() != nil {
			return noopRuntime(), nil
		}
		if err := st.Sleep(ctx, backfill.ConsumerRetry); err != nil {
			if ctx.Err() != nil {
				return noopRuntime(), nil
			}
			return nil, err
		}
		acquired, err = st.AcquireConsumer(ctx, token, backfill.ConsumerTTL)
		if err != nil {
			return nil, err
		}
	}
	state.acquiredConsumer = true
	state.consumerToken = token

	clock := platform.ClockOf(env)
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-clock.After(backfill.ConsumerHeartbeat):
				renewCtx, stop := context.WithTimeout(context.Background(), cleanupWindow)
				ok, err := st.RenewConsumer(renewCtx, token, backfill.ConsumerTTL)
				stop()
				if err != nil || !ok {
					state.heartbeatFailed.Store(true)
					cancel()
					return
				}
			}
		}
	}()

	if err := st.ReclaimProcessing(ctx); err != nil {
		return nil, err
	}

	service := backfill.NewService(st, backfill.Config{
		RequestDelay:  cfg.RequestDelay,
		MaxAttempts:   cfg.MaxAttempts,
		QueueWait:     cfg.QueueWait,
		SweepLock:     cfg.SweepLock,
		DedupeSeconds: cfg.DedupeSeconds,
	})

	if once {
		if _, err := service.EnqueueSweep(ctx, "startup_sweep"); err != nil {
			return nil, err
		}
		return &platform.Runtime{
			Pass: func(ctx context.Context) (platform.Outcome, error) {
				count, err := service.Drain(ctx)
				if err != nil {
					return platform.Outcome{Events: count}, err
				}
				return platform.Outcome{Events: count}, nil
			},
			Delay: func(platform.Outcome, error) time.Duration {
				return 0
			},
		}, nil
	}

	if cfg.RunOnStart {
		if _, err := service.EnqueueSweep(ctx, "startup_sweep"); err != nil {
			return nil, err
		}
	}
	go scheduleSweeps(ctx, clock, st, service)

	return &platform.Runtime{
		Pass: func(ctx context.Context) (platform.Outcome, error) {
			processed, err := service.ProcessOne(ctx)
			if err != nil {
				return platform.Outcome{}, err
			}
			if !processed {
				return platform.Outcome{}, nil
			}
			return platform.Outcome{Events: 1}, nil
		},
		Delay: func(outcome platform.Outcome, err error) time.Duration {
			if err != nil || outcome.Events > 0 {
				return 0
			}
			return cfg.QueueWait
		},
	}, nil
}

func scheduleSweeps(ctx context.Context, clock platform.Clock, st lifecycleStore, service *backfill.Service) {
	for {
		delay := backfill.NextUTCMidnightDelay(st.Now())
		select {
		case <-ctx.Done():
			return
		case <-clock.After(delay):
		}
		if ctx.Err() != nil {
			return
		}
		if _, err := service.EnqueueSweep(ctx, "daily_sweep"); err != nil {
			if ctx.Err() != nil {
				return
			}
			_ = st.Log(ctx, platform.LogLevelError, "Daily AI usage sweep failed", map[string]any{
				"error": err.Error(),
			}, platform.LogOptions{Destination: platform.LogDestinationBoth})
		}
	}
}

func finishRun(ctx context.Context, state *runState, runErr error) error {
	if state.heartbeatFailed.Load() {
		return errConsumerLeaseLost
	}
	if state.acquiredConsumer && state.store != nil && (runErr == nil || ctx.Err() != nil) {
		releaseCtx, cancel := context.WithTimeout(context.Background(), cleanupWindow)
		defer cancel()
		if releaseErr := state.store.ReleaseConsumer(releaseCtx, state.consumerToken); releaseErr != nil {
			if runErr == nil {
				return releaseErr
			}
			return errors.Join(runErr, releaseErr)
		}
	}
	return runErr
}
