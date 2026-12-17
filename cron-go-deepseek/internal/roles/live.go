package roles

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"time"

	"dimacron/internal/doc"
	"dimacron/internal/platform"
	"dimacron/internal/wire"
)

const (
	siteAnalyticsLiveChannelsKey = "site:analytics:live:channels"
	defaultLiveChannelsStaleMS   = 60_000
	minLiveChannelsStaleMS       = 30_000
)

// LiveStream is the stream detail getCachedLiveStatus returns when a channel is
// in the fresh live board.
type LiveStream struct {
	Title       string
	GameName    string
	ViewerCount int64
	StartedAt   string
}

// CachedLiveStatus mirrors getCachedLiveStatus's result.
type CachedLiveStatus struct {
	IsLive    bool
	CheckedAt string
	Stream    *LiveStream
}

// LiveStatusReader reads the site-analytics live channel board from cache.
type LiveStatusReader struct {
	env          *platform.Env
	cache        Cache
	staleAfterMS float64
	staleValid   bool
}

// NewLiveStatusReader creates the cached live-status reader and evaluates the
// site analytics stale threshold from the environment once, matching the
// module-level constant in siteanalytics.ts.
func NewLiveStatusReader(env *platform.Env, cache Cache) *LiveStatusReader {
	staleAfterMS, valid := parseLiveChannelsStaleAfterMS(env)
	return &LiveStatusReader{
		env:          env,
		cache:        cache,
		staleAfterMS: staleAfterMS,
		staleValid:   valid,
	}
}

func parseLiveChannelsStaleAfterMS(env *platform.Env) (float64, bool) {
	raw := platform.Vars(platform.OSVars{}).Get("SITE_ANALYTICS_LIVE_CHANNELS_STALE_AFTER_MS")
	if env != nil && env.Vars != nil {
		raw = env.Vars.Get("SITE_ANALYTICS_LIVE_CHANNELS_STALE_AFTER_MS")
	}
	value := float64(defaultLiveChannelsStaleMS)
	if raw != "" {
		trimmed := wire.TrimSpace(raw)
		if trimmed == "" {
			value = 0
		} else {
			parsed, err := strconv.ParseFloat(trimmed, 64)
			if err != nil || math.IsNaN(parsed) {
				// Number() yields NaN; Math.max(30000, NaN) is NaN and every
				// fetchedAt comparison against NaN is false.
				return 0, false
			}
			value = parsed
		}
	}
	if math.IsNaN(value) {
		return 0, false
	}
	if math.IsInf(value, 1) {
		return value, true
	}
	if math.IsInf(value, -1) || value < float64(minLiveChannelsStaleMS) {
		value = float64(minLiveChannelsStaleMS)
	}
	return value, true
}

func (l *LiveStatusReader) now() time.Time {
	if l != nil && l.env != nil && l.env.Clock != nil {
		return l.env.Clock.Now()
	}
	return time.Now()
}

type cachedLiveChannel struct {
	ChannelID string
	Title     string
	GameName  string
	Viewers   int64
	StartedAt string
	FetchedAt string
}

// CachedLiveStatus ports getCachedLiveStatus: an empty/missing channel is
// offline, only channels from the fresh cached live-board qualify, and cache
// read failures propagate.
func (l *LiveStatusReader) CachedLiveStatus(ctx context.Context, channelID string) (CachedLiveStatus, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	normalized := jsTrim(channelID)
	now := l.now()
	checkedAt := isoTimestamp(now)
	if normalized == "" {
		return CachedLiveStatus{IsLive: false, CheckedAt: checkedAt, Stream: nil}, nil
	}
	if l == nil || l.cache == nil {
		return CachedLiveStatus{}, errors.New("roles: cache is not configured")
	}
	raw, found, err := l.cache.Get(ctx, siteAnalyticsLiveChannelsKey)
	if err != nil {
		return CachedLiveStatus{}, err
	}
	channels := parseLiveChannels(raw, found)
	byID := make(map[string]cachedLiveChannel, len(channels))
	for _, channel := range channels {
		if !l.isFresh(channel, now) {
			continue
		}
		byID[channel.ChannelID] = channel
	}
	channel, ok := byID[normalized]
	if !ok {
		return CachedLiveStatus{IsLive: false, CheckedAt: checkedAt, Stream: nil}, nil
	}
	streamCheckedAt := channel.FetchedAt
	if streamCheckedAt == "" {
		streamCheckedAt = checkedAt
	}
	return CachedLiveStatus{
		IsLive:    true,
		CheckedAt: streamCheckedAt,
		Stream: &LiveStream{
			Title:       channel.Title,
			GameName:    channel.GameName,
			ViewerCount: channel.Viewers,
			StartedAt:   channel.StartedAt,
		},
	}, nil
}

func parseLiveChannels(raw string, found bool) []cachedLiveChannel {
	if !found || raw == "" {
		return nil
	}
	var parsed any
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		return nil
	}
	entries, ok := parsed.([]any)
	if !ok {
		return nil
	}
	out := make([]cachedLiveChannel, 0, len(entries))
	for _, entry := range entries {
		rawEntry, ok := entry.(map[string]any)
		if !ok || rawEntry == nil {
			continue
		}
		if _, exists := rawEntry["channelID"]; !exists {
			continue
		}
		channelID := doc.String(rawEntry, "channelID")
		if channelID == "" {
			continue
		}
		viewers := parseLooseInt(doc.Get(rawEntry, "viewers"))
		if viewers < 0 {
			viewers = 0
		}
		out = append(out, cachedLiveChannel{
			ChannelID: channelID,
			Title:     doc.String(rawEntry, "title"),
			GameName:  doc.String(rawEntry, "gameName"),
			Viewers:   viewers,
			StartedAt: doc.String(rawEntry, "startedAt"),
			FetchedAt: doc.String(rawEntry, "fetchedAt"),
		})
	}
	return out
}

func parseLooseInt(value any) int64 {
	switch typed := value.(type) {
	case nil:
		return 0
	case float64:
		return int64(typed)
	case string:
		trimmed := wire.TrimSpace(typed)
		if trimmed == "" {
			return 0
		}
		parsed, err := strconv.ParseInt(trimmed, 10, 64)
		if err != nil {
			return 0
		}
		return parsed
	default:
		return doc.Int(value)
	}
}

func (l *LiveStatusReader) isFresh(channel cachedLiveChannel, now time.Time) bool {
	maxAgeMS := l.staleAfterMS
	if !l.staleValid {
		return false
	}
	if maxAgeMS < 1 {
		maxAgeMS = 1
	}
	if channel.FetchedAt == "" {
		return false
	}
	fetchedAt, ok := parseJSTime(channel.FetchedAt)
	if !ok || fetchedAt.UnixMilli() <= 0 {
		return false
	}
	ageMS := float64(now.Sub(fetchedAt)) / float64(time.Millisecond)
	return ageMS <= maxAgeMS
}

func parseJSTime(value string) (time.Time, bool) {
	layouts := []string{
		time.RFC3339Nano,
		"2006-01-02T15:04:05.000Z0700",
		time.RFC3339,
	}
	for _, layout := range layouts {
		if parsed, err := time.Parse(layout, value); err == nil {
			return parsed, true
		}
	}
	return time.Time{}, false
}
