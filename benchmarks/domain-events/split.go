package main

// Success-path experiment, one writer per consumer. MongoDB only stores a
// final receipt. It cannot fence a second worker against a lost Valkey lease.
import (
	"context"
	"dimacron/internal/core"
	"encoding/json"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"dimacron/internal/domain"
	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/writeconcern"
)

type completionLog struct {
	*mongo.Collection
	client                *redis.Client
	active                sync.Map // token -> locally held Valkey claim
	failedACK, suppressed atomic.Int64
}

// The token protects queue cleanup only. A durable success can also retire
// an expired or replayed item with the same stable consumer/event identity.
var retire = redis.NewScript(`
local raw=redis.call('HGET','rows',ARGV[1])
if not raw then return 0 end
local r=cjson.decode(raw)
if r.consumer~=ARGV[2] or r.eventKey~=ARGV[3] then return 0 end
if ARGV[4]~='' and (r.status~='processing' or r.leaseToken~=ARGV[4]) then return 0 end
if ARGV[4]=='' and r.status=='processing' and r.lockedUntil>tonumber(ARGV[5]) then return 0 end
local identity=r.consumer..':'..r.eventKey
if redis.call('HGET','identity',identity)~=r._id then return 0 end
redis.call('HDEL','identity',identity)
redis.call('HDEL','rows',r._id)
local due='due:'..r.consumer
redis.call('ZREM',due,r._id)
local key=r.consumer..':'..r.topic
local prev=redis.call('HGET','checkpoints',key)
if redis.call('ZCARD',due)==0 and (not prev or prev<r.eventID) then
 redis.call('HSET','checkpoints',key,r.eventID)
end
return 1`)

func (s *completionLog) remove(c context.Context, r receipt, token string) {
	n, err := retire.Run(c, s.client, nil, r.ID, r.Consumer, r.EventKey, token, time.Now().UnixMilli()).Int64()
	if err != nil || n != 1 {
		s.failedACK.Add(1)
	}
}

func (s *completionLog) finish(c context.Context, f, set bson.M) (*mongo.UpdateResult, error) {
	token := f["leaseToken"].(string)
	raw, ok := s.active.LoadAndDelete(token)
	assert(ok, "unknown claim")
	r := raw.(receipt)
	assert(oid(r.ID) == f["_id"] && r.LeaseToken == token && r.LockedUntil > f["lockedUntil"].(bson.M)["$gt"].(time.Time).UnixMilli(), "invalid local claim")
	set["_id"], set["consumer"], set["topic"] = oid(r.ID), r.Consumer, r.Topic
	set["eventKey"], set["eventID"] = r.EventKey, oid(r.EventID)
	set["attempts"], set["firstAttemptAt"], set["expiresAt"] = r.Attempts, time.UnixMilli(r.FirstAttemptAt), time.UnixMilli(r.ExpiresAt)
	// Fail this synthetic run on any duplicate or persistence failure.
	// The next step is best effort and cannot roll back the committed receipt.
	_, err := s.InsertOne(c, set)
	check(err)
	s.remove(c, r, token)
	return &mongo.UpdateResult{MatchedCount: 1, ModifiedCount: 1}, nil
}

// Check the unique consumer/eventKey index in batches. A regenerated queue
// entry can have a different _id, so never rely on the claim ID for dedup.
func (s *completionLog) pending(c context.Context, d domain.Definition, rows []receipt) []receipt {
	if len(rows) == 0 {
		return rows
	}
	keys := make([]string, len(rows))
	for i, r := range rows {
		keys[i] = r.EventKey
	}
	cur, err := s.Find(c, bson.M{"consumer": d.ID, "eventKey": bson.M{"$in": keys}}, options.Find().SetProjection(bson.M{"eventKey": 1, "status": 1, "eventID": 1}))
	check(err)
	var saved []bson.M
	check(cur.All(c, &saved))
	if len(saved) == 0 {
		return rows
	}
	done := map[string]bson.ObjectID{}
	for _, doc := range saved {
		assert(doc["status"] == "succeeded", "unexpected receipt")
		done[doc["eventKey"].(string)] = doc["eventID"].(bson.ObjectID)
	}
	pending := rows[:0]
	for _, r := range rows {
		if id, ok := done[r.EventKey]; ok {
			assert(id == oid(r.EventID), "mismatched event")
			s.remove(c, r, "")
			s.suppressed.Add(1)
		} else {
			pending = append(pending, r)
		}
	}
	return pending
}

func (s *completionLog) verify(t *totals, defs []domain.Definition, tails map[string]bson.ObjectID) {
	assert(s.failedACK.Load() == 0 && s.suppressed.Load() == 0, "unexpected replay or failed cleanup")
	s.verifyState(t, defs, tails)
}
func (s *completionLog) verifyState(t *totals, defs []domain.Definition, tails map[string]bson.ObjectID) {
	s.active.Range(func(k, v any) bool { panic("unreleased claim") })
	for _, f := range []bson.M{{}, {"status": "succeeded", "attempts": 1, "completedAt": bson.M{"$type": "date"}, "expiresAt": bson.M{"$gt": time.Now()}, "firstAttemptAt": bson.M{"$type": "date"}, "leaseToken": nil, "lockedUntil": nil}} {
		n, err := s.CountDocuments(ctx, f)
		check(err)
		assert(n == int64(t.Deliveries), "incorrect receipt count", n)
	}
	checkEmptyCheckpoints(s.Database())
	for _, d := range defs {
		last, err := s.client.HGet(ctx, "checkpoints", d.ID+":"+d.Topic).Result()
		check(err)
		assert(oid(last) == tails[d.ID], "wrong checkpoint")
	}
	n, err := s.client.DBSize(ctx).Result()
	check(err)
	assert(n == 1, "Valkey should contain only checkpoints")
	valkeyStats(s.client, t)
}
func checkEmptyCheckpoints(db *mongo.Database) {
	n, err := db.Collection("domain_event_checkpoints").CountDocuments(ctx, bson.M{})
	check(err)
	assert(n == 0, "unexpected Mongo checkpoints")
}

// No automatic takeover. Compare one running and one queued delivery while
// the only server that knows their claims is offline.
func splitFailover(q *nativeQueue) {
	s := q.split
	defs := registry()
	var d domain.Definition
	for _, def := range defs {
		if def.ID == "goal-custom-contributions-v1" {
			d = def
		}
	}
	assert(d.ID != "", "missing consumer")
	for i := 9; i <= 10; i++ {
		e, _ := fixture(i, time.Now().UTC().Truncate(time.Millisecond))
		_, err := q.journal.InsertOne(ctx, e)
		check(err)
	}
	n, err := q.Dispatch(ctx, defs)
	check(err)
	assert(n == 2, "dispatch")
	durable := true
	effects := s.Database().Collection("synthetic_effects", options.Collection().SetWriteConcern(&writeconcern.WriteConcern{W: 1, Journal: &durable}))
	var downAt int64
	var claim receipt
	var pendingID string
	d.Handler = func(c context.Context, _ *core.Env, e domain.Event) error {
		assert(e.SourceEventID == "10", "wrong first delivery")
		raw, err := s.client.HGetAll(c, "rows").Result()
		check(err)
		assert(len(raw) == 2, "missing delivery")
		for _, v := range raw {
			r := decode(v)
			if r.EventID == e.ID.Hex() {
				claim = r
			} else {
				pendingID = r.ID
				assert(r.Status == "pending" && r.Attempts == 0, "missing pending sibling")
			}
		}
		assert(claim.Status == "processing" && claim.LeaseToken != "" && claim.Attempts == 1, "missing live claim")
		signalLab("claimed")
		downAt = awaitLab("down")
		checkDown()
		// Both look unfinished to a Mongo-only recovery process right now.
		count, err := s.CountDocuments(c, bson.M{})
		check(err)
		assert(count == 0, "premature Mongo writes")
		count, err = q.journal.CountDocuments(c, bson.M{"dispatchPending": false})
		check(err)
		assert(count == 2, "missing journal rows")
		_, err = effects.InsertOne(c, bson.M{"_id": e.EventKey})
		return err
	}
	r, err := q.Drain(ctx, d, observer{})
	check(err)
	assert(r.Succeeded == 1 && s.failedACK.Load() == 1, "missing failed Valkey acknowledgement")
	checkDown()
	check(effects.FindOne(ctx, bson.M{"_id": claim.EventKey}).Err())
	check(s.FindOne(ctx, bson.M{"_id": oid(claim.ID), "consumer": d.ID, "eventKey": claim.EventKey, "status": "succeeded", "attempts": 1}).Err())
	completedMs := time.Now().UnixMilli() - downAt
	blocked, err := q.Drain(ctx, d, observer{})
	assert(err != nil && blocked.Succeeded == 0, "new claims must stop while Valkey is unavailable")
	journalOffline(q.journal)
	count, err := s.CountDocuments(ctx, bson.M{})
	check(err)
	assert(count == 1, "unexpected work during outage")
	signalLab("restart")
	upAt := awaitLab("up")
	assert(upAt-downAt >= 60000, "short outage")
	// Confirm the old claim is actually eligible for redelivery, with both
	// the lease and the pending sibling recovered from the append-only file.
	inspect := openValkey(true)
	defer inspect.Close()
	restored, err := readyDeliveries.Run(ctx, inspect, []string{"due:" + d.ID}, time.Now().UnixMilli(), 2).StringSlice()
	check(err)
	assert(len(restored) == 2, "missing queue after restart")
	var stale, pending bool
	for _, raw := range restored {
		item := decode(raw)
		if item.ID == claim.ID {
			stale = item.Status == "processing" && item.LeaseToken == claim.LeaseToken && item.Attempts == 1 && item.LockedUntil == claim.LockedUntil && item.LockedUntil <= time.Now().UnixMilli()
		} else {
			pending = item.ID == pendingID && item.Status == "pending" && item.Attempts == 0
		}
	}
	assert(stale && pending, "did not restore stale claim and pending sibling")
	// Do not replace the worker client. Allow a stale connection to fail.
	deadline := time.Now().Add(5 * time.Second)
	for s.client.Ping(ctx).Err() != nil {
		assert(time.Now().Before(deadline), "failed to reconnect")
		time.Sleep(100 * time.Millisecond)
	}
	tails, elapsed, aged := drainOutage(q, q.journal, defs)
	assert(s.failedACK.Load() == 1 && s.suppressed.Load() == 1, "lost ACK or replay mismatch")
	// Force redispatch from history under a fresh Valkey ID. Even with
	// the original lease gone, the consumer/event key must prevent replay.
	_, err = q.journal.UpdateOne(ctx, bson.M{"eventKey": claim.EventKey}, bson.M{"$set": bson.M{"dispatchPending": true}})
	check(err)
	n, err = q.Dispatch(ctx, defs)
	check(err)
	assert(n == 1, "redispatch")
	fresh, err := s.client.HGet(ctx, "identity", d.ID+":"+claim.EventKey).Result()
	check(err)
	assert(fresh != claim.ID, "expected new delivery ID")
	d.Handler = func(context.Context, *core.Env, domain.Event) error { panic("duplicate effect on redispatch") }
	replay, err := q.Drain(ctx, d, observer{})
	check(err)
	assert(replay.Succeeded == 0 && s.suppressed.Load() == 2 && s.failedACK.Load() == 1, "redispatch guard")
	s.verifyState(&totals{Deliveries: 3122}, defs, tails)
	check(s.FindOne(ctx, bson.M{"_id": oid(claim.ID), "eventKey": claim.EventKey, "attempts": 1}).Err())
	check(json.NewEncoder(os.Stdout).Encode(map[string]any{
		"valkeyOfflineMs": upAt - downAt, "claimCompletionVerifiedMs": completedMs, "failedValkeyACK": s.failedACK.Load(),
		"dispatchedWithoutReceiptsBeforeCompletion": 2, "journaledDuringOutage": 1200, "newDeliveriesDuringOutage": 0,
		"staleClaimsSuppressed": 1, "freshIDReplaysSuppressed": 1, "newDrainBlocked": true, "previouslyPendingCompleted": 1, "newDeliveriesCaughtUp": 3120, "catchUpMs": elapsed.Milliseconds(),
		"followsAtLeast60sOld": aged, "totalFollows": 120, "verifiedCompletions": 3122,
	}))
}

// A worker crash before the handler leaves one completion in MongoDB and
// one active lease in Valkey. Inspect both before any history scan.
func (s *completionLog) interrupted(d domain.Definition) receipt {
	rows, err := s.client.HGetAll(ctx, "rows").Result()
	check(err)
	assert(len(rows) == 1, "expected one interrupted claim")
	var r receipt
	for _, raw := range rows {
		r = decode(raw)
	}
	assert(r.Status == "processing" && r.LeaseToken != "" && r.Attempts == 1 && r.Consumer == d.ID && r.FirstAttemptAt > 0, "invalid interrupted claim")
	score, err := s.client.ZScore(ctx, "due:"+d.ID, r.ID).Result()
	check(err)
	assert(int64(score) == r.LockedUntil, "missing lease schedule")
	last, err := s.client.HGet(ctx, "checkpoints", d.ID+":"+d.Topic).Result()
	check(err)
	n, err := s.CountDocuments(ctx, bson.M{})
	check(err)
	assert(n == 1 && last != r.EventID, "expected only sibling completion")
	check(s.FindOne(ctx, bson.M{"eventID": oid(last), "consumer": d.ID, "status": "succeeded", "attempts": 1}).Err())
	return r
}
