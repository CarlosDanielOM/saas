package roles

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func TestCachedLiveStatusReadsFreshLiveBoard(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	channels := []map[string]any{
		{
			"channelID": "42",
			"title":     "¡Directo ñandú 😀!",
			"gameName":  "Just Chatting",
			"viewers":   120,
			"startedAt": "2026-12-17T11:30:00.000Z",
			"fetchedAt": "2026-12-17T11:59:30.000Z",
		},
		{
			"channelID": "43",
			"title":     "stale",
			"fetchedAt": "2026-12-17T11:58:00.000Z",
		},
	}
	encoded, _ := json.Marshal(channels)
	cache := newFakeCache()
	cache.values[siteAnalyticsLiveChannelsKey] = string(encoded)
	reader := NewLiveStatusReader(rolesTestEnv(&fakeTwitch{}, &fakeLogger{}, &fakeClock{now: now}, nil), cache)
	status, err := reader.CachedLiveStatus(context.Background(), " 42 ")
	if err != nil {
		t.Fatalf("CachedLiveStatus error: %v", err)
	}
	if !status.IsLive || status.Stream == nil || status.Stream.Title != "¡Directo ñandú 😀!" ||
		status.Stream.GameName != "Just Chatting" || status.Stream.ViewerCount != 120 ||
		status.Stream.StartedAt != "2026-12-17T11:30:00.000Z" ||
		status.CheckedAt != "2026-12-17T11:59:30.000Z" {
		t.Fatalf("status = %+v stream=%+v", status, status.Stream)
	}
	stale, err := reader.CachedLiveStatus(context.Background(), "43")
	if err != nil {
		t.Fatalf("stale error: %v", err)
	}
	if stale.IsLive || stale.Stream != nil {
		t.Fatalf("stale status = %+v", stale)
	}
	missing, err := reader.CachedLiveStatus(context.Background(), "99")
	if err != nil || missing.IsLive || missing.CheckedAt != "2026-12-17T12:00:00.000Z" {
		t.Fatalf("missing = %+v err=%v", missing, err)
	}
}

func TestCachedLiveStatusHonorsEnvStaleThresholdAndEmptyChannel(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	channels := []map[string]any{{
		"channelID": "42",
		"fetchedAt": "2026-12-17T11:58:00.000Z", // 120 s old
	}}
	encoded, _ := json.Marshal(channels)
	cache := newFakeCache()
	cache.values[siteAnalyticsLiveChannelsKey] = string(encoded)
	env := rolesTestEnv(&fakeTwitch{}, &fakeLogger{}, &fakeClock{now: now}, map[string]string{
		"SITE_ANALYTICS_LIVE_CHANNELS_STALE_AFTER_MS": "120000",
	})
	status, err := NewLiveStatusReader(env, cache).CachedLiveStatus(context.Background(), "42")
	if err != nil || !status.IsLive {
		t.Fatalf("120s threshold status = %+v err=%v", status, err)
	}
	// 1000 clamps to the 30 s minimum, so the 120 s old entry is stale.
	clampedEnv := rolesTestEnv(&fakeTwitch{}, &fakeLogger{}, &fakeClock{now: now}, map[string]string{
		"SITE_ANALYTICS_LIVE_CHANNELS_STALE_AFTER_MS": "1000",
	})
	clamped, err := NewLiveStatusReader(clampedEnv, cache).CachedLiveStatus(context.Background(), "42")
	if err != nil || clamped.IsLive {
		t.Fatalf("clamped threshold status = %+v err=%v", clamped, err)
	}
	empty, err := NewLiveStatusReader(env, cache).CachedLiveStatus(context.Background(), "   ")
	if err != nil || empty.IsLive {
		t.Fatalf("empty status = %+v err=%v", empty, err)
	}
}

func TestCachedLiveStatusInvalidBoardAndCacheError(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	env := rolesTestEnv(&fakeTwitch{}, &fakeLogger{}, &fakeClock{now: now}, nil)
	for _, raw := range []string{"not-json", `{"channelID":"42"}`, `[{"title":"missing id"}]`, `[null, 3, {"channelID":null}]`} {
		cache := newFakeCache()
		cache.values[siteAnalyticsLiveChannelsKey] = raw
		status, err := NewLiveStatusReader(env, cache).CachedLiveStatus(context.Background(), "42")
		if err != nil || status.IsLive {
			t.Fatalf("raw %q -> status=%+v err=%v", raw, status, err)
		}
	}
	cache := newFakeCache()
	cache.getErr = errors.New("cache down 😀")
	_, err := NewLiveStatusReader(env, cache).CachedLiveStatus(context.Background(), "42")
	if err == nil || err.Error() != "cache down 😀" {
		t.Fatalf("error = %v", err)
	}
}

func TestCachedLiveStatusInvalidFetchedAtIsStale(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	encoded, _ := json.Marshal([]map[string]any{{
		"channelID": "42",
		"fetchedAt": "not-a-date",
	}})
	cache := newFakeCache()
	cache.values[siteAnalyticsLiveChannelsKey] = string(encoded)
	status, err := NewLiveStatusReader(rolesTestEnv(&fakeTwitch{}, &fakeLogger{}, &fakeClock{now: now}, nil), cache).
		CachedLiveStatus(context.Background(), "42")
	if err != nil || status.IsLive {
		t.Fatalf("status = %+v err=%v", status, err)
	}
}
