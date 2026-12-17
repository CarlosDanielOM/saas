package duel

import (
	"context"
	"time"

	"dimacron/internal/duels"
	"dimacron/internal/platform"
	"dimacron/internal/widgetfeed"
)

// Service adapts duel completion and pending widget publishes to the shared
// worker loop.
type Service struct {
	completion *duels.CompletionService
	publisher  *widgetfeed.Publisher
}

// NewService wraps the completion engine and widget publisher.
func NewService(completion *duels.CompletionService, publisher *widgetfeed.Publisher) *Service {
	return &Service{completion: completion, publisher: publisher}
}

// Pass runs one bounded settlement tick.
func (s *Service) Pass(ctx context.Context) (platform.Outcome, error) {
	if s == nil || s.completion == nil {
		return platform.Outcome{}, nil
	}
	if err := s.completion.Settle(ctx); err != nil {
		return platform.Outcome{}, err
	}
	return platform.Outcome{}, nil
}

// Delay waits 500 ms between ticks, matching the baseline do/while loop.
func (s *Service) Delay(_ platform.Outcome, err error) time.Duration {
	if err != nil {
		return idleDelay
	}
	return idleDelay
}

// Flush waits for widget messages still in flight before the worker exits.
func (s *Service) Flush() {
	if s == nil || s.publisher == nil {
		return
	}
	s.publisher.Flush()
}
