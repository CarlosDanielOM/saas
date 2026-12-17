package activity

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"dimacron/internal/platform"
)

type fakeEmoteCache struct {
	mu       sync.Mutex
	data     map[string]string
	ttls     map[string]time.Duration
	getCalls int
	setCalls int
	failGet  bool
	failSet  bool
}

func newFakeEmoteCache() *fakeEmoteCache {
	return &fakeEmoteCache{data: make(map[string]string), ttls: make(map[string]time.Duration)}
}

func (c *fakeEmoteCache) Get(ctx context.Context, key string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.getCalls++
	if c.failGet {
		return "", errors.New("cache get failed")
	}
	return c.data[key], nil
}

func (c *fakeEmoteCache) Set(ctx context.Context, key, value string, ttl time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.setCalls++
	if c.failSet {
		return errors.New("cache set failed")
	}
	c.data[key] = value
	c.ttls[key] = ttl
	return nil
}

type fakeEmoteHelix struct {
	mu       sync.Mutex
	calls    int32
	auth     platform.TwitchAuth
	method   string
	path     string
	query    url.Values
	response platform.HelixResponse
	err      error
	block    chan struct{}
	entered  chan struct{}
}

func (h *fakeEmoteHelix) Helix(ctx context.Context, auth platform.TwitchAuth, method, path string, query url.Values, body any) (platform.HelixResponse, error) {
	atomic.AddInt32(&h.calls, 1)
	h.mu.Lock()
	h.auth = auth
	h.method = method
	h.path = path
	h.query = query
	h.mu.Unlock()
	if h.entered != nil {
		select {
		case h.entered <- struct{}{}:
		default:
		}
	}
	if h.block != nil {
		select {
		case <-h.block:
		case <-ctx.Done():
			return platform.HelixResponse{}, ctx.Err()
		}
	}
	return h.response, h.err
}

func TestCatalogLoaderFetchesAndCaches(t *testing.T) {
	now := time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)
	clock := newManualClock(now)
	cache := newFakeEmoteCache()
	longName := strings.Repeat("😀", 70)
	helix := &fakeEmoteHelix{response: platform.HelixResponse{
		Status: 200,
		Body:   []byte(`{"data":[{"id":"25","name":"Kappa"},{"id":"abc_1","name":"` + longName + `"}],"pagination":{}}`),
	}}
	loader := NewCatalogLoader(cache, helix, clock)
	result, err := loader.Get(context.Background(), "12345")
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "ready" || len(result.Emotes) != 2 {
		t.Fatalf("catalog = %+v", result)
	}
	if len([]rune(result.Emotes[1].Name)) != 64 {
		t.Fatalf("emote name runes = %d", len([]rune(result.Emotes[1].Name)))
	}
	if result.CheckedAt == nil || *result.CheckedAt != "2026-10-19T12:00:00.000Z" {
		t.Fatalf("checkedAt = %v", result.CheckedAt)
	}
	if atomic.LoadInt32(&helix.calls) != 1 || helix.path != "chat/emotes" || helix.method != "GET" || helix.auth.Kind != platform.TwitchAuthApp {
		t.Fatalf("helix call = %d %s %s %+v", helix.calls, helix.method, helix.path, helix.auth)
	}
	if helix.query.Get("broadcaster_id") != "12345" {
		t.Fatalf("query = %v", helix.query)
	}
	key := "twitch:12345:emote-catalog:v1"
	cache.mu.Lock()
	raw, exists := cache.data[key]
	ttl := cache.ttls[key]
	cache.mu.Unlock()
	if !exists || ttl != 24*time.Hour {
		t.Fatalf("cache write = %v ttl=%v", exists, ttl)
	}
	var saved map[string]any
	if err := json.Unmarshal([]byte(raw), &saved); err != nil {
		t.Fatalf("cache json = %v", err)
	}
	if saved["checkedAt"] != "2026-10-19T12:00:00.000Z" {
		t.Fatalf("cached checkedAt = %v", saved["checkedAt"])
	}
	if got := int64(saved["retryAt"].(float64)); got != now.Add(time.Hour).UnixMilli() {
		t.Fatalf("cached retryAt = %d", got)
	}
}

func TestCatalogLoaderFreshCacheSkipsFetchAndStaleFailurePreserves(t *testing.T) {
	now := time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)
	clock := newManualClock(now)
	cache := newFakeEmoteCache()
	checked := "2026-10-19T12:00:00.000Z"
	key := "twitch:12345:emote-catalog:v1"
	cache.data[key] = `{"emotes":[{"id":"25","name":"Kappa"}],"checkedAt":"` + checked + `","retryAt":` + JSNumberString(float64(now.Add(time.Hour).UnixMilli())) + `}`

	helix := &fakeEmoteHelix{response: platform.HelixResponse{Status: 503}}
	loader := NewCatalogLoader(cache, helix, clock)
	result, err := loader.Get(context.Background(), "12345")
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "ready" || len(result.Emotes) != 1 || atomic.LoadInt32(&helix.calls) != 0 {
		t.Fatalf("fresh cache result = %+v calls=%d", result, helix.calls)
	}

	// Two hours later the retry gate has passed; a failed fetch keeps stale data.
	later := now.Add(2 * time.Hour)
	clock.SetNow(later)
	// Make the cached retryAt definitely in the past for this stale age.
	cache.data[key] = `{"emotes":[{"id":"25","name":"Kappa"}],"checkedAt":"` + checked + `","retryAt":0}`
	result, err = loader.Get(context.Background(), "12345")
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "stale" || len(result.Emotes) != 1 || result.CheckedAt == nil || *result.CheckedAt != checked {
		t.Fatalf("stale result = %+v", result)
	}
	if atomic.LoadInt32(&helix.calls) != 1 {
		t.Fatalf("helix calls = %d", helix.calls)
	}
	var saved map[string]any
	if err := json.Unmarshal([]byte(cache.data[key]), &saved); err != nil {
		t.Fatal(err)
	}
	if got := int64(saved["retryAt"].(float64)); got != later.Add(time.Minute).UnixMilli() {
		t.Fatalf("failure retryAt = %d", got)
	}

	// After a day the preserved list is no longer served, but its checkedAt stays.
	clock.SetNow(now.Add(26 * time.Hour))
	cache.data[key] = `{"emotes":[{"id":"25","name":"Kappa"}],"checkedAt":"` + checked + `","retryAt":0}`
	result, err = loader.Get(context.Background(), "12345")
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "unavailable" || len(result.Emotes) != 0 || result.CheckedAt == nil || *result.CheckedAt != checked {
		t.Fatalf("expired result = %+v", result)
	}
}

func TestCatalogLoaderRetryGateCorruptCacheAndErrors(t *testing.T) {
	now := time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)
	clock := newManualClock(now)
	key := "twitch:12345:emote-catalog:v1"
	cache := newFakeEmoteCache()
	cache.data[key] = `{"emotes":[{"id":"25","name":"Kappa"}],"checkedAt":"2026-10-19T10:00:00.000Z","retryAt":` + JSNumberString(float64(now.Add(30*time.Second).UnixMilli())) + `}`
	helix := &fakeEmoteHelix{response: platform.HelixResponse{Status: 200, Body: []byte(`{"data":[]}`)}}
	loader := NewCatalogLoader(cache, helix, clock)
	result, err := loader.Get(context.Background(), "12345")
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "stale" || atomic.LoadInt32(&helix.calls) != 0 {
		t.Fatalf("retry gate result = %+v calls=%d", result, helix.calls)
	}

	// Corrupt cache entries are ignored and repaired from a failed fetch.
	cache2 := newFakeEmoteCache()
	cache2.data[key] = `{"emotes":[{"id":"bad id!","name":"x"}],"checkedAt":null,"retryAt":0}`
	helix2 := &fakeEmoteHelix{response: platform.HelixResponse{Status: 503}}
	loader2 := NewCatalogLoader(cache2, helix2, clock)
	result, err = loader2.Get(context.Background(), "12345")
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "unavailable" || len(result.Emotes) != 0 || result.CheckedAt != nil {
		t.Fatalf("corrupt repair result = %+v", result)
	}
	if atomic.LoadInt32(&helix2.calls) != 1 {
		t.Fatalf("corrupt cache must fetch: calls=%d", helix2.calls)
	}
	var saved map[string]any
	if err := json.Unmarshal([]byte(cache2.data[key]), &saved); err != nil {
		t.Fatal(err)
	}
	if saved["checkedAt"] != nil || int64(saved["retryAt"].(float64)) != now.Add(time.Minute).UnixMilli() {
		t.Fatalf("corrupt repair cache = %+v", saved)
	}

	// Invalid channel IDs and malformed responses never call providers/caches.
	helix3 := &fakeEmoteHelix{response: platform.HelixResponse{Status: 200, Body: []byte(`{"data":[{"name":"missing-id"}]}`)}}
	cache3 := newFakeEmoteCache()
	loader3 := NewCatalogLoader(cache3, helix3, clock)
	if result, _ := loader3.Get(context.Background(), "not-a-channel"); result.Status != "unavailable" || atomic.LoadInt32(&helix3.calls) != 0 {
		t.Fatalf("invalid channel = %+v calls=%d", result, helix3.calls)
	}
	if result, _ := loader3.Get(context.Background(), "12345"); result.Status != "unavailable" || atomic.LoadInt32(&helix3.calls) != 1 {
		t.Fatalf("malformed response = %+v calls=%d", result, helix3.calls)
	}

	// A cache set failure on a successful fetch falls back to the failure path.
	helix4 := &fakeEmoteHelix{response: platform.HelixResponse{Status: 200, Body: []byte(`{"data":[{"id":"25","name":"Kappa"}]}`)}}
	cache4 := newFakeEmoteCache()
	cache4.failSet = true
	loader4 := NewCatalogLoader(cache4, helix4, clock)
	if result, _ := loader4.Get(context.Background(), "12345"); result.Status != "unavailable" {
		t.Fatalf("cache set failure result = %+v", result)
	}
}

func TestCatalogLoaderDeduplicatesInFlight(t *testing.T) {
	now := time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)
	clock := newManualClock(now)
	cache := newFakeEmoteCache()
	block := make(chan struct{})
	entered := make(chan struct{}, 1)
	helix := &fakeEmoteHelix{
		response: platform.HelixResponse{Status: 200, Body: []byte(`{"data":[{"id":"25","name":"Kappa"}]}`)},
		block:    block,
		entered:  entered,
	}
	loader := NewCatalogLoader(cache, helix, clock)
	firstDone := make(chan ChannelEmoteCatalog, 1)
	go func() {
		result, _ := loader.Get(context.Background(), "12345")
		firstDone <- result
	}()
	<-entered
	secondStarted := make(chan struct{})
	secondDone := make(chan ChannelEmoteCatalog, 1)
	go func() {
		close(secondStarted)
		result, _ := loader.Get(context.Background(), "12345")
		secondDone <- result
	}()
	<-secondStarted
	for i := 0; i < 100; i++ {
		runtime.Gosched()
	}
	close(block)
	first := <-firstDone
	second := <-secondDone
	if first.Status != "ready" || second.Status != "ready" {
		t.Fatalf("dedupe results = %+v %+v", first, second)
	}
	if got := atomic.LoadInt32(&helix.calls); got != 1 {
		t.Fatalf("helix calls = %d, want 1", got)
	}
}
