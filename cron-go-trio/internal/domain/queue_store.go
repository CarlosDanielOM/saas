package domain

import (
	"context"
	"errors"
	"time"

	"dimacron/internal/core"
	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// OpenQueued keeps the existing journal, indexes, policies and supervised
// handlers. Delivery ownership never falls back to Mongo on a cache error.
func OpenQueued(db *mongo.Database, client *redis.Client, env *core.Env, batch, attempts int, lease time.Duration) *Store {
	s := Open(db, env, batch, attempts, lease)
	s.queue = newValkeyQueue(client, db.Name())
	s.mirror = s.deliveries.(*mongo.Collection)
	return s
}

type receiptKey struct{ consumer, eventKey string }

func identity(doc bson.M) receiptKey { return receiptKey{str(doc["consumer"]), str(doc["eventKey"])} }

// Use the existing unique index. A restored Valkey delivery may predate
// successful archival or an admin replay with a higher generation.
func (s *Store) receipts(ctx context.Context, keys []receiptKey) (map[receiptKey]bson.M, error) {
	out := make(map[receiptKey]bson.M)
	if len(keys) == 0 {
		return out, nil
	}
	groups := map[string][]string{}
	for _, k := range keys {
		groups[k.consumer] = append(groups[k.consumer], k.eventKey)
	}
	clauses := bson.A{}
	for id, events := range groups {
		clauses = append(clauses, bson.M{"consumer": id, "eventKey": bson.M{"$in": events}})
	}
	cur, err := s.mirror.Find(ctx, bson.M{"$or": clauses})
	if err != nil {
		return nil, err
	}
	var rows []bson.M
	if err = cur.All(ctx, &rows); err != nil {
		return nil, err
	}
	for _, r := range rows {
		out[identity(r)] = r
	}
	return out, nil
}

func replayGeneration(r bson.M) int64 { n, _ := number(r["replayCount"]); return int64(n) }
func terminalRow(r bson.M) bool       { return oneOf(r["status"], "succeeded", "dead", "skipped") }

// Re-check ownership against durable history only once per batch. A stale
// snapshot must not replace a completed receipt or undo a manual replay.
func obsolete(row, saved bson.M) bool {
	if saved == nil {
		return false
	}
	if saved["eventID"] != row["eventID"] || saved["_id"] != row["_id"] {
		return true
	}
	old, current := replayGeneration(row), replayGeneration(saved)
	if old != current {
		return old < current
	}
	if terminalRow(saved) {
		return true
	}
	if terminalRow(row) {
		return false
	}
	// AOF rollback can restore an older attempt within the same millisecond.
	rev, _ := number(row["queueRevision"])
	prior, _ := number(saved["queueRevision"])
	if rev != prior {
		return rev < prior
	}
	a, _ := saved["updatedAt"].(bson.DateTime)
	b, _ := row["updatedAt"].(bson.DateTime)
	return a > b
}

func (s *Store) currentRows(ctx context.Context, items []*queueItem) ([]*queueItem, map[receiptKey]bson.M, error) {
	keys := make([]receiptKey, len(items))
	for i, r := range items {
		keys[i] = identity(r.Doc)
	}
	saved, err := s.receipts(ctx, keys)
	if err != nil {
		return nil, nil, err
	}
	var stale []*queueItem
	current := items[:0]
	for _, r := range items {
		if obsolete(r.Doc, saved[identity(r.Doc)]) {
			stale = append(stale, r)
		} else {
			current = append(current, r)
		}
	}
	if err = s.queue.discard(ctx, stale); err != nil {
		return nil, nil, err
	}
	return current, saved, nil
}

// The single dispatcher publishes a coalesced read model for administration,
// legacy checkpoints and restart recovery. Only remove the exact archived
// bytes from the dirty set. A concurrent claim or renewal stays dirty.
func (s *Store) archive(ctx context.Context) (int, error) {
	items, err := s.queue.dirty(ctx, queueBatch)
	if err != nil || len(items) == 0 {
		return 0, err
	}
	n := len(items)
	items, saved, err := s.currentRows(ctx, items)
	if err != nil {
		return 0, err
	}
	writes := make([]mongo.WriteModel, 0, len(items))
	for _, r := range items {
		prev := saved[identity(r.Doc)]
		if prev == nil {
			writes = append(writes, mongo.NewInsertOneModel().SetDocument(r.Doc))
			continue
		}
		f := bson.M{"_id": prev["_id"], "status": prev["status"], "replayCount": prev["replayCount"], "updatedAt": prev["updatedAt"]}
		writes = append(writes, mongo.NewReplaceOneModel().SetFilter(f).SetReplacement(r.Doc))
	}
	if len(writes) > 0 {
		res, err := s.mirror.BulkWrite(ctx, writes, options.BulkWrite().SetOrdered(false))
		if err != nil {
			return 0, err
		}
		if res.InsertedCount+res.MatchedCount != int64(len(writes)) {
			return 0, errors.New("domain receipt changed during archival")
		}
		if err = s.queue.archived(ctx, items); err != nil {
			return 0, err
		}
	}
	return n, nil
}

// Never lease a batch up front. A slow handler cannot spend the next
// item's lease. Load journal bodies in a bounded window in ready order.
func (s *Store) drainQueued(ctx context.Context, d Definition, rt Runtime) (DrainResult, error) {
	var result DrainResult
	rows, err := s.queue.ready(ctx, d.ID, s.env.Clock.Now(), s.Batch)
	if err != nil || len(rows) == 0 {
		return result, err
	}
	result.Ready = len(rows)
	rows, _, err = s.currentRows(ctx, rows)
	if err != nil {
		return result, err
	}
	result.AlreadyComplete = result.Ready - len(rows)
	for len(rows) > 0 && ctx.Err() == nil {
		batch := rows[:min(len(rows), 32)]
		rows = rows[len(batch):]
		ids := make([]bson.ObjectID, len(batch))
		for i, r := range batch {
			ids[i] = r.d.EventID
		}
		cur, err := s.journal.Find(ctx, bson.M{"_id": bson.M{"$in": ids}})
		if err != nil {
			return result, err
		}
		var events []Event
		if err = cur.All(ctx, &events); err != nil {
			return result, err
		}
		byID := map[bson.ObjectID]*Event{}
		for i := range events {
			byID[events[i].ID] = &events[i]
		}
		for _, item := range batch {
			if ctx.Err() != nil {
				return result, nil
			}
			row := item.d
			e := byID[row.EventID]
			attempt := withQueueItem(ctx, item)
			if e == nil {
				now := s.env.Clock.Now()
				f := available(row.ID, now)
				f["status"], f["leaseToken"] = row.Status, row.Token
				write, cancel := finishWrite(attempt)
				ok, err := s.update(write, f, deadResult("journal_missing", "Journal event expired or was removed before delivery", now), false)
				cancel()
				if err != nil {
					return result, err
				}
				if ok {
					result.Dead++
				} else {
					result.Deferred++
				}
				continue
			}
			status, err := s.process(attempt, d, rt, *e)
			if err != nil {
				return result, err
			}
			result.add(status)
		}
	}
	return result, nil
}
