package backfill

import (
	"context"
	"fmt"
	"os"
	"time"

	"dimacron/internal/platform"
	"dimacron/internal/usage"
)

// Config holds the worker's runtime pacing and retry settings.
type Config struct {
	RequestDelay  time.Duration
	MaxAttempts   int64
	QueueWait     time.Duration
	SweepLock     time.Duration
	DedupeSeconds int
}

// JobUser is the projection read for one queued backfill job.
type JobUser struct {
	CustomerID string
	PlanTier   string
}

// Account is one linked user account from the sweep query.
type Account struct {
	Type string
	ID   string
}

// SweepUser is one user selected by the daily/startup sweep.
type SweepUser struct {
	CustomerID string
	PlanTier   string
	Accounts   []Account
}

// Dependencies are the bounded store, queue, Polar and logging operations the
// worker decisions call. The job package implements them over Mongo, Redis and
// the read-only Polar reporting client.
type Dependencies interface {
	Now() time.Time
	Sleep(ctx context.Context, d time.Duration) error
	Log(ctx context.Context, level, message string, fields map[string]any, opt platform.LogOptions) error

	ClaimUsageJob(ctx context.Context) (string, error)
	CompleteUsageJob(ctx context.Context, raw string) error
	FailUsageJob(ctx context.Context, raw string, invalid bool, maxAttempts int64) (int64, error)
	ReleaseDedupe(ctx context.Context, dedupeKey, owner string) error

	FindJobUser(ctx context.Context, channelID string) (*JobUser, error)
	FindSweepUsers(ctx context.Context) ([]SweepUser, error)
	EnqueueBackfill(ctx context.Context, input usage.BackfillEnqueueInput) (usage.BackfillEnqueueResult, error)

	AcquireSweepLock(ctx context.Context, key, owner string, ttl time.Duration) (bool, error)
	ReleaseSweepLock(ctx context.Context, key, owner string) error

	SyncBackfill(ctx context.Context, job usage.AiUsageBackfillJob, now time.Time) (usage.AiUsageBackfillResult, error)
}

// Service contains the bounded decisions of one AI usage backfill consumer.
type Service struct {
	deps Dependencies
	cfg  Config
}

// NewService builds a consumer service over its dependencies.
func NewService(deps Dependencies, cfg Config) *Service {
	return &Service{deps: deps, cfg: cfg}
}

// ProcessOne claims and handles at most one queued backfill job. The bool is
// true when a raw queue entry was claimed (including invalid or abandoned ones
// and failed syncs that were requeued/dead-lettered).
func (s *Service) ProcessOne(ctx context.Context) (bool, error) {
	raw, err := s.deps.ClaimUsageJob(ctx)
	if err != nil {
		return false, err
	}
	if raw == "" {
		return false, nil
	}

	job := usage.ParseAiUsageBackfillJob(raw)
	if job == nil {
		if _, err := s.deps.FailUsageJob(ctx, raw, true, s.cfg.MaxAttempts); err != nil {
			return true, err
		}
		_ = s.deps.Log(ctx, platform.LogLevelWarn, "Invalid backfill job moved to dead-letter queue", nil,
			platform.LogOptions{Destination: platform.LogDestinationConsole})
		return true, nil
	}

	earlyReturn := false
	caught := s.processClaimed(ctx, raw, job, &earlyReturn)
	if caught != nil {
		if ctx.Err() != nil {
			// The item remains in processing; the next consumer reclaims it.
			return true, nil
		}
		outcome, failErr := s.deps.FailUsageJob(ctx, raw, false, s.cfg.MaxAttempts)
		if failErr != nil {
			return true, failErr
		}
		if outcome == 2 {
			if err := s.deps.ReleaseDedupe(ctx, job.DedupeKey, job.ID); err != nil {
				return true, err
			}
		}
		message := "AI usage backfill requeued after failure"
		if outcome == 2 {
			message = "AI usage backfill exhausted retries"
		}
		_ = s.deps.Log(ctx, platform.LogLevelError, message, map[string]any{
			"channelID": job.ChannelID,
			"error":     caught.Error(),
		}, platform.LogOptions{Destination: platform.LogDestinationBoth})
		_ = s.deps.Sleep(ctx, s.cfg.RequestDelay)
		return true, nil
	}
	if earlyReturn {
		return true, nil
	}
	_ = s.deps.Sleep(ctx, s.cfg.RequestDelay)
	return true, nil
}

func (s *Service) processClaimed(ctx context.Context, raw string, job *usage.AiUsageBackfillJob, earlyReturn *bool) error {
	user, err := s.deps.FindJobUser(ctx, job.ChannelID)
	if err != nil {
		return err
	}
	if user == nil || user.CustomerID != job.CustomerID {
		if err := s.deps.CompleteUsageJob(ctx, raw); err != nil {
			return err
		}
		if err := s.deps.ReleaseDedupe(ctx, job.DedupeKey, job.ID); err != nil {
			return err
		}
		*earlyReturn = true
		return nil
	}

	tier := user.PlanTier
	if tier == "" {
		tier = "free"
	}
	job.PlanTier = usage.NormalizeTier(tier)

	result, err := s.deps.SyncBackfill(ctx, *job, s.deps.Now())
	if err != nil {
		return err
	}
	if err := s.deps.CompleteUsageJob(ctx, raw); err != nil {
		return err
	}
	if err := s.deps.ReleaseDedupe(ctx, job.DedupeKey, job.ID); err != nil {
		return err
	}
	var fetchedFrom any
	if result.FetchedFrom != nil {
		fetchedFrom = *result.FetchedFrom
	}
	_ = s.deps.Log(ctx, platform.LogLevelInfo, "AI usage ledger sync completed", map[string]any{
		"jobID":            job.ID,
		"reason":           job.Reason,
		"status":           result.Status,
		"channelID":        result.ChannelID,
		"coverageStart":    result.CoverageStart,
		"fetchedFrom":      fetchedFrom,
		"transactionCount": result.TransactionCount,
	}, platform.LogOptions{Destination: platform.LogDestinationConsole, ChannelID: job.ChannelID})
	return nil
}

// Drain processes ready backfill jobs sequentially until the queue is empty or
// the context is cancelled.
func (s *Service) Drain(ctx context.Context) (int, error) {
	count := 0
	for ctx.Err() == nil {
		processed, err := s.ProcessOne(ctx)
		if err != nil {
			return count, err
		}
		if !processed {
			return count, nil
		}
		count++
	}
	return count, nil
}

// TwitchChannels returns the unique non-empty Twitch channel IDs from linked
// accounts while preserving their first-seen order.
func TwitchChannels(accounts []Account) []string {
	seen := make(map[string]bool, len(accounts))
	out := make([]string, 0, len(accounts))
	for _, account := range accounts {
		if account.Type != "twitch" || account.ID == "" || seen[account.ID] {
			continue
		}
		seen[account.ID] = true
		out = append(out, account.ID)
	}
	return out
}

// NextUTCMidnightDelay mirrors delayToNextUtcMidnight: wait until the next UTC
// midnight, never less than one second.
func NextUTCMidnightDelay(now time.Time) time.Duration {
	utc := now.UTC()
	next := time.Date(utc.Year(), utc.Month(), utc.Day()+1, 0, 0, 0, 0, time.UTC)
	delay := next.Sub(utc)
	if delay < time.Second {
		return time.Second
	}
	return delay
}

// EnqueueSweep enqueues one deduplicated backfill job per Twitch channel of
// every user with a Polar customer, guarded by the daily sweep lease.
func (s *Service) EnqueueSweep(ctx context.Context, reason string) (int64, error) {
	owner := fmt.Sprintf("%d-%d", os.Getpid(), s.deps.Now().UnixMilli())
	acquired, err := s.deps.AcquireSweepLock(ctx, SweepKey, owner, s.cfg.SweepLock)
	if err != nil {
		return 0, err
	}
	if !acquired {
		return 0, nil
	}

	var enqueued int64
	var workErr error
	users, err := s.deps.FindSweepUsers(ctx)
	if err != nil {
		workErr = err
	} else {
		for _, user := range users {
			for _, channelID := range TwitchChannels(user.Accounts) {
				now := s.deps.Now()
				result, err := s.deps.EnqueueBackfill(ctx, usage.BackfillEnqueueInput{
					ChannelID:     channelID,
					CustomerID:    user.CustomerID,
					PlanTier:      user.PlanTier,
					Reason:        reason,
					Now:           &now,
					DedupeSeconds: s.cfg.DedupeSeconds,
				})
				if err != nil {
					workErr = err
					break
				}
				if result.Enqueued {
					enqueued++
				}
			}
			if workErr != nil {
				break
			}
		}
		if workErr == nil {
			_ = s.deps.Log(ctx, platform.LogLevelInfo, "AI usage backfill sweep queued", map[string]any{
				"reason": reason,
				"users":  len(users),
				"jobs":   enqueued,
			}, platform.LogOptions{Destination: platform.LogDestinationConsole})
		}
	}

	releaseCtx, cancel := context.WithTimeout(context.Background(), CleanupTimeout)
	defer cancel()
	releaseErr := s.deps.ReleaseSweepLock(releaseCtx, SweepKey, owner)
	if releaseErr != nil {
		return enqueued, releaseErr
	}
	if workErr != nil {
		return enqueued, workErr
	}
	return enqueued, nil
}
