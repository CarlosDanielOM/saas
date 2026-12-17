package streams

import (
	"context"
	"fmt"
	"math"
	"time"

	"dimacron/internal/platform"
)

// Deps builds a Service over bounded interfaces. Test stores and integrations
// are injected here; production uses NewBackend and NewGrowthRecorder.
type Deps struct {
	Store                   Store
	Queues                  Enqueuer
	Growth                  GrowthRecorder
	Twitch                  platform.Twitch
	Log                     platform.Logger
	Clock                   Clock
	CachedLiveBoardMaxAgeMs float64
	Operations              OperationsDependencies
	Reconciliations         OperationsReconciliationStore
}

// Service holds the stream analytics decisions over its local dependencies.
type Service struct {
	deps                   Deps
	clock                  Clock
	lastRetentionCleanupAt int64
}

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }

func (realClock) Sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// NewService constructs a Service. Missing clock/log fall back to wall time and
// a no-op logger; the default cached board age is 60 s.
func NewService(deps Deps) *Service {
	clock := deps.Clock
	if clock == nil {
		clock = realClock{}
	}
	if deps.CachedLiveBoardMaxAgeMs == 0 {
		deps.CachedLiveBoardMaxAgeMs = 60_000
	}
	return &Service{deps: deps, clock: clock}
}

// CachedLiveBoardMaxAgeMs mirrors Math.max(30_000, Number(env || 60_000)).
// An invalid value yields NaN, matching the baseline freshness comparison.
func CachedLiveBoardMaxAgeMs(vars platform.Vars) float64 {
	raw := "60000"
	if vars != nil {
		if value := vars.Get("STREAM_ANALYTICS_CACHED_LIVE_BOARD_MAX_AGE_MS"); value != "" {
			raw = value
		}
	}
	parsed, ok := toNumberJS(raw)
	if !ok || math.IsNaN(parsed) {
		return math.NaN()
	}
	return math.Max(30_000, parsed)
}

func (s *Service) now() time.Time {
	return s.clock.Now()
}

func (s *Service) sleep(ctx context.Context, d time.Duration) error {
	return s.clock.Sleep(ctx, d)
}

func (s *Service) logger() platform.Logger {
	if s == nil || s.deps.Log == nil {
		return nil
	}
	return s.deps.Log
}

func (s *Service) logConsole(ctx context.Context, level, message string, fields map[string]any) {
	logger := s.logger()
	if logger == nil {
		return
	}
	if fields == nil {
		fields = map[string]any{}
	}
	_ = logger.Log(ctx, level, "stream_analytics", message, fields, platform.LogOptions{
		Destination: platform.LogDestinationConsole,
	})
}

func (s *Service) logError(ctx context.Context, level, message string, fields map[string]any, opt platform.LogOptions) {
	logger := s.logger()
	if logger == nil {
		return
	}
	if fields == nil {
		fields = map[string]any{}
	}
	if opt.Destination == "" {
		opt.Destination = platform.LogDestinationBoth
	}
	_ = logger.Log(ctx, level, "stream_analytics", message, fields, opt)
}

func (s *Service) logAnalyticsError(ctx context.Context, functionName string, payload map[string]any) {
	fields := make(map[string]any, len(payload)+1)
	fields["function"] = functionName
	var channelID string
	for key, value := range payload {
		fields[key] = value
		if key == "channelID" {
			if text, ok := value.(string); ok {
				channelID = text
			}
		}
	}
	s.logError(ctx, platform.LogLevelError, fmt.Sprintf("Error in %s", functionName), fields,
		platform.LogOptions{Destination: platform.LogDestinationBoth, ChannelID: channelID})
}

func (s *Service) logWarn(ctx context.Context, message string, fields map[string]any, channelID string) {
	s.logError(ctx, platform.LogLevelWarn, message, fields, platform.LogOptions{
		Destination: platform.LogDestinationConsole, ChannelID: channelID,
	})
}

func (s *Service) logInfoChannel(ctx context.Context, message string, fields map[string]any, channelID string) {
	s.logError(ctx, platform.LogLevelInfo, message, fields, platform.LogOptions{
		Destination: platform.LogDestinationBoth, ChannelID: channelID,
	})
}

func (s *Service) growth() GrowthRecorder {
	if s == nil || s.deps.Growth == nil {
		return nil
	}
	return s.deps.Growth
}

func (s *Service) queues() Enqueuer {
	if s == nil || s.deps.Queues == nil {
		return nil
	}
	return s.deps.Queues
}

func (s *Service) store() Store {
	if s == nil {
		return nil
	}
	return s.deps.Store
}

func (s *Service) retry(ctx context.Context, prefix, operationName, channelID, streamID string, retries int, op func() error) error {
	var lastErr error
	for attempt := 1; attempt <= retries+1; attempt++ {
		if err := op(); err != nil {
			lastErr = err
			fields := map[string]any{
				"channelID": channelID,
				"error":     err.Error(),
				"attempt":   attempt,
			}
			if streamID != "" {
				fields["streamID"] = streamID
			}
			s.logConsole(ctx, platform.LogLevelError,
				fmt.Sprintf("%s: %s failed (attempt %d/%d)", prefix, operationName, attempt, retries+1), fields)
			if attempt <= retries {
				if sleepErr := s.sleep(ctx, time.Duration(100*attempt)*time.Millisecond); sleepErr != nil {
					if lastErr != nil {
						return lastErr
					}
					return sleepErr
				}
			}
			continue
		}
		return nil
	}
	if lastErr != nil {
		return lastErr
	}
	return fmt.Errorf("%s failed after %d attempts", operationName, retries+1)
}
