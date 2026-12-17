package streamactivity

import (
	"context"
	"errors"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"dimacron/internal/activity"
	"dimacron/internal/doc"
	"dimacron/internal/platform"
)

type mongoStore struct {
	env        *platform.Env
	activities *mongo.Collection
	aggregates *mongo.Collection
	states     *mongo.Collection
	sessions   *mongo.Collection
}

func newStore(env *platform.Env, db *mongo.Database) *mongoStore {
	return &mongoStore{
		env:        env,
		activities: db.Collection(activity.StreamActivityCollection),
		aggregates: db.Collection(activity.StreamAggregateCollection),
		states:     db.Collection(activity.StreamStateCollection),
		sessions:   db.Collection(activity.StreamSessionsCollection),
	}
}

func (s *mongoStore) EnsureStreamState(ctx context.Context) error {
	_, err := s.states.UpdateOne(
		ctx,
		bson.D{{Key: "_id", Value: activity.StreamStateID}},
		bson.D{{Key: "$setOnInsert", Value: bson.D{
			{Key: "seq", Value: float64(0)},
			{Key: "leaseUntil", Value: activity.Epoch()},
		}}},
		options.UpdateOne().SetUpsert(true),
	)
	return err
}

func (s *mongoStore) ClaimStreamState(ctx context.Context, owner string, now, leaseUntil time.Time) (*activity.StreamProjectionState, error) {
	result := s.states.FindOneAndUpdate(
		ctx,
		bson.D{
			{Key: "_id", Value: activity.StreamStateID},
			{Key: "leaseUntil", Value: bson.D{{Key: "$lte", Value: now}}},
		},
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "owner", Value: owner},
			{Key: "leaseUntil", Value: leaseUntil},
		}}},
		options.FindOneAndUpdate().SetReturnDocument(options.After),
	)
	var raw bson.M
	if err := result.Decode(&raw); err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil, nil
		}
		return nil, err
	}
	state := &activity.StreamProjectionState{
		ID:  activity.IDString(doc.Get(raw, "_id")),
		Seq: doc.Int(raw, "seq"),
	}
	if state.ID == "" {
		state.ID = activity.StreamStateID
	}
	if active := doc.Map(raw, "active"); active != nil {
		state.ActiveSeq = doc.Int(active, "seq")
		state.ActiveIDs = activity.DecodeStringIDs(doc.Array(active, "ids"))
	}
	return state, nil
}

func (s *mongoStore) RenewStreamLease(ctx context.Context, stateID, owner string, leaseUntil time.Time) (bool, error) {
	result, err := s.states.UpdateOne(
		ctx,
		bson.D{{Key: "_id", Value: stateID}, {Key: "owner", Value: owner}},
		bson.D{{Key: "$set", Value: bson.D{{Key: "leaseUntil", Value: leaseUntil}}}},
	)
	if err != nil {
		return false, err
	}
	return result.MatchedCount > 0, nil
}

func (s *mongoStore) StreamStateOwned(ctx context.Context, stateID, owner string, after time.Time) (bool, error) {
	result := s.states.FindOne(
		ctx,
		bson.D{
			{Key: "_id", Value: stateID},
			{Key: "owner", Value: owner},
			{Key: "leaseUntil", Value: bson.D{{Key: "$gt", Value: after}}},
		},
		options.FindOne().SetProjection(bson.D{{Key: "_id", Value: 1}}),
	)
	var raw bson.M
	if err := result.Decode(&raw); err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func (s *mongoStore) FindPendingStreamActivityIDs(ctx context.Context, now time.Time, limit int) ([]string, error) {
	queryCtx, cancel := activity.MaxTimeContext(ctx, 2*time.Second)
	defer cancel()
	cursor, err := s.activities.Find(
		queryCtx,
		bson.D{
			{Key: "processed", Value: false},
			{Key: "expiresAt", Value: bson.D{{Key: "$gt", Value: now}}},
		},
		options.Find().
			SetSort(bson.D{{Key: "occurredAt", Value: 1}, {Key: "_id", Value: 1}}).
			SetLimit(int64(limit)).
			SetProjection(bson.D{{Key: "_id", Value: 1}}),
	)
	if err != nil {
		return nil, err
	}
	defer activity.CloseCursor(cursor)
	ids := make([]string, 0, limit)
	for cursor.Next(queryCtx) {
		var raw bson.M
		if err := cursor.Decode(&raw); err != nil {
			return nil, err
		}
		ids = append(ids, activity.IDString(doc.Get(raw, "_id")))
	}
	if err := cursor.Err(); err != nil {
		return nil, err
	}
	return ids, nil
}

func (s *mongoStore) SaveStreamActive(ctx context.Context, stateID, owner string, seq int64, ids []string) (bool, error) {
	result, err := s.states.UpdateOne(
		ctx,
		bson.D{{Key: "_id", Value: stateID}, {Key: "owner", Value: owner}},
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "active", Value: bson.D{
				{Key: "seq", Value: float64(seq)},
				{Key: "ids", Value: ids},
			}},
			{Key: "seq", Value: float64(seq)},
		}}},
	)
	if err != nil {
		return false, err
	}
	return result.MatchedCount > 0, nil
}

func (s *mongoStore) FindStreamActivities(ctx context.Context, ids []string) ([]activity.ActivityRow, error) {
	cursor, err := s.activities.Find(
		ctx,
		bson.D{{Key: "_id", Value: bson.D{{Key: "$in", Value: ids}}}},
	)
	if err != nil {
		return nil, err
	}
	defer activity.CloseCursor(cursor)
	rows := make([]activity.ActivityRow, 0, len(ids))
	for cursor.Next(ctx) {
		var raw bson.M
		if err := cursor.Decode(&raw); err != nil {
			return nil, err
		}
		rows = append(rows, activity.DecodeActivityRow(raw))
	}
	if err := cursor.Err(); err != nil {
		return nil, err
	}
	return rows, nil
}

func (s *mongoStore) BulkInsertDistinct(ctx context.Context, docs []activity.StreamDistinctDoc) error {
	models := make([]mongo.WriteModel, 0, len(docs))
	for _, item := range docs {
		setOnInsert := bson.D{
			{Key: "channelID", Value: item.ChannelID},
			{Key: "session_id", Value: item.SessionID},
			{Key: "scope", Value: "distinct"},
			{Key: "kind", Value: "message"},
			{Key: "actor", Value: item.Actor},
			{Key: "key", Value: ""},
			{Key: "bucket", Value: float64(item.Bucket)},
			{Key: "firstSeq", Value: float64(item.FirstSeq)},
			{Key: "expiresAt", Value: item.ExpiresAt},
		}
		for _, field := range aggregateNumericDefaults {
			setOnInsert = append(setOnInsert, bson.E{Key: field, Value: float64(0)})
		}
		models = append(models, mongo.NewUpdateOneModel().
			SetFilter(bson.D{{Key: "_id", Value: item.ID}}).
			SetUpdate(bson.D{{Key: "$setOnInsert", Value: setOnInsert}}).
			SetUpsert(true))
	}
	_, err := s.aggregates.BulkWrite(ctx, models, options.BulkWrite().SetOrdered(true))
	return err
}

func (s *mongoStore) FindDistinctInsertedIDs(ctx context.Context, ids []string, seq int64) ([]string, error) {
	cursor, err := s.aggregates.Find(
		ctx,
		bson.D{
			{Key: "_id", Value: bson.D{{Key: "$in", Value: ids}}},
			{Key: "firstSeq", Value: float64(seq)},
		},
		options.Find().SetProjection(bson.D{{Key: "_id", Value: 1}}),
	)
	if err != nil {
		return nil, err
	}
	defer activity.CloseCursor(cursor)
	inserted := make([]string, 0)
	for cursor.Next(ctx) {
		var raw bson.M
		if err := cursor.Decode(&raw); err != nil {
			return nil, err
		}
		inserted = append(inserted, activity.IDString(doc.Get(raw, "_id")))
	}
	if err := cursor.Err(); err != nil {
		return nil, err
	}
	return inserted, nil
}

var aggregateNumericDefaults = []string{
	"count",
	"messages",
	"commands",
	"emotes",
	"emoteMessages",
	"chatters",
	"failures",
	"redemptions",
	"follows",
	"subs",
	"bits",
	"raids",
	"lastSeq",
}

func (s *mongoStore) BulkUpsertStreamAggregates(ctx context.Context, ops []activity.StreamAggregateOp) error {
	models := make([]mongo.WriteModel, 0, len(ops))
	for _, op := range ops {
		setOnInsert := bson.D{
			{Key: "channelID", Value: op.ChannelID},
			{Key: "session_id", Value: op.SessionID},
			{Key: "scope", Value: op.Scope},
			{Key: "kind", Value: op.Kind},
			{Key: "key", Value: op.Key},
			{Key: "actor", Value: op.Actor},
			{Key: "bucket", Value: float64(op.Bucket)},
			{Key: "label", Value: op.Label},
		}
		for _, field := range aggregateNumericDefaults {
			if _, present := op.Inc[field]; present {
				continue
			}
			if field == "lastSeq" {
				continue
			}
			setOnInsert = append(setOnInsert, bson.E{Key: field, Value: float64(0)})
		}
		setDoc := bson.D{
			{Key: "lastSeq", Value: float64(op.Seq)},
			{Key: "updatedAt", Value: op.UpdatedAt},
		}
		minDoc := bson.D{{Key: "firstAt", Value: op.FirstAt}}
		if op.MessageAt != nil {
			minDoc = append(minDoc, bson.E{Key: "messageStartedAt", Value: *op.MessageAt})
		}
		update := bson.D{
			{Key: "$setOnInsert", Value: setOnInsert},
			{Key: "$set", Value: setDoc},
			{Key: "$min", Value: minDoc},
			{Key: "$max", Value: bson.D{{Key: "expiresAt", Value: op.ExpiresAt}}},
		}
		if len(op.Inc) > 0 {
			inc := make(bson.D, 0, len(op.Inc))
			for name, value := range op.Inc {
				inc = append(inc, bson.E{Key: name, Value: value})
			}
			update = append(update, bson.E{Key: "$inc", Value: inc})
		}
		models = append(models, mongo.NewUpdateOneModel().
			SetFilter(bson.D{
				{Key: "_id", Value: op.ID},
				{Key: "$or", Value: bson.A{
					bson.D{{Key: "lastSeq", Value: bson.D{{Key: "$lt", Value: float64(op.Seq)}}}},
					bson.D{{Key: "lastSeq", Value: bson.D{{Key: "$exists", Value: false}}}},
				}},
			}).
			SetUpdate(update).
			SetUpsert(true))
	}
	_, err := s.aggregates.BulkWrite(ctx, models, options.BulkWrite().SetOrdered(false))
	return err
}

func (s *mongoStore) MarkStreamActivitiesProcessed(ctx context.Context, ids []string) error {
	_, err := s.activities.UpdateMany(
		ctx,
		bson.D{{Key: "_id", Value: bson.D{{Key: "$in", Value: ids}}}},
		bson.D{{Key: "$set", Value: bson.D{{Key: "processed", Value: true}}}},
	)
	return err
}

func (s *mongoStore) CompleteStreamProjection(ctx context.Context, stateID, owner string, updatedAt time.Time) (bool, error) {
	result, err := s.states.UpdateOne(
		ctx,
		bson.D{{Key: "_id", Value: stateID}, {Key: "owner", Value: owner}},
		bson.D{
			{Key: "$unset", Value: bson.D{{Key: "active", Value: ""}}},
			{Key: "$set", Value: bson.D{{Key: "updatedAt", Value: updatedAt}}},
		},
	)
	if err != nil {
		return false, err
	}
	return result.MatchedCount > 0, nil
}

func (s *mongoStore) ReleaseStreamState(ctx context.Context, stateID, owner string, epoch time.Time) error {
	_, err := s.states.UpdateOne(
		ctx,
		bson.D{{Key: "_id", Value: stateID}, {Key: "owner", Value: owner}},
		bson.D{{Key: "$set", Value: bson.D{{Key: "leaseUntil", Value: epoch}}}},
	)
	return err
}

func (s *mongoStore) OldestPendingActivity(ctx context.Context, now time.Time) (*time.Time, error) {
	queryCtx, cancel := activity.MaxTimeContext(ctx, time.Second)
	defer cancel()
	var raw bson.M
	err := s.activities.FindOne(
		queryCtx,
		bson.D{
			{Key: "processed", Value: false},
			{Key: "expiresAt", Value: bson.D{{Key: "$gt", Value: now}}},
		},
		options.FindOne().
			SetSort(bson.D{{Key: "occurredAt", Value: 1}, {Key: "_id", Value: 1}}).
			SetProjection(bson.D{{Key: "occurredAt", Value: 1}, {Key: "_id", Value: 0}}),
	).Decode(&raw)
	if err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil, nil
		}
		return nil, err
	}
	oldest := doc.Time(raw, "occurredAt")
	return &oldest, nil
}

func (s *mongoStore) StreamStateForHealth(ctx context.Context) (*activity.StreamHealthState, error) {
	queryCtx, cancel := activity.MaxTimeContext(ctx, time.Second)
	defer cancel()
	var raw bson.M
	err := s.states.FindOne(
		queryCtx,
		bson.D{{Key: "_id", Value: activity.StreamStateID}},
		options.FindOne().SetProjection(bson.D{
			{Key: "seq", Value: 1},
			{Key: "active.ids", Value: 1},
			{Key: "_id", Value: 0},
		}),
	).Decode(&raw)
	if err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil, nil
		}
		return nil, err
	}
	state := &activity.StreamHealthState{Exists: true}
	if doc.Get(raw, "seq") != nil {
		seq := doc.Int(raw, "seq")
		state.Seq = &seq
	}
	if active := doc.Map(raw, "active"); active != nil {
		state.ActiveCount = int64(len(doc.Array(active, "ids")))
	}
	return state, nil
}

func (s *mongoStore) FindCaptureSession(ctx context.Context, channelID string, at time.Time) (*activity.CaptureSession, error) {
	queryCtx, cancel := activity.MaxTimeContext(ctx, 1500*time.Millisecond)
	defer cancel()
	var raw bson.M
	err := s.sessions.FindOne(
		queryCtx,
		bson.D{
			{Key: "channelID", Value: channelID},
			{Key: "started_at", Value: bson.D{{Key: "$lte", Value: at}}},
			{Key: "$or", Value: bson.A{
				bson.D{{Key: "ended_at", Value: bson.D{{Key: "$gt", Value: at}}}},
				bson.D{{Key: "ended_at", Value: nil}},
			}},
		},
		options.FindOne().
			SetSort(bson.D{{Key: "started_at", Value: -1}}).
			SetProjection(bson.D{{Key: "_id", Value: 1}, {Key: "started_at", Value: 1}}),
	).Decode(&raw)
	if err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil, nil
		}
		return nil, err
	}
	return &activity.CaptureSession{
		ID:        activity.AsObjectID(doc.Get(raw, "_id")),
		StartedAt: doc.Time(raw, "started_at"),
	}, nil
}

func (s *mongoStore) InsertStreamActivity(ctx context.Context, item activity.StreamActivityDoc) error {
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
	_, err := s.activities.UpdateOne(
		ctx,
		bson.D{{Key: "_id", Value: item.ID}},
		bson.D{{Key: "$setOnInsert", Value: setOnInsert}},
		options.UpdateOne().SetUpsert(true),
	)
	return err
}

func (s *mongoStore) FindStreamSummaryAggregate(ctx context.Context, channelID string, sessionID bson.ObjectID, now time.Time) (*activity.StreamAggregateRow, error) {
	queryCtx, cancel := activity.MaxTimeContext(ctx, 1500*time.Millisecond)
	defer cancel()
	var raw bson.M
	err := s.aggregates.FindOne(
		queryCtx,
		streamScopeFilter(channelID, sessionID, now, bson.E{Key: "scope", Value: "summary"}),
	).Decode(&raw)
	if err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil, nil
		}
		return nil, err
	}
	row := decodeAggregateRow(raw)
	return &row, nil
}

func (s *mongoStore) FindStreamRankAggregates(ctx context.Context, channelID string, sessionID bson.ObjectID, kind string, now time.Time, limit int64) ([]activity.StreamAggregateRow, error) {
	queryCtx, cancel := activity.MaxTimeContext(ctx, 1500*time.Millisecond)
	defer cancel()
	filter := streamScopeFilter(channelID, sessionID, now,
		bson.E{Key: "scope", Value: "rank"},
		bson.E{Key: "kind", Value: kind},
	)
	cursor, err := s.aggregates.Find(
		queryCtx,
		filter,
		options.Find().
			SetSort(bson.D{{Key: "count", Value: -1}, {Key: "_id", Value: 1}}).
			SetLimit(limit),
	)
	if err != nil {
		return nil, err
	}
	defer activity.CloseCursor(cursor)
	rows := make([]activity.StreamAggregateRow, 0, int(limit))
	for cursor.Next(queryCtx) {
		var raw bson.M
		if err := cursor.Decode(&raw); err != nil {
			return nil, err
		}
		rows = append(rows, decodeAggregateRow(raw))
	}
	if err := cursor.Err(); err != nil {
		return nil, err
	}
	return rows, nil
}

func (s *mongoStore) FindStreamChartAggregates(ctx context.Context, channelID string, sessionID bson.ObjectID, now time.Time) ([]activity.StreamAggregateRow, error) {
	queryCtx, cancel := activity.MaxTimeContext(ctx, 1500*time.Millisecond)
	defer cancel()
	filter := streamScopeFilter(channelID, sessionID, now,
		bson.E{Key: "scope", Value: "chart"},
		bson.E{Key: "bucket", Value: bson.D{{Key: "$gte", Value: 0}}},
	)
	cursor, err := s.aggregates.Find(
		queryCtx,
		filter,
		options.Find().
			SetSort(bson.D{{Key: "bucket", Value: 1}}).
			SetLimit(2001),
	)
	if err != nil {
		return nil, err
	}
	defer activity.CloseCursor(cursor)
	rows := make([]activity.StreamAggregateRow, 0, 2001)
	for cursor.Next(queryCtx) {
		var raw bson.M
		if err := cursor.Decode(&raw); err != nil {
			return nil, err
		}
		rows = append(rows, decodeAggregateRow(raw))
	}
	if err := cursor.Err(); err != nil {
		return nil, err
	}
	return rows, nil
}

func (s *mongoStore) StreamActivityPendingExists(ctx context.Context, channelID string, sessionID bson.ObjectID, now time.Time) (bool, error) {
	queryCtx, cancel := activity.MaxTimeContext(ctx, 1500*time.Millisecond)
	defer cancel()
	filter := streamScopeFilter(channelID, sessionID, now,
		bson.E{Key: "processed", Value: false},
	)
	var raw bson.M
	err := s.activities.FindOne(queryCtx, filter, options.FindOne().SetProjection(bson.D{{Key: "_id", Value: 1}})).Decode(&raw)
	if err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func streamScopeFilter(channelID string, sessionID bson.ObjectID, now time.Time, extra ...bson.E) bson.D {
	filter := bson.D{
		{Key: "channelID", Value: channelID},
		{Key: "session_id", Value: sessionID},
		{Key: "expiresAt", Value: bson.D{{Key: "$gt", Value: now}}},
	}
	return append(filter, extra...)
}

func decodeAggregateRow(raw bson.M) activity.StreamAggregateRow {
	return activity.StreamAggregateRow{
		ID:               activity.IDString(doc.Get(raw, "_id")),
		ChannelID:        doc.String(raw, "channelID"),
		SessionID:        activity.AsObjectID(doc.Get(raw, "session_id")),
		Scope:            doc.String(raw, "scope"),
		Kind:             doc.String(raw, "kind"),
		Key:              doc.String(raw, "key"),
		Actor:            doc.String(raw, "actor"),
		Label:            doc.String(raw, "label"),
		Bucket:           doc.Int(raw, "bucket"),
		Count:            doc.Float(raw, "count"),
		Messages:         doc.Float(raw, "messages"),
		Commands:         doc.Float(raw, "commands"),
		Emotes:           doc.Float(raw, "emotes"),
		EmoteMessages:    doc.Float(raw, "emoteMessages"),
		Chatters:         doc.Float(raw, "chatters"),
		Failures:         doc.Float(raw, "failures"),
		Redemptions:      doc.Float(raw, "redemptions"),
		Follows:          doc.Float(raw, "follows"),
		Subs:             doc.Float(raw, "subs"),
		Bits:             doc.Float(raw, "bits"),
		Raids:            doc.Float(raw, "raids"),
		FirstSeq:         doc.Int(raw, "firstSeq"),
		LastSeq:          doc.Int(raw, "lastSeq"),
		FirstAt:          activity.OptionalTime(raw, "firstAt"),
		MessageStartedAt: activity.OptionalTime(raw, "messageStartedAt"),
		UpdatedAt:        activity.OptionalTime(raw, "updatedAt"),
		ExpiresAt:        doc.Time(raw, "expiresAt"),
	}
}
