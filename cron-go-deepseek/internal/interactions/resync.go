package interactions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	twitchclient "dimacron/internal/integrations/twitch"
	"dimacron/internal/platform"
	"dimacron/internal/wire"
)

const (
	interactionResyncWindow = 60 * time.Second
	twitchRequestTimeout    = 8 * time.Second
)

type resyncEntry struct {
	until time.Time
	done  chan struct{}
	err   error
}

func parseHypeResyncDuration(env *platform.Env) time.Duration {
	vars := platform.Vars(platform.OSVars{})
	if env != nil && env.Vars != nil {
		vars = env.Vars
	}
	raw := vars.Get("OVERLAY_HYPE_RESYNC_MS")
	value := 60_000.0
	if raw != "" {
		if parsed, err := strconv.ParseFloat(wire.TrimSpace(raw), 64); err == nil && parsed != 0 && !math.IsNaN(parsed) && !math.IsInf(parsed, 0) {
			value = parsed
		}
	}
	if value < 1000 {
		value = 1000
	}
	maxMillis := float64(math.MaxInt64) / float64(time.Millisecond)
	if value > maxMillis {
		value = maxMillis
	}
	return time.Duration(value * float64(time.Millisecond))
}

func (c *Client) hypeResyncDuration() time.Duration {
	if c != nil && c.hypeMs > 0 {
		return c.hypeMs
	}
	return 60 * time.Second
}

func (c *Client) helixClient() platform.Twitch {
	if c != nil {
		if c.twitch != nil {
			return c.twitch
		}
		if c.env != nil && c.env.Twitch != nil {
			return c.env.Twitch
		}
		if c.env != nil {
			return twitchclient.New(c.env)
		}
	}
	return twitchclient.New(nil)
}

func truthyValue(value any) bool {
	switch typed := value.(type) {
	case nil:
		return false
	case bool:
		return typed
	case string:
		return typed != ""
	case int:
		return typed != 0
	case int8:
		return typed != 0
	case int16:
		return typed != 0
	case int32:
		return typed != 0
	case int64:
		return typed != 0
	case uint:
		return typed != 0
	case uint8:
		return typed != 0
	case uint16:
		return typed != 0
	case uint32:
		return typed != 0
	case uint64:
		return typed != 0
	case float32:
		f := float64(typed)
		return f != 0 && !math.IsNaN(f)
	case float64:
		return typed != 0 && !math.IsNaN(typed)
	case json.Number:
		parsed, err := typed.Float64()
		return err == nil && parsed != 0 && !math.IsNaN(parsed)
	case []any:
		return typed != nil
	case map[string]any:
		return typed != nil
	default:
		return true
	}
}

func jsonNumberValue(value any) (float64, bool) {
	switch typed := value.(type) {
	case int:
		return float64(typed), true
	case int8:
		return float64(typed), true
	case int16:
		return float64(typed), true
	case int32:
		return float64(typed), true
	case int64:
		return float64(typed), true
	case uint:
		return float64(typed), true
	case uint8:
		return float64(typed), true
	case uint16:
		return float64(typed), true
	case uint32:
		return float64(typed), true
	case uint64:
		return float64(typed), true
	case float32:
		return float64(typed), true
	case float64:
		return typed, true
	case json.Number:
		parsed, err := typed.Float64()
		return parsed, err == nil
	default:
		return 0, false
	}
}

// ResyncHypeTrain ports resyncHypeTrain from overlays/interactions.ts.
// Helix 200 with a current train replaces stale live state; "none running"
// clears an active train; a failed request changes nothing. Calls are
// coalesced per channel for OVERLAY_HYPE_RESYNC_MS (default 60 s, min 1 s).
func (c *Client) ResyncHypeTrain(ctx context.Context, channel string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := c.requireStore(); err != nil {
		return err
	}
	c.resyncMu.Lock()
	if c.hype == nil {
		c.hype = make(map[string]*resyncEntry)
	}
	now := c.now()
	if entry := c.hype[channel]; entry != nil && now.Before(entry.until) {
		c.resyncMu.Unlock()
		select {
		case <-entry.done:
			return entry.err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	entry := &resyncEntry{until: now.Add(c.hypeResyncDuration()), done: make(chan struct{})}
	c.hype[channel] = entry
	if len(c.hype) > 2000 {
		for key, candidate := range c.hype {
			if candidate != entry && candidate.until.Before(now) {
				delete(c.hype, key)
			}
		}
	}
	c.resyncMu.Unlock()

	err := c.resyncHypeTrainOnce(ctx, channel)
	c.resyncMu.Lock()
	entry.err = err
	close(entry.done)
	c.resyncMu.Unlock()
	return err
}

func (c *Client) resyncHypeTrainOnce(ctx context.Context, channel string) error {
	id := channel + ":hypetrain"
	before, err := c.store.LoadRevision(ctx, id)
	if err != nil {
		return err
	}
	expected := 0
	if before != nil {
		expected = *before
	}
	fetchedAt := wire.FormatISO(time.UnixMilli(c.now().UnixMilli()))
	query := url.Values{}
	query.Set("broadcaster_id", channel)
	requestCtx, cancel := context.WithTimeout(ctx, twitchRequestTimeout)
	defer cancel()
	response, err := c.helixClient().Helix(
		requestCtx,
		platform.TwitchAuth{Kind: platform.TwitchAuthStreamer, ChannelID: channel},
		http.MethodGet,
		"hypetrain/status",
		query,
		nil,
	)
	if err != nil {
		var authErr *twitchclient.AuthError
		if errors.As(err, &authErr) {
			return nil
		}
		return err
	}
	if response.Status < 200 || response.Status >= 300 {
		return fmt.Errorf("Hype train recovery failed: %d", response.Status)
	}
	var payload map[string]any
	if err := json.Unmarshal(response.Body, &payload); err != nil {
		return err
	}
	dataRaw, exists := payload["data"]
	if !exists {
		return errors.New("Hype train recovery: unexpected response")
	}
	data, ok := arrayValue(dataRaw)
	if !ok || len(data) == 0 {
		return errors.New("Hype train recovery: unexpected response")
	}
	first, ok := recordValue(data[0])
	if !ok {
		return errors.New("Hype train recovery: unexpected response")
	}
	currentRaw, hasCurrent := first["current"]
	if !hasCurrent {
		return errors.New("Hype train recovery: unexpected response")
	}
	haveCurrent := false
	merged := map[string]any{}
	if currentRecord, ok := recordValue(currentRaw); ok {
		haveCurrent = true
		for key, value := range currentRecord {
			merged[key] = value
		}
	} else if truthyValue(currentRaw) {
		// Spreading a non-object truthy value yields no useful fields and
		// parseHypeTrain rejects the missing provider fields.
		haveCurrent = true
	}
	if highRaw, exists := first["all_time_high"]; exists && truthyValue(highRaw) {
		highRecord, _ := recordValue(highRaw)
		if highRecord != nil {
			merged["all_time_high_level"] = highRecord["level"]
			merged["all_time_high_total"] = highRecord["total"]
		} else {
			merged["all_time_high_level"] = nil
			merged["all_time_high_total"] = nil
		}
	}
	receipt := fmt.Sprintf("helix:%s:%s", id, fetchedAt)
	return saveLiveState(ctx, c, id, decodeStoredHypeTrain, encodeStoredHypeTrain,
		func(stored *StoredHypeTrain) (*StoredHypeTrain, error) {
			if !haveCurrent {
				return ClearHypeTrain(stored, fetchedAt), nil
			}
			train, err := ParseHypeTrain("channel.hype_train.progress", merged, fetchedAt)
			if err != nil {
				return nil, err
			}
			return ReduceHypeTrain(stored, train, fetchedAt, receipt), nil
		}, &expected)
}

// ResyncInteractions ports resyncInteractions from overlays/interactions.ts.
// Each kind resolves independently and is coalesced per channel for one
// minute; a failed provider response propagates to the caller.
func (c *Client) ResyncInteractions(ctx context.Context, channel string, kinds []string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if c == nil {
		return errors.New("interactions: client is not configured")
	}
	if len(kinds) == 0 {
		return nil
	}
	errs := make([]error, len(kinds))
	var wait sync.WaitGroup
	for index, kind := range kinds {
		wait.Add(1)
		go func(index int, kind string) {
			defer wait.Done()
			errs[index] = c.resyncInteractionKind(ctx, channel, kind)
		}(index, kind)
	}
	wait.Wait()
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

func (c *Client) resyncInteractionKind(ctx context.Context, channel, kind string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	key := channel + ":" + kind
	c.resyncMu.Lock()
	if c.live == nil {
		c.live = make(map[string]*resyncEntry)
	}
	now := c.now()
	if entry := c.live[key]; entry != nil && now.Before(entry.until) {
		c.resyncMu.Unlock()
		select {
		case <-entry.done:
			return entry.err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	entry := &resyncEntry{until: now.Add(interactionResyncWindow), done: make(chan struct{})}
	c.live[key] = entry
	if len(c.live) > 2000 {
		for mapKey, candidate := range c.live {
			if candidate != entry && candidate.until.Before(now) {
				delete(c.live, mapKey)
			}
		}
	}
	c.resyncMu.Unlock()

	err := c.resyncInteractionKindOnce(ctx, channel, kind)
	c.resyncMu.Lock()
	entry.err = err
	close(entry.done)
	c.resyncMu.Unlock()
	return err
}

func (c *Client) resyncInteractionKindOnce(ctx context.Context, channel, kind string) error {
	if channel == "" {
		return nil
	}
	occurredAt := wire.FormatISO(time.UnixMilli(c.now().UnixMilli()))
	endpoint := "predictions"
	if kind == "poll" {
		endpoint = "polls"
	}
	query := url.Values{}
	query.Set("broadcaster_id", channel)
	query.Set("first", "1")
	requestCtx, cancel := context.WithTimeout(ctx, twitchRequestTimeout)
	defer cancel()
	response, err := c.helixClient().Helix(
		requestCtx,
		platform.TwitchAuth{Kind: platform.TwitchAuthStreamer, ChannelID: channel},
		http.MethodGet,
		endpoint,
		query,
		nil,
	)
	if err != nil {
		var authErr *twitchclient.AuthError
		if errors.As(err, &authErr) {
			return nil
		}
		return err
	}
	if response.Status < 200 || response.Status >= 300 {
		return fmt.Errorf("Interaction recovery failed: %d", response.Status)
	}
	var payload map[string]any
	if err := json.Unmarshal(response.Body, &payload); err != nil {
		return err
	}
	dataRaw, exists := payload["data"]
	if !exists {
		return nil
	}
	data, ok := arrayValue(dataRaw)
	if !ok || len(data) == 0 {
		return nil
	}
	rawValue := data[0]
	if !truthyValue(rawValue) {
		return nil
	}
	raw, ok := recordValue(rawValue)
	if !ok {
		return nil
	}
	statusValue, statusExists := raw["status"]
	phase := strings.ToLower(jsStringValue(statusValue, statusExists))
	locked := phase == "locked" || phase == "unfulfilled" || phase == "cancel_pending"
	ending := false
	if kind == "poll" {
		ending = phase == "completed" || phase == "terminated" || phase == "archived"
	} else {
		ending = phase == "resolved" || phase == "canceled"
	}
	if !ending && !locked && phase != "active" {
		return nil
	}
	suffix := "progress"
	if ending {
		suffix = "end"
	} else if locked {
		suffix = "lock"
	}
	eventType := "channel." + kind + "." + suffix
	event := make(map[string]any, len(raw)+3)
	for key, value := range raw {
		event[key] = value
	}
	event["status"] = phase
	if locksAt, exists := event["locks_at"]; !exists || locksAt == nil {
		startedAt, startedOK := event["started_at"].(string)
		window, windowOK := jsonNumberValue(event["prediction_window"])
		if startedOK && windowOK {
			startedMs, startedValid := wire.ParseJSTimeMs(startedAt)
			if !startedValid || math.IsNaN(window) || math.IsInf(window, 0) {
				return errors.New("Invalid time value")
			}
			event["locks_at"] = wire.FormatISO(time.UnixMilli(startedMs + int64(window*1000)))
		} else {
			event["locks_at"] = nil
		}
	}
	if lockedAt, exists := event["locked_at"]; !exists || lockedAt == nil {
		event["locked_at"] = occurredAt
	}
	state, err := ParseInteraction(eventType, event, occurredAt, fmt.Sprintf("helix:%s:%s", channel+":"+kind, occurredAt))
	if err != nil {
		return err
	}
	return c.saveInteraction(ctx, channel, *state)
}
