package raidanalytics

import (
	"context"
	"errors"
	"time"

	"dimacron/internal/platform"
	"dimacron/internal/raids"
)

// Service holds the bounded raid analytics projection decisions over the
// narrow storage boundary.
type Service struct {
	store raids.AnalyticsStore
	clock raids.Clock
}

func NewService(store raids.AnalyticsStore, clock raids.Clock) *Service {
	return &Service{store: store, clock: clock}
}

func (s *Service) now() time.Time {
	if s.clock != nil {
		return s.clock.Now()
	}
	return time.Now()
}

// Pass runs one claimed projection pass and maps the result to a worker
// outcome, retaining the phases that ran when the pass fails.
func (s *Service) Pass(ctx context.Context) (platform.Outcome, error) {
	result, err := raids.ProjectRaidSummaryOnceObserved(ctx, s.store, s.now(), s.clock)
	if err != nil {
		phases := map[string]float64(nil)
		var projectionErr *raids.RaidProjectionError
		if errors.As(err, &projectionErr) {
			phases = projectionErr.Phases()
		}
		return platform.Outcome{Events: 0, Failed: true, Phases: phases}, err
	}
	return platform.Outcome{
		Events: result.Published,
		Phases: result.Phases,
		Ready:  result.Channels > 0,
	}, nil
}

// Health returns the backlog health probe fields.
func (s *Service) Health(ctx context.Context) (map[string]any, error) {
	health, err := raids.RaidAnalyticsBacklogHealth(ctx, s.store, s.now())
	if err != nil {
		return nil, err
	}
	var oldest any
	if health.OldestDueAgeMs != nil {
		oldest = *health.OldestDueAgeMs
	}
	return map[string]any{
		"backlog_channels":  health.DueChannels,
		"oldest_due_age_ms": oldest,
	}, nil
}

// Delay implements the worker's idle backoff: a claimed channel, even one
// that published nothing, counts as work and resets the delay to zero.
func (s *Service) Delay(idle func(worked bool) time.Duration, outcome platform.Outcome, err error) time.Duration {
	if err != nil {
		return idle(false)
	}
	return idle(outcome.Ready)
}
