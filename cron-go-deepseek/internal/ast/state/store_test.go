package state

import (
	"context"
	"errors"
	"testing"
	"time"
	"unicode/utf8"

	"go.mongodb.org/mongo-driver/v2/mongo"
)

func duplicateKeyError() error {
	return mongo.WriteException{WriteErrors: mongo.WriteErrors{{
		Index: 0, Code: 11000, Message: "E11000 duplicate key error",
	}}}
}

func TestPlanAndCacheKey(t *testing.T) {
	if PlanFree != "free" || PlanPremium != "premium" || PlanPro != "pro" {
		t.Fatalf("unexpected plan constants: %q %q %q", PlanFree, PlanPremium, PlanPro)
	}
	if got := CacheKey("twitch", "channel-a", "shield", ""); got != "twitch:channel-a:variable:shield" {
		t.Fatalf("channel CacheKey = %q", got)
	}
	if got := CacheKey("twitch", "channel-a", "shield", "101"); got != "twitch:channel-a:variable:shield:id:101" {
		t.Fatalf("viewer CacheKey = %q", got)
	}
	name := "puntuación😀"
	got := CacheKey("twitch", "canal-ñ", name, "usuario-é")
	want := "twitch:canal-ñ:variable:" + name + ":id:usuario-é"
	if got != want || !utf8.ValidString(got) {
		t.Fatalf("UTF-8 CacheKey = %q, want %q", got, want)
	}
}

func TestCacheOperations(t *testing.T) {
	ctx := context.Background()
	cache := newFakeCache()
	st := newStore(nil, newFakeRepo(), cache, nil, newFakeClock())

	value, found, err := st.CacheGet(ctx, "twitch:ch:variable:missing")
	if err != nil || found || value != "" {
		t.Fatalf("CacheGet(missing) = %q, %v, %v", value, found, err)
	}
	key := CacheKey("twitch", "ch", "score", "101")
	if err := st.CacheSet(ctx, key, "ñandú 😀", 24*time.Hour); err != nil {
		t.Fatalf("CacheSet error = %v", err)
	}
	if got, ok := cache.value(key); !ok || got != "ñandú 😀" {
		t.Fatalf("stored cache value = %q, %v", got, ok)
	}
	sets := cache.callsOf("set")
	if len(sets) != 1 || sets[0].ttl != 24*time.Hour || sets[0].caller != cacheCaller || sets[0].key != key {
		t.Fatalf("cache set call = %+v", sets)
	}
	value, found, err = st.CacheGet(ctx, key)
	if err != nil || !found || value != "ñandú 😀" {
		t.Fatalf("CacheGet(hit) = %q, %v, %v", value, found, err)
	}
	emptyKey := CacheKey("twitch", "ch", "empty", "")
	if err := st.CacheSet(ctx, emptyKey, "", time.Minute); err != nil {
		t.Fatalf("CacheSet(empty) error = %v", err)
	}
	value, found, err = st.CacheGet(ctx, emptyKey)
	if err != nil || !found || value != "" {
		t.Fatalf("CacheGet(empty) = %q, %v, %v", value, found, err)
	}
	exists, err := st.CacheExists(ctx, key)
	if err != nil || !exists {
		t.Fatalf("CacheExists(existing) = %v, %v", exists, err)
	}
	exists, err = st.CacheExists(ctx, "missing")
	if err != nil || exists {
		t.Fatalf("CacheExists(missing) = %v, %v", exists, err)
	}
	if err := st.CacheDel(ctx, key); err != nil {
		t.Fatalf("CacheDel error = %v", err)
	}
	exists, err = st.CacheExists(ctx, key)
	if err != nil || exists {
		t.Fatalf("CacheExists(after delete) = %v, %v", exists, err)
	}

	cache.getErr = errors.New("get failed")
	if _, _, err := st.CacheGet(ctx, key); !errors.Is(err, cache.getErr) {
		t.Fatalf("CacheGet error = %v", err)
	}
	cache.setErr = errors.New("set failed")
	if err := st.CacheSet(ctx, key, "v", time.Second); !errors.Is(err, cache.setErr) {
		t.Fatalf("CacheSet error = %v", err)
	}
	cache.delErr = errors.New("del failed")
	if err := st.CacheDel(ctx, key); !errors.Is(err, cache.delErr) {
		t.Fatalf("CacheDel error = %v", err)
	}
	cache.existsErr = errors.New("exists failed")
	if _, err := st.CacheExists(ctx, key); !errors.Is(err, cache.existsErr) {
		t.Fatalf("CacheExists error = %v", err)
	}

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, _, err := st.CacheGet(canceled, key); !errors.Is(err, context.Canceled) {
		t.Fatalf("CacheGet(canceled) error = %v", err)
	}
}

func TestLoadVariablePrecedenceTombstonesAndValidation(t *testing.T) {
	ctx := context.Background()
	repo := newFakeRepo()
	st := newStore(nil, repo, newFakeCache(), nil, newFakeClock())
	channelKey := VariableKey{Platform: "twitch", ChannelID: "ch", UserID: "", Name: "shield"}
	mapKey := variableMapKey("ch", "", "shield")

	repo.global[mapKey] = "5"
	repo.legacy[mapKey] = "2"
	value, found, err := st.LoadVariable(ctx, channelKey)
	if err != nil || !found || value != "5" {
		t.Fatalf("LoadVariable(global) = %q, %v, %v", value, found, err)
	}

	delete(repo.global, mapKey)
	value, found, err = st.LoadVariable(ctx, channelKey)
	if err != nil || !found || value != "2" {
		t.Fatalf("LoadVariable(legacy fallback) = %q, %v, %v", value, found, err)
	}

	repo.global[mapKey] = ""
	repo.legacy[mapKey] = "2"
	value, found, err = st.LoadVariable(ctx, channelKey)
	if err != nil || !found || value != "" {
		t.Fatalf("LoadVariable(global tombstone) = %q, %v, %v", value, found, err)
	}

	delete(repo.global, mapKey)
	delete(repo.legacy, mapKey)
	value, found, err = st.LoadVariable(ctx, channelKey)
	if err != nil || found || value != "" {
		t.Fatalf("LoadVariable(missing) = %q, %v, %v", value, found, err)
	}

	unicodeKey := VariableKey{ChannelID: "canal-ñ", UserID: "101", Name: "puntuación😀"}
	repo.global[variableMapKey("canal-ñ", "101", "puntuación😀")] = "ñandú 😀"
	value, found, err = st.LoadVariable(ctx, unicodeKey)
	if err != nil || !found || value != "ñandú 😀" || !utf8.ValidString(value) {
		t.Fatalf("LoadVariable(UTF-8) = %q, %v, %v", value, found, err)
	}

	for _, key := range []VariableKey{
		{ChannelID: "", Name: "shield"},
		{ChannelID: "ch", Name: ""},
		{ChannelID: "ch", Name: "a.b"},
		{ChannelID: "ch", Name: "a\x00b"},
		{ChannelID: "ch", Name: "$secret"},
		{ChannelID: "ch", Name: "__proto__"},
		{ChannelID: "ch", Name: "constructor"},
		{ChannelID: "ch", Name: "prototype"},
	} {
		repo.readErr = errors.New("must not read")
		value, found, err := st.LoadVariable(ctx, key)
		if err != nil || found || value != "" {
			t.Fatalf("LoadVariable(invalid %+v) = %q, %v, %v", key, value, found, err)
		}
	}
	repo.readErr = nil

	repo.readErr = errors.New("global failed")
	if _, _, err := st.LoadVariable(ctx, channelKey); !errors.Is(err, repo.readErr) {
		t.Fatalf("LoadVariable global error = %v", err)
	}
	repo.readErr = nil
	repo.legacyReadErr = errors.New("legacy failed")
	if _, _, err := st.LoadVariable(ctx, channelKey); !errors.Is(err, repo.legacyReadErr) {
		t.Fatalf("LoadVariable legacy error = %v", err)
	}
}

func TestSaveVariablePaidAndDuplicateRetry(t *testing.T) {
	ctx := context.Background()
	clock := newFakeClock()
	now := clock.Now()
	repo := newFakeRepo()
	cache := newFakeCache()
	st := newStore(nil, repo, cache, nil, clock)
	key := VariableKey{Platform: "twitch", ChannelID: "ch", UserID: "101", Name: "score"}

	for _, plan := range []Plan{PlanPremium, PlanPro} {
		repo.writeCalls = nil
		ok, err := st.SaveVariable(ctx, key, "ñandú 😀", plan)
		if err != nil || !ok {
			t.Fatalf("SaveVariable(%s) = %v, %v", plan, ok, err)
		}
		if len(repo.writeCalls) != 1 {
			t.Fatalf("SaveVariable(%s) write calls = %d", plan, len(repo.writeCalls))
		}
		call := repo.writeCalls[0]
		if call.value != "ñandú 😀" || !call.upsert || call.tightTimeout || !call.now.Equal(now) {
			t.Fatalf("SaveVariable(%s) write = %+v", plan, call)
		}
		if len(cache.callsOf("setnx")) != 0 || len(cache.evals()) != 0 {
			t.Fatalf("paid save touched quota lease")
		}
	}

	repo.writeCalls = nil
	writeErr := errors.New("write failed")
	repo.writeResults = []fakeWriteResult{{matched: false, err: writeErr}}
	ok, err := st.SaveVariable(ctx, key, "v", PlanPremium)
	if ok || !errors.Is(err, writeErr) {
		t.Fatalf("SaveVariable(write error) = %v, %v", ok, err)
	}
	if len(repo.writeCalls) != 1 {
		t.Fatalf("non-duplicate error retried: %d calls", len(repo.writeCalls))
	}

	dup := duplicateKeyError()
	repo.writeCalls = nil
	repo.writeResults = []fakeWriteResult{
		{matched: false, err: dup},
		{matched: true, err: nil},
	}
	ok, err = st.SaveVariable(ctx, key, "v", PlanPro)
	if err != nil || !ok {
		t.Fatalf("SaveVariable(duplicate retry) = %v, %v", ok, err)
	}
	if len(repo.writeCalls) != 2 {
		t.Fatalf("duplicate retry calls = %d", len(repo.writeCalls))
	}
	if !repo.writeCalls[0].upsert || repo.writeCalls[1].upsert {
		t.Fatalf("duplicate retry upsert flags = %v, %v", repo.writeCalls[0].upsert, repo.writeCalls[1].upsert)
	}

	repo.writeCalls = nil
	repo.writeResults = []fakeWriteResult{
		{matched: false, err: dup},
		{matched: false, err: nil},
	}
	ok, err = st.SaveVariable(ctx, key, "v", PlanPremium)
	if ok || err == nil || err.Error() != dup.Error() {
		t.Fatalf("SaveVariable(duplicate no match) = %v, %v", ok, err)
	}
	if len(repo.writeCalls) != 2 {
		t.Fatalf("duplicate no match calls = %d", len(repo.writeCalls))
	}

	retryErr := errors.New("retry failed")
	repo.writeCalls = nil
	repo.writeResults = []fakeWriteResult{
		{matched: false, err: dup},
		{matched: false, err: retryErr},
	}
	ok, err = st.SaveVariable(ctx, key, "v", PlanPremium)
	if ok || !errors.Is(err, retryErr) {
		t.Fatalf("SaveVariable(retry error) = %v, %v", ok, err)
	}
}

func TestDeleteAndTombstoneBehavior(t *testing.T) {
	ctx := context.Background()
	clock := newFakeClock()
	now := clock.Now()
	key := VariableKey{ChannelID: "ch", UserID: "", Name: "shield"}
	mapKey := variableMapKey("ch", "", "shield")

	repo := newFakeRepo()
	cache := newFakeCache()
	st := newStore(nil, repo, cache, nil, clock)
	ok, err := st.DeleteVariable(ctx, key, PlanFree)
	if err != nil || !ok {
		t.Fatalf("DeleteVariable(no legacy) = %v, %v", ok, err)
	}
	if len(repo.unsetCalls) != 1 || len(repo.writeCalls) != 0 {
		t.Fatalf("delete no legacy calls unset=%d write=%d", len(repo.unsetCalls), len(repo.writeCalls))
	}
	if repo.unsetCalls[0].name != "shield" || !repo.unsetCalls[0].now.Equal(now) {
		t.Fatalf("unset call = %+v", repo.unsetCalls[0])
	}
	if len(cache.callsOf("setnx")) != 0 || len(cache.evals()) != 0 {
		t.Fatalf("free delete must not take quota lease")
	}

	repo.legacyExists[mapKey] = true
	ok, err = st.DeleteVariable(ctx, key, PlanFree)
	if err != nil || !ok {
		t.Fatalf("DeleteVariable(legacy tombstone) = %v, %v", ok, err)
	}
	if len(repo.writeCalls) != 1 || repo.writeCalls[0].value != "" || !repo.writeCalls[0].upsert || !repo.writeCalls[0].tightTimeout {
		t.Fatalf("free tombstone write = %+v", repo.writeCalls)
	}
	if len(cache.callsOf("setnx")) != 0 || len(cache.evals()) != 0 {
		t.Fatalf("free tombstone must not take quota lease")
	}

	repo.writeCalls = nil
	ok, err = st.SaveVariable(ctx, key, "", PlanPremium)
	if err != nil || !ok {
		t.Fatalf("SaveVariable(empty tombstone) = %v, %v", ok, err)
	}
	if len(repo.writeCalls) != 1 || repo.writeCalls[0].tightTimeout {
		t.Fatalf("paid tombstone write = %+v", repo.writeCalls)
	}

	repo.writeCalls = nil
	ok, err = st.SaveVariable(ctx, key, "", PlanFree)
	if err != nil || !ok || len(repo.writeCalls) != 1 || !repo.writeCalls[0].tightTimeout {
		t.Fatalf("SaveVariable(empty free tombstone) = %v, %v, %+v", ok, err, repo.writeCalls)
	}

	repo.legacyExistErr = errors.New("legacy exists failed")
	if ok, err := st.DeleteVariable(ctx, key, PlanPremium); ok || !errors.Is(err, repo.legacyExistErr) {
		t.Fatalf("DeleteVariable(exists error) = %v, %v", ok, err)
	}
	repo.legacyExistErr = nil
	repo.legacyExists = make(map[string]bool)
	repo.unsetErr = errors.New("unset failed")
	if ok, err := st.DeleteVariable(ctx, key, PlanPremium); ok || !errors.Is(err, repo.unsetErr) {
		t.Fatalf("DeleteVariable(unset error) = %v, %v", ok, err)
	}
}

func TestSaveVariableValidationAndUnicode(t *testing.T) {
	ctx := context.Background()
	repo := newFakeRepo()
	cache := newFakeCache()
	st := newStore(nil, repo, cache, nil, newFakeClock())

	invalid := []VariableKey{
		{ChannelID: "", Name: "ok"},
		{ChannelID: "ch", Name: ""},
		{ChannelID: "ch", Name: "a.b"},
		{ChannelID: "ch", Name: "a\x00b"},
		{ChannelID: "ch", Name: "$x"},
		{ChannelID: "ch", Name: "__proto__"},
		{ChannelID: "ch", Name: "constructor"},
		{ChannelID: "ch", Name: "prototype"},
	}
	for _, key := range invalid {
		if ok, err := st.SaveVariable(ctx, key, "v", PlanPremium); ok || err != nil {
			t.Fatalf("SaveVariable(invalid %+v) = %v, %v", key, ok, err)
		}
		if ok, err := st.DeleteVariable(ctx, key, PlanPremium); ok || err != nil {
			t.Fatalf("DeleteVariable(invalid %+v) = %v, %v", key, ok, err)
		}
	}
	if len(repo.writeCalls) != 0 || len(repo.unsetCalls) != 0 || len(cache.callsOf("setnx")) != 0 {
		t.Fatalf("invalid variable names reached storage")
	}

	unicodeKey := VariableKey{ChannelID: "canal-ñ", UserID: "101", Name: "puntuación😀"}
	ok, err := st.SaveVariable(ctx, unicodeKey, "ñandú 😀", PlanPro)
	if err != nil || !ok {
		t.Fatalf("SaveVariable(UTF-8) = %v, %v", ok, err)
	}
	if len(repo.writeCalls) != 1 {
		t.Fatalf("UTF-8 write calls = %d", len(repo.writeCalls))
	}
	call := repo.writeCalls[0]
	if call.name != "puntuación😀" || call.value != "ñandú 😀" || !utf8.ValidString(call.name) || !utf8.ValidString(call.value) {
		t.Fatalf("UTF-8 write = %+v", call)
	}
}
