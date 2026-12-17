package raids

import (
	"context"
	"errors"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

type fakeSessionStore struct {
	SessionStore

	calls []string

	findRetentionWiden func(ctx context.Context, now time.Time) (*RaidSession, error)
	findBackfill       func(ctx context.Context, now time.Time) (*RaidSession, error)
	findBackfillEvents func(ctx context.Context, channelID string, startedAt, backfillUntil time.Time, cursor string, limit int) ([]BackfillEvent, error)
	insertSession      func(ctx context.Context, id string, setOnInsert map[string]any) error
	findNextStart      func(ctx context.Context, channelID string, after time.Time) (*RaidSession, error)
	findByID           func(ctx context.Context, id string) (*RaidSession, error)
	findSessionAt      func(ctx context.Context, channelID string, at, wallNow time.Time) (*RaidSession, error)
	findForRequest     func(ctx context.Context, sessionID, channelID string, now time.Time) (*RaidSession, error)
	findSettings       func(ctx context.Context, channelID string) (DefenseSettings, error)
	findRequest        func(ctx context.Context, id string) (*RaidRequest, error)
	findPlanTier       func(ctx context.Context, channelID string) (string, error)
	findCancelled      func(ctx context.Context, channelID string) (int64, error)
	findModFollowers   func(ctx context.Context, request RaidRequest) ([]RaidFollower, error)
	findLease          func(ctx context.Context, now time.Time, token string) (*RaidRequest, error)
	findLastFollower   func(ctx context.Context, sessionID string) (*time.Time, error)
	existsRetention    func(ctx context.Context, now time.Time) (bool, error)
	existsBackfill     func(ctx context.Context, now time.Time) (bool, error)
	existsAuthorizing  func(ctx context.Context, now time.Time) (bool, error)
	existsModeration   func(ctx context.Context, now time.Time) (bool, error)
	existsFollower     func(ctx context.Context, sessionID, channelID, userID string) (bool, error)

	setEndedAt      []time.Time
	repairBefore    *time.Time
	updateFollowers struct {
		markerAt  time.Time
		nextStart *time.Time
		sessionID string
		purgeAt   time.Time
		called    bool
	}
	captureMax     []time.Time
	widenFollowers []time.Time
	widenExpires   []time.Time
	widenPurge     []time.Time
	inserted       map[string]any
	insertedID     string
	upsertFollower map[string]any
	addEligible    []string
	activateReq    []string
	insertRequest  int
	manualRequest  int
	cancelFenced   int
	releaseLease   int
}

func (f *fakeSessionStore) FindSessionForRetentionWiden(ctx context.Context, now time.Time) (*RaidSession, error) {
	f.calls = append(f.calls, "findRetentionWiden")
	if f.findRetentionWiden != nil {
		return f.findRetentionWiden(ctx, now)
	}
	return nil, nil
}

func (f *fakeSessionStore) FindSessionForBackfill(ctx context.Context, now time.Time) (*RaidSession, error) {
	f.calls = append(f.calls, "findBackfill")
	if f.findBackfill != nil {
		return f.findBackfill(ctx, now)
	}
	return nil, nil
}

func (f *fakeSessionStore) FindBackfillEvents(ctx context.Context, channelID string, startedAt, backfillUntil time.Time, cursor string, limit int) ([]BackfillEvent, error) {
	if f.findBackfillEvents != nil {
		return f.findBackfillEvents(ctx, channelID, startedAt, backfillUntil, cursor, limit)
	}
	return nil, nil
}

func (f *fakeSessionStore) InsertRaidSession(ctx context.Context, id string, setOnInsert map[string]any) error {
	f.insertedID = id
	f.inserted = setOnInsert
	if f.insertSession != nil {
		return f.insertSession(ctx, id, setOnInsert)
	}
	return nil
}

func (f *fakeSessionStore) FindNextSessionStart(ctx context.Context, channelID string, after time.Time) (*RaidSession, error) {
	if f.findNextStart != nil {
		return f.findNextStart(ctx, channelID, after)
	}
	return nil, nil
}

func (f *fakeSessionStore) FindRaidSessionByID(ctx context.Context, id string) (*RaidSession, error) {
	if f.findByID != nil {
		return f.findByID(ctx, id)
	}
	return nil, nil
}

func (f *fakeSessionStore) FindRaidSessionAt(ctx context.Context, channelID string, at, wallNow time.Time) (*RaidSession, error) {
	if f.findSessionAt != nil {
		return f.findSessionAt(ctx, channelID, at, wallNow)
	}
	return nil, nil
}

func (f *fakeSessionStore) FindRaidSessionForRequest(ctx context.Context, sessionID, channelID string, now time.Time) (*RaidSession, error) {
	if f.findForRequest != nil {
		return f.findForRequest(ctx, sessionID, channelID, now)
	}
	return nil, nil
}

func (f *fakeSessionStore) RepairEarlierSessionEnds(ctx context.Context, channelID string, before time.Time) error {
	t := before
	f.repairBefore = &t
	return nil
}

func (f *fakeSessionStore) SetSessionEndedAt(ctx context.Context, id string, endedAt time.Time) error {
	f.setEndedAt = append(f.setEndedAt, endedAt)
	return nil
}

func (f *fakeSessionStore) SetSessionCaptureUntilMax(ctx context.Context, id string, captureUntil time.Time) error {
	f.captureMax = append(f.captureMax, captureUntil)
	return nil
}

func (f *fakeSessionStore) UpdateFollowersForSession(ctx context.Context, channelID string, markerAt time.Time, nextStart *time.Time, sessionID string, purgeAt time.Time) error {
	f.updateFollowers.called = true
	f.updateFollowers.markerAt = markerAt
	f.updateFollowers.nextStart = nextStart
	f.updateFollowers.sessionID = sessionID
	f.updateFollowers.purgeAt = purgeAt
	return nil
}

func (f *fakeSessionStore) FindLastFollowerFollowedAt(ctx context.Context, sessionID string) (*time.Time, error) {
	if f.findLastFollower != nil {
		return f.findLastFollower(ctx, sessionID)
	}
	return nil, nil
}

func (f *fakeSessionStore) UpsertFollower(ctx context.Context, id string, setOnInsert map[string]any) error {
	f.upsertFollower = setOnInsert
	return nil
}

func (f *fakeSessionStore) AddEligibleRequest(ctx context.Context, followerID, sessionID, requestID string) error {
	f.addEligible = append(f.addEligible, followerID+":"+sessionID+":"+requestID)
	return nil
}

func (f *fakeSessionStore) ActivateCompletedRequest(ctx context.Context, id string, now time.Time) error {
	f.activateReq = append(f.activateReq, id)
	return nil
}

func (f *fakeSessionStore) FindSettings(ctx context.Context, channelID string) (DefenseSettings, error) {
	if f.findSettings != nil {
		return f.findSettings(ctx, channelID)
	}
	return DefenseSettings{}, nil
}

func (f *fakeSessionStore) FindOwnerPlanTier(ctx context.Context, channelID string) (string, error) {
	if f.findPlanTier != nil {
		return f.findPlanTier(ctx, channelID)
	}
	return "", nil
}

func (f *fakeSessionStore) FindRequestByID(ctx context.Context, id string) (*RaidRequest, error) {
	if f.findRequest != nil {
		return f.findRequest(ctx, id)
	}
	return nil, nil
}

func (f *fakeSessionStore) FindCancelledThrough(ctx context.Context, channelID string) (int64, error) {
	if f.findCancelled != nil {
		return f.findCancelled(ctx, channelID)
	}
	return 0, nil
}

func (f *fakeSessionStore) InsertRequest(ctx context.Context, id string, setOnInsert map[string]any) error {
	f.insertRequest++
	return nil
}

func (f *fakeSessionStore) SetSessionManualRequest(ctx context.Context, id, requestID string) error {
	f.manualRequest++
	return nil
}

func (f *fakeSessionStore) ExistsFollowerInSession(ctx context.Context, sessionID, channelID, userID string) (bool, error) {
	if f.existsFollower != nil {
		return f.existsFollower(ctx, sessionID, channelID, userID)
	}
	return false, nil
}

func (f *fakeSessionStore) ExpireRequests(ctx context.Context, now time.Time) error {
	f.calls = append(f.calls, "expireRequests")
	return nil
}

func (f *fakeSessionStore) FindStaleAuthorizing(ctx context.Context, now time.Time) (*RaidRequest, error) {
	f.calls = append(f.calls, "findStaleAuthorizing")
	return nil, nil
}

func (f *fakeSessionStore) FindAndLeaseModerationRequest(ctx context.Context, now time.Time, token string) (*RaidRequest, error) {
	f.calls = append(f.calls, "findAndLease")
	if f.findLease != nil {
		return f.findLease(ctx, now, token)
	}
	return nil, nil
}

func (f *fakeSessionStore) FindModerationFollowers(ctx context.Context, request RaidRequest) ([]RaidFollower, error) {
	if f.findModFollowers != nil {
		return f.findModFollowers(ctx, request)
	}
	return nil, nil
}

func (f *fakeSessionStore) CancelRequestFenced(ctx context.Context, id, token string) error {
	f.cancelFenced++
	return nil
}

func (f *fakeSessionStore) ReleaseRequestLease(ctx context.Context, id, token string) error {
	f.releaseLease++
	return nil
}

func (f *fakeSessionStore) ExistsSessionRetentionWiden(ctx context.Context, now time.Time) (bool, error) {
	f.calls = append(f.calls, "existsRetention")
	if f.existsRetention != nil {
		return f.existsRetention(ctx, now)
	}
	return false, nil
}

func (f *fakeSessionStore) ExistsSessionBackfill(ctx context.Context, now time.Time) (bool, error) {
	f.calls = append(f.calls, "existsBackfill")
	if f.existsBackfill != nil {
		return f.existsBackfill(ctx, now)
	}
	return false, nil
}

func (f *fakeSessionStore) ExistsReadyAuthorizing(ctx context.Context, now time.Time) (bool, error) {
	f.calls = append(f.calls, "existsAuthorizing")
	if f.existsAuthorizing != nil {
		return f.existsAuthorizing(ctx, now)
	}
	return false, nil
}

func (f *fakeSessionStore) ExistsReadyModerationRequest(ctx context.Context, now time.Time) (bool, error) {
	f.calls = append(f.calls, "existsModeration")
	if f.existsModeration != nil {
		return f.existsModeration(ctx, now)
	}
	return false, nil
}

func (f *fakeSessionStore) WidenFollowerPurge(ctx context.Context, sessionID string, purgeAt time.Time) error {
	f.widenFollowers = append(f.widenFollowers, purgeAt)
	return nil
}

func (f *fakeSessionStore) WidenSessionRetention(ctx context.Context, id string, expiresAt, purgeAt time.Time) error {
	f.widenExpires = append(f.widenExpires, expiresAt)
	f.widenPurge = append(f.widenPurge, purgeAt)
	return nil
}

type fakeDefenseCache struct {
	values    map[string]string
	eval      func(ctx context.Context, script string, keys []string, args ...any) (any, error)
	evalCalls int
}

func (c *fakeDefenseCache) Eval(ctx context.Context, script string, keys []string, args ...any) (any, error) {
	c.evalCalls++
	if c.eval != nil {
		return c.eval(ctx, script, keys, args...)
	}
	return []any{int64(0), ""}, nil
}

func (c *fakeDefenseCache) Get(ctx context.Context, key string) (string, bool, error) {
	if c.values == nil {
		return "", false, nil
	}
	value, ok := c.values[key]
	return value, ok, nil
}

func TestRunRaidSessionsTickProbeAndReadiness(t *testing.T) {
	ctx := context.Background()
	now := time.UnixMilli(1_800_000_000_000).UTC()
	clock := fixedClock{now: now}
	store := &fakeSessionStore{}
	cache := &fakeDefenseCache{}
	tick, err := RunRaidSessionsTick(ctx, store, cache, clock, false)
	if err != nil || tick.Events != 0 || tick.Ready {
		t.Fatalf("once tick = %#v err=%v", tick, err)
	}
	for _, call := range store.calls {
		if call == "existsRetention" || call == "existsBackfill" || call == "existsAuthorizing" || call == "existsModeration" {
			t.Fatalf("--once tick must not probe readiness: %v", store.calls)
		}
	}

	store = &fakeSessionStore{existsRetention: func(context.Context, time.Time) (bool, error) { return true, nil }}
	tick, err = RunRaidSessionsTick(ctx, store, cache, clock, true)
	if err != nil || !tick.Ready {
		t.Fatalf("ready tick = %#v err=%v", tick, err)
	}
	foundBackfill := false
	for _, call := range store.calls {
		if call == "existsBackfill" || call == "existsAuthorizing" || call == "existsModeration" {
			foundBackfill = true
		}
	}
	if foundBackfill {
		t.Fatalf("readiness should short-circuit: %v", store.calls)
	}

	allFalse := &fakeSessionStore{}
	tick, err = RunRaidSessionsTick(ctx, allFalse, cache, clock, true)
	if err != nil || tick.Ready {
		t.Fatalf("idle tick = %#v err=%v", tick, err)
	}
	if len(allFalse.calls) < 4 {
		t.Fatalf("expected all readiness probes, got %v", allFalse.calls)
	}
}

func TestExtendRaidHistoryRetentionWidensFollowerFirst(t *testing.T) {
	ctx := context.Background()
	now := time.UnixMilli(10 * 3600_000).UTC()
	clock := fixedClock{now: now}
	started := time.UnixMilli(3600_000).UTC()
	store := &fakeSessionStore{
		findRetentionWiden: func(context.Context, time.Time) (*RaidSession, error) {
			return &RaidSession{ID: "s", StartedAt: started, RetentionHours: 24}, nil
		},
	}
	count, err := ExtendRaidHistoryRetention(ctx, store, clock)
	if err != nil || count != 1 {
		t.Fatalf("extend = %d err=%v", count, err)
	}
	wantExpires := time.UnixMilli(started.UnixMilli() + 72*3600_000).UTC()
	wantPurge := time.UnixMilli(wantExpires.UnixMilli() + 3600_000).UTC()
	if len(store.widenFollowers) != 1 || store.widenFollowers[0].UnixMilli() != wantPurge.UnixMilli() {
		t.Fatalf("follower purge = %v", store.widenFollowers)
	}
	if len(store.widenExpires) != 1 || store.widenExpires[0].UnixMilli() != wantExpires.UnixMilli() ||
		store.widenPurge[0].UnixMilli() != wantPurge.UnixMilli() {
		t.Fatalf("session widen = %v %v", store.widenExpires, store.widenPurge)
	}
}

func TestRecordRaidSessionRepairsWindowAndFollowers(t *testing.T) {
	ctx := context.Background()
	now := time.UnixMilli(1_800_000_000_000).UTC()
	clock := fixedClock{now: now}
	markerAt := now.Add(-1000)
	nextAt := now.Add(time.Minute)
	lastFollow := now.Add(-500)
	marker := RaidMarker{
		ChannelID: "ch", EventID: "ev", ChannelLogin: "c", ChannelName: "C",
		RaiderChannelID: "r", RaiderChannelLogin: "rlogin", RaiderChannelName: "RName",
		RaidViewers: 77, CreatedAt: markerAt.UnixMilli(), ExpiresAt: now.Add(time.Hour).UnixMilli(),
	}
	sessionStore := &fakeSessionStore{
		findNextStart: func(context.Context, string, time.Time) (*RaidSession, error) {
			return &RaidSession{ID: "next", StartedAt: nextAt}, nil
		},
		findByID: func(_ context.Context, id string) (*RaidSession, error) {
			return &RaidSession{ID: id, ChannelID: "ch", StartedAt: markerAt, ExpiresAt: now.Add(72 * time.Hour)}, nil
		},
		findLastFollower: func(context.Context, string) (*time.Time, error) {
			return &lastFollow, nil
		},
	}
	got, err := RecordRaidSession(ctx, sessionStore, clock, marker)
	if err != nil || got == nil {
		t.Fatalf("record = %v err=%v", got, err)
	}
	wantID := RaidIdentity("ch", "ev")
	if sessionStore.insertedID != wantID {
		t.Fatalf("inserted id = %s want %s", sessionStore.insertedID, wantID)
	}
	if ended, ok := sessionStore.inserted["endedAt"].(time.Time); !ok || ended.UnixMilli() != nextAt.UnixMilli() {
		t.Fatalf("inserted endedAt = %#v", sessionStore.inserted["endedAt"])
	}
	if sessionStore.inserted["backfillDone"] != false || sessionStore.inserted["backfillCursor"] != "" || sessionStore.inserted["manualRequestID"] != "" {
		t.Fatalf("insert defaults = %#v", sessionStore.inserted)
	}
	if len(sessionStore.setEndedAt) != 1 || sessionStore.setEndedAt[0].UnixMilli() != nextAt.UnixMilli() {
		t.Fatalf("ended update = %v", sessionStore.setEndedAt)
	}
	if sessionStore.repairBefore == nil || sessionStore.repairBefore.UnixMilli() != markerAt.UnixMilli() {
		t.Fatalf("repair = %v", sessionStore.repairBefore)
	}
	if !sessionStore.updateFollowers.called || sessionStore.updateFollowers.nextStart == nil ||
		sessionStore.updateFollowers.nextStart.UnixMilli() != nextAt.UnixMilli() {
		t.Fatalf("followers update = %#v", sessionStore.updateFollowers)
	}
	wantPurge := markerAt.UnixMilli() + 73*3600_000
	if sessionStore.updateFollowers.purgeAt.UnixMilli() != wantPurge {
		t.Fatalf("follower purge = %d want %d", sessionStore.updateFollowers.purgeAt.UnixMilli(), wantPurge)
	}
	if len(sessionStore.captureMax) != 1 || sessionStore.captureMax[0].UnixMilli() != lastFollow.UnixMilli()+QuietMs {
		t.Fatalf("capture max = %v", sessionStore.captureMax)
	}
}

func TestRecordRaidFollowAddsLiveEligibility(t *testing.T) {
	ctx := context.Background()
	now := time.UnixMilli(1_800_000_000_000).UTC()
	clock := fixedClock{now: now}
	session := &RaidSession{
		ID: "s1", ChannelID: "ch", StartedAt: now.Add(-time.Minute),
		CaptureUntil: now.Add(time.Minute), ExpiresAt: now.Add(time.Hour),
	}
	store := &fakeSessionStore{
		findSessionAt: func(context.Context, string, time.Time, time.Time) (*RaidSession, error) {
			return session, nil
		},
	}
	stateJSON := `{"mode":"attack","channelID":"ch","channelLogin":"c","channelName":"C","modeStartedAt":1,"burstStartedAt":1,"expiresAt":` +
		formatJSInt(now.Add(time.Minute).UnixMilli()) + `,"triggeredBy":"manual","lastTransitionReason":"manual_raid_session","lastUpdatedAt":1,"raidSessionID":"s1","raidRequestID":"req1"}`
	cache := &fakeDefenseCache{values: map[string]string{
		FollowDefenseKeys("ch").State: stateJSON,
	}}
	follow := RaidFollow{
		EventID: "ev", ChannelID: "ch", FollowerID: "u1", FollowerLogin: "login", FollowerName: "Name",
		FollowedAt: now.Add(-time.Second).UTC().Format("2006-01-02T15:04:05.000Z"), ReceivedAt: now.UnixMilli(),
	}
	resolved, err := RecordRaidFollow(ctx, store, cache, clock, follow)
	if err != nil || resolved == nil || resolved.ID != "s1" {
		t.Fatalf("record follow = %v err=%v", resolved, err)
	}
	if store.upsertFollower["userID"] != "u1" || store.upsertFollower["sessionID"] != "s1" {
		t.Fatalf("follower doc = %#v", store.upsertFollower)
	}
	if queued, ok := store.upsertFollower["queuedRequestIDs"].([]string); !ok || len(queued) != 0 {
		t.Fatalf("follower default arrays = %#v", store.upsertFollower)
	}
	if len(store.addEligible) != 1 || store.addEligible[0] != RaidIdentity("ch", "ev")+":s1:req1" {
		t.Fatalf("eligible add = %v", store.addEligible)
	}
	if len(store.activateReq) != 1 || store.activateReq[0] != "req1" {
		t.Fatalf("activate = %v", store.activateReq)
	}
	// A future followedAt is ignored.
	store2 := &fakeSessionStore{}
	future := follow
	future.FollowedAt = now.Add(time.Minute).UTC().Format("2006-01-02T15:04:05.000Z")
	if got, err := RecordRaidFollow(ctx, store2, cache, clock, future); got != nil || err != nil {
		t.Fatalf("future follow = %v err=%v", got, err)
	}
}

func formatJSInt(v int64) string {
	if v == 0 {
		return "0"
	}
	negative := v < 0
	if negative {
		v = -v
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	if negative {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

func TestRequestRaidBansPlanEntitlements(t *testing.T) {
	ctx := context.Background()
	now := time.UnixMilli(1_800_000_000_000).UTC()
	clock := fixedClock{now: now}
	session := &RaidSession{
		ID: "s1", ChannelID: "ch", StartedAt: now.Add(-time.Minute),
		CaptureUntil: now.Add(time.Minute), ExpiresAt: now.Add(time.Hour),
	}
	store := &fakeSessionStore{
		findForRequest: func(context.Context, string, string, time.Time) (*RaidSession, error) {
			return session, nil
		},
		findPlanTier: func(context.Context, string) (string, error) { return "free", nil },
	}
	cache := &fakeDefenseCache{}
	_, err := RequestRaidBans(ctx, store, cache, clock, "ch", "s1", "actor", "req1", "", false, "history")
	var httpErr *HTTPError
	if !errors.As(err, &httpErr) || httpErr.Status != 403 ||
		httpErr.Message != "Premium is required to ban raid sessions from history" {
		t.Fatalf("entitlement err = %#v", err)
	}
	store.existsFollower = func(context.Context, string, string, string) (bool, error) { return true, nil }
	_, err = RequestRaidBans(ctx, store, cache, clock, "ch", "s1", "actor", "req2", "u1", false, "history")
	if !errors.As(err, &httpErr) || httpErr.Status != 403 ||
		httpErr.Message != "Pro is required to ban individual raid followers from history" {
		t.Fatalf("individual entitlement err = %#v", err)
	}
}

func TestRequestRaidBansRejectsExpiredLiveStateWithoutWrites(t *testing.T) {
	ctx := context.Background()
	now := time.UnixMilli(1_800_000_000_000).UTC()
	clock := fixedClock{now: now}
	session := &RaidSession{
		ID: "s1", ChannelID: "ch", StartedAt: now.Add(-time.Minute),
		CaptureUntil: now.Add(time.Minute), ExpiresAt: now.Add(time.Hour),
	}
	for _, testCase := range []struct {
		name      string
		expiresAt int64
	}{
		{"expired", now.Add(-time.Millisecond).UnixMilli()},
		{"expires-now-boundary", now.UnixMilli()},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			stateJSON := `{"mode":"attack","channelID":"ch","channelLogin":"c","channelName":"C","modeStartedAt":1,"burstStartedAt":1,"expiresAt":` +
				formatJSInt(testCase.expiresAt) + `,"triggeredBy":"manual","lastTransitionReason":"manual_raid_session","lastUpdatedAt":1,"raidSessionID":"s1","raidRequestID":"req-old"}`
			store := &fakeSessionStore{
				findForRequest: func(context.Context, string, string, time.Time) (*RaidSession, error) {
					return session, nil
				},
				findPlanTier: func(context.Context, string) (string, error) { return "free", nil },
			}
			cache := &fakeDefenseCache{values: map[string]string{
				FollowDefenseKeys("ch").State: stateJSON,
			}}
			_, err := RequestRaidBans(ctx, store, cache, clock, "ch", "s1", "actor", "req-new", "", true, "live")
			var httpErr *HTTPError
			if !errors.As(err, &httpErr) || httpErr.Status != 409 ||
				httpErr.Message != "Free channels can activate raid attack mode only while live protection is active" {
				t.Fatalf("stale state error = %#v", err)
			}
			if store.insertRequest != 0 || store.manualRequest != 0 || cache.evalCalls != 0 || len(store.activateReq) != 0 {
				t.Fatalf("stale authorization wrote: insert=%d manual=%d eval=%d activate=%v",
					store.insertRequest, store.manualRequest, cache.evalCalls, store.activateReq)
			}
		})
	}
}

func TestProcessRaidModerationRequestsCancelsDisabledChannel(t *testing.T) {
	ctx := context.Background()
	now := time.UnixMilli(1_800_000_000_000).UTC()
	clock := fixedClock{now: now}
	requested := now.Add(-time.Minute)
	request := &RaidRequest{
		ID: "req1", ChannelID: "ch", SessionID: "s1", RequestedAt: requested,
		ExpiresAt: now.Add(time.Hour), Status: "pending",
	}
	disabled := false
	store := &fakeSessionStore{
		findLease: func(context.Context, time.Time, string) (*RaidRequest, error) { return request, nil },
		findSettings: func(context.Context, string) (DefenseSettings, error) {
			return DefenseSettings{Present: true, Enabled: &disabled}, nil
		},
	}
	cache := &fakeDefenseCache{}
	count, err := ProcessRaidModerationRequests(ctx, store, cache, clock)
	if err != nil || count != 0 {
		t.Fatalf("cancel tick = %d err=%v", count, err)
	}
	if store.cancelFenced != 1 || store.releaseLease != 1 {
		t.Fatalf("cancel=%d release=%d", store.cancelFenced, store.releaseLease)
	}
}

func TestFindRaidSessionAtCaptureAndEndedBounds(t *testing.T) {
	ctx := context.Background()
	now := time.UnixMilli(1_800_000_000_000).UTC()
	capture := now.Add(10 * time.Millisecond)
	ended := now.Add(20 * time.Millisecond)
	session := &RaidSession{ID: "s", CaptureUntil: capture, EndedAt: &ended}
	store := &fakeSessionStore{findSessionAt: func(context.Context, string, time.Time, time.Time) (*RaidSession, error) {
		return session, nil
	}}
	if got, err := FindRaidSessionAt(ctx, store, "ch", now.UnixMilli(), now); err != nil || got == nil {
		t.Fatalf("capture check: %v %v", got, err)
	}
	if got, err := FindRaidSessionAt(ctx, store, "ch", capture.UnixMilli()+1, now); err != nil || got != nil {
		t.Fatalf("beyond capture: %v %v", got, err)
	}
	session.CaptureUntil = ended
	if got, err := FindRaidSessionAt(ctx, store, "ch", ended.UnixMilli(), now); err != nil || got != nil {
		t.Fatalf("ended boundary must be exclusive: %v %v", got, err)
	}
}

func TestMarkerFromMapParsesNumericTimes(t *testing.T) {
	marker := MarkerFromMap(bson.M{
		"channelID": "ch", "channelLogin": "c", "channelName": "C", "raiderChannelID": "r",
		"raiderChannelLogin": "rl", "raiderChannelName": "rn", "raidViewers": int64(12),
		"createdAt": int64(1000), "expiresAt": int64(2000), "eventID": "ev",
	})
	if marker.ChannelID != "ch" || marker.RaidViewers != 12 || marker.CreatedAt != 1000 || marker.ExpiresAt != 2000 || marker.EventID != "ev" {
		t.Fatalf("marker = %#v", marker)
	}
}
