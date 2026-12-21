package main

// Only the benchmark uses this queue. It assumes a fixed registry and a new
// database. A live system would also need backfill, replay and reconciliation
// after Valkey data loss. No timed pass calls the fixture generator for routing.
import (
	"context"
	"time"

	"dimacron/internal/domain"
	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

type pipeline interface {
	EnsureIndexes(context.Context) error
	Dispatch(context.Context, []domain.Definition) (int, error)
	Drain(context.Context, domain.Definition, domain.Runtime) (domain.DrainResult, error)
}

type nativeQueue struct {
	*domain.Store
	journal    *mongo.Collection
	client     *redis.Client
	deliveries *mongo.Collection
	scheduler  *scheduler
	split      *completionLog
}

// Preserve insert-only semantics if a dispatcher crashes before clearing
// dispatchPending. The script handles at most one 100-event dispatch batch.
var enqueueBatch = redis.NewScript(`
local added=0
for i=1,#ARGV,5 do
 if redis.call('HSETNX','identity',ARGV[i],ARGV[i+1])==1 then
  redis.call('HSET','rows',ARGV[i+1],ARGV[i+2])
  redis.call('ZADD',ARGV[i+3],ARGV[i+4],ARGV[i+1])
  added=added+1
 end
end
return added`)

// Do not move the cursor past an earlier leased or queued delivery. On a
// fully dispatched window, save the cursor when the queue becomes empty.
// If completions arrive out of order, the final history pass catches up.
var completeAndAdvance = redis.NewScript(completeBody + `
local key=r.consumer..':'..r.topic
local prev=redis.call('HGET','checkpoints',key)
if redis.call('ZCARD','due:'..r.consumer)==0 and (not prev or prev<r.eventID) then
 redis.call('HSET','checkpoints',key,r.eventID)
end
return 1`)

func (q *nativeQueue) Dispatch(ctx context.Context, defs []domain.Definition) (int, error) {
	cur, err := q.journal.Find(ctx, bson.M{"dispatchPending": true}, options.Find().SetSort(bson.D{{Key: "_id", Value: 1}}).SetLimit(int64(q.Batch)).
		SetProjection(bson.M{"eventKey": 1, "topic": 1, "schemaVersion": 1, "occurredAt": 1, "journaledAt": 1, "expiresAt": 1}))
	if err != nil {
		return 0, err
	}
	var events []domain.Event
	if err = cur.All(ctx, &events); err != nil || len(events) == 0 {
		return 0, err
	}
	ids := make([]bson.ObjectID, len(events))
	byID := make(map[bson.ObjectID]domain.Event, len(events))
	for i, e := range events {
		ids[i] = e.ID
		byID[e.ID] = e
	}
	batch := bson.M{"$in": ids}
	var args []any
	var writes []mongo.WriteModel
	for _, d := range defs {
		matches, err := q.BenchmarkMatches(ctx, d, batch)
		if err != nil {
			return 0, err
		}
		for _, id := range matches {
			e, ok := byID[id]
			assert(ok, "missing journal event")
			now := time.Now()
			record := domain.BenchmarkInitial(d, e, now)
			deliveryID := bson.NewObjectID()
			record["_id"] = deliveryID
			if q.deliveries != nil {
				if q.scheduler != nil {
					args = append(args, "ready:"+d.ID, now.UnixMilli(), deliveryID.Hex())
				}
				filter := bson.M{"consumer": d.ID, "eventKey": e.EventKey}
				writes = append(writes, mongo.NewUpdateOneModel().SetFilter(filter).SetUpdate(bson.M{"$setOnInsert": record}).SetUpsert(true))
				continue
			}
			args = append(args, d.ID+":"+e.EventKey, deliveryID.Hex(), encode(record), "due:"+d.ID, now.UnixMilli())
		}
	}
	if len(writes) > 0 {
		// On partial failure retain dispatchPending. Retried upserts are insert-only.
		res, err := q.deliveries.BulkWrite(ctx, writes, options.BulkWrite().SetOrdered(false))
		if err != nil {
			return 0, err
		}
		assert(res.UpsertedCount+res.MatchedCount == int64(len(writes)), "incomplete batch")
		// A replay keeps the original Mongo _id. Publish only actual inserts.
		// Entries missing from the sorted set remain visible to Mongo scans.
		if q.scheduler != nil && res.MatchedCount > 0 {
			inserted := args[:0]
			for i := range writes {
				if _, ok := res.UpsertedIDs[int64(i)]; ok {
					inserted = append(inserted, args[i*3:i*3+3]...)
				}
			}
			args = inserted
		}
	}
	if q.scheduler != nil {
		q.scheduler.publish(ctx, args)
	} else if len(args) != 0 {
		if err = enqueueBatch.Run(ctx, q.client, nil, args...).Err(); err != nil {
			return 0, err
		}
	}
	res, err := q.journal.UpdateMany(ctx, bson.M{"dispatchPending": true, "_id": batch}, bson.M{"$set": bson.M{"dispatchPending": false}})
	if err == nil {
		assert(res.ModifiedCount == int64(len(events)), "incomplete fanout")
	}
	return len(events), err
}

type readyReceipt struct{}

// Read at most one batch from the sorted set, fetch its journal rows in one
// query and restore ready order. No work is claimed before its turn. The
// original Store.process still validates each event and fences each attempt.
func (q *nativeQueue) Drain(ctx context.Context, d domain.Definition, rt domain.Runtime) (domain.DrainResult, error) {
	var result domain.DrainResult
	var deliveries []receipt
	var err error
	var hints []string
	var missedBefore int64
	if q.split != nil {
		missedBefore = q.split.failedACK.Load()
	}
	if q.scheduler != nil {
		deliveries, hints, err = q.scheduler.ready(ctx, q, d)
	} else if q.deliveries != nil {
		deliveries, err = q.mongoReady(ctx, d)
	} else {
		var rows []string
		rows, err = readyDeliveries.Run(ctx, q.client, []string{"due:" + d.ID}, time.Now().UnixMilli(), q.Batch).StringSlice()
		for _, raw := range rows {
			r := decode(raw)
			assert(r.Consumer == d.ID && r.Topic == d.Topic, "wrong consumer")
			deliveries = append(deliveries, r)
		}
	}
	if err != nil {
		return result, err
	}
	// Include retired entries in batch accounting. A full batch that
	// contains stale items may still have more work queued behind it.
	result.Ready = len(deliveries)
	if q.split != nil {
		deliveries = q.split.pending(ctx, d, deliveries)
		assert(q.split.failedACK.Load() == missedBefore, "failed to remove replayed work")
		if result.Ready > 0 && len(deliveries) == 0 {
			return result, nil
		}
	}
	if len(deliveries) == 0 {
		if q.scheduler != nil {
			q.scheduler.ack(ctx, d, hints)
		}
		return q.Store.Drain(ctx, d, rt)
	}
	ids := make([]bson.ObjectID, len(deliveries))
	for i, r := range deliveries {
		ids[i] = oid(r.EventID)
	}
	cur, err := q.journal.Find(ctx, bson.M{"_id": bson.M{"$in": ids}})
	if err != nil {
		return result, err
	}
	var events []domain.Event
	if err = cur.All(ctx, &events); err != nil {
		return result, err
	}
	byID := make(map[bson.ObjectID]domain.Event, len(events))
	for _, e := range events {
		byID[e.ID] = e
	}
	for i, id := range ids {
		e, ok := byID[id]
		assert(ok && deliveries[i].EventKey == e.EventKey, "missing or mismatched journal event")
		var row any = deliveries[i]
		if q.deliveries != nil {
			row = deliveries[i].mongoRow
		}
		attempt := context.WithValue(ctx, readyReceipt{}, row)
		status, err := q.BenchmarkProcess(attempt, d, rt, e)
		if err != nil {
			return result, err
		}
		assert(status == "succeeded", "unexpected outcome ", status)
		result.Succeeded++
		if q.split != nil && q.split.failedACK.Load() > missedBefore {
			// Leave the queue alone until a subsequent pass after connectivity returns.
			result.Ready = i + 1
			return result, nil
		}
	}
	if q.deliveries != nil {
		if err = q.checkpointIfEmpty(ctx, d, ids[len(ids)-1]); err != nil {
			return result, err
		}
	}
	if q.scheduler != nil {
		q.scheduler.ack(ctx, d, hints)
	}
	// Preserve the production fallback when the queue runs out. A full
	// batch returns immediately so the caller can drain more ready work.
	if result.Ready < q.Batch {
		tail, err := q.Store.Drain(ctx, d, rt)
		tail.Ready += result.Ready
		tail.Succeeded += result.Succeeded
		return tail, err
	}
	return result, nil
}
