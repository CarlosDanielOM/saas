package widgets

import (
	"context"
	"errors"
	"time"

	"dimacron/internal/platform"
	feature "dimacron/internal/widgets"
)

// client is the narrow bounded-pass dependency used by the worker service.
type client interface {
	SettleDue(ctx context.Context) (feature.SettleResult, error)
}

// Service owns the worker loop's bounded due-state pass and pacing.
type Service struct {
	client client
	cfg    Config
}

func NewService(client client, cfg Config) *Service {
	return &Service{client: client, cfg: cfg}
}

// Pass settles at most ten indexed due channels, mirroring settleDue().
func (s *Service) Pass(ctx context.Context) (platform.Outcome, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return platform.Outcome{}, err
	}
	if s == nil || s.client == nil {
		return platform.Outcome{}, errors.New("widgets: client is not configured")
	}
	result, err := s.client.SettleDue(ctx)
	if err != nil {
		return platform.Outcome{}, err
	}
	return platform.Outcome{Events: result.Events, Ready: result.More}, nil
}

// Delay skips the one-second wait when more due work is immediately ready and
// otherwise waits one second, matching the worker cadence without sleeping
// while work remains.
func (s *Service) Delay(outcome platform.Outcome, err error) time.Duration {
	if err == nil && outcome.Ready {
		return 0
	}
	if s != nil && s.cfg.Interval > 0 {
		return s.cfg.Interval
	}
	return defaultTick
}
