package goals

import (
	"context"
	"errors"
	"time"

	"dimacron/internal/platform"
)

// Settler is the bounded goals settlement dependency consumed by the worker.
type Settler interface {
	SettleGoals(ctx context.Context) (int, error)
}

// Service holds the bounded pass over the goals feature client.
type Service struct {
	settler  Settler
	interval time.Duration
}

// NewService builds the worker service with its idle interval.
func NewService(settler Settler, cfg Config) *Service {
	return &Service{settler: settler, interval: cfg.Interval}
}

// Pass runs one settlement pass, reporting visited channels as events.
func (s *Service) Pass(ctx context.Context) (platform.Outcome, error) {
	if s == nil || s.settler == nil {
		return platform.Outcome{}, errors.New("goals: settler is not configured")
	}
	visited, err := s.settler.SettleGoals(ctx)
	if err != nil {
		return platform.Outcome{}, err
	}
	return platform.Outcome{Events: visited}, nil
}

// Delay sleeps five seconds between passes.
func (s *Service) Delay(_ platform.Outcome, _ error) time.Duration {
	if s != nil && s.interval > 0 {
		return s.interval
	}
	return 5 * time.Second
}
