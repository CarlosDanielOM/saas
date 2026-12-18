package activity

import (
	"context"
	"errors"
	"math"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

var errTimelineLease = errors.New("Timeline projection lease lost")

type activeBatch struct {
	Seq float64  `bson:"seq"`
	IDs []string `bson:"ids"`
}

type stateDoc struct {
	ID     string       `bson:"_id"`
	Seq    float64      `bson:"seq"`
	Active *activeBatch `bson:"active"`
}

type activityRow struct {
	ID         string        `bson:"_id"`
	ChannelID  string        `bson:"channelID"`
	SessionID  bson.ObjectID `bson:"session_id"`
	OccurredAt time.Time     `bson:"occurredAt"`
	Offset     float64       `bson:"offset"`
	Kind       string        `bson:"kind"`
	Key        string        `bson:"key"`
	Label      string        `bson:"label"`
	Actor      string        `bson:"actor"`
	ActorLabel string        `bson:"actorLabel"`
	Value      *float64      `bson:"value"`
	Outcome    string        `bson:"outcome"`
	Emotes     []Emote       `bson:"emotes"`
	ExpiresAt  time.Time     `bson:"expiresAt"`
}

// metrics keeps JavaScript object key order for $inc documents.
type metrics struct {
	names  []string
	values map[string]float64
}

func newMetrics() *metrics { return &metrics{values: map[string]float64{}} }

func (m *metrics) add(name string, v float64) {
	if _, ok := m.values[name]; !ok {
		m.names = append(m.names, name)
	}
	m.values[name] += v
}

func (m *metrics) doc() bson.D {
	out := bson.D{}
	for _, n := range m.names {
		out = append(out, bson.E{Key: n, Value: Num(m.values[n])})
	}
	return out
}

type aggregateChange struct {
	base      bson.D
	inc       *metrics
	firstAt   time.Time
	messageAt *time.Time
	expiresAt time.Time
}

// counters are the aggregate schema's numeric defaults (Mongoose fills the
// ones an upsert does not touch with 0).
var aggregateCounters = []string{"count", "messages", "commands", "emotes", "emoteMessages", "chatters", "failures",
	"redemptions", "follows", "subs", "bits", "raids"}

func bucketOf(offset float64) float64 { return math.Floor(offset / 300) }

// ProjectStreamActivityBatch projects one fenced batch of the activity outbox.
// The batch membership is persisted before any write; a retry after a crash
// reuses its sequence and every aggregate applies a sequence at most once.
func ProjectStreamActivityBatch(ctx context.Context, env *core.Env, limit int) (int, error) {
	db, err := DB(ctx, env, "stream-activity")
	if err != nil {
		return 0, err
	}
	owner, now := doc.NewUUID(), Millis(env.Clock.Now())
	states := db.Collection(CollState)
	if _, err := states.UpdateOne(ctx, bson.D{{Key: "_id", Value: ProjectorStateID}},
		bson.D{{Key: "$setOnInsert", Value: bson.D{{Key: "seq", Value: int32(0)}, {Key: "leaseUntil", Value: epoch}, {Key: "active.ids", Value: bson.A{}}}}},
		options.UpdateOne().SetUpsert(true)); err != nil {
		return 0, err
	}
	var state stateDoc
	err = states.FindOneAndUpdate(ctx, bson.D{{Key: "_id", Value: ProjectorStateID}, {Key: "leaseUntil", Value: bson.D{{Key: "$lte", Value: now}}}},
		bson.D{{Key: "$set", Value: bson.D{{Key: "owner", Value: owner}, {Key: "leaseUntil", Value: Millis(env.Clock.Now()).Add(projectionLease)}}}},
		options.FindOneAndUpdate().SetReturnDocument(options.After)).Decode(&state)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	owned := bson.D{{Key: "_id", Value: state.ID}, {Key: "owner", Value: owner}}
	heartbeat := NewLease(ctx, env, heartbeatEvery, func(c context.Context) (bool, error) {
		r, err := states.UpdateOne(c, owned, bson.D{{Key: "$set", Value: bson.D{{Key: "leaseUntil", Value: Millis(env.Clock.Now()).Add(projectionLease)}}}})
		return err == nil && r.MatchedCount > 0, err
	})
	defer func() {
		heartbeat.Stop()
		release(ctx, states, owned, bson.D{{Key: "$set", Value: bson.D{{Key: "leaseUntil", Value: epoch}}}})
	}()
	// The heartbeat flag alone can miss a takeover: check owner and lease before each write.
	assertOwner := func() error {
		if heartbeat.Lost() {
			return errTimelineLease
		}
		ok, err := Exists(ctx, states, append(owned, bson.E{Key: "leaseUntil", Value: bson.D{{Key: "$gt", Value: Millis(env.Clock.Now())}}}), 0)
		if err != nil {
			return err
		}
		if !ok || heartbeat.Lost() {
			return errTimelineLease
		}
		return nil
	}

	active := state.Active
	if active == nil || len(active.IDs) == 0 {
		ids, err := pendingIDs(ctx, db.Collection(CollActivity), bson.D{{Key: "processed", Value: false}, {Key: "expiresAt", Value: bson.D{{Key: "$gt", Value: now}}}},
			int64(max(1, min(1000, limit))))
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
			return 0, errTimelineLease
		}
	}
	seq := active.Seq
	var rows []activityRow
	cursor, err := db.Collection(CollActivity).Find(ctx, bson.D{{Key: "_id", Value: bson.D{{Key: "$in", Value: active.IDs}}}})
	if err != nil {
		return 0, err
	}
	if err := cursor.All(ctx, &rows); err != nil {
		return 0, err
	}
	for _, row := range rows {
		core.WorkerWait(env, now, row.OccurredAt)
	}

	order := []string{}
	changes := map[string]*aggregateChange{}
	add := func(row activityRow, scope, kind, key, actor string, bucket float64, inc *metrics, label string) {
		id := Hash(row.ChannelID, row.SessionID.Hex(), scope, kind, key, actor, bucket)
		item := changes[id]
		if item == nil {
			item = &aggregateChange{base: bson.D{
				{Key: "channelID", Value: row.ChannelID}, {Key: "session_id", Value: row.SessionID}, {Key: "scope", Value: scope},
				{Key: "kind", Value: kind}, {Key: "key", Value: key}, {Key: "actor", Value: actor}, {Key: "bucket", Value: Num(bucket)},
				{Key: "label", Value: label}}, inc: newMetrics(), firstAt: row.OccurredAt, expiresAt: row.ExpiresAt}
			changes[id] = item
			order = append(order, id)
		}
		for _, n := range inc.names {
			item.inc.add(n, inc.values[n])
		}
		if row.OccurredAt.Before(item.firstAt) {
			item.firstAt = row.OccurredAt
		}
		if row.Kind == "message" && (item.messageAt == nil || row.OccurredAt.Before(*item.messageAt)) {
			at := row.OccurredAt
			item.messageAt = &at
		}
		if row.ExpiresAt.After(item.expiresAt) {
			item.expiresAt = row.ExpiresAt
		}
	}
	single := func(pairs ...any) *metrics {
		m := newMetrics()
		for i := 0; i < len(pairs); i += 2 {
			m.add(pairs[i].(string), pairs[i+1].(float64))
		}
		return m
	}

	// Distinct chatter receipts are bounded scalar records, never an array in a session document.
	type distinctItem struct {
		row    activityRow
		bucket float64
	}
	distinctOrder := []string{}
	distinct := map[string]distinctItem{}
	for _, row := range rows {
		if row.Kind == "message" && row.Actor != "" && row.Actor != BotAccountID {
			bucket := bucketOf(row.Offset)
			id := Hash(row.ChannelID, row.SessionID.Hex(), "distinct", row.Actor, bucket)
			if _, ok := distinct[id]; !ok {
				distinctOrder = append(distinctOrder, id)
			}
			distinct[id] = distinctItem{row, bucket}
		}
	}
	aggregates := db.Collection(CollAggregates)
	if len(distinct) > 0 {
		if err := assertOwner(); err != nil {
			return 0, err
		}
		models := make([]mongo.WriteModel, 0, len(distinct))
		for _, id := range distinctOrder {
			item := distinct[id]
			insert := bson.D{
				{Key: "channelID", Value: item.row.ChannelID}, {Key: "session_id", Value: item.row.SessionID}, {Key: "scope", Value: "distinct"},
				{Key: "kind", Value: "message"}, {Key: "actor", Value: item.row.Actor}, {Key: "key", Value: ""}, {Key: "bucket", Value: Num(item.bucket)},
				{Key: "firstSeq", Value: Num(seq)}, {Key: "expiresAt", Value: item.row.ExpiresAt}}
			for _, n := range aggregateCounters {
				insert = append(insert, bson.E{Key: n, Value: int32(0)})
			}
			insert = append(insert, bson.E{Key: "lastSeq", Value: int32(0)})
			models = append(models, mongo.NewUpdateOneModel().SetFilter(bson.D{{Key: "_id", Value: id}}).
				SetUpdate(bson.D{{Key: "$setOnInsert", Value: insert}}).SetUpsert(true))
		}
		if _, err := aggregates.BulkWrite(ctx, models, options.BulkWrite().SetOrdered(true)); err != nil {
			return 0, err
		}
		cursor, err := aggregates.Find(ctx, bson.D{{Key: "_id", Value: bson.D{{Key: "$in", Value: distinctOrder}}}, {Key: "firstSeq", Value: Num(seq)}},
			options.Find().SetProjection(bson.D{{Key: "_id", Value: 1}}))
		if err != nil {
			return 0, err
		}
		var inserted []struct {
			ID string `bson:"_id"`
		}
		if err := cursor.All(ctx, &inserted); err != nil {
			return 0, err
		}
		for _, doc := range inserted {
			if item, ok := distinct[doc.ID]; ok {
				add(item.row, "chart", "", "", "", item.bucket, single("chatters", 1.0), "")
			}
		}
	}
	kindMetric := map[string]string{"redemption": "redemptions", "follow": "follows", "sub": "subs", "gift": "subs", "bits": "bits", "raid": "raids"}
	for _, row := range rows {
		bucket := bucketOf(row.Offset)
		quantity := 1.0
		if row.Value != nil {
			quantity = *row.Value
		}
		metric := newMetrics()
		switch row.Kind {
		case "message":
			metric.add("messages", 1)
			total := 0.0
			for _, e := range row.Emotes {
				total += e.Count
			}
			metric.add("emotes", total)
			metric.add("emoteMessages", map[bool]float64{true: 1, false: 0}[len(row.Emotes) > 0])
			for _, e := range row.Emotes {
				add(row, "rank", "emote", e.Key, "", -1, single("count", e.Count, "messages", 1.0), e.Label)
				if row.Actor != "" {
					label := row.ActorLabel
					if label == "" {
						label = row.Actor
					}
					add(row, "actor", "emote", e.Key, row.Actor, -1, single("count", e.Count, "messages", 1.0), label)
				}
			}
		case "command":
			metric.add("commands", 1)
			failures := 0.0
			if row.Outcome == "error" {
				failures = 1
			}
			label := row.Label
			if label == "" {
				label = row.Key
			}
			add(row, "rank", "command", row.Key, "", -1, single("count", 1.0, "failures", failures), label)
			if row.Actor != "" {
				actorLabel := row.ActorLabel
				if actorLabel == "" {
					actorLabel = row.Actor
				}
				add(row, "actor", "command", row.Key, row.Actor, -1, single("count", 1.0, "failures", failures), actorLabel)
			}
		default:
			if name, ok := kindMetric[row.Kind]; ok {
				if row.Kind == "raid" {
					metric.add(name, 1)
				} else {
					metric.add(name, quantity)
				}
			}
		}
		add(row, "chart", "", "", "", bucket, metric, "")
		add(row, "summary", "", "", "", -1, metric, "")
	}
	if err := assertOwner(); err != nil {
		return 0, err
	}
	if len(order) > 0 {
		models := make([]mongo.WriteModel, 0, len(order))
		for _, id := range order {
			item := changes[id]
			minimum := bson.D{{Key: "firstAt", Value: item.firstAt}}
			if item.messageAt != nil {
				minimum = append(minimum, bson.E{Key: "messageStartedAt", Value: *item.messageAt})
			}
			insert := append(bson.D{}, item.base...)
			for _, n := range aggregateCounters {
				if _, touched := item.inc.values[n]; !touched {
					insert = append(insert, bson.E{Key: n, Value: int32(0)})
				}
			}
			update := bson.D{{Key: "$setOnInsert", Value: insert}}
			if len(item.inc.names) > 0 {
				update = append(update, bson.E{Key: "$inc", Value: item.inc.doc()})
			}
			update = append(update,
				bson.E{Key: "$set", Value: bson.D{{Key: "lastSeq", Value: Num(seq)}, {Key: "updatedAt", Value: Millis(env.Clock.Now())}}},
				bson.E{Key: "$min", Value: minimum}, bson.E{Key: "$max", Value: bson.D{{Key: "expiresAt", Value: item.expiresAt}}})
			models = append(models, mongo.NewUpdateOneModel().SetFilter(bson.D{{Key: "_id", Value: id}, {Key: "$or", Value: bson.A{
				bson.D{{Key: "lastSeq", Value: bson.D{{Key: "$lt", Value: Num(seq)}}}},
				bson.D{{Key: "lastSeq", Value: bson.D{{Key: "$exists", Value: false}}}},
			}}}).SetUpdate(update).SetUpsert(true))
		}
		// Duplicate-key means this deterministic aggregate already has this or a newer batch.
		if _, err := aggregates.BulkWrite(ctx, models, options.BulkWrite().SetOrdered(false)); err != nil && !isDuplicate(err) {
			return 0, err
		}
	}
	if err := assertOwner(); err != nil {
		return 0, err
	}
	if _, err := db.Collection(CollActivity).UpdateMany(ctx, bson.D{{Key: "_id", Value: bson.D{{Key: "$in", Value: active.IDs}}}},
		bson.D{{Key: "$set", Value: bson.D{{Key: "processed", Value: true}}}}); err != nil {
		return 0, err
	}
	done, err := states.UpdateOne(ctx, owned, bson.D{{Key: "$unset", Value: bson.D{{Key: "active", Value: ""}}},
		{Key: "$set", Value: bson.D{{Key: "updatedAt", Value: Millis(env.Clock.Now())}}}})
	if err != nil {
		return 0, err
	}
	if done.MatchedCount == 0 {
		return 0, errTimelineLease
	}
	return len(rows), nil
}

func pendingIDs(ctx context.Context, c *mongo.Collection, filter bson.D, limit int64) ([]string, error) {
	ctx, cancel := withMax(ctx, 2*time.Second)
	defer cancel()
	cursor, err := c.Find(ctx, filter, options.Find().SetSort(bson.D{{Key: "occurredAt", Value: 1}, {Key: "_id", Value: 1}}).
		SetLimit(limit).SetProjection(bson.D{{Key: "_id", Value: 1}}))
	if err != nil {
		return nil, err
	}
	var rows []struct {
		ID string `bson:"_id"`
	}
	if err := cursor.All(ctx, &rows); err != nil {
		return nil, err
	}
	ids := make([]string, len(rows))
	for i, r := range rows {
		ids[i] = r.ID
	}
	return ids, nil
}

// StreamActivityHealth is the read-only backlog probe for the admin card.
func StreamActivityHealth(ctx context.Context, env *core.Env, now time.Time) (core.Health, error) {
	db, err := DB(ctx, env, "stream-activity")
	if err != nil {
		return nil, err
	}
	probe, cancel := withMax(ctx, time.Second)
	defer cancel()
	var pending struct {
		OccurredAt time.Time `bson:"occurredAt"`
	}
	hasPending := true
	err = db.Collection(CollActivity).FindOne(probe, bson.D{{Key: "processed", Value: false}, {Key: "expiresAt", Value: bson.D{{Key: "$gt", Value: now}}}},
		options.FindOne().SetSort(bson.D{{Key: "occurredAt", Value: 1}, {Key: "_id", Value: 1}}).
			SetProjection(bson.D{{Key: "occurredAt", Value: 1}, {Key: "_id", Value: 0}})).Decode(&pending)
	if errors.Is(err, mongo.ErrNoDocuments) {
		hasPending, err = false, nil
	}
	if err != nil {
		return nil, err
	}
	probe2, cancel2 := withMax(ctx, time.Second)
	defer cancel2()
	var state struct {
		Seq    *float64 `bson:"seq"`
		Active *struct {
			IDs []string `bson:"ids"`
		} `bson:"active"`
	}
	hasState := true
	err = db.Collection(CollState).FindOne(probe2, bson.D{{Key: "_id", Value: ProjectorStateID}},
		options.FindOne().SetProjection(bson.D{{Key: "seq", Value: 1}, {Key: "active.ids", Value: 1}, {Key: "_id", Value: 0}})).Decode(&state)
	if errors.Is(err, mongo.ErrNoDocuments) {
		hasState, err = false, nil
	}
	if err != nil {
		return nil, err
	}
	health := core.Health{"pending_work": hasPending, "oldest_pending_age_ms": nil, "checkpoint_seq": nil, "active_batch_events": nil}
	if hasPending {
		health["oldest_pending_age_ms"] = math.Max(0, float64(now.UnixMilli()-pending.OccurredAt.UnixMilli()))
	}
	if hasState {
		if state.Seq != nil {
			health["checkpoint_seq"] = *state.Seq
		}
		events := 0.0
		if state.Active != nil {
			events = float64(len(state.Active.IDs))
		}
		health["active_batch_events"] = events
	}
	return health, nil
}
