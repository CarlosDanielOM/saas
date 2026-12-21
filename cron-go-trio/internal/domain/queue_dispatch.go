package domain

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/x/bsonx/bsoncore"
)

const (
	repairRows  = 500
	repairEvery = 5 * time.Second

	scanRows   = 2000 // pending event IDs per index page
	scanPages  = 32   // index pages per pass, more than the queue can hold
	handoffMax = 1000 // events per pass
	idlePages  = 8    // handoffs without progress before waiting for a wake

	// While events are on their way, a scan starts behind the newest one it has
	// seen. Producers can commit a lower ID later, so it still starts over from
	// the beginning this often.
	rotateEvery = 100 * time.Millisecond

	verifiedEvents = 1 << 16
)

// Problems of one stored receipt. They must not hold back any other event, so
// a pass finishes its work before it returns them.
var (
	ErrReceiptConflict = errors.New("domain receipt identity conflict")
	ErrReceiptInvalid  = errors.New("invalid domain receipt")
)

// Isolated tells that a pass did all its work, but left a receipt behind that
// needs an operator.
func Isolated(err error) bool {
	return errors.Is(err, ErrReceiptConflict) || errors.Is(err, ErrReceiptInvalid)
}

// The dispatcher is the sole writer of the archive and the only process
// that admits deliveries. Consumers never need a Mongo write to claim,
// renew, retry or finish. A restart can abandon all of this state.
type dispatchState struct {
	repair              *mongo.Cursor
	repairAt, historyAt time.Time

	// Pending events are visited in ID order. Each full rotation starts over
	// from the beginning, so an event with a late, lower ID gets its turn.
	after, newest bson.ObjectID
	rotatedAt     time.Time
	partial       bool // this rotation started behind the newest event
	todo          []bson.ObjectID
	full          map[string]bool // consumers at their cap in this rotation
	idle          int
	// The whole queue is full: retry then, or as soon as a row leaves.
	resumeAt time.Time

	// Events admitted by this process, until Mongo clears their flag.
	fanouts map[bson.ObjectID]*fanout
	waiting int // deliveries of those that lack a durable receipt
	// Events whose receipts all exist, until the end of the archive write.
	settled []bson.ObjectID

	positions map[string]*position
	verified  map[bson.ObjectID][]string // recipients known to have receipts
}

type fanout struct {
	consumers []string
	waiting   []string // those without a durable receipt
}

func (st *dispatchState) track(a *arrival) {
	if st.fanouts == nil {
		st.fanouts = map[bson.ObjectID]*fanout{}
	}
	st.fanouts[a.e.ID] = &fanout{a.consumers, a.missing}
	st.waiting += len(a.missing)
}

func (st *dispatchState) forget(id bson.ObjectID) {
	if f := st.fanouts[id]; f != nil {
		st.waiting -= len(f.waiting)
		delete(st.fanouts, id)
	}
}

// received notes that Mongo durably holds a receipt for this delivery.
func (st *dispatchState) received(item *queueItem) {
	f := st.fanouts[item.d.EventID]
	if f == nil {
		return
	}
	i := slices.Index(f.waiting, item.consumer)
	if i < 0 {
		return
	}
	f.waiting = slices.Delete(f.waiting, i, i+1)
	st.waiting--
	if len(f.waiting) == 0 {
		st.settled = append(st.settled, item.d.EventID)
	}
}

func (st *dispatchState) verify(id bson.ObjectID, consumers []string) {
	if st.verified == nil {
		st.verified = map[bson.ObjectID][]string{}
	}
	if len(st.verified) < verifiedEvents {
		st.verified[id] = consumers
	}
}

// A dispatch acknowledgement, a wakeup and a request for another pass
// are independent. In particular an archive flush is not a new event.
type DispatchResult struct {
	Acknowledged int
	Wake, More   bool
	Worked       bool          // something changed, even without an acknowledgement
	Again        time.Duration // run a pass after this time, or zero if nothing is due
}

func (p *DispatchResult) again(after time.Duration) {
	if after > 0 && (p.Again == 0 || after < p.Again) {
		p.Again = after
	}
}

// DispatchPass admits new events, archives results and acknowledges complete
// events. An error that is Isolated concerns single receipts only: the pass
// did everything else.
func (s *Store) DispatchPass(ctx context.Context, defs []Definition) (DispatchResult, error) {
	var pass DispatchResult
	st := &s.dispatch
	now := s.env.Clock.Now()
	if err := s.settle(ctx, &pass); err != nil {
		return pass, err
	}
	var bad error
	if !now.Before(st.repairAt) {
		err := s.recoverQueued(ctx, defs, &pass)
		if err != nil && !Isolated(err) {
			return pass, err
		}
		bad = err
		if st.repair == nil {
			st.repairAt = now.Add(repairEvery)
		} else {
			pass.More = true
		}
	}
	err := s.handoff(ctx, defs, &pass)
	if err != nil && !Isolated(err) {
		return pass, err
	}
	bad = errors.Join(bad, err)
	if !now.Before(st.historyAt) {
		soon, err := s.history(ctx, defs, &pass, historyPages)
		if err != nil && !Isolated(err) {
			return pass, err
		}
		bad = errors.Join(bad, err)
		st.historyAt = now.Add(historyEvery)
		if soon {
			st.historyAt = now.Add(time.Second)
		}
	}
	return pass, bad
}

// settle archives results and clears the flags of the events they complete.
// Results share a write. Hoping for half of what is still out keeps the last
// batches of a burst small, and never lets a single event wait for company.
func (s *Store) settle(ctx context.Context, pass *DispatchResult) error {
	n, wait, err := s.archive(ctx, min(archiveBatch, (s.dispatch.waiting+1)/2))
	pass.again(wait)
	pass.More = pass.More || n >= archiveRows
	pass.Worked = pass.Worked || n > 0
	return errors.Join(err, s.acknowledgeSettled(ctx, pass))
}

// acknowledgeSettled includes events that a partly failed archive completed.
func (s *Store) acknowledgeSettled(ctx context.Context, pass *DispatchResult) error {
	st := &s.dispatch
	settled := st.settled
	st.settled = nil
	acked, err := s.acknowledge(ctx, settled)
	pass.Acknowledged += acked
	for _, id := range settled {
		// After a failed or ambiguous write, find out again from the journal.
		if err == nil {
			st.verify(id, st.fanouts[id].consumers)
		}
		st.forget(id)
	}
	return err
}

// acknowledge must only see events whose every receipt is durable.
func (s *Store) acknowledge(ctx context.Context, ids []bson.ObjectID) (int, error) {
	acked := 0
	for batch := range slices.Chunk(ids, handoffMax) {
		res, err := s.journal.UpdateMany(ctx, bson.M{"_id": bson.M{"$in": batch}, "dispatchPending": true},
			bson.M{"$set": bson.M{"dispatchPending": false}}, options.UpdateMany().SetHint(idIndex))
		if err != nil {
			return acked, err
		}
		acked += int(res.ModifiedCount)
	}
	return acked, nil
}

// Stream the existing status index once per repair sweep. A burst can
// continue an open cursor but cannot restart a completed sweep early.
func (s *Store) recoverQueued(ctx context.Context, defs []Definition, pass *DispatchResult) (err error) {
	st := &s.dispatch
	statuses := bson.M{"$in": bson.A{"pending", "retry", "processing"}}
	if st.repair == nil {
		if err = s.recheckFanouts(ctx); err != nil {
			return err
		}
		filter := bson.M{"consumer": bson.M{"$in": consumerIDs(defs)}, "status": statuses}
		st.repair, err = s.mirror.Find(ctx, filter, options.Find().SetHint("status_1").SetBatchSize(repairRows).
			SetProjection(bson.M{"consumer": 1, "eventID": 1, "replayCount": 1}))
		if err != nil {
			return err
		}
	}
	cur := st.repair
	defer func() {
		if err != nil && !Isolated(err) || cur.ID() == 0 && cur.RemainingBatchLength() == 0 {
			_ = cur.Close(ctx)
			st.repair = nil
		}
	}()
	var ids []bson.ObjectID
	var rows []generation
	for len(rows) < repairRows && cur.Next(ctx) {
		r, err := decodeRecord(cur.Current)
		if err != nil {
			return err
		}
		ids = append(ids, r.d.ID)
		rows = append(rows, generation{deliveryField(r.consumer, r.d.EventID), r.replay})
	}
	if err = cur.Err(); err != nil {
		return err
	}
	gaps, err := s.queue.missing(ctx, rows)
	if err != nil || len(gaps) == 0 {
		return err
	}
	lost := make([]bson.ObjectID, len(gaps))
	for i, gap := range gaps {
		lost[i] = ids[gap]
	}
	// Re-check status because this page can span multiple dispatch passes.
	full, err := s.mirror.Find(ctx, bson.M{"_id": bson.M{"$in": lost}, "status": statuses}, options.Find().SetHint(idIndex).SetLimit(int64(len(lost))))
	if err != nil {
		return err
	}
	defer full.Close(ctx)
	var items []*queueItem
	invalid := false
	for full.Next(ctx) {
		if item, err := newQueueItem(slices.Clone(full.Current)); err == nil {
			items = append(items, item)
		} else {
			invalid = true
		}
	}
	if err = full.Err(); err != nil {
		return err
	}
	reply, err := s.queue.enqueue(ctx, items, true)
	pass.admitted(reply)
	if err == nil && invalid {
		err = ErrReceiptInvalid
	}
	return err
}

func (p *DispatchResult) admitted(reply enqueued) {
	p.Wake = p.Wake || reply.added > 0
	p.Worked = p.Worked || reply.added > 0
}

func consumerIDs(defs []Definition) []string {
	ids := make([]string, len(defs))
	for i, d := range defs {
		ids[i] = d.ID
	}
	return ids
}

// Valkey can lose rows that this process admitted. Forget such events, so
// the scan finds their flags again and restores what Mongo still misses.
func (s *Store) recheckFanouts(ctx context.Context) error {
	st := &s.dispatch
	var ids []bson.ObjectID
	var rows []generation
	for id, f := range st.fanouts {
		for _, consumer := range f.waiting {
			ids = append(ids, id)
			rows = append(rows, generation{field: deliveryField(consumer, id)})
		}
	}
	lost, err := s.queue.missing(ctx, rows)
	for _, i := range lost {
		st.forget(ids[i])
	}
	return err
}

// arrival is a journal event on its way to its consumers. Only the header
// fields that a delivery row needs are set.
type arrival struct {
	e         Event
	pending   bool // still flagged in the journal
	consumers []string
	missing   []string // no durable receipt yet
	conflict  bool
	refused   bool // left out by a queue cap
}

func decodeArrival(raw bson.Raw) (*arrival, error) {
	a := new(arrival)
	err := eachElement(raw, func(key []byte, v bsoncore.Value) error {
		switch string(key) {
		case "_id":
			id, _ := v.ObjectIDOK()
			a.e.ID = id
		case "eventKey":
			a.e.EventKey, _ = v.StringValueOK()
		case "topic":
			a.e.Topic, _ = v.StringValueOK()
		case "expiresAt":
			if ms, ok := v.DateTimeOK(); ok {
				a.e.ExpiresAt = bson.DateTime(ms).Time().UTC()
			}
		case "dispatchPending":
			a.pending, _ = v.BooleanOK()
		}
		return nil
	})
	return a, err
}

// nextPending returns flagged events that aren't already on their way.
func (s *Store) nextPending(ctx context.Context, limit int) ([]bson.ObjectID, error) {
	st := &s.dispatch
	for page := 0; len(st.todo) == 0 && page < scanPages; page++ {
		if st.after.IsZero() {
			st.full = nil
			now := s.env.Clock.Now()
			if st.partial = len(st.fanouts) > 0 && now.Sub(st.rotatedAt) < rotateEvery; st.partial {
				st.after = st.newest
			} else {
				st.rotatedAt = now
			}
		}
		filter := bson.M{"dispatchPending": true}
		if !st.after.IsZero() {
			filter["_id"] = bson.M{"$gt": st.after}
		}
		ids, err := s.journalIDs(ctx, filter, pendingIndex, scanRows)
		if err != nil {
			return nil, err
		}
		st.after = bson.NilObjectID
		for _, id := range ids {
			if st.fanouts[id] == nil {
				st.todo = append(st.todo, id)
			}
		}
		if len(ids) > 0 {
			st.newest = later(st.newest, ids[len(ids)-1])
		}
		if len(ids) < scanRows {
			break
		}
		st.after = ids[len(ids)-1]
	}
	n := min(limit, len(st.todo))
	ids := st.todo[:n:n]
	st.todo = st.todo[n:]
	return ids, nil
}

// Keep dispatchPending until every recipient has a recoverable snapshot.
// Late lower IDs, blocked consumers and conflicting receipts only delay
// themselves: the flag stays, and the rotation moves on.
func (s *Store) handoff(ctx context.Context, defs []Definition, pass *DispatchResult) (err error) {
	st := &s.dispatch
	now := s.env.Clock.Now()
	if now.Before(st.resumeAt) {
		return nil
	}
	defer func() {
		if err != nil && !Isolated(err) {
			st.todo, st.after = nil, bson.NilObjectID
		}
	}()
	// Start a burst with a small page so that the consumers can begin.
	limit := s.Batch
	if len(st.fanouts) > 0 {
		limit = 10 * s.Batch
	} else if len(st.todo) > 0 {
		// Continue the page in bounded steps when the queue just freed
		// space, even if a quick drain already finished the first batch.
		limit = 2 * s.Batch
	}
	ids, err := s.nextPending(ctx, min(limit, handoffMax))
	if err != nil {
		return err
	}
	arrivals, err := s.route(ctx, defs, ids)
	if err != nil {
		return err
	}
	if err = s.findMissing(ctx, arrivals); err != nil {
		return err
	}
	reply, err := s.admit(ctx, arrivals)
	pass.admitted(reply)
	if err != nil {
		return err
	}
	var done, refused []bson.ObjectID
	conflict := false
	for _, a := range arrivals {
		switch {
		case a.conflict:
			conflict = true // the flag stays, but the other consumers are served
		case len(a.missing) == 0:
			done = append(done, a.e.ID)
		case a.refused:
			refused = append(refused, a.e.ID)
		default:
			st.track(a)
		}
	}
	acked, err := s.acknowledge(ctx, done)
	pass.Acknowledged += acked
	if err != nil {
		return err
	}
	for _, a := range arrivals {
		if !a.conflict && len(a.missing) == 0 {
			st.verify(a.e.ID, a.consumers)
		}
	}
	if conflict {
		err = ErrReceiptConflict
	}
	if reply.total >= queueRows && len(refused) > 0 {
		// No event can enter. Keep our place until something leaves.
		st.todo = append(refused, st.todo...)
		st.resumeAt = now.Add(repairEvery)
		return err
	}
	st.idle++
	if reply.added+acked > 0 {
		st.idle = 0
	}
	if len(st.todo) > 0 || !st.after.IsZero() {
		if st.idle < idlePages {
			pass.More = true
		} else {
			st.idle = 0
		}
	} else {
		st.idle = 0
		if st.partial { // look once more for late, lower IDs
			pass.again(max(time.Millisecond, st.rotatedAt.Add(rotateEvery).Sub(now)))
		}
	}
	return err
}

// route finds the consumers of each event that is still pending.
func (s *Store) route(ctx context.Context, defs []Definition, ids []bson.ObjectID) ([]*arrival, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	r := newRouter(defs)
	cur, err := s.journal.Find(ctx, bson.M{"_id": bson.M{"$in": ids}, "dispatchPending": true},
		options.Find().SetHint(idIndex).SetProjection(r.fields).SetLimit(int64(len(ids))).SetBatchSize(int32(len(ids))))
	if err != nil {
		return nil, err
	}
	defer cur.Close(ctx)
	arrivals := make([]*arrival, 0, len(ids))
	unsure := make([][]bson.ObjectID, len(defs))
	for cur.Next(ctx) {
		a, err := decodeArrival(cur.Current)
		if err != nil {
			return nil, err
		}
		arrivals = append(arrivals, a)
		for i, d := range defs {
			switch r.route(i, cur.Current) {
			case yes:
				a.consumers = append(a.consumers, d.ID)
			case ask:
				unsure[i] = append(unsure[i], a.e.ID)
			}
		}
	}
	if err = cur.Err(); err != nil {
		return nil, err
	}
	slices.SortFunc(arrivals, func(a, b *arrival) int { return bytes.Compare(a.e.ID[:], b.e.ID[:]) })
	for i, events := range unsure {
		for batch := range slices.Chunk(events, s.Batch) {
			refs, err := s.ids(ctx, defs[i].admission(bson.M{"$in": batch}))
			if err != nil {
				return nil, err
			}
			for _, ref := range refs {
				if n, ok := slices.BinarySearchFunc(arrivals, ref.ID, func(a *arrival, id bson.ObjectID) int { return bytes.Compare(a.e.ID[:], id[:]) }); ok {
					arrivals[n].consumers = append(arrivals[n].consumers, defs[i].ID)
				}
			}
		}
	}
	return arrivals, nil
}

// findMissing sets which recipients still lack a durable receipt.
func (s *Store) findMissing(ctx context.Context, arrivals []*arrival) error {
	var keys []receiptKey
	for _, a := range arrivals {
		for _, consumer := range a.consumers {
			keys = append(keys, receiptKey{consumer, a.e.EventKey})
		}
	}
	saved, err := s.receipts(ctx, keys)
	if err != nil {
		return err
	}
	for _, a := range arrivals {
		for _, consumer := range a.consumers {
			r := saved[receiptKey{consumer, a.e.EventKey}]
			if r == nil {
				a.missing = append(a.missing, consumer)
			} else if r.d.EventID != a.e.ID {
				a.conflict = true
			}
		}
	}
	return nil
}

// admit queues a row for every missing receipt. Rows that are already queued
// stay as they are, so repeating this after a failure is safe.
func (s *Store) admit(ctx context.Context, arrivals []*arrival) (enqueued, error) {
	st := &s.dispatch
	now := s.env.Clock.Now()
	var items []*queueItem
	var owners []*arrival
	for _, a := range arrivals {
		for _, consumer := range a.missing {
			if st.full[consumer] {
				a.refused = true
				continue
			}
			items, owners = append(items, newDelivery(consumer, &a.e, now)), append(owners, a)
		}
	}
	reply, err := s.queue.enqueue(ctx, items, false)
	for _, i := range reply.rejected {
		owners[i].refused = true
		if reply.total >= queueRows {
			continue // no consumer's fault, and over once any row leaves
		}
		if st.full == nil {
			st.full = map[string]bool{}
		}
		st.full[items[i].consumer] = true
	}
	return reply, err
}

// FlushQueued runs after all children stop. Persist the last snapshots for
// admin readers, --once and a graceful rollback to the legacy worker.
func (s *Store) FlushQueued(ctx context.Context, defs []Definition) error {
	st := &s.dispatch
	if st.repair != nil {
		_ = st.repair.Close(ctx)
		st.repair = nil
	}
	var pass DispatchResult
	for page := 0; ; page++ {
		items, err := s.queue.allDirty(ctx, archiveRows)
		if err == nil {
			err = s.publish(ctx, items)
		}
		if err = errors.Join(err, s.acknowledgeSettled(ctx, &pass)); err != nil {
			return err
		}
		if len(items) == 0 {
			break
		}
		if page == flushPages {
			return errors.New("domain receipts keep changing during the final archive")
		}
	}
	// Events from an earlier process can be complete as well. Don't admit any.
	st.todo, st.after, st.rotatedAt = nil, bson.NilObjectID, time.Time{}
	for more := true; more; more = len(st.todo) > 0 || !st.after.IsZero() {
		if err := s.acknowledgeComplete(ctx, defs); err != nil {
			return err
		}
	}
	_, err := s.history(ctx, defs, nil, flushPages)
	return err
}

func (s *Store) acknowledgeComplete(ctx context.Context, defs []Definition) error {
	ids, err := s.nextPending(ctx, handoffMax)
	if err != nil {
		return err
	}
	arrivals, err := s.route(ctx, defs, ids)
	if err != nil {
		return err
	}
	if err = s.findMissing(ctx, arrivals); err != nil {
		return err
	}
	var done []bson.ObjectID
	for _, a := range arrivals {
		if !a.conflict && len(a.missing) == 0 {
			done = append(done, a.e.ID)
		}
	}
	_, err = s.acknowledge(ctx, done)
	return err
}
