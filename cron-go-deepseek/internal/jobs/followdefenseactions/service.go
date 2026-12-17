package followdefenseactions

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"dimacron/internal/defense"
	"dimacron/internal/doc"
)

// ExecutorControl is the claimed @executor control document.
type ExecutorControl struct {
	RatePerSecond float64
	SuccessStreak int
	LockedUntil   time.Time
	LeaseToken    string
}

// ChannelControl is one due per-channel control document.
type ChannelControl struct {
	ID            string
	RatePerSecond float64
	SuccessStreak int
}

// OutcomeUpdate is the durable write for one executed action.
type OutcomeUpdate struct {
	Status        string
	Failures      int
	NextAttemptAt time.Time
	LastStatus    int
	LastMessage   string
	CompletedAt   *time.Time
	AuditPending  bool
}

// Dependencies are the bounded store and Twitch decisions the service needs.
type Dependencies interface {
	Now() time.Time
	RetainControl(ctx context.Context, channelID string, expiresAt time.Time) error
	ClaimExecutor(ctx context.Context, now time.Time, token string, leaseUntil time.Time) (ExecutorControl, bool, error)
	ReleaseExecutor(ctx context.Context, token string, now time.Time) error
	ExpireActions(ctx context.Context, now time.Time) error
	ListDueChannels(ctx context.Context, now time.Time, limit int) ([]ChannelControl, error)
	ClaimAction(ctx context.Context, channelID string, now time.Time, token string, leaseUntil time.Time) (*defense.ActionDocument, error)
	MarkChannelServed(ctx context.Context, channelID string, now time.Time, delayMs int64) error
	Settings(ctx context.Context, channelID string) (*defense.ActionSettings, error)
	CancelledThrough(ctx context.Context, channelID string) (int64, error)
	RaidFollowerExists(ctx context.Context, channelID, sessionID, userID string) (bool, error)
	RaidRequestActive(ctx context.Context, requestID string, authorizedAt time.Time) (bool, error)
	FindRaidSession(ctx context.Context, channelID string, atMs int64, now time.Time) (bool, error)
	ReserveExecutor(ctx context.Context, token string, now time.Time, nextAllowedAt time.Time) (bool, error)
	SaveGlobalPacing(ctx context.Context, token string, pacing defense.ActionPacingResult, now time.Time, nextAllowedAt time.Time) (bool, error)
	SaveChannelPacing(ctx context.Context, channelID string, pacing defense.ActionPacingResult, nextAllowedAt time.Time) error
	CancelClaimedAction(ctx context.Context, action *defense.ActionDocument, token, status string, now time.Time) error
	SaveOutcome(ctx context.Context, action *defense.ActionDocument, token string, update OutcomeUpdate, now time.Time) (bool, error)
	Execute(ctx context.Context, action *defense.ActionDocument) (defense.ActionBanResponse, error)
	RecordModerationApplied(ctx context.Context, action *defense.ActionDocument, occurredAt time.Time)
	ReconcileLogs(ctx context.Context, now time.Time) error
}

// PassResult is one bounded worker tick.
type PassResult struct {
	Busy bool
}

// Service contains the locked executor, moderation policy and pacing decisions.
type Service struct {
	deps        Dependencies
	nextPollMs  int64
	nextAuditAt int64
}

func NewService(deps Dependencies) *Service {
	return &Service{deps: deps, nextPollMs: defaultPoll.Milliseconds()}
}

// PollDelay is followDefenseActionPollDelay(): 50 ms when no executor lease
// was available, otherwise the pacing loop's 250 ms idle delay.
func (s *Service) PollDelay() time.Duration {
	return time.Duration(s.nextPollMs) * time.Millisecond
}

// Pass runs one executor tick and, when due, reconciles pending action audit
// logs. A tick error skips reconciliation and leaves nextAuditAt unchanged.
func (s *Service) Pass(ctx context.Context) (PassResult, error) {
	busy, err := s.Process(ctx)
	if err != nil {
		return PassResult{Busy: false}, err
	}
	if s.deps.Now().UnixMilli() >= s.nextAuditAt {
		now := s.deps.Now()
		if err := s.deps.ReconcileLogs(ctx, now); err != nil {
			return PassResult{Busy: busy}, err
		}
		s.nextAuditAt = s.deps.Now().UnixMilli() + auditPeriod.Milliseconds()
	}
	return PassResult{Busy: busy}, nil
}

// Process claims the global executor lease and processes at most one action.
func (s *Service) Process(ctx context.Context) (busy bool, err error) {
	s.nextPollMs = defaultPoll.Milliseconds()
	now := s.deps.Now()
	if err = s.deps.RetainControl(ctx, defense.ActionExecutorID, defense.ActionEpoch()); err != nil {
		return false, err
	}
	token, err := defense.NewActionToken()
	if err != nil {
		return false, err
	}
	leaseUntil := now.Add(time.Duration(defense.ActionLeaseMs) * time.Millisecond)
	executor, ok, err := s.deps.ClaimExecutor(ctx, now, token, leaseUntil)
	if err != nil {
		return false, err
	}
	if !ok {
		s.nextPollMs = fastPoll.Milliseconds()
		return false, nil
	}
	defer func() {
		releaseCtx := ctx
		if ctx != nil && ctx.Err() != nil {
			var cancel context.CancelFunc
			releaseCtx, cancel = context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			defer cancel()
		}
		if releaseErr := s.deps.ReleaseExecutor(releaseCtx, token, s.deps.Now()); releaseErr != nil {
			busy = false
			err = releaseErr
		}
	}()
	actionLockedUntil := executor.LockedUntil
	if actionLockedUntil.IsZero() {
		actionLockedUntil = leaseUntil
	}

	if err = s.deps.ExpireActions(ctx, now); err != nil {
		return false, err
	}
	channels, err := s.deps.ListDueChannels(ctx, now, 25)
	if err != nil {
		return false, err
	}
	for _, channel := range channels {
		if ctx != nil {
			if err := ctx.Err(); err != nil {
				return false, err
			}
		}
		claimAt := s.deps.Now()
		action, claimErr := s.deps.ClaimAction(ctx, channel.ID, claimAt, token, actionLockedUntil)
		if claimErr != nil {
			return false, claimErr
		}
		servedAt := s.deps.Now()
		delayMs := int64(5000)
		if action != nil {
			rate := defense.ActionCurrentRate(defense.ActionPacingState{RatePerSecond: channel.RatePerSecond})
			delayMs = actionCeilInterval(rate)
		}
		if err = s.deps.MarkChannelServed(ctx, channel.ID, servedAt, delayMs); err != nil {
			return false, err
		}
		if action == nil {
			continue
		}

		settings, settingsErr := s.deps.Settings(ctx, action.ChannelID)
		if settingsErr != nil {
			return false, settingsErr
		}
		cancelled := action.Kind == defense.ActionKindBan && action.Mode == "protection" &&
			action.Authorization != defense.ActionAuthorizationManual
		if !cancelled {
			cancelledThrough, cancelErr := s.deps.CancelledThrough(ctx, action.ChannelID)
			if cancelErr != nil {
				return false, cancelErr
			}
			if action.AuthorizedAt.UnixMilli() <= cancelledThrough {
				cancelled = true
			}
		}
		if !cancelled && actionSettingsDisable(settings, action.Mode) {
			cancelled = true
		}
		if !cancelled && action.Kind == defense.ActionKindBan {
			if action.RaidSessionID != "" {
				exists, raidErr := s.deps.RaidFollowerExists(ctx, action.ChannelID, action.RaidSessionID, action.FollowerID)
				if raidErr != nil {
					return false, raidErr
				}
				if !exists {
					cancelled = true
				} else {
					active, requestErr := s.deps.RaidRequestActive(ctx, action.RaidRequestID, action.AuthorizedAt)
					if requestErr != nil {
						return false, requestErr
					}
					if !active {
						cancelled = true
					}
				}
			} else if action.Authorization != defense.ActionAuthorizationManual && action.FollowedAt != nil {
				found, raidErr := s.deps.FindRaidSession(ctx, action.ChannelID, action.FollowedAt.UnixMilli(), s.deps.Now())
				if raidErr != nil {
					return false, raidErr
				}
				cancelled = found
			}
		}
		if cancelled || action.ExpiresAt.UnixMilli() <= s.deps.Now().UnixMilli() {
			status := defense.ActionStatusExpired
			if cancelled {
				status = defense.ActionStatusCancelled
			}
			if err = s.deps.CancelClaimedAction(ctx, action, token, status, s.deps.Now()); err != nil {
				return false, err
			}
			return true, nil
		}

		// Persist the pacing reservation before external effects; crashes cannot
		// reset the limiter.
		requestStartedAt := s.deps.Now()
		executorRate := defense.ActionCurrentRate(defense.ActionPacingState{RatePerSecond: executor.RatePerSecond})
		nextAllowed := requestStartedAt.Add(time.Duration(actionCeilInterval(executorRate)) * time.Millisecond)
		reserved, reserveErr := s.deps.ReserveExecutor(ctx, token, requestStartedAt, nextAllowed)
		if reserveErr != nil {
			return false, reserveErr
		}
		if !reserved {
			return false, errors.New("Follow defense executor lease lost")
		}

		result := s.executeSafely(ctx, action)
		requestCompletedAt := s.deps.Now()
		outcome := defense.ActionDefenseOutcome(result, action.Failures, requestCompletedAt.UnixMilli())
		adaptiveNow := s.deps.Now().UnixMilli()
		globalPacing := defense.ActionAdaptivePacing(defense.ActionPacingState{
			RatePerSecond: executor.RatePerSecond, SuccessStreak: executor.SuccessStreak,
		}, result, adaptiveNow, "global")
		channelPacing := defense.ActionAdaptivePacing(defense.ActionPacingState{
			RatePerSecond: channel.RatePerSecond, SuccessStreak: channel.SuccessStreak,
		}, result, adaptiveNow, "channel")
		completedMs := float64(requestCompletedAt.UnixMilli())
		globalNext := math.Max(outcome.GlobalPause, completedMs+globalPacing.IntervalMs)
		paused, pauseErr := s.deps.SaveGlobalPacing(ctx, token, globalPacing, s.deps.Now(),
			defense.ActionTruncMSToTime(defense.ActionTruncMS(globalNext)))
		if pauseErr != nil {
			return false, pauseErr
		}
		if !paused {
			return false, errors.New("Follow defense executor lease lost after request")
		}
		channelNext := math.Max(outcome.ChannelPause, completedMs+channelPacing.IntervalMs)
		if err = s.deps.SaveChannelPacing(ctx, channel.ID, channelPacing,
			defense.ActionTruncMSToTime(defense.ActionTruncMS(channelNext))); err != nil {
			return false, err
		}
		saveNow := s.deps.Now()
		var completedAt *time.Time
		if outcome.Status != defense.ActionStatusPending {
			completed := saveNow
			completedAt = &completed
		}
		update := OutcomeUpdate{
			Status:        outcome.Status,
			Failures:      outcome.Failures,
			NextAttemptAt: defense.ActionTruncMSToTime(defense.ActionTruncMS(outcome.RetryAt)),
			LastStatus:    result.Status,
			LastMessage:   doc.LimitRunes(result.Message, 1000),
			CompletedAt:   completedAt,
			AuditPending:  action.Kind == defense.ActionKindBan,
		}
		saved, saveErr := s.deps.SaveOutcome(ctx, action, token, update, saveNow)
		if saveErr != nil {
			return false, saveErr
		}
		if !saved {
			return false, errors.New("Follow defense action lease lost after request")
		}
		// Growth: only a ban Twitch applied now (an already banned follower is
		// an error response and counts as done above, never here).
		if action.Kind == defense.ActionKindBan && !result.Error {
			s.deps.RecordModerationApplied(ctx, action, requestCompletedAt)
		}
		return true, nil
	}
	return false, nil
}

func (s *Service) executeSafely(ctx context.Context, action *defense.ActionDocument) (result defense.ActionBanResponse) {
	defer func() {
		if recovered := recover(); recovered != nil {
			result = defense.ActionBanResponse{Error: true, Message: fmt.Sprint(recovered)}
		}
	}()
	result, err := s.deps.Execute(ctx, action)
	if err != nil {
		return defense.ActionBanResponse{Error: true, Message: err.Error()}
	}
	return result
}

func actionSettingsDisable(settings *defense.ActionSettings, mode string) bool {
	if settings == nil {
		return false
	}
	if settings.Enabled != nil && !*settings.Enabled {
		return true
	}
	if mode == "attack" {
		return settings.AttackModeEnabled != nil && !*settings.AttackModeEnabled
	}
	return settings.ProtectionModeEnabled != nil && !*settings.ProtectionModeEnabled
}

func actionCeilInterval(rate float64) int64 {
	value := math.Ceil(1000 / rate)
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return 0
	}
	return int64(value)
}
