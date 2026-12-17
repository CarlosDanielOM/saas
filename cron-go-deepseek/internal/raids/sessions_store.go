package raids

import (
	"context"
	"errors"
	"fmt"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"dimacron/internal/doc"
)

type MongoSessionStore struct {
	sessions  *mongo.Collection
	followers *mongo.Collection
	requests  *mongo.Collection
	users     *mongo.Collection
	settings  *mongo.Collection
	actions   *mongo.Collection
	controls  *mongo.Collection
	events    *mongo.Collection
}

func NewMongoSessionStore(db *mongo.Database) *MongoSessionStore {
	return &MongoSessionStore{
		sessions:  journaledCollection(db, SessionCollection),
		followers: journaledCollection(db, FollowerCollection),
		requests:  journaledCollection(db, RequestCollection),
		users:     db.Collection(UsersCollection),
		settings:  db.Collection(SettingsCollection),
		actions:   journaledCollection(db, ActionCollection),
		controls:  journaledCollection(db, ControlCollection),
		events:    db.Collection(DomainEventCollection),
	}
}

func parseRaidSession(m bson.M) *RaidSession {
	if m == nil {
		return nil
	}
	session := &RaidSession{
		ID:              doc.String(m, "_id"),
		ChannelID:       doc.String(m, "channelID"),
		EventID:         doc.String(m, "eventID"),
		RaiderID:        doc.String(m, "raiderID"),
		RaiderLogin:     doc.String(m, "raiderLogin"),
		RaiderName:      doc.String(m, "raiderName"),
		Viewers:         doc.Float(m, "viewers"),
		StartedAt:       doc.Time(m, "startedAt"),
		EndedAt:         optionalMapTime(m, "endedAt"),
		CaptureUntil:    doc.Time(m, "captureUntil"),
		RetentionHours:  doc.Float(m, "retentionHours"),
		ExpiresAt:       doc.Time(m, "expiresAt"),
		PurgeAt:         doc.Time(m, "purgeAt"),
		BackfillUntil:   doc.Time(m, "backfillUntil"),
		BackfillCursor:  doc.String(m, "backfillCursor"),
		BackfillDone:    doc.Bool(m, "backfillDone"),
		ManualRequestID: doc.String(m, "manualRequestID"),
	}
	return session
}

func stringArray(value any) []string {
	arr := doc.Array(value)
	if arr == nil {
		return nil
	}
	out := make([]string, 0, len(arr))
	for _, item := range arr {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func parseRaidFollower(m bson.M) RaidFollower {
	if m == nil {
		return RaidFollower{}
	}
	return RaidFollower{
		ID:                 doc.String(m, "_id"),
		ChannelID:          doc.String(m, "channelID"),
		SessionID:          doc.String(m, "sessionID"),
		EventID:            doc.String(m, "eventID"),
		UserID:             doc.String(m, "userID"),
		Login:              doc.String(m, "login"),
		Name:               doc.String(m, "name"),
		FollowedAt:         doc.Time(m, "followedAt"),
		RecordedAt:         doc.Time(m, "recordedAt"),
		QueuedRequestIDs:   stringArray(m["queuedRequestIDs"]),
		EligibleRequestIDs: stringArray(m["eligibleRequestIDs"]),
		PurgeAt:            doc.Time(m, "purgeAt"),
	}
}

func parseRaidRequest(m bson.M) *RaidRequest {
	if m == nil {
		return nil
	}
	includeFuture := false
	includePresent := false
	if v, ok := m["includeFuture"]; ok {
		if b, ok := v.(bool); ok {
			includeFuture = b
			includePresent = true
		}
	}
	return &RaidRequest{
		ID:                   doc.String(m, "_id"),
		ChannelID:            doc.String(m, "channelID"),
		SessionID:            doc.String(m, "sessionID"),
		ActorID:              doc.String(m, "actorID"),
		UserID:               doc.String(m, "userID"),
		Origin:               doc.String(m, "origin"),
		IncludeFuture:        includeFuture,
		IncludeFuturePresent: includePresent,
		RequestedAt:          doc.Time(m, "requestedAt"),
		ExpiresAt:            doc.Time(m, "expiresAt"),
		PurgeAt:              doc.Time(m, "purgeAt"),
		Status:               doc.String(m, "status"),
		LockedUntil:          optionalMapTime(m, "lockedUntil"),
		LeaseToken:           doc.String(m, "leaseToken"),
		NextAttemptAt:        optionalMapTime(m, "nextAttemptAt"),
	}
}

func (s *MongoSessionStore) FindRaidSessionAt(ctx context.Context, channelID string, at, wallNow time.Time) (*RaidSession, error) {
	var out bson.M
	err := s.sessions.FindOne(ctx,
		bson.M{"channelID": channelID, "startedAt": bson.M{"$lte": at}, "purgeAt": bson.M{"$gt": wallNow}},
		options.FindOne().SetSort(bson.D{{Key: "startedAt", Value: -1}, {Key: "_id", Value: -1}}),
	).Decode(&out)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return parseRaidSession(out), nil
}

func (s *MongoSessionStore) FindRaidSessionForRequest(ctx context.Context, sessionID, channelID string, now time.Time) (*RaidSession, error) {
	var out bson.M
	err := s.sessions.FindOne(ctx, bson.M{"_id": sessionID, "channelID": channelID, "expiresAt": bson.M{"$gt": now}}).Decode(&out)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return parseRaidSession(out), nil
}

func (s *MongoSessionStore) FindNextSessionStart(ctx context.Context, channelID string, after time.Time) (*RaidSession, error) {
	var out bson.M
	err := s.sessions.FindOne(ctx,
		bson.M{"channelID": channelID, "startedAt": bson.M{"$gt": after}},
		options.FindOne().SetSort(bson.D{{Key: "startedAt", Value: 1}}),
	).Decode(&out)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return parseRaidSession(out), nil
}

func (s *MongoSessionStore) InsertRaidSession(ctx context.Context, id string, setOnInsert map[string]any) error {
	_, err := s.sessions.UpdateOne(ctx, bson.M{"_id": id},
		bson.M{"$setOnInsert": setOnInsert},
		options.UpdateOne().SetUpsert(true))
	return err
}

func (s *MongoSessionStore) FindRaidSessionByID(ctx context.Context, id string) (*RaidSession, error) {
	var out bson.M
	err := s.sessions.FindOne(ctx, bson.M{"_id": id}).Decode(&out)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return parseRaidSession(out), nil
}

func (s *MongoSessionStore) RepairEarlierSessionEnds(ctx context.Context, channelID string, before time.Time) error {
	_, err := s.sessions.UpdateMany(ctx,
		bson.M{
			"channelID": channelID,
			"startedAt": bson.M{"$lt": before},
			"$or": []bson.M{
				{"endedAt": nil},
				{"endedAt": bson.M{"$gt": before}},
			},
		},
		bson.M{"$set": bson.M{"endedAt": before}})
	return err
}

func (s *MongoSessionStore) SetSessionEndedAt(ctx context.Context, id string, endedAt time.Time) error {
	_, err := s.sessions.UpdateOne(ctx, bson.M{"_id": id}, bson.M{"$set": bson.M{"endedAt": endedAt}})
	return err
}

func (s *MongoSessionStore) SetSessionCaptureUntilMax(ctx context.Context, id string, captureUntil time.Time) error {
	_, err := s.sessions.UpdateOne(ctx, bson.M{"_id": id}, bson.M{"$max": bson.M{"captureUntil": captureUntil}})
	return err
}

func (s *MongoSessionStore) SetSessionBackfillCursor(ctx context.Context, id, oldCursor, newCursor string, done bool) error {
	_, err := s.sessions.UpdateOne(ctx,
		bson.M{"_id": id, "backfillCursor": oldCursor},
		bson.M{"$set": bson.M{"backfillCursor": newCursor, "backfillDone": done}})
	return err
}

func (s *MongoSessionStore) SetSessionManualRequest(ctx context.Context, id, requestID string) error {
	_, err := s.sessions.UpdateOne(ctx, bson.M{"_id": id}, bson.M{"$set": bson.M{"manualRequestID": requestID}})
	return err
}

func (s *MongoSessionStore) FindSessionForRetentionWiden(ctx context.Context, now time.Time) (*RaidSession, error) {
	var out bson.M
	cutoff := time.UnixMilli(now.UnixMilli() - 72*3600_000).UTC()
	err := s.sessions.FindOne(ctx, bson.M{
		"retentionHours": bson.M{"$lt": 72},
		"expiresAt":      bson.M{"$gt": now},
		"startedAt":      bson.M{"$gt": cutoff},
	}).Decode(&out)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return parseRaidSession(out), nil
}

func (s *MongoSessionStore) WidenSessionRetention(ctx context.Context, id string, expiresAt, purgeAt time.Time) error {
	_, err := s.sessions.UpdateOne(ctx, bson.M{"_id": id}, bson.M{
		"$set": bson.M{"retentionHours": 72},
		"$max": bson.M{"expiresAt": expiresAt, "purgeAt": purgeAt},
	})
	return err
}

func (s *MongoSessionStore) FindSessionForBackfill(ctx context.Context, now time.Time) (*RaidSession, error) {
	var out bson.M
	err := s.sessions.FindOne(ctx,
		bson.M{"backfillDone": false, "expiresAt": bson.M{"$gt": now}},
		options.FindOne().SetSort(bson.D{{Key: "startedAt", Value: 1}}),
	).Decode(&out)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return parseRaidSession(out), nil
}

func (s *MongoSessionStore) existsSession(ctx context.Context, filter bson.M) (bool, error) {
	var out bson.M
	err := s.sessions.FindOne(ctx, filter, options.FindOne().SetProjection(bson.M{"_id": 1})).Decode(&out)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func (s *MongoSessionStore) ExistsSessionRetentionWiden(ctx context.Context, now time.Time) (bool, error) {
	cutoff := time.UnixMilli(now.UnixMilli() - 72*3600_000).UTC()
	return s.existsSession(ctx, bson.M{
		"retentionHours": bson.M{"$lt": 72},
		"expiresAt":      bson.M{"$gt": now},
		"startedAt":      bson.M{"$gt": cutoff},
	})
}

func (s *MongoSessionStore) ExistsSessionBackfill(ctx context.Context, now time.Time) (bool, error) {
	return s.existsSession(ctx, bson.M{"backfillDone": false, "expiresAt": bson.M{"$gt": now}})
}

func formatObjectID(value any) string {
	switch x := value.(type) {
	case bson.ObjectID:
		return x.Hex()
	case *bson.ObjectID:
		if x != nil {
			return x.Hex()
		}
		return ""
	case string:
		return x
	default:
		if value == nil {
			return ""
		}
		return fmt.Sprintf("%v", value)
	}
}

func (s *MongoSessionStore) FindBackfillEvents(ctx context.Context, channelID string, startedAt, backfillUntil time.Time, cursor string, limit int) ([]BackfillEvent, error) {
	filter := bson.M{
		"channelID":  channelID,
		"source":     "twitch-eventsub",
		"type":       "channel.follow.received",
		"occurredAt": bson.M{"$gte": startedAt, "$lte": backfillUntil},
	}
	if cursor != "" {
		objectID, err := bson.ObjectIDFromHex(cursor)
		if err != nil {
			return nil, err
		}
		filter["_id"] = bson.M{"$gt": objectID}
	}
	cursorObj, err := s.events.Find(ctx, filter,
		options.Find().
			SetSort(bson.D{{Key: "_id", Value: 1}}).
			SetLimit(int64(limit)),
	)
	if err != nil {
		return nil, err
	}
	defer cursorObj.Close(context.Background())
	var docs []bson.M
	if err := cursorObj.All(ctx, &docs); err != nil {
		return nil, err
	}
	events := make([]BackfillEvent, 0, len(docs))
	for _, m := range docs {
		event := BackfillEvent{
			ID:          formatObjectID(m["_id"]),
			EventKey:    doc.String(m, "eventKey"),
			OccurredAt:  doc.Time(m, "occurredAt"),
			JournaledAt: doc.Time(m, "journaledAt"),
		}
		raw := doc.Map(doc.Map(m, "payload"), "event")
		if raw != nil {
			event.UserID = raw["user_id"]
			event.UserLogin = raw["user_login"]
			event.UserName = raw["user_name"]
		}
		events = append(events, event)
	}
	return events, nil
}

func (s *MongoSessionStore) UpdateFollowersForSession(ctx context.Context, channelID string, markerAt time.Time, nextStart *time.Time, sessionID string, purgeAt time.Time) error {
	followedFilter := bson.M{"$gte": markerAt}
	if nextStart != nil {
		followedFilter["$lt"] = *nextStart
	}
	_, err := s.followers.UpdateMany(ctx,
		bson.M{
			"channelID":  channelID,
			"followedAt": followedFilter,
			"sessionID":  bson.M{"$ne": sessionID},
		},
		bson.M{"$set": bson.M{
			"sessionID":          sessionID,
			"queuedRequestIDs":   []string{},
			"eligibleRequestIDs": []string{},
			"purgeAt":            purgeAt,
		}})
	return err
}

func (s *MongoSessionStore) FindLastFollowerFollowedAt(ctx context.Context, sessionID string) (*time.Time, error) {
	var out bson.M
	err := s.followers.FindOne(ctx,
		bson.M{"sessionID": sessionID},
		options.FindOne().
			SetSort(bson.D{{Key: "followedAt", Value: -1}}).
			SetProjection(bson.M{"followedAt": 1}),
	).Decode(&out)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	t := doc.Time(out, "followedAt")
	if t.IsZero() {
		return nil, nil
	}
	return &t, nil
}

func (s *MongoSessionStore) UpsertFollower(ctx context.Context, id string, setOnInsert map[string]any) error {
	_, err := s.followers.UpdateOne(ctx, bson.M{"_id": id},
		bson.M{"$setOnInsert": setOnInsert},
		options.UpdateOne().SetUpsert(true))
	return err
}

func (s *MongoSessionStore) ReassignFollowerSession(ctx context.Context, id, sessionID string, purgeAt time.Time) error {
	_, err := s.followers.UpdateOne(ctx, bson.M{"_id": id}, bson.M{"$set": bson.M{
		"sessionID":          sessionID,
		"queuedRequestIDs":   []string{},
		"eligibleRequestIDs": []string{},
		"purgeAt":            purgeAt,
	}})
	return err
}

func (s *MongoSessionStore) AddEligibleRequest(ctx context.Context, followerID, sessionID, requestID string) error {
	_, err := s.followers.UpdateOne(ctx,
		bson.M{"_id": followerID, "sessionID": sessionID},
		bson.M{"$addToSet": bson.M{"eligibleRequestIDs": requestID}})
	return err
}

func (s *MongoSessionStore) ExistsFollowerInSession(ctx context.Context, sessionID, channelID, userID string) (bool, error) {
	var out bson.M
	err := s.followers.FindOne(ctx,
		bson.M{"sessionID": sessionID, "channelID": channelID, "userID": userID},
		options.FindOne().SetProjection(bson.M{"_id": 1}),
	).Decode(&out)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func (s *MongoSessionStore) AddEligibleRequestsToWindow(ctx context.Context, channelID, sessionID string, from, to time.Time, requestID string) error {
	_, err := s.followers.UpdateMany(ctx,
		bson.M{
			"channelID":  channelID,
			"sessionID":  sessionID,
			"recordedAt": bson.M{"$gte": from, "$lte": to},
		},
		bson.M{"$addToSet": bson.M{"eligibleRequestIDs": requestID}})
	return err
}

func (s *MongoSessionStore) FindModerationFollowers(ctx context.Context, request RaidRequest) ([]RaidFollower, error) {
	orFilters := []bson.M{
		{"recordedAt": bson.M{"$lte": request.RequestedAt}},
	}
	if request.IncludeFuture {
		orFilters = append(orFilters, bson.M{"eligibleRequestIDs": request.ID})
	}
	filter := bson.M{
		"sessionID":        request.SessionID,
		"channelID":        request.ChannelID,
		"queuedRequestIDs": bson.M{"$ne": request.ID},
		"$or":              orFilters,
	}
	if request.UserID != "" {
		filter["userID"] = request.UserID
	}
	cursor, err := s.followers.Find(ctx, filter,
		options.Find().
			SetSort(bson.D{{Key: "followedAt", Value: 1}, {Key: "_id", Value: 1}}).
			SetLimit(SessionBatch),
	)
	if err != nil {
		return nil, err
	}
	defer cursor.Close(context.Background())
	var docs []bson.M
	if err := cursor.All(ctx, &docs); err != nil {
		return nil, err
	}
	out := make([]RaidFollower, 0, len(docs))
	for _, m := range docs {
		out = append(out, parseRaidFollower(m))
	}
	return out, nil
}

func (s *MongoSessionStore) MarkFollowerQueued(ctx context.Context, followerID, sessionID, requestID string) error {
	_, err := s.followers.UpdateOne(ctx,
		bson.M{"_id": followerID, "sessionID": sessionID},
		bson.M{"$addToSet": bson.M{"queuedRequestIDs": requestID}})
	return err
}

func (s *MongoSessionStore) WidenFollowerPurge(ctx context.Context, sessionID string, purgeAt time.Time) error {
	_, err := s.followers.UpdateMany(ctx,
		bson.M{"sessionID": sessionID},
		bson.M{"$max": bson.M{"purgeAt": purgeAt}})
	return err
}

func (s *MongoSessionStore) FindRequestByID(ctx context.Context, id string) (*RaidRequest, error) {
	var out bson.M
	err := s.requests.FindOne(ctx, bson.M{"_id": id}).Decode(&out)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return parseRaidRequest(out), nil
}

func (s *MongoSessionStore) InsertRequest(ctx context.Context, id string, setOnInsert map[string]any) error {
	_, err := s.requests.UpdateOne(ctx, bson.M{"_id": id},
		bson.M{"$setOnInsert": setOnInsert},
		options.UpdateOne().SetUpsert(true))
	return err
}

func (s *MongoSessionStore) UpdateRequestStatus(ctx context.Context, id, status string) error {
	_, err := s.requests.UpdateOne(ctx, bson.M{"_id": id}, bson.M{"$set": bson.M{"status": status}})
	return err
}

func (s *MongoSessionStore) SetRequestIncludeFuture(ctx context.Context, id string, include bool) error {
	_, err := s.requests.UpdateOne(ctx, bson.M{"_id": id}, bson.M{"$set": bson.M{"includeFuture": include}})
	return err
}

func (s *MongoSessionStore) AuthorizeRequestToPending(ctx context.Context, id string) error {
	_, err := s.requests.UpdateOne(ctx,
		bson.M{"_id": id, "status": "authorizing"},
		bson.M{"$set": bson.M{"status": "pending"}})
	return err
}

func (s *MongoSessionStore) ActivateCompletedRequest(ctx context.Context, id string, now time.Time) error {
	_, err := s.requests.UpdateOne(ctx,
		bson.M{"_id": id, "status": "completed", "expiresAt": bson.M{"$gt": now}},
		bson.M{"$set": bson.M{"status": "active"}})
	return err
}

func (s *MongoSessionStore) ExpireRequests(ctx context.Context, now time.Time) error {
	_, err := s.requests.UpdateMany(ctx,
		bson.M{"status": bson.M{"$in": []string{"authorizing", "pending", "active"}}, "expiresAt": bson.M{"$lte": now}},
		bson.M{"$set": bson.M{"status": "expired"}})
	return err
}

func (s *MongoSessionStore) FindStaleAuthorizing(ctx context.Context, now time.Time) (*RaidRequest, error) {
	var out bson.M
	err := s.requests.FindOne(ctx, bson.M{
		"status":      "authorizing",
		"requestedAt": bson.M{"$lte": time.UnixMilli(now.UnixMilli() - 10000).UTC()},
		"expiresAt":   bson.M{"$gt": now},
	}).Decode(&out)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return parseRaidRequest(out), nil
}

func (s *MongoSessionStore) SetAuthorizingStatus(ctx context.Context, id, status string) error {
	_, err := s.requests.UpdateOne(ctx,
		bson.M{"_id": id, "status": "authorizing"},
		bson.M{"$set": bson.M{"status": status}})
	return err
}

func (s *MongoSessionStore) FindAndLeaseModerationRequest(ctx context.Context, now time.Time, token string) (*RaidRequest, error) {
	var out bson.M
	err := s.requests.FindOneAndUpdate(ctx,
		bson.M{
			"status":        bson.M{"$in": []string{"pending", "active"}},
			"nextAttemptAt": bson.M{"$lte": now},
			"lockedUntil":   bson.M{"$lte": now},
			"expiresAt":     bson.M{"$gt": now},
		},
		bson.M{"$set": bson.M{"leaseToken": token, "lockedUntil": now.Add(time.Minute)}},
		options.FindOneAndUpdate().
			SetReturnDocument(options.After).
			SetSort(bson.D{{Key: "nextAttemptAt", Value: 1}, {Key: "requestedAt", Value: 1}}),
	).Decode(&out)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return parseRaidRequest(out), nil
}

func (s *MongoSessionStore) UpdateRequestStatusFenced(ctx context.Context, id, token, status string, nextAttemptAt time.Time) error {
	_, err := s.requests.UpdateOne(ctx,
		bson.M{"_id": id, "leaseToken": token},
		bson.M{"$set": bson.M{"status": status, "nextAttemptAt": nextAttemptAt}})
	return err
}

func (s *MongoSessionStore) CancelRequestFenced(ctx context.Context, id, token string) error {
	_, err := s.requests.UpdateOne(ctx,
		bson.M{"_id": id, "leaseToken": token},
		bson.M{"$set": bson.M{"status": "cancelled"}})
	return err
}

func (s *MongoSessionStore) ReleaseRequestLease(ctx context.Context, id, token string) error {
	_, err := s.requests.UpdateOne(ctx,
		bson.M{"_id": id, "leaseToken": token},
		bson.M{"$set": bson.M{"lockedUntil": time.UnixMilli(0).UTC(), "leaseToken": ""}})
	return err
}

func (s *MongoSessionStore) ExistsReadyAuthorizing(ctx context.Context, now time.Time) (bool, error) {
	var out bson.M
	err := s.requests.FindOne(ctx,
		bson.M{
			"status":      "authorizing",
			"requestedAt": bson.M{"$lte": time.UnixMilli(now.UnixMilli() - 10000).UTC()},
			"expiresAt":   bson.M{"$gt": now},
		},
		options.FindOne().SetProjection(bson.M{"_id": 1}),
	).Decode(&out)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func (s *MongoSessionStore) ExistsReadyModerationRequest(ctx context.Context, now time.Time) (bool, error) {
	var out bson.M
	err := s.requests.FindOne(ctx,
		bson.M{
			"status":        bson.M{"$in": []string{"pending", "active"}},
			"nextAttemptAt": bson.M{"$lte": now},
			"lockedUntil":   bson.M{"$lte": now},
			"expiresAt":     bson.M{"$gt": now},
		},
		options.FindOne().SetProjection(bson.M{"_id": 1}),
	).Decode(&out)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func (s *MongoSessionStore) FindSettings(ctx context.Context, channelID string) (DefenseSettings, error) {
	var out bson.M
	err := s.settings.FindOne(ctx, bson.M{"channelID": channelID}).Decode(&out)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return DefenseSettings{}, nil
	}
	if err != nil {
		return DefenseSettings{}, err
	}
	return ParseDefenseSettings(out), nil
}

func (s *MongoSessionStore) FindOwnerPlanTier(ctx context.Context, channelID string) (string, error) {
	var out bson.M
	err := s.users.FindOne(ctx,
		bson.M{"accounts": bson.M{"$elemMatch": bson.M{"type": "twitch", "id": channelID}}},
		options.FindOne().SetProjection(bson.M{"plan_tier": 1}),
	).Decode(&out)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return doc.String(out, "plan_tier"), nil
}

func (s *MongoSessionStore) RetainControl(ctx context.Context, channelID string, expiresAt time.Time) error {
	update := bson.M{
		"$max": bson.M{"pendingUntil": expiresAt},
		"$setOnInsert": bson.M{
			"cancelledThrough": time.UnixMilli(0).UTC(),
			"nextAllowedAt":    time.UnixMilli(0).UTC(),
			"lastServedAt":     time.UnixMilli(0).UTC(),
			"ratePerSecond":    5.0,
			"successStreak":    0.0,
			"lockedUntil":      time.UnixMilli(0).UTC(),
			"leaseToken":       "",
		},
	}
	_, err := s.controls.UpdateOne(ctx, bson.M{"_id": channelID}, update, options.UpdateOne().SetUpsert(true))
	if err != nil && mongo.IsDuplicateKeyError(err) {
		_, err = s.controls.UpdateOne(ctx, bson.M{"_id": channelID}, update)
	}
	return err
}

func (s *MongoSessionStore) FindCancelledThrough(ctx context.Context, channelID string) (int64, error) {
	var out bson.M
	err := s.controls.FindOne(ctx,
		bson.M{"_id": channelID},
		options.FindOne().SetProjection(bson.M{"cancelledThrough": 1}),
	).Decode(&out)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	raw, ok := out["cancelledThrough"]
	if !ok || raw == nil {
		return 0, nil
	}
	switch t := raw.(type) {
	case time.Time:
		return t.UnixMilli(), nil
	case bson.DateTime:
		return t.Time().UnixMilli(), nil
	default:
		return 0, nil
	}
}

func (s *MongoSessionStore) InsertAction(ctx context.Context, id string, setOnInsert, set map[string]any) error {
	update := bson.M{"$setOnInsert": setOnInsert}
	if len(set) > 0 {
		update["$set"] = set
	}
	_, err := s.actions.UpdateOne(ctx, bson.M{"_id": id}, update, options.UpdateOne().SetUpsert(true))
	if err != nil && mongo.IsDuplicateKeyError(err) {
		var existing bson.M
		findErr := s.actions.FindOne(ctx, bson.M{"_id": id}, options.FindOne().SetProjection(bson.M{"_id": 1})).Decode(&existing)
		if errors.Is(findErr, mongo.ErrNoDocuments) {
			return err
		}
		if findErr != nil {
			return findErr
		}
		return nil
	}
	return err
}
