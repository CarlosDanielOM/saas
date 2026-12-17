package streams

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"dimacron/internal/platform"
	"dimacron/internal/wire"
)

// enqueuePostStreamSummaryJob mirrors the TS helper (propagateErrors controls
// whether failures escape; otherwise they are logged).
func (s *Service) enqueuePostStreamSummaryJob(ctx context.Context, input SummaryEnqueueInput) error {
	queues := s.queues()
	var err error
	if queues == nil {
		err = errors.New("stream queues unavailable")
	} else {
		var result QueueResult
		result, err = queues.EnqueueStreamMemorySummary(ctx, input)
		if err == nil {
			dedupeToken := joinNonEmpty(":",
				"stream-memory-summary",
				wire.TrimSpace(input.ChannelID),
				wire.TrimSpace(input.SessionID),
				wire.TrimSpace(input.StreamID),
			)
			dedupeKey := result.DedupeKey
			if dedupeKey == "" {
				dedupeKey = platform.CronJobsDedupeKey(dedupeToken)
			}
			if !result.Enqueued && dedupeKey == "" {
				err = errors.New(result.Message)
			}
		}
	}
	if err == nil {
		return nil
	}
	if input.PropagateErrors {
		return err
	}
	fields := map[string]any{
		"channelID":   input.ChannelID,
		"sessionID":   input.SessionID,
		"streamID":    input.StreamID,
		"reason":      input.Reason,
		"requestedBy": input.RequestedBy,
		"error":       err.Error(),
		"timestamp":   isoMillis(s.now()),
	}
	s.logAnalyticsError(ctx, "enqueuePostStreamSummaryJob", fields)
	return nil
}

func (s *Service) enqueueAutomaticClipRecommendationJob(ctx context.Context, input ClipEnqueueInput) error {
	fail := func(err error) error {
		if input.PropagateErrors {
			return err
		}
		s.logAnalyticsError(ctx, "enqueueAutomaticClipRecommendationJob", map[string]any{
			"channelID": input.ChannelID,
			"sessionID": input.SessionID,
			"streamID":  input.StreamID,
			"error":     err.Error(),
			"timestamp": isoMillis(s.now()),
		})
		return nil
	}

	store := s.store()
	if store == nil {
		return fail(errors.New("stream store unavailable"))
	}
	config, err := store.FindClipRecommendationConfig(ctx, input.ChannelID)
	if err != nil {
		return fail(err)
	}
	planTier, foundUser, err := store.FindUsersPlanTierByTwitchID(ctx, input.ChannelID)
	if err != nil {
		return fail(err)
	}
	if config == nil || !config.AutoAnalyzeEnabled || !foundUser || planTier != "pro" {
		return nil
	}

	queues := s.queues()
	if queues == nil {
		return fail(errors.New("stream queues unavailable"))
	}
	duration := input.DurationMinutes
	if duration == 0 || math.IsNaN(duration) {
		duration = 60
	}
	enqueueInput := ClipEnqueueInput{
		ChannelID:       input.ChannelID,
		Channel:         input.Channel,
		SessionID:       input.SessionID,
		StreamID:        input.StreamID,
		DurationMinutes: duration,
		NotBeforeUnix:   s.now().UnixMilli()/1000 + 300,
		RequestedBy:     "recordStreamOfflineEvent",
		Source:          "stream_offline",
		PropagateErrors: input.PropagateErrors,
	}
	result, err := queues.EnqueueClipRecommendation(ctx, enqueueInput)
	if err != nil {
		return fail(err)
	}
	dedupeToken := joinNonEmpty(":",
		"clip-recommendation-analysis",
		wire.TrimSpace(input.ChannelID),
		wire.TrimSpace(input.SessionID),
		firstNonEmpty(wire.TrimSpace(input.StreamID), "twitch-latest:"+wire.TrimSpace(input.ChannelID)),
	)
	dedupeKey := result.DedupeKey
	if dedupeKey == "" {
		dedupeKey = platform.CronJobsDedupeKey(dedupeToken)
	}
	if !result.Enqueued && dedupeKey == "" {
		return fail(errors.New(result.Message))
	}
	s.logInfoChannel(ctx, result.Message, map[string]any{
		"function":  "enqueueAutomaticClipRecommendationJob",
		"channelID": input.ChannelID,
		"sessionID": input.SessionID,
		"streamID":  input.StreamID,
		"enqueued":  result.Enqueued,
	}, input.ChannelID)
	return nil
}

func joinNonEmpty(sep string, parts ...string) string {
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if part != "" {
			out = append(out, part)
		}
	}
	return strings.Join(out, sep)
}

// RecordStreamOnlineEvent applies a stream start and returns true only when
// this call left that stream's session live (created/confirmed).
func (s *Service) RecordStreamOnlineEvent(ctx context.Context, input OnlineInput) (bool, error) {
	store := s.store()
	if store == nil {
		return false, errors.New("stream store unavailable")
	}
	if input.ChannelID == "" {
		s.logWarn(ctx, "recordStreamOnlineEvent: channelID is empty, returning early", map[string]any{}, "")
		return false, nil
	}
	now := s.now()
	startedAt := toDate(input.StartedAt, now)
	streamID := input.StreamID
	if streamID == "" {
		streamID = fmt.Sprintf("stream-%s-%d", input.ChannelID, startedAt.UnixMilli())
	}
	s.logConsole(ctx, platform.LogLevelInfo, "recordStreamOnlineEvent: Starting", map[string]any{
		"channelID": input.ChannelID, "streamID": streamID, "startedAt": isoMillis(startedAt),
	})

	fail := func(err error) (bool, error) {
		s.logConsole(ctx, platform.LogLevelError, "recordStreamOnlineEvent: All retries exhausted, session creation failed", map[string]any{
			"channelID": input.ChannelID,
			"streamID":  streamID,
			"error":     err.Error(),
			"timestamp": isoMillis(s.now()),
		})
		return false, err
	}

	if input.EventKey != "" {
		exists, err := store.HasSessionEventKey(ctx, input.ChannelID, input.EventKey)
		if err != nil {
			return fail(err)
		}
		if exists {
			return false, nil
		}
	}

	existingStream, err := store.FindSessionByChannelStream(ctx, input.ChannelID, streamID)
	if err != nil {
		return fail(err)
	}

	var existingLive *Session
	err = s.retry(ctx, "recordStreamOnlineEvent", "findExistingLiveSession", input.ChannelID, streamID, 2, func() error {
		var findErr error
		existingLive, findErr = store.FindLiveSession(ctx, input.ChannelID)
		return findErr
	})
	if err != nil {
		return fail(err)
	}

	threshold := startedAt
	if existingStream != nil && !existingStream.StartedAt.IsZero() {
		threshold = existingStream.StartedAt
	}
	newerSession, err := store.FindNewerSession(ctx, input.ChannelID, streamID, threshold)
	if err != nil {
		return fail(err)
	}

	if existingStream != nil && existingStream.Status != "live" {
		recoverSnapshot := input.EventKey != "" && input.StreamID != "" &&
			existingStream.Status == "orphaned" &&
			(existingStream.ClosureSource == "" || existingStream.ClosureSource == "snapshot") &&
			existingStream.ConsecutiveOfflineChecks >= OfflineCheckThreshold &&
			existingStream.OfflineSummaryEnqueuedAt == nil &&
			existingStream.OfflineClipsCompletedAt == nil &&
			existingLive == nil && newerSession == nil
		reopenClosedFalse := input.ReopenClosed != nil && !*input.ReopenClosed
		if recoverSnapshot || reopenClosedFalse || existingStream.Status == "offline" {
			if input.EventKey != "" {
				matched, updateErr := store.AddClosedOnlineReceipt(ctx, existingStream, input.Channel, input.EventKey, recoverSnapshot, s.now())
				if updateErr != nil {
					return fail(updateErr)
				}
				if !matched {
					return fail(fmt.Errorf("Session changed while applying stream.online for %s", input.ChannelID))
				}
			}
			return false, nil
		}
	}

	if existingLive != nil && existingLive.StreamID == streamID {
		s.logConsole(ctx, platform.LogLevelInfo, "recordStreamOnlineEvent: Updating existing live session", map[string]any{
			"channelID": input.ChannelID, "streamID": streamID,
		})
		var matched bool
		err = s.retry(ctx, "recordStreamOnlineEvent", "updateExistingSession", input.ChannelID, streamID, 2, func() error {
			var updateErr error
			matched, updateErr = store.TouchLiveSession(ctx, existingLive, input.Channel, input.EventKey, s.now())
			return updateErr
		})
		if err != nil {
			return fail(err)
		}
		if !matched {
			return fail(fmt.Errorf("Live session changed while applying stream.online for %s", input.ChannelID))
		}
		s.logConsole(ctx, platform.LogLevelInfo, "recordStreamOnlineEvent: Session updated successfully", map[string]any{
			"channelID": input.ChannelID, "streamID": streamID,
		})
		return true, nil
	}

	if newerSession != nil {
		existingStartedAt := newerSession.StartedAt
		ok, err := store.UpsertHistoricalSession(ctx, HistoricalSessionInput{
			ChannelID:       input.ChannelID,
			StreamID:        streamID,
			StartedAt:       startedAt,
			EndedAt:         existingStartedAt,
			Channel:         input.Channel,
			DurationMinutes: getDurationMinutes(startedAt, existingStartedAt),
			EventKey:        input.EventKey,
		})
		if err != nil {
			return fail(err)
		}
		if !ok {
			return fail(fmt.Errorf("Historical session changed while applying stream.online for %s", input.ChannelID))
		}
		return false, nil
	}

	if existingLive != nil && existingLive.StreamID != streamID {
		s.logConsole(ctx, platform.LogLevelInfo, "recordStreamOnlineEvent: New stream detected, orphaning old session", map[string]any{
			"channelID": input.ChannelID, "oldStreamID": existingLive.StreamID, "newStreamID": streamID,
		})
		var modified bool
		err = s.retry(ctx, "recordStreamOnlineEvent", "orphanOldSession", input.ChannelID, streamID, 2, func() error {
			var orphanErr error
			modified, orphanErr = store.OrphanLiveSession(ctx, existingLive, startedAt)
			return orphanErr
		})
		if err != nil {
			return fail(err)
		}
		if !modified {
			return fail(fmt.Errorf("Live session changed while applying stream.online for %s", input.ChannelID))
		}
		if growth := s.growth(); growth != nil {
			growth.RecordStreamEnded(ctx, input.ChannelID, existingLive.GrowthSessionMap(), startedAt, "twitch")
		}
		if summaryErr := s.enqueuePostStreamSummaryJob(ctx, SummaryEnqueueInput{
			ChannelID:       input.ChannelID,
			SessionID:       existingLive.ID.Hex(),
			StreamID:        existingLive.StreamID,
			Reason:          "superseded_live_session",
			Source:          "stream_offline",
			NotBeforeUnix:   s.now().UnixMilli()/1000 + 120,
			RequestedBy:     "recordStreamOnlineEvent",
			PropagateErrors: false,
		}); summaryErr != nil {
			return fail(summaryErr)
		}
	}

	s.logConsole(ctx, platform.LogLevelInfo, "recordStreamOnlineEvent: Creating new session", map[string]any{
		"channelID": input.ChannelID, "streamID": streamID,
	})
	statusFilter := "live"
	if existingStream != nil && existingStream.Status != "" {
		statusFilter = existingStream.Status
	}
	var existingEndedAt *time.Time
	if existingStream != nil {
		existingEndedAt = existingStream.EndedAt
	}
	var created *Session
	err = s.retry(ctx, "recordStreamOnlineEvent", "createSession", input.ChannelID, streamID, 2, func() error {
		var createErr error
		created, createErr = store.CreateLiveSession(ctx, CreateSessionInput{
			ChannelID:     input.ChannelID,
			StreamID:      streamID,
			Channel:       input.Channel,
			StartedAt:     startedAt,
			FilterStatus:  statusFilter,
			FilterEndedAt: existingEndedAt,
			EventKey:      input.EventKey,
			ReopenClosed:  input.ReopenClosed,
			Now:           s.now(),
		})
		return createErr
	})
	if err != nil {
		return fail(err)
	}
	if created == nil {
		return fail(fmt.Errorf("Session changed while creating stream.online for %s", input.ChannelID))
	}
	s.logConsole(ctx, platform.LogLevelInfo, "recordStreamOnlineEvent: Session created successfully", map[string]any{
		"channelID": input.ChannelID, "streamID": streamID,
	})
	return true, nil
}

// RecordStreamOfflineEvent finalizes the matching session and drives the two
// post-stream steps with durable per-step receipts.
func (s *Service) RecordStreamOfflineEvent(ctx context.Context, input OfflineInput) error {
	store := s.store()
	if store == nil {
		return errors.New("stream store unavailable")
	}
	if input.ChannelID == "" {
		s.logWarn(ctx, "recordStreamOfflineEvent: channelID is empty, returning early", map[string]any{}, "")
		return nil
	}
	endedAt := toDate(input.EndedAt, s.now())
	s.logConsole(ctx, platform.LogLevelInfo, "recordStreamOfflineEvent: Starting", map[string]any{
		"channelID": input.ChannelID, "endedAt": isoMillis(endedAt),
	})

	wrapError := func(err error) error {
		if IsPrerequisiteMissing(err) {
			return err
		}
		s.logConsole(ctx, platform.LogLevelError, "recordStreamOfflineEvent: All retries exhausted", map[string]any{
			"channelID": input.ChannelID,
			"error":     err.Error(),
			"timestamp": isoMillis(s.now()),
		})
		return err
	}

	var appliedSession *Session
	if input.EventKey != "" {
		var err error
		appliedSession, err = store.GetSessionByEventKey(ctx, input.ChannelID, input.EventKey)
		if err != nil {
			return wrapError(err)
		}
	}
	activeSession := appliedSession
	if activeSession == nil {
		retries := 2
		if input.EventKey != "" {
			retries = 0
		}
		err := s.retry(ctx, "recordStreamOfflineEvent", "findActiveSession", input.ChannelID, "", retries, func() error {
			var findErr error
			activeSession, findErr = store.FindOfflineActiveSession(ctx, input.ChannelID, endedAt, input.RepairSessionID)
			return findErr
		})
		if err != nil {
			return wrapError(err)
		}
	}
	if activeSession == nil {
		if input.EventKey != "" {
			return prerequisite("stream-session:%s:%s", input.ChannelID, isoMillis(endedAt))
		}
		return nil
	}

	if appliedSession == nil {
		if input.RepairSessionID != "" && activeSession.ID.Hex() != input.RepairSessionID {
			return prerequisite("ambiguous-stream-session:%s", input.ChannelID)
		}
		newer, err := store.FindAmbiguousNewerSession(ctx, input.ChannelID, activeSession.ID, activeSession.StartedAt, endedAt)
		if err != nil {
			return wrapError(err)
		}
		otherClosed, err := store.FindAmbiguousOtherClosedSession(ctx, input.ChannelID, activeSession.ID, endedAt)
		if err != nil {
			return wrapError(err)
		}
		if newer || otherClosed {
			return prerequisite("ambiguous-stream-session:%s", input.ChannelID)
		}
	}

	s.logConsole(ctx, platform.LogLevelInfo, "recordStreamOfflineEvent: Marking session as offline", map[string]any{
		"channelID": input.ChannelID, "sessionID": activeSession.ID.Hex(), "streamID": activeSession.StreamID,
	})
	if appliedSession == nil {
		retries := 2
		if input.EventKey != "" {
			retries = 0
		}
		var modified bool
		err := s.retry(ctx, "recordStreamOfflineEvent", "markSessionOffline", input.ChannelID, "", retries, func() error {
			var markErr error
			modified, markErr = store.MarkSessionOffline(ctx, activeSession, endedAt, input.EventKey)
			return markErr
		})
		if err != nil {
			return wrapError(err)
		}
		if !modified {
			if input.EventKey == "" {
				return prerequisite("stream-session:%s:%s", input.ChannelID, isoMillis(endedAt))
			}
			exists, existsErr := store.HasSessionIDEventKey(ctx, activeSession.ID, input.EventKey)
			if existsErr != nil {
				return wrapError(existsErr)
			}
			if !exists {
				return prerequisite("stream-session:%s:%s", input.ChannelID, isoMillis(endedAt))
			}
		}
		if modified && activeSession.Status == "live" {
			if growth := s.growth(); growth != nil {
				growth.RecordStreamEnded(ctx, input.ChannelID, activeSession.GrowthSessionMap(), endedAt, "twitch")
			}
		}
	}

	s.logConsole(ctx, platform.LogLevelInfo, "recordStreamOfflineEvent: Session marked offline, enqueuing summary job", map[string]any{
		"channelID": input.ChannelID, "sessionID": activeSession.ID.Hex(), "streamID": activeSession.StreamID,
	})
	steps := []string{"offline_summary_enqueued_at", "offline_clips_completed_at"}
	for _, step := range steps {
		if input.EventKey != "" {
			if step == "offline_summary_enqueued_at" && activeSession.OfflineSummaryEnqueuedAt != nil {
				continue
			}
			if step == "offline_clips_completed_at" && activeSession.OfflineClipsCompletedAt != nil {
				continue
			}
		}
		propagate := input.EventKey != ""
		var err error
		if step == "offline_summary_enqueued_at" {
			err = s.enqueuePostStreamSummaryJob(ctx, SummaryEnqueueInput{
				ChannelID:       input.ChannelID,
				SessionID:       activeSession.ID.Hex(),
				StreamID:        activeSession.StreamID,
				Reason:          "stream_offline",
				Source:          "stream_offline",
				NotBeforeUnix:   s.now().UnixMilli()/1000 + 120,
				RequestedBy:     "recordStreamOfflineEvent",
				PropagateErrors: propagate,
			})
		} else {
			err = s.enqueueAutomaticClipRecommendationJob(ctx, ClipEnqueueInput{
				ChannelID:       input.ChannelID,
				Channel:         activeSession.Channel,
				SessionID:       activeSession.ID.Hex(),
				StreamID:        activeSession.StreamID,
				DurationMinutes: getDurationMinutes(activeSession.StartedAt, endedAt),
				PropagateErrors: propagate,
			})
		}
		if err != nil {
			return wrapError(err)
		}
		if input.EventKey != "" {
			matched, receiptErr := store.SetOfflineStepReceipt(ctx, activeSession.ID, input.EventKey, step, s.now())
			if receiptErr != nil {
				return wrapError(receiptErr)
			}
			if !matched {
				return wrapError(fmt.Errorf("Offline job receipt lost its session: %s", step))
			}
		}
	}
	s.logConsole(ctx, platform.LogLevelInfo, "recordStreamOfflineEvent: Post-stream jobs enqueued successfully", map[string]any{
		"channelID": input.ChannelID,
	})
	return nil
}

// IncrementSessionMetricAtEventTime mirrors stream_session_event_projection.ts.
func (s *Service) IncrementSessionMetricAtEventTime(ctx context.Context, input MetricInput) (MetricOutcome, error) {
	store := s.store()
	if store == nil {
		return MetricNone, errors.New("stream store unavailable")
	}
	occurredAt := toDate(input.OccurredAt, s.now())
	if input.EventKey == "" {
		applied, err := store.IncrementSessionMetricUnkeyed(ctx, input.ChannelID, input.Field, input.Quantity, occurredAt)
		if err != nil {
			return MetricNone, err
		}
		if applied {
			return MetricApplied, nil
		}
		return MetricIgnored, nil
	}
	already, err := store.HasSessionEventKey(ctx, input.ChannelID, input.EventKey)
	if err != nil {
		return MetricNone, err
	}
	if already {
		return MetricAlreadyApplied, nil
	}
	target, err := store.FindNewestSessionInWindow(ctx, input.ChannelID, occurredAt)
	if err != nil {
		return MetricNone, err
	}
	if target != nil {
		applied, err := store.IncrementSessionMetricKeyed(ctx, *target, input.ChannelID, input.Field, input.Quantity, input.EventKey, occurredAt)
		if err != nil {
			return MetricNone, err
		}
		if applied {
			return MetricApplied, nil
		}
	}
	exists, err := store.HasSessionEventKey(ctx, input.ChannelID, input.EventKey)
	if err != nil {
		return MetricNone, err
	}
	if exists {
		return MetricAlreadyApplied, nil
	}
	return MetricNone, prerequisite("metric-session:%s:%s", input.ChannelID, isoMillis(occurredAt))
}

// RecordStreamBitsEvent records a bits metric against the event-time session.
func (s *Service) RecordStreamBitsEvent(ctx context.Context, input BitsInput) error {
	channelID := wire.TrimSpace(input.ChannelID)
	if channelID == "" {
		return nil
	}
	bits := toPositiveInteger(input.Bits, 0)
	if bits <= 0 {
		return nil
	}
	_, err := s.IncrementSessionMetricAtEventTime(ctx, MetricInput{
		ChannelID:  channelID,
		OccurredAt: input.OccurredAt,
		EventKey:   input.EventKey,
		Field:      "bits",
		Quantity:   bits,
	})
	if err != nil {
		if IsPrerequisiteMissing(err) {
			return err
		}
		s.logAnalyticsError(ctx, "recordStreamBitsEvent", map[string]any{
			"channelID": channelID, "bits": bits, "error": err.Error(), "timestamp": isoMillis(s.now()),
		})
		return err
	}
	return nil
}

// RecordStreamSubEvent records a subscription quantity and warns on unknown tiers.
func (s *Service) RecordStreamSubEvent(ctx context.Context, input SubInput) error {
	channelID := wire.TrimSpace(input.ChannelID)
	if channelID == "" {
		return nil
	}
	quantity := math.Max(1, toPositiveInteger(input.Quantity, 1))
	normalizedTier := normalizeSubTier(input.Tier)
	_, err := s.IncrementSessionMetricAtEventTime(ctx, MetricInput{
		ChannelID:  channelID,
		OccurredAt: input.OccurredAt,
		EventKey:   input.EventKey,
		Field:      "subs",
		Quantity:   quantity,
	})
	if err != nil {
		if IsPrerequisiteMissing(err) {
			return err
		}
		s.logAnalyticsError(ctx, "recordStreamSubEvent", map[string]any{
			"channelID": channelID, "tier": input.Tier, "quantity": quantity,
			"error": err.Error(), "timestamp": isoMillis(s.now()),
		})
		return err
	}
	if normalizedTier == "unknown" && input.Tier != "" {
		s.logWarn(ctx, "Unknown subscription tier while recording stream analytics", map[string]any{
			"worker":    "stream_analytics",
			"function":  "recordStreamSubEvent",
			"channelID": channelID,
			"tier":      input.Tier,
			"timestamp": isoMillis(s.now()),
		}, channelID)
	}
	return nil
}

// RecordStreamFollowEvent records one follow metric.
func (s *Service) RecordStreamFollowEvent(ctx context.Context, input FollowInput) error {
	channelID := wire.TrimSpace(input.ChannelID)
	if channelID == "" {
		return nil
	}
	_, err := s.IncrementSessionMetricAtEventTime(ctx, MetricInput{
		ChannelID: channelID, OccurredAt: input.OccurredAt, EventKey: input.EventKey, Field: "follows", Quantity: 1,
	})
	if err != nil {
		if IsPrerequisiteMissing(err) {
			return err
		}
		s.logAnalyticsError(ctx, "recordStreamFollowEvent", map[string]any{
			"channelID": channelID, "error": err.Error(), "timestamp": isoMillis(s.now()),
		})
		return err
	}
	return nil
}

// RecordStreamDonationEvent increments the live session donation total.
func (s *Service) RecordStreamDonationEvent(ctx context.Context, input DonationInput) error {
	channelID := wire.TrimSpace(input.ChannelID)
	if channelID == "" {
		return nil
	}
	amount := input.Amount
	if amount < 0 || math.IsNaN(amount) {
		amount = 0
	}
	if math.IsInf(amount, 0) || amount <= 0 {
		return nil
	}
	if err := s.store().IncrementLiveDonation(ctx, channelID, amount); err != nil {
		s.logAnalyticsError(ctx, "recordStreamDonationEvent", map[string]any{
			"channelID": channelID, "amount": amount, "error": err.Error(), "timestamp": isoMillis(s.now()),
		})
	}
	return nil
}

// RecordStreamMessageEvent increments live messages and records timeline/activity metadata.
func (s *Service) RecordStreamMessageEvent(ctx context.Context, input MessageInput) error {
	channelID := wire.TrimSpace(input.ChannelID)
	if channelID == "" {
		return nil
	}
	store := s.store()
	quantity := math.Max(1, toPositiveInteger(input.Quantity, 1))
	session, err := store.IncrementLiveMessage(ctx, channelID, quantity)
	if err != nil {
		s.logAnalyticsError(ctx, "recordStreamMessageEvent", map[string]any{
			"channelID": channelID, "quantity": quantity, "error": err.Error(), "timestamp": isoMillis(s.now()),
		})
		return nil
	}
	if session == nil {
		return nil
	}
	at := toDate(input.ReceivedAt, s.now())
	if input.UserID != "" && input.MessageID == "" {
		if err := store.RecordTimelineParticipant(ctx, channelID, session.ID, session.StartedAt, input.UserID, at); err != nil {
			s.logAnalyticsError(ctx, "recordStreamMessageEvent", map[string]any{
				"channelID": channelID, "quantity": quantity, "error": err.Error(), "timestamp": isoMillis(s.now()),
			})
			return nil
		}
	}
	if input.MessageID != "" && input.Message != nil {
		activitySession := &Session{ID: session.ID, StartedAt: session.StartedAt, ChannelID: channelID}
		if err := store.CaptureStreamActivity(ctx, ActivityCapture{
			ChannelID:  channelID,
			EventID:    input.MessageID,
			Kind:       "message",
			OccurredAt: &at,
			Session:    activitySession,
			Actor:      input.UserID,
			ActorLabel: input.ActorLabel,
			Emotes:     ExtractTimelineEmotes(input.Message),
		}); err != nil {
			s.logAnalyticsError(ctx, "recordStreamMessageEvent", map[string]any{
				"channelID": channelID, "quantity": quantity, "error": err.Error(), "timestamp": isoMillis(s.now()),
			})
		}
	}
	return nil
}

// RecordStreamCommandEvent increments live commands.
func (s *Service) RecordStreamCommandEvent(ctx context.Context, input CommandInput) error {
	channelID := wire.TrimSpace(input.ChannelID)
	if channelID == "" {
		return nil
	}
	quantity := math.Max(1, toPositiveInteger(input.Quantity, 1))
	if err := s.store().IncrementLiveCommand(ctx, channelID, quantity); err != nil {
		s.logAnalyticsError(ctx, "recordStreamCommandEvent", map[string]any{
			"channelID": channelID, "quantity": quantity, "error": err.Error(), "timestamp": isoMillis(s.now()),
		})
	}
	return nil
}

// RecordSubscriptionLedgerStart applies a subscription start once, ordered by event time.
func (s *Service) RecordSubscriptionLedgerStart(ctx context.Context, input LedgerStartInput) error {
	streamerID := wire.TrimSpace(input.StreamerID)
	userID := wire.TrimSpace(input.UserID)
	if streamerID == "" || userID == "" {
		return nil
	}
	store := s.store()
	platformName := input.Platform
	if platformName == "" {
		platformName = "twitch"
	}
	tierRaw := strings.ToLower(wire.TrimSpace(input.Tier))
	eventAt := toDate(input.SubbedAt, s.now())
	fail := func(err error) error {
		s.logAnalyticsError(ctx, "recordSubscriptionLedgerStart", map[string]any{
			"channelID": streamerID, "streamerID": streamerID, "userID": userID, "tierRaw": tierRaw,
			"error": err.Error(), "timestamp": isoMillis(s.now()),
		})
		return err
	}
	if input.EventKey != "" {
		already, err := store.HasLedgerEventKey(ctx, input.EventKey)
		if err != nil {
			return fail(err)
		}
		if already {
			return nil
		}
	}
	latest, err := store.FindLatestLedger(ctx, platformName, streamerID, userID)
	if err != nil {
		return fail(err)
	}
	if latest != nil && latest.LastEventAt.After(eventAt) {
		return nil
	}
	if latest != nil && latest.Status == "ended" && !latest.LastEventAt.Before(eventAt) {
		return nil
	}
	active, err := store.FindActiveLedger(ctx, platformName, streamerID, userID)
	if err != nil {
		return fail(err)
	}
	if active != nil {
		err = store.UpdateActiveLedgerStart(ctx, active, input.EventKey, eventAt, LedgerStartFields{
			StreamerLogin:     wire.TrimSpace(input.StreamerLogin),
			StreamerName:      wire.TrimSpace(input.StreamerName),
			UserLogin:         wire.TrimSpace(input.UserLogin),
			UserName:          wire.TrimSpace(input.UserName),
			SubTierRaw:        tierRaw,
			SubTierNormalized: normalizeSubTier(tierRaw),
			IsGift:            input.IsGift,
		})
		if err != nil {
			return fail(err)
		}
		return nil
	}
	ledger := Ledger{
		Platform:          platformName,
		StreamerID:        streamerID,
		StreamerLogin:     wire.TrimSpace(input.StreamerLogin),
		StreamerName:      wire.TrimSpace(input.StreamerName),
		UserID:            userID,
		UserLogin:         wire.TrimSpace(input.UserLogin),
		UserName:          wire.TrimSpace(input.UserName),
		SubTierRaw:        tierRaw,
		SubTierNormalized: normalizeSubTier(tierRaw),
		IsGift:            input.IsGift,
		Status:            "active",
		SubbedAt:          eventAt,
		LastEventAt:       eventAt,
		EventKey:          input.EventKey,
	}
	if input.EventKey != "" {
		ledger.AppliedEventKeys = []string{input.EventKey}
	} else {
		ledger.AppliedEventKeys = []string{}
	}
	err = store.InsertLedger(ctx, ledger, s.now())
	if err != nil {
		if input.EventKey != "" && errors.Is(err, ErrDuplicateKey) {
			already, existsErr := store.HasLedgerEventKey(ctx, input.EventKey)
			if existsErr != nil {
				return existsErr
			}
			if already {
				return nil
			}
		}
		return fail(err)
	}
	return nil
}

// RecordSubscriptionLedgerEnd applies a subscription end once, ordered by event time.
func (s *Service) RecordSubscriptionLedgerEnd(ctx context.Context, input LedgerEndInput) error {
	streamerID := wire.TrimSpace(input.StreamerID)
	userID := wire.TrimSpace(input.UserID)
	if streamerID == "" || userID == "" {
		return nil
	}
	store := s.store()
	platformName := input.Platform
	if platformName == "" {
		platformName = "twitch"
	}
	endedAt := toDate(input.EndedAt, s.now())
	fail := func(err error) error {
		s.logAnalyticsError(ctx, "recordSubscriptionLedgerEnd", map[string]any{
			"channelID": streamerID, "streamerID": streamerID, "userID": userID,
			"error": err.Error(), "timestamp": isoMillis(s.now()),
		})
		return err
	}
	if input.EventKey != "" {
		already, err := store.HasLedgerEventKey(ctx, input.EventKey)
		if err != nil {
			return fail(err)
		}
		if already {
			return nil
		}
	}
	latest, err := store.FindLatestLedger(ctx, platformName, streamerID, userID)
	if err != nil {
		return fail(err)
	}
	if latest != nil && latest.Status == "active" {
		if latest.LastEventAt.After(endedAt) {
			return nil
		}
		if err := store.EndActiveLedger(ctx, latest, input.EventKey, endedAt); err != nil {
			return fail(err)
		}
		return nil
	}
	if latest != nil && latest.Status == "ended" {
		if !latest.LastEventAt.Before(endedAt) {
			return nil
		}
		if err := store.UpdateEndedLedgerEnd(ctx, latest, input.EventKey, endedAt); err != nil {
			return fail(err)
		}
		return nil
	}
	ledger := Ledger{
		Platform:          platformName,
		StreamerID:        streamerID,
		UserID:            userID,
		SubTierRaw:        "",
		SubTierNormalized: "unknown",
		IsGift:            false,
		Status:            "ended",
		SubbedAt:          endedAt,
		EndedAt:           &endedAt,
		LastEventAt:       endedAt,
		EventKey:          input.EventKey,
	}
	if input.EventKey != "" {
		ledger.AppliedEventKeys = []string{input.EventKey}
	} else {
		ledger.AppliedEventKeys = []string{}
	}
	err = store.InsertLedger(ctx, ledger, s.now())
	if err != nil {
		if input.EventKey != "" && errors.Is(err, ErrDuplicateKey) {
			already, existsErr := store.HasLedgerEventKey(ctx, input.EventKey)
			if existsErr != nil {
				return existsErr
			}
			if already {
				return nil
			}
		}
		return fail(err)
	}
	return nil
}
