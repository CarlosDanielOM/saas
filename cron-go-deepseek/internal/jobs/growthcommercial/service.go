package growthcommercial

import (
	"context"
	"time"

	"dimacron/internal/platform"
)

// commercialService owns the bounded pass, retry and delay decisions over the
// local commercial backend.
type commercialService struct {
	backend      commercialBackend
	startedAt    time.Time
	budget       time.Duration
	idleDelay    time.Duration
	passRetry    time.Duration
	unconfigured time.Duration
	haltDelay    time.Duration
	maxBackoff   time.Duration

	lastMore     bool
	lastHalted   bool
	lastFailures int
}

func newCommercialService(backend commercialBackend, startedAt time.Time, cfg commercialConfig) *commercialService {
	return &commercialService{
		backend:      backend,
		startedAt:    startedAt,
		budget:       passBudget,
		idleDelay:    idleDelay,
		passRetry:    passRetry,
		unconfigured: unconfigured,
		haltDelay:    haltDelay,
		maxBackoff:   maxBackoff,
	}
}

func setup(ctx context.Context, env *platform.Env) (*platform.Runtime, error) {
	cfg, err := loadConfig(varsFromEnv(env))
	if err != nil {
		return nil, err
	}
	if cfg.Inert {
		// Only GROWTH_BUSINESS_KEY turns the projection on; local and isolated
		// installations stay inert without connecting to anything.
		return &platform.Runtime{
			Pass: func(ctx context.Context) (platform.Outcome, error) {
				return platform.Outcome{Events: 0}, nil
			},
			Delay: func(platform.Outcome, error) time.Duration {
				return unconfigured
			},
		}, nil
	}
	startedAt := platform.Now(env)
	if err := openDatabase(ctx, env); err != nil {
		return nil, err
	}
	backend := newBackend(env)
	if identifier, ok := backend.(interface{ Identify(string) }); ok {
		identifier.Identify("cron")
	}
	service := newCommercialService(backend, startedAt, cfg)
	return &platform.Runtime{
		Pass:   service.Pass,
		Delay:  service.Delay,
		Health: service.Health,
	}, nil
}

func varsFromEnv(env *platform.Env) platform.Vars {
	if env == nil {
		return nil
	}
	return env.Vars
}

// Pass runs one bounded commercial projection pass. Heartbeat failures never
// fail the pass, matching counters.beat() in the TS worker.
func (s *commercialService) Pass(ctx context.Context) (platform.Outcome, error) {
	_ = s.backend.Heartbeat(ctx)
	result, err := s.backend.SyncCommercial(ctx, s.startedAt, s.budget)
	if err != nil {
		s.lastMore = false
		s.lastHalted = false
		return platform.Outcome{}, err
	}
	s.lastMore = result.More
	s.lastHalted = result.Halted
	s.lastFailures = result.ConsecutiveFailures
	return platform.Outcome{
		Events: result.Sent + result.Deduplicated,
		Failed: result.Failed,
	}, nil
}

// Delay mirrors growth_commercial.worker.ts delayMs: 5 s after a failed pass
// (exponential backoff by consecutive failures, capped at 300 s), 300 s while
// halted, immediate when more rows are ready, else 10 s idle.
func (s *commercialService) Delay(outcome platform.Outcome, err error) time.Duration {
	if err != nil {
		return s.passRetry
	}
	if s.lastHalted {
		return s.haltDelay
	}
	if outcome.Failed {
		failures := s.lastFailures
		if failures < 1 {
			failures = 1
		}
		delay := s.passRetry
		for i := 1; i < failures; i++ {
			if delay >= s.maxBackoff {
				delay = s.maxBackoff
				break
			}
			delay *= 2
			if delay > s.maxBackoff {
				delay = s.maxBackoff
				break
			}
		}
		return delay
	}
	if s.lastMore {
		return 0
	}
	return s.idleDelay
}

func (s *commercialService) Health(ctx context.Context) (map[string]any, error) {
	return s.backend.CommercialHealth(ctx)
}
