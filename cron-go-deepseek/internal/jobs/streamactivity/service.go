package streamactivity

import (
	"context"

	"dimacron/internal/activity"
)

// PassResult is one bounded stream activity projection pass.
type PassResult struct {
	Events int
}

// Service contains the bounded decisions over the stream activity store.
type Service struct {
	store    activity.StreamActivityStore
	clock    activity.Clock
	config   Config
	NewOwner func() string
}

// NewService builds one stream activity service. NewOwner is optional and only
// injected by isolated tests.
func NewService(store activity.StreamActivityStore, clock activity.Clock, config Config) *Service {
	return &Service{store: store, clock: clock, config: config}
}

// Pass projects at most one persisted batch of metadata receipts.
func (s *Service) Pass(ctx context.Context) (PassResult, error) {
	events, err := activity.ProjectStreamActivityBatch(ctx, s.store, s.clock, s.config.BatchLimit, s.NewOwner)
	if err != nil {
		return PassResult{}, err
	}
	return PassResult{Events: events}, nil
}

// Health reports the bounded admin stream activity health probe.
func (s *Service) Health(ctx context.Context) (map[string]any, error) {
	return activity.StreamActivityHealth(ctx, s.store, s.clock)
}
