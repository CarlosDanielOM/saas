package creditgifts

import (
	"context"
	"time"

	"dimacron/internal/platform"
)

// Processor runs one bounded gift stage (at most one claimed gift).
type Processor interface {
	ProcessCreditGift(ctx context.Context) (bool, error)
}

// ErrorLogger records outer tick failures that processCreditGift could not
// handle itself.
type ErrorLogger interface {
	LogError(ctx context.Context, message string, fields map[string]any)
}

// Service catches tick errors the way the legacy worker loop does: log
// "Credit gift worker failed:" and retry after the fixed 1 second interval.
type Service struct {
	processor Processor
	logger    ErrorLogger
}

func NewService(processor Processor, loggers ...ErrorLogger) *Service {
	var logger ErrorLogger
	if len(loggers) > 0 {
		logger = loggers[0]
	}
	return &Service{processor: processor, logger: logger}
}

func (s *Service) Pass(ctx context.Context) (platform.Outcome, error) {
	if s == nil || s.processor == nil {
		return platform.Outcome{}, nil
	}
	claimed, err := s.processor.ProcessCreditGift(ctx)
	if err != nil {
		if s.logger != nil {
			s.logger.LogError(ctx, "Credit gift worker failed:", map[string]any{
				"error": errorMessage(err),
			})
		}
		return platform.Outcome{}, nil
	}
	if claimed {
		return platform.Outcome{Events: 1}, nil
	}
	return platform.Outcome{}, nil
}

// Delay returns the fixed one-second interval between ticks whether the tick
// worked, was idle, or logged an error.
func (s *Service) Delay(platform.Outcome, error) time.Duration {
	return interval
}
