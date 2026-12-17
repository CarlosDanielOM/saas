package followdefense

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	adapterredis "dimacron/internal/adapters/redis"
	"dimacron/internal/defense"
	"dimacron/internal/platform"
)

type runner struct {
	env       *platform.Env
	config    Config
	service   *defense.Service
	lockToken string

	mu        sync.Mutex
	lockHeld  bool
	nextDelay time.Duration
}

func newRunner(env *platform.Env, config Config, service *defense.Service) *runner {
	nowMs := time.Now().UnixMilli()
	if env != nil && env.Clock != nil {
		nowMs = env.Clock.Now().UnixMilli()
	}
	return &runner{
		env:       env,
		config:    config,
		service:   service,
		lockToken: fmt.Sprintf("%d-%d", os.Getpid(), nowMs),
	}
}

func (r *runner) nowMs() int64 {
	if r.env != nil && r.env.Clock != nil {
		return r.env.Clock.Now().UnixMilli()
	}
	return time.Now().UnixMilli()
}

func (r *runner) logger() platform.Logger {
	if r.env == nil {
		return nil
	}
	return r.env.Log
}

func (r *runner) log(ctx context.Context, level, message string, fields map[string]any) {
	if r.logger() == nil {
		return
	}
	_ = r.logger().Log(ctx, level, "follow_defense", message, fields, platform.LogOptions{Destination: platform.LogDestinationConsole})
}

func (r *runner) acquireLock(ctx context.Context) (bool, error) {
	if r.env == nil || r.env.Cache == nil {
		return false, errors.New("follow defense worker: cache client is not configured")
	}
	client, err := r.env.Cache.Client(ctx, "FollowDefenseWorker")
	if err != nil {
		return false, err
	}
	if client == nil {
		return false, errors.New("follow defense worker: cache client is nil")
	}
	acquired, err := adapterredis.AcquireLease(ctx, client, r.config.LockKey, r.lockToken, r.config.LockTTL)
	if err != nil {
		return false, err
	}
	if acquired {
		r.mu.Lock()
		r.lockHeld = true
		r.mu.Unlock()
	}
	return acquired, nil
}

func (r *runner) refreshLock(ctx context.Context) (bool, error) {
	if r.env == nil || r.env.Cache == nil {
		return false, errors.New("follow defense worker: cache client is not configured")
	}
	client, err := r.env.Cache.Client(ctx, "FollowDefenseWorker")
	if err != nil {
		return false, err
	}
	if client == nil {
		return false, errors.New("follow defense worker: cache client is nil")
	}
	return adapterredis.RenewLease(ctx, client, r.config.LockKey, r.lockToken, r.config.LockTTL)
}

func (r *runner) releaseLock(ctx context.Context) error {
	if r.env == nil || r.env.Cache == nil {
		return errors.New("follow defense worker: cache client is not configured")
	}
	client, err := r.env.Cache.Client(ctx, "FollowDefenseWorker")
	if err != nil {
		return err
	}
	if client == nil {
		return errors.New("follow defense worker: cache client is nil")
	}
	if err := adapterredis.ReleaseLease(ctx, client, r.config.LockKey, r.lockToken); err != nil {
		return err
	}
	r.mu.Lock()
	r.lockHeld = false
	r.mu.Unlock()
	return nil
}

func (r *runner) releaseAfterRun() {
	r.mu.Lock()
	held := r.lockHeld
	r.mu.Unlock()
	if !held {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = r.releaseLock(ctx)
}

func (r *runner) releaseForError(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	return r.releaseLock(ctx)
}

func (r *runner) Pass(ctx context.Context) (platform.Outcome, error) {
	held := r.lockHeldForCheck()
	if !held {
		acquired, err := r.acquireLock(ctx)
		if err != nil {
			return platform.Outcome{}, err
		}
		if !acquired {
			r.log(ctx, platform.LogLevelWarn, "Another follow defense worker is active; waiting for lock", nil)
			if r.config.RunOnce {
				r.setNextDelay(0)
				return platform.Outcome{Events: 0}, nil
			}
			r.setNextDelay(r.config.LockRetry)
			return platform.Outcome{Events: 0}, nil
		}
		r.log(ctx, platform.LogLevelInfo, "Follow defense worker lock acquired", map[string]any{"lockOwnerId": r.lockToken})
	}

	valid, err := r.refreshLock(ctx)
	if err == nil && !valid {
		err = errors.New("Worker lock lost; another follow defense worker appears active")
	}
	var sent int
	var processed int
	var expired int
	if err == nil {
		sent, err = r.service.SendPendingFollowDefenseSummaries(ctx)
		if err == nil {
			processed, err = r.service.ProcessFollowDefenseQueue(ctx)
		}
		if err == nil {
			expired, err = r.service.ExpireFollowDefenseModes(ctx)
		}
	}
	if err != nil {
		r.log(ctx, platform.LogLevelError, "Follow defense worker loop failed", map[string]any{"error": err.Error()})
		releaseErr := r.releaseForError(ctx)
		r.setNextDelay(r.config.LockRetry)
		if releaseErr != nil {
			return platform.Outcome{}, releaseErr
		}
		if r.config.RunOnce {
			return platform.Outcome{Events: 0, Failed: true}, nil
		}
		return platform.Outcome{Events: 0, Failed: true}, nil
	}
	if processed > 0 || expired > 0 {
		r.log(ctx, platform.LogLevelInfo, "Processed follow defense tick", map[string]any{
			"processed": processed,
			"expired":   expired,
		})
	}
	events := processed + expired
	if r.config.RunOnce {
		if err := r.releaseForError(ctx); err != nil {
			return platform.Outcome{}, err
		}
		r.setNextDelay(0)
		return platform.Outcome{Events: events}, nil
	}
	r.setNextDelay(r.config.Interval)
	_ = sent
	return platform.Outcome{Events: events}, nil
}

func (r *runner) lockHeldForCheck() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.lockHeld
}

func (r *runner) setNextDelay(delay time.Duration) {
	r.mu.Lock()
	r.nextDelay = delay
	r.mu.Unlock()
}

func (r *runner) Delay(_ platform.Outcome, _ error) time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.nextDelay
}
