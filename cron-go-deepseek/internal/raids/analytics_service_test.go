package raids

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"go.mongodb.org/mongo-driver/v2/bson"
)

type fakeAnalyticsStore struct {
	AnalyticsStore

	upserts  []map[string]any
	upsertID []string
	queues   []string

	claim       func(ctx context.Context, now, wallNow time.Time, owner string, lease time.Duration) (map[string]any, error)
	findDue     func(ctx context.Context, channelID string, rangeStart, now, repairBefore time.Time, limit int) ([]FollowDueRow, error)
	hasPending  func(ctx context.Context, channelID string, rangeStart, now, repairBefore time.Time, excludeIDs []string) (bool, error)
	scan        func(ctx context.Context, channelID string, now time.Time, add func(bson.Raw) error) error
	agg         func(ctx context.Context, channelID string, days int, now time.Time) (map[string]any, error)
	rec         func(ctx context.Context, channelID string, peers []string, now time.Time) (map[string]time.Time, error)
	publish     func(ctx context.Context, id, owner string, dirtyAt *time.Time, wallNow time.Time, values map[string]any, unsetNext bool) (bool, error)
	markError   func(ctx context.Context, id, owner string, dirtyAt *time.Time, wallNow time.Time, next time.Time) error
	release     func(ctx context.Context, id, owner string) error
	assertOwner func(ctx context.Context, id, owner string, wallNow time.Time) (bool, error)
	backlog     func(ctx context.Context, now time.Time) (int64, bool, time.Time, error)

	publishedCalls []map[string]any
	markedErrors   int
	released       int
	unsetNextSeen  bool
}

func (f *fakeAnalyticsStore) UpsertHistory(ctx context.Context, id string, setOnInsert map[string]any) error {
	f.upsertID = append(f.upsertID, id)
	f.upserts = append(f.upserts, setOnInsert)
	return nil
}

func (f *fakeAnalyticsStore) QueueSummary(ctx context.Context, channelID string, now time.Time) error {
	f.queues = append(f.queues, channelID)
	return nil
}

func (f *fakeAnalyticsStore) ClaimSummary(ctx context.Context, now, wallNow time.Time, owner string, lease time.Duration) (map[string]any, error) {
	if f.claim != nil {
		return f.claim(ctx, now, wallNow, owner, lease)
	}
	return nil, nil
}

func (f *fakeAnalyticsStore) FindFollowDue(ctx context.Context, channelID string, rangeStart, now, repairBefore time.Time, limit int) ([]FollowDueRow, error) {
	if f.findDue != nil {
		return f.findDue(ctx, channelID, rangeStart, now, repairBefore, limit)
	}
	return nil, nil
}

func (f *fakeAnalyticsStore) HasPendingFollow(ctx context.Context, channelID string, rangeStart, now, repairBefore time.Time, excludeIDs []string) (bool, error) {
	if f.hasPending != nil {
		return f.hasPending(ctx, channelID, rangeStart, now, repairBefore, excludeIDs)
	}
	return false, nil
}

func (f *fakeAnalyticsStore) ScanSourceRows(ctx context.Context, channelID string, now time.Time, add func(bson.Raw) error) error {
	if f.scan != nil {
		return f.scan(ctx, channelID, now, add)
	}
	return nil
}

func (f *fakeAnalyticsStore) AggregatePeriod(ctx context.Context, channelID string, days int, now time.Time) (map[string]any, error) {
	if f.agg != nil {
		return f.agg(ctx, channelID, days, now)
	}
	return map[string]any{"totals": []any{}, "incoming": []any{}, "topIncoming": []any{}}, nil
}

func (f *fakeAnalyticsStore) AggregateReciprocity(ctx context.Context, channelID string, peers []string, now time.Time) (map[string]time.Time, error) {
	if f.rec != nil {
		return f.rec(ctx, channelID, peers, now)
	}
	return map[string]time.Time{}, nil
}

func (f *fakeAnalyticsStore) PublishSummary(ctx context.Context, id, owner string, dirtyAt *time.Time, wallNow time.Time, values map[string]any, unsetNext bool) (bool, error) {
	f.unsetNextSeen = f.unsetNextSeen || unsetNext
	f.publishedCalls = append(f.publishedCalls, values)
	if f.publish != nil {
		return f.publish(ctx, id, owner, dirtyAt, wallNow, values, unsetNext)
	}
	return true, nil
}

func (f *fakeAnalyticsStore) MarkSummaryError(ctx context.Context, id, owner string, dirtyAt *time.Time, wallNow time.Time, next time.Time) error {
	f.markedErrors++
	if f.markError != nil {
		return f.markError(ctx, id, owner, dirtyAt, wallNow, next)
	}
	return nil
}

func (f *fakeAnalyticsStore) ReleaseSummary(ctx context.Context, id, owner string) error {
	f.released++
	if f.release != nil {
		return f.release(ctx, id, owner)
	}
	return nil
}

func (f *fakeAnalyticsStore) AssertSummaryOwner(ctx context.Context, id, owner string, wallNow time.Time) (bool, error) {
	if f.assertOwner != nil {
		return f.assertOwner(ctx, id, owner, wallNow)
	}
	return true, nil
}

func (f *fakeAnalyticsStore) BacklogHealth(ctx context.Context, now time.Time) (int64, bool, time.Time, error) {
	if f.backlog != nil {
		return f.backlog(ctx, now)
	}
	return 0, false, time.Time{}, nil
}

type fixedClock struct{ now time.Time }

func (c fixedClock) Now() time.Time { return c.now }

func TestApplyRaidAnalyticsEventIgnoresAndValidates(t *testing.T) {
	ctx := context.Background()
	now := time.UnixMilli(1_800_000_000_000).UTC()
	store := &fakeAnalyticsStore{}
	event := bson.M{
		"source":     "twitch-eventsub",
		"type":       "channel.raid.received",
		"channelID":  "ch",
		"eventKey":   "key",
		"occurredAt": now.Add(-time.Minute),
		"expiresAt":  now.Add(time.Hour),
		"payload": bson.M{"event": bson.M{
			"from_broadcaster_user_id":    "peer",
			"from_broadcaster_user_login": "peerlogin",
			"from_broadcaster_user_name":  strings.Repeat("😀", 70),
			"viewers":                     10,
		}},
	}
	// Non-raid and expired events return without writes.
	nonRaid := bson.M{"source": "twitch-eventsub", "type": "channel.follow.received", "channelID": "ch"}
	if err := ApplyRaidAnalyticsEventWithStore(ctx, store, nonRaid, now); err != nil || len(store.queues) != 0 {
		t.Fatalf("non-raid event = %v queues=%v", err, store.queues)
	}
	expired := bson.M{"source": "twitch-eventsub", "type": "channel.raid.received", "channelID": "ch", "expiresAt": now}
	if err := ApplyRaidAnalyticsEventWithStore(ctx, store, expired, now); err != nil || len(store.queues) != 0 {
		t.Fatalf("expired event = %v queues=%v", err, store.queues)
	}
	// Missing viewers is invalid.
	bad := bson.M{
		"source": "twitch-eventsub", "type": "channel.raid.received", "channelID": "ch", "eventKey": "key",
		"expiresAt": now.Add(time.Hour), "occurredAt": now.Add(-time.Minute),
		"payload": bson.M{"event": bson.M{"from_broadcaster_user_id": "peer"}},
	}
	if err := ApplyRaidAnalyticsEventWithStore(ctx, store, bad, now); err == nil || err.Error() != "Invalid raid history payload" {
		t.Fatalf("invalid viewers err = %v", err)
	}
	// Valid incoming writes the deterministic history id and queues summary.
	if err := ApplyRaidAnalyticsEventWithStore(ctx, store, event, now); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("ch:key"))
	wantID := hex.EncodeToString(sum[:])
	if len(store.upsertID) != 1 || store.upsertID[0] != wantID {
		t.Fatalf("history id = %v want %s", store.upsertID, wantID)
	}
	doc := store.upserts[0]
	if doc["direction"] != "incoming" || doc["peerID"] != "peer" || doc["peerLogin"] != "peerlogin" || doc["viewers"] != float64(10) {
		t.Fatalf("history doc = %#v", doc)
	}
	peerName, _ := doc["peerName"].(string)
	if !utf8.ValidString(peerName) || utf8.RuneCountInString(peerName) != 64 {
		t.Fatalf("peerName runes=%d valid=%v", utf8.RuneCountInString(peerName), utf8.ValidString(peerName))
	}
	if len(store.queues) != 1 || store.queues[0] != "ch" {
		t.Fatalf("queued summaries = %v", store.queues)
	}
}

func TestProjectRaidSummaryEmptyClaimAndFailurePhases(t *testing.T) {
	ctx := context.Background()
	now := time.UnixMilli(1_800_000_000_000).UTC()
	clock := fixedClock{now: now}

	empty := &fakeAnalyticsStore{}
	result, err := ProjectRaidSummaryOnceObserved(ctx, empty, now, clock)
	if err != nil {
		t.Fatal(err)
	}
	if result.Channels != 0 || result.Published != 0 || len(result.Phases) != 1 {
		t.Fatalf("empty result = %#v", result)
	}
	if _, ok := result.Phases["claimMs"]; !ok {
		t.Fatalf("missing claim phase: %#v", result.Phases)
	}

	failing := &fakeAnalyticsStore{
		claim: func(context.Context, time.Time, time.Time, string, time.Duration) (map[string]any, error) {
			return map[string]any{"_id": "ch"}, nil
		},
		findDue: func(context.Context, string, time.Time, time.Time, time.Time, int) ([]FollowDueRow, error) {
			return nil, errors.New("fixture follow query failure")
		},
	}
	_, err = ProjectRaidSummaryOnceObserved(ctx, failing, now, clock)
	var projectionErr *RaidProjectionError
	if !errors.As(err, &projectionErr) {
		t.Fatalf("expected RaidProjectionError, got %v", err)
	}
	if projectionErr.Channels != 1 || projectionErr.Error() != "Raid analytics projection failed" || !strings.Contains(projectionErr.Cause.Error(), "fixture follow query failure") {
		t.Fatalf("projection error = %#v", projectionErr)
	}
	if _, ok := projectionErr.Phases()["claimMs"]; !ok {
		t.Fatalf("claim phase missing on error: %#v", projectionErr.Phases())
	}
	if _, ok := projectionErr.Phases()["followQueriesMs"]; !ok {
		t.Fatalf("follow phase missing on error: %#v", projectionErr.Phases())
	}
	if _, ok := projectionErr.Phases()["releaseMs"]; !ok {
		t.Fatalf("release phase missing on error: %#v", projectionErr.Phases())
	}
	if failing.markedErrors != 1 || failing.released != 1 {
		t.Fatalf("error marker=%d release=%d", failing.markedErrors, failing.released)
	}
}

func TestProjectRaidSummaryPublishesEmptyHistoryPayload(t *testing.T) {
	ctx := context.Background()
	now := time.UnixMilli(1_800_000_000_000).UTC()
	clock := fixedClock{now: now}
	store := &fakeAnalyticsStore{
		claim: func(context.Context, time.Time, time.Time, string, time.Duration) (map[string]any, error) {
			return map[string]any{"_id": "ch"}, nil
		},
	}
	result, err := ProjectRaidSummaryOnceObserved(ctx, store, now, clock)
	if err != nil {
		t.Fatal(err)
	}
	if result.Channels != 1 || result.Published != 1 {
		t.Fatalf("result = %#v", result)
	}
	if len(store.publishedCalls) != 1 || !store.unsetNextSeen {
		t.Fatalf("publish calls=%d unsetNext=%v", len(store.publishedCalls), store.unsetNextSeen)
	}
	values := store.publishedCalls[0]
	if values["error"] != false || values["rustPending"] != false {
		t.Fatalf("publish values = %#v", values)
	}
	refresh, ok := values["rustRefresh"].(bson.M)
	if !ok || refresh["version"] != 1 || refresh["fingerprint"] != hex.EncodeToString(mustSHA256(nil)) {
		t.Fatalf("refresh = %#v", values["rustRefresh"])
	}
	payload, ok := values["payload"].(map[string]any)
	if !ok {
		t.Fatalf("payload = %#v", values["payload"])
	}
	period7, ok := payload["7"].(map[string]any)
	if !ok || period7["days"] != 7 {
		t.Fatalf("payload 7 = %#v", payload["7"])
	}
	if store.markedErrors != 0 || store.released != 1 {
		t.Fatalf("markedErrors=%d released=%d", store.markedErrors, store.released)
	}
	for _, key := range []string{"claimMs", "followQueriesMs", "period7Ms", "period30Ms", "reciprocityMs", "publishMs", "releaseMs"} {
		if _, ok := result.Phases[key]; !ok {
			t.Fatalf("missing phase %s: %#v", key, result.Phases)
		}
	}
}

func TestRaidAnalyticsBacklogHealthMapping(t *testing.T) {
	ctx := context.Background()
	now := time.UnixMilli(100000).UTC()
	oldest := now.Add(-500 * time.Millisecond)
	store := &fakeAnalyticsStore{
		backlog: func(context.Context, time.Time) (int64, bool, time.Time, error) {
			return 3, true, oldest, nil
		},
	}
	health, err := RaidAnalyticsBacklogHealth(ctx, store, now)
	if err != nil {
		t.Fatal(err)
	}
	if health.DueChannels != 3 || health.OldestDueAgeMs == nil || *health.OldestDueAgeMs != 500 {
		t.Fatalf("health = %#v", health)
	}
	empty := &fakeAnalyticsStore{}
	health, err = RaidAnalyticsBacklogHealth(ctx, empty, now)
	if err != nil || health.DueChannels != 0 || health.OldestDueAgeMs != nil {
		t.Fatalf("empty health = %#v err=%v", health, err)
	}
	failing := &fakeAnalyticsStore{backlog: func(context.Context, time.Time) (int64, bool, time.Time, error) {
		return 0, false, time.Time{}, errors.New("health failure")
	}}
	if _, err := RaidAnalyticsBacklogHealth(ctx, failing, now); err == nil {
		t.Fatal("expected health failure")
	}
}

func mustSHA256(data []byte) []byte {
	sum := sha256.Sum256(data)
	return sum[:]
}
