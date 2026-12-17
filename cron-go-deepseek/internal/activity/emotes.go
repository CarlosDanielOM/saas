package activity

import (
	"context"
	"encoding/json"
	"math"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"dimacron/internal/doc"
	"dimacron/internal/platform"
)

const (
	emoteCatalogTTL         = 24 * time.Hour
	emoteCatalogReadyAgeMs  = int64(3_600_000)
	emoteCatalogMaxAgeMs    = int64(86_400_000)
	emoteCatalogRetryMs     = int64(3_600_000)
	emoteCatalogFailRetryMs = int64(60_000)
	emoteCatalogTimeout     = 3 * time.Second
)

var (
	channelIDPattern = regexp.MustCompile(`^\d{1,30}$`)
	emoteIDPattern   = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)
)

// EmoteCache is the narrow cache boundary used by the shared channel emote
// catalog loader. Get returns "" when the key is absent.
type EmoteCache interface {
	Get(ctx context.Context, key string) (string, error)
	Set(ctx context.Context, key, value string, ttl time.Duration) error
}

// EmoteHelix is the narrow Twitch Helix boundary used by the catalog loader.
type EmoteHelix interface {
	Helix(ctx context.Context, auth platform.TwitchAuth, method, path string, query url.Values, body any) (platform.HelixResponse, error)
}

type cachedEmoteCatalog struct {
	Emotes    []ChannelEmote
	CheckedAt *string
	RetryAt   float64
}

type emoteFlight struct {
	done    chan struct{}
	catalog ChannelEmoteCatalog
}

// CatalogLoader ports twitch_emotes.ts getChannelEmoteCatalog, including the
// per-channel in-flight deduplication, 1 h freshness, 24 h staleness and retry
// gates, and the corrupt-cache repair path.
type CatalogLoader struct {
	Cache  EmoteCache
	Helix  EmoteHelix
	Clock  Clock
	mu     sync.Mutex
	flight map[string]*emoteFlight
}

// NewCatalogLoader constructs a loader with its own in-flight map.
func NewCatalogLoader(cache EmoteCache, helix EmoteHelix, clock Clock) *CatalogLoader {
	return &CatalogLoader{Cache: cache, Helix: helix, Clock: clock, flight: make(map[string]*emoteFlight)}
}

// Get returns the shared channel emote catalog for channelID.
func (l *CatalogLoader) Get(ctx context.Context, channelID string) (ChannelEmoteCatalog, error) {
	if l == nil {
		return UnavailableEmoteCatalog(), nil
	}
	l.mu.Lock()
	if l.flight == nil {
		l.flight = make(map[string]*emoteFlight)
	}
	if existing, ok := l.flight[channelID]; ok {
		l.mu.Unlock()
		select {
		case <-existing.done:
			return existing.catalog, nil
		case <-ctx.Done():
			return UnavailableEmoteCatalog(), nil
		}
	}
	current := &emoteFlight{done: make(chan struct{})}
	l.flight[channelID] = current
	l.mu.Unlock()

	value := l.loadCatalog(ctx, channelID)

	l.mu.Lock()
	current.catalog = value
	delete(l.flight, channelID)
	close(current.done)
	l.mu.Unlock()
	return value, nil
}

func (l *CatalogLoader) nowMillis() int64 {
	return Now(l.Clock).UnixMilli()
}

func (l *CatalogLoader) loadCatalog(ctx context.Context, channelID string) ChannelEmoteCatalog {
	if !channelIDPattern.MatchString(channelID) {
		return UnavailableEmoteCatalog()
	}
	if l.Cache == nil {
		return UnavailableEmoteCatalog()
	}
	key := "twitch:" + channelID + ":emote-catalog:v1"

	var previous *cachedEmoteCatalog
	if raw, err := l.Cache.Get(ctx, key); err == nil && raw != "" {
		if parsed, ok := parseCachedEmoteCatalog(raw); ok {
			previous = parsed
		}
	}
	view := func(row cachedEmoteCatalog) ChannelEmoteCatalog {
		age := int64(math.MaxInt64)
		if row.CheckedAt != nil {
			if parsedMs, ok := parseJSTime(*row.CheckedAt); ok {
				age = l.nowMillis() - parsedMs
			}
		}
		emotes := row.Emotes
		status := "unavailable"
		if age < emoteCatalogReadyAgeMs {
			status = "ready"
		} else if age < emoteCatalogMaxAgeMs {
			status = "stale"
		} else {
			emotes = []ChannelEmote{}
		}
		if emotes == nil {
			emotes = []ChannelEmote{}
		}
		return ChannelEmoteCatalog{Emotes: emotes, Status: status, CheckedAt: row.CheckedAt}
	}
	if previous != nil && previous.RetryAt > float64(l.nowMillis()) {
		return view(*previous)
	}

	cacheFailure := func() ChannelEmoteCatalog {
		saved := cachedEmoteCatalog{
			Emotes:    []ChannelEmote{},
			CheckedAt: nil,
			RetryAt:   float64(l.nowMillis() + emoteCatalogFailRetryMs),
		}
		if previous != nil {
			saved.Emotes = previous.Emotes
			saved.CheckedAt = previous.CheckedAt
		}
		if saved.Emotes == nil {
			saved.Emotes = []ChannelEmote{}
		}
		if l.Cache != nil {
			if err := l.Cache.Set(ctx, key, marshalCachedEmoteCatalog(saved), emoteCatalogTTL); err != nil {
				return UnavailableEmoteCatalog()
			}
		}
		return view(saved)
	}

	if l.Helix == nil {
		return cacheFailure()
	}
	fetchCtx, cancel := context.WithTimeout(ctx, emoteCatalogTimeout)
	defer cancel()
	response, err := l.Helix.Helix(
		fetchCtx,
		platform.TwitchAuth{Kind: platform.TwitchAuthApp},
		"GET",
		"chat/emotes",
		url.Values{"broadcaster_id": {channelID}},
		nil,
	)
	if err != nil || response.Status < 200 || response.Status >= 300 {
		return cacheFailure()
	}
	var body map[string]any
	if err := json.Unmarshal(response.Body, &body); err != nil {
		return cacheFailure()
	}
	rawData, ok := body["data"]
	if !ok {
		return cacheFailure()
	}
	items, ok := rawData.([]any)
	if !ok || len(items) > 2000 {
		return cacheFailure()
	}
	emotes := make([]ChannelEmote, 0, len(items))
	for _, item := range items {
		entry, ok := item.(map[string]any)
		if !ok {
			return cacheFailure()
		}
		id, ok := entry["id"].(string)
		if !ok || !emoteIDPattern.MatchString(id) {
			return cacheFailure()
		}
		name, ok := entry["name"].(string)
		if !ok {
			return cacheFailure()
		}
		emotes = append(emotes, ChannelEmote{ID: id, Name: doc.LimitRunes(name, 64)})
	}
	checkedAt := JSISOString(Now(l.Clock))
	saved := cachedEmoteCatalog{
		Emotes:    emotes,
		CheckedAt: &checkedAt,
		RetryAt:   float64(l.nowMillis() + emoteCatalogRetryMs),
	}
	if l.Cache != nil {
		if err := l.Cache.Set(ctx, key, marshalCachedEmoteCatalog(saved), emoteCatalogTTL); err != nil {
			return cacheFailure()
		}
	}
	return view(saved)
}

func parseCachedEmoteCatalog(raw string) (*cachedEmoteCatalog, bool) {
	var root map[string]any
	if err := json.Unmarshal([]byte(raw), &root); err != nil || root == nil {
		return nil, false
	}
	rawEmotes, exists := root["emotes"]
	if !exists {
		return nil, false
	}
	items, ok := rawEmotes.([]any)
	if !ok || len(items) > 2000 {
		return nil, false
	}
	emotes := make([]ChannelEmote, 0, len(items))
	for _, item := range items {
		entry, ok := item.(map[string]any)
		if !ok {
			return nil, false
		}
		id, ok := entry["id"].(string)
		if !ok || !emoteIDPattern.MatchString(id) {
			return nil, false
		}
		name, ok := entry["name"].(string)
		if !ok {
			return nil, false
		}
		emotes = append(emotes, ChannelEmote{ID: id, Name: name})
	}
	checkedRaw, exists := root["checkedAt"]
	if !exists {
		return nil, false
	}
	var checkedAt *string
	if checkedRaw != nil {
		value, ok := checkedRaw.(string)
		if !ok {
			return nil, false
		}
		if _, valid := parseJSTime(value); !valid {
			return nil, false
		}
		checkedAt = &value
	}
	retryRaw, exists := root["retryAt"]
	if !exists {
		return nil, false
	}
	retryAt, ok := retryRaw.(float64)
	if !ok || math.IsNaN(retryAt) || math.IsInf(retryAt, 0) {
		return nil, false
	}
	return &cachedEmoteCatalog{Emotes: emotes, CheckedAt: checkedAt, RetryAt: retryAt}, true
}

func parseJSTime(value string) (int64, bool) {
	layouts := []string{
		time.RFC3339Nano,
		"2006-01-02T15:04:05.999Z07:00",
		"2006-01-02T15:04:05Z",
		"2006-01-02",
	}
	for _, layout := range layouts {
		if parsed, err := time.Parse(layout, value); err == nil {
			return parsed.UnixMilli(), true
		}
	}
	return 0, false
}

func marshalCachedEmoteCatalog(row cachedEmoteCatalog) string {
	var b strings.Builder
	b.WriteString(`{"emotes":[`)
	for i, emote := range row.Emotes {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(`{"id":`)
		appendJSONString(&b, emote.ID)
		b.WriteString(`,"name":`)
		appendJSONString(&b, emote.Name)
		b.WriteByte('}')
	}
	b.WriteString(`],"checkedAt":`)
	if row.CheckedAt == nil {
		b.WriteString("null")
	} else {
		appendJSONString(&b, *row.CheckedAt)
	}
	b.WriteString(`,"retryAt":`)
	b.WriteString(JSNumberString(row.RetryAt))
	b.WriteByte('}')
	return b.String()
}
