package raids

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

type MongoAnalyticsStore struct {
	history *mongo.Collection
	summary *mongo.Collection
	events  *mongo.Collection
}

func journaledCollection(db *mongo.Database, name string) *mongo.Collection {
	journal := true
	return db.Collection(name, options.Collection().SetWriteConcern(&writeconcern.WriteConcern{W: 1, Journal: &journal}))
}

func NewMongoAnalyticsStore(db *mongo.Database) *MongoAnalyticsStore {
	return &MongoAnalyticsStore{
		history: journaledCollection(db, HistoryCollection),
		summary: journaledCollection(db, SummaryCollection),
		events:  journaledCollection(db, DomainEventCollection),
	}
}

func withTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, d)
}

func (s *MongoAnalyticsStore) QueueSummary(ctx context.Context, channelID string, now time.Time) error {
	update := bson.M{
		"$set": bson.M{"dirtyAt": now, "nextRefreshAt": now},
		"$setOnInsert": bson.M{
			"leaseUntil":  time.UnixMilli(0).UTC(),
			"error":       false,
			"rustPending": false,
		},
	}
	_, err := s.summary.UpdateOne(ctx, bson.M{"_id": channelID}, update, options.UpdateOne().SetUpsert(true))
	if err != nil && mongo.IsDuplicateKeyError(err) {
		_, err = s.summary.UpdateOne(ctx, bson.M{"_id": channelID}, update)
	}
	return err
}

func (s *MongoAnalyticsStore) UpsertHistory(ctx context.Context, id string, setOnInsert map[string]any) error {
	_, err := s.history.UpdateOne(ctx, bson.M{"_id": id}, bson.M{"$setOnInsert": setOnInsert}, options.UpdateOne().SetUpsert(true))
	if err != nil && mongo.IsDuplicateKeyError(err) {
		return nil
	}
	return err
}

func (s *MongoAnalyticsStore) ClaimSummary(ctx context.Context, now, wallNow time.Time, owner string, lease time.Duration) (map[string]any, error) {
	filter := bson.M{
		"nextRefreshAt": bson.M{"$lte": now},
		"leaseUntil":    bson.M{"$lte": wallNow},
	}
	update := bson.M{"$set": bson.M{"owner": owner, "leaseUntil": wallNow.Add(lease)}}
	opts := options.FindOneAndUpdate().
		SetReturnDocument(options.After).
		SetSort(bson.D{{Key: "nextRefreshAt", Value: 1}})
	var out bson.M
	err := s.summary.FindOneAndUpdate(ctx, filter, update, opts).Decode(&out)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (s *MongoAnalyticsStore) RenewSummaryLease(ctx context.Context, id, owner string, wallNow time.Time, lease time.Duration) (bool, error) {
	result, err := s.summary.UpdateOne(ctx,
		bson.M{"_id": id, "owner": owner, "leaseUntil": bson.M{"$gt": wallNow}},
		bson.M{"$set": bson.M{"leaseUntil": wallNow.Add(lease)}})
	if err != nil {
		return false, err
	}
	return result.MatchedCount > 0, nil
}

func (s *MongoAnalyticsStore) AssertSummaryOwner(ctx context.Context, id, owner string, wallNow time.Time) (bool, error) {
	var out bson.M
	err := s.summary.FindOne(ctx,
		bson.M{"_id": id, "owner": owner, "leaseUntil": bson.M{"$gt": wallNow}},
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

func (s *MongoAnalyticsStore) FindFollowDue(ctx context.Context, channelID string, rangeStart, now, repairBefore time.Time, limit int) ([]FollowDueRow, error) {
	queryCtx, cancel := withTimeout(ctx, 2000*time.Millisecond)
	defer cancel()
	cursor, err := s.history.Find(queryCtx, followDueFilter(channelID, rangeStart, now, repairBefore),
		options.Find().
			SetSort(bson.D{{Key: "followsComputedAt", Value: 1}, {Key: "occurredAt", Value: 1}}).
			SetLimit(int64(limit)),
	)
	if err != nil {
		return nil, err
	}
	defer cursor.Close(context.Background())
	var docs []bson.M
	if err := cursor.All(queryCtx, &docs); err != nil {
		return nil, err
	}
	rows := make([]FollowDueRow, 0, len(docs))
	for _, m := range docs {
		row := FollowDueRow{
			ID:                doc.String(m, "_id"),
			OccurredAt:        doc.Time(m, "occurredAt"),
			FollowsComputedAt: optionalMapTime(m, "followsComputedAt"),
			FollowWindowEnd:   optionalMapTime(m, "followWindowEnd"),
		}
		if v, ok := m["followsAfter"]; ok && v != nil {
			switch n := v.(type) {
			case float64:
				row.FollowsAfter = &n
			case float32:
				f := float64(n)
				row.FollowsAfter = &f
			case int:
				f := float64(n)
				row.FollowsAfter = &f
			case int32:
				f := float64(n)
				row.FollowsAfter = &f
			case int64:
				f := float64(n)
				row.FollowsAfter = &f
			}
		}
		rows = append(rows, row)
	}
	return rows, nil
}

func (s *MongoAnalyticsStore) FindNextIncoming(ctx context.Context, channelID string, occurredAt time.Time, id string, now time.Time) (*time.Time, error) {
	queryCtx, cancel := withTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	filter := bson.M{
		"channelID": channelID,
		"direction": "incoming",
		"expiresAt": bson.M{"$gt": now},
		"$or": []bson.M{
			{"occurredAt": bson.M{"$gt": occurredAt}},
			{"occurredAt": occurredAt, "_id": bson.M{"$gt": id}},
		},
	}
	var out bson.M
	err := s.history.FindOne(queryCtx, filter,
		options.FindOne().
			SetSort(bson.D{{Key: "occurredAt", Value: 1}, {Key: "_id", Value: 1}}).
			SetProjection(bson.M{"occurredAt": 1}),
	).Decode(&out)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	raw, ok := out["occurredAt"]
	if !ok || raw == nil {
		return nil, nil
	}
	switch t := raw.(type) {
	case time.Time:
		copy := t
		return &copy, nil
	case bson.DateTime:
		copy := t.Time()
		return &copy, nil
	default:
		return nil, nil
	}
}

func (s *MongoAnalyticsStore) CountFollowEvents(ctx context.Context, channelID string, from, to time.Time, now time.Time) (int64, error) {
	queryCtx, cancel := withTimeout(ctx, 2000*time.Millisecond)
	defer cancel()
	filter := bson.M{
		"channelID":  channelID,
		"source":     "twitch-eventsub",
		"type":       "channel.follow.received",
		"occurredAt": bson.M{"$gte": from, "$lt": to},
		"expiresAt":  bson.M{"$gt": now},
	}
	return s.events.CountDocuments(queryCtx, filter)
}

func (s *MongoAnalyticsStore) MarkRustPending(ctx context.Context, id, owner string, wallNow time.Time) (bool, error) {
	result, err := s.summary.UpdateOne(ctx,
		bson.M{"_id": id, "owner": owner, "leaseUntil": bson.M{"$gt": wallNow}},
		bson.M{"$set": bson.M{"rustPending": true}})
	if err != nil {
		return false, err
	}
	return result.MatchedCount > 0, nil
}

func (s *MongoAnalyticsStore) BulkSetFollows(ctx context.Context, ops []FollowUpdate) error {
	if len(ops) == 0 {
		return nil
	}
	models := make([]mongo.WriteModel, len(ops))
	for i, op := range ops {
		models[i] = mongo.NewUpdateOneModel().
			SetFilter(bson.M{"_id": op.ID}).
			SetUpdate(bson.M{"$set": op.Values})
	}
	_, err := s.history.BulkWrite(ctx, models, options.BulkWrite().SetOrdered(false))
	return err
}

func (s *MongoAnalyticsStore) HasPendingFollow(ctx context.Context, channelID string, rangeStart, now, repairBefore time.Time, excludeIDs []string) (bool, error) {
	queryCtx, cancel := withTimeout(ctx, 2000*time.Millisecond)
	defer cancel()
	filter := followDueFilter(channelID, rangeStart, now, repairBefore)
	filter["_id"] = bson.M{"$nin": excludeIDs}
	if excludeIDs == nil {
		filter["_id"] = bson.M{"$nin": []string{}}
	}
	var out bson.M
	err := s.history.FindOne(queryCtx, filter, options.FindOne().SetProjection(bson.M{"_id": 1})).Decode(&out)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func (s *MongoAnalyticsStore) ScanSourceRows(ctx context.Context, channelID string, now time.Time, add func(bson.Raw) error) error {
	queryCtx, cancel := withTimeout(ctx, 3000*time.Millisecond)
	defer cancel()
	projection := bson.M{
		"_id": 1, "direction": 1, "peerID": 1, "peerLogin": 1, "peerName": 1,
		"viewers": 1, "occurredAt": 1, "expiresAt": 1, "followsAfter": 1, "followWindowEnd": 1,
	}
	cursor, err := s.history.Find(queryCtx,
		bson.M{"channelID": channelID, "expiresAt": bson.M{"$gt": now}},
		options.Find().
			SetSort(bson.D{{Key: "occurredAt", Value: -1}, {Key: "_id", Value: 1}}).
			SetBatchSize(100).
			SetProjection(projection),
	)
	if err != nil {
		return err
	}
	defer cursor.Close(context.Background())
	for cursor.Next(queryCtx) {
		var raw bson.Raw
		if err := cursor.Decode(&raw); err != nil {
			return err
		}
		if err := add(raw); err != nil {
			return err
		}
	}
	if err := cursor.Err(); err != nil {
		return err
	}
	return nil
}

func convertPayloadNumbers(value any) any {
	switch x := value.(type) {
	case bson.M:
		out := make(map[string]any, len(x))
		for k, v := range x {
			out[k] = convertPayloadNumbers(v)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, v := range x {
			out[k] = convertPayloadNumbers(v)
		}
		return out
	case bson.D:
		return convertPayloadNumbers(doc.Map(x))
	case bson.A:
		out := make(bson.A, len(x))
		for i, v := range x {
			out[i] = convertPayloadNumbers(v)
		}
		return out
	case []any:
		out := make(bson.A, len(x))
		for i, v := range x {
			out[i] = convertPayloadNumbers(v)
		}
		return out
	case int:
		return float64(x)
	case int8:
		return float64(x)
	case int16:
		return float64(x)
	case int32:
		return float64(x)
	case int64:
		return float64(x)
	case uint:
		return float64(x)
	case uint8:
		return float64(x)
	case uint16:
		return float64(x)
	case uint32:
		return float64(x)
	case uint64:
		return float64(x)
	case float32:
		return float64(x)
	default:
		return x
	}
}

func periodRecentStage(direction string) bson.A {
	return bson.A{
		bson.D{{Key: "$match", Value: bson.M{"direction": direction}}},
		bson.D{{Key: "$limit", Value: 5}},
		bson.D{{Key: "$project", Value: bson.D{
			{Key: "_id", Value: 0},
			{Key: "peerID", Value: 1},
			{Key: "peerName", Value: 1},
			{Key: "peerLogin", Value: 1},
			{Key: "viewers", Value: 1},
			{Key: "occurredAt", Value: 1},
			{Key: "followsAfter", Value: 1},
			{Key: "followWindowEnd", Value: 1},
		}}},
	}
}

func periodTopStage(direction string) bson.A {
	return bson.A{
		bson.D{{Key: "$match", Value: bson.M{"direction": direction}}},
		bson.D{{Key: "$group", Value: bson.M{
			"_id":     "$peerID",
			"count":   bson.M{"$sum": 1},
			"viewers": bson.M{"$sum": "$viewers"},
			"name":    bson.M{"$first": "$peerName"},
			"login":   bson.M{"$first": "$peerLogin"},
			"lastAt":  bson.M{"$first": "$occurredAt"},
		}}},
		bson.D{{Key: "$sort", Value: bson.D{{Key: "count", Value: -1}, {Key: "_id", Value: 1}}}},
		bson.D{{Key: "$limit", Value: 5}},
	}
}

func (s *MongoAnalyticsStore) AggregatePeriod(ctx context.Context, channelID string, days int, now time.Time) (map[string]any, error) {
	rangeStart := RaidRangeStart(days, now)
	pipeline := bson.A{
		bson.D{{Key: "$match", Value: bson.M{
			"channelID":  channelID,
			"occurredAt": bson.M{"$gte": rangeStart, "$lte": now},
			"expiresAt":  bson.M{"$gt": now},
		}}},
		bson.D{{Key: "$sort", Value: bson.D{{Key: "occurredAt", Value: -1}, {Key: "_id", Value: 1}}}},
		bson.D{{Key: "$facet", Value: bson.M{
			"totals": bson.A{
				bson.D{{Key: "$group", Value: bson.M{
					"_id":          "$direction",
					"raids":        bson.M{"$sum": 1},
					"viewers":      bson.M{"$sum": "$viewers"},
					"biggest":      bson.M{"$max": "$viewers"},
					"followsAfter": bson.M{"$sum": "$followsAfter"},
					"evaluatedRaids": bson.M{"$sum": bson.M{
						"$cond": bson.A{bson.M{"$ne": bson.A{"$followsAfter", nil}}, 1, 0},
					}},
					"firstAt": bson.M{"$min": "$occurredAt"},
				}}},
			},
			"incoming":    periodRecentStage("incoming"),
			"outgoing":    periodRecentStage("outgoing"),
			"topIncoming": periodTopStage("incoming"),
			"topOutgoing": periodTopStage("outgoing"),
		}}},
	}
	queryCtx, cancel := withTimeout(ctx, 3000*time.Millisecond)
	defer cancel()
	cursor, err := s.history.Aggregate(queryCtx, pipeline)
	if err != nil {
		return nil, err
	}
	defer cursor.Close(context.Background())
	if !cursor.Next(queryCtx) {
		if err := cursor.Err(); err != nil {
			return nil, err
		}
		// The facet stage normally returns a document even with no matches.
		return map[string]any{}, nil
	}
	var out bson.M
	if err := cursor.Decode(&out); err != nil {
		return nil, err
	}
	if err := cursor.Err(); err != nil {
		return nil, err
	}
	converted := convertPayloadNumbers(out).(map[string]any)
	for _, key := range []string{"totals", "incoming", "outgoing", "topIncoming", "topOutgoing"} {
		if _, ok := converted[key]; !ok {
			converted[key] = bson.A{}
		}
	}
	return converted, nil
}

func (s *MongoAnalyticsStore) AggregateReciprocity(ctx context.Context, channelID string, peers []string, now time.Time) (map[string]time.Time, error) {
	pipeline := bson.A{
		bson.D{{Key: "$match", Value: bson.M{
			"channelID":  channelID,
			"direction":  "outgoing",
			"peerID":     bson.M{"$in": peers},
			"expiresAt":  bson.M{"$gt": now},
			"occurredAt": bson.M{"$lte": now},
		}}},
		bson.D{{Key: "$group", Value: bson.M{
			"_id":    "$peerID",
			"lastAt": bson.M{"$max": "$occurredAt"},
		}}},
	}
	queryCtx, cancel := withTimeout(ctx, 2000*time.Millisecond)
	defer cancel()
	cursor, err := s.history.Aggregate(queryCtx, pipeline)
	if err != nil {
		return nil, err
	}
	defer cursor.Close(context.Background())
	var docs []bson.M
	if err := cursor.All(queryCtx, &docs); err != nil {
		return nil, err
	}
	out := make(map[string]time.Time, len(docs))
	for _, row := range docs {
		id := doc.String(row, "_id")
		if id == "" {
			continue
		}
		t := doc.Time(row, "lastAt")
		if !t.IsZero() {
			out[id] = t
		}
	}
	return out, nil
}

func (s *MongoAnalyticsStore) PublishSummary(ctx context.Context, id, owner string, dirtyAt *time.Time, wallNow time.Time, values map[string]any, unsetNext bool) (bool, error) {
	var dirty any
	if dirtyAt != nil {
		dirty = *dirtyAt
	}
	filter := bson.M{
		"_id":        id,
		"owner":      owner,
		"leaseUntil": bson.M{"$gt": wallNow},
		"dirtyAt":    dirty,
	}
	update := bson.M{"$set": values}
	if unsetNext {
		update["$unset"] = bson.M{"nextRefreshAt": ""}
	}
	result, err := s.summary.UpdateOne(ctx, filter, update)
	if err != nil {
		return false, err
	}
	return result.MatchedCount > 0, nil
}

func (s *MongoAnalyticsStore) MarkSummaryError(ctx context.Context, id, owner string, dirtyAt *time.Time, wallNow time.Time, next time.Time) error {
	var dirty any
	if dirtyAt != nil {
		dirty = *dirtyAt
	}
	filter := bson.M{
		"_id":        id,
		"owner":      owner,
		"leaseUntil": bson.M{"$gt": wallNow},
		"dirtyAt":    dirty,
	}
	_, err := s.summary.UpdateOne(ctx, filter, bson.M{"$set": bson.M{
		"error":         true,
		"nextRefreshAt": next,
	}})
	return err
}

func (s *MongoAnalyticsStore) ReleaseSummary(ctx context.Context, id, owner string) error {
	_, err := s.summary.UpdateOne(ctx,
		bson.M{"_id": id, "owner": owner},
		bson.M{"$set": bson.M{"leaseUntil": time.UnixMilli(0).UTC()}})
	return err
}

func (s *MongoAnalyticsStore) BacklogHealth(ctx context.Context, now time.Time) (int64, bool, time.Time, error) {
	due := bson.M{"nextRefreshAt": bson.M{"$lte": now}}
	index := bson.D{{Key: "nextRefreshAt", Value: 1}, {Key: "leaseUntil", Value: 1}}
	countCtx, cancelCount := withTimeout(ctx, 750*time.Millisecond)
	count, err := s.summary.CountDocuments(countCtx, due, options.Count().SetHint(index))
	cancelCount()
	if err != nil {
		return 0, false, time.Time{}, err
	}
	if count == 0 {
		return 0, false, time.Time{}, nil
	}
	findCtx, cancelFind := withTimeout(ctx, 750*time.Millisecond)
	defer cancelFind()
	var oldest bson.M
	err = s.summary.FindOne(findCtx, due,
		options.FindOne().
			SetSort(bson.D{{Key: "nextRefreshAt", Value: 1}}).
			SetProjection(bson.D{{Key: "_id", Value: 0}, {Key: "nextRefreshAt", Value: 1}}).
			SetHint(index),
	).Decode(&oldest)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return count, false, time.Time{}, nil
	}
	if err != nil {
		return 0, false, time.Time{}, err
	}
	raw, ok := oldest["nextRefreshAt"]
	if !ok {
		return 0, false, time.Time{}, invalidProjection()
	}
	var oldestTime time.Time
	switch t := raw.(type) {
	case time.Time:
		oldestTime = t.UTC()
	case bson.DateTime:
		oldestTime = t.Time().UTC()
	default:
		return 0, false, time.Time{}, invalidProjection()
	}
	return count, true, oldestTime, nil
}
