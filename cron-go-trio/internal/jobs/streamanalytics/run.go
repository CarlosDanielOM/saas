// Package streamanalytics runs the stream-analytics worker: a Valkey-locked
// loop that recovers live sessions, runs authorization reconciliation and
// samples viewer snapshots every interval.
package streamanalytics

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"time"

	"dimacron/internal/activity"
	"dimacron/internal/analytics"
	"dimacron/internal/core"
	"dimacron/internal/operations"
	"github.com/redis/go-redis/v9"
)

const (
	logWorker = "stream_analytics"
	// stopGrace bounds the tick in flight after a stop signal, inside the
	// supervisor's 25 s deadline.
	stopGrace = 20 * time.Second
)

// Config is the resolved worker configuration.
type Config struct {
	IntervalMs, LockTTLSeconds, LockRetryMs float64
	RunOnStart, RunOnce, DryRun             bool
	LockKey, NodeEnv                        string
}

// Resolve reads the configuration like the source's module constants.
func Resolve(env *core.Env) Config {
	v := env.Vars.Get
	lockKey := v("STREAM_ANALYTICS_WORKER_LOCK_KEY")
	if lockKey == "" {
		lockKey = "worker:stream-analytics:lock"
	}
	nodeEnv := v("NODE_ENV")
	if nodeEnv == "" {
		nodeEnv = "development"
	}
	return Config{
		IntervalMs:     activity.JSMax(60000, activity.EnvNumber(v("STREAM_ANALYTICS_INTERVAL_MS"), 5*60*1000)),
		RunOnStart:     v("STREAM_ANALYTICS_RUN_ON_START") != "false",
		LockKey:        lockKey,
		LockTTLSeconds: activity.JSMax(120, activity.EnvNumber(v("STREAM_ANALYTICS_WORKER_LOCK_TTL_SECONDS"), 900)),
		LockRetryMs:    activity.JSMax(2000, activity.EnvNumber(v("STREAM_ANALYTICS_WORKER_LOCK_RETRY_MS"), 10000)),
		RunOnce:        env.HasArg("--once"),
		DryRun:         env.HasArg("--dry-run"),
		NodeEnv:        nodeEnv,
	}
}

// jsonNumber is JSON.stringify for a number: NaN and Infinity become null.
func jsonNumber(n float64) any {
	if math.IsNaN(n) || math.IsInf(n, 0) {
		return nil
	}
	return n
}

// DryRunJSON is the dry-run configuration report, two-space indented.
func DryRunJSON(c Config) ([]byte, error) {
	type config struct {
		IntervalMs     any    `json:"intervalMs"`
		RunOnStart     bool   `json:"runOnStart"`
		RunOnce        bool   `json:"runOnce"`
		DryRun         bool   `json:"dryRun"`
		LockKey        string `json:"lockKey"`
		LockTTLSeconds any    `json:"lockTtlSeconds"`
		LockRetryMs    any    `json:"lockRetryMs"`
		NodeEnv        string `json:"nodeEnv"`
	}
	report := struct {
		Worker  string `json:"worker"`
		Message string `json:"message"`
		Config  config `json:"config"`
	}{logWorker, "Dry run mode - resolved configuration", config{jsonNumber(c.IntervalMs), c.RunOnStart, c.RunOnce, c.DryRun, c.LockKey,
		jsonNumber(c.LockTTLSeconds), jsonNumber(c.LockRetryMs), c.NodeEnv}}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(report); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// timerDelay is setTimeout's delay: NaN, below 1 ms or above 2^31-1 ms is 1 ms.
func timerDelay(ms float64) time.Duration {
	if math.IsNaN(ms) || ms < 1 || ms > 2147483647 {
		return time.Millisecond
	}
	return time.Duration(ms * float64(time.Millisecond))
}

// Locker is the Valkey worker lock (SET NX EX, GET, EXPIRE, DEL).
type Locker interface {
	Acquire(ctx context.Context, key, owner string, ttl time.Duration) (bool, error)
	// Owner is the current holder; ok is false when the key is absent.
	Owner(ctx context.Context, key string) (owner string, ok bool, err error)
	Expire(ctx context.Context, key string, ttl time.Duration) error
	Delete(ctx context.Context, key string) error
}

type valkeyLock struct{ client *redis.Client }

func (v valkeyLock) Acquire(ctx context.Context, key, owner string, ttl time.Duration) (bool, error) {
	return v.client.SetNX(ctx, key, owner, ttl).Result()
}

func (v valkeyLock) Owner(ctx context.Context, key string) (string, bool, error) {
	owner, err := v.client.Get(ctx, key).Result()
	if errors.Is(err, redis.Nil) {
		return "", false, nil
	}
	return owner, err == nil, err
}

func (v valkeyLock) Expire(ctx context.Context, key string, ttl time.Duration) error {
	return v.client.Expire(ctx, key, ttl).Err()
}

func (v valkeyLock) Delete(ctx context.Context, key string) error {
	return v.client.Del(ctx, key).Err()
}

// Deps are the worker's collaborators, injected for offline checks.
type Deps struct {
	// Connect opens the worker's Valkey and Mongo connections and returns
	// the lock store (getDragonflyClient + getMongoDBConnection).
	Connect func(ctx context.Context) (Locker, error)
	// LoadAccounts is TwitchStreamers.getTwitchAccountsFromDB; it logs its
	// own failure, which never stops startup.
	LoadAccounts func(ctx context.Context) error
	// Startup is reconcileLiveSessionsOnStartup.
	Startup func(ctx context.Context)
	// Reconcile is recoverStreamOperationsReconciliations.
	Reconcile func(ctx context.Context, env *core.Env) error
	// Collect is collectLiveViewerSnapshots.
	Collect func(ctx context.Context) (int, error)
	// CloseGrowth drains the growth producer.
	CloseGrowth func(ctx context.Context) error
	// Owner is the lock owner id; empty means "<pid>-<ms>".
	Owner string
}

// Run is the stream-analytics worker entry point.
func Run(ctx context.Context, env *core.Env) error {
	svc := analytics.New(env)
	return RunWith(ctx, env, Deps{
		Connect: func(ctx context.Context) (Locker, error) {
			client, err := env.Redis.Client(ctx, "StreamAnalyticsWorker")
			if err != nil {
				return nil, err
			}
			if _, err := env.Mongo.Database(ctx, "StreamAnalyticsWorker"); err != nil {
				return nil, err
			}
			return valkeyLock{client}, nil
		},
		LoadAccounts: svc.LoadAccounts,
		Startup:      svc.ReconcileLiveSessionsOnStartup,
		Reconcile:    operations.RecoverReconciliations,
		Collect:      svc.CollectLiveViewerSnapshots,
		CloseGrowth:  svc.Close,
	})
}

type worker struct {
	env   *core.Env
	deps  Deps
	cfg   Config
	lock  Locker
	owner string
}

// RunWith runs the worker with explicit dependencies. Dry run resolves the
// configuration and opens nothing.
func RunWith(ctx context.Context, env *core.Env, deps Deps) error {
	cfg := Resolve(env)
	if cfg.DryRun {
		out, err := DryRunJSON(cfg)
		if err != nil {
			return err
		}
		_, err = env.Stdout.Write(out)
		return err
	}
	err := run(ctx, env, deps, cfg)
	if err != nil {
		env.Log.Error("Failed to bootstrap stream analytics worker", core.Fields{"worker": logWorker})
	}
	return err
}

func run(ctx context.Context, env *core.Env, deps Deps, cfg Config) error {
	lock, err := deps.Connect(ctx)
	if err != nil {
		return err
	}
	w := &worker{env: env, deps: deps, cfg: cfg, lock: lock, owner: deps.Owner}
	if w.owner == "" {
		w.owner = fmt.Sprintf("%d-%d", os.Getpid(), env.Clock.Now().UnixMilli())
	}
	_ = deps.LoadAccounts(ctx)
	acquired, err := w.acquire(ctx)
	if err != nil {
		return err
	}
	for !acquired {
		env.Log.Warn("Another stream analytics worker is active. Waiting for lock.", core.Fields{"worker": logWorker, "retryInMs": cfg.LockRetryMs})
		if env.Clock.Sleep(ctx, timerDelay(cfg.LockRetryMs)) != nil {
			w.closeGrowth()
			return nil
		}
		if acquired, err = w.acquire(ctx); err != nil {
			return err
		}
	}
	env.Log.Info("Stream analytics worker initialized", core.Fields{"worker": logWorker, "intervalMs": cfg.IntervalMs, "runOnStart": cfg.RunOnStart,
		"runOnce": cfg.RunOnce, "lockTtlSeconds": cfg.LockTTLSeconds})

	work, stopWork := graceful(ctx)
	defer stopWork()
	endStartup := core.BeginWorkerPass(env)
	deps.Startup(work)
	endStartup(-1, nil)
	if cfg.RunOnce {
		if err := w.tick(work, "run_once"); err != nil {
			// Like the source, a failed run exits without releasing the lock.
			w.closeGrowth()
			return err
		}
		w.closeGrowth()
		return w.release()
	}
	if cfg.RunOnStart && ctx.Err() == nil {
		if err := w.tick(work, "startup"); err != nil {
			w.closeGrowth()
			return err
		}
	}
	for ctx.Err() == nil {
		if env.Clock.Sleep(ctx, timerDelay(cfg.IntervalMs)) != nil {
			break
		}
		if err := w.tick(work, "interval"); err != nil {
			env.Log.Error("Error during stream analytics snapshot tick", core.Fields{"worker": logWorker})
			valid, err := w.refresh(work)
			if err != nil {
				w.closeGrowth()
				return err
			}
			if !valid {
				env.Log.Warn("Worker lock is no longer valid. Exiting process to avoid duplicate workers.", core.Fields{"worker": logWorker})
				break
			}
		}
	}
	if ctx.Err() != nil {
		env.Log.Info("Shutting down stream analytics worker", core.Fields{"worker": logWorker})
	}
	w.closeGrowth()
	return w.release()
}

// graceful returns a context that outlives a stop signal by stopGrace, so a
// tick in flight finishes (or is cut off before the supervisor's deadline).
func graceful(ctx context.Context) (context.Context, context.CancelFunc) {
	work, cancel := context.WithCancel(context.WithoutCancel(ctx))
	go func() {
		select {
		case <-ctx.Done():
			timer := time.NewTimer(stopGrace)
			defer timer.Stop()
			select {
			case <-timer.C:
				cancel()
			case <-work.Done():
			}
		case <-work.Done():
		}
	}()
	return work, cancel
}

var errLockLost = errors.New("Worker lock lost; another stream analytics worker appears active")

func (w *worker) tick(ctx context.Context, reason string) error {
	endPass := core.BeginWorkerPass(w.env)
	valid, err := w.refresh(ctx)
	if err != nil {
		endPass(0, err)
		return err
	}
	if !valid {
		endPass(0, errLockLost)
		return errLockLost
	}
	w.env.Log.Info("Running stream analytics snapshot tick", core.Fields{"worker": logWorker, "reason": reason})
	// Authorization restoration reconciles current Twitch state separately
	// from historical stream-transition deliveries.
	reconcileErr := w.deps.Reconcile(ctx, w.env)
	if reconcileErr != nil {
		w.env.Log.Error("Stream analytics authorization reconciliation failed", core.Fields{"worker": logWorker, "operation": "authorization_reconciliation"})
	}
	n, collectErr := w.deps.Collect(ctx)
	endPass(n, errors.Join(reconcileErr, collectErr))
	return nil
}

func (w *worker) ttl() time.Duration {
	return time.Duration(w.cfg.LockTTLSeconds * float64(time.Second))
}

func (w *worker) acquire(ctx context.Context) (bool, error) {
	if !finiteSeconds(w.cfg.LockTTLSeconds) {
		return false, errors.New("invalid STREAM_ANALYTICS_WORKER_LOCK_TTL_SECONDS")
	}
	return w.lock.Acquire(ctx, w.cfg.LockKey, w.owner, w.ttl())
}

func (w *worker) refresh(ctx context.Context) (bool, error) {
	owner, ok, err := w.lock.Owner(ctx, w.cfg.LockKey)
	if err != nil || !ok || owner != w.owner {
		return false, err
	}
	return true, w.lock.Expire(ctx, w.cfg.LockKey, w.ttl())
}

func (w *worker) release() error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	owner, ok, err := w.lock.Owner(ctx, w.cfg.LockKey)
	if err != nil || !ok || owner != w.owner {
		return err
	}
	return w.lock.Delete(ctx, w.cfg.LockKey)
}

func (w *worker) closeGrowth() {
	if w.deps.CloseGrowth == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = w.deps.CloseGrowth(ctx)
}

func finiteSeconds(s float64) bool { return !math.IsNaN(s) && !math.IsInf(s, 0) && s > 0 }
