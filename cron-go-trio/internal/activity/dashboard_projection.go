package activity

import (
	"context"
	"errors"
	"math"
	"strings"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"golang.org/x/sync/errgroup"
)

type dailyChange struct {
	channelID, kind, key, label string
	day, firstAt, expiresAt     time.Time
	count                       float64
}

// Group on native keys. Hash only distinct daily documents at the storage boundary.
func dailyWrites(rows []activityRow, seq float64) ([]mongo.WriteModel, map[string][]*dailyChange) {
	type dailyKey struct {
		channel   string
		day       time.Time
		kind, key string
	}
	var order []*dailyChange
	changes := make(map[dailyKey]*dailyChange)
	byChannel := make(map[string][]*dailyChange)
	for _, row := range rows {
		dayStart := DayStart(row.OccurredAt)
		add := func(kind, key, label string, count float64) {
			if count != math.Trunc(count) || math.Abs(count) > 9007199254740991 || count <= 0 {
				return
			}
			id := dailyKey{row.ChannelID, dayStart, kind, key}
			value := changes[id]
			if value == nil {
				value = &dailyChange{channelID: row.ChannelID, day: dayStart, kind: kind, key: key, label: label, firstAt: row.OccurredAt, expiresAt: row.ExpiresAt}
				changes[id] = value
				order = append(order, value)
				byChannel[row.ChannelID] = append(byChannel[row.ChannelID], value)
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
				if id, ok := strings.CutPrefix(e.Key, "twitch:"); ok && emoteID.MatchString(id) {
					add("emote", e.Key, Bounded(e.Label, 64), e.Count)
				}
			}
		}
	}
	models := make([]mongo.WriteModel, 0, len(order))
	for _, row := range order {
		id := Hash(row.channelID, ISO(row.day), row.kind, row.key)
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
	return models, byChannel
}

type dashboardCheckpoint struct {
	Seq        float64      `bson:"seq"`
	Active     *activeBatch `bson:"active"`
	LeaseUntil time.Time    `bson:"leaseUntil"`
}

func (p *dashboardPass) readState(ctx context.Context) error {
	c, cancel := withMax(ctx, 2*time.Second)
	defer cancel()
	states := p.db.Collection(CollState)
	filter := bson.M{"_id": DashboardStateID}
	err := states.FindOne(c, filter).Decode(&p.checkpoint)
	if !errors.Is(err, mongo.ErrNoDocuments) {
		return err
	}
	_, err = states.UpdateOne(c, filter, bson.M{"$setOnInsert": bson.M{"seq": int32(0), "leaseUntil": epoch}}, options.UpdateOne().SetUpsert(true))
	if err != nil && !isDuplicate(err) {
		return err
	}
	return states.FindOne(c, filter).Decode(&p.checkpoint)
}

func (p *dashboardPass) readActivity(ctx context.Context, ids []string, limit int) error {
	c, cancel := withMax(ctx, 2*time.Second)
	defer cancel()
	filter := dashboardPending(p.at)
	opts := options.Find().SetProjection(bson.M{"_id": 1, "channelID": 1, "kind": 1, "key": 1, "label": 1, "emotes": 1, "occurredAt": 1, "expiresAt": 1})
	if len(ids) > 0 {
		filter = bson.D{{Key: "_id", Value: bson.M{"$in": ids}}, {Key: "expiresAt", Value: bson.M{"$gt": p.at}}}
		opts.SetBatchSize(int32(len(ids)))
	} else {
		opts.SetSort(bson.D{{Key: "occurredAt", Value: 1}, {Key: "_id", Value: 1}}).SetLimit(int64(limit + 1)).SetBatchSize(int32(limit + 1))
	}
	cur, err := p.db.Collection(CollActivity).Find(c, filter, opts)
	if err != nil {
		return err
	}
	p.rows = nil
	return cur.All(c, &p.rows)
}

// The checkpoint survives any failed write. A successor can repeat the entire
// batch, including rows marked processed, because dailies reject prior sequences.
func (p *dashboardPass) project(ctx context.Context, limit int) error {
	st := p.checkpoint
	active := st.Active
	replay := active != nil && len(active.IDs) > 0
	owner := doc.NewUUID()
	filter := bson.M{"_id": DashboardStateID, "leaseUntil": bson.M{"$lte": p.at}, "seq": Num(st.Seq)}
	claim := bson.M{"owner": owner, "leaseUntil": p.at.Add(projectionLease)}
	backlog := false
	if replay {
		filter["active.seq"] = Num(active.Seq)
		filter["active.ids"] = active.IDs
	} else {
		if len(p.rows) > limit {
			p.rows = p.rows[:limit]
			backlog = true
		}
		active = &activeBatch{Seq: st.Seq + 1, IDs: make([]string, len(p.rows))}
		for i, r := range p.rows {
			active.IDs[i] = r.ID
		}
		filter["active.ids.0"] = bson.M{"$exists": false}
		claim["seq"] = Num(active.Seq)
		claim["active"] = bson.M{"seq": Num(active.Seq), "ids": active.IDs}
	}
	states := p.db.Collection(CollState)
	var acquired bool
	var start errgroup.Group
	start.Go(func() error {
		res, err := states.UpdateOne(ctx, filter, bson.M{"$set": claim})
		acquired = err == nil && res.MatchedCount == 1
		return err
	})
	writes, byChannel := dailyWrites(p.rows, active.Seq)
	p.fillCatalogs(ctx, byChannel)
	if err := start.Wait(); err != nil {
		return err
	}
	if !acquired {
		p.reset()
		p.more = true
		return nil
	}
	owned := func() bson.M {
		return bson.M{"_id": DashboardStateID, "owner": owner, "active.seq": Num(active.Seq), "leaseUntil": bson.M{"$gt": p.now()}}
	}
	heartbeat := NewLease(ctx, p.env, heartbeatEvery, func(c context.Context) (bool, error) {
		res, err := states.UpdateOne(c, owned(), bson.M{"$set": bson.M{"leaseUntil": p.now().Add(projectionLease)}})
		return err == nil && res.MatchedCount == 1, err
	})
	committed := false
	defer func() {
		heartbeat.Stop()
		if !committed {
			release(ctx, states, bson.M{"_id": DashboardStateID, "owner": owner}, bson.M{"$set": bson.M{"leaseUntil": epoch}})
		}
	}()
	for _, r := range p.rows {
		core.WorkerWait(p.env, p.at, r.OccurredAt)
	}
	if len(writes) > 0 {
		_, err := JournaledCollection(p.db, CollDaily).BulkWrite(ctx, writes, options.BulkWrite().SetOrdered(false))
		if err != nil {
			var bulk mongo.BulkWriteException
			if !errors.As(err, &bulk) || bulk.WriteConcernError != nil || !isDuplicate(err) {
				return err
			}
			replay = true
		}
	}
	// Check ownership and any events which became due during the journal
	// write before deciding whether the warm payload can be published.
	cutoff := p.now()
	events := p.db.Collection(CollActivity)
	var check errgroup.Group
	check.Go(func() error {
		ok, err := Exists(ctx, states, owned(), time.Second)
		if err != nil {
			return err
		}
		if !ok || heartbeat.Lost() {
			return errDashboardLease
		}
		return nil
	})
	if !backlog {
		check.Go(func() error {
			f := append(dashboardPending(cutoff), bson.E{Key: "_id", Value: bson.M{"$nin": active.IDs}})
			var err error
			backlog, err = Exists(ctx, events, f, 1500*time.Millisecond)
			return err
		})
	}
	if err := check.Wait(); err != nil {
		return err
	}
	p.more = p.more || backlog
	var cold []string
	var finish errgroup.Group
	finish.Go(func() error {
		_, err := events.UpdateMany(ctx, bson.M{"_id": bson.M{"$in": active.IDs}}, bson.M{"$set": bson.M{"dashboardProcessed": true}})
		return err
	})
	finish.Go(func() error {
		if replay || backlog || p.catalogs == nil {
			p.reset()
			return p.queueChanges(ctx, cutoff, byChannel)
		}
		var err error
		cold, err = p.publishWarm(ctx, cutoff, byChannel)
		return err
	})
	if err := finish.Wait(); err != nil {
		return err
	}
	heartbeat.Stop()
	if heartbeat.Lost() {
		return errDashboardLease
	}
	res, err := states.UpdateOne(ctx, owned(), bson.M{"$unset": bson.M{"active": ""}, "$set": bson.M{"leaseUntil": epoch, "updatedAt": p.now()}})
	if err != nil {
		return err
	}
	if res.MatchedCount != 1 {
		return errDashboardLease
	}
	committed = true
	p.projected = len(p.rows)
	p.seq, p.settled = active.Seq, true
	if p.catalogs == nil {
		return nil
	}
	if replay || backlog {
		// Prioritize draining. Publish one pending summary per batch, then
		// catch up the remaining due channels as soon as the queue empties.
		if err := p.readDue(ctx, p.now(), 1); err != nil {
			return err
		}
		for _, row := range p.due {
			cold = append(cold, row.ID)
		}
	}
	return p.rebuild(ctx, cold, backlog || replay)
}

func (p *dashboardPass) queueChanges(ctx context.Context, now time.Time, changes map[string][]*dailyChange) error {
	if len(changes) == 0 {
		return nil
	}
	col := p.db.Collection(CollSummary)
	// A concurrent first insert can win a unique-key race. Repeat the
	// idempotent upserts for the affected set, never an increment.
	models := make([]mongo.WriteModel, 0, len(changes))
	for id := range changes {
		models = append(models, mongo.NewUpdateOneModel().SetFilter(bson.M{"_id": id}).SetUpsert(true).SetUpdate(bson.M{
			"$setOnInsert": bson.M{"leaseUntil": epoch, "error": false},
			"$max":         bson.M{"dirtyAt": now}, "$min": bson.M{"nextRefreshAt": now},
		}))
	}
	_, err := col.BulkWrite(ctx, models, options.BulkWrite().SetOrdered(false))
	if isDuplicate(err) {
		_, err = col.BulkWrite(ctx, models, options.BulkWrite().SetOrdered(false))
	}
	return err
}
