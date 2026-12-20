package activity

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"sync"
	"time"

	"dimacron/internal/core"
)

// Helix is the app-token Helix access the analytics jobs need from the
// shared Twitch client.
type Helix interface {
	AppHeaders(ctx context.Context) (http.Header, error)
	HelixURL(endpoint, rawQuery string) string
}

type CatalogEmote struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// EmoteCatalog is a channel's native emote catalog. Status is ready, stale or
// unavailable; an empty catalog and an outage are different.
type EmoteCatalog struct {
	Emotes    []CatalogEmote
	Status    string
	CheckedAt *string
}

// CatalogFunc loads one channel's catalog and never fails.
type CatalogFunc func(ctx context.Context, channelID string) EmoteCatalog

type cachedCatalog struct {
	Emotes    []CatalogEmote `json:"emotes"`
	CheckedAt *string        `json:"checkedAt"`
	RetryAt   float64        `json:"retryAt"`
}

var (
	channelDigits = regexp.MustCompile(`^\d{1,30}$`)
	emoteID       = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)
	inFlightMu    sync.Mutex
	inFlight      = map[catalogKey]*catalogCall{}
)

type catalogKey struct {
	env     *core.Env
	channel string
}

type catalogCall struct {
	done   chan struct{}
	result EmoteCatalog
}

func unavailableCatalog() EmoteCatalog {
	return EmoteCatalog{Emotes: []CatalogEmote{}, Status: "unavailable"}
}

// EmoteCatalogs returns getChannelEmoteCatalog for env: one load per channel
// in flight, Valkey cached for 24 h, retried hourly (after a minute on failure).
func EmoteCatalogs(env *core.Env, helix Helix) CatalogFunc {
	return func(ctx context.Context, channelID string) EmoteCatalog {
		key := catalogKey{env, channelID}
		inFlightMu.Lock()
		call := inFlight[key]
		if call == nil {
			call = &catalogCall{done: make(chan struct{})}
			inFlight[key] = call
			inFlightMu.Unlock()
			go func() {
				defer func() {
					inFlightMu.Lock()
					delete(inFlight, key)
					inFlightMu.Unlock()
					close(call.done)
				}()
				call.result = loadCatalog(context.WithoutCancel(ctx), env, helix, channelID)
			}()
		} else {
			inFlightMu.Unlock()
		}
		select {
		case <-call.done:
			return call.result
		case <-ctx.Done():
			return unavailableCatalog()
		}
	}
}

func loadCatalog(ctx context.Context, env *core.Env, helix Helix, channelID string) EmoteCatalog {
	if !channelDigits.MatchString(channelID) {
		return unavailableCatalog()
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cache, err := env.Redis.Client(ctx, "ChannelEmotes")
	if err != nil {
		return unavailableCatalog()
	}
	key := "twitch:" + channelID + ":emote-catalog:v1"
	nowMs := func() float64 { return float64(env.Clock.Now().UnixMilli()) }
	var previous *cachedCatalog
	if raw, err := cache.Get(ctx, key).Result(); err == nil && raw != "" {
		var row cachedCatalog
		if json.Unmarshal([]byte(raw), &row) == nil && validCached(raw, row) {
			previous = &row
		}
	}

	if previous != nil && previous.RetryAt > nowMs() {
		return previous.view(env.Clock.Now())
	}
	save := func(row cachedCatalog) error {
		var b bytes.Buffer
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(row); err != nil {
			return err
		}
		return cache.Set(ctx, key, bytes.TrimRight(b.Bytes(), "\n"), 24*time.Hour).Err()
	}
	emotes, err := fetchCatalog(ctx, env, helix, channelID)
	if err == nil {
		checked := ISO(env.Clock.Now())
		saved := cachedCatalog{Emotes: emotes, CheckedAt: &checked, RetryAt: nowMs() + 3600000}
		if err = save(saved); err == nil {
			return saved.view(env.Clock.Now())
		}
	}
	saved := cachedCatalog{Emotes: []CatalogEmote{}, RetryAt: nowMs() + 60000}
	if previous != nil {
		saved.Emotes, saved.CheckedAt = previous.Emotes, previous.CheckedAt
	}
	if err := save(saved); err != nil {
		return unavailableCatalog()
	}
	return saved.view(env.Clock.Now())
}

func (row cachedCatalog) view(now time.Time) EmoteCatalog {
	age := math.Inf(1)
	if row.CheckedAt != nil {
		if t, ok := ParseDate(*row.CheckedAt); ok {
			age = float64(now.UnixMilli()) - float64(t.UnixMilli())
		} else {
			age = math.NaN()
		}
	}
	emotes := []CatalogEmote{}
	if age < 86400000 {
		emotes = row.Emotes
	}
	status := "stale"
	if age >= 86400000 {
		status = "unavailable"
	} else if age < 3600000 {
		status = "ready"
	}
	return EmoteCatalog{Emotes: emotes, Status: status, CheckedAt: row.CheckedAt}
}

// validCached applies the cached row checks; retryAt must be a finite number.
func validCached(raw string, row cachedCatalog) bool {
	var shape map[string]json.RawMessage
	if json.Unmarshal([]byte(raw), &shape) != nil {
		return false
	}
	if _, ok := shape["retryAt"]; !ok || row.Emotes == nil || len(row.Emotes) > 2000 {
		return false
	}
	var items []map[string]any
	if json.Unmarshal(shape["emotes"], &items) != nil {
		return false
	}
	for _, item := range items {
		id, ok1 := item["id"].(string)
		_, ok2 := item["name"].(string)
		if !ok1 || !ok2 || !emoteID.MatchString(id) {
			return false
		}
	}
	if row.CheckedAt != nil {
		if _, ok := ParseDate(*row.CheckedAt); !ok {
			return false
		}
	}
	return true
}

var errCatalog = errors.New("Invalid channel emote catalog")

func fetchCatalog(ctx context.Context, env *core.Env, helix Helix, channelID string) ([]CatalogEmote, error) {
	headers, err := helix.AppHeaders(ctx)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, helix.HelixURL("chat/emotes", url.Values{"broadcaster_id": {channelID}}.Encode()), nil)
	if err != nil {
		return nil, err
	}
	req.Header = headers.Clone()
	resp, err := env.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var body struct {
		Data []json.RawMessage `json:"data"`
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	// response.json() runs before the status check: a non-JSON body fails too.
	var parsed any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, err
	}
	if _, object := parsed.(map[string]any); !object || resp.StatusCode < 200 || resp.StatusCode > 299 ||
		json.Unmarshal(raw, &body) != nil || body.Data == nil || len(body.Data) > 2000 {
		return nil, errCatalog
	}
	emotes := make([]CatalogEmote, 0, len(body.Data))
	for _, item := range body.Data {
		var e map[string]any
		if json.Unmarshal(item, &e) != nil {
			return nil, errors.New("Invalid channel emote")
		}
		id, ok1 := e["id"].(string)
		name, ok2 := e["name"].(string)
		if !ok1 || !emoteID.MatchString(id) || !ok2 {
			return nil, errors.New("Invalid channel emote")
		}
		emotes = append(emotes, CatalogEmote{ID: id, Name: Bounded(name, 64)})
	}
	return emotes, nil
}
