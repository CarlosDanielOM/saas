package activity

import (
	"context"
	"errors"
	"slices"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"golang.org/x/sync/errgroup"
)

const (
	// Aim for about burstChunk models per unordered bulk, with at most
	// burstWorkers commands in flight at a time.
	burstChunk   = 80
	burstWorkers = 8
	// The warm write ends long before the lease could expire.
	warmDeadline = 15 * time.Second
)

var errReceiptVanished = errors.New("distinct receipt disappeared during projection")

// warmBulk claims, projects and acknowledges a small batch in one ordered
// client bulk write. A receipt the worker has not seen persisted is
// predicted new and inserted: a duplicate stops the bulk before any chart.
//
//	0          claim: upsert on the singleton, so a changed checkpoint fails as a duplicate
//	1..        receipt inserts, then actor inserts or guarded aggregate upserts
//	barrier    upsert matching our owner, sequence and lease, the same way
//	barrier+1  acknowledge the source rows
//	barrier+2  clear the batch and release the lease, verified by its match
func (s *streamPass) warmBulk(ctx context.Context, b *batch) error {
	at := Millis(s.env.Clock.Now())
	db := s.db.Name()
	write := func(coll string, model mongo.ClientWriteModel) mongo.ClientBulkWrite {
		return mongo.ClientBulkWrite{Database: db, Collection: coll, Model: model}
	}
	writes := make([]mongo.ClientBulkWrite, 0, len(b.plan.receipts)+len(b.plan.changes)+4)
	writes = append(writes, write(CollState, mongo.NewClientUpdateOneModel().SetFilter(bson.D{
		{Key: "_id", Value: ProjectorStateID}, {Key: "seq", Value: Num(s.lastSeq)},
		{Key: "leaseUntil", Value: bson.D{{Key: "$lte", Value: s.now}}},
		{Key: "active.ids.0", Value: bson.D{{Key: "$exists", Value: false}}},
	}).SetUpdate(bson.D{{Key: "$set", Value: bson.D{
		{Key: "owner", Value: s.owner}, {Key: "leaseUntil", Value: at.Add(projectionLease)},
		{Key: "active", Value: bson.D{{Key: "seq", Value: Num(b.seq)}, {Key: "ids", Value: b.ids}}}, {Key: "seq", Value: Num(b.seq)},
	}}}).SetUpsert(true)))
	chatters := map[*change]float64{}
	var predicted []*receipt
	for _, r := range b.plan.receipts {
		if expiry, ok := s.receipts.known(r.id, s.now); ok {
			r.persisted = expiry // settle keeps it in the newest generation
			continue
		}
		predicted = append(predicted, r)
		chatters[r.chart]++
		writes = append(writes, write(CollAggregates, mongo.NewClientInsertOneModel().SetDocument(r.document(b.seq))))
	}
	for _, c := range b.plan.changes {
		_, known := s.recent.known(c.id, s.now)
		if !known && c.key.scope == "actor" {
			writes = append(writes, write(CollAggregates, mongo.NewClientInsertOneModel().SetDocument(c.document(b.seq, at, 0))))
			continue
		}
		writes = append(writes, write(CollAggregates, mongo.NewClientUpdateOneModel().SetFilter(c.guard(b.seq)).
			SetUpdate(c.update(b.seq, at, chatters[c])).SetUpsert(true)))
	}
	barrier := len(writes)
	writes = append(writes, s.closing(b)...)
	bulkCtx, cancel := withMax(ctx, warmDeadline)
	defer cancel()
	s.claimed = true
	// Every operation matches at most one document, except the acknowledgement
	// whose _id list is bounded by the batch. The full count proves the owner
	// barrier and final clear both matched, without returning one result per item.
	res, err := s.db.Client().BulkWrite(bulkCtx, writes, options.ClientBulkWrite().SetOrdered(true))
	index, duplicate := duplicateAt(err)
	switch {
	case err == nil:
		if !completeWarmWrite(res, len(writes), len(b.ids)) {
			return errTimelineLease
		}
		for _, r := range predicted {
			r.counted, r.persisted = true, r.expiresAt
		}
		return nil
	case duplicate && index == 0:
		return errClaimConflict // nothing was written
	case duplicate && index > 0 && index < barrier:
		// The claim and some projection writes are persisted, the source is not
		// acknowledged. Finish under the lease through the authoritative path.
		// Re-read this batch, retaining confirmed entries from earlier batches.
		// A failed recovery still invalidates both caches in Pass.
		s.warm = false
		return s.finish(ctx, b)
	case duplicate && index == barrier:
		return errTimelineLease
	}
	return err
}

func completeWarmWrite(res *mongo.ClientBulkWriteResult, ops, rows int) bool {
	return res != nil && res.Acknowledged && res.MatchedCount+res.UpsertedCount+res.InsertedCount == int64(ops-1+rows)
}

// warmClaim persists a large batch's membership under an unchanged checkpoint.
func (s *streamPass) warmClaim(ctx context.Context, b *batch) error {
	s.claimed = true
	res, err := s.db.Collection(CollState).UpdateOne(ctx, bson.D{
		{Key: "_id", Value: ProjectorStateID}, {Key: "seq", Value: Num(s.lastSeq)},
		{Key: "leaseUntil", Value: bson.D{{Key: "$lte", Value: s.now}}},
		{Key: "active.ids.0", Value: bson.D{{Key: "$exists", Value: false}}},
	}, bson.D{{Key: "$set", Value: bson.D{
		{Key: "owner", Value: s.owner}, {Key: "leaseUntil", Value: Millis(s.env.Clock.Now()).Add(projectionLease)},
		{Key: "active", Value: bson.D{{Key: "seq", Value: Num(b.seq)}, {Key: "ids", Value: b.ids}}}, {Key: "seq", Value: Num(b.seq)},
	}}})
	if err != nil {
		return err
	}
	if res.MatchedCount == 0 {
		return errClaimConflict
	}
	return nil
}

func (s *streamPass) clearModel(seq float64) *mongo.ClientUpdateOneModel {
	return mongo.NewClientUpdateOneModel().SetFilter(bson.D{
		{Key: "_id", Value: ProjectorStateID}, {Key: "owner", Value: s.owner}, {Key: "active.seq", Value: Num(seq)},
	}).SetUpdate(bson.D{{Key: "$unset", Value: bson.D{{Key: "active", Value: ""}}},
		{Key: "$set", Value: bson.D{{Key: "updatedAt", Value: Millis(s.env.Clock.Now())}, {Key: "leaseUntil", Value: epoch}}}})
}

// A plain zero-match update would let an ordered bulk continue. Upserting
// against the singleton turns a failed ownership check into a duplicate-key
// error that stops the operation before acknowledging any rows.
func (s *streamPass) acknowledge(seq float64, ids []string) []mongo.ClientBulkWrite {
	barrier := mongo.NewClientUpdateOneModel().SetFilter(bson.D{
		{Key: "_id", Value: ProjectorStateID}, {Key: "owner", Value: s.owner}, {Key: "active.seq", Value: Num(seq)},
		{Key: "leaseUntil", Value: bson.D{{Key: "$gt", Value: Millis(s.env.Clock.Now())}}},
	}).SetUpdate(bson.D{{Key: "$setOnInsert", Value: bson.D{{Key: "leaseUntil", Value: epoch}}}}).SetUpsert(true)
	update := bson.D{{Key: "$set", Value: bson.D{{Key: "processed", Value: true}}}}
	var ack mongo.ClientWriteModel
	if len(ids) == 1 {
		ack = mongo.NewClientUpdateOneModel().SetFilter(bson.D{{Key: "_id", Value: ids[0]}}).SetUpdate(update)
	} else {
		ack = mongo.NewClientUpdateManyModel().SetFilter(bson.D{{Key: "_id", Value: bson.D{{Key: "$in", Value: ids}}}}).SetUpdate(update)
	}
	return []mongo.ClientBulkWrite{
		{Database: s.db.Name(), Collection: CollState, Model: barrier},
		{Database: s.db.Name(), Collection: CollActivity, Model: ack},
	}
}

func (s *streamPass) closing(b *batch) []mongo.ClientBulkWrite {
	return append(s.acknowledge(b.seq, b.ids), mongo.ClientBulkWrite{Database: s.db.Name(), Collection: CollState, Model: s.clearModel(b.seq)})
}

// finish is the one authoritative path for an owned batch: cold passes,
// replays, bursts and warm conflicts. A cold projector reads the stored rows.
// A warm projector uses hints to choose inserts or guarded updates,
// so partial writes from any earlier attempt of this sequence are harmless.
// Charts that depend on a new receipt wait until every receipt is settled
// and are written once. Ownership is checked before each write stage, and
// the closing barrier fences the acknowledgement.
func (s *streamPass) finish(ctx context.Context, b *batch) error {
	states := s.db.Collection(CollState)
	heartbeat := NewLease(ctx, s.env, heartbeatEvery, func(c context.Context) (bool, error) {
		r, err := states.UpdateOne(c, s.owned(), bson.D{{Key: "$set", Value: bson.D{{Key: "leaseUntil", Value: Millis(s.env.Clock.Now()).Add(projectionLease)}}}})
		return err == nil && r.MatchedCount > 0, err
	})
	defer heartbeat.Stop()
	// The heartbeat flag alone can miss a takeover.
	ensure := func() error {
		if heartbeat.Lost() {
			return errTimelineLease
		}
		ok, err := Exists(ctx, states, bson.D{{Key: "_id", Value: ProjectorStateID}, {Key: "owner", Value: s.owner}, {Key: "active.seq", Value: Num(b.seq)},
			{Key: "leaseUntil", Value: bson.D{{Key: "$gt", Value: Millis(s.env.Clock.Now())}}}}, 0)
		if err != nil {
			return err
		}
		if !ok || heartbeat.Lost() {
			return errTimelineLease
		}
		return nil
	}
	if err := ensure(); err != nil {
		return err
	}
	stored, err := s.existing(ctx, b)
	if err != nil {
		return err
	}
	chatters := map[*change]float64{}
	var fresh []*receipt
	waiting := map[*change]bool{}
	for _, r := range b.plan.receipts {
		r.counted, r.persisted = false, time.Time{}
		if st, ok := stored[r.id]; ok {
			r.counted, r.persisted = st.created(b.seq), st.ExpiresAt
			if r.counted {
				chatters[r.chart]++
			}
			continue
		}
		fresh = append(fresh, r)
		waiting[r.chart] = true
	}
	var ready, held []*change
	for _, c := range b.plan.changes {
		if waiting[c] {
			held = append(held, c)
		} else {
			ready = append(ready, c)
		}
	}
	at := Millis(s.env.Clock.Now())
	var stage errgroup.Group
	stage.Go(func() error { return s.insertReceipts(ctx, b.seq, fresh) })
	stage.Go(func() error { return s.writeChanges(ctx, b.seq, at, ready, stored, chatters) })
	if err := stage.Wait(); err != nil {
		return err
	}
	for _, r := range fresh {
		if r.counted {
			chatters[r.chart]++
		}
	}
	if len(held) > 0 {
		if err := ensure(); err != nil {
			return err
		}
		if err := s.writeChanges(ctx, b.seq, at, held, stored, chatters); err != nil {
			return err
		}
	}
	// A late renewal must never re-arm the lease after the release below.
	heartbeat.Stop()
	if heartbeat.Lost() {
		return errTimelineLease
	}
	ctx, cancel := context.WithTimeout(ctx, warmDeadline)
	defer cancel()
	if len(b.ids) >= 64 {
		// Each subset checks the same immutable ownership token before its ACK.
		// Keep the entire batch in the checkpoint until every subset succeeds.
		var acks errgroup.Group
		for ids := range slices.Chunk(b.ids, (len(b.ids)+3)/4) {
			acks.Go(func() error {
				ops := s.acknowledge(b.seq, ids)
				res, err := s.db.Client().BulkWrite(ctx, ops, options.ClientBulkWrite().SetOrdered(true).SetVerboseResults(true))
				if err != nil {
					return err
				}
				if !matched(res, 0) {
					return errTimelineLease
				}
				return nil
			})
		}
		if err := acks.Wait(); err != nil {
			return err
		}
		clear := s.clearModel(b.seq)
		done, err := states.UpdateOne(ctx, clear.Filter, clear.Update)
		if err != nil {
			return err
		}
		if done.MatchedCount != 1 {
			return errTimelineLease
		}
		return nil
	}
	res, err := s.db.Client().BulkWrite(ctx, s.closing(b), options.ClientBulkWrite().SetOrdered(true).SetVerboseResults(true))
	if index, duplicate := duplicateAt(err); duplicate && index == 0 {
		return errTimelineLease
	}
	if err != nil {
		return err
	}
	if !matched(res, 0) || !matched(res, 2) {
		return errTimelineLease
	}
	return nil
}

// A fresh claim on a confirmed sequence can try inserts without a preliminary
// read. Unseen keys still resolve duplicates in Mongo. After a restart or
// partial write, read the exact receipt sequences before computing charts.
func (s *streamPass) existing(ctx context.Context, b *batch) (map[string]storedAggregate, error) {
	if s.warm {
		found := make(map[string]storedAggregate)
		for _, r := range b.plan.receipts {
			if expiry, ok := s.receipts.known(r.id, s.now); ok {
				found[r.id] = storedAggregate{ExpiresAt: expiry}
			}
		}
		for _, c := range b.plan.changes {
			if _, ok := s.recent.known(c.id, s.now); ok {
				found[c.id] = storedAggregate{}
			}
		}
		return found, nil
	}
	ids := make([]string, 0, len(b.plan.receipts)+len(b.plan.changes))
	for _, r := range b.plan.receipts {
		ids = append(ids, r.id)
	}
	for _, c := range b.plan.changes {
		ids = append(ids, c.id)
	}
	return s.read(ctx, ids)
}

// insertReceipts settles each fresh receipt. One that already exists was
// inserted by another attempt or an earlier sequence: its stored firstSeq says which.
func (s *streamPass) insertReceipts(ctx context.Context, seq float64, fresh []*receipt) error {
	if len(fresh) == 0 {
		return nil
	}
	models := make([]mongo.WriteModel, len(fresh))
	for i, r := range fresh {
		models[i] = mongo.NewInsertOneModel().SetDocument(r.document(seq))
	}
	dups, err := s.bulk(ctx, models)
	if err != nil {
		return err
	}
	taken := make(map[int]bool, len(dups))
	ids := make([]string, 0, len(dups))
	for _, i := range dups {
		taken[i] = true
		ids = append(ids, fresh[i].id)
	}
	for i, r := range fresh {
		if !taken[i] {
			r.counted, r.persisted = true, r.expiresAt
		}
	}
	if len(ids) == 0 {
		return nil
	}
	stored, err := s.read(ctx, ids)
	if err != nil {
		return err
	}
	for _, i := range dups {
		r := fresh[i]
		st, ok := stored[r.id]
		if !ok {
			return errReceiptVanished
		}
		r.counted, r.persisted = st.created(seq), st.ExpiresAt
	}
	return nil
}

// writeChanges inserts aggregates that did not exist and applies the guarded
// upsert to the others, including any another writer created meanwhile. A
// duplicate on the guarded upsert means this or a newer sequence applied it.
func (s *streamPass) writeChanges(ctx context.Context, seq float64, at time.Time, changes []*change, stored map[string]storedAggregate, chatters map[*change]float64) error {
	var inserts, updates []*change
	for _, c := range changes {
		if _, ok := stored[c.id]; ok {
			updates = append(updates, c)
		} else {
			inserts = append(inserts, c)
		}
	}
	models := make([]mongo.WriteModel, len(inserts))
	for i, c := range inserts {
		models[i] = mongo.NewInsertOneModel().SetDocument(c.document(seq, at, chatters[c]))
	}
	dups, err := s.bulk(ctx, models)
	if err != nil {
		return err
	}
	for _, i := range dups {
		updates = append(updates, inserts[i])
	}
	models = make([]mongo.WriteModel, len(updates))
	for i, c := range updates {
		models[i] = mongo.NewUpdateOneModel().SetFilter(c.guard(seq)).SetUpdate(c.update(seq, at, chatters[c])).SetUpsert(true)
	}
	_, err = s.bulk(ctx, models)
	return err
}

// bulk runs unordered aggregate writes in bounded parallel chunks. It returns
// the input positions that failed only as duplicate keys; any other failure
// is an error.
func (s *streamPass) bulk(ctx context.Context, models []mongo.WriteModel) ([]int, error) {
	n := len(models)
	if n == 0 {
		return nil, nil
	}
	aggregates := s.db.Collection(CollAggregates)
	parts := min(burstWorkers, (n+burstChunk-1)/burstChunk)
	size := (n + parts - 1) / parts
	found := make([][]int, parts)
	var group errgroup.Group
	for part := range parts {
		lo, hi := part*size, min(n, (part+1)*size)
		if lo >= hi {
			continue
		}
		group.Go(func() error {
			s.slots <- struct{}{}
			defer func() { <-s.slots }()
			_, err := aggregates.BulkWrite(ctx, models[lo:hi], options.BulkWrite().SetOrdered(false))
			dups, err := duplicates(err)
			for _, i := range dups {
				if i < 0 || i >= hi-lo {
					return errors.New("invalid duplicate position in stream bulk result")
				}
				found[part] = append(found[part], lo+i)
			}
			return err
		})
	}
	err := group.Wait()
	var out []int
	for _, d := range found {
		out = append(out, d...)
	}
	return out, err
}

// duplicates accepts only a bulk failure made entirely of duplicate keys
// with no write concern error, and returns their positions.
func duplicates(err error) ([]int, error) {
	if err == nil {
		return nil, nil
	}
	var bulk mongo.BulkWriteException
	if !errors.As(err, &bulk) || bulk.WriteConcernError != nil || len(bulk.WriteErrors) == 0 {
		return nil, err
	}
	out := make([]int, len(bulk.WriteErrors))
	for i, e := range bulk.WriteErrors {
		if e.Code != 11000 {
			return nil, err
		}
		out[i] = e.Index
	}
	return out, nil
}

// duplicateAt reports the operation of an ordered client bulk write that
// failed as a duplicate key, but only when that is its whole outcome: one
// write error, no command error and no write concern error.
func duplicateAt(err error) (int, bool) {
	var bulk mongo.ClientBulkWriteException
	if err == nil || !errors.As(err, &bulk) || bulk.WriteError != nil || len(bulk.WriteConcernErrors) > 0 || len(bulk.WriteErrors) != 1 {
		return 0, false
	}
	for index, e := range bulk.WriteErrors {
		return index, e.Code == 11000
	}
	return 0, false
}

func matched(res *mongo.ClientBulkWriteResult, index int) bool {
	if res == nil {
		return false
	}
	r, ok := res.UpdateResults[index]
	return ok && r.MatchedCount == 1
}

type storedAggregate struct {
	ID        string    `bson:"_id"`
	FirstSeq  *float64  `bson:"firstSeq"`
	ExpiresAt time.Time `bson:"expiresAt"`
}

func (a storedAggregate) created(seq float64) bool { return a.FirstSeq != nil && *a.FirstSeq == seq }

// read returns which of these aggregates exist, with a receipt's firstSeq and expiry.
func (s *streamPass) read(ctx context.Context, ids []string) (map[string]storedAggregate, error) {
	out := make(map[string]storedAggregate, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	cursor, err := s.db.Collection(CollAggregates).Find(ctx, bson.D{{Key: "_id", Value: bson.D{{Key: "$in", Value: ids}}}},
		options.Find().SetProjection(bson.D{{Key: "firstSeq", Value: 1}, {Key: "expiresAt", Value: 1}}).SetBatchSize(int32(min(len(ids), 100000))))
	if err != nil {
		return nil, err
	}
	var rows []storedAggregate
	if err := cursor.All(ctx, &rows); err != nil {
		return nil, err
	}
	for _, row := range rows {
		out[row.ID] = row
	}
	return out, nil
}
