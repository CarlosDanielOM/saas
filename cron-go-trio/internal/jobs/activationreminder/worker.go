package activationreminder

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/email"
)

const (
	workerLabel    = "activation_reminder"
	releaseTimeout = 3 * time.Second
)

var (
	errSweepPartial = errors.New("activation reminder sweep partial failure")
	errLockLost     = errors.New("activation reminder lock lost")
)

// Sender abstracts email delivery and URL/From configuration for offline tests.
type Sender interface {
	From() string
	EmailAuthBaseURL() string
	Send(ctx context.Context, msg email.Message) (email.SendResult, error)
}

// SweepStats summarizes a single activation-reminder sweep.
type SweepStats struct {
	LockedOut bool
	Total     int
	Sent      int
	Failed    int
	Skipped   int
}

// Sweeper runs bounded activation-reminder sweeps with Redis lock coordination.
type Sweeper struct {
	env    *core.Env
	cfg    Config
	locker Locker
	store  UserStore
	sender Sender
}

// NewSweeper constructs a Sweeper with explicit dependencies.
func NewSweeper(env *core.Env, cfg Config, locker Locker, store UserStore, sender Sender) *Sweeper {
	return &Sweeper{
		env:    env,
		cfg:    cfg,
		locker: locker,
		store:  store,
		sender: sender,
	}
}

// Run executes the activation-reminder worker lifecycle (dry-run, --once, or UTC midnight scheduler).
func Run(ctx context.Context, env *core.Env) error {
	cfg := LoadConfig(env)
	if cfg.DryRun {
		out := env.Stdout
		if out == nil {
			out = io.Discard
		}
		_, err := fmt.Fprintln(out, DryRunJSON(env, cfg))
		return err
	}

	redisClient, err := env.Redis.Client(ctx, "ActivationReminderWorker")
	if err != nil {
		logError(env, "Failed to bootstrap activation reminder worker", core.Fields{
			"worker": workerLabel,
			"step":   "redis_connect",
		})
		return err
	}
	db, err := env.Mongo.Database(ctx, "ActivationReminderWorker")
	if err != nil {
		logError(env, "Failed to bootstrap activation reminder worker", core.Fields{
			"worker": workerLabel,
			"step":   "mongo_connect",
		})
		return err
	}

	sweeper := NewSweeper(env, cfg, newRedisLocker(redisClient), newMongoUserStore(db), email.New(env))
	return runLoop(ctx, env, cfg, sweeper)
}

func runLoop(ctx context.Context, env *core.Env, cfg Config, sweeper *Sweeper) error {
	mode := "scheduler"
	if cfg.RunOnce {
		mode = "once"
	}
	logInfo(env, "Activation reminder worker initialized", core.Fields{
		"worker":       workerLabel,
		"mode":         mode,
		"runOnStart":   cfg.RunOnStart,
		"reminderDays": cfg.ReminderDays,
		"batchSize":    cfg.BatchSize,
	})

	if cfg.RunOnce {
		_, err := sweeper.Sweep(ctx)
		return err
	}

	if cfg.RunOnStart {
		_, _ = sweeper.Sweep(ctx)
		if ctx.Err() != nil {
			logInfo(env, "Shutting down activation reminder worker", core.Fields{
				"worker": workerLabel,
			})
			return nil
		}
	}

	for {
		now := env.Clock.Now().UTC()
		delay := DelayToNextUTCMidnight(now)
		logInfo(env, "Scheduled next activation reminder sweep", core.Fields{
			"worker":  workerLabel,
			"delayMs": delay.Milliseconds(),
		})
		if err := env.Clock.Sleep(ctx, delay); err != nil {
			logInfo(env, "Shutting down activation reminder worker", core.Fields{
				"worker": workerLabel,
			})
			return nil
		}
		_, _ = sweeper.Sweep(ctx)
		if ctx.Err() != nil {
			logInfo(env, "Shutting down activation reminder worker", core.Fields{
				"worker": workerLabel,
			})
			return nil
		}
	}
}

// Sweep acquires the Redis lock, queries eligible inactive users, sends
// localized HTML/text emails with signed 1-hour JWT links, and marks sent users.
func (s *Sweeper) Sweep(ctx context.Context) (SweepStats, error) {
	endPass := core.BeginWorkerPass(s.env)
	startedAt := s.env.Clock.Now().UTC()
	lockOwner := fmt.Sprintf("%d-%d", os.Getpid(), startedAt.UnixMilli())

	acquired, err := s.locker.Acquire(ctx, s.cfg.LockKey, lockOwner, s.cfg.LockTTL)
	if err != nil {
		endPass(0, err)
		logError(s.env, "Unexpected error during activation reminder sweep", core.Fields{
			"worker":     workerLabel,
			"step":       "acquire_lock",
			"durationMs": s.env.Clock.Now().UTC().Sub(startedAt).Milliseconds(),
		})
		return SweepStats{}, err
	}
	if !acquired {
		endPass(0, nil)
		logWarn(s.env, "Another activation-reminder worker is active. Skipping this run.", core.Fields{
			"worker": workerLabel,
		})
		return SweepStats{LockedOut: true}, nil
	}

	defer func() {
		releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), releaseTimeout)
		defer cancel()
		if relErr := s.locker.Release(releaseCtx, s.cfg.LockKey, lockOwner); relErr != nil {
			logWarn(s.env, "Failed to release activation reminder lock", core.Fields{
				"worker": workerLabel,
				"step":   "release_lock",
			})
		}
	}()

	cutoff := startedAt.AddDate(0, 0, -s.cfg.ReminderDays)
	logInfo(s.env, "Starting activation reminder sweep", core.Fields{
		"worker":       workerLabel,
		"reminderDays": s.cfg.ReminderDays,
	})

	users, err := s.store.FindEligibleUsers(ctx, cutoff, s.cfg.BatchSize)
	if err != nil {
		endPass(0, err)
		logError(s.env, "Unexpected error during activation reminder sweep", core.Fields{
			"worker":     workerLabel,
			"step":       "find_users",
			"durationMs": s.env.Clock.Now().UTC().Sub(startedAt).Milliseconds(),
		})
		return SweepStats{}, err
	}

	stats := SweepStats{Total: len(users)}
	if len(users) == 0 {
		endPass(0, nil)
		logInfo(s.env, "No users found needing activation reminder", core.Fields{
			"worker": workerLabel,
		})
		return stats, nil
	}

	logInfo(s.env, "Found users needing activation reminder", core.Fields{
		"worker": workerLabel,
		"count":  len(users),
	})

	lockLost := false
	for idx, user := range users {
		if ctx.Err() != nil {
			break
		}
		if idx > 0 && idx%lockRefreshEveryNUsers == 0 {
			owned, refErr := s.locker.Refresh(ctx, s.cfg.LockKey, lockOwner, s.cfg.LockTTL)
			if refErr != nil || !owned {
				lockLost = true
				logWarn(s.env, "Lost activation reminder lock during sweep; stopping batch", core.Fields{
					"worker": workerLabel,
					"step":   "refresh_lock",
				})
				break
			}
		}

		candidate, eligible, skipReason := EvaluateEligibility(user, cutoff)
		if !eligible {
			stats.Skipped++
			logWarn(s.env, "Skipping ineligible user for activation reminder", core.Fields{
				"worker": workerLabel,
				"reason": skipReason,
			})
			continue
		}

		var due time.Time
		if !user.CreatedAt.IsZero() {
			due = user.CreatedAt.AddDate(0, 0, s.cfg.ReminderDays)
		}
		endItem := core.BeginWorkerItem(s.env, due)

		now := s.env.Clock.Now().UTC()
		token, err := email.SignActivationToken(s.env, candidate.UserID, candidate.TwitchLogin, now)
		if err != nil {
			endItem(err)
			stats.Failed++
			logError(s.env, "Error signing activation reminder token", core.Fields{
				"worker": workerLabel,
				"step":   "sign_token",
			})
			continue
		}

		activationLink := s.sender.EmailAuthBaseURL() + "?token=" + url.QueryEscape(token)
		msg := email.RenderActivationReminder(s.sender.From(), candidate.Email, email.ActivationReminderParams{
			StreamerName:   candidate.StreamerName,
			ActivationLink: activationLink,
			Language:       candidate.Language,
		})

		if _, err := s.sender.Send(ctx, msg); err != nil {
			endItem(err)
			stats.Failed++
			logWarn(s.env, "Failed to send activation reminder email", core.Fields{
				"worker":   workerLabel,
				"provider": "resend",
				"step":     "send_email",
			})
			continue
		}

		if err := s.store.MarkReminderSent(ctx, candidate.RawID, s.env.Clock.Now().UTC()); err != nil {
			endItem(err)
			stats.Failed++
			logError(s.env, "Error marking activation reminder as sent", core.Fields{
				"worker": workerLabel,
				"step":   "mark_sent",
			})
			continue
		}

		endItem(nil)
		stats.Sent++
		logInfo(s.env, "Sent activation reminder email", core.Fields{
			"worker": workerLabel,
		})
	}

	switch {
	case lockLost:
		endPass(0, errLockLost)
	case stats.Failed > 0:
		endPass(0, errSweepPartial)
	default:
		endPass(stats.Sent, nil)
	}

	logInfo(s.env, "Activation reminder sweep completed", core.Fields{
		"worker":     workerLabel,
		"total":      stats.Total,
		"sent":       stats.Sent,
		"failed":     stats.Failed,
		"skipped":    stats.Skipped,
		"durationMs": s.env.Clock.Now().UTC().Sub(startedAt).Milliseconds(),
	})

	return stats, nil
}

func logInfo(env *core.Env, msg string, fields core.Fields) {
	if env != nil && env.Log != nil {
		env.Log.Info(msg, fields)
	}
}

func logWarn(env *core.Env, msg string, fields core.Fields) {
	if env != nil && env.Log != nil {
		env.Log.Warn(msg, fields)
	}
}

func logError(env *core.Env, msg string, fields core.Fields) {
	if env != nil && env.Log != nil {
		env.Log.Error(msg, fields)
	}
}
