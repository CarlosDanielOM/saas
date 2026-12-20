package activity

import (
	"context"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"golang.org/x/sync/errgroup"
)

func insightSessions(ctx context.Context, db *mongo.Database, id string, now time.Time) ([]InsightSession, error) {
	ctx, cancel := withMax(ctx, 3*time.Second)
	defer cancel()
	cur, err := db.Collection(CollSessions).Find(ctx, bson.D{
		{Key: "channelID", Value: id},
		{Key: "started_at", Value: bson.D{{Key: "$gte", Value: RangeStart(30, now)}, {Key: "$lte", Value: now}}},
		{Key: "status", Value: "offline"},
		{Key: "ended_at", Value: bson.D{{Key: "$lte", Value: now}, {Key: "$ne", Value: nil}}},
	}, options.Find().SetSort(bson.D{{Key: "started_at", Value: -1}}).SetLimit(limitSessions+1).SetBatchSize(limitSessions+1).
		SetProjection(bson.D{{Key: "_id", Value: 1}, {Key: "started_at", Value: 1}, {Key: "ended_at", Value: 1}, {Key: "status", Value: 1}, {Key: "follows", Value: 1}}))
	if err != nil {
		return nil, err
	}
	rows := make([]InsightSession, 0, cur.RemainingBatchLength())
	err = cur.All(ctx, &rows)
	return rows, err
}

// Use the native BSON scalars in the usual projection. Keep driver decoding
// for legacy field types, including its errors on malformed dates and IDs.
func decodeInsightSnapshot(raw bson.Raw) (InsightSnapshot, error) {
	id, idOK := raw.Lookup("session_id").ObjectIDOK()
	at, dateOK := raw.Lookup("captured_at").DateTimeOK()
	game, gameOK := raw.Lookup("game_name").StringValueOK()
	if idOK && dateOK && gameOK {
		viewers := raw.Lookup("viewers")
		row := InsightSnapshot{SessionID: id, CapturedAt: time.UnixMilli(at).UTC(), GameName: game}
		// Non-numeric viewer counts have the same scalar value as nil.
		switch viewers.Type {
		case bson.TypeInt32:
			row.Viewers = viewers.Int32()
		case bson.TypeInt64:
			row.Viewers = viewers.Int64()
		case bson.TypeDouble:
			row.Viewers = viewers.Double()
		}
		return row, nil
	}
	var row InsightSnapshot
	err := bson.Unmarshal(raw, &row)
	return row, err
}

func insightSnapshots(ctx context.Context, db *mongo.Database, id string, now time.Time, sessions []InsightSession) ([]InsightSnapshot, error) {
	ids := make([]bson.ObjectID, len(sessions))
	for i, s := range sessions {
		ids[i] = s.ID
	}
	ctx, cancel := withMax(ctx, 3*time.Second)
	defer cancel()
	const batch = 4096
	cur, err := db.Collection(CollSnapshots).Find(ctx, bson.D{
		{Key: "channelID", Value: id}, {Key: "session_id", Value: bson.D{{Key: "$in", Value: ids}}},
		{Key: "captured_at", Value: bson.D{{Key: "$gte", Value: RangeStart(30, now)}, {Key: "$lte", Value: now}}},
	}, options.Find().SetSort(bson.D{{Key: "captured_at", Value: 1}}).SetLimit(limitSnapshots+1).SetBatchSize(batch).
		SetProjection(bson.D{{Key: "_id", Value: 0}, {Key: "session_id", Value: 1}, {Key: "captured_at", Value: 1}, {Key: "viewers", Value: 1}, {Key: "game_name", Value: 1}}))
	if err != nil {
		return nil, err
	}
	defer cur.Close(context.WithoutCancel(ctx))
	size := cur.RemainingBatchLength()
	if size == batch && cur.ID() != 0 {
		size = limitSnapshots + 1
	}
	rows := make([]InsightSnapshot, 0, size)
	for cur.Next(ctx) {
		row, err := decodeInsightSnapshot(cur.Current)
		if err != nil {
			return nil, err
		}
		rows = append(rows, row)
	}
	return rows, cur.Err()
}

// Both event streams need only timestamps. Limit each independently so a
// surge of follows cannot crowd raids out of the report.
func insightEvents(ctx context.Context, db *mongo.Database, id string, now time.Time, kind string, limit int64) (*mongo.Cursor, error) {
	return db.Collection(CollDomainEvents).Find(ctx, bson.D{
		{Key: "channelID", Value: id}, {Key: "source", Value: "twitch-eventsub"}, {Key: "type", Value: kind},
		{Key: "occurredAt", Value: bson.D{{Key: "$gte", Value: RangeStart(30, now)}, {Key: "$lte", Value: now}}},
		{Key: "expiresAt", Value: bson.D{{Key: "$gt", Value: now}}},
	}, options.Find().SetSort(bson.D{{Key: "occurredAt", Value: 1}}).SetLimit(limit+1).SetBatchSize(8192).
		SetProjection(bson.D{{Key: "occurredAt", Value: 1}, {Key: "_id", Value: 0}}))
}

func insightEventMillis(cur *mongo.Cursor) (int64, error) {
	if at, ok := cur.Current.Lookup("occurredAt").DateTimeOK(); ok {
		return at, nil
	}
	var row struct {
		OccurredAt time.Time `bson:"occurredAt"`
	}
	err := cur.Decode(&row)
	return row.OccurredAt.UnixMilli(), err
}

func insightRaids(ctx context.Context, db *mongo.Database, id string, now time.Time) ([]time.Time, error) {
	ctx, cancel := withMax(ctx, 3*time.Second)
	defer cancel()
	cur, err := insightEvents(ctx, db, id, now, "channel.raid.received", limitRaids)
	if err != nil {
		return nil, err
	}
	defer cur.Close(context.WithoutCancel(ctx))
	raids := make([]time.Time, 0, cur.RemainingBatchLength())
	for cur.Next(ctx) {
		at, err := insightEventMillis(cur)
		if err != nil {
			return nil, err
		}
		raids = append(raids, time.UnixMilli(at).UTC())
	}
	return raids, cur.Err()
}

func insightIntervalsWithFollows(ctx context.Context, db *mongo.Database, id string, now time.Time, sessions []InsightSession) ([]Interval, bool, error) {
	if len(sessions) == 0 {
		return nil, false, nil
	}
	rows, err := insightSnapshots(ctx, db, id, now, sessions)
	if err != nil {
		return nil, false, err
	}
	limited := len(rows) > limitSnapshots
	intervals := InsightIntervals(sessions, rows[:min(len(rows), limitSnapshots)])
	if len(intervals) == 0 {
		return intervals, limited, nil
	}
	followCtx, cancel := withMax(ctx, 10*time.Second)
	defer cancel()
	follows, err := insightEvents(followCtx, db, id, now, "channel.follow.received", limitFollows)
	if err != nil {
		return nil, false, err
	}
	defer follows.Close(context.WithoutCancel(ctx))
	next, count := 0, 0
	for follows.Next(followCtx) {
		if count == limitFollows {
			return intervals, true, nil
		}
		at, err := insightEventMillis(follows)
		if err != nil {
			return nil, false, err
		}
		next = creditInsightFollow(intervals, next, at)
		count++
	}
	return intervals, limited, follows.Err()
}

func computeInsightsPayload(ctx context.Context, db *mongo.Database, id string, now time.Time) (bson.D, error) {
	var raids []time.Time
	var rows, sessions []InsightSession
	var intervals []Interval
	var limited bool
	g, c := errgroup.WithContext(ctx)
	g.Go(func() error { var err error; raids, err = insightRaids(c, db, id, now); return err })
	g.Go(func() error {
		var err error
		rows, err = insightSessions(c, db, id, now)
		if err != nil {
			return err
		}
		sessions = rows[:min(len(rows), limitSessions)]
		intervals, limited, err = insightIntervalsWithFollows(c, db, id, now, sessions)
		return err
	})
	if err := g.Wait(); err != nil {
		return nil, err
	}
	limited = limited || len(rows) > limitSessions || len(raids) > limitRaids
	raids = raids[:min(len(raids), limitRaids)]
	return buildInsightReports(sessions, intervals, raids, now, limited), nil
}

func buildInsightReports(sessions []InsightSession, intervals []Interval, raids []time.Time, now time.Time, limited bool) bson.D {
	payload := make(bson.D, 0, 4)
	for _, period := range []struct {
		days  int
		label string
	}{{7, "7"}, {30, "30"}} {
		include := CalculateInsights(sessions, intervals, raids, period.days, false, now, limited)
		var exclude bson.D
		if len(raids) == 0 {
			// Reports are immutable once built. Share the nested day and game rows.
			exclude = append(bson.D(nil), include...)
			for i := range exclude {
				if exclude[i].Key == "excludeRaids" {
					exclude[i].Value = true
					break
				}
			}
		} else {
			exclude = CalculateInsights(sessions, intervals, raids, period.days, true, now, limited)
		}
		payload = append(payload, bson.E{Key: period.label + ":include", Value: include}, bson.E{Key: period.label + ":exclude", Value: exclude})
	}
	return payload
}
