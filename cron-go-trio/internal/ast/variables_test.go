package ast

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// funcStore adapts closures to VariableStore and records every call.
type funcStore struct {
	mu    sync.Mutex
	calls []string
	load  func(name, userID string) (string, error)
	save  func(name, value, userID string) (bool, error)
}

func (s *funcStore) Load(_ context.Context, name, userID string) (string, error) {
	s.mu.Lock()
	s.calls = append(s.calls, "load "+name+":"+userID)
	s.mu.Unlock()
	if s.load == nil {
		return "", nil
	}
	return s.load(name, userID)
}

func (s *funcStore) Save(_ context.Context, name, value, userID string) (bool, error) {
	s.mu.Lock()
	s.calls = append(s.calls, "save "+name+":"+userID+"="+value)
	s.mu.Unlock()
	if s.save == nil {
		return true, nil
	}
	return s.save(name, value, userID)
}

// ttlCache records the TTL of every write.
type ttlCache struct {
	*MemoryCache
	ttls []time.Duration
}

func (c *ttlCache) Set(ctx context.Context, key, value string, ttl time.Duration) error {
	c.ttls = append(c.ttls, ttl)
	return c.MemoryCache.Set(ctx, key, value, ttl)
}

func userContext(userID, login string, plan Plan, store VariableStore) *ExecutionContext {
	ec := NewExecutionContext()
	ec.BroadcasterID, ec.UserID, ec.UserLogin, ec.UserPlan, ec.Store = "channel", userID, login, plan, store
	return ec
}

func TestFreeRequiresAcceptedPersistentWrites(t *testing.T) {
	te := newTestEngine(t, Options{})
	src := `%(*a 1) %(**a 2) ^(*a) ^(**a)`
	cases := []struct {
		name  string
		plan  Plan
		store VariableStore
		want  string
	}{
		{"free without store", PlanFree, nil, "false false"},
		{"free refused", PlanFree, newMapStore(false), "false false"},
		{"free accepted", PlanFree, newMapStore(true), "true true"},
		{"premium without store", PlanPremium, nil, "true true"},
	}
	for _, c := range cases {
		if got := te.run(t, src, userContext("101", "", c.plan, c.store)); got != c.want {
			t.Errorf("%s = %q, want %q", c.name, got, c.want)
		}
	}
	failing := newMapStore(true)
	failing.err = errors.New("mongo down")
	if got := te.run(t, src, userContext("101", "", PlanPro, failing)); got != "false false" {
		t.Errorf("store failure = %q", got)
	}
	if !te.log.has("Error saving AST scoped variable") {
		t.Error("store failure must be logged")
	}
}

func TestRefusedWritesKeepValuesOnEveryPlan(t *testing.T) {
	te := newTestEngine(t, Options{})
	src := `%(*a) %(**a) %(*a 3) %(**a 4) %(*a) %(**a) %del(*a) %del(**a) %(*a) %(**a)`
	for _, plan := range []Plan{PlanFree, PlanPremium, PlanPro} {
		reads := 0
		store := &funcStore{
			load: func(_, userID string) (string, error) {
				reads++
				if userID == "" {
					return "1", nil
				}
				return "2", nil
			},
			save: func(string, string, string) (bool, error) { return false, nil },
		}
		if got := te.run(t, src, userContext("101", "", plan, store)); got != "1 2 1 2 1 2" {
			t.Errorf("%s = %q", plan, got)
		}
		if reads != 2 {
			t.Errorf("%s reads = %d, want 2", plan, reads)
		}
	}
}

func TestPersistentDeleteAndSelectedUserArrays(t *testing.T) {
	te := newTestEngine(t, Options{Viewers: &fakeViewers{ids: map[string]string{"alice": "101", "bob": "102"}}})
	store := newMapStore(true)
	store.values["score:"] = "42"
	te.run(t, `%del(*score)`, userContext("caller-id", "caller", PlanPremium, store))
	if got := te.run(t, `^(*score)`, userContext("caller-id", "caller", PlanPremium, store)); got != "false" {
		t.Errorf("after delete = %q", got)
	}
	if _, ok := store.values["score:"]; ok {
		t.Error("channel value must be deleted")
	}

	store.values["items:101"] = `["a","b"]`
	store.values["items:102"] = `["x","y"]`
	te.run(t, `%del(**items(bob)[0])`, userContext("caller-id", "caller", PlanPremium, store))
	if store.values["items:102"] != `["y"]` || store.values["items:101"] != `["a","b"]` {
		t.Errorf("after index delete = %v", store.values)
	}
	te.run(t, `%del(**items(alice))`, userContext("caller-id", "caller", PlanPremium, store))
	if _, ok := store.values["items:101"]; ok || store.values["items:102"] != `["y"]` {
		t.Errorf("after user delete = %v", store.values)
	}
}

func TestSelectedUsersStaySeparate(t *testing.T) {
	viewers := &fakeViewers{ids: map[string]string{"alice": "101", "bob": "102"}}
	te := newTestEngine(t, Options{Viewers: viewers})
	store := newMapStore(true)
	store.values["score:101"] = "AliceValue"
	store.values["score:102"] = "BobValue"
	src := `%(**score(alice)) %(**score(bob)) %(**score(alice) 7) %(**score(alice)) %(**score(bob))`
	if got := te.run(t, src, userContext("caller-id", "caller", PlanPremium, store)); got != "AliceValue BobValue 7 BobValue" {
		t.Errorf("got %q", got)
	}
	if store.values["score:101"] != "7" || store.values["score:102"] != "BobValue" {
		t.Errorf("stored = %v", store.values)
	}
	if !slices.Equal(viewers.lookups, []string{"alice", "bob"}) {
		t.Errorf("lookups = %v", viewers.lookups)
	}
	if !slices.Equal(store.reads, []string{"score:101", "score:102"}) {
		t.Errorf("reads = %v", store.reads)
	}
}

func TestInvalidSelectorsNeverReachStores(t *testing.T) {
	viewers := &fakeViewers{}
	te := newTestEngine(t, Options{Viewers: viewers})
	store := &funcStore{}
	for _, login := range []string{"@", "@@alice", "alice-bob", "alice.bob", "alice bob", "%(unset)", "ålice", "mismatch", "missing", "offline"} {
		src := fmt.Sprintf(`%%(**x(%[1]s) 1) %%(##x(%[1]s)[] 2) %%del(**x(%[1]s)) %%del(##x(%[1]s))`+
			` %%(**x(%[1]s)) %%(##x(%[1]s)[0]) ^(**x(%[1]s)) ^(##x(%[1]s)[])`, login)
		ec := userContext("101", "alice", PlanPremium, store)
		if got := te.run(t, src, ec); got != "false false" {
			t.Errorf("%s = %q", login, got)
		}
		if len(ec.UserCommandVariables) != 0 {
			t.Errorf("%s cached %v", login, ec.UserCommandVariables)
		}
	}
	if len(store.calls) != 0 || len(te.cache.Keys()) != 0 {
		t.Errorf("stores touched: %v %v", store.calls, te.cache.Keys())
	}
	if !slices.Equal(viewers.lookups, []string{"mismatch", "missing", "offline"}) {
		t.Errorf("lookups = %v", viewers.lookups)
	}
	if !te.log.has("AST viewer lookup failed") {
		t.Error("failed lookup must be logged")
	}
}

func TestUserScopedCacheLookupsAndKeys(t *testing.T) {
	viewers := &fakeViewers{ids: map[string]string{"alice": "101"}}
	cache := &ttlCache{MemoryCache: NewMemoryCache(nil)}
	te := newTestEngine(t, Options{Viewers: viewers, Cache: cache})
	idStore := &funcStore{load: func(_, userID string) (string, error) { return userID, nil }}
	prefix := "twitch:channel:variable:score:"
	_ = cache.Set(context.Background(), prefix+"login:alice", "legacy", 0)

	run := func(src, userID, login string) string {
		return te.run(t, src, userContext(userID, login, PlanPremium, idStore))
	}
	if got := run(`%(##score 3) %(##score(@Alice)[] 7) %(##score(alice)[] 8) %(##score(caller)) %(**score(ALICE))`, "100", "caller"); got != "3 101" {
		t.Errorf("run 1 = %q", got)
	}
	if !slices.Equal(viewers.lookups, []string{"alice"}) {
		t.Errorf("lookups = %v", viewers.lookups)
	}
	if v, _, _ := cache.Get(context.Background(), prefix+"id:100"); v != "3" {
		t.Errorf("id:100 = %q", v)
	}
	if v, _, _ := cache.Get(context.Background(), prefix+"id:101"); v != `["7","8"]` {
		t.Errorf("id:101 = %q", v)
	}
	if got := run(`%(##score[0]) ^(##score(@renamed)[1])`, "101", "renamed"); got != "7 true" {
		t.Errorf("run 2 = %q", got)
	}
	viewers.ids["alice"] = "102"
	if got := run(`^(##score(alice)) %(**score(alice))`, "100", "caller"); got != "false 102" {
		t.Errorf("run 3 = %q", got)
	}
	if !slices.Equal(viewers.lookups, []string{"alice", "alice"}) {
		t.Errorf("lookups = %v", viewers.lookups)
	}
	if got := run(`%del(##score(renamed)[0]) %(##score[0]) %del(##score) ^(##score)`, "101", "renamed"); got != "8 false" {
		t.Errorf("run 4 = %q", got)
	}
	keys := cache.Keys()
	slices.Sort(keys)
	if !slices.Equal(keys, []string{prefix + "id:100", prefix + "login:alice"}) {
		t.Errorf("keys = %v", keys)
	}
	for _, ttl := range cache.ttls[1:] {
		if ttl != CacheVariableTTL {
			t.Errorf("ttl = %v, want %v", ttl, CacheVariableTTL)
		}
	}
	if CacheVariableKey("twitch", "channel", "ñandú", "") != "twitch:channel:variable:ñandú" {
		t.Error("channel cache key")
	}
}

func TestViewerLookupsCappedPerRun(t *testing.T) {
	viewers := &fakeViewers{}
	te := newTestEngine(t, Options{Viewers: viewers})
	var b strings.Builder
	for i := 0; i < 30; i++ {
		fmt.Fprintf(&b, "^(##x(user%d)) ", i)
	}
	te.run(t, b.String()+"^(##x(user0))", userContext("100", "caller", PlanPremium, nil))
	if len(viewers.lookups) != maxViewerLookups {
		t.Errorf("lookups = %d, want %d", len(viewers.lookups), maxViewerLookups)
	}
}

func TestCacheFailureAbortsRun(t *testing.T) {
	te := newTestEngine(t, Options{Cache: failingCache{}})
	_, err := te.Evaluate(context.Background(), te.Parse(`%(#x 1)`).AST, userContext("100", "caller", PlanPremium, nil))
	var se *StoreError
	if !errors.As(err, &se) {
		t.Fatalf("err = %v", err)
	}
}

type failingCache struct{}

func (failingCache) Get(context.Context, string) (string, bool, error) {
	return "", false, errors.New("valkey down")
}
func (failingCache) Set(context.Context, string, string, time.Duration) error {
	return errors.New("valkey down")
}
func (failingCache) Exists(context.Context, string) (bool, error) {
	return false, errors.New("valkey down")
}
func (failingCache) Del(context.Context, string) error { return errors.New("valkey down") }
