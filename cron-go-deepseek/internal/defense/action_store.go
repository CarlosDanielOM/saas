package defense

import (
	"context"
	"errors"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/writeconcern"

	"dimacron/internal/doc"
)

func actionJournaledCollection(db *mongo.Database, name string) *mongo.Collection {
	journal := true
	return db.Collection(name, options.Collection().SetWriteConcern(&writeconcern.WriteConcern{W: 1, Journal: &journal}))
}

// ActionRetainControl is retainControl(channelID, expiresAt): insert the
// schema defaults and raise pendingUntil atomically, tolerating a duplicate
// concurrent insert.
func ActionRetainControl(ctx context.Context, db *mongo.Database, channelID string, expiresAt time.Time) error {
	controls := actionJournaledCollection(db, ActionControlCollection)
	epoch := ActionEpoch()
	defaults := bson.M{
		"cancelledThrough": epoch,
		"nextAllowedAt":    epoch,
		"lastServedAt":     epoch,
		"ratePerSecond":    int64(5),
		"successStreak":    int64(0),
		"lockedUntil":      epoch,
		"leaseToken":       "",
	}
	update := bson.M{
		"$max":         bson.M{"pendingUntil": expiresAt.UTC()},
		"$setOnInsert": defaults,
	}
	_, err := controls.UpdateOne(ctx, bson.M{"_id": channelID}, update, options.UpdateOne().SetUpsert(true))
	if err != nil && mongo.IsDuplicateKeyError(err) {
		_, err = controls.UpdateOne(ctx, bson.M{"_id": channelID}, bson.M{"$max": bson.M{"pendingUntil": expiresAt.UTC()}})
	}
	return err
}

func actionOptionalTime(raw bson.M, key string) *time.Time {
	value := doc.Get(raw, key)
	if value == nil {
		return nil
	}
	switch typed := value.(type) {
	case time.Time:
		copied := typed
		return &copied
	case *time.Time:
		if typed == nil {
			return nil
		}
		copied := *typed
		return &copied
	case bson.DateTime:
		copied := typed.Time()
		return &copied
	default:
		return nil
	}
}

// ActionFromDocument decodes a lean follow_defense_actions document.
func ActionFromDocument(raw bson.M) *ActionDocument {
	return actionFromDoc(raw)
}

func actionFromDoc(raw bson.M) *ActionDocument {
	if raw == nil {
		return nil
	}
	action := &ActionDocument{
		ID:             doc.String(raw, "_id"),
		ChannelID:      doc.String(raw, "channelID"),
		EventID:        doc.String(raw, "eventID"),
		Kind:           doc.String(raw, "kind"),
		FollowerID:     doc.String(raw, "followerID"),
		Authorization:  doc.String(raw, "authorization"),
		RaidSessionID:  doc.String(raw, "raidSessionID"),
		RaidFollowerID: doc.String(raw, "raidFollowerID"),
		RaidRequestID:  doc.String(raw, "raidRequestID"),
		Reason:         doc.String(raw, "reason"),
		Message:        doc.String(raw, "message"),
		Mode:           doc.String(raw, "mode"),
		AuthorizedAt:   doc.Time(raw, "authorizedAt"),
		FollowedAt:     actionOptionalTime(raw, "followedAt"),
		Status:         doc.String(raw, "status"),
		NextAttemptAt:  doc.Time(raw, "nextAttemptAt"),
		LockedUntil:    doc.Time(raw, "lockedUntil"),
		LeaseToken:     doc.String(raw, "leaseToken"),
		Attempts:       int(doc.Int(raw, "attempts")),
		Failures:       int(doc.Int(raw, "failures")),
		LastStatus:     int(doc.Int(raw, "lastStatus")),
		LastMessage:    doc.String(raw, "lastMessage"),
		CompletedAt:    actionOptionalTime(raw, "completedAt"),
		ExpiresAt:      doc.Time(raw, "expiresAt"),
		PurgeAt:        doc.Time(raw, "purgeAt"),
		AuditPending:   doc.Bool(raw, "auditPending"),
		CreatedAt:      doc.Time(raw, "createdAt"),
		UpdatedAt:      doc.Time(raw, "updatedAt"),
	}
	return action
}

// ActionCancelledThrough ports followDefenseCancelledThrough(channelID).
func ActionCancelledThrough(ctx context.Context, db *mongo.Database, channelID string) (int64, error) {
	controls := actionJournaledCollection(db, ActionControlCollection)
	var raw bson.M
	err := controls.FindOne(ctx, bson.M{"_id": channelID}).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	value := actionOptionalTime(raw, "cancelledThrough")
	if value == nil {
		return 0, nil
	}
	return value.UnixMilli(), nil
}

// ActionCancel port of cancelFollowDefenseActions(channelID).
func ActionCancel(ctx context.Context, db *mongo.Database, channelID string, now time.Time) error {
	controls := actionJournaledCollection(db, ActionControlCollection)
	actions := actionJournaledCollection(db, ActionCollection)
	if err := ActionRetainControl(ctx, db, channelID, ActionEpoch()); err != nil {
		return err
	}
	if _, err := controls.UpdateOne(ctx, bson.M{"_id": channelID},
		bson.M{"$max": bson.M{"cancelledThrough": now.UTC()}}); err != nil {
		return err
	}
	_, err := actions.UpdateMany(ctx,
		bson.M{"channelID": channelID, "status": ActionStatusPending, "authorizedAt": bson.M{"$lte": now.UTC()}},
		bson.M{"$set": bson.M{
			"status":      ActionStatusCancelled,
			"completedAt": now.UTC(),
			"lastMessage": "Cancelled by channel control",
			"updatedAt":   now.UTC(),
		}})
	return err
}

// ActionCounts ports getFollowDefenseActionCounts(channelID).
func ActionCounts(ctx context.Context, db *mongo.Database, channelID string) (map[string]int64, error) {
	actions := actionJournaledCollection(db, ActionCollection)
	pipeline := bson.A{
		bson.D{{Key: "$match", Value: bson.D{{Key: "channelID", Value: channelID}, {Key: "kind", Value: ActionKindBan}}}},
		bson.D{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: "$status"},
			{Key: "count", Value: bson.D{{Key: "$sum", Value: 1}}},
		}}},
	}
	queryCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	cursor, err := actions.Aggregate(queryCtx, pipeline)
	if err != nil {
		return nil, err
	}
	defer cursor.Close(context.Background())
	counts := map[string]int64{}
	for cursor.Next(queryCtx) {
		var row bson.M
		if err := cursor.Decode(&row); err != nil {
			return nil, err
		}
		counts[doc.String(row, "_id")] = doc.Int(row, "count")
	}
	if err := cursor.Err(); err != nil {
		return nil, err
	}
	return counts, nil
}

// ActionDurableBanResult ports getDurableFollowDefenseBanResult(channelID,eventID).
func ActionDurableBanResult(ctx context.Context, db *mongo.Database, channelID, eventID string) (*ActionBanResult, error) {
	actions := actionJournaledCollection(db, ActionCollection)
	var raw bson.M
	err := actions.FindOne(ctx, bson.M{"_id": DefenseActionID(channelID, eventID)}).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &ActionBanResult{
		Banned:  doc.String(raw, "status") == ActionStatusSucceeded,
		Status:  int(doc.Int(raw, "lastStatus")),
		Message: doc.String(raw, "lastMessage"),
	}, nil
}

// ActionRefreshLogActions ports refreshFollowDefenseLogActions(channelID,eventIDs).
func ActionRefreshLogActions(ctx context.Context, db *mongo.Database, channelID string, eventIDs []string, now time.Time) error {
	actions := actionJournaledCollection(db, ActionCollection)
	_, err := actions.UpdateMany(ctx,
		bson.M{"channelID": channelID, "eventID": bson.M{"$in": eventIDs}, "kind": ActionKindBan},
		bson.M{"$set": bson.M{"auditPending": true, "updatedAt": now.UTC()}})
	return err
}

// ActionRaidSession is the subset of raid_sessions used by action fencing.
type ActionRaidSession struct {
	ID           string
	ChannelID    string
	SessionID    string
	StartedAt    time.Time
	EndedAt      *time.Time
	CaptureUntil time.Time
	ExpiresAt    time.Time
}

// ActionFindRaidSession ports findRaidSession(channelID, atMs):
// the latest session starting at/before at that has not been purged and covers
// the follow instant before completion/capture boundary.
func ActionFindRaidSession(ctx context.Context, db *mongo.Database, channelID string, atMs int64, now time.Time) (*ActionRaidSession, error) {
	sessions := actionJournaledCollection(db, ActionRaidSessionCollection)
	at := ActionTruncMSToTime(atMs)
	var raw bson.M
	err := sessions.FindOne(ctx, bson.M{
		"channelID": channelID,
		"startedAt": bson.M{"$lte": at},
		"purgeAt":   bson.M{"$gt": now.UTC()},
	}, options.FindOne().SetSort(bson.D{{Key: "startedAt", Value: -1}, {Key: "_id", Value: -1}})).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	capture := doc.Time(raw, "captureUntil")
	ended := actionOptionalTime(raw, "endedAt")
	if atMs > capture.UnixMilli() {
		return nil, nil
	}
	if ended != nil && atMs >= ended.UnixMilli() {
		return nil, nil
	}
	id := doc.String(raw, "_id")
	session := &ActionRaidSession{
		ID:           id,
		ChannelID:    doc.String(raw, "channelID"),
		SessionID:    id,
		StartedAt:    doc.Time(raw, "startedAt"),
		EndedAt:      ended,
		CaptureUntil: capture,
		ExpiresAt:    doc.Time(raw, "expiresAt"),
	}
	return session, nil
}

func ActionTruncMSToTime(ms int64) time.Time {
	return time.UnixMilli(ms).UTC()
}

// ActionReconcileLogs ports reconcileFollowDefenseActionLogs(): repair up to
// 100 attack-log tracked-follow rows from durable action receipts.
func ActionReconcileLogs(ctx context.Context, db *mongo.Database, now time.Time) error {
	actions := actionJournaledCollection(db, ActionCollection)
	attacks := actionJournaledCollection(db, ActionAttackLogCollection)
	cursor, err := actions.Find(ctx, bson.M{"auditPending": true}, options.Find().SetLimit(100))
	if err != nil {
		return err
	}
	defer cursor.Close(context.Background())
	var rows []bson.M
	if err := cursor.All(ctx, &rows); err != nil {
		return err
	}
	for _, raw := range rows {
		action := actionFromDoc(raw)
		if action == nil {
			continue
		}
		update := bson.M{
			"$set": bson.M{
				"trackedFollows.$[follow].banned":     action.Status == ActionStatusSucceeded,
				"trackedFollows.$[follow].banStatus":  action.LastStatus,
				"trackedFollows.$[follow].banMessage": action.LastMessage,
				"updatedAt":                           now.UTC(),
			},
		}
		_, err := attacks.UpdateMany(ctx,
			bson.M{"targetChannelID": action.ChannelID, "trackedFollows.eventID": action.EventID},
			update,
			options.UpdateMany().SetArrayFilters([]interface{}{
				bson.M{"follow.eventID": action.EventID},
			}))
		if err != nil {
			return err
		}
		if _, err := actions.UpdateOne(ctx,
			bson.M{"_id": action.ID, "status": action.Status},
			bson.M{"$set": bson.M{"auditPending": false, "updatedAt": now.UTC()}}); err != nil {
			return err
		}
	}
	return nil
}
