package raidsessions

import (
	"context"
	"time"

	"dimacron/internal/platform"
	"dimacron/internal/raids"
)

// Service runs one bounded raid-sessions tick over the shared logic.
type Service struct {
	store raids.SessionStore
	cache raids.DefenseCache
	clock raids.Clock
}

func NewService(store raids.SessionStore, cache raids.DefenseCache, clock raids.Clock) *Service {
	return &Service{store: store, cache: cache, clock: clock}
}

// Pass runs retention widening, backfill and moderation admission. probe is
// false for --once (the baseline reports ready=false so the single tick never
// claims more work is waiting).
func (s *Service) Pass(ctx context.Context, probe bool) (platform.Outcome, error) {
	result, err := raids.RunRaidSessionsTick(ctx, s.store, s.cache, s.clock, probe)
	if err != nil {
		return platform.Outcome{}, err
	}
	return platform.Outcome{Events: result.Events, Ready: result.Ready}, nil
}

// Delay skips the 1 s idle wait only when the tick reported ready work.
func (s *Service) Delay(outcome platform.Outcome, err error) time.Duration {
	if err == nil && outcome.Ready {
		return 0
	}
	return time.Second
}
