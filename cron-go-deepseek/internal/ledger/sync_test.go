package ledger

import (
	"context"
	"errors"
	"math"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

type updateCall struct {
	filter bson.M
	update bson.M
}

type fakeSyncStore struct {
	mu sync.Mutex

	streamer    Streamer
	streamerErr error
	resolveIDs  []string

	channelIDs []string
	channelErr error

	reverseIncoming    []string
	reverseOutgoing    []string
	reverseIncomingErr error
	reverseOutgoingErr error
	incomingIDsCalls   [][]string
	outgoingIDsCalls   [][]string

	bulkCalls [][]UpdateOp
	bulkErr   error
	updates   []updateCall
	updateErr error

	activeIncoming       []LedgerRow
	activeOutgoing       []LedgerRow
	activeIncomingErr    error
	activeOutgoingErr    error
	activeOutgoingIDs    []string
	activeIncomingIDs    []string
	activeOutgoingIDsErr error
	activeIncomingIDsErr error
}

func (s *fakeSyncStore) ResolveStreamer(_ context.Context, channelID string) (Streamer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.resolveIDs = append(s.resolveIDs, channelID)
	return s.streamer, s.streamerErr
}

func (s *fakeSyncStore) ListSyncChannelIDs(context.Context) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.channelIDs...), s.channelErr
}

func (s *fakeSyncStore) FindReverseActivesIncoming(_ context.Context, _ string, followerIDs []string) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.incomingIDsCalls = append(s.incomingIDsCalls, append([]string(nil), followerIDs...))
	return append([]string(nil), s.reverseIncoming...), s.reverseIncomingErr
}

func (s *fakeSyncStore) FindReverseActivesOutgoing(_ context.Context, _ string, followedIDs []string) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.outgoingIDsCalls = append(s.outgoingIDsCalls, append([]string(nil), followedIDs...))
	return append([]string(nil), s.reverseOutgoing...), s.reverseOutgoingErr
}

func (s *fakeSyncStore) BulkWrite(_ context.Context, ops []UpdateOp) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.bulkErr != nil {
		return s.bulkErr
	}
	copied := make([]UpdateOp, len(ops))
	copy(copied, ops)
	s.bulkCalls = append(s.bulkCalls, copied)
	return nil
}

func (s *fakeSyncStore) UpdateMany(_ context.Context, filter, update bson.M) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.updateErr != nil {
		return s.updateErr
	}
	s.updates = append(s.updates, updateCall{filter: filter, update: update})
	return nil
}

func (s *fakeSyncStore) FindActiveIncomingRows(context.Context, string) ([]LedgerRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.activeIncomingErr != nil {
		return nil, s.activeIncomingErr
	}
	return append([]LedgerRow(nil), s.activeIncoming...), nil
}

func (s *fakeSyncStore) FindActiveOutgoingRows(context.Context, string) ([]LedgerRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.activeOutgoingErr != nil {
		return nil, s.activeOutgoingErr
	}
	return append([]LedgerRow(nil), s.activeOutgoing...), nil
}

func (s *fakeSyncStore) FindActiveOutgoingFollowedIDs(context.Context, string) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.activeOutgoingIDsErr != nil {
		return nil, s.activeOutgoingIDsErr
	}
	return append([]string(nil), s.activeOutgoingIDs...), nil
}

func (s *fakeSyncStore) FindActiveIncomingFollowerIDs(context.Context, string) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.activeIncomingIDsErr != nil {
		return nil, s.activeIncomingIDsErr
	}
	return append([]string(nil), s.activeIncomingIDs...), nil
}

type fakeFetcher struct {
	mu             sync.Mutex
	followers      map[string]FollowersPage
	followed       map[string]FollowedPage
	followersCalls []string
	followedCalls  []string
}

func (f *fakeFetcher) FetchFollowersPage(_ context.Context, channelID, cursor string) FollowersPage {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.followersCalls = append(f.followersCalls, channelID+"|"+cursor)
	if page, ok := f.followers[cursor]; ok {
		return page
	}
	return FollowersPage{Message: msgFollowersPageDone}
}

func (f *fakeFetcher) FetchFollowedPage(_ context.Context, channelID, cursor string) FollowedPage {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.followedCalls = append(f.followedCalls, channelID+"|"+cursor)
	if page, ok := f.followed[cursor]; ok {
		return page
	}
	return FollowedPage{Message: msgFollowedPageDone}
}

type fakeLogger struct {
	mu      sync.Mutex
	entries []logCall
}

type logCall struct {
	level   string
	message string
	fields  map[string]any
}

func (l *fakeLogger) Log(_ context.Context, level, message string, fields map[string]any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.entries = append(l.entries, logCall{level: level, message: message, fields: fields})
}

type fixedClock struct {
	now time.Time
}

func (c fixedClock) Now() time.Time { return c.now }

func newSyncEngine(store SyncStore, fetcher Fetcher, now time.Time, logger Logger) *Engine {
	return NewEngine(store, fetcher, fixedClock{now: now}, logger)
}

func allBulkOps(store *fakeSyncStore) []UpdateOp {
	store.mu.Lock()
	defer store.mu.Unlock()
	out := make([]UpdateOp, 0)
	for _, call := range store.bulkCalls {
		out = append(out, call...)
	}
	return out
}

func findUpdate(store *fakeSyncStore, predicate func(updateCall) bool) (updateCall, bool) {
	store.mu.Lock()
	defer store.mu.Unlock()
	for _, call := range store.updates {
		if predicate(call) {
			return call, true
		}
	}
	return updateCall{}, false
}

func TestSyncChannelInvalidAndStreamerErrors(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	store := &fakeSyncStore{}
	engine := newSyncEngine(store, &fakeFetcher{}, now, &fakeLogger{})

	invalid := engine.SyncChannel(ctx, " \u00a0 ", SyncOptions{})
	if !invalid.Error || invalid.Message != msgInvalidChannelID || invalid.ChannelID != " \u00a0 " {
		t.Fatalf("invalid = %+v", invalid)
	}
	if len(store.resolveIDs) != 0 {
		t.Fatalf("invalid channel queried store: %v", store.resolveIDs)
	}

	store.streamer = Streamer{}
	missing := engine.SyncChannel(ctx, " missing-ñ ", SyncOptions{})
	wantMissing := "[⚠️] Streamer not found for ID: missing-ñ [/⚠️]"
	if !missing.Error || missing.Message != wantMissing || missing.ChannelID != "missing-ñ" || missing.Requests != 0 {
		t.Fatalf("missing = %+v", missing)
	}

	store.streamer = Streamer{Exists: true, Login: "login", HasPermissions: false}
	denied := engine.SyncChannel(ctx, "denied", SyncOptions{})
	if !denied.Error || denied.Message != msgStreamerPermission || denied.ChannelID != "denied" {
		t.Fatalf("denied = %+v", denied)
	}

	store.streamer = Streamer{Exists: true, Login: "login", HasPermissions: true, TokenUnavailable: true}
	tokenDenied := engine.SyncChannel(ctx, "no-token", SyncOptions{})
	if !tokenDenied.Error || tokenDenied.Message != msgStreamerToken || tokenDenied.ChannelID != "no-token" || tokenDenied.Requests != 0 {
		t.Fatalf("token denied = %+v", tokenDenied)
	}

	logger := &fakeLogger{}
	store.streamerErr = errors.New("mongo down")
	engine = newSyncEngine(store, &fakeFetcher{}, now, logger)
	failed := engine.SyncChannel(ctx, "broken", SyncOptions{})
	if !failed.Error || failed.Message != "[⚠️] Streamer not found for ID: broken [/⚠️]" {
		t.Fatalf("resolve error = %+v", failed)
	}
	if len(logger.entries) != 1 || logger.entries[0].message != "TwitchStreamers.getTwitchAccountById" ||
		logger.entries[0].fields["error"] != "mongo down" {
		t.Fatalf("logs = %+v", logger.entries)
	}
}

func TestSyncChannelPaginatesMutualAndEnds(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	store := &fakeSyncStore{
		streamer:          Streamer{Exists: true, Login: "  streamer-世界  ", HasPermissions: true},
		reverseIncoming:   []string{"f2"},
		reverseOutgoing:   []string{"b2"},
		activeIncoming:    []LedgerRow{{ID: "end-in", FollowerID: " gone ", Mutual: true}, {ID: "keep-in", FollowerID: "f3"}},
		activeOutgoing:    []LedgerRow{{ID: "end-out", FollowedID: "b3", Mutual: true}},
		activeOutgoingIDs: []string{"b1", "b1", "b4", ""},
		activeIncomingIDs: []string{"f2", "b1", "f2", ""},
	}
	fetcher := &fakeFetcher{
		followers: map[string]FollowersPage{
			"": {
				Message:    msgFollowersPageDone,
				Total:      2,
				NextCursor: "c1",
				Followers: []bson.M{
					{"user_id": " f1 ", "user_login": "  Alice  ", "user_name": "Alice ñ", "followed_at": "2026-01-02T03:04:05Z"},
					{"user_id": "f2", "user_login": "Bob", "user_name": "Bob 世界", "followed_at": "2026-01-03T00:00:00Z"},
					{"user_id": "  ", "user_login": "skip", "user_name": "skip"},
				},
			},
			"c1": {
				Message: msgFollowersPageDone,
				Total:   3,
				Followers: []bson.M{
					{"user_id": "f3", "user_login": "Cé", "user_name": "Cé", "followed_at": ""},
				},
			},
		},
		followed: map[string]FollowedPage{
			"": {
				Message: msgFollowedPageDone,
				Total:   2,
				Followed: []bson.M{
					{"broadcaster_id": "b1", "broadcaster_login": "  Beta  ", "broadcaster_name": "Beta", "followed_at": "2026-02-03T04:05:06Z"},
					{"broadcaster_id": "b2", "broadcaster_login": "Gamma", "broadcaster_name": "Gamma 世界", "followed_at": "2026-02-04T00:00:00Z"},
				},
			},
		},
	}
	engine := newSyncEngine(store, fetcher, now, &fakeLogger{})

	followersCallback := 0
	followingCallback := 0
	result := engine.SyncChannel(ctx, "  ch-ñ  ", SyncOptions{
		WriteBatchSize: 2,
		BeforeFollowersRequest: func(context.Context) error {
			followersCallback++
			return nil
		},
		BeforeFollowingRequest: func(context.Context) error {
			followingCallback++
			return nil
		},
	})
	if result.Error || result.Message != msgSyncCompleted || result.ChannelID != "ch-ñ" {
		t.Fatalf("result = %+v", result)
	}
	if result.TotalFromApi != 5 || result.Requests != 3 || result.Pages != 3 ||
		result.ActiveUpserts != 5 || result.EndedCount != 2 {
		t.Fatalf("stats = %+v", result)
	}
	if followersCallback != 2 || followingCallback != 1 {
		t.Fatalf("callbacks = %d/%d", followersCallback, followingCallback)
	}

	// Reverse lookups use normalized page IDs.
	store.mu.Lock()
	if !reflect.DeepEqual(store.incomingIDsCalls, [][]string{{"f1", "f2"}, {"f3"}}) {
		t.Fatalf("incoming reverse calls = %v", store.incomingIDsCalls)
	}
	if !reflect.DeepEqual(store.outgoingIDsCalls, [][]string{{"b1", "b2"}}) {
		t.Fatalf("outgoing reverse calls = %v", store.outgoingIDsCalls)
	}
	chunkSizes := make([]int, 0, len(store.bulkCalls))
	for _, call := range store.bulkCalls {
		chunkSizes = append(chunkSizes, len(call))
	}
	store.mu.Unlock()
	sort.Ints(chunkSizes)
	if !reflect.DeepEqual(chunkSizes, []int{1, 1, 1, 2, 2}) {
		t.Fatalf("bulk chunk sizes = %v", chunkSizes)
	}

	ops := allBulkOps(store)
	firstFollowDate := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	f1, ok := findBulkOp(ops, bson.M{"platform": "twitch", "follower_id": "f1", "followed_id": "ch-ñ", "status": "active"})
	if !ok || !f1.Upsert {
		t.Fatalf("f1 op missing ok=%v op=%+v", ok, f1)
	}
	set := f1.Update["$set"].(bson.M)
	if set["follower_login"] != "Alice" || set["follower_name"] != "Alice ñ" ||
		set["followed_login"] != "streamer-世界" || set["followed_name"] != "streamer-世界" ||
		set["mutual"] != false || set["status"] != "active" || set["ended_at"] != nil || set["ended_reason"] != nil {
		t.Fatalf("f1 set = %#v", set)
	}
	if !set["followed_at"].(time.Time).Equal(firstFollowDate) || !set["last_event_at"].(time.Time).Equal(firstFollowDate) {
		t.Fatalf("f1 dates = %#v / %#v", set["followed_at"], set["last_event_at"])
	}
	if !reflect.DeepEqual(f1.Update["$setOnInsert"], bson.M{"platform": "twitch"}) {
		t.Fatalf("f1 setOnInsert = %#v", f1.Update["$setOnInsert"])
	}
	f2, ok := findBulkOp(ops, bson.M{"platform": "twitch", "follower_id": "f2", "followed_id": "ch-ñ", "status": "active"})
	if !ok || f2.Update["$set"].(bson.M)["mutual"] != true {
		t.Fatalf("f2 mutual op = %+v ok=%v", f2, ok)
	}
	f3, ok := findBulkOp(ops, bson.M{"platform": "twitch", "follower_id": "f3", "followed_id": "ch-ñ", "status": "active"})
	if !ok || !f3.Update["$set"].(bson.M)["followed_at"].(time.Time).Equal(now) {
		t.Fatalf("f3 fallback date op = %+v ok=%v", f3, ok)
	}
	b2, ok := findBulkOp(ops, bson.M{"platform": "twitch", "follower_id": "ch-ñ", "followed_id": "b2", "status": "active"})
	if !ok {
		t.Fatal("missing outgoing b2 op")
	}
	b2set := b2.Update["$set"].(bson.M)
	if b2set["follower_login"] != "streamer-世界" || b2set["followed_login"] != "Gamma" ||
		b2set["followed_name"] != "Gamma 世界" || b2set["mutual"] != true {
		t.Fatalf("b2 set = %#v", b2set)
	}
	endIn, ok := findBulkOp(ops, bson.M{"_id": "end-in", "status": "active"})
	if !ok {
		t.Fatal("missing incoming end op")
	}
	endSet := endIn.Update["$set"].(bson.M)
	if endSet["status"] != "ended" || endSet["ended_reason"] != incomingEndedReason ||
		endSet["mutual"] != false || !endSet["ended_at"].(time.Time).Equal(now) ||
		!endSet["last_event_at"].(time.Time).Equal(now) {
		t.Fatalf("incoming end set = %#v", endSet)
	}
	endOut, ok := findBulkOp(ops, bson.M{"_id": "end-out", "status": "active"})
	if !ok || endOut.Update["$set"].(bson.M)["ended_reason"] != outgoingEndedReason {
		t.Fatalf("outgoing end op = %+v ok=%v", endOut, ok)
	}

	// Scan-side reverse mutual updates.
	if _, ok := findUpdate(store, func(c updateCall) bool {
		set := c.update["$set"].(bson.M)
		return c.filter["follower_id"] == "ch-ñ" && reflect.DeepEqual(c.filter["followed_id"], bson.M{"$in": []string{"f2"}}) && set["mutual"] == true
	}); !ok {
		t.Fatal("missing incoming reverse mutual update")
	}
	if _, ok := findUpdate(store, func(c updateCall) bool {
		set := c.update["$set"].(bson.M)
		return c.filter["followed_id"] == "ch-ñ" && reflect.DeepEqual(c.filter["follower_id"], bson.M{"$in": []string{"b2"}}) && set["mutual"] == true
	}); !ok {
		t.Fatal("missing outgoing reverse mutual update")
	}
	if _, ok := findUpdate(store, func(c updateCall) bool {
		set := c.update["$set"].(bson.M)
		filterIn, _ := c.filter["followed_id"].(bson.M)
		return c.filter["follower_id"] == "ch-ñ" && c.filter["mutual"] == true &&
			reflect.DeepEqual(filterIn["$in"], []string{"gone"}) && set["mutual"] == false
	}); !ok {
		t.Fatal("missing incoming end mutual reset")
	}
	if _, ok := findUpdate(store, func(c updateCall) bool {
		set := c.update["$set"].(bson.M)
		filterIn, _ := c.filter["follower_id"].(bson.M)
		return c.filter["followed_id"] == "ch-ñ" && c.filter["mutual"] == true &&
			reflect.DeepEqual(filterIn["$in"], []string{"b3"}) && set["mutual"] == false
	}); !ok {
		t.Fatal("missing outgoing end mutual reset")
	}

	// Reconcile updates: mutual b1, non-mutual b4/f2.
	reconcileChecks := []struct {
		followerIDValue any
		followedIDValue any
		mutual          bool
	}{
		{"ch-ñ", bson.M{"$in": []string{"b1"}}, true},
		{"ch-ñ", bson.M{"$in": []string{"b4"}}, false},
		{bson.M{"$in": []string{"b1"}}, "ch-ñ", true},
		{bson.M{"$in": []string{"f2"}}, "ch-ñ", false},
	}
	for _, check := range reconcileChecks {
		matched := false
		store.mu.Lock()
		for _, c := range store.updates {
			if reflect.DeepEqual(c.filter["follower_id"], check.followerIDValue) &&
				reflect.DeepEqual(c.filter["followed_id"], check.followedIDValue) &&
				c.update["$set"].(bson.M)["mutual"] == check.mutual {
				matched = true
				break
			}
		}
		store.mu.Unlock()
		if !matched {
			t.Fatalf("missing reconcile update follower=%#v followed=%#v mutual=%v", check.followerIDValue, check.followedIDValue, check.mutual)
		}
	}
}

func findBulkOp(ops []UpdateOp, filter bson.M) (UpdateOp, bool) {
	for _, op := range ops {
		if reflect.DeepEqual(op.Filter, filter) {
			return op, true
		}
	}
	return UpdateOp{}, false
}

func TestSyncChannelProviderErrorsMergeStats(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	newStore := func() *fakeSyncStore {
		return &fakeSyncStore{
			streamer: Streamer{Exists: true, Login: "login", HasPermissions: true},
		}
	}
	t.Run("incoming error keeps outgoing stats", func(t *testing.T) {
		store := newStore()
		fetcher := &fakeFetcher{
			followers: map[string]FollowersPage{"": {Error: true, Message: "Invalid OAuth token", Status: 401}},
			followed: map[string]FollowedPage{"": {
				Total:    1,
				Followed: []bson.M{{"broadcaster_id": "b1", "broadcaster_login": "B", "broadcaster_name": "B"}},
			}},
		}
		result := newSyncEngine(store, fetcher, now, &fakeLogger{}).SyncChannel(ctx, "ch", SyncOptions{})
		if !result.Error || result.Message != "Invalid OAuth token" || result.ChannelID != "ch" {
			t.Fatalf("result = %+v", result)
		}
		if result.Requests != 2 || result.Pages != 1 || result.ActiveUpserts != 1 || result.TotalFromApi != 1 || result.EndedCount != 0 {
			t.Fatalf("merged stats = %+v", result)
		}
		store.mu.Lock()
		updates := len(store.updates)
		store.mu.Unlock()
		if updates != 0 {
			t.Fatalf("reconcile/side update calls = %d", updates)
		}
	})
	t.Run("outgoing error uses outgoing message", func(t *testing.T) {
		store := newStore()
		fetcher := &fakeFetcher{
			followers: map[string]FollowersPage{"": {
				Total:     2,
				Followers: []bson.M{{"user_id": "f1", "user_login": "F", "user_name": "F"}},
			}},
			followed: map[string]FollowedPage{"": {Error: true, Message: "Failed to fetch channels followed by ch", Status: 503}},
		}
		result := newSyncEngine(store, fetcher, now, &fakeLogger{}).SyncChannel(ctx, "ch", SyncOptions{})
		if !result.Error || result.Message != "Failed to fetch channels followed by ch" {
			t.Fatalf("result = %+v", result)
		}
		if result.Requests != 2 || result.Pages != 1 || result.ActiveUpserts != 1 || result.TotalFromApi != 2 {
			t.Fatalf("stats = %+v", result)
		}
	})
	t.Run("reconcile storage error discards merged stats", func(t *testing.T) {
		store := newStore()
		store.activeOutgoingIDsErr = errors.New("mongo read failed")
		fetcher := &fakeFetcher{
			followers: map[string]FollowersPage{"": {Total: 1}},
			followed:  map[string]FollowedPage{"": {Total: 1}},
		}
		result := newSyncEngine(store, fetcher, now, &fakeLogger{}).SyncChannel(ctx, "ch", SyncOptions{})
		if !result.Error || result.Message != "mongo read failed" || result.Requests != 0 || result.Pages != 0 {
			t.Fatalf("result = %+v", result)
		}
	})
	t.Run("scan storage error uses catch result", func(t *testing.T) {
		store := newStore()
		store.reverseIncomingErr = errors.New("bulk lookup failed")
		fetcher := &fakeFetcher{
			followers: map[string]FollowersPage{"": {
				Followers: []bson.M{{"user_id": "f1"}},
			}},
			followed: map[string]FollowedPage{"": {Total: 1, Followed: []bson.M{{"broadcaster_id": "b1"}}}},
		}
		result := newSyncEngine(store, fetcher, now, &fakeLogger{}).SyncChannel(ctx, "ch", SyncOptions{})
		if !result.Error || result.Message != "bulk lookup failed" || result.Requests != 0 || result.ActiveUpserts != 0 {
			t.Fatalf("result = %+v", result)
		}
	})
}

func TestSyncChannelBeforeRequestFallbackAndChunkLimit(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	store := &fakeSyncStore{streamer: Streamer{Exists: true, Login: "l", HasPermissions: true}}
	fetcher := &fakeFetcher{}
	beforeAll := 0
	beforeFollowers := 0
	beforeFollowing := 0
	result := newSyncEngine(store, fetcher, now, &fakeLogger{}).SyncChannel(ctx, "ch", SyncOptions{
		BeforeRequest: func(context.Context) error {
			beforeAll++
			return nil
		},
		BeforeFollowersRequest: func(context.Context) error {
			beforeFollowers++
			return nil
		},
		BeforeFollowingRequest: func(context.Context) error {
			beforeFollowing++
			return nil
		},
	})
	if result.Error || result.Message != msgSyncCompleted {
		t.Fatalf("result = %+v", result)
	}
	if beforeAll != 0 || beforeFollowers != 1 || beforeFollowing != 1 {
		t.Fatalf("callbacks all=%d followers=%d following=%d", beforeAll, beforeFollowers, beforeFollowing)
	}
	// A nil specific callback falls back to beforeRequest.
	beforeAll = 0
	beforeFollowers = 0
	beforeFollowing = 0
	result = newSyncEngine(store, fetcher, now, &fakeLogger{}).SyncChannel(ctx, "ch", SyncOptions{
		BeforeRequest: func(context.Context) error {
			beforeAll++
			return nil
		},
		BeforeFollowersRequest: func(context.Context) error {
			beforeFollowers++
			return nil
		},
	})
	if result.Error || beforeAll != 1 || beforeFollowers != 1 || beforeFollowing != 0 {
		t.Fatalf("fallback result=%+v callbacks all=%d followers=%d following=%d", result, beforeAll, beforeFollowers, beforeFollowing)
	}
	// Callback failure becomes a page error.
	fail := newSyncEngine(store, fetcher, now, &fakeLogger{}).SyncChannel(ctx, "ch", SyncOptions{
		BeforeRequest: func(context.Context) error { return errors.New("sleep canceled") },
	})
	if !fail.Error || fail.Message != "sleep canceled" || fail.Requests != 2 || fail.Pages != 0 {
		t.Fatalf("callback failure = %+v", fail)
	}
	// Chunking with default/zero and negative batch sizes clamps to one op.
	store2 := &fakeSyncStore{streamer: Streamer{Exists: true, Login: "l", HasPermissions: true}}
	fetcher2 := &fakeFetcher{followers: map[string]FollowersPage{"": {Followers: []bson.M{{"user_id": "a"}, {"user_id": "b"}}}}}
	if got, _ := runEngineResult(store2, fetcher2, now, "ch", SyncOptions{WriteBatchSize: -5}); got.Error {
		t.Fatalf("negative batch result = %+v", got)
	}
	store2.mu.Lock()
	chunks := len(store2.bulkCalls)
	store2.mu.Unlock()
	if chunks != 2 {
		t.Fatalf("negative batch chunks = %d, want 2 single ops", chunks)
	}
}

func runEngineResult(store *fakeSyncStore, fetcher *fakeFetcher, now time.Time, channelID string, opts SyncOptions) (SyncResult, *fakeLogger) {
	logger := &fakeLogger{}
	return newSyncEngine(store, fetcher, now, logger).SyncChannel(context.Background(), channelID, opts), logger
}

func TestSyncChannelIDsErrorReturnsEmptyAndLogs(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	store := &fakeSyncStore{channelIDs: []string{"ñ1", "ñ2"}, channelErr: errors.New("users query failed")}
	logger := &fakeLogger{}
	engine := newSyncEngine(store, &fakeFetcher{}, now, logger)
	if got := engine.SyncChannelIDs(context.Background()); got != nil {
		t.Fatalf("SyncChannelIDs on error = %v", got)
	}
	if len(logger.entries) != 1 || logger.entries[0].message != "Error in getFollowLedgerSyncChannelIDs:" ||
		logger.entries[0].fields["error"] != "users query failed" {
		t.Fatalf("logs = %+v", logger.entries)
	}
	store.channelErr = nil
	if got := engine.SyncChannelIDs(context.Background()); !reflect.DeepEqual(got, []string{"ñ1", "ñ2"}) {
		t.Fatalf("SyncChannelIDs = %v", got)
	}
}

func TestSyncChannelMultiByteTruncationSafety(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	store := &fakeSyncStore{
		streamer: Streamer{Exists: true, Login: strings.Repeat("世", 400), HasPermissions: true},
	}
	fetcher := &fakeFetcher{}
	engine := newSyncEngine(store, fetcher, now, &fakeLogger{})
	result := engine.SyncChannel(context.Background(), "ch", SyncOptions{WriteBatchSize: math.MaxInt64})
	if result.Error || result.Message != msgSyncCompleted {
		t.Fatalf("result = %+v", result)
	}
}
