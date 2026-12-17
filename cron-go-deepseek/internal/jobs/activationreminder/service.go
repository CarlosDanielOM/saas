package activationreminder

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"dimacron/internal/doc"
	"dimacron/internal/platform"
	"dimacron/internal/wire"
)

const (
	releaseLockTimeout = 5 * time.Second
	updateTimeout      = 5 * time.Second
)

// Dependencies are the bounded store/email/clock operations one activation
// reminder sweep needs. Unit tests inject an in-memory fake.
type Dependencies interface {
	AcquireLock(ctx context.Context, token string, ttl time.Duration) (bool, error)
	ReleaseLock(ctx context.Context, token string) error
	FindUsers(ctx context.Context, cutoff time.Time, limit int64) ([]map[string]any, error)
	MarkReminderSent(ctx context.Context, id any, sentAt time.Time) error
	SendReminder(ctx context.Context, to, subject, html string) error
	SignActivationToken(ctx context.Context, userID, twitchLogin string) string
	ActivationBaseURL() string
	Now() time.Time
	Log(ctx context.Context, level, message string, fields map[string]any)
}

// SweepStats reports one bounded sweep's counts.
type SweepStats struct {
	Total   int
	Sent    int
	Failed  int
	Skipped int
}

// PassResult is the worker pass outcome.
type PassResult struct {
	Events int
	SweepStats
}

// Service contains scheduling, lock, consent/eligibility, template and send
// decisions over local interfaces.
type Service struct {
	deps      Dependencies
	cfg       Config
	firstPass bool
}

func NewService(deps Dependencies, cfg Config) *Service {
	if cfg.LockKey == "" {
		cfg.LockKey = defaultLockKey
	}
	if cfg.LockTTLSeconds < minLockTTLSeconds {
		cfg.LockTTLSeconds = minLockTTLSeconds
	}
	if cfg.ReminderDays < minReminderDays {
		cfg.ReminderDays = minReminderDays
	}
	if cfg.BatchSize < minBatchSize {
		cfg.BatchSize = minBatchSize
	}
	return &Service{deps: deps, cfg: cfg, firstPass: true}
}

// Pass runs one platform-loop tick. In scheduler mode with run-on-start off,
// the first tick only logs the next midnight schedule; --once always sweeps,
// matching the baseline RUN_ONCE branch before the RUN_ON_START check.
func (s *Service) Pass(ctx context.Context) (PassResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if s.firstPass {
		s.firstPass = false
		if !s.cfg.RunOnce && !s.cfg.RunOnStart {
			s.logScheduled(ctx)
			return PassResult{}, nil
		}
	}
	stats, err := s.RunSweep(ctx)
	if err != nil {
		return PassResult{SweepStats: stats}, err
	}
	if !s.cfg.RunOnce && ctx.Err() == nil {
		s.logScheduled(ctx)
	}
	return PassResult{Events: stats.Sent, SweepStats: stats}, nil
}

// Delay returns the wait until the next 00:00 UTC sweep.
func (s *Service) Delay() time.Duration {
	return delayToNextUTCMidnight(s.deps.Now())
}

func (s *Service) logScheduled(ctx context.Context) {
	now := s.deps.Now()
	delay := delayToNextUTCMidnight(now)
	s.deps.Log(ctx, "info", "Scheduled next activation reminder sweep", map[string]any{
		"delayMs":      delay.Milliseconds(),
		"nextRunAtUtc": wire.FormatISO(now.Add(delay)),
	})
}

func (s *Service) lockOwnerID() string {
	return fmt.Sprintf("%d-%d", os.Getpid(), s.deps.Now().UnixMilli())
}

// RunSweep acquires the worker lock, runs one sweep, and always releases the
// lock with an independent bounded context so shutdown cannot strand it.
func (s *Service) RunSweep(ctx context.Context) (stats SweepStats, err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	token := s.lockOwnerID()
	ttl := time.Duration(s.cfg.LockTTLSeconds) * time.Second
	acquired, err := s.deps.AcquireLock(ctx, token, ttl)
	if err != nil {
		return SweepStats{}, err
	}
	if !acquired {
		s.deps.Log(ctx, "warn", "Another activation-reminder worker is active. Skipping this run.", nil)
		return SweepStats{}, nil
	}
	defer func() {
		releaseCtx, cancel := platform.CleanupContext(ctx, releaseLockTimeout)
		defer cancel()
		if releaseErr := s.deps.ReleaseLock(releaseCtx, token); releaseErr != nil && err == nil {
			err = releaseErr
		}
	}()
	return s.sweepLocked(ctx), nil
}

func (s *Service) sweepLocked(ctx context.Context) SweepStats {
	startedAt := s.deps.Now()
	cutoff := startedAt.AddDate(0, 0, -int(s.cfg.ReminderDays))

	s.deps.Log(ctx, "info", "Starting activation reminder sweep", map[string]any{
		"reminderDays": s.cfg.ReminderDays,
		"cutoffDate":   wire.FormatISO(cutoff),
	})

	users, err := s.deps.FindUsers(ctx, cutoff, s.cfg.BatchSize)
	if err != nil {
		if ctx.Err() != nil {
			return SweepStats{}
		}
		s.deps.Log(ctx, "error", "Unexpected error during activation reminder sweep", map[string]any{
			"error":      err.Error(),
			"durationMs": s.deps.Now().Sub(startedAt).Milliseconds(),
		})
		return SweepStats{}
	}

	if len(users) == 0 {
		s.deps.Log(ctx, "info", "No users found needing activation reminder", nil)
		return SweepStats{}
	}

	s.deps.Log(ctx, "info", "Found users needing activation reminder", map[string]any{
		"count": len(users),
	})

	stats := SweepStats{Total: len(users)}
userLoop:
	for _, user := range users {
		if ctx.Err() != nil {
			break
		}
		switch s.processUser(ctx, user) {
		case userOutcomeSent:
			stats.Sent++
		case userOutcomeFailed:
			stats.Failed++
		case userOutcomeSkipped:
			stats.Skipped++
		case userOutcomeStopped:
			break userLoop
		}
	}

	durationMs := s.deps.Now().Sub(startedAt).Milliseconds()
	s.deps.Log(ctx, "info", "Activation reminder sweep completed", map[string]any{
		"total":      len(users),
		"sent":       stats.Sent,
		"failed":     stats.Failed,
		"skipped":    stats.Skipped,
		"durationMs": durationMs,
	})
	return stats
}

type userOutcome int

const (
	userOutcomeSent userOutcome = iota
	userOutcomeFailed
	userOutcomeSkipped
	userOutcomeStopped
)

func (s *Service) processUser(ctx context.Context, user map[string]any) userOutcome {
	userID := jsToString(doc.Get(user, "_id"))
	inactiveAccount := firstInactiveAccount(user)

	streamerName := pickString("Streamer",
		accountField(inactiveAccount, "name"),
		doc.Get(user, "name"),
	)
	emailAddress := pickString("",
		doc.Get(user, "email"),
		accountField(inactiveAccount, "email"),
	)
	if emailAddress == "" {
		s.deps.Log(ctx, "warn", "Skipping user with no email", map[string]any{
			"userId": userID,
		})
		return userOutcomeSkipped
	}

	twitchLogin := pickString("",
		accountField(inactiveAccount, "name"),
		doc.Get(user, "name"),
	)
	token := s.deps.SignActivationToken(ctx, userID, twitchLogin)
	activationLink := s.deps.ActivationBaseURL() + "?token=" + wire.EncodeURIComponent(token)
	language := userLanguage(user)
	subject := activationReminderSubject(language)
	html := renderActivationReminder(streamerName, activationLink, language, "")

	if err := s.deps.SendReminder(ctx, emailAddress, subject, html); err != nil {
		if ctx.Err() != nil {
			return userOutcomeStopped
		}
		s.deps.Log(ctx, "warn", "Failed to send activation reminder email", map[string]any{
			"userId": userID,
			"email":  emailAddress,
			"error":  err.Error(),
		})
		return userOutcomeFailed
	}

	sentAt := s.deps.Now()
	updateCtx := ctx
	var cancel context.CancelFunc
	if ctx.Err() != nil {
		updateCtx, cancel = context.WithTimeout(context.WithoutCancel(ctx), updateTimeout)
		defer cancel()
	}
	if err := s.deps.MarkReminderSent(updateCtx, doc.Get(user, "_id"), sentAt); err != nil {
		if ctx.Err() != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
			return userOutcomeStopped
		}
		s.deps.Log(ctx, "error", "Error sending activation reminder", map[string]any{
			"userId": userID,
			"error":  err.Error(),
		})
		return userOutcomeFailed
	}

	s.deps.Log(ctx, "info", "Sent activation reminder email", map[string]any{
		"userId": userID,
		"email":  emailAddress,
	})
	return userOutcomeSent
}
