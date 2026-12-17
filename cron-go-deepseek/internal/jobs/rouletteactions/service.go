package rouletteactions

import (
	"context"
	"time"

	"dimacron/internal/platform"
	"dimacron/internal/roulette"
)

// Service runs one bounded roulette-actions pass over the shared action logic.
type Service struct {
	store    roulette.Store
	executor roulette.Executor
	owners   roulette.OwnerLookup
	clock    roulette.Clock
	log      roulette.LogFunc
}

func NewService(store roulette.Store, executor roulette.Executor, owners roulette.OwnerLookup, clock roulette.Clock, log roulette.LogFunc) *Service {
	return &Service{store: store, executor: executor, owners: owners, clock: clock, log: log}
}

// Pass snapshots, claims and executes at most four due winner actions.
func (s *Service) Pass(ctx context.Context) (platform.Outcome, error) {
	count, err := roulette.RunDueActions(ctx, roulette.ActionDeps{
		Store:    s.store,
		Executor: s.executor,
		Owners:   s.owners,
		Clock:    s.clock,
		Log:      s.log,
	})
	if err != nil {
		return platform.Outcome{}, err
	}
	return platform.Outcome{Events: count}, nil
}

// Delay mirrors the baseline fixed one-second loop between action passes.
func (s *Service) Delay(platform.Outcome, error) time.Duration {
	return idleDelay
}
