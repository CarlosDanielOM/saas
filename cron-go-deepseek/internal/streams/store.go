package streams

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/writeconcern"

	"dimacron/internal/activity"
	"dimacron/internal/doc"
	"dimacron/internal/integrations/twitch"
	"dimacron/internal/platform"
	"dimacron/internal/queue"
	"dimacron/internal/wire"
)

const (
	streamSessionsCollection            = "streamsessions"
	streamViewerSnapshotsCollection     = "streamviewersnapshots"
	streamSubscriptionLedgersCollection = "stream_subscription_ledgers"
	streamParticipantsCollection        = "stream_participants"
	streamMarkersCollection             = "stream_markers"
	streamActivitiesCollection          = "stream_activities"
	clipRecommendationConfigsCollection = "cliprecommendationconfigs"
	usersCollection                     = "users"
	eventsubsCollection                 = "eventsubs"
	adminCollection                     = "admins"
	vipCollection                       = "vips"
	redemptionRewardsCollection         = "redemptionrewards"
	customTimersCollection              = "custom_timers"
	domainEventsCollection              = "domain_events"
	streamOpsReceiptsCollection         = "stream_operations_receipts"
	streamOpsReconciliationsCollection  = "stream_operations_reconciliations"

	liveChannelsCacheKey = "site:analytics:live:channels"
)

type Backend struct {
	env                    *platform.Env
	db                     *mongo.Database
	cache                  redis.UniversalClient
	jobs                   *queue.Client
	sessionsDurable        *mongo.Collection
	receiptsDurable        *mongo.Collection
	reconciliationsDurable *mongo.Collection
	activitiesDurable      *mongo.Collection
}

// NewBackend builds the Mongo/cache/queue adapter for the stream workers and
// domain-event handlers. It creates no network connections eagerly.
func NewBackend(env *platform.Env, db *mongo.Database, cache redis.UniversalClient) *Backend {
	b := &Backend{env: env, db: db, cache: cache}
	if db != nil {
		b.jobs = queue.New(db, cache)
		journal := true
		durable := func(name string) *mongo.Collection {
			return db.Collection(name, options.Collection().SetWriteConcern(&writeconcern.WriteConcern{W: 1, Journal: &journal}))
		}
		b.sessionsDurable = durable(streamSessionsCollection)
		b.receiptsDurable = durable(streamOpsReceiptsCollection)
		b.reconciliationsDurable = durable(streamOpsReconciliationsCollection)
		b.activitiesDurable = durable(streamActivitiesCollection)
	}
	return b
}

func (b *Backend) now() time.Time {
	if b != nil && b.env != nil && b.env.Clock != nil {
		return b.env.Clock.Now()
	}
	return time.Now()
}

func (b *Backend) collection(name string) *mongo.Collection {
	if b == nil || b.db == nil {
		return nil
	}
	return b.db.Collection(name)
}

func collectionFor(durable *mongo.Collection, fallback *mongo.Collection) *mongo.Collection {
	if durable != nil {
		return durable
	}
	return fallback
}

func (b *Backend) logError(ctx context.Context, function string, fields map[string]any) {
	if b == nil || b.env == nil || b.env.Log == nil {
		return
	}
	if fields == nil {
		fields = map[string]any{}
	}
	fields["function"] = function
	_ = b.env.Log.Log(ctx, platform.LogLevelError, "", fmt.Sprintf("Error in %s", function), fields,
		platform.LogOptions{Destination: platform.LogDestinationBoth})
}

func isDuplicateKeyErr(err error) bool {
	if err == nil {
		return false
	}
	if mongo.IsDuplicateKeyError(err) {
		return true
	}
	var serverErr mongo.ServerError
	if errors.As(err, &serverErr) {
		for _, code := range serverErr.ErrorCodes() {
			if code == 11000 {
				return true
			}
		}
	}
	return false
}

func asObjectID(v any) bson.ObjectID {
	switch id := v.(type) {
	case bson.ObjectID:
		return id
	case *bson.ObjectID:
		if id != nil {
			return *id
		}
	case string:
		if parsed, err := bson.ObjectIDFromHex(id); err == nil {
			return parsed
		}
	case []byte:
		if len(id) == 12 {
			var out bson.ObjectID
			copy(out[:], id)
			return out
		}
	}
	return bson.NilObjectID
}

func optionalTimeFromRaw(raw bson.M, key string) *time.Time {
	value, exists := raw[key]
	if !exists || value == nil {
		return nil
	}
	parsed := doc.Time(value)
	if parsed.IsZero() {
		// Preserve an epoch value when the raw value carried one.
		switch typed := value.(type) {
		case time.Time:
			copy := typed
			return &copy
		case bson.DateTime:
			copy := typed.Time()
			return &copy
		}
		return nil
	}
	copy := parsed
	return &copy
}

func decodeSession(raw bson.M) *Session {
	if raw == nil {
		return nil
	}
	session := &Session{
		ID:                       asObjectID(doc.Get(raw, "_id")),
		ChannelID:                doc.String(raw, "channelID"),
		Channel:                  doc.String(raw, "channel"),
		StreamID:                 doc.String(raw, "stream_id"),
		StartedAt:                doc.Time(raw, "started_at"),
		EndedAt:                  optionalTimeFromRaw(raw, "ended_at"),
		Status:                   doc.String(raw, "status"),
		ClosureSource:            doc.String(raw, "closure_source"),
		ChatTrackingStartedAt:    optionalTimeFromRaw(raw, "chat_tracking_started_at"),
		PeakViewers:              doc.Float(raw, "peak_viewers"),
		AverageViewers:           doc.Float(raw, "average_viewers"),
		SampleCount:              doc.Float(raw, "sample_count"),
		SampleTotalViewers:       doc.Float(raw, "sample_total_viewers"),
		DurationMinutes:          doc.Float(raw, "duration_minutes"),
		Follows:                  doc.Float(raw, "follows"),
		Subs:                     doc.Float(raw, "subs"),
		Bits:                     doc.Float(raw, "bits"),
		Donations:                doc.Float(raw, "donations"),
		Messages:                 doc.Float(raw, "messages"),
		Commands:                 doc.Float(raw, "commands"),
		OfflineSummaryEnqueuedAt: optionalTimeFromRaw(raw, "offline_summary_enqueued_at"),
		OfflineClipsCompletedAt:  optionalTimeFromRaw(raw, "offline_clips_completed_at"),
		LastSeenLiveAt:           optionalTimeFromRaw(raw, "last_seen_live_at"),
		ConsecutiveOfflineChecks: doc.Float(raw, "consecutive_offline_checks"),
	}
	for _, item := range doc.Array(raw, "applied_domain_event_keys") {
		if text, ok := item.(string); ok {
			session.AppliedDomainEventKeys = append(session.AppliedDomainEventKeys, text)
		}
	}
	return session
}

func (b *Backend) HasSessionEventKey(ctx context.Context, channelID, eventKey string) (bool, error) {
	var raw bson.M
	err := b.collection(streamSessionsCollection).FindOne(ctx,
		bson.M{"channelID": channelID, "applied_domain_event_keys": eventKey},
		options.FindOne().SetProjection(bson.M{"_id": 1})).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func (b *Backend) GetSessionByEventKey(ctx context.Context, channelID, eventKey string) (*Session, error) {
	var raw bson.M
	err := b.collection(streamSessionsCollection).FindOne(ctx,
		bson.M{"channelID": channelID, "applied_domain_event_keys": eventKey}).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return decodeSession(raw), nil
}

func (b *Backend) HasSessionIDEventKey(ctx context.Context, sessionID bson.ObjectID, eventKey string) (bool, error) {
	var raw bson.M
	err := b.collection(streamSessionsCollection).FindOne(ctx,
		bson.M{"_id": sessionID, "applied_domain_event_keys": eventKey},
		options.FindOne().SetProjection(bson.M{"_id": 1})).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func (b *Backend) FindSessionByChannelStream(ctx context.Context, channelID, streamID string) (*Session, error) {
	var raw bson.M
	err := b.collection(streamSessionsCollection).FindOne(ctx,
		bson.M{"channelID": channelID, "stream_id": streamID},
		options.FindOne().SetProjection(bson.M{
			"_id": 1, "status": 1, "ended_at": 1, "started_at": 1, "closure_source": 1,
			"consecutive_offline_checks": 1, "offline_summary_enqueued_at": 1, "offline_clips_completed_at": 1,
		})).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return decodeSession(raw), nil
}

func (b *Backend) FindLiveSession(ctx context.Context, channelID string) (*Session, error) {
	var raw bson.M
	err := b.collection(streamSessionsCollection).FindOne(ctx,
		bson.M{"channelID": channelID, "status": "live", "ended_at": nil},
		options.FindOne().SetSort(bson.D{{Key: "started_at", Value: -1}})).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return decodeSession(raw), nil
}

func (b *Backend) FindNewerSession(ctx context.Context, channelID, streamID string, startedAt time.Time) (*Session, error) {
	var raw bson.M
	err := b.collection(streamSessionsCollection).FindOne(ctx, bson.M{
		"channelID":  channelID,
		"stream_id":  bson.M{"$ne": streamID},
		"started_at": bson.M{"$gte": startedAt},
	}, options.FindOne().
		SetSort(bson.D{{Key: "started_at", Value: 1}}).
		SetProjection(bson.M{"started_at": 1})).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return decodeSession(raw), nil
}

func nullableStringValue(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func nullableTimeValue(value *time.Time) any {
	if value == nil || value.IsZero() {
		return nil
	}
	return *value
}

func (b *Backend) AddClosedOnlineReceipt(ctx context.Context, session *Session, channel, eventKey string, recoverSnapshot bool, now time.Time) (bool, error) {
	filter := bson.M{
		"_id":                       session.ID,
		"status":                    session.Status,
		"ended_at":                  nullableTimeValue(session.EndedAt),
		"applied_domain_event_keys": bson.M{"$ne": eventKey},
	}
	if recoverSnapshot {
		filter["consecutive_offline_checks"] = bson.M{"$gte": OfflineCheckThreshold}
		filter["closure_source"] = nullableStringValue(session.ClosureSource)
		filter["offline_summary_enqueued_at"] = nil
		filter["offline_clips_completed_at"] = nil
	}
	update := bson.M{"$addToSet": bson.M{"applied_domain_event_keys": eventKey}}
	if recoverSnapshot {
		update["$set"] = bson.M{
			"channel":                    channel,
			"status":                     "live",
			"ended_at":                   nil,
			"last_seen_live_at":          now,
			"consecutive_offline_checks": 0,
			"updated_at":                 now,
		}
		update["$unset"] = bson.M{"closure_source": ""}
	}
	result, err := collectionFor(b.sessionsDurable, b.collection(streamSessionsCollection)).UpdateOne(ctx, filter, update)
	if err != nil {
		return false, err
	}
	return result.MatchedCount > 0, nil
}

func (b *Backend) TouchLiveSession(ctx context.Context, session *Session, channel, eventKey string, now time.Time) (bool, error) {
	update := bson.M{
		"$set": bson.M{
			"channel":                    channel,
			"last_seen_live_at":          now,
			"consecutive_offline_checks": 0,
			"status":                     "live",
			"ended_at":                   nil,
			"updated_at":                 now,
		},
	}
	if eventKey != "" {
		update["$addToSet"] = bson.M{"applied_domain_event_keys": eventKey}
	}
	result, err := collectionFor(b.sessionsDurable, b.collection(streamSessionsCollection)).UpdateOne(ctx,
		bson.M{"_id": session.ID, "status": "live", "ended_at": nil}, update)
	if err != nil {
		return false, err
	}
	return result.MatchedCount > 0, nil
}

func (b *Backend) UpsertHistoricalSession(ctx context.Context, input HistoricalSessionInput) (bool, error) {
	setOnInsert := bson.M{
		"channelID":            input.ChannelID,
		"stream_id":            input.StreamID,
		"started_at":           input.StartedAt,
		"ended_at":             input.EndedAt,
		"status":               "orphaned",
		"closure_source":       "superseded",
		"channel":              input.Channel,
		"peak_viewers":         0,
		"average_viewers":      0,
		"sample_count":         0,
		"sample_total_viewers": 0,
		"duration_minutes":     input.DurationMinutes,
		"follows":              0,
		"subs":                 0,
		"bits":                 0,
		"donations":            0,
		"messages":             0,
		"commands":             0,
	}
	update := bson.M{"$setOnInsert": setOnInsert}
	if input.EventKey != "" {
		update["$addToSet"] = bson.M{"applied_domain_event_keys": input.EventKey}
	}
	result, err := collectionFor(b.sessionsDurable, b.collection(streamSessionsCollection)).UpdateOne(ctx,
		bson.M{"channelID": input.ChannelID, "stream_id": input.StreamID},
		update, options.UpdateOne().SetUpsert(true))
	if err != nil {
		return false, err
	}
	return result.MatchedCount > 0 || result.UpsertedCount > 0, nil
}

func (b *Backend) OrphanLiveSession(ctx context.Context, session *Session, startedAt time.Time) (bool, error) {
	result, err := b.collection(streamSessionsCollection).UpdateOne(ctx,
		bson.M{"_id": session.ID, "status": "live", "ended_at": nil},
		bson.M{"$set": bson.M{
			"ended_at":         startedAt,
			"status":           "orphaned",
			"closure_source":   "superseded",
			"duration_minutes": getDurationMinutes(session.StartedAt, startedAt),
			"updated_at":       b.now(),
		}})
	if err != nil {
		return false, err
	}
	return result.ModifiedCount > 0, nil
}

func (b *Backend) CreateLiveSession(ctx context.Context, input CreateSessionInput) (*Session, error) {
	filter := bson.M{
		"channelID": input.ChannelID,
		"stream_id": input.StreamID,
		"status":    input.FilterStatus,
		"ended_at":  nullableTimeValue(input.FilterEndedAt),
	}
	setOnInsert := bson.M{
		"channelID":            input.ChannelID,
		"stream_id":            input.StreamID,
		"started_at":           input.StartedAt,
		"peak_viewers":         0,
		"average_viewers":      0,
		"sample_count":         0,
		"sample_total_viewers": 0,
		"duration_minutes":     0,
		"follows":              0,
		"subs":                 0,
		"bits":                 0,
		"donations":            0,
		"messages":             0,
		"commands":             0,
	}
	update := bson.M{
		"$setOnInsert": setOnInsert,
		"$set": bson.M{
			"channel":                    input.Channel,
			"status":                     "live",
			"ended_at":                   nil,
			"last_seen_live_at":          input.Now,
			"consecutive_offline_checks": 0,
			"updated_at":                 input.Now,
		},
		"$unset": bson.M{"closure_source": ""},
	}
	if input.EventKey != "" {
		update["$addToSet"] = bson.M{"applied_domain_event_keys": input.EventKey}
	}
	var raw bson.M
	err := collectionFor(b.sessionsDurable, b.collection(streamSessionsCollection)).FindOneAndUpdate(ctx, filter, update,
		options.FindOneAndUpdate().SetUpsert(true).SetReturnDocument(options.After)).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return decodeSession(raw), nil
}

func (b *Backend) FindOfflineActiveSession(ctx context.Context, channelID string, endedAt time.Time, repairSessionID string) (*Session, error) {
	windowStart := endedAt.Add(-time.Duration(SnapshotOfflineWindowMs) * time.Millisecond)
	windowEnd := endedAt.Add(time.Duration(SnapshotOfflineWindowMs) * time.Millisecond)
	or := bson.A{
		bson.M{"status": "live", "ended_at": nil},
		bson.M{
			"status":         "orphaned",
			"closure_source": "snapshot",
			"ended_at":       bson.M{"$gte": windowStart, "$lte": windowEnd},
		},
	}
	if repairSessionID != "" {
		repairID := any(repairSessionID)
		if oid, err := bson.ObjectIDFromHex(repairSessionID); err == nil {
			repairID = oid
		}
		or = append(or, bson.M{
			"_id":                        repairID,
			"status":                     "orphaned",
			"closure_source":             nil,
			"consecutive_offline_checks": bson.M{"$gte": OfflineCheckThreshold},
			"ended_at":                   bson.M{"$gte": windowStart, "$lte": windowEnd},
		})
	}
	filter := bson.M{
		"channelID":  channelID,
		"started_at": bson.M{"$lte": endedAt},
		"$or":        or,
	}
	var raw bson.M
	err := b.collection(streamSessionsCollection).FindOne(ctx, filter,
		options.FindOne().SetSort(bson.D{{Key: "started_at", Value: -1}})).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return decodeSession(raw), nil
}

func (b *Backend) exists(ctx context.Context, collection *mongo.Collection, filter bson.M) (bool, error) {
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

func (b *Backend) FindAmbiguousNewerSession(ctx context.Context, channelID string, excludeID bson.ObjectID, startedFrom, startedTo time.Time) (bool, error) {
	return b.exists(ctx, b.collection(streamSessionsCollection), bson.M{
		"channelID":  channelID,
		"_id":        bson.M{"$ne": excludeID},
		"started_at": bson.M{"$gte": startedFrom, "$lte": startedTo},
	})
}

func (b *Backend) FindAmbiguousOtherClosedSession(ctx context.Context, channelID string, excludeID bson.ObjectID, endedAt time.Time) (bool, error) {
	return b.exists(ctx, b.collection(streamSessionsCollection), bson.M{
		"channelID":  channelID,
		"_id":        bson.M{"$ne": excludeID},
		"status":     bson.M{"$ne": "live"},
		"started_at": bson.M{"$lte": endedAt},
		"ended_at":   bson.M{"$gte": endedAt.Add(-time.Duration(SnapshotOfflineWindowMs) * time.Millisecond)},
	})
}

func (b *Backend) MarkSessionOffline(ctx context.Context, active *Session, endedAt time.Time, eventKey string) (bool, error) {
	filter := bson.M{
		"_id":            active.ID,
		"status":         active.Status,
		"ended_at":       nullableTimeValue(active.EndedAt),
		"closure_source": nullableStringValue(active.ClosureSource),
	}
	if eventKey != "" {
		filter["applied_domain_event_keys"] = bson.M{"$ne": eventKey}
	}
	update := bson.M{"$set": bson.M{
		"ended_at":                   endedAt,
		"status":                     "offline",
		"closure_source":             "eventsub",
		"duration_minutes":           getDurationMinutes(active.StartedAt, endedAt),
		"consecutive_offline_checks": 0,
		"updated_at":                 b.now(),
	}}
	if eventKey != "" {
		update["$addToSet"] = bson.M{"applied_domain_event_keys": eventKey}
	}
	result, err := collectionFor(b.sessionsDurable, b.collection(streamSessionsCollection)).UpdateOne(ctx, filter, update)
	if err != nil {
		return false, err
	}
	return result.ModifiedCount > 0, nil
}

func (b *Backend) SetOfflineStepReceipt(ctx context.Context, sessionID bson.ObjectID, eventKey, step string, at time.Time) (bool, error) {
	result, err := collectionFor(b.sessionsDurable, b.collection(streamSessionsCollection)).UpdateOne(ctx,
		bson.M{"_id": sessionID, "applied_domain_event_keys": eventKey},
		bson.M{"$set": bson.M{step: at, "updated_at": at}})
	if err != nil {
		return false, err
	}
	return result.MatchedCount > 0, nil
}

func (b *Backend) IncrementLiveDonation(ctx context.Context, channelID string, amount float64) error {
	_, err := b.collection(streamSessionsCollection).UpdateOne(ctx,
		bson.M{"channelID": channelID, "status": "live", "ended_at": nil},
		bson.M{"$inc": bson.M{"donations": amount}})
	return err
}

func (b *Backend) IncrementLiveCommand(ctx context.Context, channelID string, quantity float64) error {
	_, err := b.collection(streamSessionsCollection).UpdateOne(ctx,
		bson.M{"channelID": channelID, "status": "live", "ended_at": nil},
		bson.M{"$inc": bson.M{"commands": quantity}})
	return err
}

func (b *Backend) IncrementLiveMessage(ctx context.Context, channelID string, quantity float64) (*MessageSession, error) {
	var raw bson.M
	err := b.collection(streamSessionsCollection).FindOneAndUpdate(ctx,
		bson.M{"channelID": channelID, "status": "live", "ended_at": nil},
		bson.M{"$inc": bson.M{"messages": quantity}},
		options.FindOneAndUpdate().SetReturnDocument(options.After)).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &MessageSession{
		ID:        asObjectID(doc.Get(raw, "_id")),
		StartedAt: doc.Time(raw, "started_at"),
	}, nil
}

func (b *Backend) FindNewestSessionInWindow(ctx context.Context, channelID string, occurredAt time.Time) (*bson.ObjectID, error) {
	var raw bson.M
	err := b.collection(streamSessionsCollection).FindOne(ctx, bson.M{
		"channelID":  channelID,
		"started_at": bson.M{"$lte": occurredAt},
		"$or": bson.A{
			bson.M{"ended_at": nil},
			bson.M{"ended_at": bson.M{"$gte": occurredAt}},
		},
	}, options.FindOne().
		SetSort(bson.D{{Key: "started_at", Value: -1}}).
		SetProjection(bson.M{"_id": 1})).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	id := asObjectID(doc.Get(raw, "_id"))
	if id.IsZero() {
		return nil, nil
	}
	return &id, nil
}

func (b *Backend) IncrementSessionMetricKeyed(ctx context.Context, sessionID bson.ObjectID, channelID, field string, quantity float64, eventKey string, occurredAt time.Time) (bool, error) {
	filter := bson.M{
		"_id":                       sessionID,
		"channelID":                 channelID,
		"started_at":                bson.M{"$lte": occurredAt},
		"$or":                       bson.A{bson.M{"ended_at": nil}, bson.M{"ended_at": bson.M{"$gte": occurredAt}}},
		"applied_domain_event_keys": bson.M{"$ne": eventKey},
	}
	update := bson.M{
		"$inc":      bson.M{field: quantity},
		"$addToSet": bson.M{"applied_domain_event_keys": eventKey},
	}
	var raw bson.M
	err := collectionFor(b.sessionsDurable, b.collection(streamSessionsCollection)).FindOneAndUpdate(ctx, filter, update,
		options.FindOneAndUpdate().SetSort(bson.D{{Key: "started_at", Value: -1}}).
			SetReturnDocument(options.After).
			SetProjection(bson.M{"_id": 1})).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func (b *Backend) IncrementSessionMetricUnkeyed(ctx context.Context, channelID, field string, quantity float64, occurredAt time.Time) (bool, error) {
	var raw bson.M
	err := b.collection(streamSessionsCollection).FindOneAndUpdate(ctx, bson.M{
		"channelID":  channelID,
		"started_at": bson.M{"$lte": occurredAt},
		"$or": bson.A{
			bson.M{"ended_at": nil},
			bson.M{"ended_at": bson.M{"$gte": occurredAt}},
		},
	}, bson.M{"$inc": bson.M{field: quantity}},
		options.FindOneAndUpdate().
			SetSort(bson.D{{Key: "started_at", Value: -1}}).
			SetReturnDocument(options.After).
			SetProjection(bson.M{"_id": 1})).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func (b *Backend) FindCompletedSessions(ctx context.Context, channelID string, since time.Time) ([]Session, error) {
	cursor, err := b.collection(streamSessionsCollection).Find(ctx, bson.M{
		"channelID":  channelID,
		"started_at": bson.M{"$gte": since},
		"status":     bson.M{"$in": []string{"offline", "orphaned"}},
	}, options.Find().SetSort(bson.D{{Key: "started_at", Value: 1}}))
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)
	out := make([]Session, 0)
	for cursor.Next(ctx) {
		var raw bson.M
		if err := cursor.Decode(&raw); err != nil {
			return nil, err
		}
		if session := decodeSession(raw); session != nil {
			out = append(out, *session)
		}
	}
	if err := cursor.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func (b *Backend) FindLatestSnapshotViewers(ctx context.Context, channelID string, sessionID bson.ObjectID) (*float64, error) {
	var raw bson.M
	err := b.collection(streamViewerSnapshotsCollection).FindOne(ctx,
		bson.M{"channelID": channelID, "session_id": sessionID},
		options.FindOne().
			SetSort(bson.D{{Key: "captured_at", Value: -1}}).
			SetProjection(bson.M{"viewers": 1})).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	value := doc.Float(raw, "viewers")
	return &value, nil
}

func (b *Backend) RecordTimelineParticipant(ctx context.Context, channelID string, sessionID bson.ObjectID, startedAt time.Time, userID string, at time.Time) error {
	if userID == "" || userID == BotAccountID || at.Before(startedAt) {
		return nil
	}
	bucket := int64(math.Floor(float64(at.UnixMilli()-startedAt.UnixMilli()) / 300000))
	_, err := b.collection(streamParticipantsCollection).UpdateOne(ctx,
		bson.M{"channelID": channelID, "session_id": sessionID, "bucket": bucket, "user_id": userID},
		bson.M{"$setOnInsert": bson.M{"expiresAt": at.Add(90 * 24 * time.Hour)}},
		options.UpdateOne().SetUpsert(true))
	if err != nil && !isDuplicateKeyErr(err) {
		return err
	}
	_, err = b.collection(streamSessionsCollection).UpdateOne(ctx,
		bson.M{"_id": sessionID, "channelID": channelID},
		bson.M{"$min": bson.M{"chat_tracking_started_at": at}})
	return err
}

type activityClockAdapter struct {
	env *platform.Env
}

func (c activityClockAdapter) Now() time.Time {
	if c.env != nil && c.env.Clock != nil {
		return c.env.Clock.Now()
	}
	return time.Now()
}

func (c activityClockAdapter) After(d time.Duration) <-chan time.Time { return time.After(d) }

type captureActivityStore struct {
	activity.StreamActivityStore
	backend *Backend
}

func (s *captureActivityStore) FindCaptureSession(ctx context.Context, channelID string, at time.Time) (*activity.CaptureSession, error) {
	queryCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	var raw bson.M
	err := s.backend.collection(streamSessionsCollection).FindOne(queryCtx, bson.M{
		"channelID":  channelID,
		"started_at": bson.M{"$lte": at},
		"$or": bson.A{
			bson.M{"ended_at": bson.M{"$gt": at}},
			bson.M{"ended_at": nil},
		},
	}, options.FindOne().
		SetSort(bson.D{{Key: "started_at", Value: -1}}).
		SetProjection(bson.M{"_id": 1, "started_at": 1})).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &activity.CaptureSession{
		ID:        asObjectID(doc.Get(raw, "_id")),
		StartedAt: doc.Time(raw, "started_at"),
	}, nil
}

func (s *captureActivityStore) InsertStreamActivity(ctx context.Context, item activity.StreamActivityDoc) error {
	emotes := make([]any, 0, len(item.Emotes))
	for _, emote := range item.Emotes {
		emotes = append(emotes, bson.D{
			{Key: "key", Value: emote.Key},
			{Key: "label", Value: emote.Label},
			{Key: "count", Value: emote.Count},
		})
	}
	setOnInsert := bson.D{
		{Key: "channelID", Value: item.ChannelID},
		{Key: "session_id", Value: item.SessionID},
		{Key: "occurredAt", Value: item.OccurredAt},
		{Key: "offset", Value: item.Offset},
		{Key: "kind", Value: item.Kind},
		{Key: "actor", Value: item.Actor},
		{Key: "actorLabel", Value: item.ActorLabel},
		{Key: "key", Value: item.Key},
		{Key: "label", Value: item.Label},
		{Key: "value", Value: item.Value},
		{Key: "outcome", Value: item.Outcome},
		{Key: "emotes", Value: emotes},
		{Key: "processed", Value: false},
		{Key: "dashboardProcessed", Value: nil},
		{Key: "expiresAt", Value: item.ExpiresAt},
	}
	_, err := collectionFor(s.backend.activitiesDurable, s.backend.collection(streamActivitiesCollection)).UpdateOne(ctx,
		bson.D{{Key: "_id", Value: item.ID}},
		bson.D{{Key: "$setOnInsert", Value: setOnInsert}},
		options.UpdateOne().SetUpsert(true))
	return err
}

func (b *Backend) CaptureStreamActivity(ctx context.Context, input ActivityCapture) error {
	adapter := &captureActivityStore{backend: b}
	emotes := make([]activity.ActivityEmote, 0, len(input.Emotes))
	for _, emote := range input.Emotes {
		emotes = append(emotes, activity.ActivityEmote{Key: emote.Key, Label: emote.Label, Count: emote.Count})
	}
	var session *activity.CaptureSession
	if input.Session != nil {
		session = &activity.CaptureSession{ID: input.Session.ID, StartedAt: input.Session.StartedAt}
	}
	return activity.CaptureStreamActivity(ctx, adapter, activityClockAdapter{env: b.env}, activity.CaptureInput{
		ChannelID:  input.ChannelID,
		EventID:    input.EventID,
		Kind:       input.Kind,
		OccurredAt: input.OccurredAt,
		Session:    session,
		Actor:      input.Actor,
		ActorLabel: input.ActorLabel,
		Key:        input.Key,
		Label:      input.Label,
		Value:      input.Value,
		Outcome:    input.Outcome,
		Emotes:     emotes,
	})
}

func (b *Backend) RecordTimelineMoment(ctx context.Context, input TimelineMoment) error {
	var raw bson.M
	err := b.collection(streamSessionsCollection).FindOne(ctx, bson.M{
		"channelID":  input.ChannelID,
		"started_at": bson.M{"$lte": input.At},
		"$or": bson.A{
			bson.M{"ended_at": bson.M{"$gt": input.At}},
			bson.M{"ended_at": nil},
		},
	}, options.FindOne().
		SetSort(bson.D{{Key: "started_at", Value: -1}}).
		SetProjection(bson.M{"_id": 1, "started_at": 1})).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil
	}
	if err != nil {
		return err
	}
	sessionID := asObjectID(doc.Get(raw, "_id"))
	startedAt := doc.Time(raw, "started_at")
	label := doc.LimitRunes(input.Label, 120)
	if label == "" {
		label = input.Kind
	}
	_, err = b.collection(streamMarkersCollection).UpdateOne(ctx,
		bson.M{"channelID": input.ChannelID, "session_id": sessionID, "key": "event:" + input.EventID},
		bson.M{"$setOnInsert": bson.M{
			"kind":       input.Kind,
			"label":      label,
			"value":      input.Value,
			"occurredAt": input.At,
			"expiresAt":  input.At.Add(90 * 24 * time.Hour),
		}}, options.UpdateOne().SetUpsert(true))
	if err != nil && !isDuplicateKeyErr(err) {
		return err
	}
	value := input.Value
	at := input.At
	return b.CaptureStreamActivity(ctx, ActivityCapture{
		ChannelID:  input.ChannelID,
		EventID:    input.EventID,
		Kind:       input.Kind,
		OccurredAt: &at,
		Session:    &Session{ID: sessionID, StartedAt: startedAt},
		Label:      input.Label,
		Value:      &value,
	})
}

func decodeLedger(raw bson.M) *Ledger {
	if raw == nil {
		return nil
	}
	ledger := &Ledger{
		ID:                asObjectID(doc.Get(raw, "_id")),
		Platform:          doc.String(raw, "platform"),
		StreamerID:        doc.String(raw, "streamer_id"),
		StreamerLogin:     doc.String(raw, "streamer_login"),
		StreamerName:      doc.String(raw, "streamer_name"),
		UserID:            doc.String(raw, "user_id"),
		UserLogin:         doc.String(raw, "user_login"),
		UserName:          doc.String(raw, "user_name"),
		SubTierRaw:        doc.String(raw, "sub_tier_raw"),
		SubTierNormalized: doc.String(raw, "sub_tier_normalized"),
		IsGift:            doc.Bool(raw, "is_gift"),
		Status:            doc.String(raw, "status"),
		SubbedAt:          doc.Time(raw, "subbed_at"),
		EndedAt:           optionalTimeFromRaw(raw, "ended_at"),
		LastEventAt:       doc.Time(raw, "last_event_at"),
		EventKey:          doc.String(raw, "event_key"),
	}
	for _, item := range doc.Array(raw, "applied_event_keys") {
		if text, ok := item.(string); ok {
			ledger.AppliedEventKeys = append(ledger.AppliedEventKeys, text)
		}
	}
	return ledger
}

func (b *Backend) HasLedgerEventKey(ctx context.Context, eventKey string) (bool, error) {
	return b.exists(ctx, b.collection(streamSubscriptionLedgersCollection),
		bson.M{"applied_event_keys": eventKey})
}

func (b *Backend) FindLatestLedger(ctx context.Context, platform, streamerID, userID string) (*Ledger, error) {
	var raw bson.M
	err := b.collection(streamSubscriptionLedgersCollection).FindOne(ctx, bson.M{
		"platform":    platform,
		"streamer_id": streamerID,
		"user_id":     userID,
	}, options.FindOne().SetSort(bson.D{{Key: "last_event_at", Value: -1}})).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return decodeLedger(raw), nil
}

func (b *Backend) FindActiveLedger(ctx context.Context, platform, streamerID, userID string) (*Ledger, error) {
	var raw bson.M
	err := b.collection(streamSubscriptionLedgersCollection).FindOne(ctx, bson.M{
		"platform":    platform,
		"streamer_id": streamerID,
		"user_id":     userID,
		"status":      "active",
	}, options.FindOne().SetProjection(bson.M{"_id": 1})).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return decodeLedger(raw), nil
}

func ledgerEventKeyPush(eventKey string) bson.M {
	return bson.M{"$each": bson.A{eventKey}, "$slice": -LedgerEventKeyHistory}
}

func (b *Backend) UpdateActiveLedgerStart(ctx context.Context, active *Ledger, eventKey string, eventAt time.Time, fields LedgerStartFields) error {
	filter := bson.M{"_id": active.ID, "last_event_at": bson.M{"$lte": eventAt}}
	if eventKey != "" {
		filter["applied_event_keys"] = bson.M{"$ne": eventKey}
	}
	set := bson.M{
		"streamer_login":      fields.StreamerLogin,
		"streamer_name":       fields.StreamerName,
		"user_login":          fields.UserLogin,
		"user_name":           fields.UserName,
		"sub_tier_raw":        fields.SubTierRaw,
		"sub_tier_normalized": fields.SubTierNormalized,
		"is_gift":             fields.IsGift,
		"last_event_at":       eventAt,
		"ended_at":            nil,
		"status":              "active",
		"updated_at":          b.now(),
	}
	if eventKey != "" {
		set["event_key"] = eventKey
	}
	update := bson.M{"$set": set}
	if eventKey != "" {
		update["$push"] = bson.M{"applied_event_keys": ledgerEventKeyPush(eventKey)}
	}
	_, err := b.collection(streamSubscriptionLedgersCollection).UpdateOne(ctx, filter, update)
	return err
}

func (b *Backend) EndActiveLedger(ctx context.Context, active *Ledger, eventKey string, endedAt time.Time) error {
	filter := bson.M{"_id": active.ID, "last_event_at": bson.M{"$lte": endedAt}}
	if eventKey != "" {
		filter["applied_event_keys"] = bson.M{"$ne": eventKey}
	}
	set := bson.M{
		"status":        "ended",
		"ended_at":      endedAt,
		"last_event_at": endedAt,
		"updated_at":    b.now(),
	}
	if eventKey != "" {
		set["event_key"] = eventKey
	}
	update := bson.M{"$set": set}
	if eventKey != "" {
		update["$push"] = bson.M{"applied_event_keys": ledgerEventKeyPush(eventKey)}
	}
	_, err := b.collection(streamSubscriptionLedgersCollection).UpdateOne(ctx, filter, update)
	return err
}

func (b *Backend) UpdateEndedLedgerEnd(ctx context.Context, ended *Ledger, eventKey string, endedAt time.Time) error {
	filter := bson.M{"_id": ended.ID, "last_event_at": bson.M{"$lte": endedAt}}
	if eventKey != "" {
		filter["applied_event_keys"] = bson.M{"$ne": eventKey}
	}
	set := bson.M{
		"ended_at":      endedAt,
		"last_event_at": endedAt,
		"updated_at":    b.now(),
	}
	if eventKey != "" {
		set["event_key"] = eventKey
	}
	update := bson.M{"$set": set}
	if eventKey != "" {
		update["$push"] = bson.M{"applied_event_keys": ledgerEventKeyPush(eventKey)}
	}
	_, err := b.collection(streamSubscriptionLedgersCollection).UpdateOne(ctx, filter, update)
	return err
}

func (b *Backend) InsertLedger(ctx context.Context, ledger Ledger, now time.Time) error {
	eventKeyValue, hasEventKey := any(nil), false
	if ledger.EventKey != "" {
		eventKeyValue = ledger.EventKey
		hasEventKey = true
	}
	applied := ledger.AppliedEventKeys
	if applied == nil {
		applied = []string{}
	}
	docValue := bson.M{
		"platform":            ledger.Platform,
		"streamer_id":         ledger.StreamerID,
		"streamer_login":      ledger.StreamerLogin,
		"streamer_name":       ledger.StreamerName,
		"user_id":             ledger.UserID,
		"user_login":          ledger.UserLogin,
		"user_name":           ledger.UserName,
		"sub_tier_raw":        ledger.SubTierRaw,
		"sub_tier_normalized": ledger.SubTierNormalized,
		"is_gift":             ledger.IsGift,
		"status":              ledger.Status,
		"subbed_at":           ledger.SubbedAt,
		"ended_at":            nullableTimeValue(ledger.EndedAt),
		"last_event_at":       ledger.LastEventAt,
		"applied_event_keys":  applied,
		"created_at":          now,
		"updated_at":          now,
	}
	if hasEventKey {
		docValue["event_key"] = eventKeyValue
	}
	_, err := b.collection(streamSubscriptionLedgersCollection).InsertOne(ctx, docValue)
	if err != nil && isDuplicateKeyErr(err) {
		return fmt.Errorf("%w: %v", ErrDuplicateKey, err)
	}
	return err
}

func parseIntString(value any) float64 {
	if value == nil {
		return 0
	}
	text := jsToString(value)
	text = wire.TrimSpace(text)
	sign := 1.0
	if strings.HasPrefix(text, "-") {
		sign = -1
		text = text[1:]
	} else if strings.HasPrefix(text, "+") {
		text = text[1:]
	}
	end := 0
	for end < len(text) && text[end] >= '0' && text[end] <= '9' {
		end++
	}
	if end == 0 {
		return 0
	}
	parsed, err := strconv.ParseInt(text[:end], 10, 64)
	if err != nil {
		return 0
	}
	return sign * float64(parsed)
}

func (b *Backend) ReadCachedLiveBoard(ctx context.Context) ([]LiveChannel, error) {
	if b.cache == nil {
		return []LiveChannel{}, nil
	}
	raw, err := b.cache.Get(ctx, liveChannelsCacheKey).Result()
	if errors.Is(err, redis.Nil) {
		return []LiveChannel{}, nil
	}
	if err != nil {
		return nil, err
	}
	if raw == "" {
		return []LiveChannel{}, nil
	}
	var parsed any
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		return []LiveChannel{}, nil
	}
	items := doc.Array(parsed)
	if items == nil {
		return []LiveChannel{}, nil
	}
	out := make([]LiveChannel, 0, len(items))
	for _, item := range items {
		entry := doc.Map(item)
		if entry == nil {
			continue
		}
		if _, exists := entry["channelID"]; !exists {
			continue
		}
		channelID := jsStringOrEmpty(entry["channelID"])
		botPlatforms := make([]string, 0)
		for _, rawPlatform := range doc.Array(entry, "botPlatforms") {
			platformName := strings.ToLower(jsToString(rawPlatform))
			if platformName == "twitch" || platformName == "kick" {
				botPlatforms = append(botPlatforms, platformName)
			}
		}
		channelName := jsStringOrEmpty(entry["channel"])
		if channelName == "" {
			channelName = channelID
		}
		rawViewers := entry["viewers"]
		if rawViewers == nil {
			rawViewers = "0"
		}
		viewers := parseIntString(rawViewers)
		if math.IsNaN(viewers) || viewers < 0 {
			viewers = 0
		}
		planTier := "free"
		if tier := jsStringOrEmpty(entry["planTier"]); tier == "premium" || tier == "pro" {
			planTier = tier
		}
		out = append(out, LiveChannel{
			ChannelID:       channelID,
			Channel:         channelName,
			StreamID:        jsStringOrEmpty(entry["streamId"]),
			Title:           jsStringOrEmpty(entry["title"]),
			GameName:        jsStringOrEmpty(entry["gameName"]),
			Viewers:         viewers,
			ProfileImageURL: jsStringOrEmpty(entry["profileImageUrl"]),
			StartedAt:       jsStringOrEmpty(entry["startedAt"]),
			FetchedAt:       jsStringOrEmpty(entry["fetchedAt"]),
			BotPlatforms:    botPlatforms,
			PlanTier:        planTier,
		})
	}
	return out, nil
}

func (b *Backend) FindLiveSessionsForChannels(ctx context.Context, channelIDs []string) ([]Session, error) {
	if len(channelIDs) == 0 {
		return []Session{}, nil
	}
	cursor, err := b.collection(streamSessionsCollection).Find(ctx, bson.M{
		"status":    "live",
		"ended_at":  nil,
		"channelID": bson.M{"$in": channelIDs},
	}, options.Find().SetProjection(bson.M{"channelID": 1, "stream_id": 1}))
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)
	out := make([]Session, 0)
	for cursor.Next(ctx) {
		var raw bson.M
		if err := cursor.Decode(&raw); err != nil {
			return nil, err
		}
		out = append(out, *decodeSession(raw))
	}
	if err := cursor.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func (b *Backend) DeleteSnapshotsBefore(ctx context.Context, cutoff time.Time) error {
	_, err := b.collection(streamViewerSnapshotsCollection).DeleteMany(ctx,
		bson.M{"captured_at": bson.M{"$lt": cutoff}})
	return err
}

func (b *Backend) FindActiveLiveSessions(ctx context.Context) ([]Session, error) {
	cursor, err := b.collection(streamSessionsCollection).Find(ctx, bson.M{
		"status": "live", "ended_at": nil,
	}, options.Find().SetProjection(bson.M{
		"_id": 1, "channelID": 1, "stream_id": 1, "started_at": 1, "sample_count": 1,
		"sample_total_viewers": 1, "peak_viewers": 1, "messages": 1, "commands": 1,
	}))
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)
	out := make([]Session, 0)
	for cursor.Next(ctx) {
		var raw bson.M
		if err := cursor.Decode(&raw); err != nil {
			return nil, err
		}
		out = append(out, *decodeSession(raw))
	}
	if err := cursor.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func (b *Backend) CreateViewerSnapshot(ctx context.Context, snapshot ViewerSnapshot) error {
	_, err := b.collection(streamViewerSnapshotsCollection).InsertOne(ctx, bson.M{
		"channelID":   snapshot.ChannelID,
		"session_id":  snapshot.SessionID,
		"stream_id":   snapshot.StreamID,
		"captured_at": snapshot.CapturedAt,
		"viewers":     snapshot.Viewers,
		"title":       snapshot.Title,
		"game_name":   snapshot.GameName,
		"messages":    snapshot.Messages,
		"commands":    snapshot.Commands,
		"created_at":  snapshot.CapturedAt,
		"updated_at":  snapshot.CapturedAt,
	})
	return err
}

func (b *Backend) UpdateLiveSessionSample(ctx context.Context, input SampleUpdate) (bool, error) {
	result, err := b.collection(streamSessionsCollection).UpdateOne(ctx, bson.M{
		"_id":       input.SessionID,
		"status":    "live",
		"ended_at":  nil,
		"stream_id": input.SessionStreamID,
	}, bson.M{"$set": bson.M{
		"stream_id":                  input.LiveStreamID,
		"sample_count":               input.SampleCount,
		"sample_total_viewers":       input.SampleTotal,
		"average_viewers":            input.Average,
		"peak_viewers":               input.Peak,
		"last_seen_live_at":          input.CapturedAt,
		"consecutive_offline_checks": 0,
		"updated_at":                 b.now(),
	}})
	if err != nil {
		return false, err
	}
	return result.MatchedCount > 0, nil
}

func (b *Backend) IncrementOfflineChecks(ctx context.Context, session *Session) (*Session, error) {
	var raw bson.M
	err := b.collection(streamSessionsCollection).FindOneAndUpdate(ctx, bson.M{
		"_id":       session.ID,
		"status":    "live",
		"ended_at":  nil,
		"stream_id": session.StreamID,
	}, bson.M{"$inc": bson.M{"consecutive_offline_checks": 1}, "$set": bson.M{"updated_at": b.now()}},
		options.FindOneAndUpdate().SetReturnDocument(options.After)).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return decodeSession(raw), nil
}

func (b *Backend) CloseSnapshotSession(ctx context.Context, updated *Session, now time.Time) (bool, error) {
	result, err := b.collection(streamSessionsCollection).UpdateOne(ctx, bson.M{
		"_id":                        updated.ID,
		"status":                     "live",
		"ended_at":                   nil,
		"stream_id":                  updated.StreamID,
		"consecutive_offline_checks": updated.ConsecutiveOfflineChecks,
	}, bson.M{"$set": bson.M{
		"ended_at":         now,
		"status":           "orphaned",
		"closure_source":   "snapshot",
		"duration_minutes": getDurationMinutes(updated.StartedAt, now),
		"updated_at":       now,
	}})
	if err != nil {
		return false, err
	}
	return result.ModifiedCount > 0, nil
}

func (b *Backend) PublishWidgetSessionRefresh(ctx context.Context, channelID string) error {
	if b.cache == nil {
		return nil
	}
	publishCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	message, err := json.Marshal(struct {
		Channel   string         `json:"channel"`
		Type      string         `json:"type"`
		Data      map[string]any `json:"data"`
		Timestamp int64          `json:"timestamp"`
	}{
		Channel:   channelID,
		Type:      "session.refresh",
		Data:      map[string]any{},
		Timestamp: b.now().UnixMilli(),
	})
	if err != nil {
		return err
	}
	return b.cache.Publish(publishCtx, "widget-feed", string(message)).Err()
}

func (b *Backend) twitchClient() *twitch.Client {
	if b != nil && b.env != nil {
		if client, ok := b.env.Twitch.(*twitch.Client); ok && client != nil {
			return client
		}
	}
	return twitch.New(b.env)
}

func (b *Backend) LoadTwitchAccountsIntoCache(ctx context.Context, now time.Time) error {
	client := b.twitchClient()
	_, err := client.GetTwitchAccountsFromDB(ctx)
	return err
}

func (b *Backend) ListTwitchStreamerIDs(ctx context.Context) ([]string, error) {
	return b.twitchClient().GetTwitchStreamers(ctx)
}

func (b *Backend) CanonicalBitsCreatedAt(ctx context.Context, channelID string) (time.Time, bool, bool, error) {
	var raw bson.M
	err := b.collection(eventsubsCollection).FindOne(ctx, bson.M{
		"channelID": channelID,
		"type":      canonicalBitsEventType,
		"enabled":   true,
	}, options.FindOne().
		SetSort(bson.D{{Key: "created_at", Value: 1}}).
		SetProjection(bson.M{"created_at": 1})).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return time.Time{}, false, false, nil
	}
	if err != nil {
		return time.Time{}, false, false, err
	}
	value := doc.Get(raw, "created_at")
	if value == nil {
		return time.Time{}, false, true, nil
	}
	created, ok := jsDateParseAny(value)
	if !ok {
		return time.Time{}, false, true, nil
	}
	return created, true, true, nil
}

func (b *Backend) FindClipRecommendationConfig(ctx context.Context, channelID string) (*ClipRecommendationConfig, error) {
	var raw bson.M
	err := b.collection(clipRecommendationConfigsCollection).FindOne(ctx,
		bson.M{"channelID": channelID}).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &ClipRecommendationConfig{AutoAnalyzeEnabled: doc.Bool(raw, "autoAnalyzeEnabled")}, nil
}

func (b *Backend) FindUsersPlanTierByTwitchID(ctx context.Context, channelID string) (string, bool, error) {
	var raw bson.M
	err := b.collection(usersCollection).FindOne(ctx, bson.M{
		"accounts.id":   channelID,
		"accounts.type": "twitch",
	}, options.FindOne().SetProjection(bson.M{"plan_tier": 1})).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return doc.String(raw, "plan_tier"), true, nil
}
