package domain

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"slices"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// queueItem is a delivery as this process last saw it. Every write compares
// it with the stored row, and then takes over exactly what it stored.
type queueItem struct {
	snapshot
	field string // of the rows hash and of every index
	// The state before a claim whose handler hasn't started yet.
	prior *snapshot
	// Prepares the next delivery's claim, to travel with this one's completion.
	follow func(now time.Time) (rowWrite, bool)
}

type valkeyQueue struct {
	client redis.Scripter
	prefix string
}

func newValkeyQueue(c *redis.Client, database string) *valkeyQueue {
	return &valkeyQueue{client: c, prefix: "domain-events:v1:" + database + ":"}
}

func (q *valkeyQueue) keys(names ...string) []string {
	for i := range names {
		names[i] = q.prefix + names[i]
	}
	return names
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
	if !item.matches(consumer, &e) {
		return delivery{}, errors.New("domain delivery does not match journal")
	}
	if item.prior != nil {
		return item.prior.d, nil
	}
	return item.d, nil
}

func deliveryField(consumer string, event bson.ObjectID) string { return consumer + ":" + event.Hex() }

func (item *queueItem) receipt() receiptKey { return receiptKey{item.consumer, item.eventKey} }
func sortItems(items []*queueItem) {
	slices.SortFunc(items, func(a, b *queueItem) int {
		return cmp.Or(cmp.Compare(a.consumer, b.consumer), bytes.Compare(a.d.EventID[:], b.d.EventID[:]))
	})
}

func newQueueItem(raw bson.Raw) (*queueItem, error) {
	s, err := decodeSnapshot(raw)
	if err != nil {
		return nil, err
	}
	if s.bad != "" {
		return nil, errors.New("invalid domain delivery field " + s.bad)
	}
	if s.d.ID.IsZero() || s.d.EventID.IsZero() || !text(s.consumer) || !text(s.topic) {
		return nil, errors.New("invalid domain delivery identity")
	}
	return &queueItem{snapshot: *s, field: deliveryField(s.consumer, s.d.EventID)}, nil
}

const (
	queueRows     = 50000 // all consumers
	queueSchedule = 10000 // one consumer
	scriptRows    = 500   // per call that writes, since a script blocks the server

	// The dirty index holds the time from which a row should be archived. A
	// result is archived at once: the journal waits for it. Admissions, claims
	// and renewals wait a little, since most will be superseded by a result and
	// then need a single Mongo write. Scores are Valkey server milliseconds.
	// Rows from older versions carry small sequence numbers, so they're due.
	archiveDelay = 750 * time.Millisecond

	// How long a few results wait for others to share their archive write.
	archivePatience = 100 * time.Millisecond
)

const luaNow = `
local t = redis.call('TIME')
local now = t[1]*1000 + math.floor(t[2]/1000)
`

// ARGV: imported, archive delay, then field, row, due, replay and schedule
// per row. Reply: rows added, rows held, then the indexes left out by a cap.
// Lua never interprets BSON. Only replayed rows need a generation index.
var enqueueRows = redis.NewScript(luaNow + `
local imported = ARGV[1] == '1'
local dirty = now + tonumber(ARGV[2])
local fields = {}
for i=3,#ARGV,5 do fields[#fields+1] = ARGV[i] end
local held = redis.call('HMGET',KEYS[1],unpack(fields))
local total = redis.call('HLEN',KEYS[1])
local sizes,due,seen,rows,marks,reply = {},{},{},{},{},{0,0}
for k=4,#KEYS do sizes[k],due[k] = redis.call('ZCARD',KEYS[k]),{} end
for n,field in ipairs(fields) do
    local i = 5*n-2
    local raw,at,replay,k = ARGV[i+1],ARGV[i+2],tonumber(ARGV[i+3]),3+tonumber(ARGV[i+4])
    local fresh = not held[n]
    local write = false
    if seen[field] then
        -- The same delivery twice in one call.
    elseif fresh then
        -- Leave overflow in the journal. Keep scheduling unrelated consumers.
        if total < 50000 and sizes[k] < 10000 then
            write,total,sizes[k] = true,total+1,sizes[k]+1
        else
            reply[#reply+1] = n-1
        end
    elseif replay > 0 and replay > tonumber(redis.call('HGET',KEYS[3],field) or '0') then
        write = true
    elseif not imported then
        -- The journal still waits for this row, so it must reach the archive.
        redis.call('ZADD',KEYS[2],'NX',dirty,field)
    end
    if write then
        seen[field] = true
        rows[#rows+1],rows[#rows+2] = field,raw
        local list = due[k]
        list[#list+1],list[#list+2] = at,field
        if replay > 0 then redis.call('HSET',KEYS[3],field,replay) end
        -- A restored snapshot is already durable. Only a later change needs
        -- projection, including for an admin reset.
        if imported then
            redis.call('ZREM',KEYS[2],field)
        else
            marks[#marks+1],marks[#marks+2] = dirty,field
        end
    end
end
if #rows > 0 then redis.call('HSET',KEYS[1],unpack(rows)) end
if #marks > 0 then redis.call('ZADD',KEYS[2],unpack(marks)) end
for k,list in pairs(due) do
    if #list > 0 then redis.call('ZADD',KEYS[k],unpack(list)) end
end
reply[1],reply[2] = #rows/2,total
return reply`)

type enqueued struct {
	added, total int
	rejected     []int // indexes into the given items
}

// Admit rows unless they're already queued. Imported rows come from Mongo.
func (q *valkeyQueue) enqueue(ctx context.Context, items []*queueItem, imported bool) (enqueued, error) {
	var out enqueued
	for start := 0; start < len(items); start += scriptRows {
		batch := items[start:min(start+scriptRows, len(items))]
		keys := q.keys("rows", "dirty", "replays")
		schedules := map[string]int{}
		args := make([]any, 2, 2+len(batch)*5)
		args[0], args[1] = imported, archiveDelay.Milliseconds()
		for _, item := range batch {
			if !oneOf(item.d.Status, "pending", "processing", "retry") {
				return out, errors.New("cannot queue inactive domain delivery")
			}
			k, ok := schedules[item.consumer]
			if !ok {
				k = len(schedules) + 1
				schedules[item.consumer] = k
				keys = append(keys, q.prefix+"due:"+item.consumer)
			}
			args = append(args, item.field, []byte(item.raw), item.due(), item.replay, k)
		}
		reply, err := enqueueRows.Run(ctx, q.client, keys, args...).Int64Slice()
		if err != nil {
			return out, err
		}
		if len(reply) < 2 {
			return out, errors.New("invalid domain admission reply")
		}
		out.added += int(reply[0])
		out.total = int(reply[1])
		for _, i := range reply[2:] {
			if i < 0 || int(i) >= len(batch) {
				return out, errors.New("invalid domain admission index")
			}
			out.rejected = append(out.rejected, start+int(i))
		}
	}
	return out, nil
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

type generation struct {
	field  string
	replay int64
}

// missing returns the indexes of deliveries without a queued row, or with one
// from before an admin replay.
func (q *valkeyQueue) missing(ctx context.Context, rows []generation) ([]int, error) {
	var out []int
	for start := 0; start < len(rows); start += scriptRows {
		batch := rows[start:min(start+scriptRows, len(rows))]
		args := make([]any, 0, len(batch)*2)
		for _, r := range batch {
			args = append(args, r.field, r.replay)
		}
		indexes, err := recoveryGaps.Run(ctx, q.client, q.keys("rows", "replays"), args...).Int64Slice()
		if err != nil {
			return nil, err
		}
		for _, i := range indexes {
			if i < 0 || int(i) >= len(batch) {
				return nil, errors.New("invalid recovery index")
			}
			out = append(out, start+int(i))
		}
	}
	return out, nil
}

// Read an index and its bounded set of rows at the same instant. An index
// entry can outlive its row only through data loss. Drop it: the journal or
// the Mongo receipt restores the delivery, and it must not block the others.
const luaRows = `
local function load(fields,reply)
    if #fields == 0 then return end
    local rows = redis.call('HMGET',KEYS[1],unpack(fields))
    for i,field in ipairs(fields) do
        if rows[i] then
            reply[#reply+1],reply[#reply+2] = field,rows[i]
        else
            redis.call('ZREM',KEYS[2],field)
        end
    end
end
`

var readySet = redis.NewScript(luaRows + `
local reply = {}
repeat
    local fields = redis.call('ZRANGEBYSCORE',KEYS[2],'-inf',ARGV[1],'LIMIT',0,ARGV[2])
    load(fields,reply)
until #reply > 0 or #fields == 0
return reply`)

// ARGV: limit, archive delay, everything, fewest and patience. Reply: how
// long to wait, then the rows. While there are fewer than the caller hopes
// for, they wait for company until the oldest runs out of patience. A score
// beyond any delay that this version sets comes from a clock step or an older
// worker, so it's due too.
var dirtySet = redis.NewScript(luaNow + luaRows + `
local reply = {'0'}
local limit,late = tonumber(ARGV[1]),now+2*ARGV[2]
if ARGV[3] == '1' then
    now = '+inf'
elseif redis.call('ZCOUNT',KEYS[2],'-inf',now) < math.max(1,ARGV[4]) and redis.call('ZCOUNT',KEYS[2],late,'+inf') == 0 then
    local first = redis.call('ZRANGE',KEYS[2],0,0,'WITHSCORES')
    local wait = first[1] and first[2]+ARGV[5]-now or 0
    if wait > 0 then
        reply[1] = string.format('%d',wait)
        return reply
    end
end
local fields
repeat
    fields = redis.call('ZRANGEBYSCORE',KEYS[2],'-inf',now,'LIMIT',0,limit)
    load(fields,reply)
until #reply > 1 or #fields < limit
if ARGV[3] ~= '1' and #fields < limit then
    load(redis.call('ZRANGEBYSCORE',KEYS[2],late,'+inf','LIMIT',0,limit-#fields),reply)
end
return reply`)

// readItems decodes the rows, except those that the caller already holds.
func readItems(values []string, held map[string]bool) ([]*queueItem, error) {
	if len(values)%2 != 0 {
		return nil, errors.New("incomplete domain delivery snapshot")
	}
	items := make([]*queueItem, 0, len(values)/2)
	for i := 0; i < len(values); i += 2 {
		if held[values[i]] {
			continue
		}
		item, err := newQueueItem(bson.Raw(values[i+1]))
		if err != nil {
			return nil, err
		}
		if values[i] != item.field {
			return nil, errors.New("domain delivery index mismatch")
		}
		items = append(items, item)
	}
	return items, nil
}

func (q *valkeyQueue) ready(ctx context.Context, consumer string, now time.Time, limit int, held map[string]bool) ([]*queueItem, error) {
	values, err := readySet.Run(ctx, q.client, q.keys("rows", "due:"+consumer), now.UnixMilli(), limit).StringSlice()
	if err != nil {
		return nil, err
	}
	return readItems(values, held)
}

// dirty reads rows whose archival is due, or how long to wait for that. With
// fewer than the given number, the oldest may wait a little for more.
func (q *valkeyQueue) dirty(ctx context.Context, limit, fewest int) ([]*queueItem, time.Duration, error) {
	return q.readDirty(ctx, limit, false, fewest)
}

func (q *valkeyQueue) allDirty(ctx context.Context, limit int) ([]*queueItem, error) {
	items, _, err := q.readDirty(ctx, limit, true, 0)
	return items, err
}

func (q *valkeyQueue) readDirty(ctx context.Context, limit int, all bool, fewest int) ([]*queueItem, time.Duration, error) {
	values, err := dirtySet.Run(ctx, q.client, q.keys("rows", "dirty"), limit, archiveDelay.Milliseconds(), all, fewest, archivePatience.Milliseconds()).StringSlice()
	if err != nil {
		return nil, 0, err
	}
	if len(values) == 0 {
		return nil, 0, errors.New("incomplete domain archive reply")
	}
	wait, err := strconv.ParseInt(values[0], 10, 64)
	if err != nil {
		return nil, 0, errors.New("invalid domain archive delay")
	}
	items, err := readItems(values[1:], nil)
	return items, time.Duration(wait) * time.Millisecond, err
}

// ARGV: discard, then field, head, drop and schedule per row. A row that
// changed since it was read stays dirty, so a concurrent claim or renewal is
// never lost. A finished row already left its schedule.
var retireRows = redis.NewScript(`
local discard = ARGV[1] == '1'
local fields = {}
for i=2,#ARGV,4 do fields[#fields+1] = ARGV[i] end
local rows = redis.call('HMGET',KEYS[1],unpack(fields))
local clean,drop,due = {},{},{}
for n,field in ipairs(fields) do
    local i = 4*n-2
    local row,head = rows[n],ARGV[i+1]
    if row and string.sub(row,1,#head) == head then
        clean[#clean+1] = field
        if ARGV[i+2] == '1' then
            drop[#drop+1] = field
            if discard then
                local k = 3+ARGV[i+3]
                due[k] = due[k] or {}
                table.insert(due[k],field)
            end
        end
    end
end
if #clean > 0 then redis.call('ZREM',KEYS[2],unpack(clean)) end
if #drop > 0 then
    redis.call('HDEL',KEYS[1],unpack(drop))
    redis.call('HDEL',KEYS[3],unpack(drop))
end
for k,list in pairs(due) do redis.call('ZREM',KEYS[k],unpack(list)) end
return #drop`)

// retire marks rows as archived and removes finished ones. With discard it
// removes them all: a newer Mongo receipt supersedes these exact rows.
func (q *valkeyQueue) retire(ctx context.Context, items []*queueItem, discard bool) (int, error) {
	dropped := 0
	for batch := range slices.Chunk(items, scriptRows) {
		keys := q.keys("rows", "dirty", "replays")
		schedules := map[string]int{}
		args := make([]any, 1, 1+len(batch)*4)
		args[0] = discard
		for _, item := range batch {
			k, ok := schedules[item.consumer]
			if !ok {
				k = len(schedules) + 1
				schedules[item.consumer] = k
				keys = append(keys, q.prefix+"due:"+item.consumer)
			}
			args = append(args, item.field, item.identity(), discard || item.terminal(), k)
		}
		n, err := retireRows.Run(ctx, q.client, keys, args...).Int()
		if err != nil {
			return dropped, err
		}
		dropped += n
	}
	return dropped, nil
}

// ARGV: field and event ID pairs. Checkpoints only move forward. An empty ID
// just reads. Reply: every checkpoint as it now stands.
var advanceCheckpoints = redis.NewScript(`
local fields,reply,set = {},{},{}
for i=1,#ARGV,2 do fields[#fields+1] = ARGV[i] end
local old = redis.call('HMGET',KEYS[1],unpack(fields))
for n,field in ipairs(fields) do
    local id = ARGV[2*n]
    reply[n] = old[n] or ''
    if reply[n] < id then
        reply[n],set[#set+1],set[#set+2] = id,field,id
    end
end
if #set > 0 then redis.call('HSET',KEYS[1],unpack(set)) end
return reply`)

func (q *valkeyQueue) checkpoints(ctx context.Context, defs []Definition, ids []bson.ObjectID) ([]bson.ObjectID, error) {
	args := make([]any, 0, len(defs)*2)
	for i, d := range defs {
		id := ""
		if !ids[i].IsZero() {
			id = ids[i].Hex()
		}
		args = append(args, d.ID+":"+d.Topic, id)
	}
	reply, err := advanceCheckpoints.Run(ctx, q.client, q.keys("checkpoints"), args...).StringSlice()
	if err != nil {
		return nil, err
	}
	if len(reply) != len(defs) {
		return nil, errors.New("incomplete domain checkpoint reply")
	}
	out := make([]bson.ObjectID, len(reply))
	for i, hex := range reply {
		if hex == "" {
			continue
		}
		if out[i], err = bson.ObjectIDFromHex(hex); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Each step sends field, expected head, new row, due time, deadline and
// archive delay. The only two-step write completes one row and claims the
// next. Check ownership and deadlines on the server for both, and commit
// the completion alone if someone else already claimed the next row.
var writeRows = redis.NewScript(luaNow + `
local function matches(row, head, deadline)
    return row and string.sub(row,1,#head) == head and (deadline == '0' or now < tonumber(deadline))
end
local cur, nextrow
if #ARGV == 12 then
    local pair = redis.call('HMGET',KEYS[1],ARGV[1],ARGV[7])
    cur, nextrow = pair[1],pair[2]
else
    cur = redis.call('HGET',KEYS[1],ARGV[1])
end
if not matches(cur,ARGV[2],ARGV[5]) then return 0 end
if nextrow and matches(nextrow,ARGV[8],ARGV[11]) then
    redis.call('HSET',KEYS[1],ARGV[1],ARGV[3],ARGV[7],ARGV[9])
    redis.call('ZADD',KEYS[2],now+ARGV[6],ARGV[1],now+ARGV[12],ARGV[7])
    redis.call('ZREM',KEYS[3],ARGV[1])
    redis.call('ZADD',KEYS[3],ARGV[10],ARGV[7])
    return 2
end
redis.call('HSET',KEYS[1],ARGV[1],ARGV[3])
redis.call('ZADD',KEYS[2],now+ARGV[6],ARGV[1])
if ARGV[4]=='' then redis.call('ZREM',KEYS[3],ARGV[1])
else redis.call('ZADD',KEYS[3],ARGV[4],ARGV[1]) end
return 1`)

type rowWrite struct {
	item     *queueItem
	to       *snapshot
	deadline time.Time // zero means none
}

// write applies one consumer's changes and returns how many took effect.
func (q *valkeyQueue) write(ctx context.Context, steps ...rowWrite) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if len(steps) == 2 && (steps[0].to.d.Status != "succeeded" || steps[1].to.d.Status != "processing" ||
		steps[0].item.consumer != steps[1].item.consumer || steps[0].item.field == steps[1].item.field) {
		return 0, errors.New("invalid domain completion and claim")
	}
	args := make([]any, 0, len(steps)*6)
	for _, step := range steps {
		var due any = ""
		if !step.to.terminal() {
			due = step.to.due()
		}
		var delay int64
		if step.to.d.Status == "processing" || step.to.d.Status == "pending" {
			delay = archiveDelay.Milliseconds()
		}
		deadline := step.deadline
		if end, ok := ctx.Deadline(); ok && (deadline.IsZero() || end.Before(deadline)) {
			deadline = end
		}
		var until int64
		if !deadline.IsZero() {
			until = deadline.UnixMilli()
		}
		args = append(args, step.item.field, step.item.identity(), []byte(step.to.raw), due, until, delay)
	}
	n, err := writeRows.Run(ctx, q.client, q.keys("rows", "dirty", "due:"+steps[0].item.consumer), args...).Int()
	if err == nil && (n < 0 || n > len(steps)) {
		err = errors.New("invalid domain write reply")
	}
	return n, err
}

// mutate writes one guarded change to the current delivery. The script then
// compares the stored row with the state that the guard was checked against.
func (q *valkeyQueue) mutate(ctx context.Context, g guard, set bson.M, attempts int, now time.Time) (bool, error) {
	item, err := currentItem(ctx)
	if err != nil {
		return false, err
	}
	next, err := item.change(set, attempts)
	if err != nil {
		return false, err
	}
	return q.commit(ctx, item, g, next, now)
}

func (q *valkeyQueue) commit(ctx context.Context, item *queueItem, g guard, next *snapshot, now time.Time) (bool, error) {
	if !g.allows(item.d, now) {
		return false, nil
	}
	step := rowWrite{item: item, to: next}
	if g.token != "" {
		step.deadline = item.d.LockedUntil
	} else if next.d.Status == "processing" {
		step.deadline = next.d.LockedUntil
	}
	steps := append(make([]rowWrite, 0, 2), step)
	if item.follow != nil && next.d.Status == "succeeded" {
		if claim, ok := item.follow(now); ok {
			steps = append(steps, claim)
		}
	}
	n, err := q.write(ctx, steps...)
	if err != nil || n < 1 {
		return false, err
	}
	item.snapshot = *next
	for _, claim := range steps[1:n] {
		claim.item.hold(claim.to)
	}
	return true, nil
}

// hold records a claim made ahead of its turn, and what release must restore.
func (item *queueItem) hold(next *snapshot) {
	prior := item.snapshot
	item.prior, item.snapshot = &prior, *next
}
