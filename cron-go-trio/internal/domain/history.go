package domain

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"slices"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"golang.org/x/sync/errgroup"
)

const (
	historyRows  = 1000
	historyIDs   = 2000
	historyPages = 8
	historyEvery = 15 * time.Second
	// Producers on other hosts commit IDs slightly out of order. Rescan this
	// much of the newest history instead of trusting it to be complete.
	historyMargin = 10 * time.Second
)

// position is one consumer's progress through the retained journal.
type position struct {
	// The checkpoint in both stores: the last matching event up to which
	// every matching event has a durable receipt.
	saved bson.ObjectID
	// Everything through here was examined, including events of no interest
	// to this consumer. Not persisted: a restart examines them again.
	scanned bson.ObjectID
}

type review struct {
	position
	missing  []*arrival
	more     bool
	conflict bool
}

// history finds retained events without a pending flag, and moves each
// consumer's checkpoint. Every consumer advances on its own: one that waits
// for a delivery, or whose events are rare, doesn't hold back the rest.
// A nil pass is a final flush, which admits nothing. The result asks for
// another run soon.
func (s *Store) history(ctx context.Context, defs []Definition, pass *DispatchResult, pages int) (bool, error) {
	if err := s.loadPositions(ctx, defs); err != nil {
		return false, err
	}
	margin, err := s.historyMargin(ctx)
	if err != nil {
		return false, err
	}
	from, err := s.skipKnown(ctx, defs, margin)
	if err != nil {
		return false, err
	}
	reviews := make([]review, len(defs))
	g, reads := errgroup.WithContext(ctx)
	g.SetLimit(mongoParallel)
	for i, d := range defs {
		g.Go(func() (err error) {
			reviews[i], err = s.review(reads, d, from[i], margin, pages)
			return err
		})
	}
	if err = g.Wait(); err != nil {
		return false, err
	}
	moved, err := s.savePositions(ctx, defs, reviews)
	if err != nil {
		return false, err
	}
	if pass != nil && moved {
		pass.Worked = true
	}
	soon := false
	var missing []*arrival
	conflict := false
	for _, r := range reviews {
		soon = soon || r.more || len(r.missing) > 0
		missing = append(missing, r.missing...)
		conflict = conflict || r.conflict
	}
	s.forgetVerified(defs)
	if pass != nil && len(missing) > 0 {
		reply, err := s.admit(ctx, missing)
		pass.admitted(reply)
		if err != nil {
			return false, err
		}
	}
	if conflict {
		err = ErrReceiptConflict
	}
	return soon, err
}

// loadPositions reads the previous high-water marks on startup.
func (s *Store) loadPositions(ctx context.Context, defs []Definition) error {
	st := &s.dispatch
	if st.positions != nil {
		return nil
	}
	cur, err := s.checkpoints.Find(ctx, bson.M{"consumer": bson.M{"$in": consumerIDs(defs)}})
	if err != nil {
		return err
	}
	var rows []struct {
		Consumer string        `bson:"consumer"`
		Topic    string        `bson:"topic"`
		Last     bson.ObjectID `bson:"lastEventID"`
	}
	if err = cur.All(ctx, &rows); err != nil {
		return err
	}
	positions := make(map[string]*position, len(defs))
	saved := make([]bson.ObjectID, len(defs))
	for i, d := range defs {
		for _, r := range rows {
			if r.Consumer == d.ID && r.Topic == d.Topic {
				saved[i] = r.Last
			}
		}
		positions[d.ID] = &position{saved: saved[i]}
	}
	// A Valkey advance may have committed just before a Mongo timeout.
	current, err := s.queue.checkpoints(ctx, defs, saved)
	if err != nil {
		return err
	}
	for i, d := range defs {
		positions[d.ID].scanned = current[i]
	}
	st.positions = positions
	return nil
}

func (s *Store) historyMargin(ctx context.Context) (bson.ObjectID, error) {
	var newest eventRef
	err := s.journal.FindOne(ctx, bson.M{}, options.FindOne().SetSort(bson.D{{Key: "_id", Value: -1}}).SetProjection(bson.M{"_id": 1})).Decode(&newest)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return bson.NilObjectID, nil
	}
	var id bson.ObjectID
	margin := uint32(historyMargin / time.Second)
	if at := binary.BigEndian.Uint32(newest.ID[:4]); at > margin {
		binary.BigEndian.PutUint32(id[:4], at-margin)
	}
	return id, err
}

// skipKnown moves the consumers past events that this process routed itself
// and whose receipts are durable. After a burst that is nearly everything, and
// it takes a single walk over the event IDs instead of one read of the bodies
// per consumer. A walk ends at the first event that needs a closer look, and
// consumers already past that one continue from their own position. The walks
// never overlap, so the size of the verified set bounds them.
func (s *Store) skipKnown(ctx context.Context, defs []Definition, margin bson.ObjectID) ([]position, error) {
	st := &s.dispatch
	out := make([]position, len(defs))
	byID := make(map[string]*position, len(defs))
	order := make([]*position, len(defs))
	for i, d := range defs {
		p := st.positions[d.ID]
		out[i] = position{saved: p.saved, scanned: later(p.saved, p.scanned)}
		byID[d.ID], order[i] = &out[i], &out[i]
	}
	slices.SortFunc(order, func(a, b *position) int { return bytes.Compare(a.scanned[:], b.scanned[:]) })
	for len(order) > 0 && len(st.verified) > 0 {
		start := order[0].scanned
		at := start
		for known := true; known; {
			ids, err := s.journalIDs(ctx, bson.M{"_id": bson.M{"$gt": at}}, idIndex, historyIDs)
			if err != nil {
				return nil, err
			}
			known = len(ids) == historyIDs
			for _, id := range ids {
				consumers, ok := st.verified[id]
				if !ok {
					known = false
					break
				}
				at = id
				for _, consumer := range consumers {
					// Leave alone those that an earlier walk couldn't take this far.
					if p := byID[consumer]; p != nil && !before(p.scanned, start) && !before(at, p.scanned) {
						p.saved = at
					}
				}
			}
		}
		through := at
		if before(margin, at) {
			through = margin
		}
		for len(order) > 0 && !before(at, order[0].scanned) {
			p := order[0]
			p.scanned = later(p.scanned, later(p.saved, through))
			order = order[1:]
		}
	}
	return out, nil
}

var historyFields = bson.M{"eventKey": 1, "topic": 1, "expiresAt": 1, "dispatchPending": 1}

// review only reads. Mongo applies the whole filter, so a page holds nothing
// but matching events, however many others lie between them.
func (s *Store) review(ctx context.Context, d Definition, from position, margin bson.ObjectID, pages int) (review, error) {
	out := review{position: from}
	for range pages {
		cur, err := s.journal.Find(ctx, d.admission(bson.M{"$gt": out.scanned}), options.Find().SetSort(bson.D{{Key: "_id", Value: 1}}).
			SetLimit(historyRows).SetBatchSize(historyRows).SetProjection(historyFields))
		if err != nil {
			return out, err
		}
		var page, unknown []*arrival
		for cur.Next(ctx) {
			a, err := decodeArrival(cur.Current)
			if err != nil {
				_ = cur.Close(ctx)
				return out, err
			}
			a.consumers = []string{d.ID}
			page = append(page, a)
			if !slices.Contains(s.dispatch.verified[a.e.ID], d.ID) {
				unknown = append(unknown, a)
			}
		}
		_ = cur.Close(ctx)
		if err = cur.Err(); err != nil {
			return out, err
		}
		if err = s.findMissing(ctx, unknown); err != nil {
			return out, err
		}
		blocked := false
		for _, a := range page {
			if !a.conflict && len(a.missing) == 0 {
				if !blocked {
					out.saved, out.scanned = a.e.ID, a.e.ID
				}
				continue
			}
			blocked = true
			out.conflict = out.conflict || a.conflict
			// The handoff admits flagged events.
			if !a.conflict && !a.pending {
				out.missing = append(out.missing, a)
			}
		}
		if blocked {
			return out, nil
		}
		if len(page) < historyRows {
			out.scanned = later(out.scanned, margin)
			return out, nil
		}
	}
	out.more = true
	return out, nil
}

// savePositions moves both stores forward, Valkey first. It also restores
// the checkpoints that a Valkey data loss took away.
func (s *Store) savePositions(ctx context.Context, defs []Definition, reviews []review) (bool, error) {
	ids := make([]bson.ObjectID, len(defs))
	for i, r := range reviews {
		ids[i] = r.saved
	}
	current, err := s.queue.checkpoints(ctx, defs, ids)
	if err != nil {
		return false, err
	}
	var writes []mongo.WriteModel
	now := s.env.Clock.Now()
	for i, d := range defs {
		if current[i] == s.dispatch.positions[d.ID].saved {
			continue
		}
		writes = append(writes, mongo.NewUpdateOneModel().SetFilter(bson.M{"consumer": d.ID, "topic": d.Topic}).
			SetUpdate(checkpointUpdate(current[i], now)).SetUpsert(true))
	}
	if len(writes) > 0 {
		write, cancel := finishWrite(ctx)
		defer cancel()
		if _, err = s.checkpoints.BulkWrite(write, writes, options.BulkWrite().SetOrdered(false)); err != nil {
			return false, err
		}
	}
	for i, d := range defs {
		*s.dispatch.positions[d.ID] = position{saved: current[i], scanned: reviews[i].scanned}
	}
	return len(writes) > 0, nil
}

// forgetVerified drops events that every checkpoint has passed. A consumer
// that is stuck must not use up the room for the others. It then has to read
// the dropped events itself, once it can move on.
func (s *Store) forgetVerified(defs []Definition) {
	st := &s.dispatch
	order := make([]bson.ObjectID, len(defs))
	for i, d := range defs {
		order[i] = st.positions[d.ID].scanned
	}
	slices.SortFunc(order, func(a, b bson.ObjectID) int { return bytes.Compare(a[:], b[:]) })
	for i, through := range order {
		if i > 0 && len(st.verified) <= verifiedEvents/2 {
			break
		}
		for id := range st.verified {
			if !before(through, id) {
				delete(st.verified, id)
			}
		}
	}
}
