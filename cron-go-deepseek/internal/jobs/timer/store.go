package timer

import (
	"context"
	"errors"
	"time"

	goredis "github.com/redis/go-redis/v9"

	redisadapter "dimacron/internal/adapters/redis"
	"dimacron/internal/ast"
	"dimacron/internal/commands"
	"dimacron/internal/integrations/growth"
	"dimacron/internal/integrations/twitch"
	"dimacron/internal/platform"
	"dimacron/internal/timers"
)

type store struct {
	env          *platform.Env
	cache        goredis.UniversalClient
	cfg          Config
	twitchClient *twitch.Client
	growthClient *growth.Client
	engine       *ast.Engine
	activity     *ast.MongoActivityRecorder
	availability *timers.AvailabilityService
}

func openStore(ctx context.Context, env *platform.Env, cfg Config) (*store, error) {
	if env == nil {
		return nil, errors.New("timer: nil environment")
	}
	if env.Cache == nil {
		return nil, errors.New("timer: cache client is not configured")
	}
	if env.Mongo == nil {
		return nil, errors.New("timer: mongo client is not configured")
	}
	cache, err := env.Cache.Client(ctx, cacheCaller)
	if err != nil {
		return nil, err
	}
	if _, err := env.Mongo.Database(ctx, mongoCaller); err != nil {
		return nil, err
	}
	engine, err := commands.New(env)
	if err != nil {
		return nil, err
	}
	return &store{
		env:          env,
		cache:        cache,
		cfg:          cfg,
		twitchClient: twitch.New(env),
		growthClient: growth.New(env),
		engine:       engine,
		activity:     ast.NewMongoActivityRecorder(env),
		availability: timers.NewAvailabilityService(env),
	}, nil
}

func (s *store) Now() time.Time {
	if s.env != nil && s.env.Clock != nil {
		return s.env.Clock.Now()
	}
	return time.Now()
}

func (s *store) AcquireLock(ctx context.Context, token string, ttl time.Duration) (bool, error) {
	return redisadapter.AcquireLease(ctx, s.cache, s.cfg.LockKey, token, ttl)
}

func (s *store) RefreshLock(ctx context.Context, token string, ttl time.Duration) (bool, error) {
	return redisadapter.RenewLease(ctx, s.cache, s.cfg.LockKey, token, ttl)
}

func (s *store) ReleaseLock(ctx context.Context, token string) error {
	return redisadapter.ReleaseLease(ctx, s.cache, s.cfg.LockKey, token)
}

func (s *store) Get(ctx context.Context, key string) (string, error) {
	value, err := s.cache.Get(ctx, key).Result()
	if errors.Is(err, goredis.Nil) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return value, nil
}

func (s *store) Set(ctx context.Context, key, value string) error {
	return s.cache.Set(ctx, key, value, 0).Err()
}

func (s *store) HGetAll(ctx context.Context, key string) (map[string]string, error) {
	values, err := s.cache.HGetAll(ctx, key).Result()
	if err != nil {
		return nil, err
	}
	if values == nil {
		values = map[string]string{}
	}
	return values, nil
}

func (s *store) SMembers(ctx context.Context, key string) ([]string, error) {
	members, err := s.cache.SMembers(ctx, key).Result()
	if err != nil {
		return nil, err
	}
	if members == nil {
		members = []string{}
	}
	return members, nil
}

func (s *store) GetStreamer(ctx context.Context, channelID string) (*Streamer, error) {
	account, err := s.twitchClient.GetTwitchAccountByID(ctx, channelID)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// TwitchStreamers.getTwitchAccountById logs the failure and returns null.
		return nil, nil
	}
	if account == nil {
		return nil, nil
	}
	return &Streamer{Name: account.Name, PlanTier: account.PlanTier}, nil
}

func (s *store) ExecuteTimer(ctx context.Context, options timers.TimerMessageOptions) (ast.Result, error) {
	return timers.RenderTimerMessage(ctx, s.engine, options)
}

func (s *store) RecordActivity(ctx context.Context, activity timers.TimerActivity) {
	timers.RecordTimerCommandActivity(ctx, s.activity, activity)
}

func (s *store) RecordTimerDelivered(ctx context.Context, channelID, timerID string, firedAtMs int64) {
	s.growthClient.RecordTimerDelivered(ctx, channelID, timerID, firedAtMs)
}

func (s *store) Log(ctx context.Context, level, message string, fields map[string]any, opt platform.LogOptions) {
	if s.env == nil || s.env.Log == nil {
		return
	}
	_ = s.env.Log.Log(ctx, level, logWorker, message, fields, opt)
}

func (s *store) RefreshAccounts(ctx context.Context) error {
	_, err := s.twitchClient.GetTwitchAccountsFromDB(ctx)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	_ = err
	return nil
}

func (s *store) RecoverAvailability(ctx context.Context) error {
	return s.availability.Recover(ctx)
}

func (s *store) StartAvailabilityRecovery(interval time.Duration) func() {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	clock := platform.Clock(platform.RealClock{})
	if s.env != nil && s.env.Clock != nil {
		clock = s.env.Clock
	}
	go func() {
		defer close(done)
		for {
			select {
			case <-ctx.Done():
				return
			case <-clock.After(interval):
			}
			if ctx.Err() != nil {
				return
			}
			if err := s.availability.Recover(ctx); err != nil {
				s.Log(ctx, platform.LogLevelError, "Availability recovery will retry", map[string]any{
					"error": err.Error(),
				}, platform.LogOptions{Destination: platform.LogDestinationConsole})
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}
