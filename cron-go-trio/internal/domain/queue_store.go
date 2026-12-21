package domain

import (
	"bytes"
	"cmp"
	"context"
	"slices"
	"time"

	"dimacron/internal/core"
	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"golang.org/x/sync/errgroup"
)

// OpenQueued keeps the existing journal, indexes, policies and supervised
// handlers. Delivery ownership never falls back to Mongo on a cache error.
func OpenQueued(db *mongo.Database, client *redis.Client, env *core.Env, batch, attempts int, lease time.Duration) *Store {
	s := Open(db, env, batch, attempts, lease)
	s.queue = newValkeyQueue(client, db.Name())
	s.mirror = s.deliveries
	s.command = func(ctx context.Context, command bson.Raw) error { return db.RunCommand(ctx, command).Err() }
	return s
}

// Index names from EnsureIndexes. Several indexes share a prefix with these
// queries. Without a hint Mongo keeps running trial plans, because the number
// of keys differs on every call and invalidates its cached choice.
const (
	receiptIndex = "consumer_1_eventKey_1"
	pendingIndex = "dispatchPending_1__id_1"
	idIndex      = "_id_"
)

// Batches of indexed point reads and inserts to run side by side.
const mongoParallel = 4

type receiptKey struct{ consumer, eventKey string }

// storedReceipt also keeps the document, for a guard on its exact values.
type storedReceipt struct {
	record
	raw bson.Raw
}

var receiptFields = bson.M{"eventID": 1, "consumer": 1, "eventKey": 1, "status": 1, "replayCount": 1, "queueRevision": 1, "updatedAt": 1}

// Use the existing unique index. A restored Valkey delivery may predate
// successful archival or an admin replay with a higher generation.
func (s *Store) receipts(ctx context.Context, keys []receiptKey) (map[receiptKey]*storedReceipt, error) {
	out := make(map[receiptKey]*storedReceipt)
	if len(keys) == 0 {
		return out, nil
	}
	groups := map[string][]string{}
	for _, k := range keys {
		groups[k.consumer] = append(groups[k.consumer], k.eventKey)
	}
	// Spread the largest consumers over the parallel queries.
	consumers := make([]string, 0, len(groups))
	for id := range groups {
		consumers = append(consumers, id)
	}
	slices.SortFunc(consumers, func(a, b string) int { return cmp.Compare(len(groups[b]), len(groups[a])) })
	width := 1
	if len(keys) > 200 {
		width = min(mongoParallel, len(consumers))
	}
	filters := make([]bson.A, width)
	sizes := make([]int, width)
	for _, id := range consumers {
		i := slices.Index(sizes, slices.Min(sizes))
		sizes[i] += len(groups[id])
		filters[i] = append(filters[i], bson.M{"consumer": id, "eventKey": bson.M{"$in": groups[id]}})
	}
	found := make([][]*storedReceipt, width)
	g, ctx := errgroup.WithContext(ctx)
	for i, clauses := range filters {
		g.Go(func() (err error) {
			filter := clauses[0]
			if len(clauses) > 1 {
				filter = bson.M{"$or": clauses}
			}
			found[i], err = s.findReceipts(ctx, filter, sizes[i])
			return err
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	for _, r := range slices.Concat(found...) {
		out[receiptKey{r.consumer, r.eventKey}] = r
	}
	return out, nil
}

func (s *Store) findReceipts(ctx context.Context, filter any, size int) ([]*storedReceipt, error) {
	// Without the limit, a full batch leaves a cursor open for one more trip.
	cur, err := s.mirror.Find(ctx, filter, options.Find().SetHint(receiptIndex).SetProjection(receiptFields).SetLimit(int64(size)).SetBatchSize(int32(size)))
	if err != nil {
		return nil, err
	}
	defer cur.Close(ctx)
	var rows []*storedReceipt
	for cur.Next(ctx) {
		r := &storedReceipt{raw: slices.Clone(cur.Current)}
		if r.record, err = decodeRecord(r.raw); err != nil {
			return nil, err
		}
		rows = append(rows, r)
	}
	return rows, cur.Err()
}

// Re-check ownership against durable history only once per batch. A stale
// snapshot must not replace a completed receipt or undo a manual replay.
func obsolete(row *record, saved *storedReceipt) bool {
	if saved == nil {
		return false
	}
	if saved.d.EventID != row.d.EventID || saved.d.ID != row.d.ID {
		return true
	}
	if row.replay != saved.replay {
		return row.replay < saved.replay
	}
	if saved.terminal() {
		return true
	}
	if row.terminal() {
		return false
	}
	// AOF rollback can restore an older attempt within the same millisecond.
	if row.revision != saved.revision {
		return row.revision < saved.revision
	}
	return saved.updated > row.updated
}

// currentRows drops rows that a newer receipt supersedes. Every batch asks
// Mongo: a Valkey restart can bring back rows from before their completion
// without this process noticing.
func (s *Store) currentRows(ctx context.Context, items []*queueItem) (current []*queueItem, err error) {
	keys := make([]receiptKey, len(items))
	for i, item := range items {
		keys[i] = item.receipt()
	}
	saved, err := s.receipts(ctx, keys)
	if err != nil {
		return nil, err
	}
	var stale []*queueItem
	for _, item := range items {
		if obsolete(&item.record, saved[item.receipt()]) {
			stale = append(stale, item)
		} else {
			current = append(current, item)
		}
	}
	_, err = s.queue.retire(ctx, stale, true)
	return current, err
}

func (item *queueItem) matches(consumer string, e *Event) bool {
	return item.consumer == consumer && item.d.EventID == e.ID && item.eventKey == e.EventKey && item.topic == e.Topic
}

// claimedAhead tells whether the current delivery was already claimed with
// the completion before it.
func claimedAhead(ctx context.Context) bool {
	item, _ := ctx.Value(queueItemKey{}).(*queueItem)
	return item != nil && item.prior != nil
}

func (s *Store) claimQueued(ctx context.Context, d delivery, now time.Time) (delivery, error) {
	item, err := currentItem(ctx)
	if err != nil {
		return delivery{}, err
	}
	if item.prior != nil {
		return item.d, nil
	}
	before := item.snapshot
	g, set := s.lease(d, now)
	ok, err := s.queue.mutate(ctx, g, set, 1, now)
	if err == nil && !ok {
		err = mongo.ErrNoDocuments
	}
	if err == nil {
		item.prior = &before
	}
	return item.d, err
}

// claimNext prepares the claim that travels with the previous completion. It
// applies the same checks as process, so anything unusual takes that path.
func (s *Store) claimNext(stop context.Context, def Definition, item *queueItem, e *Event) func(time.Time) (rowWrite, bool) {
	return func(now time.Time) (rowWrite, bool) {
		g, set := s.lease(item.d, now)
		// Losing the combined reply must not consume the last retry of
		// a delivery whose handler never ran.
		if item.d.Attempts >= s.MaxAttempts-1 || stop.Err() != nil || item.prior != nil || !item.matches(def.ID, e) || !g.allows(item.d, now) {
			return rowWrite{}, false
		}
		if status, _ := def.policy(*e, now); status != "" {
			return rowWrite{}, false
		}
		next, err := item.change(set, 1)
		if err != nil {
			return rowWrite{}, false
		}
		return rowWrite{item: item, to: next, deadline: next.d.LockedUntil}, true
	}
}

// release undoes a claim whose handler never started: the attempt, schedule
// and previous lease return to what they were. The revision still moves on,
// so an archived claim can't outrank the restored row. When this fails, the
// lease expires as it does after a crash.
func (s *Store) release(stop context.Context) {
	item, _ := stop.Value(queueItemKey{}).(*queueItem)
	if item == nil || item.prior == nil {
		return
	}
	from := *item.prior
	from.revision = item.revision
	restored, err := from.change(nil, 0)
	if err != nil {
		return
	}
	ctx, cancel := finishWrite(stop)
	defer cancel()
	if n, err := s.queue.write(ctx, rowWrite{item: item, to: restored}); err == nil && n == 1 {
		item.snapshot, item.prior = *restored, nil
	}
}

func before(a, b bson.ObjectID) bool { return bytes.Compare(a[:], b[:]) < 0 }

func later(a, b bson.ObjectID) bson.ObjectID {
	if before(a, b) {
		return b
	}
	return a
}
