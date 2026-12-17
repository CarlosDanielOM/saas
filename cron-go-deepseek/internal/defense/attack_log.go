package defense

import (
	"context"
	"errors"
	"math"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/doc"
	"dimacron/internal/wire"
)

func (s *Service) buildTrackedFollowsForLog(ctx context.Context, channelID string) ([]AttackTrackedFollow, error) {
	eventIDs, err := s.store.TrackedEventIDs(ctx, channelID, s.nowMs())
	if err != nil {
		return nil, err
	}
	tracked := make([]AttackTrackedFollow, 0, len(eventIDs))
	for _, eventID := range eventIDs {
		if ctx != nil {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		follow, err := s.store.GetFollowPayload(ctx, channelID, eventID)
		if err != nil {
			return nil, err
		}
		if follow == nil {
			continue
		}
		banResult, err := s.getCachedBanResult(ctx, channelID, eventID)
		if err != nil {
			return nil, err
		}
		followedAtMs, ok := doc.ParseJSDateMs(follow.FollowedAt)
		if !ok {
			return nil, errors.New("Invalid follow occurrence time in attack log")
		}
		entry := AttackTrackedFollow{
			EventID:       eventID,
			FollowerID:    follow.FollowerID,
			FollowerLogin: follow.FollowerLogin,
			FollowerName:  follow.FollowerName,
			FollowedAt:    time.UnixMilli(followedAtMs).UTC(),
			Banned:        false,
		}
		if banResult != nil {
			entry.Banned = banResult.Banned
			if banResult.Status != nil {
				status := *banResult.Status
				entry.BanStatus = &status
			}
			if banResult.Message != nil {
				message := *banResult.Message
				entry.BanMessage = &message
			}
		}
		tracked = append(tracked, entry)
	}
	return tracked, nil
}

func (s *Service) persistAttackLog(ctx context.Context, state *FollowDefenseState) error {
	if state == nil {
		return nil
	}
	// Expiry can retry after either Mongo write or a failed Redis reset. Deduplicate each durable effect.
	identityTail := any([]any{"legacy", state.ModeStartedAt})
	if state.Version != "" {
		identityTail = []any{"version", state.Version}
	}
	identity, err := marshalNoEscape([]any{"follow-defense-state", state.ChannelID, identityTail})
	if err != nil {
		return err
	}
	id, err := bson.ObjectIDFromHex(wire.SHA256Hex(identity)[:24])
	if err != nil {
		return err
	}
	found, err := s.store.FindAttackLog(ctx, id)
	if err != nil {
		return err
	}
	log := found
	if log == nil {
		trackedFollows, err := s.buildTrackedFollowsForLog(ctx, state.ChannelID)
		if err != nil {
			return err
		}
		if len(trackedFollows) == 0 {
			return nil
		}
		raidMarker, err := s.getRaidMarker(ctx, state.ChannelID)
		if err != nil {
			return err
		}
		durationSeconds := int64(math.Max(1, math.Round(float64(s.nowMs()-state.BurstStartedAt)/1000)))
		velocity := math.Round((float64(len(trackedFollows))/float64(durationSeconds))*100) / 100
		modeTriggered := state.Mode
		if modeTriggered == "normal" {
			modeTriggered = "silent"
		}
		now := s.nowMs()
		created := time.UnixMilli(now).UTC()
		log = &AttackLog{
			ID:                 id,
			TargetChannelID:    state.ChannelID,
			TargetChannelLogin: state.ChannelLogin,
			TargetChannelName:  state.ChannelName,
			ModeTriggered:      modeTriggered,
			TriggeredBy:        state.TriggeredBy,
			TotalFollows:       int64(len(trackedFollows)),
			Velocity:           velocity,
			DurationSeconds:    durationSeconds,
			IsRaid:             raidMarker != nil,
			TrackedFollows:     trackedFollows,
			IsHateRaid:         state.TriggeredBy == "manual" && raidMarker != nil,
			CreatedAt:          created,
			UpdatedAt:          created,
		}
		if raidMarker != nil {
			log.RaidInfo = &AttackRaidInfo{
				RaiderChannelID:    raidMarker.RaiderChannelID,
				RaiderChannelLogin: raidMarker.RaiderChannelLogin,
				RaiderChannelName:  raidMarker.RaiderChannelName,
				RaidViewers:        raidMarker.RaidViewers,
			}
		}
		saved, err := s.store.CreateAttackLog(ctx, id, log)
		if err != nil {
			return err
		}
		log = saved
	}
	eventIDs := make([]string, 0, len(log.TrackedFollows))
	for _, follow := range log.TrackedFollows {
		eventIDs = append(eventIDs, follow.EventID)
	}
	if s.actions == nil {
		return errors.New("follow defense actions are not configured")
	}
	if err := s.actions.RefreshFollowDefenseLogActions(ctx, state.ChannelID, eventIDs); err != nil {
		return err
	}
	// The saved log freezes classification and source identity, even if the raid marker or tracked payloads expired.
	if log.IsHateRaid && log.RaidInfo != nil {
		if err := s.store.UpdateHateRaidSource(ctx, id, log); err != nil {
			return err
		}
	}
	return nil
}
