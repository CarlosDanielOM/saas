package chatlogretention

import (
	"context"
	"errors"
	"math"
	"strconv"
	"strings"
	"time"

	"dimacron/internal/integrations/qdrant"
)

// Dependencies are the bounded state, Qdrant and Polar operations one nightly
// retention run needs. Unit tests provide an in-memory fake.
type Dependencies interface {
	Now() time.Time
	Completed(ctx context.Context) (string, error)
	Attempts(ctx context.Context, day string) (string, error)
	RecordAttempt(ctx context.Context, day string) error
	SetCompleted(ctx context.Context, day string) error
	ListChannels(ctx context.Context) (qdrant.ChannelList, error)
	ProcessChannel(ctx context.Context, channelID string, now time.Time) qdrant.ChannelOutcome
	Log(ctx context.Context, level, message string, fields map[string]any)
}

// PassResult is the outcome of one bounded pass (at most one channel, or the
// startup listing when a run begins).
type PassResult struct {
	Events int
	Failed bool
}

type runState struct {
	startedAt time.Time
	queue     []string
	channels  int
	deleted   int64
	skipped   int
}

// Service owns the per-process run queue, pacing and completion recovery.
type Service struct {
	deps Dependencies
	cfg  Config

	run                *runState
	nextRunAt          time.Time
	attemptRecordedFor string
	rateLimited        bool
}

// NewService creates the service over its local dependencies.
func NewService(deps Dependencies, cfg Config) *Service {
	if cfg.IdleWake <= 0 {
		cfg.IdleWake = idleWake
	}
	if cfg.Retry <= 0 {
		cfg.Retry = retry
	}
	return &Service{deps: deps, cfg: cfg}
}

// Initialize performs the startup catch-up decision and logs the next run.
// A failed state read waits for the next 00:00 UTC, matching the baseline.
func (s *Service) Initialize(ctx context.Context, runOnStart bool) {
	startedUp := s.deps.Now()
	today := qdrant.UTCDay(startedUp)
	catchUp := false

	completed, err := s.deps.Completed(ctx)
	if err != nil {
		s.deps.Log(ctx, "warn", "Run state unreadable; waiting for 00:00 UTC", map[string]any{
			"error": errorName(err),
		})
	} else if completed != today {
		rawAttempts, attemptsErr := s.deps.Attempts(ctx, today)
		if attemptsErr != nil {
			s.deps.Log(ctx, "warn", "Run state unreadable; waiting for 00:00 UTC", map[string]any{
				"error": errorName(attemptsErr),
			})
		} else {
			catchUp = jsNumberLessThan(rawAttempts, maxRunsPerDay)
		}
	}

	nextRunAt := qdrant.NextUTCMidnight(startedUp)
	if runOnStart || catchUp {
		nextRunAt = startedUp
	}
	s.nextRunAt = nextRunAt
	s.deps.Log(ctx, "info", "Chat log retention worker ready", map[string]any{
		"nextRunAt": isoMillis(nextRunAt),
	})
}

// Pass runs one bounded unit: starts today's run if due, or processes one
// queued channel. Listing failures return an error (platform retries after
// 60 s); per-channel tier/Qdrant failures are skipped inside the pass.
func (s *Service) Pass(ctx context.Context) (PassResult, error) {
	if s.run == nil {
		now := s.deps.Now()
		if now.Before(s.nextRunAt) {
			return PassResult{Events: 0}, nil
		}
		startedAt := now
		day := qdrant.UTCDay(startedAt)
		// Counted before the listing, so a run that hangs there still uses up
		// one of today's starts.
		if s.attemptRecordedFor != day {
			s.attemptRecordedFor = day
			if err := s.deps.RecordAttempt(ctx, day); err != nil {
				s.deps.Log(ctx, "warn", "Could not record the run start; the restart limit is not enforced for it", map[string]any{
					"day": day,
				})
			}
		}
		list, err := s.deps.ListChannels(ctx)
		if err != nil {
			return PassResult{}, err
		}
		if list.Truncated {
			s.deps.Log(ctx, "warn", "More channels than the facet page bound; the rest are not processed", map[string]any{
				"channels": len(list.Channels),
			})
		}
		s.run = &runState{
			startedAt: startedAt,
			queue:     append([]string(nil), list.Channels...),
			channels:  len(list.Channels),
			deleted:   0,
			skipped:   0,
		}
		s.deps.Log(ctx, "info", "Chat log retention run started", map[string]any{
			"channels":  len(list.Channels),
			"startedAt": isoMillis(startedAt),
		})
	}

	events := 0
	failed := false
	s.rateLimited = false

	channelID := ""
	if len(s.run.queue) > 0 {
		channelID = s.run.queue[0]
		s.run.queue = s.run.queue[1:]
	}
	if channelID != "" {
		events = 1
		// Every channel of a run uses the run's start time, so cutoffs are
		// consistent.
		outcome := s.deps.ProcessChannel(ctx, channelID, s.run.startedAt)
		if outcome.Result != nil {
			result := outcome.Result
			s.run.deleted += result.Deleted
			s.deps.Log(ctx, "info", "Chat log retention applied", map[string]any{
				"channelID": channelID,
				"tier":      string(result.Tier),
				"cutoff":    result.Cutoff,
				"cutoffAt":  isoMillis(time.Unix(result.Cutoff, 0).UTC()),
				"deleted":   result.Deleted,
			})
		} else {
			failed = true
			s.rateLimited = outcome.RateLimited
			s.run.skipped++
			s.deps.Log(ctx, "warn", "Chat log retention skipped channel", map[string]any{
				"channelID": channelID,
				"reason":    outcome.Skipped,
			})
		}
	}

	if len(s.run.queue) == 0 {
		s.deps.Log(ctx, "info", "Chat log retention run finished", map[string]any{
			"channels":   s.run.channels,
			"deleted":    s.run.deleted,
			"skipped":    s.run.skipped,
			"durationMs": s.deps.Now().Sub(s.run.startedAt).Milliseconds(),
		})
		s.nextRunAt = qdrant.NextUTCMidnight(s.run.startedAt)
		// A run that skipped channels is not complete: a restart today runs it
		// again (bounded per day).
		if s.run.skipped == 0 {
			if err := s.deps.SetCompleted(ctx, qdrant.UTCDay(s.run.startedAt)); err != nil {
				s.deps.Log(ctx, "warn", "Could not record the completed run", map[string]any{})
			}
		}
		s.run = nil
	}
	return PassResult{Events: events, Failed: failed}, nil
}

// Delay chooses the wait before the next pass: 60 s after a failed pass,
// 60 s after Polar 429 while a run is active, 0 between channels of a run,
// otherwise the time until the next due run clamped to [0, 60 s].
func (s *Service) Delay(outcome PassResult, passErr error) time.Duration {
	if passErr != nil {
		return s.cfg.Retry
	}
	if s.run != nil && s.rateLimited {
		return s.cfg.Retry
	}
	if s.run != nil {
		return 0
	}
	remaining := s.nextRunAt.Sub(s.deps.Now())
	if remaining < 0 {
		return 0
	}
	if remaining > s.cfg.IdleWake {
		return s.cfg.IdleWake
	}
	return remaining
}

// Health reports the remaining channel queue or the seconds until the next
// run, never inventing a backlog during an unreadable state.
func (s *Service) Health(ctx context.Context) (map[string]any, error) {
	var pending int
	var nextRunInSeconds int64
	if s.run != nil {
		pending = len(s.run.queue)
	} else {
		remainingSeconds := math.Round(s.nextRunAt.Sub(s.deps.Now()).Seconds())
		if remainingSeconds < 0 {
			remainingSeconds = 0
		}
		nextRunInSeconds = int64(remainingSeconds)
	}
	return map[string]any{
		"pending_channels":    pending,
		"next_run_in_seconds": nextRunInSeconds,
	}, nil
}

func errorName(err error) string {
	if err == nil {
		return "unknown"
	}
	var named interface{ ErrorName() string }
	if errors.As(err, &named) {
		if name := named.ErrorName(); name != "" {
			return name
		}
	}
	return "Error"
}

func jsNumberLessThan(raw string, limit int64) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0 < limit
	}
	number, err := strconv.ParseFloat(trimmed, 64)
	if err != nil {
		// Number() yields NaN, and NaN < limit is false (fail closed).
		return false
	}
	if math.IsNaN(number) {
		return false
	}
	return number < float64(limit)
}

func isoMillis(value time.Time) string {
	return value.UTC().Truncate(time.Millisecond).Format("2006-01-02T15:04:05.000Z")
}
