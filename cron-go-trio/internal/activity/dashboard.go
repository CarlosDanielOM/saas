package activity

import (
	"context"
	"errors"
	"math"
	"regexp"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

var (
	errDashboardLease = errors.New("Dashboard activity lease lost")
	errSummaryLease   = errors.New("Dashboard activity summary lease lost")
	twitchEmoteKey    = regexp.MustCompile(`^twitch:[a-zA-Z0-9_-]{1,64}$`)
)

// DayStart is the UTC midnight of at.
func DayStart(at time.Time) time.Time {
	y, m, d := at.UTC().Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

// RangeStart is the first UTC day of a days-long range ending today.
func RangeStart(days int, now time.Time) time.Time {
	return DayStart(now).Add(-time.Duration(days-1) * day)
}

func dashboardPending(now time.Time) bson.D {
	return bson.D{{Key: "dashboardProcessed", Value: nil}, {Key: "kind", Value: bson.D{{Key: "$in", Value: bson.A{"command", "message"}}}},
		{Key: "occurredAt", Value: bson.D{{Key: "$lte", Value: now}}}, {Key: "expiresAt", Value: bson.D{{Key: "$gt", Value: now}}}}
}

// QueueDashboardActivity marks a channel summary dirty and due now.
func QueueDashboardActivity(ctx context.Context, env *core.Env, channelID string) error {
	db, err := DB(ctx, env, "dashboard-activity")
	if err != nil {
		return err
	}
	now := Millis(env.Clock.Now())
	set := bson.E{Key: "$set", Value: bson.D{{Key: "dirtyAt", Value: now}, {Key: "nextRefreshAt", Value: now}}}
	summaries := db.Collection(CollSummary)
	_, err = summaries.UpdateOne(ctx, bson.D{{Key: "_id", Value: channelID}},
		bson.D{set, {Key: "$setOnInsert", Value: bson.D{{Key: "leaseUntil", Value: epoch}, {Key: "error", Value: false}}}},
		options.UpdateOne().SetUpsert(true))
	if err != nil && isDuplicate(err) {
		_, err = summaries.UpdateOne(ctx, bson.D{{Key: "_id", Value: channelID}}, bson.D{set})
	}
	return err
}

type dailyChange struct {
	channelID, kind, key, label string
	day, firstAt, expiresAt     time.Time
	count                       float64
}

// ProjectDashboardActivityBatch backfills one fenced batch of command and
// message metadata into per-day records without touching the timeline.
func ProjectDashboardActivityBatch(ctx context.Context, env *core.Env, limit int) (int, error) {
	db, err := DB(ctx, env, "dashboard-activity")
	if err != nil {
		return 0, err
	}
	owner, now := doc.NewUUID(), Millis(env.Clock.Now())
	states := db.Collection(CollState)
	if _, err := states.UpdateOne(ctx, bson.D{{Key: "_id", Value: DashboardStateID}},
		bson.D{{Key: "$setOnInsert", Value: bson.D{{Key: "seq", Value: int32(0)}, {Key: "leaseUntil", Value: epoch}, {Key: "active.ids", Value: bson.A{}}}}},
		options.UpdateOne().SetUpsert(true)); err != nil {
		return 0, err
	}
	var state stateDoc
	err = states.FindOneAndUpdate(ctx, bson.D{{Key: "_id", Value: DashboardStateID}, {Key: "leaseUntil", Value: bson.D{{Key: "$lte", Value: now}}}},
		bson.D{{Key: "$set", Value: bson.D{{Key: "owner", Value: owner}, {Key: "leaseUntil", Value: now.Add(projectionLease)}}}},
		options.FindOneAndUpdate().SetReturnDocument(options.After)).Decode(&state)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	owned := bson.D{{Key: "_id", Value: DashboardStateID}, {Key: "owner", Value: owner}}
	heartbeat := NewLease(ctx, env, heartbeatEvery, func(c context.Context) (bool, error) {
		r, err := states.UpdateOne(c, owned, bson.D{{Key: "$set", Value: bson.D{{Key: "leaseUntil", Value: Millis(env.Clock.Now()).Add(projectionLease)}}}})
		return err == nil && r.MatchedCount > 0, err
	})
	defer func() {
		heartbeat.Stop()
		release(ctx, states, owned, bson.D{{Key: "$set", Value: bson.D{{Key: "leaseUntil", Value: epoch}}}})
	}()
	assertOwner := func() error {
		if heartbeat.Lost() {
			return errDashboardLease
		}
		ok, err := Exists(ctx, states, bson.D{owned[0], owned[1], {Key: "leaseUntil", Value: bson.D{{Key: "$gt", Value: Millis(env.Clock.Now())}}}}, time.Second)
		if err != nil {
			return err
		}
		if !ok || heartbeat.Lost() {
			return errDashboardLease
		}
		return nil
	}
	activities := db.Collection(CollActivity)
	active := state.Active
	if active == nil || len(active.IDs) == 0 {
		ids, err := pendingIDs(ctx, activities, dashboardPending(now), int64(max(1, min(500, limit))))
		if err != nil || len(ids) == 0 {
			return 0, err
		}
		active = &activeBatch{Seq: state.Seq + 1, IDs: ids}
		saved, err := states.UpdateOne(ctx, owned, bson.D{{Key: "$set", Value: bson.D{
			{Key: "active", Value: bson.D{{Key: "seq", Value: Num(active.Seq)}, {Key: "ids", Value: active.IDs}}},
			{Key: "seq", Value: Num(active.Seq)}}}})
		if err != nil {
			return 0, err
		}
		if saved.MatchedCount == 0 {
			return 0, errDashboardLease
		}
	}
	find, cancel := withMax(ctx, 2*time.Second)
	defer cancel()
	cursor, err := activities.Find(find, bson.D{{Key: "_id", Value: bson.D{{Key: "$in", Value: active.IDs}}}, {Key: "expiresAt", Value: bson.D{{Key: "$gt", Value: now}}}})
	if err != nil {
		return 0, err
	}
	var rows []activityRow
	if err := cursor.All(find, &rows); err != nil {
		return 0, err
	}
	for _, row := range rows {
		core.WorkerWait(env, now, row.OccurredAt)
	}
	seq := active.Seq
	order := []string{}
	changes := map[string]*dailyChange{}
	for _, row := range rows {
		dayStart := DayStart(row.OccurredAt)
		add := func(kind, key, label string, count float64) {
			if count != math.Trunc(count) || math.Abs(count) > 9007199254740991 || count <= 0 {
				return
			}
			id := Hash(row.ChannelID, ISO(dayStart), kind, key)
			value := changes[id]
			if value == nil {
				value = &dailyChange{channelID: row.ChannelID, day: dayStart, kind: kind, key: key, label: label, firstAt: row.OccurredAt, expiresAt: row.ExpiresAt}
				changes[id] = value
				order = append(order, id)
			}
			value.count += count
			if row.OccurredAt.Before(value.firstAt) {
				value.firstAt = row.OccurredAt
			}
			if row.ExpiresAt.After(value.expiresAt) {
				value.expiresAt = row.ExpiresAt
			}
		}
		add("coverage", "", "", 1)
		if row.Kind == "command" {
			label := row.Label
			if label == "" {
				label = row.Key
			}
			add("command", Bounded(row.Key, 100), Bounded(label, 100), 1)
		} else {
			for _, e := range row.Emotes {
				if twitchEmoteKey.MatchString(e.Key) {
					add("emote", e.Key, Bounded(e.Label, 64), e.Count)
				}
			}
		}
	}
	if err := assertOwner(); err != nil {
		return 0, err
	}
	if len(order) > 0 {
		models := make([]mongo.WriteModel, 0, len(order))
		for _, id := range order {
			row := changes[id]
			models = append(models, mongo.NewUpdateOneModel().SetFilter(bson.D{{Key: "_id", Value: id}, {Key: "$or", Value: bson.A{
				bson.D{{Key: "lastSeq", Value: bson.D{{Key: "$lt", Value: Num(seq)}}}},
				bson.D{{Key: "lastSeq", Value: bson.D{{Key: "$exists", Value: false}}}},
			}}}).SetUpdate(bson.D{
				{Key: "$setOnInsert", Value: bson.D{{Key: "channelID", Value: row.channelID}, {Key: "day", Value: row.day}, {Key: "kind", Value: row.kind},
					{Key: "key", Value: row.key}, {Key: "label", Value: row.label}}},
				{Key: "$inc", Value: bson.D{{Key: "count", Value: Num(row.count)}}},
				{Key: "$set", Value: bson.D{{Key: "lastSeq", Value: Num(seq)}}},
				{Key: "$min", Value: bson.D{{Key: "firstAt", Value: row.firstAt}}},
				{Key: "$max", Value: bson.D{{Key: "expiresAt", Value: row.expiresAt}}},
			}).SetUpsert(true))
		}
		if _, err := JournaledCollection(db, CollDaily).BulkWrite(ctx, models, options.BulkWrite().SetOrdered(false)); err != nil && !isDuplicate(err) {
			return 0, err
		}
	}
	if err := assertOwner(); err != nil {
		return 0, err
	}
	seen := map[string]bool{}
	for _, row := range rows {
		if seen[row.ChannelID] {
			continue
		}
		seen[row.ChannelID] = true
		if err := QueueDashboardActivity(ctx, env, row.ChannelID); err != nil {
			return 0, err
		}
	}
	if err := assertOwner(); err != nil {
		return 0, err
	}
	if _, err := activities.UpdateMany(ctx, bson.D{{Key: "_id", Value: bson.D{{Key: "$in", Value: active.IDs}}}},
		bson.D{{Key: "$set", Value: bson.D{{Key: "dashboardProcessed", Value: true}}}}); err != nil {
		return 0, err
	}
	done, err := states.UpdateOne(ctx, owned, bson.D{{Key: "$unset", Value: bson.D{{Key: "active", Value: ""}}},
		{Key: "$set", Value: bson.D{{Key: "updatedAt", Value: Millis(env.Clock.Now())}}}})
	if err != nil {
		return 0, err
	}
	if done.MatchedCount == 0 {
		return 0, errDashboardLease
	}
	return len(rows), nil
}

// DashboardActivityReady reports whether the projection or a channel summary
// could run now. It is never inferred from counts.
func DashboardActivityReady(ctx context.Context, env *core.Env, now time.Time) (bool, error) {
	db, err := DB(ctx, env, "dashboard-activity")
	if err != nil {
		return false, err
	}
	probe, cancel := withMax(ctx, time.Second)
	defer cancel()
	var state struct {
		LeaseUntil any `bson:"leaseUntil"`
		Active     *struct {
			IDs []string `bson:"ids"`
		} `bson:"active"`
	}
	found := true
	err = db.Collection(CollState).FindOne(probe, bson.D{{Key: "_id", Value: DashboardStateID}},
		options.FindOne().SetProjection(bson.D{{Key: "leaseUntil", Value: 1}, {Key: "active.ids", Value: 1}, {Key: "_id", Value: 0}})).Decode(&state)
	if errors.Is(err, mongo.ErrNoDocuments) {
		found, err = false, nil
	}
	if err != nil {
		return false, err
	}
	lease, isDate := state.LeaseUntil.(bson.DateTime)
	if !found || (isDate && !lease.Time().After(now)) {
		if state.Active != nil && len(state.Active.IDs) > 0 {
			return true, nil
		}
		if ok, err := Exists(ctx, db.Collection(CollActivity), dashboardPending(now), time.Second); err != nil || ok {
			return ok, err
		}
	}
	return Exists(ctx, db.Collection(CollSummary), bson.D{{Key: "nextRefreshAt", Value: bson.D{{Key: "$lte", Value: now}}},
		{Key: "leaseUntil", Value: bson.D{{Key: "$lte", Value: now}}}}, time.Second)
}

type rankedItem struct {
	ID struct {
		Kind string `bson:"kind"`
		Key  string `bson:"key"`
	} `bson:"_id"`
	Label   string    `bson:"label"`
	Count   float64   `bson:"count"`
	FirstAt time.Time `bson:"firstAt"`
}

type kindTotal struct {
	ID       string     `bson:"_id"`
	Count    float64    `bson:"count"`
	Distinct float64    `bson:"distinct"`
	FirstAt  *time.Time `bson:"firstAt"`
}

func buildPeriod(ctx context.Context, db *mongo.Database, channelID string, days int, now time.Time, catalog EmoteCatalog) (bson.D, error) {
	from := RangeStart(days, now)
	keys := bson.A{}
	for _, e := range catalog.Emotes {
		keys = append(keys, "twitch:"+e.ID)
	}
	streamer := bson.D{{Key: "_id.kind", Value: "emote"}, {Key: "_id.key", Value: bson.D{{Key: "$in", Value: keys}}}}
	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: bson.D{{Key: "channelID", Value: channelID}, {Key: "day", Value: bson.D{{Key: "$gte", Value: from}, {Key: "$lte", Value: now}}},
			{Key: "expiresAt", Value: bson.D{{Key: "$gt", Value: now}}}}}},
		{{Key: "$group", Value: bson.D{{Key: "_id", Value: bson.D{{Key: "kind", Value: "$kind"}, {Key: "key", Value: "$key"}}},
			{Key: "label", Value: bson.D{{Key: "$first", Value: "$label"}}}, {Key: "count", Value: bson.D{{Key: "$sum", Value: "$count"}}},
			{Key: "firstAt", Value: bson.D{{Key: "$min", Value: "$firstAt"}}}}}},
		{{Key: "$sort", Value: bson.D{{Key: "count", Value: -1}, {Key: "_id.key", Value: 1}}}},
		{{Key: "$facet", Value: bson.D{
			{Key: "commands", Value: bson.A{bson.D{{Key: "$match", Value: bson.D{{Key: "_id.kind", Value: "command"}}}}, bson.D{{Key: "$limit", Value: 5}}}},
			{Key: "emotes", Value: bson.A{bson.D{{Key: "$match", Value: bson.D{{Key: "_id.kind", Value: "emote"}}}}, bson.D{{Key: "$limit", Value: 5}}}},
			{Key: "streamerEmotes", Value: bson.A{bson.D{{Key: "$match", Value: streamer}}, bson.D{{Key: "$limit", Value: 5}}}},
			{Key: "streamerTotal", Value: bson.A{bson.D{{Key: "$match", Value: streamer}},
				bson.D{{Key: "$group", Value: bson.D{{Key: "_id", Value: nil}, {Key: "count", Value: bson.D{{Key: "$sum", Value: "$count"}}}}}}}},
			{Key: "totals", Value: bson.A{bson.D{{Key: "$group", Value: bson.D{{Key: "_id", Value: "$_id.kind"}, {Key: "count", Value: bson.D{{Key: "$sum", Value: "$count"}}},
				{Key: "distinct", Value: bson.D{{Key: "$sum", Value: 1}}}, {Key: "firstAt", Value: bson.D{{Key: "$min", Value: "$firstAt"}}}}}}}},
		}}},
	}
	type facets struct {
		Commands       []rankedItem `bson:"commands"`
		Emotes         []rankedItem `bson:"emotes"`
		StreamerEmotes []rankedItem `bson:"streamerEmotes"`
		StreamerTotal  []kindTotal  `bson:"streamerTotal"`
		Totals         []kindTotal  `bson:"totals"`
	}
	var data facets
	var pending bool
	aggErr, existsErr := make(chan error, 1), make(chan error, 1)
	go func() {
		c, cancel := withMax(ctx, 3*time.Second)
		defer cancel()
		cursor, err := db.Collection(CollDaily).Aggregate(c, pipeline)
		if err != nil {
			aggErr <- err
			return
		}
		var rows []facets
		if err := cursor.All(c, &rows); err != nil {
			aggErr <- err
			return
		}
		if len(rows) > 0 {
			data = rows[0]
		}
		aggErr <- nil
	}()
	go func() {
		var err error
		pending, err = Exists(ctx, db.Collection(CollActivity), bson.D{{Key: "channelID", Value: channelID}, {Key: "dashboardProcessed", Value: nil},
			{Key: "kind", Value: bson.D{{Key: "$in", Value: bson.A{"command", "message"}}}},
			{Key: "occurredAt", Value: bson.D{{Key: "$gte", Value: from}, {Key: "$lte", Value: now}}},
			{Key: "expiresAt", Value: bson.D{{Key: "$gt", Value: now}}}}, 1500*time.Millisecond)
		existsErr <- err
	}()
	if err := errors.Join(<-aggErr, <-existsErr); err != nil {
		return nil, err
	}
	items := func(rows []rankedItem) bson.A {
		out := bson.A{}
		for _, r := range rows {
			out = append(out, bson.D{{Key: "key", Value: r.ID.Key}, {Key: "label", Value: r.Label}, {Key: "count", Value: Num(r.Count)}})
		}
		return out
	}
	total := func(kind string) (float64, any) {
		for _, t := range data.Totals {
			if t.ID == kind {
				if t.FirstAt != nil {
					return t.Count, *t.FirstAt
				}
				return t.Count, nil
			}
		}
		return 0, nil
	}
	var streamerEmotes, streamerUses any
	if catalog.Status != "unavailable" {
		streamerEmotes = items(data.StreamerEmotes)
		uses := 0.0
		if len(data.StreamerTotal) > 0 {
			uses = data.StreamerTotal[0].Count
		}
		streamerUses = Num(uses)
	}
	var checkedAt any
	if catalog.CheckedAt != nil {
		checkedAt = *catalog.CheckedAt
	}
	commandRuns, _ := total("command")
	emoteUses, _ := total("emote")
	_, coverage := total("coverage")
	return bson.D{{Key: "days", Value: Num(float64(days))}, {Key: "from", Value: from}, {Key: "to", Value: now},
		{Key: "streamerEmotes", Value: streamerEmotes}, {Key: "streamerEmoteUses", Value: streamerUses},
		{Key: "emoteCatalog", Value: bson.D{{Key: "status", Value: catalog.Status}, {Key: "checkedAt", Value: checkedAt}}},
		{Key: "commands", Value: items(data.Commands)}, {Key: "emotes", Value: items(data.Emotes)}, {Key: "pending", Value: pending},
		{Key: "commandRuns", Value: Num(commandRuns)}, {Key: "emoteUses", Value: Num(emoteUses)}, {Key: "coverageStartedAt", Value: coverage}}, nil
}

// catalogLimit keeps a stalled provider from holding the summary until the
// watchdog fires: publish without streamer emotes instead.
const catalogLimit = 10 * time.Second

func boundedCatalog(ctx context.Context, catalogs CatalogFunc, channelID string) EmoteCatalog {
	c, cancel := context.WithTimeout(ctx, catalogLimit)
	defer cancel()
	result := make(chan EmoteCatalog, 1)
	go func() { result <- catalogs(c, channelID) }()
	select {
	case r := <-result:
		return r
	case <-c.Done():
		return unavailableCatalog()
	}
}

// RefreshDashboardActivityOnce rebuilds the most overdue channel summary.
func RefreshDashboardActivityOnce(ctx context.Context, env *core.Env, catalogs CatalogFunc) (bool, error) {
	db, err := DB(ctx, env, "dashboard-activity")
	if err != nil {
		return false, err
	}
	now, owner := Millis(env.Clock.Now()), doc.NewUUID()
	summaries := db.Collection(CollSummary)
	var state struct {
		ID string `bson:"_id"`
	}
	err = summaries.FindOneAndUpdate(ctx, bson.D{{Key: "nextRefreshAt", Value: bson.D{{Key: "$lte", Value: now}}}, {Key: "leaseUntil", Value: bson.D{{Key: "$lte", Value: now}}}},
		bson.D{{Key: "$set", Value: bson.D{{Key: "owner", Value: owner}, {Key: "leaseUntil", Value: now.Add(projectionLease)}}}},
		options.FindOneAndUpdate().SetReturnDocument(options.After).SetSort(bson.D{{Key: "nextRefreshAt", Value: 1}})).Decode(&state)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	owned := func() bson.D {
		return bson.D{{Key: "_id", Value: state.ID}, {Key: "owner", Value: owner}, {Key: "leaseUntil", Value: bson.D{{Key: "$gt", Value: Millis(env.Clock.Now())}}}}
	}
	defer release(ctx, summaries, bson.D{{Key: "_id", Value: state.ID}, {Key: "owner", Value: owner}},
		bson.D{{Key: "$set", Value: bson.D{{Key: "leaseUntil", Value: epoch}}}})
	if err := refreshSummary(ctx, db, summaries, state.ID, now, catalogs, owned); err != nil {
		release(ctx, summaries, owned(), bson.D{{Key: "$set", Value: bson.D{{Key: "error", Value: true},
			{Key: "nextRefreshAt", Value: Millis(env.Clock.Now()).Add(30 * time.Second)}}}})
		return false, err
	}
	return true, nil
}

func refreshSummary(ctx context.Context, db *mongo.Database, summaries *mongo.Collection, channelID string, now time.Time, catalogs CatalogFunc, owned func() bson.D) error {
	catalog := boundedCatalog(ctx, catalogs, channelID)
	week, err := buildPeriod(ctx, db, channelID, 7, now, catalog)
	if err != nil {
		return err
	}
	month, err := buildPeriod(ctx, db, channelID, 30, now, catalog)
	if err != nil {
		return err
	}
	// Publishing needs a lease that is still ours and unexpired.
	published, err := summaries.UpdateOne(ctx, owned(), bson.D{{Key: "$set", Value: bson.D{
		{Key: "payload", Value: bson.D{{Key: "7", Value: week}, {Key: "30", Value: month}}}, {Key: "updatedAt", Value: now}, {Key: "error", Value: false}}}})
	if err != nil {
		return err
	}
	if published.MatchedCount == 0 {
		return errSummaryLease
	}
	_, err = summaries.UpdateOne(ctx, append(owned(), bson.E{Key: "dirtyAt", Value: bson.D{{Key: "$lte", Value: now}}}),
		bson.D{{Key: "$set", Value: bson.D{{Key: "nextRefreshAt", Value: now.Add(time.Minute)}}}})
	return err
}
