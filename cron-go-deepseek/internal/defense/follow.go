package defense

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"

	"dimacron/internal/doc"
	"dimacron/internal/platform"
)

// ProcessDurableFollowDefenseFollow ports processDurableFollowDefenseFollow.
// It validates the stable event identity, records raid membership, checks the
// moderation horizon and completion receipt, then runs detection once.
func (s *Service) ProcessDurableFollowDefenseFollow(ctx context.Context, follow FollowPayload) error {
	occurredAtMs, ok := doc.ParseJSDateMs(follow.FollowedAt)
	if follow.EventID == "" || !ok {
		return errors.New("Invalid durable follow identity or occurrence time")
	}
	moderationExpiresAt := occurredAtMs + MaxEventAgeMs
	if occurredAtMs > s.nowMs() {
		return nil
	}
	session, err := s.store.RecordRaidFollow(ctx, follow)
	if err != nil {
		return err
	}
	if moderationExpiresAt <= s.nowMs() {
		return nil
	}
	completed, err := s.store.Completed(ctx, follow.ChannelID, follow.EventID)
	if err != nil {
		return err
	}
	if completed {
		return nil
	}
	modified := follow
	modified.ModerationExpiresAt = &moderationExpiresAt
	if err := s.handleFollowEvent(ctx, modified, session, true); err != nil {
		return err
	}
	// The receipt outlives the moderation horizon; cache loss cannot make old events actionable.
	return s.store.MarkCompleted(ctx, follow.ChannelID, follow.EventID)
}

func (s *Service) getState(ctx context.Context, channelID string) (*FollowDefenseState, error) {
	projected, err := s.store.ProjectState(ctx, channelID, StateMutation{Type: "repair"})
	if err != nil {
		return nil, err
	}
	return projected.State, nil
}

func (s *Service) getCachedBanResult(ctx context.Context, channelID, eventID string) (*BanCacheResult, error) {
	if s.actions != nil {
		durable, err := s.actions.GetDurableFollowDefenseBanResult(ctx, channelID, eventID)
		if err != nil {
			return nil, err
		}
		if durable != nil {
			status := durable.Status
			message := durable.Message
			return &BanCacheResult{Banned: durable.Banned, Status: &status, Message: &message}, nil
		}
	}
	return s.store.GetBanCacheResult(ctx, channelID, eventID)
}

func (s *Service) getRaidMarker(ctx context.Context, channelID string) (*RaidMarker, error) {
	marker, err := s.store.GetRaidMarker(ctx, channelID)
	if err != nil {
		return nil, err
	}
	if marker == nil || marker.ExpiresAt <= s.nowMs() {
		return nil, nil
	}
	return marker, nil
}

func moderationTruthy(follow FollowPayload) bool {
	return follow.ModerationExpiresAt != nil && *follow.ModerationExpiresAt != 0
}

func (s *Service) sendDefenseMessage(ctx context.Context, channelID string, settings RuntimeSettings, messageKey string, state *FollowDefenseState) error {
	if s.actions == nil || state == nil {
		return errors.New("follow defense actions are not configured")
	}
	eventID := state.TriggerEventID
	if eventID == "" {
		eventID = state.ManualEventID
	}
	if eventID == "" {
		eventID = state.Version
	}
	if eventID == "" {
		eventID = fmt.Sprintf("%d", state.ModeStartedAt)
	}
	language := settings.Language
	if language != "es" {
		language = "en"
	}
	message := defenseMessages[language][messageKey]
	return s.actions.EnqueueFollowDefenseAnnouncement(ctx, channelID, eventID, messageKey, message, state.ModeStartedAt)
}

func (s *Service) transitionMode(
	ctx context.Context,
	follow FollowPayload,
	settings RuntimeSettings,
	mode string,
	triggeredBy string,
	reason string,
	session *RaidSession,
) (*FollowDefenseState, error) {
	now := s.nowMs()
	if follow.ModerationExpiresAt != nil && *follow.ModerationExpiresAt <= now {
		return nil, nil
	}
	startedAt := now
	if moderationTruthy(follow) {
		parsed, ok := doc.ParseJSDateMs(follow.FollowedAt)
		if !ok {
			return nil, errors.New("Invalid follow occurrence time")
		}
		startedAt = parsed
	}
	expiresAt := startedAt + settings.SilentDurationSeconds*1000
	if expiresAt <= now {
		return nil, nil
	}
	state := &FollowDefenseState{
		Mode:                 mode,
		ChannelID:            follow.ChannelID,
		ChannelLogin:         follow.ChannelLogin,
		ChannelName:          follow.ChannelName,
		ModeStartedAt:        startedAt,
		BurstStartedAt:       startedAt,
		ExpiresAt:            expiresAt,
		TriggeredBy:          triggeredBy,
		LastTransitionReason: reason,
		LastUpdatedAt:        now,
	}
	if moderationTruthy(follow) {
		state.TriggerEventID = follow.EventID
	}
	if session != nil {
		state.RaidSessionID = session.ID
		raidStartedAt := session.StartedAt.UnixMilli()
		state.RaidStartedAt = &raidStartedAt
	}
	mutation := StateMutation{Type: "transition", State: state}
	if follow.ModerationExpiresAt != nil {
		mutation.ModerationExpiresAt = *follow.ModerationExpiresAt
	}
	projected, err := s.store.ProjectState(ctx, follow.ChannelID, mutation)
	if err != nil {
		return nil, err
	}
	if !projected.Changed {
		if projected.State != nil && projected.State.TriggerEventID == follow.EventID {
			return projected.State, nil
		}
		return nil, nil
	}
	s.log(ctx, platform.LogLevelInfo, "Follow defense mode transition", map[string]any{
		"channelID":   follow.ChannelID,
		"mode":        mode,
		"triggeredBy": triggeredBy,
		"reason":      reason,
	}, platform.LogOptions{Destination: platform.LogDestinationBoth, ChannelID: follow.ChannelID})
	return projected.State, nil
}

func (s *Service) setManualAttackState(ctx context.Context, payload ManualAttackPayload, settings RuntimeSettings) (*FollowDefenseState, error) {
	existing, err := s.getState(ctx, payload.ChannelID)
	if err != nil {
		return nil, err
	}
	expiresAt := payload.TriggeredAt + settings.SilentDurationSeconds*1000
	if existing != nil && existing.ManualEventID == payload.EventID && existing.ExpiresAt == expiresAt {
		return existing, nil
	}
	state := &FollowDefenseState{
		Mode:                 "attack",
		ChannelID:            payload.ChannelID,
		ChannelLogin:         payload.ChannelLogin,
		ChannelName:          payload.ChannelName,
		ModeStartedAt:        payload.TriggeredAt,
		BurstStartedAt:       payload.TriggeredAt,
		ExpiresAt:            expiresAt,
		TriggeredBy:          "manual",
		LastTransitionReason: "manual_attack_command",
		LastUpdatedAt:        s.nowMs(),
		ManualEventID:        payload.EventID,
	}
	projected, err := s.store.ProjectState(ctx, payload.ChannelID, StateMutation{Type: "manual", State: state})
	if err != nil {
		return nil, err
	}
	if !projected.Changed {
		return nil, nil
	}
	return projected.State, nil
}

func (s *Service) banFollow(ctx context.Context, channelID, eventID, reason string, required bool) error {
	follow, err := s.store.GetFollowPayload(ctx, channelID, eventID)
	if err != nil {
		return err
	}
	if follow == nil {
		if required {
			return fmt.Errorf("Missing required follow defense payload: %s", eventID)
		}
		return nil
	}
	if s.actions == nil {
		return errors.New("follow defense actions are not configured")
	}
	return s.actions.EnqueueFollowDefenseBan(ctx, *follow, reason)
}

func (s *Service) banTrackedFollows(
	ctx context.Context,
	channelID string,
	required bool,
	authorizedAt *int64,
	reason string,
	waveStartedAt *int64,
) error {
	if s.actions == nil {
		return errors.New("follow defense actions are not configured")
	}
	if reason == "" {
		reason = defaultBanReason
	}
	eventIDs, err := s.store.TrackedEventIDs(ctx, channelID, s.nowMs())
	if err != nil {
		return err
	}
	for offset := 0; offset < len(eventIDs); offset += 200 {
		if ctx != nil {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		end := offset + 200
		if end > len(eventIDs) {
			end = len(eventIDs)
		}
		ids := eventIDs[offset:end]
		payloads, err := s.store.GetFollowPayloads(ctx, channelID, ids)
		if err != nil {
			return err
		}
		if required {
			for _, payload := range payloads {
				if payload == nil {
					return errors.New("Missing required follow defense payload in wave")
				}
			}
		}
		fresh := make([]FollowPayload, 0, len(payloads))
		for _, payload := range payloads {
			if payload == nil {
				continue
			}
			if waveStartedAt != nil {
				followedAtMs, ok := doc.ParseJSDateMs(payload.FollowedAt)
				if !ok || followedAtMs < *waveStartedAt {
					continue
				}
			}
			fresh = append(fresh, *payload)
		}
		if err := s.actions.EnqueueFollowDefenseBans(ctx, fresh, reason, authorizedAt); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) handleFollowEvent(ctx context.Context, follow FollowPayload, recordedSession *RaidSession, sessionProvided bool) error {
	fallbackChannel := follow.ChannelName
	if fallbackChannel == "" {
		fallbackChannel = follow.ChannelLogin
	}
	settings, err := s.store.Settings(ctx, follow.ChannelID, fallbackChannel)
	if err != nil {
		return err
	}
	if !settings.Enabled {
		return nil
	}
	now := s.nowMs()
	durable := follow.ModerationExpiresAt != nil
	if durable && *follow.ModerationExpiresAt <= now {
		return nil
	}
	followedAtMs, ok := doc.ParseJSDateMs(follow.FollowedAt)
	score := now
	if ok {
		score = followedAtMs
	}
	windowMs := settings.SilentWindowYSeconds * 1000
	windowStart := now - windowMs

	if err := s.store.SaveFollowPayload(ctx, follow); err != nil {
		return err
	}
	if err := s.store.AddRecentFollow(ctx, follow.ChannelID, follow.EventID, score); err != nil {
		return err
	}
	if err := s.store.TrimRecent(ctx, follow.ChannelID, now-s.config.RecentRetentionSeconds*1000); err != nil {
		return err
	}

	var session *RaidSession
	if sessionProvided {
		session = recordedSession
	} else {
		session, err = s.store.RecordRaidFollow(ctx, follow)
		if err != nil {
			return err
		}
	}
	raidMarker := session != nil
	if !raidMarker {
		marker, err := s.getRaidMarker(ctx, follow.ChannelID)
		if err != nil {
			return err
		}
		raidMarker = marker != nil
	}
	state, err := s.getState(ctx, follow.ChannelID)
	if err != nil {
		return err
	}
	var activeState *FollowDefenseState
	if state != nil && state.ExpiresAt > s.nowMs() {
		activeState = state
	}
	raidProtected := raidMarker || (activeState != nil && activeState.RaidSessionID != "")
	// Every raid is protected independently, including while a previous raid or
	// non-raid wave was attacking. Manual session requests own any actual bans.
	if session != nil {
		latest, err := s.store.FindRaidSession(ctx, follow.ChannelID, now)
		if err != nil {
			return err
		}
		if latest == nil || latest.ID != session.ID {
			return nil
		}
	}
	// A delayed follow from before this wave must not inherit its moderation mode.
	if durable && activeState != nil && score < activeState.BurstStartedAt-windowMs {
		return nil
	}
	if raidMarker || (activeState != nil && activeState.Mode != "normal") {
		if err := s.store.AddTrackedFollow(ctx, follow.ChannelID, follow.EventID, score); err != nil {
			return err
		}
	}

	recentCount, err := s.store.CountRecent(ctx, follow.ChannelID, windowStart, now)
	if err != nil {
		return err
	}
	freshForDetection := score >= windowStart && (!durable || *follow.ModerationExpiresAt > s.nowMs())
	sustainedFlood := freshForDetection && recentCount >= settings.SilentThresholdX
	waveCount := recentCount
	if activeState != nil && sustainedFlood {
		waveCount, err = s.store.CountTracked(ctx, follow.ChannelID, activeState.BurstStartedAt-windowMs, now)
		if err != nil {
			return err
		}
	}
	if activeState != nil && sustainedFlood {
		refreshed := *activeState
		refreshed.ExpiresAt = score + settings.SilentDurationSeconds*1000
		mutation := StateMutation{Type: "refresh", State: &refreshed}
		if follow.ModerationExpiresAt != nil {
			mutation.ModerationExpiresAt = *follow.ModerationExpiresAt
		}
		if _, err := s.store.ProjectState(ctx, follow.ChannelID, mutation); err != nil {
			return err
		}
	}

	if activeState != nil && activeState.Mode == "attack" && session == nil && activeState.RaidSessionID == "" {
		if activeState.TriggerEventID == follow.EventID {
			if err := s.sendDefenseMessage(ctx, follow.ChannelID, settings, "attack", activeState); err != nil {
				return err
			}
		}
		if durable && activeState.TriggerEventID == follow.EventID {
			if err := s.banTrackedFollows(ctx, follow.ChannelID, true, nil, defaultBanReason, nil); err != nil {
				return err
			}
		} else {
			if err := s.banFollow(ctx, follow.ChannelID, follow.EventID, defaultBanReason, durable); err != nil {
				return err
			}
		}
		return nil
	}

	attackThreshold := math.Inf(1)
	if settings.AttackThreshold != nil {
		attackThreshold = float64(*settings.AttackThreshold)
	} else if !raidProtected && settings.AttackModeEnabled && s.baseline != nil {
		threshold, err := s.baseline.DefenseAttackThreshold(ctx, follow.ChannelID)
		if err != nil {
			return err
		}
		if threshold != nil {
			attackThreshold = *threshold
		}
	}
	highestCount := float64(recentCount)
	if float64(waveCount) > highestCount {
		highestCount = float64(waveCount)
	}
	shouldAttack := !raidProtected && freshForDetection && settings.AttackModeEnabled && highestCount >= attackThreshold
	shouldProtect := freshForDetection && settings.ProtectionModeEnabled && highestCount >= float64(settings.ProtectionThresholdB)
	shouldSilent := freshForDetection && settings.SilentModeEnabled && recentCount >= settings.SilentThresholdX

	// A protection wave must still evaluate the higher attack threshold.
	if activeState != nil && activeState.Mode == "protection" && !raidProtected && !shouldAttack {
		if activeState.TriggerEventID == follow.EventID {
			if err := s.sendDefenseMessage(ctx, follow.ChannelID, settings, "protection", activeState); err != nil {
				return err
			}
		}
		return nil
	}
	if !freshForDetection {
		return nil
	}
	if shouldAttack && !raidProtected {
		if err := s.store.AddRecentWindowToTracked(ctx, follow.ChannelID, windowStart, now); err != nil {
			return err
		}
		reason := "sustained_attack_threshold"
		if float64(recentCount) >= attackThreshold {
			reason = "attack_threshold"
		}
		attackState, err := s.transitionMode(ctx, follow, settings, "attack", "threshold", reason, nil)
		if err != nil {
			return err
		}
		if attackState == nil {
			return nil
		}
		if err := s.sendDefenseMessage(ctx, follow.ChannelID, settings, "attack", attackState); err != nil {
			return err
		}
		return s.banTrackedFollows(ctx, follow.ChannelID, durable, nil, defaultBanReason, nil)
	}
	if shouldProtect {
		if err := s.store.AddRecentWindowToTracked(ctx, follow.ChannelID, windowStart, now); err != nil {
			return err
		}
		reason := "sustained_protection_threshold"
		if raidMarker {
			reason = "raid_protection_tracking"
		} else if recentCount >= settings.ProtectionThresholdB {
			reason = "protection_threshold"
		}
		protectionState, err := s.transitionMode(ctx, follow, settings, "protection", "threshold", reason, session)
		if err != nil {
			return err
		}
		if protectionState == nil {
			return nil
		}
		if !raidProtected {
			return s.sendDefenseMessage(ctx, follow.ChannelID, settings, "protection", protectionState)
		}
		return nil
	}
	if shouldSilent {
		if err := s.store.AddRecentWindowToTracked(ctx, follow.ChannelID, windowStart, now); err != nil {
			return err
		}
		_, err := s.transitionMode(ctx, follow, settings, "silent", "threshold", "silent_threshold", session)
		return err
	}
	return nil
}

func (s *Service) handleManualAttack(ctx context.Context, payload ManualAttackPayload) error {
	if s.actions == nil {
		return errors.New("follow defense actions are not configured")
	}
	cancelledThrough, err := s.actions.FollowDefenseCancelledThrough(ctx, payload.ChannelID)
	if err != nil {
		return err
	}
	if payload.TriggeredAt <= cancelledThrough {
		return nil
	}
	fallback := payload.ChannelName
	if fallback == "" {
		fallback = payload.ChannelLogin
	}
	settings, err := s.store.Settings(ctx, payload.ChannelID, fallback)
	if err != nil {
		return err
	}
	if !settings.Enabled || !settings.AttackModeEnabled {
		return nil
	}
	state, err := s.setManualAttackState(ctx, payload, settings)
	if err != nil {
		return err
	}
	if state == nil {
		return nil
	}
	if err := s.sendDefenseMessage(ctx, payload.ChannelID, settings, "attack", state); err != nil {
		return err
	}
	waveStartedAt := state.BurstStartedAt - settings.SilentWindowYSeconds*1000
	if err := s.banTrackedFollows(ctx, payload.ChannelID, false, &payload.TriggeredAt, defaultBanReason, &waveStartedAt); err != nil {
		return err
	}
	return s.persistAttackLog(ctx, state)
}

// ProcessFollowDefenseQueue processes at most QueueBatchSize due queue events.
// Malformed or missing entries are discarded; failures are rescheduled five
// seconds later and logged without blocking later entries.
func (s *Service) ProcessFollowDefenseQueue(ctx context.Context) (int, error) {
	now := s.nowMs()
	eventIDs, err := s.store.QueueDue(ctx, now, s.config.QueueBatchSize)
	if err != nil {
		return 0, err
	}
	if len(eventIDs) > s.config.QueueBatchSize {
		eventIDs = eventIDs[:s.config.QueueBatchSize]
	}
	processed := 0
	for _, eventID := range eventIDs {
		if ctx != nil {
			if err := ctx.Err(); err != nil {
				return processed, err
			}
		}
		raw, ok, err := s.store.QueueData(ctx, eventID)
		if err != nil {
			return processed, err
		}
		if !ok || raw == "" {
			if err := s.store.QueueRemove(ctx, eventID); err != nil {
				return processed, err
			}
			continue
		}
		parsedValue, parsed := doc.ParseJSONAny(raw)
		if !parsed || !platform.JSTruthy(parsedValue) {
			if err := s.store.QueueAck(ctx, eventID); err != nil {
				return processed, err
			}
			continue
		}
		eventType := ""
		var payloadValue any
		if object, objectOK := parsedValue.(map[string]any); objectOK {
			if typeValue, exists := object["type"]; exists {
				if text, textOK := typeValue.(string); textOK {
					eventType = text
				}
			}
			payloadValue = object["payload"]
		}
		channelID := ""
		if payloadObject, payloadOK := payloadValue.(map[string]any); payloadOK {
			if channelValue, exists := payloadObject["channelID"]; exists {
				if text, textOK := channelValue.(string); textOK {
					channelID = text
				}
			}
		}
		runErr := func() error {
			switch eventType {
			case "follow":
				if payloadValue == nil {
					return errors.New("Invalid follow defense queue payload")
				}
				encoded, err := marshalNoEscape(payloadValue)
				if err != nil {
					return err
				}
				var follow FollowPayload
				if err := json.Unmarshal(encoded, &follow); err != nil {
					return err
				}
				return s.handleFollowEvent(ctx, follow, nil, false)
			case "manual_attack":
				if payloadValue == nil {
					return errors.New("Invalid follow defense manual attack payload")
				}
				encoded, err := marshalNoEscape(payloadValue)
				if err != nil {
					return err
				}
				var payload ManualAttackPayload
				if err := json.Unmarshal(encoded, &payload); err != nil {
					return err
				}
				return s.handleManualAttack(ctx, payload)
			default:
				return nil
			}
		}()
		if runErr != nil {
			if ctx != nil {
				if err := ctx.Err(); err != nil {
					return processed, err
				}
			}
			if err := s.store.QueueRetry(ctx, eventID, s.nowMs()+5000); err != nil {
				return processed, err
			}
			fields := map[string]any{
				"function":  "processFollowDefenseQueue.event",
				"eventID":   eventID,
				"eventType": eventType,
				"error":     runErr.Error(),
			}
			s.log(ctx, platform.LogLevelError, "Follow defense queue event failed", fields, platform.LogOptions{
				Destination: platform.LogDestinationBoth,
				ChannelID:   channelID,
			})
			continue
		}
		if err := s.store.QueueAck(ctx, eventID); err != nil {
			return processed, err
		}
		processed++
	}
	return processed, nil
}

// ExpireFollowDefenseModes persists one attack log and resets expired modes.
// Persistence errors retain state/index for the next tick; project repair
// errors abort the tick like the baseline.
func (s *Service) ExpireFollowDefenseModes(ctx context.Context) (int, error) {
	now := s.nowMs()
	channelIDs, err := s.store.ActiveChannels(ctx, now)
	if err != nil {
		return 0, err
	}
	expired := 0
	for _, channelID := range channelIDs {
		if ctx != nil {
			if err := ctx.Err(); err != nil {
				return expired, err
			}
		}
		projected, err := s.store.ProjectState(ctx, channelID, StateMutation{Type: "repair"})
		if err != nil {
			return expired, err
		}
		state := projected.State
		if state == nil || state.ExpiresAt > now {
			continue
		}
		failed := func(operationErr error) {
			s.log(ctx, platform.LogLevelWarn, "Follow defense mode expiry failed", map[string]any{
				"function":  "expireFollowDefenseModes",
				"channelID": channelID,
				"error":     operationErr.Error(),
			}, platform.LogOptions{Destination: platform.LogDestinationBoth, ChannelID: channelID})
		}
		if err := s.persistAttackLog(ctx, state); err != nil {
			failed(err)
			continue
		}
		reset, err := s.store.ProjectState(ctx, channelID, StateMutation{Type: "reset", Token: projected.Token})
		if err != nil {
			failed(err)
			continue
		}
		if reset.Changed {
			expired++
		}
	}
	return expired, nil
}

func (s *Service) ApplyRaidSessionMarker(ctx context.Context, marker RaidMarker) error {
	return s.store.ApplyRaidSessionMarker(ctx, marker)
}

func (s *Service) UserExists(ctx context.Context, channelID string) (bool, error) {
	return s.store.UserExists(ctx, channelID)
}
