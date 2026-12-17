package duels

import (
	"context"
	"errors"
	"time"

	"dimacron/internal/doc"
	"dimacron/internal/platform"
	"dimacron/internal/widgetfeed"
)

// ChannelStore is the narrow MongoDB boundary completion needs.
type ChannelStore interface {
	FindDueChannelIDs(ctx context.Context, nowMs int64) ([]string, error)
	ClaimDueChannel(ctx context.Context, channelID string, nowMs, leaseUntilMs int64) (*DuelDocument, error)
	ClearChallenge(ctx context.Context, channelID, challengeID string) error
	ClearDueAt(ctx context.Context, channelID string) error
	SetPhraseIndex(ctx context.Context, channelID, runID string, phraseIndex, dueAtMs int64) error
	ClaimAnnouncement(ctx context.Context, channelID, runID string) (bool, error)
	ClaimTimeout(ctx context.Context, channelID, runID string) (bool, error)
	ReportRunField(ctx context.Context, channelID, runID, field, message string) error
	RecordResult(ctx context.Context, channelID string, run DuelRun) error
	CompleteRun(ctx context.Context, channelID, runID string, completedAtMs int64, tracked bool) (bool, error)
	ReleaseChannelLease(ctx context.Context, channelID string) error
	EnsureDuel(ctx context.Context, channelID string) (*DuelDocument, error)

	FindDueRestores(ctx context.Context, dueAtLteMs, leaseUntilLteMs int64) ([]Restore, error)
	ClaimRestore(ctx context.Context, restoreID string, nowMs, leaseUntilMs int64) (bool, error)
	InsertRestore(ctx context.Context, restore Restore) error
	UpdateRestoreDue(ctx context.Context, restoreID string, dueAtMs int64) error
	RescheduleRestore(ctx context.Context, restoreID string, dueAtMs, leaseUntilMs int64) error
	DeleteRestore(ctx context.Context, restoreID string) error
}

// Twitch is the narrow Twitch provider boundary used by completion.
type Twitch interface {
	GetUserByLogin(ctx context.Context, login string) UserResponse
	GetChannelModerators(ctx context.Context, channelID string, userIDs []string) ModeratorsResponse
	Ban(ctx context.Context, channelID, userID string, durationSeconds int64, reason string) OperationResponse
	RemoveModerator(ctx context.Context, channelID, userID string) OperationResponse
	AddModerator(ctx context.Context, channelID, userID string) OperationResponse
}

// ChatSender sends plain system announcements into a channel's chat.
type ChatSender interface {
	SendChat(ctx context.Context, channelID, message string) ChatResponse
}

// EditorChecker reads the channel editor role cache.
type EditorChecker interface {
	IsEditorLogin(ctx context.Context, channelID, login string) (bool, error)
}

// WidgetPublisher receives the single `ended` widget event per completed run.
type WidgetPublisher interface {
	PublishDuel(channel string, event widgetfeed.DuelEvent)
}

// Clock is the wall-clock dependency used for deadlines and report writes.
type Clock interface {
	Now() time.Time
}

// CompletionService ports settleDuels() and its timeout/report/restore helpers.
type CompletionService struct {
	store   ChannelStore
	twitch  Twitch
	chat    ChatSender
	editor  EditorChecker
	widgets WidgetPublisher
	clock   Clock
	logger  platform.Logger
	worker  string
}

// NewCompletionService builds the duel completion service over local
// interfaces. clock defaults to the real clock when nil.
func NewCompletionService(
	store ChannelStore,
	twitch Twitch,
	chat ChatSender,
	editor EditorChecker,
	widgets WidgetPublisher,
	clock Clock,
	logger platform.Logger,
) *CompletionService {
	if clock == nil {
		clock = realClock{}
	}
	return &CompletionService{
		store:   store,
		twitch:  twitch,
		chat:    chat,
		editor:  editor,
		widgets: widgets,
		clock:   clock,
		logger:  logger,
		worker:  "duel",
	}
}

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }

func (s *CompletionService) nowMs() int64 {
	if s == nil || s.clock == nil {
		return time.Now().UnixMilli()
	}
	return s.clock.Now().UnixMilli()
}

func (s *CompletionService) log(ctx context.Context, level, message string, fields map[string]any, channelID string) {
	if s == nil || s.logger == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if fields == nil {
		fields = map[string]any{}
	}
	_ = s.logger.Log(ctx, level, s.worker, message, fields, platform.LogOptions{
		Destination: platform.LogDestinationBoth,
		ChannelID:   channelID,
	})
}

// Settle runs one bounded pass over due channels and moderator restores,
// mirroring settleDuels(). Fatal storage errors are returned so the worker
// exits for the supervisor to restart it.
func (s *CompletionService) Settle(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if s == nil || s.store == nil {
		return errors.New("duel completion store is not configured")
	}
	now := s.nowMs()
	ids, err := s.store.FindDueChannelIDs(ctx, now)
	if err != nil {
		return err
	}
	for _, channelID := range ids {
		doc, err := s.store.ClaimDueChannel(ctx, channelID, now, now+ChannelLeaseMs)
		if err != nil {
			return err
		}
		if doc == nil {
			continue
		}
		if err := s.settleClaimedChannel(ctx, doc, now); err != nil {
			return err
		}
	}
	return s.settleRestores(ctx)
}

func (s *CompletionService) settleClaimedChannel(ctx context.Context, doc *DuelDocument, now int64) (err error) {
	defer func() {
		releaseErr := s.store.ReleaseChannelLease(ctx, doc.ID)
		if releaseErr != nil {
			err = releaseErr
		}
	}()

	if doc.Challenge != nil && doc.Challenge.ExpiresAt <= now {
		return s.store.ClearChallenge(ctx, doc.ID, doc.Challenge.ID)
	}
	run := doc.Run
	if run == nil || run.IsCompleted() {
		return s.store.ClearDueAt(ctx, doc.ID)
	}
	if now < run.EndsAt {
		if run.PhraseIndex >= 0 && run.PhraseIndex < int64(len(run.Phrases)) {
			phrase := run.Phrases[run.PhraseIndex]
			if phrase.At <= now {
				// Claim before the external call; a response loss must not replay chatter.
				run.PhraseIndex++
				if err := s.store.SetPhraseIndex(ctx, doc.ID, run.ID, run.PhraseIndex, NextDeadline(run)); err != nil {
					return err
				}
				response := s.chat.SendChat(ctx, doc.ID, phrase.Text)
				if response.Error {
					if err := s.report(ctx, doc.ID, run, "announcementError", response.Message); err != nil {
						return err
					}
				}
			}
		}
		return nil
	}

	if !run.AnnouncementAttempted {
		claimed, err := s.store.ClaimAnnouncement(ctx, doc.ID, run.ID)
		if err != nil {
			return err
		}
		if claimed {
			response := s.chat.SendChat(ctx, doc.ID, WinnerMessage(run))
			if response.Error {
				if err := s.report(ctx, doc.ID, run, "announcementError", response.Message); err != nil {
					return err
				}
			}
		}
	}

	if !run.TimeoutAttempted {
		claimed, err := s.store.ClaimTimeout(ctx, doc.ID, run.ID)
		if err != nil {
			return err
		}
		if claimed {
			if timeoutErr := s.timeoutLoser(ctx, doc.ID, run); timeoutErr != nil {
				if err := s.report(ctx, doc.ID, run, "timeoutError", timeoutErr.Error()); err != nil {
					return err
				}
			}
		}
	}

	// Only overlay fights under the default rules feed the leaderboard and
	// rivalries (keyed by run ID, so a retry never double counts). A failure
	// leaves the run open and retries next tick.
	tracked := run.TrackedResult()
	if tracked {
		if recordErr := s.store.RecordResult(ctx, doc.ID, *run); recordErr != nil {
			s.log(ctx, platform.LogLevelError, "duel-record-result", map[string]any{
				"function": "duel-record-result",
				"runId":    run.ID,
				"error":    recordErr.Error(),
			}, doc.ID)
			return nil
		}
	}

	// Accepted effects survive lost OBS/bot connections. Attempts are receipted
	// before sending: no automatic duplicate timeout/announcement after a crash.
	completed, err := s.store.CompleteRun(ctx, doc.ID, run.ID, s.nowMs(), tracked)
	if err != nil {
		return err
	}
	if completed && s.widgets != nil {
		s.widgets.PublishDuel(doc.ID, widgetfeed.DuelEvent{
			ID:         run.ID,
			Phase:      "ended",
			Challenger: run.Challenger,
			Opponent:   run.Opponent,
			Mode:       run.Mode,
			Winner:     WinnerLogin(run),
			Loser:      LoserLogin(run),
			EndsAt:     run.EndsAt,
		})
	}
	return nil
}

func (s *CompletionService) timeoutLoser(ctx context.Context, channelID string, run *DuelRun) error {
	// Turning timeouts off takes effect immediately, including an accepted battle.
	document, err := s.store.EnsureDuel(ctx, channelID)
	if err != nil {
		return err
	}
	if document == nil {
		return errors.New("duel document missing")
	}
	if !document.Settings.TimeoutEnabled || !run.TimeoutEnabled {
		return nil
	}
	// The enraged streamer is the channel owner and is never timed out.
	if run.Enraged != "" && run.Enraged != run.Winner {
		return nil
	}
	login := LoserLogin(run)
	// Editors may duel but, like the streamer, are never timed out.
	isEditor, err := s.editor.IsEditorLogin(ctx, channelID, login)
	if err != nil {
		return err
	}
	if isEditor {
		return nil
	}
	userResponse := s.twitch.GetUserByLogin(ctx, login)
	if userResponse.Error || userResponse.User == nil {
		return errors.New(userResponse.Message)
	}
	user := userResponse.User
	if user.ID == channelID || user.ID == TwitchBotAccountID {
		return nil
	}
	moderators := s.twitch.GetChannelModerators(ctx, channelID, []string{user.ID})
	if moderators.Error {
		return errors.New(moderators.Message)
	}
	isModerator := false
	for _, moderator := range moderators.Data {
		if moderator.UserID == user.ID {
			isModerator = true
			break
		}
	}
	if isModerator {
		// Persist restoration BEFORE removing the role, so a worker restart
		// cannot permanently demote a losing moderator. Restore after the
		// chosen timeout.
		restore := Restore{
			ID:         run.ID,
			Channel:    channelID,
			UserID:     user.ID,
			DueAt:      s.nowMs() + run.TimeoutSeconds*1000 + RestoreBeforeTimeoutMs,
			LeaseUntil: 0,
		}
		if err := s.store.InsertRestore(ctx, restore); err != nil {
			return err
		}
		removeCtx, cancel := context.WithTimeout(ctx, ProviderTimeoutMs*time.Millisecond)
		removed := s.twitch.RemoveModerator(removeCtx, channelID, user.ID)
		cancel()
		if removed.Error {
			if err := s.store.UpdateRestoreDue(ctx, run.ID, s.nowMs()); err != nil {
				return err
			}
			return errors.New(removed.Message)
		}
	}
	// Recheck the switch after provider lookups/demotion, before the actual timeout.
	reloaded, err := s.store.EnsureDuel(ctx, channelID)
	if err != nil {
		return err
	}
	if !reloaded.Settings.TimeoutEnabled {
		if isModerator {
			if err := s.store.UpdateRestoreDue(ctx, run.ID, s.nowMs()); err != nil {
				return err
			}
		}
		return nil
	}
	banCtx, cancel := context.WithTimeout(ctx, ProviderTimeoutMs*time.Millisecond)
	result := s.twitch.Ban(banCtx, channelID, user.ID, run.TimeoutSeconds, "Duel")
	cancel()
	if result.Error {
		if isModerator {
			if err := s.store.UpdateRestoreDue(ctx, run.ID, s.nowMs()); err != nil {
				return err
			}
		}
		return errors.New(result.Message)
	}
	if isModerator {
		if err := s.store.UpdateRestoreDue(ctx, run.ID, s.nowMs()+run.TimeoutSeconds*1000+RestoreAfterTimeoutMs); err != nil {
			return err
		}
	}
	return nil
}

func (s *CompletionService) report(ctx context.Context, channelID string, run *DuelRun, field, message string) error {
	stored := doc.LimitRunes(message, MaxReportedErrorRunes)
	if err := s.store.ReportRunField(ctx, channelID, run.ID, field, stored); err != nil {
		return err
	}
	s.log(ctx, platform.LogLevelError, "duel-completion", map[string]any{
		"function": "duel-completion",
		"runId":    run.ID,
		"field":    field,
		"error":    message,
	}, channelID)
	return nil
}

func (s *CompletionService) settleRestores(ctx context.Context) error {
	now := s.nowMs()
	restores, err := s.store.FindDueRestores(ctx, now, now)
	if err != nil {
		return err
	}
	for _, row := range restores {
		claimNow := s.nowMs()
		claimed, err := s.store.ClaimRestore(ctx, row.ID, claimNow, claimNow+ChannelLeaseMs)
		if err != nil {
			return err
		}
		if !claimed {
			continue
		}
		if err := s.restoreModerator(ctx, row); err != nil {
			retryNow := s.nowMs()
			if updateErr := s.store.RescheduleRestore(ctx, row.ID, retryNow+RestoreRetryMs, 0); updateErr != nil {
				return updateErr
			}
			s.log(ctx, platform.LogLevelError, "duel-restore-moderator", map[string]any{
				"function": "duel-restore-moderator",
				"userId":   row.UserID,
				"error":    err.Error(),
			}, row.Channel)
		}
	}
	return nil
}

func (s *CompletionService) restoreModerator(ctx context.Context, row Restore) error {
	moderators := s.twitch.GetChannelModerators(ctx, row.Channel, []string{row.UserID})
	if moderators.Error {
		return errors.New(moderators.Message)
	}
	for _, moderator := range moderators.Data {
		if moderator.UserID == row.UserID {
			return s.store.DeleteRestore(ctx, row.ID)
		}
	}
	result := s.twitch.AddModerator(ctx, row.Channel, row.UserID)
	if result.Error {
		return errors.New(result.Message)
	}
	return s.store.DeleteRestore(ctx, row.ID)
}
