package domain

import (
	"context"
	"errors"
	"iter"
	"sync"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"golang.org/x/sync/errgroup"
)

const (
	archiveRows  = 1000 // per pass
	archiveBatch = 500  // worth a pass of its own while more results are due
	archiveChunk = 125  // worth a journaled command of its own
	archiveBytes = 4 << 20
	flushPages   = queueRows/archiveRows + 10
)

// archive publishes changed rows for administration, checkpoints and restart
// recovery, and lets the journal forget events whose receipts it completes.
// With fewer than the given number of results it may tell how long to wait.
func (s *Store) archive(ctx context.Context, fewest int) (int, time.Duration, error) {
	items, wait, err := s.queue.dirty(ctx, archiveRows, fewest)
	if err != nil {
		return 0, 0, err
	}
	return len(items), wait, s.publish(ctx, items)
}

// publish only cleans up the exact states that it wrote: after a concurrent
// claim or renewal, a row stays dirty. Rows that did reach Mongo count even if
// others failed.
func (s *Store) publish(ctx context.Context, items []*queueItem) error {
	if len(items) == 0 {
		return nil
	}
	// Neighbouring keys share index pages.
	sortItems(items)
	var fresh, known []*queueItem
	for _, item := range items {
		// Admissions wait for the archive delay, so a row that changed sooner
		// has no receipt yet. Mongo's unique index has the final word.
		if item.replay == 0 && int64(item.updated-item.created) < archiveDelay.Milliseconds() {
			fresh = append(fresh, item)
		} else {
			known = append(known, item)
		}
	}
	done, held, insertErr := s.insertReceipts(ctx, fresh)
	replaced, stale, err := s.replaceReceipts(ctx, append(known, held...))
	done = append(done, replaced...)
	err = errors.Join(insertErr, err)
	for _, item := range done {
		s.dispatch.received(item)
	}
	finished, retireErr := s.queue.retire(ctx, done, false)
	discarded, discardErr := s.queue.retire(ctx, stale, true)
	if finished+discarded > 0 {
		s.dispatch.resumeAt = time.Time{} // there's room again
	}
	return errors.Join(err, retireErr, discardErr)
}

// insertReceipts returns the rows now in Mongo and those that already were.
func (s *Store) insertReceipts(ctx context.Context, items []*queueItem) (done, held []*queueItem, err error) {
	size := max(archiveChunk, (len(items)+mongoParallel-1)/mongoParallel)
	var g errgroup.Group
	g.SetLimit(mongoParallel)
	var mu sync.Mutex
	for chunk := range insertChunks(items, size) {
		g.Go(func() error {
			ok, dup, e := s.insertChunk(ctx, chunk)
			mu.Lock()
			defer mu.Unlock()
			done, held, err = append(done, ok...), append(held, dup...), errors.Join(err, e)
			return nil
		})
	}
	_ = g.Wait()
	return done, held, err
}

// insertChunks also keeps each command well below Mongo's document limit.
func insertChunks(items []*queueItem, size int) iter.Seq[[]*queueItem] {
	return func(yield func([]*queueItem) bool) {
		start, bytes := 0, 0
		for i, item := range items {
			if i > start && (i-start == size || bytes+len(item.raw) > archiveBytes) {
				if !yield(items[start:i]) {
					return
				}
				start, bytes = i, 0
			}
			bytes += len(item.raw)
		}
		if start < len(items) {
			yield(items[start:])
		}
	}
}

// insertChunk doesn't use the driver's InsertMany, which decodes and copies
// every document again to look for its ID.
func (s *Store) insertChunk(ctx context.Context, items []*queueItem) (done, held []*queueItem, err error) {
	err = s.command(ctx, insertCommand(receiptCollection, items))
	if err == nil {
		return items, nil, nil
	}
	var partial mongo.WriteException
	if !errors.As(err, &partial) || partial.WriteConcernError != nil {
		return nil, nil, err
	}
	failed := map[int]bool{}
	err = nil
	for _, w := range partial.WriteErrors {
		if w.Index < 0 || w.Index >= len(items) {
			return nil, nil, partial
		}
		failed[w.Index] = true
		if w.Code == 11000 {
			held = append(held, items[w.Index])
		} else {
			err = partial
		}
	}
	for i, item := range items {
		if !failed[i] {
			done = append(done, item)
		}
	}
	return done, held, err
}

// replaceReceipts updates existing receipts under a guard, since operators can
// replay a delivery at any time. A row that loses this race stays dirty and
// meets the newer receipt in the next pass.
func (s *Store) replaceReceipts(ctx context.Context, items []*queueItem) (done, stale []*queueItem, err error) {
	if len(items) == 0 {
		return nil, nil, nil
	}
	keys := make([]receiptKey, len(items))
	for i, item := range items {
		keys[i] = item.receipt()
	}
	saved, err := s.receipts(ctx, keys)
	if err != nil {
		return nil, nil, err
	}
	var missing, targets []*queueItem
	var writes []mongo.WriteModel
	for _, item := range items {
		prev := saved[item.receipt()]
		switch {
		case obsolete(&item.record, prev):
			stale = append(stale, item)
			if prev.d.EventID == item.d.EventID {
				s.dispatch.received(item)
			}
		case prev == nil:
			missing = append(missing, item)
		default:
			targets = append(targets, item)
			writes = append(writes, mongo.NewReplaceOneModel().SetReplacement(bson.Raw(appendReceipt(nil, item.raw))).SetFilter(bson.M{"_id": prev.d.ID,
				"status": prev.exact("status"), "replayCount": prev.exact("replayCount"), "updatedAt": prev.exact("updatedAt")}))
		}
	}
	done, _, err = s.insertReceipts(ctx, missing)
	if len(writes) == 0 {
		return done, stale, err
	}
	res, writeErr := s.mirror.BulkWrite(ctx, writes, options.BulkWrite().SetOrdered(false))
	if writeErr == nil && res.MatchedCount == int64(len(writes)) {
		return append(done, targets...), stale, err
	}
	var partial mongo.BulkWriteException
	if writeErr != nil && (!errors.As(writeErr, &partial) || partial.WriteConcernError != nil) {
		return done, stale, errors.Join(err, writeErr)
	}
	// The reply doesn't say which rows matched, so look.
	keys = keys[:0]
	for _, item := range targets {
		keys = append(keys, item.receipt())
	}
	saved, readErr := s.receipts(ctx, keys)
	for _, item := range targets {
		if r := saved[item.receipt()]; r != nil && r.d.ID == item.d.ID && r.d.Status == item.d.Status &&
			r.replay == item.replay && r.revision == item.revision && r.updated == item.updated {
			done = append(done, item)
		}
	}
	return done, stale, errors.Join(err, writeErr, readErr)
}

// exact returns a stored value for a filter. Null also matches its absence.
func (r *storedReceipt) exact(field string) any {
	if v := r.raw.Lookup(field); v.Type != 0 {
		return v
	}
	return nil
}
