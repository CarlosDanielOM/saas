package defense

import (
	"context"
	"errors"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"dimacron/internal/platform"
)

type actionEnqueueRecord struct {
	ID             string
	ChannelID      string
	EventID        string
	Kind           string
	FollowerID     string
	Authorization  string
	RaidSessionID  string
	RaidFollowerID string
	RaidRequestID  string
	Reason         string
	Message        string
	Mode           string
	AuthorizedAt   time.Time
	FollowedAt     *time.Time
	ExpiresAt      *time.Time
	DelayMs        int64
}

func actionInsertFields(record actionEnqueueRecord, expiresAt, now time.Time) bson.M {
	authorization := record.Authorization
	if authorization == "" {
		authorization = ActionAuthorizationAutomatic
	}
	status := ActionStatusPending
	fields := bson.M{
		"_id":            record.ID,
		"channelID":      record.ChannelID,
		"eventID":        record.EventID,
		"kind":           record.Kind,
		"followerID":     record.FollowerID,
		"authorization":  authorization,
		"raidSessionID":  record.RaidSessionID,
		"raidFollowerID": record.RaidFollowerID,
		"raidRequestID":  record.RaidRequestID,
		"reason":         record.Reason,
		"message":        record.Message,
		"mode":           record.Mode,
		"authorizedAt":   record.AuthorizedAt.UTC(),
		"status":         status,
		"nextAttemptAt":  now.Add(time.Duration(record.DelayMs) * time.Millisecond).UTC(),
		"lockedUntil":    ActionEpoch(),
		"leaseToken":     "",
		"attempts":       int64(0),
		"failures":       int64(0),
		"lastStatus":     int64(0),
		"lastMessage":    "",
		"completedAt":    nil,
		"expiresAt":      expiresAt.UTC(),
		"purgeAt":        now.Add(7 * 24 * time.Hour).UTC(),
		"auditPending":   false,
		"createdAt":      now.UTC(),
	}
	if record.FollowedAt != nil {
		fields["followedAt"] = record.FollowedAt.UTC()
	}
	return fields
}

func actionEnqueueWrite(ctx context.Context, db *mongo.Database, record actionEnqueueRecord, now time.Time) error {
	expiresAt := now.Add(time.Duration(ActionHorizonMs) * time.Millisecond)
	if record.ExpiresAt != nil {
		expiresAt = *record.ExpiresAt
	}
	if err := ActionRetainControl(ctx, db, record.ChannelID, expiresAt); err != nil {
		return err
	}
	actions := platform.JournaledCollection(db, ActionCollection)
	update := bson.M{
		"$setOnInsert": actionInsertFields(record, expiresAt, now),
		"$set":         bson.M{"updatedAt": now.UTC()},
	}
	_, err := actions.UpdateOne(ctx, bson.M{"_id": record.ID}, update, options.UpdateOne().SetUpsert(true))
	if err != nil && mongo.IsDuplicateKeyError(err) {
		exists, existsErr := actions.CountDocuments(ctx, bson.M{"_id": record.ID})
		if existsErr != nil {
			return existsErr
		}
		if exists == 0 {
			return err
		}
		return nil
	}
	return err
}

// ActionEnqueueFollowDefenseBan ports enqueueFollowDefenseBan(follow, reason,
// authorizedAt). authorizedAtMs is the optional numeric authorizedAt; nil
// uses follow.followedAt. It silently drops stale/future occurrences like the
// baseline and rejects missing identities.
func ActionEnqueueFollowDefenseBan(ctx context.Context, db *mongo.Database, follow ActionFollowPayload, reason string, authorizedAtMs *int64, now time.Time) error {
	occurredAt, ok := parseActionDate(follow.FollowedAt)
	if !ok {
		return nil
	}
	nowMs := now.UnixMilli()
	if occurredAt > nowMs || occurredAt+60_000 <= nowMs {
		return nil
	}
	if follow.ChannelID == "" || follow.EventID == "" || follow.FollowerID == "" {
		return errors.New("Invalid defense ban identity")
	}
	authorized := occurredAt
	if authorizedAtMs != nil {
		authorized = *authorizedAtMs
	}
	mode := "protection"
	if strings.Contains(reason, "attack") {
		mode = "attack"
	}
	delay := int64(0)
	if follow.ModerationExpiresAt != nil && *follow.ModerationExpiresAt != 0 {
		delay = 2000
	}
	followedAt := actionDate(occurredAt)
	return actionEnqueueWrite(ctx, db, actionEnqueueRecord{
		ID:            DefenseActionID(follow.ChannelID, follow.EventID),
		ChannelID:     follow.ChannelID,
		EventID:       follow.EventID,
		Kind:          ActionKindBan,
		FollowerID:    follow.FollowerID,
		Authorization: ActionAuthorizationAutomatic,
		Reason:        reason,
		Mode:          mode,
		AuthorizedAt:  actionDate(authorized),
		FollowedAt:    &followedAt,
		DelayMs:       delay,
	}, now)
}

// ActionEnqueueFollowDefenseBans ports enqueueFollowDefenseBans(follows,
// reason, authorizedAt) with its bounded fresh-window filter and idempotent
// bulk upserts.
func ActionEnqueueFollowDefenseBans(ctx context.Context, db *mongo.Database, follows []ActionFollowPayload, reason string, authorizedAtMs *int64, now time.Time) error {
	if len(follows) == 0 {
		return nil
	}
	nowMs := now.UnixMilli()
	manual := authorizedAtMs != nil
	if manual && (*authorizedAtMs > nowMs || *authorizedAtMs+60_000 <= nowMs) {
		return nil
	}
	authorizedTruthy := manual && *authorizedAtMs != 0
	type freshFollow struct {
		payload ActionFollowPayload
		timeMs  int64
	}
	fresh := make([]freshFollow, 0, len(follows))
	for _, follow := range follows {
		timeMs, ok := parseActionDate(follow.FollowedAt)
		if !ok || timeMs > nowMs {
			continue
		}
		if manual {
			if timeMs > *authorizedAtMs {
				continue
			}
		} else if timeMs+60_000 <= nowMs {
			continue
		}
		fresh = append(fresh, freshFollow{payload: follow, timeMs: timeMs})
	}
	if len(fresh) == 0 {
		return nil
	}
	channelID := fresh[0].payload.ChannelID
	for _, follow := range fresh {
		if follow.payload.ChannelID != channelID || follow.payload.EventID == "" || follow.payload.FollowerID == "" {
			return errors.New("Invalid defense wave identity")
		}
	}
	expiresAt := now.Add(time.Duration(ActionHorizonMs) * time.Millisecond)
	if err := ActionRetainControl(ctx, db, channelID, expiresAt); err != nil {
		return err
	}
	mode := "protection"
	if strings.Contains(reason, "attack") {
		mode = "attack"
	}
	authorization := ActionAuthorizationAutomatic
	if authorizedTruthy {
		authorization = ActionAuthorizationManual
	}
	actions := platform.JournaledCollection(db, ActionCollection)
	models := make([]mongo.WriteModel, 0, len(fresh))
	for _, follow := range fresh {
		authorizedAt := follow.timeMs
		if manual {
			authorizedAt = *authorizedAtMs
		}
		delay := int64(0)
		if !authorizedTruthy && follow.payload.ModerationExpiresAt != nil && *follow.payload.ModerationExpiresAt != 0 {
			delay = 2000
		}
		followedAt := actionDate(follow.timeMs)
		fields := actionInsertFields(actionEnqueueRecord{
			ID:            DefenseActionID(channelID, follow.payload.EventID),
			ChannelID:     channelID,
			EventID:       follow.payload.EventID,
			Kind:          ActionKindBan,
			FollowerID:    follow.payload.FollowerID,
			Authorization: authorization,
			Reason:        reason,
			Mode:          mode,
			AuthorizedAt:  actionDate(authorizedAt),
			FollowedAt:    &followedAt,
			DelayMs:       delay,
		}, expiresAt, now)
		models = append(models, mongo.NewUpdateOneModel().
			SetFilter(bson.M{"_id": fields["_id"]}).
			SetUpdate(bson.M{
				"$setOnInsert": fields,
				"$set":         bson.M{"updatedAt": now.UTC()},
			}).
			SetUpsert(true))
	}
	_, err := actions.BulkWrite(ctx, models, options.BulkWrite().SetOrdered(false))
	return err
}

// ActionEnqueueFollowDefenseAnnouncement ports
// enqueueFollowDefenseAnnouncement(channelID,eventID,mode,message,authorizedAt).
func ActionEnqueueFollowDefenseAnnouncement(ctx context.Context, db *mongo.Database, channelID, eventID, mode, message string, authorizedAtMs int64, now time.Time) error {
	return actionEnqueueWrite(ctx, db, actionEnqueueRecord{
		ID:           DefenseActionID(channelID, eventID, ActionKindAnnouncement),
		ChannelID:    channelID,
		EventID:      eventID,
		Kind:         ActionKindAnnouncement,
		Message:      message,
		Mode:         mode,
		AuthorizedAt: actionDate(authorizedAtMs),
	}, now)
}

// ActionEnqueueRaidSessionBan ports enqueueRaidSessionBan(follower, request).
func ActionEnqueueRaidSessionBan(ctx context.Context, db *mongo.Database, follower ActionRaidFollower, request ActionRaidRequest, now time.Time) error {
	expiresAt := request.ExpiresAt
	return actionEnqueueWrite(ctx, db, actionEnqueueRecord{
		ID:             DefenseActionID(follower.ChannelID, request.ID+":"+follower.UserID),
		ChannelID:      follower.ChannelID,
		EventID:        follower.EventID,
		Kind:           ActionKindBan,
		FollowerID:     follower.UserID,
		Authorization:  ActionAuthorizationManual,
		RaidSessionID:  follower.SessionID,
		RaidFollowerID: follower.ID,
		RaidRequestID:  request.ID,
		Reason:         "DimaBot confirmed raid session moderation",
		Mode:           "attack",
		AuthorizedAt:   request.RequestedAt,
		FollowedAt:     &follower.FollowedAt,
		ExpiresAt:      &expiresAt,
	}, now)
}
