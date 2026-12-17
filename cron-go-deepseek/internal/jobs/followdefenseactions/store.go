package followdefenseactions

import (
	"context"
	"errors"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/writeconcern"

	"dimacron/internal/defense"
	"dimacron/internal/doc"
	"dimacron/internal/integrations/growth"
	"dimacron/internal/platform"
)

type store struct {
	env           *platform.Env
	db            *mongo.Database
	actions       *mongo.Collection
	controls      *mongo.Collection
	settings      *mongo.Collection
	attackLogs    *mongo.Collection
	raidFollowers *mongo.Collection
	raidRequests  *mongo.Collection
}

func journaledCollection(db *mongo.Database, name string) *mongo.Collection {
	journal := true
	return db.Collection(name, options.Collection().SetWriteConcern(&writeconcern.WriteConcern{W: 1, Journal: &journal}))
}

func newStore(env *platform.Env, db *mongo.Database) *store {
	return &store{
		env:           env,
		db:            db,
		actions:       journaledCollection(db, defense.ActionCollection),
		controls:      journaledCollection(db, defense.ActionControlCollection),
		settings:      db.Collection(defense.ActionSettingsCollection),
		attackLogs:    journaledCollection(db, defense.ActionAttackLogCollection),
		raidFollowers: journaledCollection(db, defense.ActionRaidFollowerCollection),
		raidRequests:  journaledCollection(db, defense.ActionRaidRequestCollection),
	}
}

func (s *store) Now() time.Time {
	if s.env != nil && s.env.Clock != nil {
		return s.env.Clock.Now()
	}
	return time.Now()
}

func (s *store) RetainControl(ctx context.Context, channelID string, expiresAt time.Time) error {
	return defense.ActionRetainControl(ctx, s.db, channelID, expiresAt)
}

func (s *store) ClaimExecutor(ctx context.Context, now time.Time, token string, leaseUntil time.Time) (ExecutorControl, bool, error) {
	filter := bson.M{
		"_id":           defense.ActionExecutorID,
		"lockedUntil":   bson.M{"$lte": now.UTC()},
		"nextAllowedAt": bson.M{"$lte": now.UTC()},
	}
	update := bson.M{"$set": bson.M{"leaseToken": token, "lockedUntil": leaseUntil.UTC()}}
	var raw bson.M
	err := s.controls.FindOneAndUpdate(ctx, filter, update,
		options.FindOneAndUpdate().SetReturnDocument(options.After)).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return ExecutorControl{}, false, nil
	}
	if err != nil {
		return ExecutorControl{}, false, err
	}
	return ExecutorControl{
		RatePerSecond: doc.Float(raw, "ratePerSecond"),
		SuccessStreak: int(doc.Int(raw, "successStreak")),
		LockedUntil:   doc.Time(raw, "lockedUntil"),
		LeaseToken:    doc.String(raw, "leaseToken"),
	}, true, nil
}

func (s *store) ReleaseExecutor(ctx context.Context, token string, now time.Time) error {
	_, err := s.controls.UpdateOne(ctx, bson.M{
		"_id": defense.ActionExecutorID, "leaseToken": token,
		"lockedUntil": bson.M{"$gt": now.UTC()},
	}, bson.M{"$set": bson.M{"lockedUntil": defense.ActionEpoch(), "leaseToken": ""}})
	return err
}

func (s *store) ExpireActions(ctx context.Context, now time.Time) error {
	_, err := s.actions.UpdateMany(ctx, bson.M{
		"status":      bson.M{"$in": []string{defense.ActionStatusPending, defense.ActionStatusProcessing}},
		"expiresAt":   bson.M{"$lte": now.UTC()},
		"lockedUntil": bson.M{"$lte": now.UTC()},
	}, bson.M{"$set": bson.M{
		"status":      defense.ActionStatusExpired,
		"completedAt": now.UTC(),
		"lastMessage": "Moderation deadline elapsed",
		"updatedAt":   now.UTC(),
	}})
	return err
}

func (s *store) ListDueChannels(ctx context.Context, now time.Time, limit int) ([]ChannelControl, error) {
	cursor, err := s.controls.Find(ctx, bson.M{
		"_id":           bson.M{"$ne": defense.ActionExecutorID},
		"pendingUntil":  bson.M{"$gt": now.UTC()},
		"nextAllowedAt": bson.M{"$lte": now.UTC()},
	}, options.Find().
		SetSort(bson.D{{Key: "lastServedAt", Value: 1}, {Key: "_id", Value: 1}}).
		SetLimit(int64(limit)))
	if err != nil {
		return nil, err
	}
	defer cursor.Close(context.Background())
	var rows []bson.M
	if err := cursor.All(ctx, &rows); err != nil {
		return nil, err
	}
	channels := make([]ChannelControl, 0, len(rows))
	for _, raw := range rows {
		channels = append(channels, ChannelControl{
			ID:            doc.String(raw, "_id"),
			RatePerSecond: doc.Float(raw, "ratePerSecond"),
			SuccessStreak: int(doc.Int(raw, "successStreak")),
		})
	}
	return channels, nil
}

func (s *store) ClaimAction(ctx context.Context, channelID string, now time.Time, token string, leaseUntil time.Time) (*defense.ActionDocument, error) {
	filter := bson.M{
		"channelID":     channelID,
		"expiresAt":     bson.M{"$gt": now.UTC()},
		"nextAttemptAt": bson.M{"$lte": now.UTC()},
		"$or": []bson.M{
			{"status": defense.ActionStatusPending},
			{"status": defense.ActionStatusProcessing, "lockedUntil": bson.M{"$lte": now.UTC()}},
		},
	}
	update := bson.M{
		"$set": bson.M{
			"status":      defense.ActionStatusProcessing,
			"leaseToken":  token,
			"lockedUntil": leaseUntil.UTC(),
			"updatedAt":   now.UTC(),
		},
		"$inc": bson.M{"attempts": int64(1)},
	}
	var raw bson.M
	err := s.actions.FindOneAndUpdate(ctx, filter, update,
		options.FindOneAndUpdate().
			SetSort(bson.D{{Key: "createdAt", Value: 1}, {Key: "_id", Value: 1}}).
			SetReturnDocument(options.After)).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return defense.ActionFromDocument(raw), nil
}

func (s *store) MarkChannelServed(ctx context.Context, channelID string, now time.Time, delayMs int64) error {
	nextAllowed := now.Add(time.Duration(delayMs) * time.Millisecond)
	_, err := s.controls.UpdateOne(ctx, bson.M{"_id": channelID}, bson.M{
		"$set": bson.M{"lastServedAt": now.UTC()},
		"$max": bson.M{"nextAllowedAt": nextAllowed.UTC()},
	})
	return err
}

func optionalBoolField(raw bson.M, key string) *bool {
	value, ok := raw[key]
	if !ok {
		return nil
	}
	typed, ok := value.(bool)
	if !ok {
		return nil
	}
	return &typed
}

func (s *store) Settings(ctx context.Context, channelID string) (*defense.ActionSettings, error) {
	var raw bson.M
	err := s.settings.FindOne(ctx, bson.M{"channelID": channelID}).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &defense.ActionSettings{
		Enabled:               optionalBoolField(raw, "enabled"),
		ProtectionModeEnabled: optionalBoolField(raw, "protectionModeEnabled"),
		AttackModeEnabled:     optionalBoolField(raw, "attackModeEnabled"),
	}, nil
}

func (s *store) CancelledThrough(ctx context.Context, channelID string) (int64, error) {
	return defense.ActionCancelledThrough(ctx, s.db, channelID)
}

func (s *store) exists(ctx context.Context, collection *mongo.Collection, filter bson.M) (bool, error) {
	var raw bson.M
	err := collection.FindOne(ctx, filter, options.FindOne().SetProjection(bson.M{"_id": 1})).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func (s *store) RaidFollowerExists(ctx context.Context, channelID, sessionID, userID string) (bool, error) {
	return s.exists(ctx, s.raidFollowers, bson.M{
		"channelID": channelID, "sessionID": sessionID, "userID": userID,
	})
}

func (s *store) RaidRequestActive(ctx context.Context, requestID string, authorizedAt time.Time) (bool, error) {
	return s.exists(ctx, s.raidRequests, bson.M{
		"_id": requestID, "status": bson.M{"$ne": "cancelled"}, "requestedAt": authorizedAt.UTC(),
	})
}

func (s *store) FindRaidSession(ctx context.Context, channelID string, atMs int64, now time.Time) (bool, error) {
	session, err := defense.ActionFindRaidSession(ctx, s.db, channelID, atMs, now)
	if err != nil {
		return false, err
	}
	return session != nil, nil
}

func (s *store) ReserveExecutor(ctx context.Context, token string, now time.Time, nextAllowedAt time.Time) (bool, error) {
	result, err := s.controls.UpdateOne(ctx, bson.M{
		"_id": defense.ActionExecutorID, "leaseToken": token,
		"lockedUntil": bson.M{"$gt": now.UTC()},
	}, bson.M{"$max": bson.M{"nextAllowedAt": nextAllowedAt.UTC()}})
	if err != nil {
		return false, err
	}
	return result.MatchedCount > 0, nil
}

func (s *store) SaveGlobalPacing(ctx context.Context, token string, pacing defense.ActionPacingResult, now time.Time, nextAllowedAt time.Time) (bool, error) {
	result, err := s.controls.UpdateOne(ctx, bson.M{
		"_id": defense.ActionExecutorID, "leaseToken": token,
		"lockedUntil": bson.M{"$gt": now.UTC()},
	}, bson.M{
		"$set": bson.M{"ratePerSecond": pacing.RatePerSecond, "successStreak": int64(pacing.SuccessStreak)},
		"$max": bson.M{"nextAllowedAt": nextAllowedAt.UTC()},
	})
	if err != nil {
		return false, err
	}
	return result.MatchedCount > 0, nil
}

func (s *store) SaveChannelPacing(ctx context.Context, channelID string, pacing defense.ActionPacingResult, nextAllowedAt time.Time) error {
	_, err := s.controls.UpdateOne(ctx, bson.M{"_id": channelID}, bson.M{
		"$set": bson.M{"ratePerSecond": pacing.RatePerSecond, "successStreak": int64(pacing.SuccessStreak)},
		"$max": bson.M{"nextAllowedAt": nextAllowedAt.UTC()},
	})
	return err
}

func (s *store) actionFence(actionID, token string, now time.Time) bson.M {
	return bson.M{
		"_id": actionID, "leaseToken": token, "status": defense.ActionStatusProcessing,
		"lockedUntil": bson.M{"$gt": now.UTC()},
	}
}

func (s *store) CancelClaimedAction(ctx context.Context, action *defense.ActionDocument, token, status string, now time.Time) error {
	_, err := s.actions.UpdateOne(ctx, s.actionFence(action.ID, token, now), bson.M{"$set": bson.M{
		"status":      status,
		"completedAt": now.UTC(),
		"lastMessage": "Cancelled or expired before execution",
		"updatedAt":   now.UTC(),
	}})
	return err
}

func (s *store) SaveOutcome(ctx context.Context, action *defense.ActionDocument, token string, update OutcomeUpdate, now time.Time) (bool, error) {
	var completedAt any
	if update.CompletedAt != nil {
		completedAt = update.CompletedAt.UTC()
	} else {
		completedAt = nil
	}
	result, err := s.actions.UpdateOne(ctx, s.actionFence(action.ID, token, now), bson.M{"$set": bson.M{
		"status":        update.Status,
		"failures":      int64(update.Failures),
		"nextAttemptAt": update.NextAttemptAt.UTC(),
		"lockedUntil":   defense.ActionEpoch(),
		"leaseToken":    "",
		"lastStatus":    int64(update.LastStatus),
		"lastMessage":   update.LastMessage,
		"completedAt":   completedAt,
		"auditPending":  update.AuditPending,
		"updatedAt":     now.UTC(),
	}})
	if err != nil {
		return false, err
	}
	return result.MatchedCount > 0, nil
}

func (s *store) Execute(ctx context.Context, action *defense.ActionDocument) (defense.ActionBanResponse, error) {
	logFn := func(ctx context.Context, level, message string, fields map[string]any) {
		if s.env == nil || s.env.Log == nil {
			return
		}
		_ = s.env.Log.Log(ctx, level, workerName, message, fields, platform.LogOptions{
			Destination: platform.LogDestinationConsole,
		})
	}
	var twitch platform.Twitch
	var clock platform.Clock
	if s.env != nil {
		twitch = s.env.Twitch
		clock = s.env.Clock
	}
	if action.Kind == defense.ActionKindBan {
		return defense.ActionBan(ctx, twitch, clock, action.ChannelID, action.FollowerID,
			defense.ActionBotAccountID, action.Reason, logFn), nil
	}
	return defense.ActionSendChat(ctx, twitch, action.ChannelID, action.Message, logFn), nil
}

type moderationRecorder interface {
	RecordModerationApplied(ctx context.Context, channelID string, input growth.ModerationAppliedInput)
}

func (s *store) RecordModerationApplied(ctx context.Context, action *defense.ActionDocument, occurredAt time.Time) {
	defer func() { _ = recover() }()
	if s.env == nil || s.env.Growth == nil || action == nil {
		return
	}
	recorder, ok := s.env.Growth.(moderationRecorder)
	if !ok {
		return
	}
	receipt, ok := growth.GrowthReceipt(action.ID)
	if !ok {
		return
	}
	reason := "follow_bot"
	if action.RaidSessionID != "" {
		reason = "raid"
	}
	initiator := "automatic"
	if action.Authorization == defense.ActionAuthorizationManual {
		initiator = "manual"
	}
	recorder.RecordModerationApplied(ctx, action.ChannelID, growth.ModerationAppliedInput{
		Action:     "ban",
		Reason:     reason,
		Initiator:  initiator,
		Receipt:    receipt,
		OccurredAt: occurredAt,
	})
}

func (s *store) ReconcileLogs(ctx context.Context, now time.Time) error {
	return defense.ActionReconcileLogs(ctx, s.db, now)
}
