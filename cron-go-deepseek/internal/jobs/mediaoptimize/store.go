package mediaoptimize

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"dimacron/internal/doc"
	"dimacron/internal/media"
)

const (
	deletionRetryBase = 5 * time.Minute
	deletionRetryMax  = 6 * time.Hour
)

type mongoStore struct {
	collection    *mongo.Collection
	budget        *mongo.Collection
	backfillLimit *int64
}

func mongoContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	// Mirrors Mongoose { timeoutMS: 5000 }: store operations use their own
	// bounded timeout and are not tied to the job's stopping signal, so a
	// shutdown still commits lease refunds and cleanup; context values (tracing)
	// are preserved.
	return context.WithTimeout(context.WithoutCancel(ctx), mongoOpTimeout)
}

// newStore builds the Mongo optimize store and initializes the durable
// backfill counter when a finite positive cap is configured.
func newStore(ctx context.Context, database *mongo.Database, collectionName string, backfillLimit *int64) (*mongoStore, error) {
	if database == nil {
		return nil, errors.New("media optimize Mongo database is unavailable")
	}
	if collectionName == "" {
		return nil, errors.New("media optimize collection name is empty")
	}
	store := &mongoStore{collection: database.Collection(collectionName), backfillLimit: backfillLimit}
	if backfillLimit != nil && *backfillLimit > 0 {
		store.budget = database.Collection(backfillColl)
		opCtx, cancel := mongoContext(ctx)
		defer cancel()
		_, err := store.budget.UpdateOne(opCtx,
			bson.M{"_id": backfillID},
			bson.M{"$setOnInsert": bson.M{"used": 0}},
			options.UpdateOne().SetUpsert(true))
		if err != nil {
			return nil, err
		}
	}
	return store, nil
}

func queueFilter(queue OptimizeQueue, now time.Time) bson.M {
	switch queue {
	case QueueBackfill:
		return bson.M{"optimize": nil}
	case QueueExhausted:
		return bson.M{
			"optimize.status":     "running",
			"optimize.leaseUntil": bson.M{"$lte": now},
			"optimize.attempts":   bson.M{"$gte": maxAttempts},
		}
	default:
		return bson.M{
			"$or": bson.A{
				bson.M{
					"optimize.status": "pending",
					"$or": bson.A{
						bson.M{"optimize.nextAttemptAt": nil},
						bson.M{"optimize.nextAttemptAt": bson.M{"$lte": now}},
					},
				},
				bson.M{
					"optimize.status":     "running",
					"optimize.leaseUntil": bson.M{"$lte": now},
					"optimize.attempts":   bson.M{"$lt": maxAttempts},
				},
			},
		}
	}
}

func claimFilter(queue OptimizeQueue, now time.Time) bson.M {
	filter := queueFilter(queue, now)
	filter["deletedAt"] = nil
	filter["scope"] = bson.M{"$ne": "system"}
	filter["s3Key"] = bson.M{"$not": bson.Regex{Pattern: `^library/thumbnails/`}}
	return filter
}

func ownershipFilter(job *ClaimedMedia, now time.Time) (bson.M, error) {
	if job == nil {
		return nil, errors.New("media optimize job is missing")
	}
	objectID, err := bson.ObjectIDFromHex(job.ID)
	if err != nil {
		return nil, fmt.Errorf("invalid media asset id")
	}
	return bson.M{
		"_id":                 objectID,
		"s3Key":               job.S3Key,
		"deletedAt":           nil,
		"optimize.status":     "running",
		"optimize.claim":      job.Claim,
		"optimize.leaseUntil": bson.M{"$gt": now},
	}, nil
}

func claimPipeline(token string, now time.Time, incrementAttempt bool) bson.A {
	increment := 1
	if !incrementAttempt {
		increment = 0
	}
	return bson.A{
		bson.D{{Key: "$set", Value: bson.D{{Key: "optimize", Value: bson.D{{Key: "$mergeObjects", Value: bson.A{
			bson.D{
				{Key: "version", Value: media.MediaOptimizeVersion},
				{Key: "reasons", Value: bson.A{}},
				{Key: "pendingKeys", Value: bson.A{}},
				{Key: "failedKinds", Value: bson.A{}},
			},
			"$optimize",
			bson.D{
				{Key: "status", Value: "running"},
				{Key: "claim", Value: token},
				{Key: "leaseUntil", Value: now.Add(jobLease)},
				{Key: "updatedAt", Value: now},
				{Key: "attempts", Value: bson.D{{Key: "$add", Value: bson.A{
					bson.D{{Key: "$ifNull", Value: bson.A{"$optimize.attempts", 0}}},
					increment,
				}}}},
			},
		}}}}}}},
	}
}

func (s *mongoStore) Claim(ctx context.Context, queue OptimizeQueue, token string, now time.Time) (*ClaimedMedia, error) {
	if s == nil || s.collection == nil {
		return nil, errors.New("media optimize Mongo collection is unavailable")
	}
	if queue == QueueBackfill && s.backfillLimit != nil && *s.backfillLimit == 0 {
		return nil, nil
	}
	filter := claimFilter(queue, now)
	limited := queue == QueueBackfill && s.budget != nil && s.backfillLimit != nil && *s.backfillLimit > 0
	if limited {
		findCtx, cancelFind := mongoContext(ctx)
		var existing bson.M
		err := s.collection.FindOne(findCtx, filter, options.FindOne().SetProjection(bson.M{"_id": 1})).Decode(&existing)
		cancelFind()
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		reserveCtx, cancelReserve := mongoContext(ctx)
		reserved, err := s.budget.UpdateOne(reserveCtx,
			bson.M{"_id": backfillID, "used": bson.M{"$lt": *s.backfillLimit}},
			bson.M{"$inc": bson.M{"used": 1}})
		cancelReserve()
		if err != nil {
			return nil, err
		}
		if reserved.MatchedCount == 0 {
			return nil, nil
		}
	}
	opCtx, cancel := mongoContext(ctx)
	defer cancel()
	var row bson.M
	err := s.collection.FindOneAndUpdate(opCtx,
		filter,
		claimPipeline(token, now, queue != QueueExhausted),
		options.FindOneAndUpdate().
			SetSort(bson.D{{Key: "createdAt", Value: -1}}).
			SetReturnDocument(options.After),
	).Decode(&row)
	if errors.Is(err, mongo.ErrNoDocuments) {
		if limited {
			undoCtx, cancelUndo := mongoContext(ctx)
			_, undoErr := s.budget.UpdateOne(undoCtx,
				bson.M{"_id": backfillID},
				bson.M{"$inc": bson.M{"used": -1}})
			cancelUndo()
			if undoErr != nil {
				return nil, undoErr
			}
		}
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if doc.Map(row, "optimize") == nil {
		return nil, nil
	}
	return claimedMediaFromRow(row, token)
}

func (s *mongoStore) Heartbeat(ctx context.Context, job *ClaimedMedia, now time.Time) (bool, error) {
	if s == nil || s.collection == nil {
		return false, errors.New("media optimize Mongo collection is unavailable")
	}
	filter, err := ownershipFilter(job, now)
	if err != nil {
		return false, err
	}
	opCtx, cancel := mongoContext(ctx)
	defer cancel()
	result, err := s.collection.UpdateOne(opCtx, filter, bson.M{"$set": bson.M{
		"optimize.leaseUntil": now.Add(jobLease),
		"optimize.updatedAt":  now,
	}})
	if err != nil {
		return false, err
	}
	return result.MatchedCount == 1, nil
}

func (s *mongoStore) TrackUpload(ctx context.Context, job *ClaimedMedia, key string, now time.Time) (bool, error) {
	if s == nil || s.collection == nil {
		return false, errors.New("media optimize Mongo collection is unavailable")
	}
	filter, err := ownershipFilter(job, now)
	if err != nil {
		return false, err
	}
	opCtx, cancel := mongoContext(ctx)
	defer cancel()
	result, err := s.collection.UpdateOne(opCtx, filter, bson.M{"$addToSet": bson.M{"optimize.pendingKeys": key}})
	if err != nil {
		return false, err
	}
	return result.MatchedCount == 1, nil
}

func nullableTimeValue(value *time.Time) any {
	if value == nil {
		return nil
	}
	return *value
}

func nullableStringValue(value *string) any {
	if value == nil {
		return nil
	}
	return *value
}

func optimizeDocument(state FinishedState) bson.D {
	return bson.D{
		{Key: "status", Value: state.Status},
		{Key: "attempts", Value: state.Attempts},
		{Key: "nextAttemptAt", Value: nullableTimeValue(state.NextAttemptAt)},
		{Key: "reasons", Value: nonNilStrings(state.Reasons)},
		{Key: "failedKinds", Value: nonNilVariantKinds(state.FailedKinds)},
		{Key: "lastError", Value: nullableStringValue(state.LastError)},
		{Key: "version", Value: state.Version},
		{Key: "pendingKeys", Value: nonNilStrings(state.PendingKeys)},
		{Key: "updatedAt", Value: state.UpdatedAt},
		{Key: "claim", Value: nil},
		{Key: "leaseUntil", Value: nil},
	}
}

func (s *mongoStore) Finish(ctx context.Context, job *ClaimedMedia, state FinishedState, probe *media.Probe, variants *[]MediaVariant) (bool, error) {
	if s == nil || s.collection == nil {
		return false, errors.New("media optimize Mongo collection is unavailable")
	}
	filter, err := ownershipFilter(job, state.UpdatedAt)
	if err != nil {
		return false, err
	}
	set := bson.D{{Key: "optimize", Value: optimizeDocument(state)}}
	if probe != nil {
		set = append(set, bson.E{Key: "probe", Value: probe})
	}
	if variants != nil {
		values := *variants
		if values == nil {
			values = make([]MediaVariant, 0)
		}
		set = append(set, bson.E{Key: "variants", Value: values})
	}
	opCtx, cancel := mongoContext(ctx)
	defer cancel()
	result, err := s.collection.UpdateOne(opCtx, filter, bson.D{{Key: "$set", Value: set}})
	if err != nil {
		return false, err
	}
	return result.MatchedCount == 1, nil
}

func objectIDHex(value any) string {
	switch id := value.(type) {
	case bson.ObjectID:
		return id.Hex()
	case *bson.ObjectID:
		if id != nil {
			return id.Hex()
		}
	case string:
		return id
	}
	return ""
}

func objectIDValue(value any) (bson.ObjectID, bool) {
	switch id := value.(type) {
	case bson.ObjectID:
		return id, true
	case *bson.ObjectID:
		if id != nil {
			return *id, true
		}
	}
	return bson.ObjectID{}, false
}

func stringSliceValue(value any) []string {
	items := doc.Array(value)
	if items == nil {
		return nil
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		if text, ok := item.(string); ok {
			out = append(out, text)
		}
	}
	return out
}

func variantKindSliceValue(value any) []media.VariantKind {
	items := doc.Array(value)
	if items == nil {
		return nil
	}
	out := make([]media.VariantKind, 0, len(items))
	for _, item := range items {
		if text, ok := item.(string); ok {
			out = append(out, media.VariantKind(text))
		}
	}
	return out
}

func nullableTimePointer(value any) *time.Time {
	switch date := value.(type) {
	case time.Time:
		copied := date
		return &copied
	case *time.Time:
		if date == nil {
			return nil
		}
		copied := *date
		return &copied
	case bson.DateTime:
		copied := date.Time()
		return &copied
	default:
		return nil
	}
}

func nullableStringPointer(value any) *string {
	if text, ok := value.(string); ok {
		return stringPointer(text)
	}
	return nil
}

func decodeOptimizeState(raw any) MediaOptimizeState {
	optimize := doc.Map(raw)
	if optimize == nil {
		return MediaOptimizeState{}
	}
	return MediaOptimizeState{
		Status:        doc.String(optimize, "status"),
		Version:       int(doc.Int(optimize, "version")),
		Reasons:       stringSliceValue(doc.Get(optimize, "reasons")),
		Attempts:      int(doc.Int(optimize, "attempts")),
		NextAttemptAt: nullableTimePointer(doc.Get(optimize, "nextAttemptAt")),
		Claim:         nullableStringPointer(doc.Get(optimize, "claim")),
		LeaseUntil:    nullableTimePointer(doc.Get(optimize, "leaseUntil")),
		PendingKeys:   stringSliceValue(doc.Get(optimize, "pendingKeys")),
		FailedKinds:   variantKindSliceValue(doc.Get(optimize, "failedKinds")),
		LastError:     nullableStringPointer(doc.Get(optimize, "lastError")),
		UpdatedAt:     doc.Time(optimize, "updatedAt"),
	}
}

func claimedMediaFromRow(row bson.M, token string) (*ClaimedMedia, error) {
	idRaw := doc.Get(row, "_id")
	id := objectIDHex(idRaw)
	if id == "" {
		return nil, errors.New("media asset has no ObjectID")
	}
	optimize := doc.Map(row, "optimize")
	if optimize == nil {
		return nil, errors.New("media asset has no optimize state")
	}
	fileName := doc.String(row, "originalName")
	if fileName == "" {
		fileName = doc.String(row, "fileName")
	}
	return &ClaimedMedia{
		ID:        id,
		S3Key:     doc.String(row, "s3Key"),
		FileName:  fileName,
		MimeType:  doc.String(row, "mimeType"),
		MediaType: doc.String(row, "mediaType"),
		Bytes:     doc.Int(row, "bytes"),
		Claim:     token,
		Optimize:  decodeOptimizeState(optimize),
	}, nil
}

// SweepCallbacks are the tombstone sweep's storage and log boundaries.
type SweepCallbacks struct {
	DeleteKeys func(ctx context.Context, keys []string) ([]string, error)
	Log        func(ctx context.Context, message string, details any)
}

func deletionSweepFilter(now time.Time) bson.M {
	return bson.M{
		"deletedAt":            bson.M{"$type": "date"},
		"deletion.requestedAt": bson.M{"$type": "date", "$lte": now.Add(-deletionGrace)},
		// Exact shapes before the limit: arrays would match the dotted paths and
		// could fill every batch.
		"$nor": bson.A{
			bson.M{"deletion": bson.M{"$type": "array"}},
			bson.M{"deletion.requestedAt": bson.M{"$type": "array"}},
		},
		"$or": bson.A{
			bson.M{"deletion.nextAttemptAt": nil},
			bson.M{"deletion.nextAttemptAt": bson.M{"$lte": now}},
		},
	}
}

func deletionProjection() bson.M {
	return bson.M{
		"deletion":             1,
		"optimize.pendingKeys": 1,
		"variants.s3Key":       1,
		"s3Key":                1,
		"scope":                1,
		"thumbnailAssetID":     1,
	}
}

func deletionRecord(row bson.M) (time.Time, bool) {
	deletion := doc.Map(row, "deletion")
	if deletion == nil {
		return time.Time{}, false
	}
	switch requested := doc.Get(deletion, "requestedAt").(type) {
	case time.Time:
		return requested, true
	case *time.Time:
		if requested != nil {
			return *requested, true
		}
	case bson.DateTime:
		return requested.Time(), true
	}
	return time.Time{}, false
}

func deletionKeys(row bson.M) []string {
	keys := make([]string, 0)
	add := func(key string) {
		if key != "" {
			keys = append(keys, key)
		}
	}
	add(doc.String(row, "s3Key"))
	if deletion := doc.Map(row, "deletion"); deletion != nil {
		for _, item := range doc.Array(doc.Get(deletion, "keys")) {
			if key, ok := item.(string); ok {
				add(key)
			}
		}
	}
	if optimize := doc.Map(row, "optimize"); optimize != nil {
		for _, item := range doc.Array(doc.Get(optimize, "pendingKeys")) {
			if key, ok := item.(string); ok {
				add(key)
			}
		}
	}
	for _, item := range doc.Array(doc.Get(row, "variants")) {
		variant := doc.Map(item)
		if variant == nil {
			continue
		}
		add(doc.String(variant, "s3Key"))
	}
	return keys
}

func deletionAttempts(value any) int {
	switch number := value.(type) {
	case int:
		return positiveSafeInt(int64(number))
	case int8:
		return positiveSafeInt(int64(number))
	case int16:
		return positiveSafeInt(int64(number))
	case int32:
		return positiveSafeInt(int64(number))
	case int64:
		return positiveSafeInt(number)
	case uint:
		if uint64(number) <= uint64(maxSafeInteger) {
			return int(number)
		}
	case uint8:
		return int(number)
	case uint16:
		return int(number)
	case uint32:
		return int(number)
	case uint64:
		if number > 0 && number <= uint64(maxSafeInteger) {
			return int(number)
		}
	case float32:
		return positiveSafeFloat(float64(number))
	case float64:
		return positiveSafeFloat(number)
	}
	return 0
}

func positiveSafeInt(value int64) int {
	if value > 0 && value <= maxSafeInteger {
		return int(value)
	}
	return 0
}

func positiveSafeFloat(value float64) int {
	if math.IsNaN(value) || math.IsInf(value, 0) || value <= 0 || value > float64(maxSafeInteger) || math.Trunc(value) != value {
		return 0
	}
	return int(value)
}

func deletionRetryDelay(attempts int) time.Duration {
	if attempts <= 0 {
		return deletionRetryBase
	}
	if attempts >= 7 {
		return deletionRetryMax
	}
	delay := deletionRetryBase << uint(attempts)
	if delay > deletionRetryMax {
		return deletionRetryMax
	}
	return delay
}

func (s *mongoStore) findOne(ctx context.Context, filter, projection any) (bson.M, error) {
	opCtx, cancel := mongoContext(ctx)
	defer cancel()
	var row bson.M
	err := s.collection.FindOne(opCtx, filter, options.FindOne().SetProjection(projection)).Decode(&row)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return row, nil
}

func (s *mongoStore) hasOtherLiveThumbnailParent(ctx context.Context, thumbnailAssetID bson.ObjectID, parentID any) (bool, error) {
	row, err := s.findOne(ctx,
		bson.M{
			"_id":              bson.M{"$ne": parentID},
			"thumbnailAssetID": thumbnailAssetID,
			"deletedAt":        nil,
		},
		bson.M{"_id": 1})
	if err != nil {
		return false, err
	}
	return row != nil, nil
}

func (s *mongoStore) deleteOne(ctx context.Context, filter any) error {
	opCtx, cancel := mongoContext(ctx)
	defer cancel()
	_, err := s.collection.DeleteOne(opCtx, filter)
	return err
}

func callSweepLog(callbacks SweepCallbacks, ctx context.Context, message string, details any) {
	if callbacks.Log != nil {
		callbacks.Log(ctx, message, details)
	}
}

func (s *mongoStore) SweepDeletions(ctx context.Context, now time.Time, callbacks SweepCallbacks) (SweepOutcome, error) {
	if s == nil || s.collection == nil {
		return SweepOutcome{}, errors.New("media optimize Mongo collection is unavailable")
	}
	queryCtx, cancelQuery := mongoContext(ctx)
	cursor, err := s.collection.Find(queryCtx,
		deletionSweepFilter(now),
		options.Find().
			SetProjection(deletionProjection()).
			SetSort(bson.D{{Key: "deletion.requestedAt", Value: 1}}).
			SetLimit(deletionBatchSize))
	if err != nil {
		cancelQuery()
		return SweepOutcome{}, err
	}
	rows := make([]bson.M, 0, deletionBatchSize)
	for cursor.Next(queryCtx) {
		var row bson.M
		if err := cursor.Decode(&row); err != nil {
			_ = cursor.Close(context.Background())
			cancelQuery()
			return SweepOutcome{}, err
		}
		rows = append(rows, row)
	}
	if err := cursor.Err(); err != nil {
		_ = cursor.Close(context.Background())
		cancelQuery()
		return SweepOutcome{}, err
	}
	_ = cursor.Close(context.Background())
	cancelQuery()

	outcome := SweepOutcome{}
	malformed := 0
	for _, row := range rows {
		if ctx != nil && ctx.Err() != nil {
			break
		}
		idRaw := doc.Get(row, "_id")
		idHex := objectIDHex(idRaw)
		requestedAt, ok := deletionRecord(row)
		if !ok {
			malformed++
			continue
		}
		outcome.Events++
		tombstone := bson.M{
			"_id":                  idRaw,
			"deletedAt":            bson.M{"$type": "date"},
			"deletion.requestedAt": requestedAt,
		}
		deletion := doc.Map(row, "deletion")
		sharedSystemAsset := false
		completed := false
		rowErr := func() error {
			if doc.String(row, "scope") == "system" {
				if selfID, ok := objectIDValue(idRaw); ok {
					other, err := s.hasOtherLiveThumbnailParent(ctx, selfID, idRaw)
					if err != nil {
						return err
					}
					sharedSystemAsset = other
				}
			}
			if sharedSystemAsset {
				return nil
			}
			linked := false
			var thumbnailID bson.ObjectID
			if thumbnailNumber, ok := objectIDValue(doc.Get(row, "thumbnailAssetID")); ok {
				linked = true
				thumbnailID = thumbnailNumber
			}
			shared := false
			if linked {
				other, err := s.hasOtherLiveThumbnailParent(ctx, thumbnailID, idRaw)
				if err != nil {
					return err
				}
				shared = other
			}
			var thumbnail bson.M
			if linked {
				found, err := s.findOne(ctx,
					bson.M{"_id": thumbnailID, "scope": "system"},
					deletionProjection())
				if err != nil {
					return err
				}
				thumbnail = found
			}
			keySet := newStringSet(deletionKeys(row))
			if thumbnail != nil {
				for _, key := range deletionKeys(thumbnail) {
					if shared {
						keySet.Delete(key)
					} else {
						keySet.Add(key)
					}
				}
			}
			if callbacks.DeleteKeys == nil {
				return errors.New("delete callback is not configured")
			}
			failedKeys, err := callbacks.DeleteKeys(ctx, keySet.Values())
			if err != nil {
				return err
			}
			if len(failedKeys) == 0 {
				if thumbnail != nil && !shared {
					if err := s.deleteOne(ctx, bson.M{"_id": thumbnailID, "scope": "system"}); err != nil {
						return err
					}
				}
				if err := s.deleteOne(ctx, tombstone); err != nil {
					return err
				}
				completed = true
				return nil
			}
			callSweepLog(callbacks, ctx, "Could not delete tombstoned media keys", map[string]any{
				"id":   idHex,
				"keys": failedKeys,
			})
			return nil
		}()
		if rowErr != nil {
			callSweepLog(callbacks, ctx, "Could not complete tombstoned media cleanup", map[string]any{
				"id":    idHex,
				"error": errorText(rowErr),
			})
		}
		if completed {
			continue
		}
		if !sharedSystemAsset {
			outcome.Failed = true
		}
		previous := deletionAttempts(doc.Get(deletion, "attempts"))
		delay := deletionRetryDelay(previous)
		updateCtx, cancelUpdate := mongoContext(ctx)
		_, updateErr := s.collection.UpdateOne(updateCtx, tombstone, bson.D{{Key: "$set", Value: bson.D{
			{Key: "deletion.attempts", Value: previous + 1},
			{Key: "deletion.nextAttemptAt", Value: now.Add(delay)},
		}}})
		cancelUpdate()
		if updateErr != nil {
			outcome.Failed = true
			callSweepLog(callbacks, ctx, "Could not schedule tombstoned media retry", map[string]any{
				"id":    idHex,
				"error": errorText(updateErr),
			})
		}
	}
	if malformed > 0 {
		callSweepLog(callbacks, ctx, "Skipping malformed media deletion records", map[string]any{
			"count": malformed,
		})
	}
	return outcome, nil
}
