package main

// Shared helpers for the supplementary injected (in-process) media billing
// checks. These checks call the real production Polar client and media billing
// callers over the lab Suite's disposable Redis/Mongo. HTTP is a strictly fake
// Doer that never opens a socket: an unqueued request fails instead of touching
// a network service. The checks do not register a worker, are not compiled CLI
// coverage, and never replace the existing black-box cases.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/mongo"

	"dimacron/checks/lab"
	"dimacron/internal/platform"
)

const (
	mediaPolarNowText       = "2026-12-17T12:00:00.000Z"
	mediaPolarSeedUpdatedAt = "2026-12-17T11:00:00.000Z"
	mediaPolarReceiptQueue  = "cron:ai-usage-receipts:queue"
	mediaPolarPolarBaseURL  = "http://127.0.0.1:39871"
	mediaPolarPolarToken    = "media-polar-injected-token"
	mediaPolarOpenRouterKey = "media-polar-injected-openrouter-key"
	mediaPolarOpenRouterURL = "https://openrouter.ai/api/v1/chat/completions"
)

var mediaPolarNow = time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)

type mediaPolarMongo struct {
	db *mongo.Database
}

func (m *mediaPolarMongo) Database(ctx context.Context, _ string) (*mongo.Database, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	if m == nil || m.db == nil {
		return nil, errors.New("injected media fixture: mongo database is not configured")
	}
	return m.db, nil
}

type mediaPolarCache struct {
	client redis.UniversalClient
}

func (c *mediaPolarCache) Client(ctx context.Context, _ string) (redis.UniversalClient, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	if c == nil || c.client == nil {
		return nil, errors.New("injected media fixture: cache client is not configured")
	}
	return c.client, nil
}

// mediaPolarClock is fixed at mediaPolarNow. Sleep fails immediately so an
// unexpected retry never turns into a real or long wait.
type mediaPolarClock struct {
	mu    sync.Mutex
	now   time.Time
	sleep []time.Duration
}

func newMediaPolarClock() *mediaPolarClock {
	return &mediaPolarClock{now: mediaPolarNow}
}

func (c *mediaPolarClock) Now() time.Time {
	if c == nil {
		return mediaPolarNow
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *mediaPolarClock) After(time.Duration) <-chan time.Time {
	return make(chan time.Time)
}

func (c *mediaPolarClock) Sleep(ctx context.Context, d time.Duration) error {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	c.mu.Lock()
	c.sleep = append(c.sleep, d)
	c.mu.Unlock()
	return fmt.Errorf("injected media fixture: unexpected sleep %s", d)
}

type mediaPolarLogEntry struct {
	Level     string
	Worker    string
	Message   string
	ChannelID string
	Fields    map[string]any
}

type mediaPolarLogger struct {
	mu      sync.Mutex
	entries []mediaPolarLogEntry
}

func (l *mediaPolarLogger) Log(_ context.Context, level, worker, message string, fields map[string]any, opt platform.LogOptions) error {
	copied := make(map[string]any, len(fields))
	for key, value := range fields {
		copied[key] = value
	}
	l.mu.Lock()
	l.entries = append(l.entries, mediaPolarLogEntry{
		Level:     level,
		Worker:    worker,
		Message:   message,
		ChannelID: opt.ChannelID,
		Fields:    copied,
	})
	l.mu.Unlock()
	return nil
}

type mediaPolarHTTPCall struct {
	Method        string
	URL           string
	Authorization string
	ContentType   string
	Accept        string
	Body          string
}

type mediaPolarHTTPReply struct {
	Status int
	Body   string
	Err    error
}

// mediaPolarFakeDoer is the only HTTP transport in these injected checks. It
// returns queued in-process responses and records every request; it never
// talks to a network destination.
type mediaPolarFakeDoer struct {
	mu      sync.Mutex
	replies []mediaPolarHTTPReply
	calls   []mediaPolarHTTPCall
}

func newMediaPolarFakeDoer() *mediaPolarFakeDoer {
	return &mediaPolarFakeDoer{}
}

func (d *mediaPolarFakeDoer) Push(status int, body string) *mediaPolarFakeDoer {
	d.mu.Lock()
	d.replies = append(d.replies, mediaPolarHTTPReply{Status: status, Body: body})
	d.mu.Unlock()
	return d
}

func (d *mediaPolarFakeDoer) Do(req *http.Request) (*http.Response, error) {
	if req == nil {
		return nil, errors.New("injected fake HTTP received nil request")
	}
	var body string
	if req.Body != nil {
		data, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, fmt.Errorf("read injected fake HTTP request body: %w", err)
		}
		body = string(data)
	}
	target := ""
	if req.URL != nil {
		target = req.URL.String()
	}
	call := mediaPolarHTTPCall{
		Method:        req.Method,
		URL:           target,
		Authorization: req.Header.Get("Authorization"),
		ContentType:   req.Header.Get("Content-Type"),
		Accept:        req.Header.Get("Accept"),
		Body:          body,
	}
	d.mu.Lock()
	d.calls = append(d.calls, call)
	if len(d.replies) == 0 {
		d.mu.Unlock()
		return nil, fmt.Errorf("injected fake HTTP has no reply for %s %s", call.Method, call.URL)
	}
	reply := d.replies[0]
	d.replies = d.replies[1:]
	d.mu.Unlock()
	if reply.Err != nil {
		return nil, reply.Err
	}
	status := reply.Status
	if status == 0 {
		status = http.StatusOK
	}
	header := make(http.Header)
	header.Set("Content-Type", "application/json")
	return &http.Response{
		StatusCode: status,
		Status:     fmt.Sprintf("%d %s", status, http.StatusText(status)),
		Header:     header,
		Body:       io.NopCloser(strings.NewReader(reply.Body)),
		Request:    req,
	}, nil
}

func (d *mediaPolarFakeDoer) Calls() []mediaPolarHTTPCall {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]mediaPolarHTTPCall(nil), d.calls...)
}

func (d *mediaPolarFakeDoer) Pending() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.replies)
}

// mediaPolarRememberSecrets registers the synthetic provider tokens and their
// expected Authorization headers for failure redaction. Injected checks call it
// before any fixture reset/seed so early failures never expose them, and it
// never records real-binary execution coverage.
func mediaPolarRememberSecrets(s *lab.Suite) {
	if s == nil {
		return
	}
	s.RememberEnvSecrets(map[string]string{
		"POLARSH_OAT":        mediaPolarPolarToken,
		"OPENROUTER_API_KEY": mediaPolarOpenRouterKey,
	})
	s.RememberSecretValues(
		"Bearer "+mediaPolarPolarToken,
		"Bearer "+mediaPolarOpenRouterKey,
	)
}

func mediaPolarVars() map[string]string {
	return map[string]string{
		"NODE_ENV":             "production",
		"POLARSH_OAT":          mediaPolarPolarToken,
		"POLARSH_API_BASE_URL": mediaPolarPolarBaseURL,
		"OPENROUTER_API_KEY":   mediaPolarOpenRouterKey,
	}
}

func mediaPolarEnv(s *lab.Suite, worker string, clock platform.Clock, doer platform.Doer, logger platform.Logger) *platform.Env {
	mediaPolarRememberSecrets(s)
	return &platform.Env{
		Name:   worker,
		Prefix: strings.ReplaceAll(worker, "-", "_"),
		Args:   []string{"--once"},
		Vars:   platform.MapVars(mediaPolarVars()),
		Log:    logger,
		Clock:  clock,
		Mongo:  &mediaPolarMongo{db: s.DB},
		Cache:  &mediaPolarCache{client: s.Redis},
		HTTP:   doer,
	}
}

func mediaPolarMarkerKey(channel, externalID string) string {
	sum := sha256.Sum256([]byte(externalID))
	return "twitch:" + channel + ":ai:usage-local:" + hex.EncodeToString(sum[:])
}

func mediaPolarResetState(m *mediaCase, channel, externalID string) {
	keys := []string{
		"twitch:" + channel + ":ai:credits",
		"twitch:" + channel + ":ai:exhaust",
		channel + ":ai:exhaust",
		"twitch:" + channel + ":ai:polarshevent",
		"locks:polar-ingest:" + channel,
		mediaPolarReceiptQueue,
	}
	if externalID != "" {
		keys = append(keys, mediaPolarMarkerKey(channel, externalID))
	}
	m.noErr(m.s.Redis.Del(m.ctx, keys...).Err(), "reset injected media billing keys for %q", channel)
}

func mediaPolarSeedCredits(m *mediaCase, channel string, used, balance float64) {
	body, err := json.Marshal(map[string]any{
		"version":       3,
		"used":          used,
		"limit":         25000.0,
		"balance":       balance,
		"meterId":       "5103e79b-fd74-4ba8-a287-f95574f9addf",
		"updatedAt":     mediaPolarSeedUpdatedAt,
		"available":     true,
		"status":        "available",
		"hasCreditPack": false,
	})
	m.noErr(err, "marshal seeded ai credits for %q", channel)
	m.noErr(m.s.Redis.Set(m.ctx, "twitch:"+channel+":ai:credits", string(body), 0).Err(), "seed ai credits for %q", channel)
}

func mediaPolarDecodeJSONMap(m *mediaCase, raw, what string) map[string]any {
	m.require(utf8.ValidString(raw), "%s is not valid UTF-8: %q", what, raw)
	var out map[string]any
	m.noErr(json.Unmarshal([]byte(raw), &out), "%s JSON decode: %q", what, raw)
	m.require(out != nil, "%s is not a JSON object: %q", what, raw)
	return out
}

func mediaPolarRequireExactMap(m *mediaCase, got, want map[string]any, what string) {
	if reflect.DeepEqual(got, want) {
		return
	}
	m.fail("%s mismatch:\n got=%#v\nwant=%#v", what, got, want)
}

func mediaPolarRequireCreditState(m *mediaCase, channel string, wantUsed, wantBalance float64, wantUpdatedAt string, wantExpiry bool, what string) {
	key := "twitch:" + channel + ":ai:credits"
	raw, err := m.s.Redis.Get(m.ctx, key).Result()
	m.noErr(err, "%s read ai credits", what)
	state := mediaPolarDecodeJSONMap(m, raw, what+" ai credits")
	m.require(state["version"] == float64(3), "%s credits version=%#v want 3", what, state["version"])
	m.require(state["available"] == true, "%s credits available=%#v want true", what, state["available"])
	m.require(state["used"] == wantUsed, "%s credits used=%#v want %v", what, state["used"], wantUsed)
	m.require(state["balance"] == wantBalance, "%s credits balance=%#v want %v", what, state["balance"], wantBalance)
	m.require(state["status"] == "available", "%s credits status=%#v want available", what, state["status"])
	m.require(state["updatedAt"] == wantUpdatedAt, "%s credits updatedAt=%#v want %s", what, state["updatedAt"], wantUpdatedAt)
	if wantExpiry {
		ttl, err := m.s.Redis.TTL(m.ctx, key).Result()
		m.noErr(err, "%s read ai credits ttl", what)
		m.require(ttl > 30*24*time.Hour && ttl <= 31*24*time.Hour, "%s credits ttl=%s want ~31d", what, ttl)
	}
}

func mediaPolarRequireMarker(m *mediaCase, channel, externalID string, want bool) {
	key := mediaPolarMarkerKey(channel, externalID)
	exists, err := m.s.Redis.Exists(m.ctx, key).Result()
	m.noErr(err, "check local usage marker for %q", externalID)
	if !want {
		m.require(exists == 0, "local usage marker exists for %q", externalID)
		return
	}
	m.require(exists == 1, "local usage marker missing for %q", externalID)
	value, err := m.s.Redis.Get(m.ctx, key).Result()
	m.noErr(err, "read local usage marker for %q", externalID)
	m.require(value == "1", "local usage marker value=%q want 1", value)
	ttl, err := m.s.Redis.TTL(m.ctx, key).Result()
	m.noErr(err, "read local usage marker ttl")
	m.require(ttl > 30*24*time.Hour && ttl <= 31*24*time.Hour, "local usage marker ttl=%s want ~31d", ttl)
}

func mediaPolarRequireListCount(m *mediaCase, key string, want int, what string) {
	items, err := m.s.Redis.LRange(m.ctx, key, 0, -1).Result()
	m.noErr(err, "%s read redis list %s", what, key)
	m.require(len(items) == want, "%s %s length=%d want %d", what, key, len(items), want)
}

func mediaPolarReceiptList(m *mediaCase) []map[string]any {
	raws, err := m.s.Redis.LRange(m.ctx, mediaPolarReceiptQueue, 0, -1).Result()
	m.noErr(err, "read AI usage receipt queue")
	out := make([]map[string]any, 0, len(raws))
	for index, raw := range raws {
		out = append(out, mediaPolarDecodeJSONMap(m, raw, fmt.Sprintf("receipt[%d]", index)))
	}
	return out
}

func mediaPolarEventQueue(m *mediaCase, channel string) []map[string]any {
	key := "twitch:" + channel + ":ai:polarshevent"
	raws, err := m.s.Redis.LRange(m.ctx, key, 0, -1).Result()
	m.noErr(err, "read channel AI usage event queue")
	out := make([]map[string]any, 0, len(raws))
	for index, raw := range raws {
		out = append(out, mediaPolarDecodeJSONMap(m, raw, fmt.Sprintf("queued event[%d]", index)))
	}
	return out
}

func mediaPolarRequireNoIngestLock(m *mediaCase, channel, what string) {
	exists, err := m.s.Redis.Exists(m.ctx, "locks:polar-ingest:"+channel).Result()
	m.noErr(err, "%s check ingest lock", what)
	m.require(exists == 0, "%s ingest lock left behind for %q", what, channel)
}

func mediaPolarRequireNoExhaust(m *mediaCase, channel, what string) {
	exists, err := m.s.Redis.Exists(m.ctx, "twitch:"+channel+":ai:exhaust", channel+":ai:exhaust").Result()
	m.noErr(err, "%s check exhaust markers", what)
	m.require(exists == 0, "%s exhaust markers created unexpectedly for %q", what, channel)
}

func mediaPolarRequireEventQueueAbsent(m *mediaCase, channel, what string) {
	key := "twitch:" + channel + ":ai:polarshevent"
	exists, err := m.s.Redis.Exists(m.ctx, key).Result()
	m.noErr(err, "%s check event queue key", what)
	m.require(exists == 0, "%s event queue key %s should be absent", what, key)
}

func mediaPolarRequirePolarCall(m *mediaCase, call mediaPolarHTTPCall, what string) {
	m.require(call.Method == http.MethodPost, "%s method=%q want POST", what, call.Method)
	m.require(call.URL == mediaPolarPolarBaseURL+"/v1/events/ingest", "%s URL=%q want %q", what, call.URL, mediaPolarPolarBaseURL+"/v1/events/ingest")
	m.require(call.Authorization == "Bearer "+mediaPolarPolarToken, "%s Authorization=%q", what, call.Authorization)
	m.require(call.ContentType == "application/json", "%s Content-Type=%q", what, call.ContentType)
	m.require(call.Accept == "application/json", "%s Accept=%q", what, call.Accept)
	m.require(utf8.ValidString(call.Body), "%s request body is not valid UTF-8", what)
}

type mediaPolarIngestEvent struct {
	Name       string         `json:"name"`
	CustomerID string         `json:"customer_id"`
	ExternalID string         `json:"external_id"`
	Metadata   map[string]any `json:"metadata"`
}

type mediaPolarIngestRequest struct {
	Events []mediaPolarIngestEvent `json:"events"`
}

func mediaPolarParseIngest(m *mediaCase, body, what string) []mediaPolarIngestEvent {
	m.require(utf8.ValidString(body), "%s body is not valid UTF-8", what)
	var request mediaPolarIngestRequest
	m.noErr(json.Unmarshal([]byte(body), &request), "%s ingest JSON decode: %q", what, body)
	m.require(len(request.Events) > 0, "%s ingest request has no events: %q", what, body)
	return request.Events
}

func mediaPolarRequireEntryID(m *mediaCase, id, what string) {
	m.require(strings.HasPrefix(id, "aiu_"), "%s entry_id=%q want aiu_ prefix", what, id)
	rest := strings.TrimPrefix(id, "aiu_")
	m.require(len(rest) == 36, "%s entry_id suffix=%q want UUID length 36", what, rest)
	m.require(rest[8] == '-' && rest[13] == '-' && rest[18] == '-' && rest[23] == '-', "%s entry_id=%q UUID dashes missing", what, id)
	m.require(rest[14] == '4', "%s entry_id=%q UUID version=%c want 4", what, id, rest[14])
	m.require(strings.ContainsRune("89abAB", rune(rest[19])), "%s entry_id=%q UUID variant=%c", what, id, rest[19])
}

func mediaPolarInjectedPass(worker, detail string) {
	fmt.Printf("injected in-process %s (supplemental, not compiled CLI): %s ok\n", worker, detail)
}
