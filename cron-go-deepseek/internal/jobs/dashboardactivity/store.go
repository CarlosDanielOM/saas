package dashboardactivity

import (
	"context"
	"errors"
	"time"

	"github.com/redis/go-redis/v9"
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
	states     *mongo.Collection
	dailies    *mongo.Collection
	summaries  *mongo.Collection
	insights   *mongo.Collection
	sessions   *mongo.Collection
	snapshots  *mongo.Collection
	events     *mongo.Collection
}

func newStore(env *platform.Env, db *mongo.Database) *mongoStore {
	return &mongoStore{
		env:        env,
		activities: db.Collection(activity.StreamActivityCollection),
		states:     db.Collection(activity.StreamStateCollection),
		dailies:    db.Collection(activity.DashboardDailyCollection),
		summaries:  db.Collection(activity.DashboardSummaryCollection),
		insights:   db.Collection(activity.DashboardInsightsCollection),
		sessions:   db.Collection(activity.StreamSessionsCollection),
		snapshots:  db.Collection(activity.StreamSnapshotsCollection),
		events:     db.Collection(activity.DomainEventsCollection),
	}
}

func (s *mongoStore) EnsureDashboardState(ctx context.Context) error {
	_, err := s.states.UpdateOne(
		ctx,
		bson.D{{Key: "_id", Value: activity.DashboardStateID}},
		bson.D{{Key: "$setOnInsert", Value: bson.D{
			{Key: "seq", Value: float64(0)},
			{Key: "leaseUntil", Value: activity.Epoch()},
		}}},
		options.UpdateOne().SetUpsert(true),
	)
	return err
}

func (s *mongoStore) ClaimDashboardState(ctx context.Context, owner string, now, leaseUntil time.Time) (*activity.DashboardProjectionState, error) {
	result := s.states.FindOneAndUpdate(
		ctx,
		bson.D{
			{Key: "_id", Value: activity.DashboardStateID},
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
	state := &activity.DashboardProjectionState{
		Seq: doc.Int(raw, "seq"),
	}
	if active := doc.Map(raw, "active"); active != nil {
		state.HasActive = true
		state.ActiveSeq = doc.Int(active, "seq")
		state.ActiveIDs = activity.DecodeStringIDs(doc.Array(active, "ids"))
	}
	return state, nil
}

func (s *mongoStore) RenewDashboardLease(ctx context.Context, owner string, leaseUntil time.Time) (bool, error) {
	result, err := s.states.UpdateOne(
		ctx,
		bson.D{{Key: "_id", Value: activity.DashboardStateID}, {Key: "owner", Value: owner}},
		bson.D{{Key: "$set", Value: bson.D{{Key: "leaseUntil", Value: leaseUntil}}}},
	)
	if err != nil {
		return false, err
	}
	return result.MatchedCount > 0, nil
}

func (s *mongoStore) DashboardStateOwned(ctx context.Context, owner string, after time.Time) (bool, error) {
	queryCtx, cancel := activity.MaxTimeContext(ctx, time.Second)
	defer cancel()
	var raw bson.M
	err := s.states.FindOne(
		queryCtx,
		bson.D{
			{Key: "_id", Value: activity.DashboardStateID},
			{Key: "owner", Value: owner},
			{Key: "leaseUntil", Value: bson.D{{Key: "$gt", Value: after}}},
		},
		options.FindOne().SetProjection(bson.D{{Key: "_id", Value: 1}}),
	).Decode(&raw)
	if err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func (s *mongoStore) FindPendingDashboardActivityIDs(ctx context.Context, now time.Time, limit int) ([]string, error) {
	queryCtx, cancel := activity.MaxTimeContext(ctx, 2*time.Second)
	defer cancel()
	cursor, err := s.activities.Find(
		queryCtx,
		bson.D{
			{Key: "dashboardProcessed", Value: nil},
			{Key: "kind", Value: bson.D{{Key: "$in", Value: bson.A{"command", "message"}}}},
			{Key: "occurredAt", Value: bson.D{{Key: "$lte", Value: now}}},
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

func (s *mongoStore) SaveDashboardActive(ctx context.Context, owner string, seq int64, ids []string) (bool, error) {
	result, err := s.states.UpdateOne(
		ctx,
		bson.D{{Key: "_id", Value: activity.DashboardStateID}, {Key: "owner", Value: owner}},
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

func (s *mongoStore) FindDashboardActivities(ctx context.Context, ids []string, now time.Time) ([]activity.ActivityRow, error) {
	queryCtx, cancel := activity.MaxTimeContext(ctx, 2*time.Second)
	defer cancel()
	cursor, err := s.activities.Find(
		queryCtx,
		bson.D{
			{Key: "_id", Value: bson.D{{Key: "$in", Value: ids}}},
			{Key: "expiresAt", Value: bson.D{{Key: "$gt", Value: now}}},
		},
	)
	if err != nil {
		return nil, err
	}
	defer activity.CloseCursor(cursor)
	rows := make([]activity.ActivityRow, 0, len(ids))
	for cursor.Next(queryCtx) {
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

func (s *mongoStore) BulkUpsertDashboardDaily(ctx context.Context, changes []activity.DailyChange) error {
	models := make([]mongo.WriteModel, 0, len(changes))
	for _, change := range changes {
		update := bson.D{
			{Key: "$setOnInsert", Value: bson.D{
				{Key: "channelID", Value: change.ChannelID},
				{Key: "day", Value: change.Day},
				{Key: "kind", Value: change.Kind},
				{Key: "key", Value: change.Key},
				{Key: "label", Value: change.Label},
			}},
			{Key: "$inc", Value: bson.D{{Key: "count", Value: change.Count}}},
			{Key: "$set", Value: bson.D{{Key: "lastSeq", Value: float64(change.Seq)}}},
			{Key: "$min", Value: bson.D{{Key: "firstAt", Value: change.FirstAt}}},
			{Key: "$max", Value: bson.D{{Key: "expiresAt", Value: change.ExpiresAt}}},
		}
		models = append(models, mongo.NewUpdateOneModel().
			SetFilter(bson.D{
				{Key: "_id", Value: change.ID},
				{Key: "$or", Value: bson.A{
					bson.D{{Key: "lastSeq", Value: bson.D{{Key: "$lt", Value: float64(change.Seq)}}}},
					bson.D{{Key: "lastSeq", Value: bson.D{{Key: "$exists", Value: false}}}},
				}},
			}).
			SetUpdate(update).
			SetUpsert(true))
	}
	_, err := s.dailies.BulkWrite(ctx, models, options.BulkWrite().SetOrdered(false))
	return err
}

func (s *mongoStore) UpsertDashboardSummaryQueue(ctx context.Context, channelID string, now time.Time) error {
	_, err := s.summaries.UpdateOne(
		ctx,
		bson.D{{Key: "_id", Value: channelID}},
		bson.D{
			{Key: "$set", Value: bson.D{
				{Key: "dirtyAt", Value: now},
				{Key: "nextRefreshAt", Value: now},
			}},
			{Key: "$setOnInsert", Value: bson.D{
				{Key: "leaseUntil", Value: activity.Epoch()},
				{Key: "error", Value: false},
			}},
		},
		options.UpdateOne().SetUpsert(true),
	)
	return err
}

func (s *mongoStore) UpdateDashboardSummaryQueue(ctx context.Context, channelID string, now time.Time) error {
	_, err := s.summaries.UpdateOne(
		ctx,
		bson.D{{Key: "_id", Value: channelID}},
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "dirtyAt", Value: now},
			{Key: "nextRefreshAt", Value: now},
		}}},
	)
	return err
}

func (s *mongoStore) MarkDashboardActivitiesProcessed(ctx context.Context, ids []string) error {
	_, err := s.activities.UpdateMany(
		ctx,
		bson.D{{Key: "_id", Value: bson.D{{Key: "$in", Value: ids}}}},
		bson.D{{Key: "$set", Value: bson.D{{Key: "dashboardProcessed", Value: true}}}},
	)
	return err
}

func (s *mongoStore) CompleteDashboardState(ctx context.Context, owner string, updatedAt time.Time) (bool, error) {
	result, err := s.states.UpdateOne(
		ctx,
		bson.D{{Key: "_id", Value: activity.DashboardStateID}, {Key: "owner", Value: owner}},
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

func (s *mongoStore) ReleaseDashboardState(ctx context.Context, owner string, epoch time.Time) error {
	_, err := s.states.UpdateOne(
		ctx,
		bson.D{{Key: "_id", Value: activity.DashboardStateID}, {Key: "owner", Value: owner}},
		bson.D{{Key: "$set", Value: bson.D{{Key: "leaseUntil", Value: epoch}}}},
	)
	return err
}

func (s *mongoStore) GetDashboardStateSnapshot(ctx context.Context) (activity.DashboardStateSnapshot, error) {
	queryCtx, cancel := activity.MaxTimeContext(ctx, time.Second)
	defer cancel()
	var raw bson.M
	err := s.states.FindOne(
		queryCtx,
		bson.D{{Key: "_id", Value: activity.DashboardStateID}},
		options.FindOne().SetProjection(bson.D{
			{Key: "leaseUntil", Value: 1},
			{Key: "active.ids", Value: 1},
			{Key: "_id", Value: 0},
		}),
	).Decode(&raw)
	if err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return activity.DashboardStateSnapshot{Exists: false}, nil
		}
		return activity.DashboardStateSnapshot{}, err
	}
	snapshot := activity.DashboardStateSnapshot{
		Exists:     true,
		LeaseUntil: activity.OptionalTime(raw, "leaseUntil"),
	}
	if active := doc.Map(raw, "active"); active != nil {
		snapshot.ActiveIDs = activity.DecodeStringIDs(doc.Array(active, "ids"))
	}
	return snapshot, nil
}

func (s *mongoStore) DashboardPendingExists(ctx context.Context, now time.Time) (bool, error) {
	queryCtx, cancel := activity.MaxTimeContext(ctx, time.Second)
	defer cancel()
	var raw bson.M
	err := s.activities.FindOne(
		queryCtx,
		bson.D{
			{Key: "dashboardProcessed", Value: nil},
			{Key: "kind", Value: bson.D{{Key: "$in", Value: bson.A{"command", "message"}}}},
			{Key: "occurredAt", Value: bson.D{{Key: "$lte", Value: now}}},
			{Key: "expiresAt", Value: bson.D{{Key: "$gt", Value: now}}},
		},
		options.FindOne().SetProjection(bson.D{{Key: "_id", Value: 1}}),
	).Decode(&raw)
	if err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func (s *mongoStore) DashboardSummaryDue(ctx context.Context, now time.Time) (bool, error) {
	queryCtx, cancel := activity.MaxTimeContext(ctx, time.Second)
	defer cancel()
	var raw bson.M
	err := s.summaries.FindOne(
		queryCtx,
		bson.D{
			{Key: "nextRefreshAt", Value: bson.D{{Key: "$lte", Value: now}}},
			{Key: "leaseUntil", Value: bson.D{{Key: "$lte", Value: now}}},
		},
		options.FindOne().SetProjection(bson.D{{Key: "_id", Value: 1}}),
	).Decode(&raw)
	if err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func (s *mongoStore) ClaimDashboardSummary(ctx context.Context, owner string, now, leaseUntil time.Time) (*activity.SummaryClaim, error) {
	result := s.summaries.FindOneAndUpdate(
		ctx,
		bson.D{
			{Key: "nextRefreshAt", Value: bson.D{{Key: "$lte", Value: now}}},
			{Key: "leaseUntil", Value: bson.D{{Key: "$lte", Value: now}}},
		},
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "owner", Value: owner},
			{Key: "leaseUntil", Value: leaseUntil},
		}}},
		options.FindOneAndUpdate().
			SetSort(bson.D{{Key: "nextRefreshAt", Value: 1}}).
			SetReturnDocument(options.After),
	)
	var raw bson.M
	if err := result.Decode(&raw); err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil, nil
		}
		return nil, err
	}
	return &activity.SummaryClaim{ChannelID: activity.IDString(doc.Get(raw, "_id"))}, nil
}

func (s *mongoStore) PublishDashboardSummary(ctx context.Context, channelID, owner string, ownedAfter time.Time, payload map[string]any, updatedAt time.Time) (bool, error) {
	result, err := s.summaries.UpdateOne(
		ctx,
		bson.D{
			{Key: "_id", Value: channelID},
			{Key: "owner", Value: owner},
			{Key: "leaseUntil", Value: bson.D{{Key: "$gt", Value: ownedAfter}}},
		},
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "payload", Value: payload},
			{Key: "updatedAt", Value: updatedAt},
			{Key: "error", Value: false},
		}}},
	)
	if err != nil {
		return false, err
	}
	return result.MatchedCount > 0, nil
}

func (s *mongoStore) RescheduleDashboardSummary(ctx context.Context, channelID, owner string, ownedAfter, dirtyAtLTE, nextRefreshAt time.Time) error {
	_, err := s.summaries.UpdateOne(
		ctx,
		bson.D{
			{Key: "_id", Value: channelID},
			{Key: "owner", Value: owner},
			{Key: "leaseUntil", Value: bson.D{{Key: "$gt", Value: ownedAfter}}},
			{Key: "dirtyAt", Value: bson.D{{Key: "$lte", Value: dirtyAtLTE}}},
		},
		bson.D{{Key: "$set", Value: bson.D{{Key: "nextRefreshAt", Value: nextRefreshAt}}}},
	)
	return err
}

func (s *mongoStore) FailDashboardSummary(ctx context.Context, channelID, owner string, ownedAfter, nextRefreshAt time.Time) error {
	_, err := s.summaries.UpdateOne(
		ctx,
		bson.D{
			{Key: "_id", Value: channelID},
			{Key: "owner", Value: owner},
			{Key: "leaseUntil", Value: bson.D{{Key: "$gt", Value: ownedAfter}}},
		},
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "error", Value: true},
			{Key: "nextRefreshAt", Value: nextRefreshAt},
		}}},
	)
	return err
}

func (s *mongoStore) ReleaseDashboardSummary(ctx context.Context, channelID, owner string, epoch time.Time) error {
	_, err := s.summaries.UpdateOne(
		ctx,
		bson.D{{Key: "_id", Value: channelID}, {Key: "owner", Value: owner}},
		bson.D{{Key: "$set", Value: bson.D{{Key: "leaseUntil", Value: epoch}}}},
	)
	return err
}

func (s *mongoStore) DashboardDailyPeriod(ctx context.Context, channelID string, from, to, now time.Time, emoteKeys []string) (activity.PeriodData, error) {
	if emoteKeys == nil {
		emoteKeys = []string{}
	}
	queryCtx, cancel := activity.MaxTimeContext(ctx, 3*time.Second)
	defer cancel()
	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: bson.D{
			{Key: "channelID", Value: channelID},
			{Key: "day", Value: bson.D{{Key: "$gte", Value: from}, {Key: "$lte", Value: to}}},
			{Key: "expiresAt", Value: bson.D{{Key: "$gt", Value: now}}},
		}}},
		{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: bson.D{{Key: "kind", Value: "$kind"}, {Key: "key", Value: "$key"}}},
			{Key: "label", Value: bson.D{{Key: "$first", Value: "$label"}}},
			{Key: "count", Value: bson.D{{Key: "$sum", Value: "$count"}}},
			{Key: "firstAt", Value: bson.D{{Key: "$min", Value: "$firstAt"}}},
		}}},
		{{Key: "$sort", Value: bson.D{{Key: "count", Value: -1}, {Key: "_id.key", Value: 1}}}},
		{{Key: "$facet", Value: bson.D{
			{Key: "commands", Value: bson.A{
				bson.D{{Key: "$match", Value: bson.D{{Key: "_id.kind", Value: "command"}}}},
				bson.D{{Key: "$limit", Value: 5}},
			}},
			{Key: "emotes", Value: bson.A{
				bson.D{{Key: "$match", Value: bson.D{{Key: "_id.kind", Value: "emote"}}}},
				bson.D{{Key: "$limit", Value: 5}},
			}},
			{Key: "streamerEmotes", Value: bson.A{
				bson.D{{Key: "$match", Value: bson.D{
					{Key: "_id.kind", Value: "emote"},
					{Key: "_id.key", Value: bson.D{{Key: "$in", Value: emoteKeys}}},
				}}},
				bson.D{{Key: "$limit", Value: 5}},
			}},
			{Key: "streamerTotal", Value: bson.A{
				bson.D{{Key: "$match", Value: bson.D{
					{Key: "_id.kind", Value: "emote"},
					{Key: "_id.key", Value: bson.D{{Key: "$in", Value: emoteKeys}}},
				}}},
				bson.D{{Key: "$group", Value: bson.D{
					{Key: "_id", Value: nil},
					{Key: "count", Value: bson.D{{Key: "$sum", Value: "$count"}}},
				}}},
			}},
			{Key: "totals", Value: bson.A{
				bson.D{{Key: "$group", Value: bson.D{
					{Key: "_id", Value: "$_id.kind"},
					{Key: "count", Value: bson.D{{Key: "$sum", Value: "$count"}}},
					{Key: "distinct", Value: bson.D{{Key: "$sum", Value: 1}}},
					{Key: "firstAt", Value: bson.D{{Key: "$min", Value: "$firstAt"}}},
				}}},
			}},
		}}},
	}
	cursor, err := s.dailies.Aggregate(queryCtx, pipeline)
	if err != nil {
		return activity.PeriodData{}, err
	}
	defer activity.CloseCursor(cursor)
	if !cursor.Next(queryCtx) {
		if err := cursor.Err(); err != nil {
			return activity.PeriodData{}, err
		}
		return activity.PeriodData{}, nil
	}
	var raw bson.M
	if err := cursor.Decode(&raw); err != nil {
		return activity.PeriodData{}, err
	}
	if err := cursor.Err(); err != nil {
		return activity.PeriodData{}, err
	}
	parseItems := func(value any) []activity.RankItem {
		items := doc.Array(value)
		out := make([]activity.RankItem, 0, len(items))
		for _, item := range items {
			entry := doc.Map(item)
			if entry == nil {
				continue
			}
			out = append(out, activity.RankItem{
				Key:   doc.String(entry, "_id", "key"),
				Label: doc.String(entry, "label"),
				Count: doc.Float(entry, "count"),
			})
		}
		return out
	}
	result := activity.PeriodData{
		Commands:       parseItems(doc.Get(raw, "commands")),
		Emotes:         parseItems(doc.Get(raw, "emotes")),
		StreamerEmotes: parseItems(doc.Get(raw, "streamerEmotes")),
	}
	if totals := doc.Array(raw, "streamerTotal"); len(totals) > 0 {
		if entry := doc.Map(totals[0]); entry != nil {
			result.StreamerTotal = activity.ZeroIfNaN(doc.Float(entry, "count"))
		}
	}
	for _, item := range doc.Array(raw, "totals") {
		entry := doc.Map(item)
		if entry == nil {
			continue
		}
		result.Totals = append(result.Totals, activity.KindTotal{
			Kind:     doc.String(entry, "_id"),
			Count:    doc.Float(entry, "count"),
			Distinct: doc.Float(entry, "distinct"),
			FirstAt:  activity.OptionalTime(entry, "firstAt"),
		})
	}
	return result, nil
}

func (s *mongoStore) DashboardPendingInRange(ctx context.Context, channelID string, from, to, now time.Time) (bool, error) {
	queryCtx, cancel := activity.MaxTimeContext(ctx, 1500*time.Millisecond)
	defer cancel()
	var raw bson.M
	err := s.activities.FindOne(
		queryCtx,
		bson.D{
			{Key: "channelID", Value: channelID},
			{Key: "dashboardProcessed", Value: nil},
			{Key: "kind", Value: bson.D{{Key: "$in", Value: bson.A{"command", "message"}}}},
			{Key: "occurredAt", Value: bson.D{{Key: "$gte", Value: from}, {Key: "$lte", Value: to}}},
			{Key: "expiresAt", Value: bson.D{{Key: "$gt", Value: now}}},
		},
		options.FindOne().SetProjection(bson.D{{Key: "_id", Value: 1}}),
	).Decode(&raw)
	if err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func (s *mongoStore) InsertInsightsQueue(ctx context.Context, channelID string, now, expiresAt time.Time) error {
	_, err := s.insights.UpdateOne(
		ctx,
		bson.D{{Key: "_id", Value: channelID}},
		bson.D{{Key: "$setOnInsert", Value: bson.D{
			{Key: "nextRefreshAt", Value: now},
			{Key: "leaseUntil", Value: activity.Epoch()},
			{Key: "expiresAt", Value: expiresAt},
			{Key: "error", Value: false},
		}}},
		options.UpdateOne().SetUpsert(true),
	)
	return err
}

func (s *mongoStore) ExtendInsightsQueueExpiry(ctx context.Context, channelID string, cutoff, expiresAt time.Time) error {
	_, err := s.insights.UpdateOne(
		ctx,
		bson.D{
			{Key: "_id", Value: channelID},
			{Key: "expiresAt", Value: bson.D{{Key: "$lt", Value: cutoff}}},
		},
		bson.D{{Key: "$set", Value: bson.D{{Key: "expiresAt", Value: expiresAt}}}},
	)
	return err
}

func (s *mongoStore) ClaimInsights(ctx context.Context, owner string, now, leaseUntil time.Time) (*activity.InsightsState, error) {
	result := s.insights.FindOneAndUpdate(
		ctx,
		bson.D{
			{Key: "nextRefreshAt", Value: bson.D{{Key: "$lte", Value: now}}},
			{Key: "leaseUntil", Value: bson.D{{Key: "$lte", Value: now}}},
			{Key: "expiresAt", Value: bson.D{{Key: "$gt", Value: now}}},
		},
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "owner", Value: owner},
			{Key: "leaseUntil", Value: leaseUntil},
		}}},
		options.FindOneAndUpdate().
			SetSort(bson.D{{Key: "nextRefreshAt", Value: 1}}).
			SetReturnDocument(options.After),
	)
	var raw bson.M
	if err := result.Decode(&raw); err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil, nil
		}
		return nil, err
	}
	return &activity.InsightsState{ChannelID: activity.IDString(doc.Get(raw, "_id"))}, nil
}

func (s *mongoStore) PublishInsights(ctx context.Context, channelID, owner string, ownedAfter time.Time, payload map[string]any, updatedAt, nextRefreshAt time.Time) (bool, error) {
	result, err := s.insights.UpdateOne(
		ctx,
		bson.D{
			{Key: "_id", Value: channelID},
			{Key: "owner", Value: owner},
			{Key: "leaseUntil", Value: bson.D{{Key: "$gt", Value: ownedAfter}}},
		},
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "payload", Value: payload},
			{Key: "updatedAt", Value: updatedAt},
			{Key: "error", Value: false},
			{Key: "nextRefreshAt", Value: nextRefreshAt},
		}}},
	)
	if err != nil {
		return false, err
	}
	return result.MatchedCount > 0, nil
}

func (s *mongoStore) FailInsights(ctx context.Context, channelID, owner string, ownedAfter, nextRefreshAt time.Time) error {
	_, err := s.insights.UpdateOne(
		ctx,
		bson.D{
			{Key: "_id", Value: channelID},
			{Key: "owner", Value: owner},
			{Key: "leaseUntil", Value: bson.D{{Key: "$gt", Value: ownedAfter}}},
		},
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "error", Value: true},
			{Key: "nextRefreshAt", Value: nextRefreshAt},
		}}},
	)
	return err
}

func (s *mongoStore) ReleaseInsights(ctx context.Context, channelID, owner string, epoch time.Time) error {
	_, err := s.insights.UpdateOne(
		ctx,
		bson.D{{Key: "_id", Value: channelID}, {Key: "owner", Value: owner}},
		bson.D{{Key: "$set", Value: bson.D{{Key: "leaseUntil", Value: epoch}}}},
	)
	return err
}

func (s *mongoStore) InsightsReadyExists(ctx context.Context, now time.Time) (bool, error) {
	queryCtx, cancel := activity.MaxTimeContext(ctx, time.Second)
	defer cancel()
	var raw bson.M
	err := s.insights.FindOne(
		queryCtx,
		bson.D{
			{Key: "nextRefreshAt", Value: bson.D{{Key: "$lte", Value: now}}},
			{Key: "leaseUntil", Value: bson.D{{Key: "$lte", Value: now}}},
			{Key: "expiresAt", Value: bson.D{{Key: "$gt", Value: now}}},
		},
		options.FindOne().SetProjection(bson.D{{Key: "_id", Value: 1}}),
	).Decode(&raw)
	if err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func (s *mongoStore) InsightsSessions(ctx context.Context, channelID string, from, to time.Time) ([]activity.InsightSession, error) {
	queryCtx, cancel := activity.MaxTimeContext(ctx, 3*time.Second)
	defer cancel()
	cursor, err := s.sessions.Find(
		queryCtx,
		bson.D{
			{Key: "channelID", Value: channelID},
			{Key: "started_at", Value: bson.D{{Key: "$gte", Value: from}, {Key: "$lte", Value: to}}},
			{Key: "status", Value: "offline"},
			{Key: "ended_at", Value: bson.D{{Key: "$lte", Value: to}, {Key: "$ne", Value: nil}}},
		},
		options.Find().
			SetSort(bson.D{{Key: "started_at", Value: -1}}).
			SetLimit(activity.InsightLimitSessions+1).
			SetProjection(bson.D{
				{Key: "_id", Value: 1},
				{Key: "started_at", Value: 1},
				{Key: "ended_at", Value: 1},
				{Key: "status", Value: 1},
				{Key: "follows", Value: 1},
			}),
	)
	if err != nil {
		return nil, err
	}
	defer activity.CloseCursor(cursor)
	rows := make([]activity.InsightSession, 0)
	for cursor.Next(queryCtx) {
		var raw bson.M
		if err := cursor.Decode(&raw); err != nil {
			return nil, err
		}
		idRaw := doc.Get(raw, "_id")
		rows = append(rows, activity.InsightSession{
			ID:        activity.IDString(idRaw),
			RawID:     idRaw,
			StartedAt: doc.Time(raw, "started_at"),
			EndedAt:   activity.OptionalTime(raw, "ended_at"),
			Status:    doc.String(raw, "status"),
			Follows:   doc.Float(raw, "follows"),
		})
	}
	if err := cursor.Err(); err != nil {
		return nil, err
	}
	return rows, nil
}

func (s *mongoStore) InsightsSnapshots(ctx context.Context, channelID string, sessions []activity.InsightSession, from, to time.Time) ([]activity.InsightSnapshot, error) {
	rawIDs := make([]any, 0, len(sessions))
	for _, session := range sessions {
		if session.RawID != nil {
			rawIDs = append(rawIDs, session.RawID)
			continue
		}
		if oid, err := bson.ObjectIDFromHex(session.ID); err == nil {
			rawIDs = append(rawIDs, oid)
			continue
		}
		rawIDs = append(rawIDs, session.ID)
	}
	queryCtx, cancel := activity.MaxTimeContext(ctx, 3*time.Second)
	defer cancel()
	cursor, err := s.snapshots.Find(
		queryCtx,
		bson.D{
			{Key: "channelID", Value: channelID},
			{Key: "session_id", Value: bson.D{{Key: "$in", Value: rawIDs}}},
			{Key: "captured_at", Value: bson.D{{Key: "$gte", Value: from}, {Key: "$lte", Value: to}}},
		},
		options.Find().
			SetSort(bson.D{{Key: "captured_at", Value: 1}}).
			SetLimit(activity.InsightLimitSnapshots+1).
			SetProjection(bson.D{
				{Key: "session_id", Value: 1},
				{Key: "captured_at", Value: 1},
				{Key: "viewers", Value: 1},
				{Key: "game_name", Value: 1},
			}),
	)
	if err != nil {
		return nil, err
	}
	defer activity.CloseCursor(cursor)
	rows := make([]activity.InsightSnapshot, 0)
	for cursor.Next(queryCtx) {
		var raw bson.M
		if err := cursor.Decode(&raw); err != nil {
			return nil, err
		}
		rows = append(rows, activity.InsightSnapshot{
			SessionID:  activity.IDString(doc.Get(raw, "session_id")),
			CapturedAt: doc.Time(raw, "captured_at"),
			Viewers:    doc.Float(raw, "viewers"),
			GameName:   doc.String(raw, "game_name"),
		})
	}
	if err := cursor.Err(); err != nil {
		return nil, err
	}
	return rows, nil
}

func (s *mongoStore) InsightsRaids(ctx context.Context, channelID string, from, to time.Time) ([]time.Time, error) {
	queryCtx, cancel := activity.MaxTimeContext(ctx, 3*time.Second)
	defer cancel()
	cursor, err := s.events.Find(
		queryCtx,
		bson.D{
			{Key: "channelID", Value: channelID},
			{Key: "source", Value: "twitch-eventsub"},
			{Key: "type", Value: "channel.raid.received"},
			{Key: "occurredAt", Value: bson.D{{Key: "$gte", Value: from}, {Key: "$lte", Value: to}}},
			{Key: "expiresAt", Value: bson.D{{Key: "$gt", Value: to}}},
		},
		options.Find().
			SetSort(bson.D{{Key: "occurredAt", Value: 1}}).
			SetLimit(activity.InsightLimitRaids+1).
			SetProjection(bson.D{{Key: "occurredAt", Value: 1}, {Key: "_id", Value: 0}}),
	)
	if err != nil {
		return nil, err
	}
	defer activity.CloseCursor(cursor)
	rows := make([]time.Time, 0)
	for cursor.Next(queryCtx) {
		var raw bson.M
		if err := cursor.Decode(&raw); err != nil {
			return nil, err
		}
		rows = append(rows, doc.Time(raw, "occurredAt"))
	}
	if err := cursor.Err(); err != nil {
		return nil, err
	}
	return rows, nil
}

func (s *mongoStore) ForEachInsightFollow(ctx context.Context, channelID string, from, to time.Time, limit int, fn func(time.Time) error) (int, error) {
	if limit < 0 {
		limit = 0
	}
	queryCtx, cancel := activity.MaxTimeContext(ctx, 10*time.Second)
	defer cancel()
	cursor, err := s.events.Find(
		queryCtx,
		bson.D{
			{Key: "channelID", Value: channelID},
			{Key: "source", Value: "twitch-eventsub"},
			{Key: "type", Value: "channel.follow.received"},
			{Key: "occurredAt", Value: bson.D{{Key: "$gte", Value: from}, {Key: "$lte", Value: to}}},
			{Key: "expiresAt", Value: bson.D{{Key: "$gt", Value: to}}},
		},
		options.Find().
			SetSort(bson.D{{Key: "occurredAt", Value: 1}}).
			SetLimit(int64(limit+1)).
			SetProjection(bson.D{{Key: "occurredAt", Value: 1}, {Key: "_id", Value: 0}}).
			SetBatchSize(500),
	)
	if err != nil {
		return 0, err
	}
	defer activity.CloseCursor(cursor)
	seen := 0
	for cursor.Next(queryCtx) {
		seen++
		if seen > limit {
			break
		}
		var raw bson.M
		if err := cursor.Decode(&raw); err != nil {
			return seen, err
		}
		if err := fn(doc.Time(raw, "occurredAt")); err != nil {
			return seen, err
		}
	}
	if err := cursor.Err(); err != nil {
		return seen, err
	}
	return seen, nil
}

type emoteCacheAdapter struct {
	env *platform.Env
}

func (a *emoteCacheAdapter) client(ctx context.Context) (redis.UniversalClient, error) {
	if a == nil || a.env == nil || a.env.Cache == nil {
		return nil, errors.New("cache unavailable")
	}
	return a.env.Cache.Client(ctx, "ChannelEmotes")
}

func (a *emoteCacheAdapter) Get(ctx context.Context, key string) (string, error) {
	client, err := a.client(ctx)
	if err != nil {
		return "", err
	}
	value, err := client.Get(ctx, key).Result()
	if errors.Is(err, redis.Nil) {
		return "", nil
	}
	return value, err
}

func (a *emoteCacheAdapter) Set(ctx context.Context, key, value string, ttl time.Duration) error {
	client, err := a.client(ctx)
	if err != nil {
		return err
	}
	return client.Set(ctx, key, value, ttl).Err()
}
