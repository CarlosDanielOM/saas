package domain

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"dimacron/internal/core"
	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// The queue tests run the real store against small in-memory versions of
// both servers. Production code paths, filters, BSON and script arguments
// stay as they are. Only the servers' own work is modelled here.

type queueState struct {
	hashes map[string]map[string]string
	sorted map[string]map[string]float64
}

func (s queueState) clone() queueState {
	out := queueState{map[string]map[string]string{}, map[string]map[string]float64{}}
	for k, v := range s.hashes {
		out.hashes[k] = maps.Clone(v)
	}
	for k, v := range s.sorted {
		out.sorted[k] = maps.Clone(v)
	}
	return out
}

func (s queueState) hash(key string) map[string]string {
	if s.hashes[key] == nil {
		s.hashes[key] = map[string]string{}
	}
	return s.hashes[key]
}
func (s queueState) zset(key string) map[string]float64 {
	if s.sorted[key] == nil {
		s.sorted[key] = map[string]float64{}
	}
	return s.sorted[key]
}
func (s queueState) byScore(key string, from, through float64, limit int) []string {
	set := s.zset(key)
	var fields []string
	for field, score := range set {
		if score >= from && score <= through {
			fields = append(fields, field)
		}
	}
	slices.SortFunc(fields, func(a, b string) int { return cmp.Or(cmp.Compare(set[a], set[b]), cmp.Compare(a, b)) })
	return fields[:min(len(fields), limit)]
}

// fakeValkey applies each script atomically, as the server does.
type fakeValkey struct {
	redis.Scripter
	t     *testing.T
	clock *testClock
	mu    sync.Mutex
	queueState
	calls map[string]int
	// Called before a script runs, and with its effects already applied.
	before, after func(script string) error
}

var scriptNames = map[string]string{
	enqueueRows.Hash(): "enqueue", recoveryGaps.Hash(): "gaps", readySet.Hash(): "ready", dirtySet.Hash(): "dirty",
	retireRows.Hash(): "retire", advanceCheckpoints.Hash(): "checkpoints", writeRows.Hash(): "write",
}

func (v *fakeValkey) EvalSha(ctx context.Context, sha string, keys []string, args ...any) *redis.Cmd {
	name := scriptNames[sha]
	if name == "" {
		v.t.Error("unknown script")
	}
	for _, hook := range []func(string) error{v.before} {
		if hook != nil {
			if err := hook(name); err != nil {
				return redis.NewCmdResult(nil, err)
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return redis.NewCmdResult(nil, err)
	}
	v.mu.Lock()
	v.calls[name]++
	reply := v.apply(name, keys, scriptArgs(args))
	v.mu.Unlock()
	if v.after != nil {
		if err := v.after(name); err != nil {
			return redis.NewCmdResult(nil, err)
		}
	}
	return redis.NewCmdResult(reply, nil)
}

func scriptArgs(args []any) []string {
	out := make([]string, len(args))
	for i, arg := range args {
		switch x := arg.(type) {
		case []byte:
			out[i] = string(x)
		case bool:
			out[i] = "0"
			if x {
				out[i] = "1"
			}
		default:
			out[i] = fmt.Sprint(x)
		}
	}
	return out
}

func wire(values []string) []any {
	out := make([]any, len(values))
	for i, v := range values {
		out[i] = v
	}
	return out
}

func num(s string) float64 {
	n, err := strconv.ParseFloat(s, 64)
	if err != nil {
		panic(err)
	}
	return n
}

func (v *fakeValkey) apply(name string, keys, args []string) any {
	now := float64(v.clock.Now().UnixMilli())
	const infinity = 1e300
	load := func(fields []string) (reply []string) {
		for _, field := range fields {
			if raw, ok := v.hash(keys[0])[field]; ok {
				reply = append(reply, field, raw)
			} else {
				delete(v.zset(keys[1]), field)
			}
		}
		return reply
	}
	switch name {
	case "enqueue":
		rows, dirty, replays := v.hash(keys[0]), v.zset(keys[1]), v.hash(keys[2])
		imported, due := args[0] == "1", now+num(args[1])
		added, seen := 0, map[string]bool{}
		rejected := []any{}
		for i := 2; i < len(args); i += 5 {
			field, raw, at, replay, schedule := args[i], args[i+1], num(args[i+2]), num(args[i+3]), v.zset(keys[2+int(num(args[i+4]))])
			_, held := rows[field]
			switch {
			case seen[field]:
				continue
			case !held && (len(rows) >= queueRows || len(schedule) >= queueSchedule):
				rejected = append(rejected, int64((i-2)/5))
				continue
			case held && !(replay > 0 && replay > num(cmp.Or(replays[field], "0"))):
				if _, ok := dirty[field]; !ok && !imported {
					dirty[field] = due
				}
				continue
			}
			seen[field] = true
			added++
			rows[field], schedule[field] = raw, at
			if replay > 0 {
				replays[field] = args[i+3]
			}
			if imported {
				delete(dirty, field)
			} else {
				dirty[field] = due
			}
		}
		return append([]any{int64(added), int64(len(rows))}, rejected...)
	case "gaps":
		missing := []any{}
		for i := 0; i < len(args); i += 2 {
			if _, ok := v.hash(keys[0])[args[i]]; !ok || num(args[i+1]) > num(cmp.Or(v.hash(keys[1])[args[i]], "0")) {
				missing = append(missing, int64(i/2))
			}
		}
		return missing
	case "ready":
		for {
			fields := v.byScore(keys[1], -infinity, num(args[0]), int(num(args[1])))
			if reply := load(fields); len(reply) > 0 || len(fields) == 0 {
				return wire(reply)
			}
		}
	case "dirty":
		const everything = 1 << 30
		limit, through, late := int(num(args[0])), now, now+2*num(args[1])
		if args[2] == "1" {
			through = infinity
		} else if due := v.byScore(keys[1], -infinity, now, everything); len(due) < max(1, int(num(args[3]))) && len(v.byScore(keys[1], late, infinity, 1)) == 0 {
			if first := v.byScore(keys[1], -infinity, infinity, 1); len(first) > 0 {
				if wait := v.zset(keys[1])[first[0]] + num(args[4]) - now; wait > 0 {
					return []any{fmt.Sprint(int64(wait))}
				}
			}
		}
		for {
			fields := v.byScore(keys[1], -infinity, through, limit)
			reply := load(fields)
			if len(reply) == 0 && len(fields) == limit {
				continue
			}
			if args[2] != "1" && len(fields) < limit {
				reply = append(reply, load(v.byScore(keys[1], late, infinity, limit-len(fields)))...)
			}
			return append([]any{"0"}, wire(reply)...)
		}
	case "retire":
		dropped := 0
		for i := 1; i < len(args); i += 4 {
			if raw, ok := v.hash(keys[0])[args[i]]; !ok || !strings.HasPrefix(raw, args[i+1]) {
				continue
			}
			delete(v.zset(keys[1]), args[i])
			if args[i+2] == "1" {
				dropped++
				delete(v.hash(keys[0]), args[i])
				delete(v.hash(keys[2]), args[i])
				if args[0] == "1" {
					delete(v.zset(keys[2+int(num(args[i+3]))]), args[i])
				}
			}
		}
		return int64(dropped)
	case "checkpoints":
		var reply []string
		for i := 0; i < len(args); i += 2 {
			if saved := v.hash(keys[0]); saved[args[i]] < args[i+1] {
				saved[args[i]] = args[i+1]
			}
			reply = append(reply, v.hash(keys[0])[args[i]])
		}
		return wire(reply)
	case "write":
		for i := 0; i < len(args); i += 6 {
			rows, field, deadline := v.hash(keys[0]), args[i], num(args[i+4])
			if raw, ok := rows[field]; !ok || !strings.HasPrefix(raw, args[i+1]) || deadline > 0 && now >= deadline {
				return int64(i / 6)
			}
			rows[field] = args[i+2]
			v.zset(keys[1])[field] = now + num(args[i+5])
			if args[i+3] == "" {
				delete(v.zset(keys[2]), field)
			} else {
				v.zset(keys[2])[field] = num(args[i+3])
			}
		}
		return int64(len(args) / 6)
	}
	return nil
}

// fakeCollection evaluates the filters, updates and unique indexes that the
// queue uses. It rejects anything else, and hints for unknown indexes.
type fakeCollection struct {
	collection
	t       *testing.T
	mu      sync.Mutex
	docs    map[bson.ObjectID]bson.M
	keys    map[string]bson.ObjectID // of the unique index
	unique  []string
	indexes []string
	calls   map[string]int
	before  func(op string, filter bson.M) error
	after   func(op string) error
}

func newFakeCollection(t *testing.T, unique []string, indexes ...string) *fakeCollection {
	return &fakeCollection{t: t, docs: map[bson.ObjectID]bson.M{}, keys: map[string]bson.ObjectID{}, unique: unique, indexes: append(indexes, "_id_"), calls: map[string]int{}}
}

// normal returns a document the way Mongo would hand it back.
func normal(v any) bson.M {
	raw, err := bson.Marshal(v)
	if err != nil {
		panic(err)
	}
	m, err := decodeDocument(raw)
	if err != nil {
		panic(err)
	}
	return m
}

func (c *fakeCollection) add(docs ...any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, d := range docs {
		m := normal(d)
		if !has(m, "_id") {
			m["_id"] = bson.NewObjectID()
		}
		c.put(m)
	}
}

func (c *fakeCollection) put(d bson.M) {
	id := d["_id"].(bson.ObjectID)
	c.docs[id] = d
	c.keys[c.key(d)] = id
}

func (c *fakeCollection) key(d bson.M) string {
	key := ""
	for _, field := range c.unique {
		key += fmt.Sprint(d[field]) + "\x00"
	}
	return key
}

func (c *fakeCollection) matching(filter any) []bson.M {
	f := normal(filter)
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.search(f)
}

func (c *fakeCollection) search(filter bson.M) []bson.M {
	var out []bson.M
	visit := func(d bson.M) {
		if d != nil && matchDocument(d, filter) {
			out = append(out, maps.Clone(d))
		}
	}
	choices := func(v any) bson.A {
		if in := array(doc(v)["$in"]); in != nil {
			return in
		}
		return bson.A{v}
	}
	if ids := choices(filter["_id"]); has(filter, "_id") && (doc(filter["_id"]) == nil || has(doc(filter["_id"]), "$in")) {
		for _, id := range ids {
			visit(c.docs[id.(bson.ObjectID)])
		}
	} else if keys := choices(filter["eventKey"]); has(filter, "consumer") && has(filter, "eventKey") {
		for _, key := range keys {
			visit(c.docs[c.keys[c.key(bson.M{"consumer": filter["consumer"], "eventKey": key})]])
		}
	} else if branches := array(filter["$or"]); len(filter) == 1 && len(branches) > 0 && has(doc(branches[0]), "eventKey") {
		for _, branch := range branches {
			out = append(out, c.search(doc(branch))...)
		}
	} else {
		for _, d := range c.docs {
			visit(d)
		}
	}
	slices.SortFunc(out, func(a, b bson.M) int { return compareValues(a["_id"], b["_id"]) })
	return out
}

func (c *fakeCollection) begin(op string, filter any) (bson.M, error) {
	f := bson.M{}
	if filter != nil {
		f = normal(filter)
	}
	if c.before != nil {
		if err := c.before(op, f); err != nil {
			return nil, err
		}
	}
	c.mu.Lock()
	c.calls[op]++
	return f, nil
}

func (c *fakeCollection) finish(op string) error {
	c.mu.Unlock()
	if c.after != nil {
		return c.after(op)
	}
	return nil
}

func (c *fakeCollection) checkHint(hint any) {
	if hint != nil && !slices.Contains(c.indexes, hint.(string)) {
		c.t.Errorf("hint for an unknown index: %v", hint)
	}
}

func (c *fakeCollection) Find(ctx context.Context, filter any, opts ...options.Lister[options.FindOptions]) (*mongo.Cursor, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var o options.FindOptions
	for _, opt := range opts {
		for _, set := range opt.List() {
			_ = set(&o)
		}
	}
	c.checkHint(o.Hint)
	f, err := c.begin("find", filter)
	if err != nil {
		return nil, err
	}
	found := c.search(f)
	if err = c.finish("find"); err != nil {
		return nil, err
	}
	if o.Limit != nil && *o.Limit > 0 {
		found = found[:min(len(found), int(*o.Limit))]
	}
	docs := make([]any, len(found))
	for i, d := range found {
		docs[i] = projectDocument(c.t, d, o.Projection)
	}
	return mongo.NewCursorFromDocuments(docs, nil, nil)
}

// FindOne only sorts by descending ID.
func (c *fakeCollection) FindOne(_ context.Context, filter any, opts ...options.Lister[options.FindOneOptions]) *mongo.SingleResult {
	f, err := c.begin("findOne", filter)
	if err != nil {
		return mongo.NewSingleResultFromDocument(bson.M{}, err, nil)
	}
	found := c.search(f)
	if err = c.finish("findOne"); err == nil && len(found) == 0 {
		err = mongo.ErrNoDocuments
	}
	if err != nil {
		return mongo.NewSingleResultFromDocument(bson.M{}, err, nil)
	}
	return mongo.NewSingleResultFromDocument(found[len(found)-1], nil, nil)
}

func (c *fakeCollection) UpdateMany(ctx context.Context, filter, update any, _ ...options.Lister[options.UpdateManyOptions]) (*mongo.UpdateResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f, err := c.begin("updateMany", filter)
	if err != nil {
		return nil, err
	}
	n := int64(0)
	for _, d := range c.search(f) {
		c.put(updateDocument(c.t, d, normal(update), false))
		n++
	}
	return &mongo.UpdateResult{MatchedCount: n, ModifiedCount: n}, c.finish("updateMany")
}

// command accepts the raw inserts of the archive.
func (c *fakeCollection) command(ctx context.Context, raw bson.Raw) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	cmd, err := decodeDocument(raw)
	if err != nil || raw.Validate() != nil || str(cmd["insert"]) != receiptCollection || cmd["ordered"] != false ||
		cmd["writeConcern"].(bson.M)["j"] != true || len(cmd) != 4 {
		c.t.Errorf("unexpected command %v %v", err, cmd)
	}
	if _, err = c.begin("insert", nil); err != nil {
		return err
	}
	var failed mongo.WriteException
	for i, d := range array(cmd["documents"]) {
		if !c.insert(doc(d)) {
			failed.WriteErrors = append(failed.WriteErrors, mongo.WriteError{Index: i, Code: 11000})
		}
	}
	if err = c.finish("insert"); err == nil && len(failed.WriteErrors) > 0 {
		err = failed
	}
	return err
}

func (c *fakeCollection) insert(d bson.M) bool {
	if c.docs[d["_id"].(bson.ObjectID)] != nil || c.docs[c.keys[c.key(d)]] != nil {
		return false
	}
	c.put(d)
	return true
}

func (c *fakeCollection) BulkWrite(ctx context.Context, writes []mongo.WriteModel, _ ...options.Lister[options.BulkWriteOptions]) (*mongo.BulkWriteResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if _, err := c.begin("bulkWrite", nil); err != nil {
		return nil, err
	}
	res := &mongo.BulkWriteResult{}
	for _, write := range writes {
		switch w := write.(type) {
		case *mongo.ReplaceOneModel:
			if found := c.search(normal(w.Filter)); len(found) > 0 {
				res.MatchedCount++
				c.put(normal(w.Replacement))
			}
		case *mongo.UpdateOneModel:
			key := normal(w.Filter)
			if found := c.search(key); len(found) > 0 {
				res.MatchedCount++
				c.put(updateDocument(c.t, found[0], normal(w.Update), false))
			} else if w.Upsert != nil && *w.Upsert {
				res.UpsertedCount++
				key["_id"] = bson.NewObjectID()
				c.insert(updateDocument(c.t, key, normal(w.Update), true))
			}
		default:
			c.t.Errorf("unexpected write %T", write)
		}
	}
	return res, c.finish("bulkWrite")
}

func updateDocument(t *testing.T, d, update bson.M, inserting bool) bson.M {
	d = maps.Clone(d)
	for op, fields := range update {
		for k, v := range doc(fields) {
			switch {
			case op == "$set" || op == "$setOnInsert" && inserting:
				d[k] = v
			case op == "$max":
				if d[k] == nil || compareValues(d[k], v) < 0 {
					d[k] = v
				}
			case op != "$setOnInsert":
				t.Errorf("unexpected update %s", op)
			}
		}
	}
	return d
}

func projectDocument(t *testing.T, d bson.M, projection any) bson.M {
	if projection == nil {
		return d
	}
	out := bson.M{"_id": d["_id"]}
	paths := slices.Sorted(maps.Keys(projection.(bson.M)))
	for _, path := range paths {
		if slices.ContainsFunc(paths, func(p string) bool { return strings.HasPrefix(path, p+".") }) {
			t.Errorf("projection path collision at %s", path)
		}
		mergeProjection(out, d, strings.Split(path, "."))
	}
	return out
}

func mergeProjection(out, d bson.M, path []string) {
	v, ok := d[path[0]]
	if !ok {
		return
	}
	if len(path) == 1 {
		out[path[0]] = v
		return
	}
	switch x := v.(type) {
	case bson.M:
		child := doc(out[path[0]])
		if child == nil {
			child = bson.M{}
			out[path[0]] = child
		}
		mergeProjection(child, x, path[1:])
	case bson.A: // close enough: the router only looks at its type
		out[path[0]] = x
	}
}

// matchDocument follows Mongo's rules, including those for arrays, for the
// operators that the store and the registry use.
func matchDocument(d, filter bson.M) bool {
	for key, want := range filter {
		switch key {
		case "$and", "$or":
			hits := 0
			for _, branch := range array(want) {
				if matchDocument(d, doc(branch)) {
					hits++
				}
			}
			if hits == 0 || key == "$and" && hits < len(array(want)) {
				return false
			}
		default:
			if !matchField(fieldValues(d, strings.Split(key, ".")), want) {
				return false
			}
		}
	}
	return true
}

type absent struct{}

func fieldValues(v any, path []string) []any {
	if len(path) == 0 {
		if a, ok := v.(bson.A); ok {
			return append([]any{a}, a...)
		}
		return []any{v}
	}
	switch x := v.(type) {
	case bson.M:
		if child, ok := x[path[0]]; ok {
			return fieldValues(child, path[1:])
		}
	case bson.A:
		var out []any
		for _, element := range x {
			if m, ok := element.(bson.M); ok {
				out = append(out, fieldValues(m, path)...)
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	return []any{absent{}}
}

func matchField(values []any, want any) bool {
	contains := func(want any) bool {
		return slices.ContainsFunc(values, func(v any) bool {
			if want == nil {
				return v == nil || v == absent{}
			}
			return comparable(v, want) && compareValues(v, want) == 0
		})
	}
	operators := doc(want)
	if operators == nil {
		return contains(want)
	}
	for op, arg := range operators {
		ordered := func(ok func(int) bool) bool {
			return slices.ContainsFunc(values, func(v any) bool { return comparable(v, arg) && ok(compareValues(v, arg)) })
		}
		hit := false
		switch op {
		case "$eq":
			hit = contains(arg)
		case "$in", "$nin":
			hit = slices.ContainsFunc(array(arg), contains) != (op == "$nin")
		case "$exists":
			hit = slices.ContainsFunc(values, func(v any) bool { return v != absent{} }) == arg.(bool)
		case "$gt":
			hit = ordered(func(n int) bool { return n > 0 })
		case "$gte":
			hit = ordered(func(n int) bool { return n >= 0 })
		case "$lt":
			hit = ordered(func(n int) bool { return n < 0 })
		case "$lte":
			hit = ordered(func(n int) bool { return n <= 0 })
		case "$regex":
			hit = slices.ContainsFunc(values, func(v any) bool { return strings.HasPrefix(str(v), strings.TrimPrefix(str(arg), "^")) })
		default:
			panic("unexpected operator " + op)
		}
		if !hit {
			return false
		}
	}
	return true
}

func comparable(a, b any) bool {
	_, x := number(a)
	_, y := number(b)
	return x && y || fmt.Sprintf("%T", a) == fmt.Sprintf("%T", b)
}

func compareValues(a, b any) int {
	if x, ok := number(a); ok {
		y, _ := number(b)
		return cmp.Compare(x, y)
	}
	switch x := a.(type) {
	case bson.ObjectID:
		y, _ := b.(bson.ObjectID)
		return bytes.Compare(x[:], y[:])
	case bson.DateTime:
		y, _ := b.(bson.DateTime)
		return cmp.Compare(x, y)
	}
	return strings.Compare(fmt.Sprint(a), fmt.Sprint(b))
}

// queueRig is a worker with its databases. A second store on the same rig
// is a new process, or another worker.
type queueRig struct {
	t                              *testing.T
	clock                          *testClock
	valkey                         *fakeValkey
	journal, receipts, checkpoints *fakeCollection
	defs                           []Definition
	handled                        []string // consumer:sourceEventId, in order
	mu                             sync.Mutex
	handler                        func(consumer string, e Event) error
	sequence                       int
}

var errOffline = errors.New("server unavailable")

func newQueueRig(t *testing.T, defs ...Definition) *queueRig {
	clock := &testClock{now: time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)}
	r := &queueRig{t: t, clock: clock, defs: defs,
		valkey:      &fakeValkey{t: t, clock: clock, queueState: queueState{}.clone(), calls: map[string]int{}},
		journal:     newFakeCollection(t, []string{"eventKey"}, pendingIndex),
		receipts:    newFakeCollection(t, []string{"consumer", "eventKey"}, receiptIndex, "status_1"),
		checkpoints: newFakeCollection(t, []string{"consumer", "topic"}),
	}
	for i := range defs {
		id := defs[i].ID
		defs[i].Handler = func(_ context.Context, _ *core.Env, e Event) error {
			r.mu.Lock()
			r.handled = append(r.handled, id+":"+e.SourceEventID)
			r.mu.Unlock()
			if r.handler != nil {
				return r.handler(id, e)
			}
			return nil
		}
	}
	return r
}

func (r *queueRig) store() *Store {
	return &Store{env: &core.Env{Clock: r.clock, Log: &observer{}, Metrics: &observer{}}, Batch: 100, MaxAttempts: 5, Lease: time.Minute,
		queue: &valkeyQueue{client: r.valkey, prefix: "q:"}, journal: r.journal, deliveries: r.receipts, mirror: r.receipts, command: r.receipts.command, checkpoints: r.checkpoints}
}

// event journals a goal item, which its contract accepts.
func (r *queueRig) event(offset time.Duration, change func(bson.M)) bson.ObjectID {
	r.sequence++
	name := strconv.Itoa(r.sequence)
	at := r.clock.Now().Add(offset)
	id := bson.NewObjectIDFromTimestamp(at)
	d := bson.M{"_id": id, "eventKey": "goals-custom:" + name + ":goal.item.added", "source": "goals-custom", "sourceEventId": name,
		"type": "goal.item.added", "topic": "domain", "schemaVersion": 1, "channelID": "42",
		"subject":    bson.M{"provider": "goals-custom", "kind": "streaming-account", "id": "42"},
		"occurredAt": at, "journaledAt": at, "expiresAt": at.Add(90 * 24 * time.Hour), "dispatchPending": true,
		"payload": bson.M{"itemKey": "test", "quantity": 1}, "metadata": bson.M{}}
	if change != nil {
		change(d)
	}
	r.journal.add(d)
	return id
}

func (r *queueRig) advance(d time.Duration) { r.clock.set(r.clock.Now().Add(d)) }

func (r *queueRig) pass(s *Store) DispatchResult {
	r.t.Helper()
	pass, err := s.DispatchPass(r.t.Context(), r.defs)
	if err != nil {
		r.t.Fatal(err)
	}
	return pass
}

// dispatch runs passes until the dispatcher would wait for a wake.
func (r *queueRig) dispatch(s *Store) (acked int, wake bool) {
	r.t.Helper()
	for range 200 {
		pass := r.pass(s)
		acked += pass.Acknowledged
		wake = wake || pass.Wake
		if !pass.More {
			return acked, wake
		}
	}
	r.t.Fatal("dispatcher never became idle")
	return 0, false
}

func (r *queueRig) drain(s *Store, consumer int) DrainResult {
	r.t.Helper()
	res, err := s.Drain(r.t.Context(), r.defs[consumer], &observer{})
	if err != nil {
		r.t.Fatal(err)
	}
	return res
}

func (r *queueRig) pending() int { return len(r.journal.matching(bson.M{"dispatchPending": true})) }

func (r *queueRig) receipt(consumer string, id bson.ObjectID) bson.M {
	r.receipts.mu.Lock()
	defer r.receipts.mu.Unlock()
	e := r.journal.docs[id]
	return maps.Clone(r.receipts.docs[r.receipts.keys[r.receipts.key(bson.M{"consumer": consumer, "eventKey": e["eventKey"]})]])
}

func (r *queueRig) checkpoint(consumer string) bson.ObjectID {
	r.t.Helper()
	found := r.checkpoints.matching(bson.M{"consumer": consumer})
	if len(found) == 0 {
		return bson.NilObjectID
	}
	id := found[0]["lastEventID"].(bson.ObjectID)
	if hex := r.valkey.hash("q:checkpoints")[consumer+":domain"]; hex != id.Hex() {
		r.t.Fatalf("checkpoints differ: Valkey %s, Mongo %s", hex, id.Hex())
	}
	return id
}

func goalConsumer(id string) Definition {
	return Definition{ID: id, Topic: "domain", AdminReplay: true, Filter: bson.M{"source": "goals-custom", "type": "goal.item.added"}}
}
