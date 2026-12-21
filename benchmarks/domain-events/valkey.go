package main

// Benchmark-only adapter for the exact operations in the success and interrupted
// claim workloads. Keep the production dispatcher, handler invocation, history
// scan, attempt policy and lease code, including repeated calls to ensure.
import (
	"context"
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"dimacron/internal/domain"
	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

type queues struct {
	*mongo.Collection // existing index setup only
	c                 *redis.Client
	checkpoints       bool
	finish            *redis.Script
	split             *completionLog
}

// Count commands sent by the client, not inner script operations.
type meter struct{}

func (meter) DialHook(next redis.DialHook) redis.DialHook { return next }
func (meter) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}
func (meter) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		if measuring.Load() {
			v, _ := commands.LoadOrStore("valkey."+cmd.Name(), new(atomic.Int64))
			v.(*atomic.Int64).Add(1)
		}
		return next(ctx, cmd)
	}
}

func openValkey(resume bool) *redis.Client {
	opts := &redis.Options{Addr: "127.0.0.1:6379", MaxRetries: -1, Protocol: 2, ReadTimeout: 30 * time.Second}
	if os.Getenv("QUEUE_BACKEND") == "hybrid" || os.Getenv("QUEUE_BACKEND") == "split" {
		opts.ReadTimeout, opts.WriteTimeout, opts.DialTimeout = 250*time.Millisecond, 250*time.Millisecond, 250*time.Millisecond
	}
	c := redis.NewClient(opts)
	c.AddHook(meter{})
	settings := map[string]string{"maxmemory": "2147483648", "appendonly": "yes", "appendfsync": "always", "maxmemory-policy": "noeviction", "save": "", "auto-aof-rewrite-percentage": "0"}
	if os.Getenv("QUEUE_BACKEND") != "valkey" {
		if os.Getenv("QUEUE_BACKEND") != "native-sync" {
			settings["appendfsync"] = "everysec"
		}
		settings["save"] = "3600 1 300 100 60 10000"
		settings["auto-aof-rewrite-percentage"] = "100"
		settings["auto-aof-rewrite-min-size"] = "67108864"
		settings["no-appendfsync-on-rewrite"] = "no"
		settings["aof-use-rdb-preamble"] = "yes"
	}
	for k, want := range settings {
		cfg, err := c.ConfigGet(ctx, k).Result()
		check(err)
		assert(cfg[k] == want, "unexpected Valkey setting ", k)
	}
	if !resume {
		n, err := c.DBSize(ctx).Result()
		check(err)
		assert(n == 0, "expected empty Valkey")
	}
	return c
}
func install(db *mongo.Database, s *domain.Store, optimized, resume bool, split *completionLog) *redis.Client {
	c := openValkey(resume)
	for _, script := range []*redis.Script{ensureDelivery, claimDelivery, completeDelivery, readyDeliveries, advanceCheckpoint} {
		check(script.Load(ctx, c).Err())
	}
	finish := completeDelivery
	if optimized {
		finish = completeAndAdvance
		check(enqueueBatch.Load(ctx, c).Err())
		check(finish.Load(ctx, c).Err())
	}
	if split != nil {
		split.client = c
		check(retire.Load(ctx, c).Err())
	}
	s.BenchmarkQueues(&queues{Collection: db.Collection("domain_event_deliveries"), c: c, finish: finish, split: split}, &queues{Collection: db.Collection("domain_event_checkpoints"), c: c, checkpoints: true})
	return c
}

var ensureDelivery = redis.NewScript(`
local id=redis.call('HGET','identity',ARGV[1])
if id then return redis.call('HGET','rows',id) end
redis.call('HSET','identity',ARGV[1],ARGV[2])
redis.call('HSET','rows',ARGV[2],ARGV[3])
redis.call('ZADD',KEYS[1],ARGV[4],ARGV[2])
return ARGV[3]`)

var readyDeliveries = redis.NewScript(`
local ids=redis.call('ZRANGEBYSCORE',KEYS[1],'-inf',ARGV[1],'LIMIT',0,ARGV[2])
if #ids==0 then return {} end
return redis.call('HMGET','rows',unpack(ids))`)

var claimDelivery = redis.NewScript(`
local r=cjson.decode(redis.call('HGET','rows',ARGV[1]))
local now=tonumber(ARGV[2])
if r.status~='pending' and not (r.status=='processing' and r.lockedUntil<=now) then return false end
if r.attempts>=tonumber(ARGV[3]) then return false end
r.status='processing'
r.attempts=r.attempts+1
r.updatedAt=now
r.lockedUntil=tonumber(ARGV[4])
r.firstAttemptAt=tonumber(ARGV[5])
r.leaseToken=ARGV[6]
local encoded=cjson.encode(r)
redis.call('HSET','rows',ARGV[1],encoded)
redis.call('ZADD','due:'..r.consumer,r.lockedUntil,ARGV[1])
return encoded`)

const completeBody = `
local r=cjson.decode(redis.call('HGET','rows',ARGV[1]))
if r.status~='processing' or r.leaseToken~=ARGV[2] or r.lockedUntil<=tonumber(ARGV[3]) then return 0 end
for k,v in pairs(cjson.decode(ARGV[4])) do r[k]=v end
redis.call('HSET','rows',ARGV[1],cjson.encode(r))
redis.call('ZREM','due:'..r.consumer,ARGV[1])
`

var completeDelivery = redis.NewScript(completeBody + `return 1`)

var advanceCheckpoint = redis.NewScript(`
local prev=redis.call('HGET','checkpoints',ARGV[1])
if not prev or prev<ARGV[2] then redis.call('HSET','checkpoints',ARGV[1],ARGV[2]) end
return 1`)

type receipt struct {
	mongoRow                                               bson.M
	ID                                                     string `json:"_id"`
	EventID, EventKey, Status, Consumer, Topic, LeaseToken string
	ExpiresAt                                              int64
	Attempts                                               int
	FirstAttemptAt, LockedUntil                            int64
}

func oid(s string) bson.ObjectID { id, err := bson.ObjectIDFromHex(s); check(err); return id }
func decode(raw string) receipt  { var r receipt; check(json.Unmarshal([]byte(raw), &r)); return r }
func (r receipt) doc() bson.M {
	d := bson.M{"_id": oid(r.ID), "eventID": oid(r.EventID), "attempts": r.Attempts, "status": r.Status}
	if r.LockedUntil > 0 {
		d["lockedUntil"] = time.UnixMilli(r.LockedUntil)
		d["leaseToken"] = r.LeaseToken
	}
	if r.FirstAttemptAt > 0 {
		d["firstAttemptAt"] = time.UnixMilli(r.FirstAttemptAt)
	}
	return d
}
func encode(fields bson.M) string {
	data := map[string]any{}
	for k, v := range fields {
		switch value := v.(type) {
		case time.Time:
			data[k] = value.UnixMilli()
		case bson.ObjectID:
			data[k] = value.Hex()
		default:
			data[k] = v
		}
	}
	b, err := json.Marshal(data)
	check(err)
	return string(b)
}
func bookmark(f bson.M) string { return f["consumer"].(string) + ":" + f["topic"].(string) }

func (q *queues) FindOne(c context.Context, filter any, _ ...options.Lister[options.FindOneOptions]) *mongo.SingleResult {
	assert(q.checkpoints, "unexpected delivery lookup")
	val, err := q.c.HGet(c, "checkpoints", bookmark(filter.(bson.M))).Result()
	if err == redis.Nil {
		return mongo.NewSingleResultFromDocument(bson.M{}, mongo.ErrNoDocuments, nil)
	}
	check(err)
	return mongo.NewSingleResultFromDocument(bson.M{"lastEventID": oid(val)}, nil, nil)
}

func (q *queues) Find(c context.Context, filter any, opts ...options.Lister[options.FindOptions]) (*mongo.Cursor, error) {
	f := filter.(bson.M)
	assert(!q.checkpoints, "unexpected checkpoint scan")
	o := options.FindOptions{}
	for _, opt := range opts {
		for _, apply := range opt.List() {
			check(apply(&o))
		}
	}
	assert(o.Limit != nil && *o.Limit == 100, "unexpected batch")
	now := f["$or"].(bson.A)[1].(bson.M)["nextAttemptAt"].(bson.M)["$lte"].(time.Time)
	rows, err := readyDeliveries.Run(c, q.c, []string{"due:" + f["consumer"].(string)}, now.UnixMilli(), *o.Limit).StringSlice()
	check(err)
	docs := make([]any, len(rows))
	for i, raw := range rows {
		d := decode(raw)
		assert(d.Topic == f["topic"] && d.Consumer == f["consumer"], "incorrect route")
		docs[i] = d.doc()
	}
	return mongo.NewCursorFromDocuments(docs, nil, nil)
}

func (q *queues) FindOneAndUpdate(c context.Context, filter, update any, _ ...options.Lister[options.FindOneAndUpdateOptions]) *mongo.SingleResult {
	f, u := filter.(bson.M), update.(bson.M)
	assert(!q.checkpoints, "unexpected checkpoint mutation")
	var cmd *redis.Cmd
	if init, ok := u["$setOnInsert"].(bson.M); ok {
		if r, ok := c.Value(readyReceipt{}).(receipt); ok {
			// Native Drain already read this row. The next Lua claim still checks
			// availability and the attempt budget against current Valkey state.
			assert(f["consumer"] == r.Consumer && f["eventKey"] == r.EventKey && init["eventID"] == oid(r.EventID), "wrong receipt")
			return mongo.NewSingleResultFromDocument(r.doc(), nil, nil)
		}
		if q.split != nil {
			// History and tail scans may bypass the ready batch.
			var saved bson.M
			err := q.split.FindOne(c, f).Decode(&saved)
			if err == nil {
				return mongo.NewSingleResultFromDocument(saved, nil, nil)
			}
			if err != mongo.ErrNoDocuments {
				return mongo.NewSingleResultFromDocument(bson.M{}, err, nil)
			}
		}
		id := bson.NewObjectID()
		init["_id"] = id
		consumer := f["consumer"].(string)
		cmd = ensureDelivery.Run(c, q.c, []string{"due:" + consumer}, consumer+":"+f["eventKey"].(string), id.Hex(), encode(init), init["updatedAt"].(time.Time).UnixMilli())
	} else {
		set := u["$set"].(bson.M)
		assert(set["status"] == "processing", "unexpected claim")
		cmd = claimDelivery.Run(c, q.c, nil, f["_id"].(bson.ObjectID).Hex(), set["updatedAt"].(time.Time).UnixMilli(), f["attempts"].(bson.M)["$lt"], set["lockedUntil"].(time.Time).UnixMilli(), set["firstAttemptAt"].(time.Time).UnixMilli(), set["leaseToken"])
	}
	raw, err := cmd.Text()
	if err == redis.Nil {
		return mongo.NewSingleResultFromDocument(bson.M{}, mongo.ErrNoDocuments, nil)
	}
	check(err)
	r := decode(raw)
	if q.split != nil && r.Status == "processing" && u["$setOnInsert"] == nil {
		q.split.active.Store(r.LeaseToken, r)
	}
	return mongo.NewSingleResultFromDocument(r.doc(), nil, nil)
}

func (q *queues) UpdateOne(c context.Context, filter, update any, _ ...options.Lister[options.UpdateOneOptions]) (*mongo.UpdateResult, error) {
	f, u := filter.(bson.M), update.(bson.M)
	var cmd *redis.Cmd
	if q.checkpoints {
		cmd = advanceCheckpoint.Run(c, q.c, nil, bookmark(f), u["$max"].(bson.M)["lastEventID"].(bson.ObjectID).Hex())
	} else {
		set := u["$set"].(bson.M)
		assert(set["status"] == "succeeded" && f["status"] == "processing", "unsupported synthetic outcome ", set["status"])
		if q.split != nil {
			return q.split.finish(c, f, set)
		}
		cmd = q.finish.Run(c, q.c, nil, f["_id"].(bson.ObjectID).Hex(), f["leaseToken"], f["lockedUntil"].(bson.M)["$gt"].(time.Time).UnixMilli(), encode(set))
	}
	n, err := cmd.Int64()
	check(err)
	return &mongo.UpdateResult{MatchedCount: n, ModifiedCount: n}, nil
}

func (q *queues) UpdateMany(context.Context, any, any, ...options.Lister[options.UpdateManyOptions]) (*mongo.UpdateResult, error) {
	panic("unexpected multi-update")
}

func verifyQueues(c *redis.Client, n int, defs []domain.Definition, tails map[string]bson.ObjectID, t *totals, resumedID string) {
	for key, want := range map[string]int{"rows": n, "identity": n, "checkpoints": len(defs)} {
		got, err := c.HLen(ctx, key).Result()
		check(err)
		assert(int(got) == want, key, got, want)
	}
	for _, d := range defs {
		size, err := c.ZCard(ctx, "due:"+d.ID).Result()
		check(err)
		assert(size == 0, "unfinished deliveries")
		last, err := c.HGet(ctx, "checkpoints", d.ID+":"+d.Topic).Result()
		check(err)
		assert(oid(last) == tails[d.ID], "incorrect checkpoint ", d.ID)
	}
	// Read back every persisted outcome independently of the handler counters.
	var cursor uint64
	// A scan may repeat fields while a hash is rehashing.
	seen := make(map[bson.ObjectID]struct{}, n)
	for {
		fields, next, err := c.HScan(ctx, "rows", cursor, "*", 1000).Result()
		check(err)
		for i := 0; i < len(fields); i += 2 {
			r := decode(fields[i+1])
			attempts := 1
			if r.ID == resumedID {
				attempts = 2
			}
			assert(r.ID == fields[i] && r.Status == "succeeded" && r.Attempts == attempts && r.LockedUntil == 0 && r.LeaseToken == "", "unexpected receipt")
			seen[oid(r.ID)] = struct{}{}
		}
		if next == 0 {
			break
		}
		cursor = next
	}
	assert(len(seen) == n, "receipt count", len(seen))
	valkeyStats(c, t)
}
func valkeyStats(c *redis.Client, t *totals) {
	info, err := c.Info(ctx, "memory", "stats", "persistence").Result()
	check(err)
	values := map[string]string{}
	for _, line := range strings.Split(info, "\r\n") {
		k, v, ok := strings.Cut(line, ":")
		if ok {
			values[k] = v
		}
	}
	assert(values["aof_last_write_status"] == "ok" && values["evicted_keys"] == "0", "persistence or eviction failure")
	assert(values["aof_last_bgrewrite_status"] == "ok" && values["rdb_last_bgsave_status"] == "ok", "background persistence failure")
	t.ValkeyRewrites, err = strconv.Atoi(values["aof_rewrites"])
	check(err)
	t.ValkeySnapshots, err = strconv.Atoi(values["rdb_saves"])
	check(err)
	t.ValkeyBytes, err = strconv.ParseInt(values["used_memory"], 10, 64)
	check(err)
	t.ValkeyAOFBytes, err = strconv.ParseInt(values["aof_current_size"], 10, 64)
	check(err)
}

func recoveryRows(c *redis.Client) (receipt, receipt) {
	all, err := c.HGetAll(ctx, "rows").Result()
	check(err)
	assert(len(all) == 2, "wrong recovery row count")
	var a, b receipt
	for _, s := range all {
		r := decode(s)
		if r.Attempts == 1 && r.Status == "succeeded" {
			a = r
		} else {
			b = r
		}
	}
	assert(a.ID != "" && b.ID != "", "unexpected recovery pair")
	return a, b
}

func checkMongoQueuesEmpty(db *mongo.Database) {
	for _, name := range []string{"domain_event_deliveries", "domain_event_checkpoints"} {
		n, err := db.Collection(name).CountDocuments(ctx, bson.M{})
		check(err)
		assert(n == 0, "unexpected MongoDB queue writes in ", name)
	}
}
