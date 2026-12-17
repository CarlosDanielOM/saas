package roulettecompletion

import (
	"context"
	"time"

	"dimacron/internal/platform"
	"dimacron/internal/roulette"
)

// Service runs one bounded roulette completion pass over the shared settleDue
// logic.
type Service struct {
	store roulette.Store
	clock roulette.Clock
}

func NewService(store roulette.Store, clock roulette.Clock) *Service {
	return &Service{store: store, clock: clock}
}

// Pass settles at most 100 due channels and reports changed channels/ready work.
func (s *Service) Pass(ctx context.Context) (platform.Outcome, error) {
	result, err := roulette.SettleDue(ctx, s.store, s.clock)
	if err != nil {
		return platform.Outcome{}, err
	}
	return platform.Outcome{Events: result.Changed, Ready: result.Ready}, nil
}

// Delay yields immediately when more deadlines are ready, otherwise waits one
// second before polling again.
func (s *Service) Delay(outcome platform.Outcome, err error) time.Duration {
	if err == nil && outcome.Ready {
		return 0
	}
	return idleDelay
}
