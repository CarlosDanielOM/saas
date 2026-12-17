package clips

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"strconv"
	"time"

	"dimacron/internal/platform"
	"dimacron/internal/wire"
)

// TwitchVodInfo is the compact VOD identity returned by latest/by-id lookups.
type TwitchVodInfo struct {
	ID              string
	URL             string
	Duration        string
	DurationMinutes float64
	CreatedAt       string
}

// TwitchVodSummary is the dashboard VOD summary shape.
type TwitchVodSummary struct {
	ID              string
	Title           string
	URL             string
	Duration        string
	DurationMinutes float64
	CreatedAt       string
	ThumbnailURL    string
}

type twitchVideoAPIItem struct {
	ID           string `json:"id"`
	UserID       string `json:"user_id"`
	Title        string `json:"title"`
	URL          string `json:"url"`
	Duration     string `json:"duration"`
	CreatedAt    string `json:"created_at"`
	ThumbnailURL string `json:"thumbnail_url"`
}

var (
	twitchHoursPattern   = regexp.MustCompile(`(\d+)h`)
	twitchMinutesPattern = regexp.MustCompile(`(\d+)m`)
	twitchSecondsPattern = regexp.MustCompile(`(\d+)s`)
)

func durationPart(pattern *regexp.Regexp, normalized string) float64 {
	match := pattern.FindStringSubmatch(normalized)
	if len(match) < 2 {
		return 0
	}
	value, err := strconv.ParseFloat(match[1], 64)
	if err != nil {
		return 0
	}
	return value
}

// ParseTwitchDurationMinutes ports parseTwitchDurationMinutes.
func ParseTwitchDurationMinutes(duration string) float64 {
	normalized := wire.TrimSpace(duration)
	if normalized == "" {
		return 0
	}
	hours := durationPart(twitchHoursPattern, normalized)
	minutes := durationPart(twitchMinutesPattern, normalized)
	seconds := durationPart(twitchSecondsPattern, normalized)
	return math.Max(1, math.Ceil(hours*60+minutes+seconds/60))
}

func fetchTwitchVideos(ctx context.Context, twitch platform.Twitch, params url.Values) ([]twitchVideoAPIItem, error) {
	if twitch == nil {
		return nil, fmt.Errorf("Twitch client is not configured")
	}
	response, err := twitch.Helix(ctx, platform.TwitchAuth{Kind: platform.TwitchAuthApp}, "GET", "videos", params, nil)
	if err != nil {
		return nil, err
	}
	if response.Status < 200 || response.Status >= 300 {
		return nil, fmt.Errorf("Failed to fetch Twitch VODs: HTTP %d", response.Status)
	}
	var payload struct {
		Data []twitchVideoAPIItem `json:"data"`
	}
	if err := json.Unmarshal(response.Body, &payload); err != nil {
		return nil, err
	}
	if payload.Data == nil {
		return []twitchVideoAPIItem{}, nil
	}
	return payload.Data, nil
}

func toTwitchVodInfo(item twitchVideoAPIItem) TwitchVodInfo {
	return TwitchVodInfo{
		ID:              item.ID,
		URL:             item.URL,
		Duration:        item.Duration,
		DurationMinutes: ParseTwitchDurationMinutes(item.Duration),
		CreatedAt:       item.CreatedAt,
	}
}

func toTwitchVodSummary(item twitchVideoAPIItem) TwitchVodSummary {
	return TwitchVodSummary{
		ID:              item.ID,
		Title:           wire.TrimSpace(item.Title),
		URL:             item.URL,
		Duration:        item.Duration,
		DurationMinutes: ParseTwitchDurationMinutes(item.Duration),
		CreatedAt:       item.CreatedAt,
		ThumbnailURL:    item.ThumbnailURL,
	}
}

// FetchLatestVodForChannel ports fetchLatestVodForChannel.
func FetchLatestVodForChannel(ctx context.Context, twitch platform.Twitch, channelID string) (*TwitchVodInfo, error) {
	params := url.Values{}
	params.Set("user_id", channelID)
	params.Set("type", "archive")
	params.Set("first", "1")
	items, err := fetchTwitchVideos(ctx, twitch, params)
	if err != nil {
		return nil, err
	}
	if len(items) == 0 || items[0].URL == "" {
		return nil, nil
	}
	info := toTwitchVodInfo(items[0])
	return &info, nil
}

// FetchVodByID ports fetchVodById.
func FetchVodByID(ctx context.Context, twitch platform.Twitch, vodID, expectedChannelID string) (*TwitchVodInfo, error) {
	if vodID == "" {
		return nil, nil
	}
	params := url.Values{}
	params.Set("id", vodID)
	items, err := fetchTwitchVideos(ctx, twitch, params)
	if err != nil {
		return nil, err
	}
	if len(items) == 0 || items[0].URL == "" {
		return nil, nil
	}
	if expectedChannelID != "" && items[0].UserID != expectedChannelID {
		return nil, nil
	}
	info := toTwitchVodInfo(items[0])
	return &info, nil
}

// FetchRecentVodsForChannel ports fetchRecentVodsForChannel.
func FetchRecentVodsForChannel(ctx context.Context, twitch platform.Twitch, channelID string, days int, now time.Time) ([]TwitchVodSummary, error) {
	params := url.Values{}
	params.Set("user_id", channelID)
	params.Set("type", "archive")
	params.Set("first", "100")
	items, err := fetchTwitchVideos(ctx, twitch, params)
	if err != nil {
		return nil, err
	}
	summaries := make([]TwitchVodSummary, 0, len(items))
	for _, item := range items {
		summaries = append(summaries, toTwitchVodSummary(item))
	}
	if len(summaries) == 0 {
		return summaries, nil
	}
	effectiveDays := float64(days)
	if effectiveDays < 1 {
		effectiveDays = 1
	}
	nowSeconds := float64(now.UTC().UnixMilli()) / 1000
	cutoffSeconds := math.Max(0, math.Floor(nowSeconds-effectiveDays*24*60*60))
	filtered := make([]TwitchVodSummary, 0, len(summaries))
	for _, vod := range summaries {
		if vod.CreatedAt == "" {
			filtered = append(filtered, vod)
			continue
		}
		createdMillis := ParseJSDateMillis(vod.CreatedAt)
		if !finite(createdMillis) {
			filtered = append(filtered, vod)
			continue
		}
		createdSeconds := math.Floor(createdMillis / 1000)
		if createdSeconds >= cutoffSeconds {
			filtered = append(filtered, vod)
		}
	}
	return filtered, nil
}
