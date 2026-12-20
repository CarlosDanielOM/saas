package usage

import (
	"context"
	"errors"
	"maps"
	"slices"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"golang.org/x/sync/errgroup"

	"dimacron/internal/doc"
)

// ReceiptOutcome is aligned with the corresponding queue item.
type ReceiptOutcome struct {
	Result string
	Err    error
}

func (l *Ledger) PersistReceipt(ctx context.Context, receipt QueuedReceipt, tier string) (string, error) {
	out, err := l.PersistReceipts(ctx, receipt.ChannelID, receipt.CustomerID, tier, []QueuedReceipt{receipt})
	if err != nil {
		return "", err
	}
	return out[0].Result, out[0].Err
}

// PersistReceipts serializes one customer's writes in queue order. A group
// error means ownership or a write result is uncertain. Individual rejections
// and failed days leave unrelated items eligible for acknowledgement.
func (l *Ledger) PersistReceipts(ctx context.Context, channelID, customerID, tier string, items []QueuedReceipt) ([]ReceiptOutcome, error) {
	if len(items) == 0 {
		return nil, nil
	}
	return WithLock(ctx, l.Cache, l.Clock, channelID, customerID, func(ctx context.Context) ([]ReceiptOutcome, error) {
		out := make([]ReceiptOutcome, len(items))
		for offset := 0; offset < len(items); offset += receiptBatchSize {
			end := min(offset+receiptBatchSize, len(items))
			if err := l.persistBatch(ctx, channelID, customerID, tier, items[offset:end], out[offset:end], offset == 0); err != nil {
				return nil, err
			}
		}
		return out, nil
	})
}

func pendingInsert(document bson.D, token, date string, now time.Time) bson.D {
	return append(document, bson.E{Key: "aggPending", Value: token}, bson.E{Key: "aggDay", Value: date}, bson.E{Key: "created_at", Value: now})
}

type receiptWrite struct {
	index    int
	date     string
	expiry   time.Time
	document bson.D
}

func receiptFilter(r QueuedReceipt) bson.D {
	return bson.D{{Key: "channelID", Value: r.ChannelID}, {Key: "customerId", Value: r.CustomerID}, {Key: "entryId", Value: r.ID}}
}

func prepareReceipts(channelID, customerID, tier, token string, now time.Time, items []QueuedReceipt, out []ReceiptOutcome) []receiptWrite {
	active := make([]receiptWrite, 0, len(items))
	for i, r := range items {
		if r.ChannelID != channelID || r.CustomerID != customerID {
			out[i].Err = errors.New("receipt belongs to a different customer or channel")
			continue
		}
		document, _, expiry, err := receiptDocument(r, tier)
		if err != nil {
			out[i].Err = err
			continue
		}
		if !expiry.After(now) {
			out[i].Result = Expired
			continue
		}
		at := doc.Time(document, "occurredAt")
		date := at.Format(time.DateOnly)
		active = append(active, receiptWrite{i, date, expiry, pendingInsert(document, token, date, now)})
	}
	return active
}

// A live receipt and a historical event can share an ID but disagree on
// the timestamp. A replay must repair the day of the immutable stored row.
func (l *Ledger) storedDays(ctx context.Context, channelID, customerID string, ids []string) (map[string]time.Time, error) {
	cur, err := l.coll(ReceiptsCollection).Find(ctx, bson.M{"channelID": channelID, "customerId": customerID, "entryId": bson.M{"$in": ids}},
		options.Find().SetProjection(bson.M{"_id": 0, "entryId": 1, "occurredAt": 1}))
	if err != nil {
		return nil, err
	}
	defer cur.Close(ctx)
	days := make(map[string]time.Time, len(ids))
	for cur.Next(ctx) {
		var row struct {
			ID string    `bson:"entryId"`
			At time.Time `bson:"occurredAt"`
		}
		if err := cur.Decode(&row); err != nil {
			return nil, err
		}
		days[row.ID] = utcDayStart(row.At)
	}
	return days, cur.Err()
}

func (l *Ledger) resolveDuplicates(ctx context.Context, channelID, customerID string, items []QueuedReceipt, active []receiptWrite, out []ReceiptOutcome, days map[string]*dayWrite) error {
	first := slices.IndexFunc(active, func(w receiptWrite) bool { return out[w.index].Result == Duplicate })
	if first < 0 {
		return nil
	}
	newDates := make(map[string]string, len(active))
	var ids []string
	for i, w := range active {
		id := items[w.index].ID
		switch out[w.index].Result {
		case Inserted:
			newDates[id] = w.date
		case Duplicate:
			if date, ok := newDates[id]; ok {
				active[i].date = date
			} else {
				ids = append(ids, id)
			}
		}
	}
	if len(ids) == 0 {
		return nil
	}
	stored, err := l.storedDays(ctx, channelID, customerID, ids)
	if err != nil {
		return err
	}
	extra := make(map[string]*dayWrite)
	for i, w := range active {
		if out[w.index].Result != Duplicate {
			continue
		}
		if start, ok := stored[items[w.index].ID]; ok {
			date := start.Format(time.DateOnly)
			active[i].date = date
			// A new date discovered after insertion cannot take a delta.
			// Read its header and pending markers separately below.
			if days[date] == nil {
				days[date] = &dayWrite{start: start}
				extra[date] = days[date]
			}
		}
	}
	if len(extra) > 0 {
		return l.readDays(ctx, channelID, customerID, extra)
	}
	return nil
}

func (l *Ledger) persistBatch(ctx context.Context, channelID, customerID, tier string, items []QueuedReceipt, out []ReceiptOutcome, dirty bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	now, token := l.now(), NewUUID()
	// Resolve the current tier under the lock, in parallel with both day
	// snapshots. Only the expiry calculation needs to wait for the plan.
	reads, readCtx := errgroup.WithContext(ctx)
	if tier == "" {
		reads.Go(func() error {
			current, err := ChannelPlanTier(readCtx, l.DB, channelID)
			tier = current
			return err
		})
	}
	days := make(map[string]*dayWrite)
	for _, r := range items {
		if at, ok := ParseDate(r.OccurredAt); ok {
			date := at.Format(time.DateOnly)
			if days[date] == nil {
				days[date] = &dayWrite{start: utcDayStart(at)}
			}
		}
	}
	if dirty {
		reads.Go(func() error { return l.markDashboardsDirty(readCtx, channelID, customerID) })
	}
	if len(days) > 0 {
		reads.Go(func() error { return l.readDays(readCtx, channelID, customerID, days) })
	}
	if err := reads.Wait(); err != nil {
		return err
	}
	tier = ValidTier(tier)
	active := prepareReceipts(channelID, customerID, tier, token, now, items, out)
	if len(active) == 0 {
		return nil
	}

	coll := l.coll(ReceiptsCollection)
	if err := upsertReceipts(ctx, coll, items, active, out, now); err != nil {
		return err
	}
	if err := l.resolveDuplicates(ctx, channelID, customerID, items, active, out, days); err != nil {
		return err
	}
	var models []mongo.WriteModel
	var indices []int
	for _, w := range active {
		r := items[w.index]
		d := days[w.date]
		switch out[w.index].Result {
		case Inserted:
			d.inserts.add(r, w.expiry)
		case Duplicate:
			if p := enrichmentPipeline(w.document, r.ReceiptSource, now); p != nil {
				models = append(models, mongo.NewUpdateOneModel().SetFilter(receiptFilter(r)).SetUpdate(p))
				indices = append(indices, w.index)
			}
		default:
			continue
		}
		d.indices = append(d.indices, w.index)
	}
	// Enrichment cannot change any field in the daily aggregation. Join it
	// before updating the per-item outcomes for failed days.
	var enrich errgroup.Group
	if len(models) > 0 {
		enrich.Go(func() error { return orderedUpdates(ctx, coll, models, indices, out) })
	}
	type failedDay struct {
		day *dayWrite
		err error
	}
	var failed []failedDay
	for _, date := range slices.Sorted(maps.Keys(days)) {
		d := days[date]
		if len(d.indices) == 0 {
			continue
		}
		if err := l.publishDay(ctx, channelID, customerID, tier, date, d, token, false); err != nil {
			failed = append(failed, failedDay{d, err})
		}
	}
	if err := enrich.Wait(); err != nil {
		return err
	}
	for _, f := range failed {
		for _, i := range f.day.indices {
			out[i] = ReceiptOutcome{Err: f.err}
		}
	}
	return ctx.Err()
}

// An ordered write error identifies a confirmed prefix and one rejected
// item. Never infer success from ambiguous network or write concern errors.
func rejectedItem(err error, size int) (mongo.BulkWriteError, bool) {
	var bulk mongo.BulkWriteException
	if !errors.As(err, &bulk) || bulk.WriteConcernError != nil || len(bulk.WriteErrors) != 1 {
		return mongo.BulkWriteError{}, false
	}
	w := bulk.WriteErrors[0]
	return w, w.Index >= 0 && w.Index < size
}

// Allow MongoDB to keep inserting after independent duplicate-key errors.
// Submit only the first occurrence of an ID here. Route conflicts and later
// occurrences through ordered upserts so the first accepted receipt wins.
func upsertReceipts(ctx context.Context, coll *mongo.Collection, items []QueuedReceipt, active []receiptWrite, out []ReceiptOutcome, now time.Time) error {
	if len(active) == 1 {
		w := active[0]
		res, err := coll.UpdateOne(ctx, receiptFilter(items[w.index]), bson.M{
			"$setOnInsert": w.document, "$set": bson.M{"updated_at": now},
		}, options.UpdateOne().SetUpsert(true))
		if err != nil {
			return err
		}
		out[w.index].Result = Duplicate
		if res.UpsertedCount == 1 {
			out[w.index].Result = Inserted
		}
		return nil
	}
	if len(active) >= 16 {
		seen := make(map[string]bool, len(active))
		docs := make([]any, 0, len(active))
		positions := make([]int, 0, len(active))
		for _, w := range active {
			id := items[w.index].ID
			if seen[id] {
				continue
			}
			seen[id] = true
			docs = append(docs, append(w.document, bson.E{Key: "updated_at", Value: now}))
			positions = append(positions, w.index)
		}
		result, err := coll.InsertMany(ctx, docs, options.InsertMany().SetOrdered(false))
		if err := recordInserts(result, err, positions, out); err != nil {
			return err
		}
		if len(docs) == len(active) && err == nil {
			return nil
		}
	}
	models := make([]mongo.WriteModel, 0)
	var indices []int
	for _, w := range active {
		if out[w.index].Result != "" || out[w.index].Err != nil {
			continue
		}
		model := mongo.NewUpdateOneModel().SetFilter(receiptFilter(items[w.index])).SetUpsert(true).SetUpdate(bson.D{
			{Key: "$setOnInsert", Value: w.document}, {Key: "$set", Value: bson.M{"updated_at": now}},
		})
		models = append(models, model)
		indices = append(indices, w.index)
	}
	return orderedUpdates(ctx, coll, models, indices, out)
}

func recordInserts(res *mongo.InsertManyResult, err error, positions []int, out []ReceiptOutcome) error {
	var bulk mongo.BulkWriteException
	if err != nil && (!errors.As(err, &bulk) || bulk.WriteConcernError != nil || len(bulk.WriteErrors) == 0 || res == nil || len(res.InsertedIDs)+len(bulk.WriteErrors) != len(positions)) {
		return err
	}
	for _, idx := range positions {
		out[idx].Result = Inserted
	}
	for _, failure := range bulk.WriteErrors {
		if failure.Index < 0 || failure.Index >= len(positions) {
			return err
		}
		idx := positions[failure.Index]
		if out[idx].Result != Inserted {
			return err
		}
		out[idx] = ReceiptOutcome{}
		if failure.Code != 11000 {
			out[idx].Err = failure
		}
	}
	return nil
}

func orderedUpdates(ctx context.Context, coll *mongo.Collection, models []mongo.WriteModel, indices []int, out []ReceiptOutcome) error {
	for len(models) > 0 {
		res, err := coll.BulkWrite(ctx, models, options.BulkWrite().SetOrdered(true))
		done, err := recordUpdates(res, err, indices, out)
		if err != nil {
			return err
		}
		models, indices = models[done:], indices[done:]
	}
	return nil
}

// Mongo indexes each suffix from zero. Keep original queue positions even
// when invalid or expired items were omitted before writing.
func recordUpdates(res *mongo.BulkWriteResult, err error, indices []int, out []ReceiptOutcome) (int, error) {
	n, done := len(indices), len(indices)
	if err != nil {
		w, ok := rejectedItem(err, n)
		if !ok || res == nil {
			return 0, err
		}
		n, done = w.Index, w.Index+1
		out[indices[n]] = ReceiptOutcome{Err: w}
	}
	for j, i := range indices[:n] {
		if _, ok := res.UpsertedIDs[int64(j)]; ok {
			out[i].Result = Inserted
		} else {
			out[i].Result = Duplicate
		}
	}
	return done, nil
}
