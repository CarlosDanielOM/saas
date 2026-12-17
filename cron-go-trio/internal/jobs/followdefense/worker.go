package followdefense

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/defense"
	"dimacron/internal/defense/delivery"
	"dimacron/internal/doc"
	"github.com/redis/go-redis/v9"
)

type config struct {
	Interval int64  `json:"intervalMs"`
	Once     bool   `json:"runOnce"`
	Dry      bool   `json:"dryRun"`
	Key      string `json:"lockKey"`
	TTL      int64  `json:"lockTtlSeconds"`
	Retry    int64  `json:"lockRetryMs"`
	NodeEnv  string `json:"nodeEnv"`
}

func resolve(env *core.Env) config {
	read := func(name, fallback string) string {
		v := env.Vars.Get("FOLLOW_DEFENSE_WORKER_" + name)
		if v == "" {
			return fallback
		}
		return v
	}
	value := func(name, fallback string, lower int64) int64 {
		n := doc.StringToNumber(read(name, fallback))
		if !doc.IsFinite(n) {
			n = doc.StringToNumber(fallback)
		}
		return max(lower, int64(n))
	}
	node := env.Vars.Get("NODE_ENV")
	if node == "" {
		node = "development"
	}
	return config{value("INTERVAL_MS", "1000", 250), env.HasArg("--once"), env.HasArg("--dry-run"),
		read("LOCK_KEY", "worker:follow-defense:lock"), value("LOCK_TTL_SECONDS", "120", 30), value("LOCK_RETRY_MS", "5000", 1000), node}
}

const renew = `
if redis.call('GET', KEYS[1]) ~= ARGV[1] then return 0 end
return redis.call('EXPIRE', KEYS[1], ARGV[2])
`
const release = `
if redis.call('GET', KEYS[1]) ~= ARGV[1] then return 0 end
return redis.call('DEL', KEYS[1])
`

type lock struct {
	config
	cache *redis.Client
	env   *core.Env
	owner string
}

func (l lock) heartbeat(ctx context.Context) error {
	renewed, err := l.cache.Eval(ctx, renew, []string{l.Key}, l.owner, l.TTL).Int64()
	if err != nil {
		return err
	}
	if renewed == 0 {
		return errors.New("Worker lock lost; another follow defense worker appears active")
	}
	return nil
}

func (l lock) tick(ctx context.Context, m *defense.Maintenance) error {
	if err := l.heartbeat(ctx); err != nil {
		return err
	}
	// A large audit can run longer than the ordinary tick interval.
	work, cancel := context.WithCancel(context.WithoutCancel(ctx))
	stopping := ctx.Done()
	var grace <-chan time.Time
	defer cancel()
	finished := make(chan error, 1)
	go func() { finished <- m.Tick(work) }()
	for {
		select {
		case <-stopping:
			// Finish one in-flight delivery and its acknowledgement. The
			// maintenance loop checks the stop signal between items.
			stopping = nil
			grace = l.env.Clock.After(15 * time.Second)
		case <-grace:
			cancel()
			return <-finished
		case err := <-finished:
			return err
		case <-l.env.Clock.After(time.Duration(l.TTL) * time.Second / 3):
			if err := l.heartbeat(work); err != nil {
				cancel()
				<-finished
				return err
			}
		}
	}
}

func Run(ctx context.Context, env *core.Env) error {
	cfg := resolve(env)
	if cfg.Dry {
		raw, err := doc.MarshalIndent(struct {
			Worker  string `json:"worker"`
			Message string `json:"message"`
			Config  config `json:"config"`
		}{"follow_defense", "Dry run mode - resolved configuration", cfg}, "  ")
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(env.Stdout, string(raw))
		return err
	}
	chat, err := delivery.New(env)
	if err != nil {
		return err
	}
	defer chat.Close(ctx)
	m, err := defense.NewMaintenance(ctx, env, chat.Send)
	if err != nil {
		return err
	}
	cache, err := env.Redis.Client(ctx, "FollowDefenseWorker")
	if err != nil {
		return err
	}
	l := lock{cfg, cache, env, fmt.Sprintf("%d-%d", os.Getpid(), env.Clock.Now().UnixMilli())}
	for ctx.Err() == nil {
		acquired, err := cache.SetNX(ctx, cfg.Key, l.owner, time.Duration(cfg.TTL)*time.Second).Result()
		if err != nil {
			return err
		}
		if !acquired {
			env.Log.Warn("Another follow defense worker is active; waiting for lock", core.Fields{"worker": "follow_defense"})
		} else {
			env.Log.Info("Follow defense worker lock acquired", core.Fields{"worker": "follow_defense", "lockOwnerId": l.owner})
			for ctx.Err() == nil {
				err = l.tick(ctx, m)
				if err != nil {
					if ctx.Err() == nil {
						env.Log.Error("Follow defense worker loop failed", core.Fields{"worker": "follow_defense", "errorCode": fmt.Sprintf("%T", err)})
					}
					break
				}
				if cfg.Once {
					break
				}
				if err = env.Clock.Sleep(ctx, time.Duration(cfg.Interval)*time.Millisecond); err != nil {
					break
				}
			}
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 4*time.Second)
			releaseErr := cache.Eval(cleanup, release, []string{cfg.Key}, l.owner).Err()
			cancel()
			if releaseErr != nil {
				return releaseErr
			}
			if ctx.Err() != nil {
				return nil
			}
			if cfg.Once {
				return err
			}
		}
		if cfg.Once {
			return nil
		}
		if err = env.Clock.Sleep(ctx, time.Duration(cfg.Retry)*time.Millisecond); err != nil && ctx.Err() == nil {
			return err
		}
	}
	return nil
}
