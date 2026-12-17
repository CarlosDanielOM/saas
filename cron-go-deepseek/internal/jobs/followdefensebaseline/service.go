package followdefensebaseline

import (
	"context"
	"time"

	"dimacron/internal/defense"
)

// BaselineDue is one due-queue entry read from Redis.
type BaselineDue struct {
	Member string
	Score  float64
}

// Dependencies are the bounded store operations one refresh pass needs.
type Dependencies interface {
	Now() time.Time
	ReadDue(ctx context.Context, now time.Time) (BaselineDue, bool, error)
	ClaimDue(ctx context.Context, channelID string, now time.Time) error
	Refresh(ctx context.Context, channelID string, now time.Time, phases map[string]float64) (defense.DefenseBaseline, error)
	Reschedule(ctx context.Context, channelID string, now time.Time) error
	Backlog(ctx context.Context, now time.Time) (defense.BacklogHealth, error)
}

// Service contains the bounded baseline refresh and health decisions.
type Service struct {
	deps Dependencies
}

func NewService(deps Dependencies) *Service {
	return &Service{deps: deps}
}

func baselineTimed[T any](phases map[string]float64, name string, work func() (T, error)) (T, error) {
	return defense.TimedPhase(phases, name, work)
}

// Process refreshes at most one due channel and returns how many it refreshed
// (0 or 1). Phase durations are recorded for every completed phase, including
// failed ones; unreached phases stay absent.
func (s *Service) Process(ctx context.Context, phases map[string]float64) (int, error) {
	entry, ok, err := defense.TimedPhase3(phases, "queueMs", func() (BaselineDue, bool, error) {
		return s.deps.ReadDue(ctx, s.deps.Now())
	})
	if err != nil {
		return 0, err
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
	}
	if !ok || entry.Score > float64(s.deps.Now().UnixMilli()) {
		return 0, nil
	}
	claimAt := s.deps.Now()
	if _, err := baselineTimed(phases, "claimMs", func() (struct{}, error) {
		return struct{}{}, s.deps.ClaimDue(ctx, entry.Member, claimAt)
	}); err != nil {
		return 0, err
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
	}
	refreshAt := s.deps.Now()
	if _, err := s.deps.Refresh(ctx, entry.Member, refreshAt, phases); err != nil {
		return 0, err
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
	}
	rescheduleAt := s.deps.Now()
	if _, err := baselineTimed(phases, "rescheduleMs", func() (struct{}, error) {
		return struct{}{}, s.deps.Reschedule(ctx, entry.Member, rescheduleAt)
	}); err != nil {
		return 0, err
	}
	return 1, nil
}

// Health reports due channels and the oldest due age without inventing values.
func (s *Service) Health(ctx context.Context) (map[string]any, error) {
	health, err := s.deps.Backlog(ctx, s.deps.Now())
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
