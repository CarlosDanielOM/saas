package queue

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// testClock is a manual clock shared by both fakes.
type testClock struct {
	mu sync.Mutex
	at time.Time
}

func newClock() *testClock {
	return &testClock{at: time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)}
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.at = c.at.Add(d)
	c.mu.Unlock()
}

// fakeRedis implements Redis in memory. Scripts are executed by name with
// the same semantics as their Lua source; scripts_test.go pins the Lua.
type fakeRedis struct {
	mu        sync.Mutex
	clock     *testClock
	strings   map[string]string
	expiry    map[string]time.Time
	lists     map[string][]string
	calls     []fakeCall
	fail      error           // every command fails
	failPush  map[string]bool // LPUSH/RPUSH on key fails (WRONGTYPE)
	loseReply int             // next N script replies are lost after applying
}

type fakeCall struct {
	Script string
	Keys   []string
	Args   []string
}

func newFakeRedis(clock *testClock) *fakeRedis {
	return &fakeRedis{clock: clock, strings: map[string]string{}, expiry: map[string]time.Time{},
		lists: map[string][]string{}, failPush: map[string]bool{}}
}

func (r *fakeRedis) expire() {
	now := r.clock.Now()
	for key, until := range r.expiry {
		if !now.Before(until) {
			delete(r.strings, key)
			delete(r.expiry, key)
		}
	}
}

func (r *fakeRedis) exists(key string) bool {
	_, isString := r.strings[key]
	return isString || len(r.lists[key]) > 0
}

func (r *fakeRedis) del(key string) int64 {
	existed := r.exists(key)
	delete(r.strings, key)
	delete(r.expiry, key)
	delete(r.lists, key)
	if existed {
		return 1
	}
	return 0
}

func (r *fakeRedis) push(key, value string, left bool) error {
	if r.failPush[key] {
		return errors.New("WRONGTYPE Operation against a key holding the wrong kind of value")
	}
	if left {
		r.lists[key] = append([]string{value}, r.lists[key]...)
	} else {
		r.lists[key] = append(r.lists[key], value)
	}
	return nil
}

func (r *fakeRedis) lrem(key string, count int64, value string) int64 {
	list := r.lists[key]
	removed := int64(0)
	out := list[:0:0]
	for _, item := range list {
		if item == value && (count == 0 || removed < count) {
			removed++
			continue
		}
		out = append(out, item)
	}
	r.lists[key] = out
	return removed
}

func (r *fakeRedis) rpoplpush(source, destination string) (string, bool) {
	list := r.lists[source]
	if len(list) == 0 {
		return "", false
	}
	value := list[len(list)-1]
	r.lists[source] = list[:len(list)-1]
	r.lists[destination] = append([]string{value}, r.lists[destination]...)
	return value, true
}

func (r *fakeRedis) Eval(_ context.Context, script *Script, keys []string, args ...string) (any, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, fakeCall{Script: script.Name, Keys: slices.Clone(keys), Args: slices.Clone(args)})
	if r.fail != nil {
		return nil, r.fail
	}
	r.expire()
	reply, err := r.run(script, keys, args)
	if err == nil && r.loseReply > 0 {
		r.loseReply--
		return nil, errors.New("script reply lost")
	}
	return reply, err
}

func (r *fakeRedis) run(script *Script, keys []string, args []string) (any, error) {
	owner := func() bool { return r.strings[keys[0]] == args[0] }
	switch script {
	case EnqueueDeduplicated:
		if len(keys) > 2 && r.exists(keys[2]) {
			return int64(0), nil
		}
		if r.exists(keys[0]) {
			return int64(0), nil
		}
		ttl, _ := strconv.Atoi(args[0])
		r.strings[keys[0]] = "1"
		r.expiry[keys[0]] = r.clock.Now().Add(time.Duration(ttl) * time.Second)
		if len(keys) > 2 {
			r.strings[keys[2]] = "1"
		}
		if err := r.push(keys[1], args[1], true); err != nil {
			r.del(keys[0])
			if len(keys) > 2 {
				r.del(keys[2])
			}
			return nil, err
		}
		return int64(1), nil
	case PublishDurable:
		limit, _ := strconv.Atoi(args[1])
		list := r.lists[keys[0]]
		found := slices.Contains(list[:min(limit, len(list))], args[0])
		if !found {
			if err := r.push(keys[0], args[0], true); err != nil {
				return nil, err
			}
		}
		if len(keys) > 1 {
			r.strings[keys[1]] = "1"
		}
		if found {
			return int64(0), nil
		}
		return int64(1), nil
	case AcknowledgeClaim:
		if !owner() {
			return int64(-1), nil
		}
		removed := r.lrem(keys[1], 1, args[1])
		if removed > 0 && len(keys) > 2 {
			r.del(keys[2])
		}
		return removed, nil
	case RequeueClaim:
		if !owner() {
			return int64(-1), nil
		}
		if !slices.Contains(r.lists[keys[1]], args[1]) {
			return int64(0), nil
		}
		if err := r.push(keys[2], args[2], true); err != nil {
			return nil, err
		}
		return r.lrem(keys[1], 1, args[1]), nil
	case DeadLetterClaim:
		if !owner() {
			return int64(-1), nil
		}
		if !slices.Contains(r.lists[keys[1]], args[1]) {
			return int64(0), nil
		}
		if err := r.push(keys[2], args[2], false); err != nil {
			return nil, err
		}
		r.lrem(keys[1], 1, args[1])
		if len(keys) > 3 {
			r.del(keys[3])
		}
		return int64(1), nil
	case RecoverClaim:
		if !owner() {
			return int64(-1), nil
		}
		value, ok := r.rpoplpush(keys[1], keys[2])
		if !ok {
			return nil, nil
		}
		return value, nil
	case ExtendLock:
		if !owner() {
			return int64(0), nil
		}
		ttl, _ := strconv.Atoi(args[1])
		r.expiry[keys[0]] = r.clock.Now().Add(time.Duration(ttl) * time.Second)
		return int64(1), nil
	case ReleaseLock:
		if !owner() {
			return int64(0), nil
		}
		return r.del(keys[0]), nil
	}
	return nil, fmt.Errorf("fake redis: unknown script %s", script.Name)
}

func (r *fakeRedis) guard() error {
	r.expire()
	return r.fail
}

func (r *fakeRedis) LPush(_ context.Context, key, value string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.guard(); err != nil {
		return err
	}
	return r.push(key, value, true)
}

func (r *fakeRedis) RPush(_ context.Context, key, value string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.guard(); err != nil {
		return err
	}
	return r.push(key, value, false)
}

func (r *fakeRedis) LRem(_ context.Context, key string, count int64, value string) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.guard(); err != nil {
		return 0, err
	}
	return r.lrem(key, count, value), nil
}

func (r *fakeRedis) RPopLPush(_ context.Context, source, destination string) (string, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.guard(); err != nil {
		return "", false, err
	}
	value, ok := r.rpoplpush(source, destination)
	return value, ok, nil
}

func (r *fakeRedis) BLMove(_ context.Context, source, destination string, from, to Side, _ time.Duration) (string, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.guard(); err != nil {
		return "", false, err
	}
	list := r.lists[source]
	if len(list) == 0 {
		return "", false, nil
	}
	var value string
	if from == Left {
		value, r.lists[source] = list[0], list[1:]
	} else {
		value, r.lists[source] = list[len(list)-1], list[:len(list)-1]
	}
	if err := r.push(destination, value, to == Left); err != nil {
		return "", false, err
	}
	return value, true, nil
}

func (r *fakeRedis) BLPop(_ context.Context, key string, _ time.Duration) (string, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.guard(); err != nil {
		return "", false, err
	}
	list := r.lists[key]
	if len(list) == 0 {
		return "", false, nil
	}
	r.lists[key] = list[1:]
	return list[0], true, nil
}

func (r *fakeRedis) SetNX(_ context.Context, key, value string, ttl time.Duration) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.guard(); err != nil {
		return false, err
	}
	if r.exists(key) {
		return false, nil
	}
	r.strings[key] = value
	r.expiry[key] = r.clock.Now().Add(ttl)
	return true, nil
}

func (r *fakeRedis) Exists(_ context.Context, key string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.guard(); err != nil {
		return false, err
	}
	return r.exists(key), nil
}

func (r *fakeRedis) Del(_ context.Context, key string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.guard(); err != nil {
		return err
	}
	r.del(key)
	return nil
}

func (r *fakeRedis) list(key string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.lists[key])
}

func (r *fakeRedis) value(key string) (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.expire()
	value, ok := r.strings[key]
	return value, ok
}

// fakeIntents is an in-memory IntentStore. Rows are stored as ordered BSON
// documents (bson.D, the driver default), so filters and updates are
// evaluated on exactly what the production store would send, including the
// bson tags of Intent and Job, and payload data keeps its key order.
type fakeIntents struct {
	mu        sync.Mutex
	rows      []bson.D
	indexed   int
	failIndex error
	inserts   int
}

func toD(value any) bson.D {
	raw, err := bson.Marshal(value)
	if err != nil {
		panic(err)
	}
	var out bson.D
	if err := bson.Unmarshal(raw, &out); err != nil {
		panic(err)
	}
	return out
}

func toIntent(row bson.D) *Intent {
	raw, err := bson.Marshal(row)
	if err != nil {
		panic(err)
	}
	var intent Intent
	if err := bson.Unmarshal(raw, &intent); err != nil {
		panic(err)
	}
	return &intent
}

func (s *fakeIntents) EnsureIndexes(context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failIndex != nil {
		return s.failIndex
	}
	s.indexed++
	return nil
}

func field(document any, key string) (any, bool) {
	if d, ok := document.(bson.D); ok {
		for _, element := range d {
			if element.Key == key {
				return element.Value, true
			}
		}
	}
	return nil, false
}

func lookupPath(row bson.D, path string) (any, bool) {
	var current any = row
	for _, key := range strings.Split(path, ".") {
		next, ok := field(current, key)
		if !ok {
			return nil, false
		}
		current = next
	}
	return current, true
}

func compareValues(a, b any) (int, bool) {
	switch x := a.(type) {
	case bson.DateTime:
		if y, ok := b.(bson.DateTime); ok {
			return int(x - y), true
		}
	case string:
		if y, ok := b.(string); ok {
			return strings.Compare(x, y), true
		}
	case bson.ObjectID:
		if y, ok := b.(bson.ObjectID); ok {
			return bytes.Compare(x[:], y[:]), true
		}
	}
	return 0, false
}

func matches(row bson.D, filter bson.D) bool {
	for _, condition := range filter {
		key, expected := condition.Key, condition.Value
		if key == "$or" {
			any := false
			for _, alternative := range expected.(bson.A) {
				if matches(row, alternative.(bson.D)) {
					any = true
				}
			}
			if !any {
				return false
			}
			continue
		}
		actual, present := lookupPath(row, key)
		if operators, ok := expected.(bson.D); ok {
			for _, operator := range operators {
				order, comparable := compareValues(actual, operator.Value)
				if !present || !comparable {
					return false
				}
				switch operator.Key {
				case "$lte":
					if order > 0 {
						return false
					}
				case "$gt":
					if order <= 0 {
						return false
					}
				default:
					panic("unsupported operator " + operator.Key)
				}
			}
			continue
		}
		if expected == nil {
			if present && actual != nil {
				return false
			}
			continue
		}
		if !present {
			return false
		}
		if order, comparable := compareValues(actual, expected); !comparable || order != 0 {
			return false
		}
	}
	return true
}

func setField(row *bson.D, key string, value any) {
	for i, element := range *row {
		if element.Key == key {
			(*row)[i].Value = value
			return
		}
	}
	*row = append(*row, bson.E{Key: key, Value: value})
}

func apply(row *bson.D, update bson.D) {
	if fields, ok := field(update, "$set"); ok {
		for _, element := range fields.(bson.D) {
			setField(row, element.Key, element.Value)
		}
	}
	if fields, ok := field(update, "$unset"); ok {
		for _, element := range fields.(bson.D) {
			kept := (*row)[:0]
			for _, existing := range *row {
				if existing.Key != element.Key {
					kept = append(kept, existing)
				}
			}
			*row = kept
		}
	}
}

func (s *fakeIntents) FindOne(_ context.Context, filter bson.M) (*Intent, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	normalized := toD(filter)
	for _, row := range s.rows {
		if matches(row, normalized) {
			return toIntent(row), nil
		}
	}
	return nil, nil
}

func (s *fakeIntents) Exists(ctx context.Context, filter bson.M) (bool, error) {
	found, err := s.FindOne(ctx, filter)
	return found != nil, err
}

func (s *fakeIntents) Insert(_ context.Context, intent *Intent) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	row := toD(intent)
	for _, existing := range s.rows {
		for _, unique := range []string{"jobID", "automaticKey", "activeKey"} {
			value, ok := field(row, unique)
			other, otherOK := field(existing, unique)
			if ok && otherOK && value == other {
				return ErrDuplicate
			}
		}
	}
	s.inserts++
	s.rows = append(s.rows, row)
	return nil
}

func (s *fakeIntents) UpdateOne(_ context.Context, filter, update bson.M) (int64, int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	normalized, changes := toD(filter), toD(update)
	for i := range s.rows {
		if matches(s.rows[i], normalized) {
			apply(&s.rows[i], changes)
			return 1, 1, nil
		}
	}
	return 0, 0, nil
}

func (s *fakeIntents) FindOneAndUpdate(_ context.Context, filter, update bson.M, order bson.D) (*Intent, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	normalized, changes := toD(filter), toD(update)
	var candidates []int
	for i, row := range s.rows {
		if matches(row, normalized) {
			candidates = append(candidates, i)
		}
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		for _, key := range order {
			a, _ := field(s.rows[candidates[i]], key.Key)
			b, _ := field(s.rows[candidates[j]], key.Key)
			if c, _ := compareValues(a, b); c != 0 {
				return c < 0
			}
		}
		return false
	})
	if len(candidates) == 0 {
		return nil, nil
	}
	apply(&s.rows[candidates[0]], changes)
	return toIntent(s.rows[candidates[0]]), nil
}

func (s *fakeIntents) all() []*Intent {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*Intent, len(s.rows))
	for i, row := range s.rows {
		out[i] = toIntent(row)
	}
	return out
}

type harness struct {
	t       *testing.T
	clock   *testClock
	redis   *fakeRedis
	intents *fakeIntents
	queue   *Queue
	vars    mapVars
	seq     int
}

type mapVars map[string]string

func (v mapVars) Get(key string) string { return v[key] }
func (v mapVars) Lookup(key string) (string, bool) {
	value, ok := v[key]
	return value, ok
}

func newHarness(t *testing.T) *harness {
	h := &harness{t: t, clock: newClock(), intents: &fakeIntents{}, vars: mapVars{}}
	h.redis = newFakeRedis(h.clock)
	var mu sync.Mutex
	h.queue = New(Deps{
		Redis:   func(context.Context) (Redis, error) { return h.redis, nil },
		Intents: func(context.Context) (IntentStore, error) { return h.intents, nil },
		Vars:    h.vars,
		Now:     h.clock.Now,
		UUID: func() string {
			mu.Lock()
			defer mu.Unlock()
			h.seq++
			return fmt.Sprintf("00000000-0000-4000-8000-%012d", h.seq)
		},
	})
	return h
}
