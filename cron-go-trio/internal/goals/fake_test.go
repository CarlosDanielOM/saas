package goals

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"dimacron/internal/core"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/event"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/x/mongo/driver/drivertest"
)

// fakeDB answers the real driver's commands from memory with the query
// semantics the pass relies on: filters, $group sums, $count, $unionWith and
// fenced updates. Each pass's commands are logged as "name collection".
type fakeDB struct {
	t                *testing.T
	at               time.Time
	sets             map[string]bson.M
	rows             []bson.M
	plans            map[string]string
	log              []string
	cmds             []bson.M
	beforeConfigRead func()
	refuse           bool // updates match nothing, as after a concurrent edit
}

type fakeMongo struct{ db *mongo.Database }

func (f fakeMongo) Database(context.Context, string) (*mongo.Database, error) { return f.db, nil }

type fakeClock struct {
	core.Clock
	f *fakeDB
}

func (c fakeClock) Now() time.Time { return c.f.at }

type errorLog struct {
	core.Logger
	errors []string
}

func (l *errorLog) Error(msg string, f core.Fields) { l.errors = append(l.errors, fmt.Sprint(msg, f)) }

type sent struct{ channel, scope, text string }

// newFake returns a pass over an empty database at a fixed time.
func newFake(t *testing.T) (*fakeDB, *Pass, *errorLog, *[]sent) {
	t.Helper()
	f := &fakeDB{t: t, at: time.Date(2026, 3, 15, 12, 0, 0, 0, time.UTC), sets: map[string]bson.M{}, plans: map[string]string{}}
	md := drivertest.NewMockDeployment()
	opts := options.Client()
	opts.Deployment = md
	opts.SetMonitor(&event.CommandMonitor{Started: func(_ context.Context, e *event.CommandStartedEvent) {
		md.AddResponses(f.answer(e.CommandName, e.Command))
	}})
	client, err := mongo.Connect(opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Disconnect(context.Background()) })
	logs := &errorLog{}
	var deliveries []sent
	env := &core.Env{Clock: fakeClock{f: f}, Log: logs, Mongo: fakeMongo{client.Database("offline")}}
	p, err := New(t.Context(), env, func(_ context.Context, channel, scope, _ string, a Action) error {
		deliveries = append(deliveries, sent{channel, scope, a.Text})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return f, p, logs, &deliveries
}

func (f *fakeDB) now() int64 { return f.at.UnixMilli() }

// pass runs one pass and returns its commands.
func (f *fakeDB) pass(p *Pass) ([]string, core.Outcome) {
	f.t.Helper()
	f.log, f.cmds = nil, nil
	out, err := p.Run(f.t.Context())
	if err != nil {
		f.t.Fatal(err)
	}
	return f.log, out
}

func (f *fakeDB) expect(p *Pass, want ...string) core.Outcome {
	f.t.Helper()
	got, out := f.pass(p)
	if !slices.Equal(got, want) {
		f.t.Fatalf("commands\n got %q\nwant %q", got, want)
	}
	return out
}

func (f *fakeDB) add(channel, goal string, at int64, amount any, extra ...any) {
	row := bson.M{"_id": fmt.Sprint(len(f.rows), channel, goal), "channel": channel, "goal": goal, "occurredAt": float64(at), "amount": amount}
	for i := 0; i+1 < len(extra); i += 2 {
		row[extra[i].(string)] = extra[i+1]
	}
	f.rows = append(f.rows, row)
}

func (f *fakeDB) remove(keep func(bson.M) bool) {
	f.rows = slices.DeleteFunc(f.rows, func(r bson.M) bool { return !keep(r) })
}

func (f *fakeDB) outcome(channel, key string) bson.M {
	o, _ := f.sets[channel]["outcomes"].(bson.M)
	m, _ := o[key].(bson.M)
	return m
}

func decodeM(raw bson.Raw) bson.M {
	dec := bson.NewDecoder(bson.NewDocumentReader(bytes.NewReader(raw)))
	dec.DefaultDocumentM()
	var m bson.M
	if err := dec.Decode(&m); err != nil {
		panic(err)
	}
	return m
}

func batch(coll string, docs []bson.M) bson.D {
	if docs == nil {
		docs = []bson.M{}
	}
	return bson.D{{Key: "ok", Value: 1}, {Key: "cursor", Value: bson.M{"id": int64(0), "ns": "offline." + coll, "firstBatch": docs}}}
}

func (f *fakeDB) answer(name string, raw bson.Raw) bson.D {
	ok := bson.D{{Key: "ok", Value: 1}}
	if name == "endSessions" || name == "createIndexes" {
		return ok
	}
	cmd := decodeM(raw)
	coll, _ := cmd[name].(string)
	f.log = append(f.log, name+" "+coll)
	f.cmds = append(f.cmds, cmd)
	switch name {
	case "find":
		filter, _ := cmd["filter"].(bson.M)
		return batch(coll, f.find(coll, filter))
	case "aggregate":
		if coll == "goal_contributions" {
			return batch(coll, f.aggregate(cmd["pipeline"].(bson.A)))
		}
	case "update":
		n := 0
		for _, u := range cmd["updates"].(bson.A) {
			n += f.update(u.(bson.M)["q"].(bson.M), u.(bson.M)["u"].(bson.M))
		}
		return bson.D{{Key: "ok", Value: 1}, {Key: "n", Value: n}, {Key: "nModified", Value: n}}
	}
	f.t.Errorf("unexpected command %s %s", name, coll)
	return bson.D{{Key: "ok", Value: 0}, {Key: "code", Value: 2}, {Key: "errmsg", Value: "unexpected"}}
}

func (f *fakeDB) find(coll string, filter bson.M) []bson.M {
	var out []bson.M
	switch coll {
	case "channel_goals":
		if fn := f.beforeConfigRead; fn != nil {
			f.beforeConfigRead = nil
			fn()
		}
		for _, id := range slices.Sorted(maps.Keys(f.sets)) {
			if match(f.sets[id], filter) {
				out = append(out, f.sets[id])
			}
		}
	case "users":
		id := filter["accounts"].(bson.M)["$elemMatch"].(bson.M)["id"].(string)
		if plan, ok := f.plans[id]; ok {
			out = append(out, bson.M{"_id": "user:" + id, "plan_tier": plan})
		}
	case "overlay_interactions":
	default:
		f.t.Errorf("unexpected find on %s", coll)
	}
	return out
}

type acc struct {
	id                bson.M
	n, ttl, odd       int32
	sum               float64
	lo, hi, next      any
	matched, grouping bool
}

func (f *fakeDB) aggregate(pipeline bson.A) []bson.M {
	stages := make([]bson.M, len(pipeline))
	for i, s := range pipeline {
		stages[i] = s.(bson.M)
	}
	filter := bson.M{}
	if m, ok := stages[0]["$match"].(bson.M); ok {
		filter, stages = m, stages[1:]
	}
	var rows []bson.M
	for _, r := range f.rows {
		if match(r, filter) {
			rows = append(rows, r)
		}
	}
	if _, ok := stages[0]["$count"]; ok { // the probe
		var out []bson.M
		if len(rows) > 0 {
			out = append(out, bson.M{"rows": int32(len(rows))})
		}
		if len(f.sets) > 0 {
			var revisions float64
			var invalid int32
			for _, d := range f.sets {
				if n, ok := numeric(d["revision"]); ok {
					revisions += n
				} else {
					invalid++
				}
			}
			out = append(out, bson.M{"_id": nil, "docs": int32(len(f.sets)), "revisions": revisions, "invalid": invalid})
		}
		return out
	}
	group := stages[0]["$group"].(bson.M)
	byPair := group["_id"] != nil
	groups := map[string]*acc{}
	var order []string
	now := float64(f.now())
	for _, r := range rows {
		key, id := "", bson.M(nil)
		if byPair {
			key, id = fmt.Sprintf("%T%v|%T%v", r["channel"], r["channel"], r["goal"], r["goal"]), bson.M{"c": r["channel"], "g": r["goal"]}
		}
		a := groups[key]
		if a == nil {
			a = &acc{id: id}
			groups[key] = a
			order = append(order, key)
		}
		a.n++
		if n, ok := numeric(r["amount"]); ok {
			a.sum += n
		}
		if _, ok := r["expiresAt"]; ok {
			a.ttl++
		}
		at, timed := numeric(r["occurredAt"])
		if !timed {
			a.odd++
			continue
		}
		if a.lo == nil || at < a.lo.(float64) {
			a.lo = at
		}
		if a.hi == nil || at > a.hi.(float64) {
			a.hi = at
		}
		if at > now && (a.next == nil || at < a.next.(float64)) {
			a.next = at
		}
	}
	slices.Sort(order)
	limit := len(order)
	if len(stages) > 1 {
		if l, ok := numeric(stages[1]["$limit"]); ok {
			limit = min(limit, int(l))
		}
	}
	var out []bson.M
	for _, key := range order[:limit] {
		a := groups[key]
		var id any
		if a.id != nil {
			id = a.id
		}
		if _, scan := group["n"]; scan {
			out = append(out, bson.M{"_id": id, "n": a.n, "sum": a.sum, "ttl": a.ttl, "odd": a.odd, "lo": a.lo, "hi": a.hi, "next": a.next})
		} else {
			out = append(out, bson.M{"_id": id, "total": a.sum})
		}
	}
	return out
}

func (f *fakeDB) update(q, u bson.M) int {
	if f.refuse {
		return 0
	}
	for _, id := range slices.Sorted(maps.Keys(f.sets)) {
		d := f.sets[id]
		if !match(d, q) {
			continue
		}
		set, _ := u["$set"].(bson.M)
		for path, v := range set {
			parent, last := walk(d, path)
			parent[last] = v
		}
		unset, _ := u["$unset"].(bson.M)
		for path := range unset {
			parent, last := walk(d, path)
			delete(parent, last)
		}
		return 1
	}
	return 0
}

func walk(d bson.M, path string) (bson.M, string) {
	parts := strings.Split(path, ".")
	for _, p := range parts[:len(parts)-1] {
		next, ok := d[p].(bson.M)
		if !ok {
			next = bson.M{}
			d[p] = next
		}
		d = next
	}
	return d, parts[len(parts)-1]
}

func numeric(v any) (float64, bool) {
	switch n := v.(type) {
	case int:
		return float64(n), true
	case int32:
		return float64(n), true
	case int64:
		return float64(n), true
	case float64:
		return n, true
	}
	return 0, false
}

// values resolves a dotted path, through arrays as Mongo does.
func values(v any, path string) []any {
	if path == "" {
		return []any{v}
	}
	head, rest, _ := strings.Cut(path, ".")
	var out []any
	switch d := v.(type) {
	case bson.M:
		if x, ok := d[head]; ok {
			out = append(out, values(x, rest)...)
		}
	case bson.A:
		for _, x := range d {
			out = append(out, values(x, path)...)
		}
	}
	return out
}

func equal(a, b any) bool {
	x, ok1 := numeric(a)
	y, ok2 := numeric(b)
	if ok1 || ok2 {
		return ok1 && ok2 && x == y
	}
	return reflect.DeepEqual(a, b)
}

func match(d bson.M, filter bson.M) bool {
	for key, want := range filter {
		switch key {
		case "$or", "$nor":
			hit := false
			for _, sub := range want.(bson.A) {
				hit = hit || match(d, sub.(bson.M))
			}
			if hit != (key == "$or") {
				return false
			}
			continue
		}
		if !test(values(d, key), want) {
			return false
		}
	}
	return true
}

func test(vals []any, want any) bool {
	ops, isOps := want.(bson.M)
	if !isOps {
		return slices.ContainsFunc(vals, func(v any) bool { return equal(v, want) })
	}
	for op, arg := range ops {
		in := func() bool {
			return slices.ContainsFunc(arg.(bson.A), func(w any) bool { return slices.ContainsFunc(vals, func(v any) bool { return equal(v, w) }) })
		}
		switch op {
		case "$exists":
			if (len(vals) > 0) != arg.(bool) {
				return false
			}
		case "$in":
			if !in() {
				return false
			}
		case "$nin":
			if in() {
				return false
			}
		case "$gte", "$gt", "$lte", "$lt":
			bound, _ := numeric(arg)
			if !slices.ContainsFunc(vals, func(v any) bool {
				n, ok := numeric(v)
				c := cmp.Compare(n, bound)
				return ok && (op == "$gte" && c >= 0 || op == "$gt" && c > 0 || op == "$lte" && c <= 0 || op == "$lt" && c < 0)
			}) {
				return false
			}
		default:
			panic("unsupported operator " + op)
		}
	}
	return true
}
