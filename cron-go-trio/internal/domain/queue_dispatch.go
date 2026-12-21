package domain

import (
	"bytes"
	"context"
	"errors"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// The dispatcher is the sole writer of the archive and the only process
// that admits deliveries. Consumers never need a Mongo write to claim,
// renew, retry or finish. A restart can abandon all in-memory cursors.
type dispatchState struct {
	repair              *mongo.Cursor
	repairAt, historyAt time.Time
	checkpoint          map[string]bson.ObjectID
	after               bson.ObjectID
	routes              map[bson.ObjectID][]string
}

// A dispatch acknowledgement, a wakeup and a request for another pass
// are independent. In particular an archive flush is not a new event.
type DispatchResult struct {
	Acknowledged int
	Wake, More   bool
}

func (s *Store) DispatchPass(ctx context.Context, defs []Definition) (DispatchResult, error) {
	var pass DispatchResult
	n, err := s.archive(ctx)
	if err != nil {
		return pass, err
	}
	pass.More = n == queueBatch
	now := s.env.Clock.Now()
	if !now.Before(s.dispatch.repairAt) {
		if err = s.recoverQueued(ctx, defs, &pass); err != nil {
			return pass, err
		}
		if s.dispatch.repair == nil {
			s.dispatch.repairAt = now.Add(5 * time.Second)
		} else {
			pass.More = true
		}
	}
	if err = s.handoff(ctx, defs, &pass); err != nil {
		return pass, err
	}
	if !now.Before(s.dispatch.historyAt) {
		if err = s.history(ctx, defs, &pass); err != nil {
			return pass, err
		}
		s.dispatch.historyAt = now.Add(15 * time.Second)
	}
	return pass, nil
}

// Stream the existing status index once per repair sweep. A burst can
// continue an open cursor but cannot restart a completed sweep early.
func (s *Store) recoverQueued(ctx context.Context, defs []Definition, pass *DispatchResult) (err error) {
	statuses := bson.M{"$in": bson.A{"pending", "retry", "processing"}}
	if s.dispatch.repair == nil {
		ids := make([]string, len(defs))
		for i, d := range defs {
			ids[i] = d.ID
		}
		filter := bson.M{"consumer": bson.M{"$in": ids}, "status": statuses}
		s.dispatch.repair, err = s.mirror.Find(ctx, filter, options.Find().SetHint("status_1").SetBatchSize(queueBatch).
			SetProjection(bson.M{"consumer": 1, "eventID": 1, "replayCount": 1}))
		if err != nil {
			return err
		}
	}
	cur := s.dispatch.repair
	defer func() {
		if err != nil || cur.ID() == 0 && cur.RemainingBatchLength() == 0 {
			_ = cur.Close(ctx)
			s.dispatch.repair = nil
		}
	}()
	var rows []bson.M
	for len(rows) < queueBatch && cur.Next(ctx) {
		var r bson.M
		if err = cur.Decode(&r); err != nil {
			return err
		}
		rows = append(rows, r)
	}
	if err = cur.Err(); err != nil {
		return err
	}
	ids, err := s.queue.missing(ctx, rows)
	if err != nil || len(ids) == 0 {
		return err
	}
	// Re-check status because this page can span multiple dispatch passes.
	full, err := s.mirror.Find(ctx, bson.M{"_id": bson.M{"$in": ids}, "status": statuses})
	if err != nil {
		return err
	}
	var docs []bson.M
	if err = full.All(ctx, &docs); err != nil {
		return err
	}
	added, err := s.queue.enqueue(ctx, docs, true)
	pass.Wake = added > 0
	return err
}

func eventFields() bson.M {
	return bson.M{"eventKey": 1, "topic": 1, "schemaVersion": 1, "occurredAt": 1, "journaledAt": 1, "expiresAt": 1}
}

type admission struct {
	consumer string
	e        *Event
}

// Keep dispatchPending until every recipient has a recoverable snapshot.
// Cache one batch of immutable journal routes so confirmation need not run
// the whole consumer registry again. The cache is disposable on restart.
func (s *Store) handoff(ctx context.Context, defs []Definition, pass *DispatchResult) error {
	filter := bson.M{"dispatchPending": true}
	if !s.dispatch.after.IsZero() {
		filter["_id"] = bson.M{"$gt": s.dispatch.after}
	}
	cur, err := s.journal.Find(ctx, filter, options.Find().SetSort(bson.D{{Key: "_id", Value: 1}}).SetLimit(int64(s.Batch)).SetProjection(eventFields()))
	if err != nil {
		return err
	}
	var events []Event
	if err = cur.All(ctx, &events); err != nil {
		return err
	}
	routes := make(map[bson.ObjectID][]string, len(events))
	var unseen []bson.ObjectID
	for _, e := range events {
		ids, ok := s.dispatch.routes[e.ID]
		routes[e.ID] = ids
		if !ok {
			unseen = append(unseen, e.ID)
		}
	}
	if len(unseen) > 0 {
		for _, d := range defs {
			matches, err := s.ids(ctx, d.admission(bson.M{"$in": unseen}))
			if err != nil {
				return err
			}
			for _, ref := range matches {
				routes[ref.ID] = append(routes[ref.ID], d.ID)
			}
		}
	}
	s.dispatch.routes = routes
	var work []admission
	for i := range events {
		for _, consumer := range routes[events[i].ID] {
			work = append(work, admission{consumer, &events[i]})
		}
	}
	missing, err := s.admit(ctx, work, pass)
	if err != nil {
		return err
	}
	var done []bson.ObjectID
	for _, e := range events {
		if !missing[e.ID] {
			done = append(done, e.ID)
		}
	}
	if len(done) > 0 {
		res, err := s.journal.UpdateMany(ctx, bson.M{"_id": bson.M{"$in": done}, "dispatchPending": true}, bson.M{"$set": bson.M{"dispatchPending": false}})
		if err != nil {
			return err
		}
		if pass != nil {
			pass.Acknowledged = int(res.ModifiedCount)
		}
	}
	s.dispatch.after = nextHandoffPage(s.dispatch.after, events, len(done), s.Batch, pass)
	return nil
}

// Start rotating when a page cannot progress. Once rotating, even one
// newly available slot or a wake from another consumer must not rewind the
// cursor before the tail. Skipped events keep their durable pending flag.
func nextHandoffPage(after bson.ObjectID, events []Event, done, batch int, pass *DispatchResult) bson.ObjectID {
	if pass == nil || len(events) < batch {
		return bson.NilObjectID
	}
	pass.More = true
	if !after.IsZero() || done == 0 && !pass.Wake {
		return events[len(events)-1].ID
	}
	return bson.NilObjectID
}

// A nil pass is a final flush. Only acknowledge previously archived work.
func (s *Store) admit(ctx context.Context, work []admission, pass *DispatchResult) (map[bson.ObjectID]bool, error) {
	keys := make([]receiptKey, len(work))
	for i, w := range work {
		keys[i] = receiptKey{w.consumer, w.e.EventKey}
	}
	saved, err := s.receipts(ctx, keys)
	if err != nil {
		return nil, err
	}
	missing := map[bson.ObjectID]bool{}
	var fresh []bson.M
	now := s.env.Clock.Now()
	for i, w := range work {
		r := saved[keys[i]]
		if r != nil {
			if r["eventID"] != w.e.ID {
				return nil, errors.New("domain receipt identity conflict")
			}
			continue
		}
		missing[w.e.ID] = true
		if pass != nil {
			fresh = append(fresh, initial(w.consumer, *w.e, now))
		}
	}
	if len(fresh) > 0 {
		added, err := s.queue.enqueue(ctx, fresh, false)
		if err != nil {
			return nil, err
		}
		pass.Wake = pass.Wake || added > 0
	}
	return missing, nil
}

// Read the previous Mongo high-water mark on startup and recover it in
// Valkey. Keep the older cursor on ambiguous acknowledgement and retry.
func (s *Store) cursor(ctx context.Context, d Definition) (bson.ObjectID, error) {
	if s.dispatch.checkpoint == nil {
		s.dispatch.checkpoint = make(map[string]bson.ObjectID)
	}
	id, ok := s.dispatch.checkpoint[d.ID]
	if !ok {
		var cp struct {
			Last bson.ObjectID `bson:"lastEventID"`
		}
		err := s.checkpoints.FindOne(ctx, bson.M{"consumer": d.ID, "topic": d.Topic}).Decode(&cp)
		if err != nil && !errors.Is(err, mongo.ErrNoDocuments) {
			return id, err
		}
		id = cp.Last
		s.dispatch.checkpoint[d.ID] = id
	}
	current, err := s.queue.checkpoint(ctx, d.ID, d.Topic)
	if err != nil {
		return id, err
	}
	if bytes.Compare(current[:], id[:]) < 0 {
		return id, s.queue.advance(ctx, d.ID, d.Topic, id)
	}
	if current != id {
		// The Valkey advance may have committed just before a Mongo timeout.
		if err = s.advance(ctx, bson.M{"consumer": d.ID, "topic": d.Topic}, current); err != nil {
			return id, err
		}
		s.dispatch.checkpoint[d.ID] = current
	}
	return current, nil
}

// Keep the retained-journal safety scan for old rows with no pending marker.
// Stop checkpoint movement at the first event without a recovery receipt.
// Late lower ObjectIDs are handled independently by handoff.
func (s *Store) history(ctx context.Context, defs []Definition, pass *DispatchResult) error {
	for _, d := range defs {
		id, err := s.cursor(ctx, d)
		if err != nil {
			return err
		}
		cur, err := s.journal.Find(ctx, d.admission(bson.M{"$gt": id}), options.Find().SetSort(bson.D{{Key: "_id", Value: 1}}).SetLimit(int64(s.Batch)).SetProjection(eventFields()))
		if err != nil {
			return err
		}
		var events []Event
		if err = cur.All(ctx, &events); err != nil {
			return err
		}
		if len(events) == 0 {
			continue
		}
		work := make([]admission, len(events))
		for i := range events {
			work[i] = admission{d.ID, &events[i]}
		}
		missing, err := s.admit(ctx, work, pass)
		if err != nil {
			return err
		}
		last := id
		for _, e := range events {
			if missing[e.ID] {
				break
			}
			last = e.ID
		}
		if last == id {
			continue
		}
		if err = s.queue.advance(ctx, d.ID, d.Topic, last); err != nil {
			return err
		}
		if err = s.advance(ctx, bson.M{"consumer": d.ID, "topic": d.Topic}, last); err != nil {
			return err
		}
		s.dispatch.checkpoint[d.ID] = last
	}
	return nil
}

// FlushQueued runs after all children stop. Persist the last snapshots for
// admin readers, --once and a graceful rollback to the legacy worker.
func (s *Store) FlushQueued(ctx context.Context, defs []Definition) error {
	if s.dispatch.repair != nil {
		_ = s.dispatch.repair.Close(ctx)
		s.dispatch.repair = nil
	}
	for {
		n, err := s.archive(ctx)
		if err != nil {
			return err
		}
		if n < queueBatch {
			break
		}
	}
	s.dispatch.after = bson.NilObjectID
	if err := s.handoff(ctx, defs, nil); err != nil {
		return err
	}
	return s.history(ctx, defs, nil)
}
