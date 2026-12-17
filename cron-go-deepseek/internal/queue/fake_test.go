package queue

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

type fakeDupKeyError struct{}

func (*fakeDupKeyError) Error() string { return "duplicate key error" }
func (*fakeDupKeyError) Code() int     { return 11000 }

type testClock struct {
	mu  sync.Mutex
	now time.Time
	seq int
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) UUID() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.seq++
	return fmt.Sprintf("token-%d", c.seq)
}

func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func (c *testClock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = t
}

type fakeStore struct {
	mu        sync.Mutex
	rows      []bson.M
	nextID    int
	initCalls int
	initErr   error
}

func newFakeStore() *fakeStore {
	return &fakeStore{}
}

func (s *fakeStore) Init(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	s.initCalls++
	if s.initErr != nil {
		return s.initErr
	}
	return nil
}

func (s *fakeStore) setInitError(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.initErr = err
}

func (s *fakeStore) initCallCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.initCalls
}

func (s *fakeStore) FindOne(ctx context.Context, filter bson.M) (bson.M, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, row := range s.rows {
		if matchesFilter(row, filter) {
			return cloneBSON(row).(bson.M), true, nil
		}
	}
	return nil, false, nil
}

func (s *fakeStore) FindByID(ctx context.Context, id any) (bson.M, bool, error) {
	return s.FindOne(ctx, bson.M{"_id": id})
}

func (s *fakeStore) Exists(ctx context.Context, filter bson.M) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, row := range s.rows {
		if matchesFilter(row, filter) {
			return true, nil
		}
	}
	return false, nil
}

func (s *fakeStore) Insert(ctx context.Context, document bson.M) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, row := range s.rows {
		if equalValues(row["jobID"], document["jobID"]) {
			return &fakeDupKeyError{}
		}
		if docAuto, ok := document["automaticKey"]; ok {
			if rowAuto, rowOK := row["automaticKey"]; rowOK && equalValues(rowAuto, docAuto) {
				return &fakeDupKeyError{}
			}
		}
		if docActive, ok := document["activeKey"]; ok {
			if rowActive, rowOK := row["activeKey"]; rowOK && equalValues(rowActive, docActive) {
				return &fakeDupKeyError{}
			}
		}
	}
	row := cloneBSON(document).(bson.M)
	if _, ok := row["_id"]; !ok {
		s.nextID++
		row["_id"] = fmt.Sprintf("intent-%d", s.nextID)
	}
	s.rows = append(s.rows, row)
	return nil
}

func (s *fakeStore) UpdateOne(ctx context.Context, filter bson.M, update bson.M) (int64, int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, row := range s.rows {
		if matchesFilter(row, filter) {
			applyUpdate(row, update)
			return 1, 1, nil
		}
	}
	return 0, 0, nil
}

func (s *fakeStore) FindOneAndUpdate(ctx context.Context, filter bson.M, update bson.M, sortDoc bson.D) (bson.M, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	indices := make([]int, 0, len(s.rows))
	for i, row := range s.rows {
		if matchesFilter(row, filter) {
			indices = append(indices, i)
		}
	}
	if len(indices) == 0 {
		return nil, false, nil
	}
	if len(sortDoc) > 0 {
		sort.SliceStable(indices, func(i, j int) bool {
			left := s.rows[indices[i]]
			right := s.rows[indices[j]]
			for _, entry := range sortDoc {
				parts := strings.Split(entry.Key, ".")
				a, _ := lookupPath(left, parts)
				b, _ := lookupPath(right, parts)
				cmp := compareValues(a, b)
				if cmp != 0 {
					return cmp < 0
				}
			}
			return false
		})
	}
	row := s.rows[indices[0]]
	applyUpdate(row, update)
	return cloneBSON(row).(bson.M), true, nil
}

func (s *fakeStore) snapshot() []bson.M {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]bson.M, len(s.rows))
	for i, row := range s.rows {
		out[i] = cloneBSON(row).(bson.M)
	}
	return out
}

func cloneBSON(value any) any {
	switch typed := value.(type) {
	case bson.M:
		out := make(bson.M, len(typed))
		for k, v := range typed {
			out[k] = cloneBSON(v)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(typed))
		for k, v := range typed {
			out[k] = cloneBSON(v)
		}
		return out
	case bson.D:
		out := make(bson.D, len(typed))
		for i, entry := range typed {
			out[i] = bson.E{Key: entry.Key, Value: cloneBSON(entry.Value)}
		}
		return out
	case bson.A:
		out := make(bson.A, len(typed))
		for i, v := range typed {
			out[i] = cloneBSON(v)
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for i, v := range typed {
			out[i] = cloneBSON(v)
		}
		return out
	default:
		return value
	}
}

func matchesFilter(row bson.M, filter bson.M) bool {
	for key, expected := range filter {
		if key == "$or" {
			alternatives, ok := expected.(bson.A)
			if !ok {
				return false
			}
			matched := false
			for _, alternative := range alternatives {
				alt, ok := alternative.(bson.M)
				if ok && matchesFilter(row, alt) {
					matched = true
					break
				}
			}
			if !matched {
				return false
			}
			continue
		}
		actual, present := lookupPath(row, strings.Split(key, "."))
		if !matchesField(actual, present, expected) {
			return false
		}
	}
	return true
}

func matchesField(actual any, present bool, expected any) bool {
	if expected == nil {
		return !present || actual == nil
	}
	if operators, ok := expected.(bson.M); ok && isOperatorMap(operators) {
		for op, operand := range operators {
			if !present {
				return false
			}
			switch op {
			case "$lte":
				if compareValues(actual, operand) > 0 {
					return false
				}
			case "$gt":
				if compareValues(actual, operand) <= 0 {
					return false
				}
			default:
				panic("unsupported fake operator " + op)
			}
		}
		return true
	}
	return present && equalValues(actual, expected)
}

func isOperatorMap(m bson.M) bool {
	if len(m) == 0 {
		return false
	}
	for key := range m {
		if !strings.HasPrefix(key, "$") {
			return false
		}
	}
	return true
}

func lookupPath(row any, parts []string) (any, bool) {
	current := row
	for _, part := range parts {
		switch typed := current.(type) {
		case bson.M:
			next, ok := typed[part]
			if !ok {
				return nil, false
			}
			current = next
		case map[string]any:
			next, ok := typed[part]
			if !ok {
				return nil, false
			}
			current = next
		default:
			return nil, false
		}
	}
	return current, true
}

func applyUpdate(row bson.M, update bson.M) {
	if set, ok := update["$set"].(bson.M); ok {
		for key, value := range set {
			row[key] = cloneBSON(value)
		}
	}
	if unset, ok := update["$unset"].(bson.M); ok {
		for key := range unset {
			delete(row, key)
		}
	}
}

func equalValues(a, b any) bool {
	return compareValues(a, b) == 0
}

func compareValues(a, b any) int {
	if a == nil && b == nil {
		return 0
	}
	if a == nil {
		return -1
	}
	if b == nil {
		return 1
	}
	if at, ok := a.(time.Time); ok {
		if bt, ok := b.(time.Time); ok {
			if at.Before(bt) {
				return -1
			}
			if at.After(bt) {
				return 1
			}
			return 0
		}
	}
	if as, ok := a.(string); ok {
		if bs, ok := b.(string); ok {
			return strings.Compare(as, bs)
		}
	}
	if af, ok := numericValue(a); ok {
		if bf, ok := numericValue(b); ok {
			if af < bf {
				return -1
			}
			if af > bf {
				return 1
			}
			return 0
		}
	}
	return strings.Compare(fmt.Sprint(a), fmt.Sprint(b))
}

func numericValue(v any) (float64, bool) {
	switch typed := v.(type) {
	case int:
		return float64(typed), true
	case int32:
		return float64(typed), true
	case int64:
		return float64(typed), true
	case float32:
		return float64(typed), true
	case float64:
		return typed, true
	default:
		return 0, false
	}
}

type redisCall struct {
	script string
	keys   []string
	args   []string
}

type fakeRedis struct {
	mu      sync.Mutex
	kv      map[string]string
	lists   map[string][]string
	evals   []redisCall
	lpushes []redisCall
	dels    []string
	exists  []string

	unavailable         bool
	failPush            bool
	failAcceptance      bool
	loseEnqueueResponse bool
	failPublish         bool
	losePublishResponse bool
	failLPush           bool
	failExists          bool
}

func newFakeRedis() *fakeRedis {
	return &fakeRedis{
		kv:    make(map[string]string),
		lists: make(map[string][]string),
	}
}

func (r *fakeRedis) Eval(ctx context.Context, script string, keys []string, args []string) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	call := redisCall{
		script: script,
		keys:   append([]string(nil), keys...),
		args:   append([]string(nil), args...),
	}
	r.evals = append(r.evals, call)
	switch script {
	case EnqueueDeduplicatedJobLua:
		return r.evalEnqueueLocked(keys, args)
	case PublishDurableCronJobLua:
		return r.evalPublishLocked(keys, args)
	default:
		return 0, errors.New("unexpected Lua script")
	}
}

func (r *fakeRedis) evalEnqueueLocked(keys []string, args []string) (int64, error) {
	if r.unavailable {
		return 0, errors.New("Cache unavailable")
	}
	if len(keys) > 2 {
		if _, exists := r.kv[keys[2]]; exists {
			return 0, nil
		}
	}
	dedupeKey := keys[0]
	if _, exists := r.kv[dedupeKey]; exists {
		return 0, nil
	}
	r.kv[dedupeKey] = "1"
	if len(keys) > 2 {
		if r.failAcceptance {
			delete(r.kv, dedupeKey)
			return 0, errors.New("OOM acceptance")
		}
		r.kv[keys[2]] = "1"
	}
	if r.failPush {
		delete(r.kv, dedupeKey)
		if len(keys) > 2 {
			delete(r.kv, keys[2])
		}
		return 0, errors.New("WRONGTYPE")
	}
	r.lpushLocked(keys[1], args[1])
	if r.loseEnqueueResponse {
		r.loseEnqueueResponse = false
		return 0, errors.New("Enqueue response lost")
	}
	return 1, nil
}

func (r *fakeRedis) evalPublishLocked(keys []string, args []string) (int64, error) {
	if r.failPublish || r.unavailable {
		return 0, errors.New("Redis unavailable")
	}
	queueKey := keys[0]
	scanLimit, err := strconv.Atoi(args[1])
	if err != nil {
		return 0, err
	}
	list := r.lists[queueKey]
	limit := scanLimit
	if limit > len(list) {
		limit = len(list)
	}
	found := false
	for i := 0; i < limit; i++ {
		if list[i] == args[0] {
			found = true
			break
		}
	}
	if !found {
		list = append([]string{args[0]}, list...)
		r.lists[queueKey] = list
	}
	if len(keys) > 1 {
		r.kv[keys[1]] = "1"
	}
	if r.losePublishResponse {
		r.losePublishResponse = false
		return 0, errors.New("lost publication response")
	}
	if found {
		return 0, nil
	}
	return 1, nil
}

func (r *fakeRedis) lpushLocked(key, value string) {
	list := r.lists[key]
	r.lists[key] = append([]string{value}, list...)
}

func (r *fakeRedis) LPush(ctx context.Context, key string, value string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lpushes = append(r.lpushes, redisCall{keys: []string{key}, args: []string{value}})
	if r.failLPush {
		return errors.New("LPUSH failed")
	}
	r.lpushLocked(key, value)
	return nil
}

func (r *fakeRedis) Del(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.dels = append(r.dels, key)
	delete(r.kv, key)
	delete(r.lists, key)
	return nil
}

func (r *fakeRedis) Exists(ctx context.Context, key string) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.exists = append(r.exists, key)
	if r.failExists {
		return 0, errors.New("EXISTS failed")
	}
	if _, ok := r.kv[key]; ok {
		return 1, nil
	}
	if _, ok := r.lists[key]; ok {
		return 1, nil
	}
	return 0, nil
}

func (r *fakeRedis) evalCallsFor(script string) []redisCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]redisCall, 0)
	for _, call := range r.evals {
		if call.script == script {
			out = append(out, call)
		}
	}
	return out
}

func (r *fakeRedis) queue(key string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.lists[key]...)
}

func (r *fakeRedis) deleteList(key string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.lists, key)
}

func (r *fakeRedis) kvValue(key string) (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	value, ok := r.kv[key]
	return value, ok
}

func (r *fakeRedis) delCalls() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.dels...)
}

func (r *fakeRedis) existsCalls() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.exists...)
}

func (r *fakeRedis) directLPushCalls() []redisCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]redisCall(nil), r.lpushes...)
}

type queueFixture struct {
	store  *fakeStore
	redis  *fakeRedis
	clock  *testClock
	client *Client
}

func newQueueFixture(t *testing.T) *queueFixture {
	t.Helper()
	clock := &testClock{now: time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)}
	st := newFakeStore()
	rd := newFakeRedis()
	client := &Client{
		store: st,
		redis: rd,
		now:   clock.Now,
		uuid:  clock.UUID,
	}
	return &queueFixture{store: st, redis: rd, clock: clock, client: client}
}

func testJob(id string, overrides ...func(*Job)) Job {
	job := Job{
		ID:          id,
		Job:         "stream-memory-summary",
		ChannelID:   "channel",
		RequestedAt: "2026-11-02T00:00:00Z",
		DedupeKey:   "dedupe:one",
		Data: map[string]any{
			"source":    "stream_offline",
			"sessionID": "session",
		},
	}
	for _, override := range overrides {
		override(&job)
	}
	return job
}
