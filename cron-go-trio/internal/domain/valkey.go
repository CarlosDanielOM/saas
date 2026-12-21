package domain

import (
	"context"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// Each consumer processes one snapshot at a time. Keep the original bytes:
// marshalling the same BSON map again need not preserve its field order.
type queueItem struct {
	Doc bson.M
	raw string
	d   delivery
}

type valkeyQueue struct {
	client interface {
		redis.Scripter
		HGet(context.Context, string, string) *redis.StringCmd
	}
	prefix string
}

func newValkeyQueue(c *redis.Client, database string) *valkeyQueue {
	return &valkeyQueue{client: c, prefix: "domain-events:v1:" + database + ":"}
}

type queueItemKey struct{}

func withQueueItem(ctx context.Context, item *queueItem) context.Context {
	return context.WithValue(ctx, queueItemKey{}, item)
}

func currentItem(ctx context.Context) (*queueItem, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	item, _ := ctx.Value(queueItemKey{}).(*queueItem)
	if item == nil {
		return nil, errors.New("missing domain delivery snapshot")
	}
	return item, nil
}

func queuedDelivery(ctx context.Context, consumer string, e Event) (delivery, error) {
	item, err := currentItem(ctx)
	if err != nil {
		return delivery{}, err
	}
	if item.Doc["consumer"] != consumer || item.d.EventID != e.ID || item.Doc["eventKey"] != e.EventKey || item.Doc["topic"] != e.Topic {
		return delivery{}, errors.New("domain delivery does not match journal")
	}
	return item.d, nil
}

func (item *queueItem) field() string {
	return str(item.Doc["consumer"]) + ":" + item.d.EventID.Hex()
}

func queueSnapshot(row bson.M, raw string) (*queueItem, error) {
	item := &queueItem{Doc: row, raw: raw}
	data := []byte(raw)
	if row == nil {
		if err := bson.Unmarshal(data, &item.Doc); err != nil {
			return nil, err
		}
	}
	if err := bson.Unmarshal(data, &item.d); err != nil {
		return nil, err
	}
	if item.d.ID.IsZero() || item.d.EventID.IsZero() || !texts(item.Doc, "consumer", "topic") {
		return nil, errors.New("invalid domain delivery identity")
	}
	return item, nil
}

func encodeItem(row bson.M) (*queueItem, error) {
	raw, err := bson.Marshal(row)
	if err != nil {
		return nil, err
	}
	return queueSnapshot(row, string(raw))
}

// Both deadlines must have passed, including on rows from the legacy store.
func (item *queueItem) due() int64 {
	if !item.d.LockedUntil.IsZero() || !item.d.NextAttempt.IsZero() {
		return max(item.d.LockedUntil.UnixMilli(), item.d.NextAttempt.UnixMilli())
	}
	// Newly dispatched work must not keep jumping ahead of overdue retries.
	switch at := item.Doc["updatedAt"].(type) {
	case time.Time:
		return at.UnixMilli()
	case bson.DateTime:
		return int64(at)
	}
	return 0
}

func (item *queueItem) terminal() bool {
	return oneOf(item.d.Status, "succeeded", "dead", "skipped")
}

const queueBatch = 500

// Keep dirty rows in insertion order, independent of consumer names or clocks.
// Only replayed rows need a generation index. Lua never interprets BSON.
var enqueueRows = redis.NewScript(`
local imported = ARGV[1] == '1'
local seq = 0
if not imported then
    local tail = redis.call('ZREVRANGE',KEYS[2],0,0,'WITHSCORES')
    seq = tonumber(tail[2]) or 0
end
local count = redis.call('HLEN',KEYS[1])
local added = 0
for i=2,#ARGV,4 do
    local field,raw,due,replay = ARGV[i],ARGV[i+1],ARGV[i+2],tonumber(ARGV[i+3])
    local schedule = KEYS[4+(i-2)/4]
    local fresh = redis.call('HEXISTS',KEYS[1],field) == 0
    -- Leave overflow in the journal. Keep scheduling unrelated consumers.
    if (fresh and count < 50000 and redis.call('ZCARD',schedule) < 10000) or
       (not fresh and replay > 0 and replay > tonumber(redis.call('HGET',KEYS[3],field) or '0')) then
        redis.call('HSET',KEYS[1],field,raw)
        if fresh then count = count+1 end
        if replay > 0 then redis.call('HSET',KEYS[3],field,replay) end
        redis.call('ZADD',schedule,due,field)
        if imported then
            -- A restored snapshot is already durable. Only a subsequent
            -- mutation needs projection, including for an admin reset.
            redis.call('ZREM',KEYS[2],field)
        else
            seq = seq+1
            redis.call('ZADD',KEYS[2],seq,field)
        end
        added = added+1
    end
end
return added`)

func (q *valkeyQueue) enqueue(ctx context.Context, docs []bson.M, imported bool) (int, error) {
	added := 0
	for batch := range slices.Chunk(docs, queueBatch) {
		keys := []string{q.prefix + "rows", q.prefix + "dirty", q.prefix + "replays"}
		args := make([]any, 1, 1+len(batch)*4)
		args[0] = imported
		for _, row := range batch {
			if row == nil {
				return added, errors.New("missing domain delivery row")
			}
			if !has(row, "_id") {
				row = maps.Clone(row)
				row["_id"] = bson.NewObjectID()
			}
			item, err := encodeItem(row)
			if err != nil {
				return added, err
			}
			if !oneOf(item.d.Status, "pending", "processing", "retry") {
				return added, errors.New("cannot queue inactive domain delivery")
			}
			replay, ok := number(row["replayCount"])
			if has(row, "replayCount") && (!ok || !validCount(replay, 0)) {
				return added, errors.New("invalid domain delivery replay count")
			}
			keys = append(keys, q.prefix+"due:"+str(row["consumer"]))
			args = append(args, item.field(), item.raw, item.due(), int64(replay))
		}
		n, err := enqueueRows.Run(ctx, q.client, keys, args...).Int()
		if err != nil {
			return added, err
		}
		added += n
	}
	return added, nil
}

// Probe identities and replay generations before fetching full Mongo rows.
// Admission checks them again atomically in case a consumer made progress.
var recoveryGaps = redis.NewScript(`
local missing={}
for i=1,#ARGV,2 do
    if redis.call('HEXISTS',KEYS[1],ARGV[i])==0 or
       tonumber(ARGV[i+1])>tonumber(redis.call('HGET',KEYS[2],ARGV[i]) or '0') then
        missing[#missing+1]=(i-1)/2
    end
end
return missing`)

func (q *valkeyQueue) missing(ctx context.Context, rows []bson.M) ([]bson.ObjectID, error) {
	if len(rows) == 0 {
		return nil, nil
	}
	args := make([]any, 0, len(rows)*2)
	for _, r := range rows {
		id, ok := r["eventID"].(bson.ObjectID)
		if !ok {
			return nil, errors.New("missing delivery eventID")
		}
		args = append(args, str(r["consumer"])+":"+id.Hex(), replayGeneration(r))
	}
	indexes, err := recoveryGaps.Run(ctx, q.client, []string{q.prefix + "rows", q.prefix + "replays"}, args...).Int64Slice()
	if err != nil {
		return nil, err
	}
	ids := make([]bson.ObjectID, len(indexes))
	for i, index := range indexes {
		if index < 0 || index >= int64(len(rows)) {
			return nil, errors.New("invalid recovery index")
		}
		id, ok := rows[index]["_id"].(bson.ObjectID)
		if !ok {
			return nil, errors.New("invalid domain receipt ID")
		}
		ids[i] = id
	}
	return ids, nil
}

// Read the index and its bounded set of snapshots at the same instant.
var readRows = redis.NewScript(`
local fields = redis.call('ZRANGEBYSCORE',KEYS[2],'-inf',ARGV[1],'LIMIT',0,ARGV[2])
local rows = {}
for i,field in ipairs(fields) do
    local raw = redis.call('HGET',KEYS[1],field)
    if not raw then return redis.error_reply('missing indexed domain delivery') end
    rows[2*i-1],rows[2*i] = field,raw
end
return rows`)

func (q *valkeyQueue) read(ctx context.Context, index string, through any, limit int) ([]*queueItem, error) {
	if limit <= 0 {
		return nil, nil
	}
	values, err := readRows.Run(ctx, q.client, []string{q.prefix + "rows", q.prefix + index}, through, min(limit, queueBatch)).StringSlice()
	if err != nil {
		return nil, err
	}
	if len(values)%2 != 0 {
		return nil, errors.New("incomplete domain delivery snapshot")
	}
	items := make([]*queueItem, 0, len(values)/2)
	for i := 0; i < len(values); i += 2 {
		item, err := queueSnapshot(nil, values[i+1])
		if err != nil {
			return nil, err
		}
		if values[i] != item.field() {
			return nil, errors.New("domain delivery index mismatch")
		}
		items = append(items, item)
	}
	return items, nil
}

func (q *valkeyQueue) ready(ctx context.Context, consumer string, now time.Time, limit int) ([]*queueItem, error) {
	return q.read(ctx, "due:"+consumer, now.UnixMilli(), limit)
}
func (q *valkeyQueue) dirty(ctx context.Context, limit int) ([]*queueItem, error) {
	return q.read(ctx, "dirty", "+inf", limit)
}

var retireRows = redis.NewScript(`
for i=1,#ARGV,3 do
    local field = ARGV[i]
    if redis.call('HGET',KEYS[1],field) == ARGV[i+1] then
        redis.call('ZREM',KEYS[2],field)
        if ARGV[i+2] == '1' then
            redis.call('HDEL',KEYS[1],field)
            redis.call('HDEL',KEYS[3],field)
            redis.call('ZREM',KEYS[4+(i-1)/3],field)
        end
    end
end
return 1`)

func (q *valkeyQueue) archived(ctx context.Context, items []*queueItem) error {
	return q.retire(ctx, items, false)
}

// A newer Mongo snapshot or terminal receipt supersedes this exact row.
func (q *valkeyQueue) discard(ctx context.Context, items []*queueItem) error {
	return q.retire(ctx, items, true)
}

func (q *valkeyQueue) retire(ctx context.Context, items []*queueItem, discard bool) error {
	for batch := range slices.Chunk(items, queueBatch) {
		keys := []string{q.prefix + "rows", q.prefix + "dirty", q.prefix + "replays"}
		args := make([]any, 0, len(batch)*3)
		for _, item := range batch {
			keys = append(keys, q.prefix+"due:"+str(item.Doc["consumer"]))
			args = append(args, item.field(), item.raw, discard || item.terminal())
		}
		if err := retireRows.Run(ctx, q.client, keys, args...).Err(); err != nil {
			return err
		}
	}
	return nil
}

var advanceCheckpoint = redis.NewScript(`
local old = redis.call('HGET',KEYS[1],ARGV[1])
if not old or old < ARGV[2] then redis.call('HSET',KEYS[1],ARGV[1],ARGV[2]) end
return 1`)

func (q *valkeyQueue) advance(ctx context.Context, consumer, topic string, id bson.ObjectID) error {
	return advanceCheckpoint.Run(ctx, q.client, []string{q.prefix + "checkpoints"}, consumer+":"+topic, id.Hex()).Err()
}

func (q *valkeyQueue) checkpoint(ctx context.Context, consumer, topic string) (bson.ObjectID, error) {
	value, err := q.client.HGet(ctx, q.prefix+"checkpoints", consumer+":"+topic).Result()
	if errors.Is(err, redis.Nil) {
		return bson.NilObjectID, nil
	}
	if err != nil {
		return bson.NilObjectID, err
	}
	return bson.ObjectIDFromHex(value)
}

// Match the two predicates built in lease.go against the exact snapshot passed
// to Lua. For journal_missing, Drain also pins the original status and token.
func (item *queueItem) matches(filter bson.M, now time.Time) bool {
	d := item.d
	if filter["_id"] != d.ID {
		return false
	}
	if guard, ok := filter["lockedUntil"].(bson.M); ok {
		at, ok := guard["$gt"].(time.Time)
		return ok && d.Status == "processing" && filter["status"] == d.Status &&
			d.Token != nil && *d.Token != "" && filter["leaseToken"] == *d.Token &&
			d.LockedUntil.After(at) && d.LockedUntil.After(now)
	}
	if !oneOf(d.Status, "pending", "processing", "retry") {
		return false
	}
	// Use the original available() cutoff even if a deadline has passed
	// between constructing the filter and issuing the write.
	conditions := array(filter["$and"])
	if len(conditions) != 2 || !dueBy(doc(conditions[0]), "lockedUntil", d.LockedUntil, now) ||
		!dueBy(doc(conditions[1]), "nextAttemptAt", d.NextAttempt, now) {
		return false
	}
	if condition, ok := filter["attempts"].(bson.M); ok {
		if limit, ok := condition["$lt"].(int); ok && d.Attempts >= limit {
			return false
		}
		if limit, ok := condition["$gte"].(int); ok && d.Attempts < limit {
			return false
		}
	}
	if status, ok := filter["status"].(string); ok {
		if d.Status != status || !has(filter, "leaseToken") {
			return false
		}
		switch token := filter["leaseToken"].(type) {
		case *string:
			return token == nil && d.Token == nil || token != nil && d.Token != nil && *token == *d.Token
		case string:
			return d.Token != nil && *d.Token == token
		case nil:
			return d.Token == nil
		default:
			return false
		}
	}
	return slices.Contains(array(doc(filter["status"])["$in"]), any(d.Status)) && !has(filter, "leaseToken")
}

func dueBy(condition bson.M, key string, deadline, now time.Time) bool {
	branches := array(condition["$or"])
	if len(branches) != 2 {
		return false
	}
	cutoff, ok := doc(doc(branches[1])[key])["$lte"].(time.Time)
	return ok && !deadline.After(cutoff) && !deadline.After(now)
}

// A correct token alone is insufficient if a completion or renewal sat in a
// socket until its lease expired. Check the deadline again at the actual CAS.
var mutateRow = redis.NewScript(`
local field = ARGV[1]
if redis.call('HGET',KEYS[1],field) ~= ARGV[2] then return 0 end
local deadline = tonumber(ARGV[5])
if deadline > 0 then
    local t = redis.call('TIME')
    if t[1]*1000 + math.floor(t[2]/1000) >= deadline then return 0 end
end
local tail = redis.call('ZREVRANGE',KEYS[2],0,0,'WITHSCORES')
redis.call('HSET',KEYS[1],field,ARGV[3])
redis.call('ZADD',KEYS[2],(tonumber(tail[2]) or 0)+1,field)
if ARGV[4] == '' then
    redis.call('ZREM',KEYS[3],field)
else
    redis.call('ZADD',KEYS[3],ARGV[4],field)
end
return 1`)

func (q *valkeyQueue) mutate(ctx context.Context, filter, set bson.M, inc int, now time.Time) (delivery, bool, error) {
	item, err := currentItem(ctx)
	if err != nil || !item.matches(filter, now) {
		return delivery{}, false, err
	}
	row := maps.Clone(item.Doc)
	maps.Copy(row, set)
	rev, _ := number(row["queueRevision"])
	row["queueRevision"] = int64(rev) + 1
	if inc != 0 {
		row["attempts"] = item.d.Attempts + inc
	}
	next, err := encodeItem(row)
	if err != nil {
		return delivery{}, false, err
	}
	var due any = ""
	if !next.terminal() {
		due = next.due()
	}
	var deadline time.Time
	if has(filter, "lockedUntil") {
		deadline = item.d.LockedUntil
	} else if next.d.Status == "processing" {
		deadline = next.d.LockedUntil
	}
	if end, ok := ctx.Deadline(); ok && (deadline.IsZero() || end.Before(deadline)) {
		deadline = end
	}
	keys := []string{q.prefix + "rows", q.prefix + "dirty", q.prefix + "due:" + str(item.Doc["consumer"])}
	if err := ctx.Err(); err != nil {
		return delivery{}, false, err
	}
	var deadlineMS int64
	if !deadline.IsZero() {
		deadlineMS = deadline.UnixMilli()
	}
	n, err := mutateRow.Run(ctx, q.client, keys, item.field(), item.raw, next.raw, due, deadlineMS).Int64()
	if err != nil || n != 1 {
		return delivery{}, false, err
	}
	*item = *next
	return item.d, true, nil
}
