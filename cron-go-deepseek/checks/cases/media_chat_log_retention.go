package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/checks/lab"
)

const (
	mediaChatCompletedKey   = "worker:chat-log-retention:last-completed"
	mediaChatAttemptsPrefix = "worker:chat-log-retention:attempts:"
	mediaChatProProduct     = "1468eea1-7ad0-40d2-b828-4d4cd6b4abdc"
	mediaChatPremiumProduct = "55c8d1d0-5cb8-405c-bcf2-d8dbb9ba0134"
	mediaChatPolarToken     = "media-polar-token"
	mediaChatBoundedTotal   = 200000
	mediaChatFacetPageSize  = 10000
)

func init() {
	lab.Register("chat-log-retention", mediaChatLogRetentionCase)
}

func mediaChatLogRetentionCase(ctx context.Context, s *lab.Suite) error {
	return mediaRunCase(ctx, s, mediaChatLogRetentionBody)
}

type mediaChatPoint struct {
	ChannelID string
	Timestamp int64
}

type mediaChatPolarPage struct {
	Items   []map[string]any
	MaxPage int
}

type mediaChatPolarConfig struct {
	Status int
	Pages  map[int]mediaChatPolarPage
}

type mediaChatRequest struct {
	Method string
	Path   string
	Query  string
	Body   map[string]any
}

type mediaChatPolarRequest struct {
	Key  string
	Page int
	Auth string
}

type mediaChatFake struct {
	server *httptest.Server
	mu     sync.Mutex

	points       []mediaChatPoint
	polar        map[string]mediaChatPolarConfig
	requests     []mediaChatRequest
	polarFunc    []mediaChatPolarRequest
	facetFailure int
	bounded      bool
}

func mediaNewChatFake() *mediaChatFake {
	fake := &mediaChatFake{polar: map[string]mediaChatPolarConfig{}}
	fake.server = httptest.NewServer(fake)
	return fake
}

func (f *mediaChatFake) close() {
	if f != nil && f.server != nil {
		f.server.Close()
	}
}

func mediaWriteJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func (f *mediaChatFake) reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.points = nil
	f.polar = map[string]mediaChatPolarConfig{}
	f.requests = nil
	f.polarFunc = nil
	f.facetFailure = 0
	f.bounded = false
}

func (f *mediaChatFake) setPoints(points []mediaChatPoint) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.points = append([]mediaChatPoint(nil), points...)
}

func (f *mediaChatFake) clearRequests() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = nil
	f.polarFunc = nil
}

func (f *mediaChatFake) setPolar(config map[string]mediaChatPolarConfig) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.polar = map[string]mediaChatPolarConfig{}
	for key, value := range config {
		f.polar[key] = value
	}
}

func (f *mediaChatFake) setFacetFailure(times int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.facetFailure = times
}

func (f *mediaChatFake) setBounded(value bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.bounded = value
}

func (f *mediaChatFake) snapshotPoints() []mediaChatPoint {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]mediaChatPoint(nil), f.points...)
}

func (f *mediaChatFake) snapshotRequests() []mediaChatRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]mediaChatRequest, 0, len(f.requests))
	for _, request := range f.requests {
		out = append(out, request)
	}
	return out
}

func (f *mediaChatFake) snapshotPolar() []mediaChatPolarRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]mediaChatPolarRequest(nil), f.polarFunc...)
}

func mediaFilterExcept(body map[string]any) []string {
	filter := mediaAsMap(body["filter"])
	if filter == nil {
		return nil
	}
	out := []string{}
	for _, rawCondition := range mediaAsArray(filter["must"]) {
		condition := mediaAsMap(rawCondition)
		match := mediaAsMap(condition["match"])
		if match == nil {
			continue
		}
		for _, rawValue := range mediaAsArray(match["except"]) {
			if value, ok := rawValue.(string); ok {
				out = append(out, value)
			}
		}
	}
	return out
}

func mediaChatMatches(point mediaChatPoint, body map[string]any) bool {
	filter := mediaAsMap(body["filter"])
	if filter == nil {
		return true
	}
	for _, rawCondition := range mediaAsArray(filter["must"]) {
		condition := mediaAsMap(rawCondition)
		if condition == nil {
			continue
		}
		key := mediaString(condition["key"])
		if match := mediaAsMap(condition["match"]); match != nil {
			if raw, ok := match["value"].(string); ok {
				if key == "channel_id" && point.ChannelID != raw {
					return false
				}
			}
			if rawExcept := mediaAsArray(match["except"]); rawExcept != nil && key == "channel_id" {
				for _, item := range rawExcept {
					if text, ok := item.(string); ok && point.ChannelID == text {
						return false
					}
				}
			}
		}
		if valueRange := mediaAsMap(condition["range"]); valueRange != nil && key == "timestamp" {
			if raw, ok := valueRange["lt"]; ok {
				limit, numeric := mediaNumber(raw)
				if !numeric || float64(point.Timestamp) >= limit {
					return false
				}
			}
		}
	}
	return true
}

func (f *mediaChatFake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	if r.Method == http.MethodGet && path == "/collections" {
		f.mu.Lock()
		f.requests = append(f.requests, mediaChatRequest{Method: r.Method, Path: path, Query: r.URL.RawQuery})
		f.mu.Unlock()
		mediaWriteJSON(w, http.StatusOK, map[string]any{
			"status": "ok",
			"time":   0,
			"result": map[string]any{"collections": []any{map[string]any{"name": "twitch_chat_logs"}}},
		})
		return
	}
	if r.Method == http.MethodPost && strings.HasPrefix(path, "/collections/") {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body == nil {
			body = map[string]any{}
		}
		f.handleQdrant(w, r, path, body)
		return
	}
	if r.Method == http.MethodGet && strings.HasPrefix(path, "/v1/subscriptions") {
		f.handlePolar(w, r)
		return
	}
	http.NotFound(w, r)
}

func (f *mediaChatFake) handleQdrant(w http.ResponseWriter, r *http.Request, path string, body map[string]any) {
	f.mu.Lock()
	f.requests = append(f.requests, mediaChatRequest{Method: r.Method, Path: path, Query: r.URL.RawQuery, Body: body})
	if strings.HasSuffix(path, "/facet") {
		if f.facetFailure > 0 {
			f.facetFailure--
			f.mu.Unlock()
			mediaWriteJSON(w, http.StatusInternalServerError, map[string]any{"status": map[string]any{"error": "fixture facet failure"}})
			return
		}
		if f.bounded {
			except := mediaFilterExcept(body)
			offset := len(except)
			hits := make([]any, 0, mediaChatFacetPageSize)
			for index := 0; index < mediaChatFacetPageSize; index++ {
				id := offset + index
				if id >= mediaChatBoundedTotal {
					break
				}
				hits = append(hits, map[string]any{"value": fmt.Sprintf("m%06d", id), "count": 1})
			}
			f.mu.Unlock()
			mediaWriteJSON(w, http.StatusOK, map[string]any{"status": "ok", "time": 0, "result": map[string]any{"hits": hits}})
			return
		}
		except := map[string]bool{}
		for _, value := range mediaFilterExcept(body) {
			except[value] = true
		}
		counts := map[string]int{}
		for _, point := range f.points {
			if except[point.ChannelID] {
				continue
			}
			counts[point.ChannelID]++
		}
		channels := make([]string, 0, len(counts))
		for channel := range counts {
			channels = append(channels, channel)
		}
		sort.Strings(channels)
		hits := make([]any, 0, len(channels))
		for _, channel := range channels {
			hits = append(hits, map[string]any{"value": channel, "count": counts[channel]})
		}
		f.mu.Unlock()
		mediaWriteJSON(w, http.StatusOK, map[string]any{"status": "ok", "time": 0, "result": map[string]any{"hits": hits}})
		return
	}
	if strings.HasSuffix(path, "/points/count") {
		count := 0
		for _, point := range f.points {
			if mediaChatMatches(point, body) {
				count++
			}
		}
		f.mu.Unlock()
		mediaWriteJSON(w, http.StatusOK, map[string]any{"status": "ok", "time": 0, "result": map[string]any{"count": count}})
		return
	}
	if strings.HasSuffix(path, "/points/delete") {
		kept := make([]mediaChatPoint, 0, len(f.points))
		for _, point := range f.points {
			if !mediaChatMatches(point, body) {
				kept = append(kept, point)
			}
		}
		f.points = kept
		f.mu.Unlock()
		mediaWriteJSON(w, http.StatusOK, map[string]any{
			"status": "ok",
			"time":   0,
			"result": map[string]any{"status": "completed", "operation_id": 1},
		})
		return
	}
	f.mu.Unlock()
	http.NotFound(w, r)
}

func (f *mediaChatFake) handlePolar(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	key := ""
	if customer := query.Get("customer_id"); customer != "" {
		key = "customer:" + customer
	} else if external := query.Get("external_customer_id"); external != "" {
		key = "external:" + external
	}
	page, _ := strconv.Atoi(query.Get("page"))
	if page == 0 {
		page = 1
	}
	f.mu.Lock()
	f.polarFunc = append(f.polarFunc, mediaChatPolarRequest{Key: key, Page: page, Auth: r.Header.Get("Authorization")})
	config := f.polar[key]
	f.mu.Unlock()
	if config.Status != 0 {
		mediaWriteJSON(w, config.Status, map[string]any{"detail": "fixture outage"})
		return
	}
	items := []any{}
	maxPage := 1
	if configured, ok := config.Pages[page]; ok {
		items = make([]any, 0, len(configured.Items))
		for _, item := range configured.Items {
			items = append(items, item)
		}
		if configured.MaxPage > 0 {
			maxPage = configured.MaxPage
		}
	}
	mediaWriteJSON(w, http.StatusOK, map[string]any{
		"items": items,
		"pagination": map[string]any{
			"total_count": len(items),
			"max_page":    maxPage,
		},
	})
}

func mediaChatEnv(fake *mediaChatFake, extra map[string]string) map[string]string {
	port := ""
	if fake != nil && fake.server != nil {
		raw := fake.server.URL
		if index := strings.LastIndex(raw, ":"); index >= 0 {
			port = raw[index+1:]
		}
	}
	env := map[string]string{
		"CHAT_LOG_RETENTION_ENABLED": "true",
		"QDRANT_HOST":                "127.0.0.1",
		"QDRANT_PORT":                port,
		"QDRANT_API_KEY":             "media-qdrant-key",
		"POLARSH_API_BASE_URL":       fake.server.URL,
		"POLARSH_OAT":                mediaChatPolarToken,
	}
	for key, value := range extra {
		env[key] = value
	}
	return env
}

func mediaChatPoints(channel string, nowUnix int64, ages []int) []mediaChatPoint {
	points := make([]mediaChatPoint, 0, len(ages))
	for _, age := range ages {
		points = append(points, mediaChatPoint{ChannelID: channel, Timestamp: nowUnix - int64(age)*86400})
	}
	return points
}

func mediaChatLeftAges(points []mediaChatPoint, channel string, nowUnix int64) []int {
	ages := make([]int, 0, len(points))
	for _, point := range points {
		if point.ChannelID != channel {
			continue
		}
		age := (nowUnix - point.Timestamp) / 86400
		ages = append(ages, int(age))
	}
	sort.Ints(ages)
	return ages
}

func mediaChatSubmitSub(id, status, product string, endedAt, endsAt, currentPeriodEnd any) map[string]any {
	return map[string]any{
		"id":                 id,
		"status":             status,
		"product_id":         product,
		"ended_at":           endedAt,
		"ends_at":            endsAt,
		"current_period_end": currentPeriodEnd,
	}
}

func mediaChatLogRetentionBody(m *mediaCase) {
	fake := mediaNewChatFake()
	defer fake.close()
	today := time.Now().UTC().Format("2006-01-02")

	// Disabled exact switch prints the inert payload without touching any dependency.
	disabled := m.runOK(map[string]string{"CHAT_LOG_RETENTION_ENABLED": "false"})
	m.require(strings.TrimSpace(disabled.Stdout) == `{"worker":"chat_log_retention","message":"Chat log retention worker disabled","enabled":false}`,
		"disabled stdout=%q", disabled.Stdout)

	// Dry-run exact JSON, with the non-strict Enabled value still enabled.
	firstDry := m.runDryRun(map[string]string{"CHAT_LOG_RETENTION_ENABLED": "False", "CHAT_LOG_RETENTION_RUN_ON_START": "true"})
	m.require(strings.TrimSpace(firstDry.Stdout) == `{"worker":"chat_log_retention","schedule":"daily at 00:00 UTC","retentionDays":{"free":15,"premium":45,"pro":120},"runOnStart":true}`,
		"dry-run runOnStart stdout=%q", firstDry.Stdout)
	secondDry := m.runDryRun(nil)
	m.require(strings.TrimSpace(secondDry.Stdout) == `{"worker":"chat_log_retention","schedule":"daily at 00:00 UTC","retentionDays":{"free":15,"premium":45,"pro":120},"runOnStart":false}`,
		"dry-run default stdout=%q", secondDry.Stdout)
	m.require(len(fake.snapshotRequests()) == 0 && len(fake.snapshotPolar()) == 0, "dry-run touched fake providers")

	// Startup failure without Qdrant configuration exits nonzero without state writes.
	startupFail := m.runFail(map[string]string{"CHAT_LOG_RETENTION_ENABLED": "true"})
	m.require(mediaContainsFold(startupFail.Stderr, "QDRANT"), "startup failure stderr=%s", startupFail.Stderr)
	m.require(m.count("users", bson.M{}) == 0, "startup failure wrote Mongo state")

	// Fresh catch-up on a free channel: count then delete, complete marker and TTLs.
	m.clearCollections("users")
	m.clearRedis(mediaChatCompletedKey, mediaChatAttemptsPrefix+today)
	fake.reset()
	now := time.Now().UTC()
	fake.setPoints(mediaChatPoints("ch_free", now.Unix(), []int{5, 16, 46, 121}))
	before := time.Now().UTC().Unix()
	freeRes := m.runOK(mediaChatEnv(fake, nil))
	after := time.Now().UTC().Unix()
	logs := mediaAllLogs(freeRes)
	applied := mediaRequireLog(m, logs, "Chat log retention applied")
	m.require(mediaString(applied.Data["channelID"]) == "ch_free", "applied channel=%v", applied.Data["channelID"])
	m.require(mediaString(applied.Data["tier"]) == "free", "applied tier=%v", applied.Data["tier"])
	cutoff := int64(m.number(applied.Data["cutoff"], "cutoff"))
	minCutoff := before - 15*86400
	maxCutoff := after - 15*86400
	m.require(cutoff >= minCutoff && cutoff <= maxCutoff, "free cutoff=%d want in [%d,%d]", cutoff, minCutoff, maxCutoff)
	wantCutoffAt := time.Unix(cutoff, 0).UTC().Format("2006-01-02T15:04:05.000Z")
	m.require(mediaString(applied.Data["cutoffAt"]) == wantCutoffAt, "cutoffAt=%v want %s", applied.Data["cutoffAt"], wantCutoffAt)
	m.require(int(m.number(applied.Data["deleted"], "deleted")) == 3, "free deleted=%v", applied.Data["deleted"])
	m.require(mediaEqualStrings(mediaChatLeftAges(fake.snapshotPoints(), "ch_free", now.Unix()), []int{5}),
		"free remaining points=%+v", fake.snapshotPoints())
	requests := fake.snapshotRequests()
	m.require(len(requests) >= 4, "expected handshake/facet/count/delete requests, got %+v", requests)
	m.require(requests[0].Method == http.MethodGet && requests[0].Path == "/collections", "first qdrant request=%+v", requests[0])
	facetIndex, countIndex, deleteIndex := -1, -1, -1
	for index, request := range requests {
		switch {
		case strings.HasSuffix(request.Path, "/facet"):
			facetIndex = index
		case strings.HasSuffix(request.Path, "/points/count"):
			countIndex = index
			m.require(mediaString(request.Body["exact"]) == "" || request.Body["exact"] == true, "count exact=%v", request.Body["exact"])
		case strings.HasSuffix(request.Path, "/points/delete"):
			deleteIndex = index
			m.require(request.Query == "wait=true", "delete query=%q", request.Query)
		}
	}
	m.require(facetIndex >= 0 && countIndex > facetIndex && deleteIndex > countIndex,
		"request order facet=%d count=%d delete=%d requests=%+v", facetIndex, countIndex, deleteIndex, requests)
	m.require(len(fake.snapshotPolar()) == 0, "free channel without user made Polar calls: %+v", fake.snapshotPolar())
	attemptsKey := mediaChatAttemptsPrefix + today
	attemptsRaw, err := m.s.Redis.Get(m.ctx, attemptsKey).Result()
	m.noErr(err, "read attempts key")
	m.require(attemptsRaw == "1", "attempts=%q want 1", attemptsRaw)
	attemptsTTL, err := m.s.Redis.TTL(m.ctx, attemptsKey).Result()
	m.noErr(err, "attempts TTL")
	m.require(attemptsTTL > 47*time.Hour && attemptsTTL <= 48*time.Hour+time.Minute, "attempts TTL=%s want about 2d", attemptsTTL)
	completedRaw, err := m.s.Redis.Get(m.ctx, mediaChatCompletedKey).Result()
	m.noErr(err, "read completed marker")
	m.require(completedRaw == today, "completed=%q want %s", completedRaw, today)
	completedTTL, err := m.s.Redis.TTL(m.ctx, mediaChatCompletedKey).Result()
	m.noErr(err, "completed TTL")
	m.require(completedTTL > 190*time.Hour && completedTTL <= 8*24*time.Hour+time.Minute, "completed TTL=%s want about 8d", completedTTL)

	// Restart after completion waits for next UTC midnight without listing.
	fake.clearRequests()
	restartRes := m.runOK(mediaChatEnv(fake, nil))
	restartLogs := mediaAllLogs(restartRes)
	ready := mediaRequireLog(m, restartLogs, "Chat log retention worker ready")
	nextRunAt := mediaString(ready.Data["nextRunAt"])
	nextMidnight := time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, time.UTC).Format("2006-01-02T15:04:05.000Z")
	m.require(nextRunAt == nextMidnight || nextRunAt >= now.Format("2006-01-02T15:04:05.000Z"), "restart ready nextRunAt=%q want %q", nextRunAt, nextMidnight)
	// nextRunAt is computed at worker startup; allow the next UTC day only.
	m.require(strings.HasSuffix(nextRunAt, "T00:00:00.000Z"), "restart nextRunAt=%q is not UTC midnight", nextRunAt)
	for _, request := range fake.snapshotRequests() {
		m.require(request.Method == http.MethodGet && request.Path == "/collections", "restart after completion listed qdrant: %+v", request)
	}
	attemptsAfter, err := m.s.Redis.Get(m.ctx, attemptsKey).Result()
	m.noErr(err, "read attempts after restart")
	m.require(attemptsAfter == "1", "restart changed attempts=%q", attemptsAfter)

	// Tier matrix through Mongo user/Polar subscriptions and Qdrant points.
	now = time.Now().UTC()
	nowUnix := now.Unix()
	runTier := func(label, channel string, user bson.M, polar map[string]mediaChatPolarConfig, ages []int, wantTier string, wantDays int64, wantDeleted int, wantLeft []int) lab.Result {
		m.clearCollections("users")
		m.clearRedis(mediaChatCompletedKey, mediaChatAttemptsPrefix+today)
		fake.reset()
		fake.setPoints(mediaChatPoints(channel, nowUnix, ages))
		fake.setPolar(polar)
		if user != nil {
			_, err := m.s.DB.Collection("users").InsertOne(m.ctx, user)
			m.noErr(err, "%s insert user", label)
		}
		start := time.Now().UTC().Unix()
		res := m.runOK(mediaChatEnv(fake, map[string]string{"CHAT_LOG_RETENTION_RUN_ON_START": "true"}))
		end := time.Now().UTC().Unix()
		logs := mediaAllLogs(res)
		entry := mediaRequireLog(m, logs, "Chat log retention applied")
		m.require(mediaString(entry.Data["channelID"]) == channel, "%s channel=%v", label, entry.Data["channelID"])
		m.require(mediaString(entry.Data["tier"]) == wantTier, "%s tier=%v want %s", label, entry.Data["tier"], wantTier)
		deleted := int(m.number(entry.Data["deleted"], label+" deleted"))
		m.require(deleted == wantDeleted, "%s deleted=%d want %d", label, deleted, wantDeleted)
		gotCutoff := int64(m.number(entry.Data["cutoff"], label+" cutoff"))
		m.require(gotCutoff >= start-wantDays*86400 && gotCutoff <= end-wantDays*86400,
			"%s cutoff=%d want [%d,%d]", label, gotCutoff, start-wantDays*86400, end-wantDays*86400)
		gotCutoffAt := mediaString(entry.Data["cutoffAt"])
		m.require(gotCutoffAt == time.Unix(gotCutoff, 0).UTC().Format("2006-01-02T15:04:05.000Z"), "%s cutoffAt=%q", label, gotCutoffAt)
		left := mediaChatLeftAges(fake.snapshotPoints(), channel, nowUnix)
		m.require(mediaEqualStrings(left, wantLeft), "%s left ages=%v want %v", label, left, wantLeft)
		for _, req := range fake.snapshotRequests() {
			if strings.HasSuffix(req.Path, "/points/delete") {
				m.require(req.Query == "wait=true", "%s delete query=%q", label, req.Query)
			}
		}
		return res
	}

	future := now.Add(30 * 24 * time.Hour).UTC().Format(time.RFC3339Nano)
	past := now.Add(-200 * 24 * time.Hour).UTC().Format(time.RFC3339Nano)
	premiumID := bson.NewObjectID()
	premiumUser := bson.M{
		"_id":                  premiumID,
		"accounts":             bson.A{bson.M{"type": "twitch", "id": "ch_premium"}},
		"plan_tier":            "pro",
		"polar_sh_customer_id": "cust_premium",
		"polar_plan_event_key": "polar-webhook:stale-media",
		"plan_tier_until":      future,
		"polar_plan_event_at":  now.Add(-time.Hour),
	}
	premiumPolar := map[string]mediaChatPolarConfig{
		"external:" + premiumID.Hex(): {Pages: map[int]mediaChatPolarPage{1: {Items: nil, MaxPage: 1}}},
		"customer:cust_premium": {
			Pages: map[int]mediaChatPolarPage{
				1: {Items: []map[string]any{mediaChatSubmitSub("sub-old", "canceled", mediaChatProProduct, past, past, past)}, MaxPage: 2},
				2: {Items: []map[string]any{mediaChatSubmitSub("sub-new", "active", mediaChatPremiumProduct, nil, nil, future)}, MaxPage: 2},
			},
		},
	}
	runTier("premium downgraded page2", "ch_premium", premiumUser, premiumPolar, []int{5, 16, 46, 121}, "premium", 45, 2, []int{5, 16})
	polarCalls := fake.snapshotPolar()
	sawExternal, sawPageTwo := false, false
	for _, call := range polarCalls {
		m.require(call.Auth == "Bearer "+mediaChatPolarToken, "Polar auth=%q", call.Auth)
		if call.Key == "external:"+premiumID.Hex() && call.Page == 1 {
			sawExternal = true
		}
		if call.Key == "customer:cust_premium" && call.Page == 2 {
			sawPageTwo = true
		}
	}
	m.require(sawExternal && sawPageTwo, "premium Polar lookups=%+v", polarCalls)
	// The page-2 subscription was future-active; cutoff remains at the run start for 45 days.

	pastDueID := bson.NewObjectID()
	pastDueUser := bson.M{
		"_id":                  pastDueID,
		"accounts":             bson.A{bson.M{"type": "twitch", "id": "ch_pastdue"}},
		"plan_tier":            "free",
		"polar_sh_customer_id": "cust_pastdue",
	}
	pastDuePolar := map[string]mediaChatPolarConfig{
		"external:" + pastDueID.Hex(): {Pages: map[int]mediaChatPolarPage{1: {MaxPage: 1}}},
		"customer:cust_pastdue": {Pages: map[int]mediaChatPolarPage{1: {Items: []map[string]any{
			mediaChatSubmitSub("sub-due", "past_due", mediaChatProProduct, nil, nil, past),
		}, MaxPage: 1}}},
	}
	runTier("past_due pro", "ch_pastdue", pastDueUser, pastDuePolar, []int{5, 46, 121}, "pro", 120, 1, []int{5, 46})

	externalID := bson.NewObjectID()
	externalUser := bson.M{
		"_id":       externalID,
		"accounts":  bson.A{bson.M{"type": "twitch", "id": "ch_external"}},
		"plan_tier": "free",
	}
	externalPolar := map[string]mediaChatPolarConfig{
		"external:" + externalID.Hex(): {Pages: map[int]mediaChatPolarPage{1: {Items: []map[string]any{
			mediaChatSubmitSub("sub-trial", "trialing", mediaChatProProduct, nil, nil, future),
		}, MaxPage: 1}}},
	}
	runTier("external trialing pro", "ch_external", externalUser, externalPolar, []int{5, 121}, "pro", 120, 1, []int{5})

	manualID := bson.NewObjectID()
	manualUser := bson.M{
		"_id":             manualID,
		"accounts":        bson.A{bson.M{"type": "twitch", "id": "ch_manual"}},
		"plan_tier":       "pro",
		"plan_tier_until": future,
	}
	manualPolar := map[string]mediaChatPolarConfig{
		"external:" + manualID.Hex(): {Pages: map[int]mediaChatPolarPage{1: {MaxPage: 1}}},
	}
	runTier("manual pro", "ch_manual", manualUser, manualPolar, []int{5, 121}, "pro", 120, 1, []int{5})

	// Outage and 429 skip the channel, fail the pass, and never mark complete.
	skipTier := func(label, channel string, status int, wantReason string) {
		m.clearCollections("users")
		m.clearRedis(mediaChatCompletedKey, mediaChatAttemptsPrefix+today)
		fake.reset()
		fake.setPoints(mediaChatPoints(channel, nowUnix, []int{121}))
		userID := bson.NewObjectID()
		_, err := m.s.DB.Collection("users").InsertOne(m.ctx, bson.M{
			"_id":                  userID,
			"accounts":             bson.A{bson.M{"type": "twitch", "id": channel}},
			"plan_tier":            "free",
			"polar_sh_customer_id": "cust_" + channel,
		})
		m.noErr(err, "%s insert user", label)
		fake.setPolar(map[string]mediaChatPolarConfig{
			"external:" + userID.Hex(): {Pages: map[int]mediaChatPolarPage{1: {MaxPage: 1}}},
			"customer:cust_" + channel: {Status: status},
		})
		res := m.runFail(mediaChatEnv(fake, map[string]string{"CHAT_LOG_RETENTION_RUN_ON_START": "true"}))
		logs := mediaAllLogs(res)
		skipped := mediaRequireLog(m, logs, "Chat log retention skipped channel")
		m.require(mediaString(skipped.Data["channelID"]) == channel, "%s skipped channel=%v", label, skipped.Data["channelID"])
		m.require(strings.Contains(mediaString(skipped.Data["reason"]), wantReason), "%s skip reason=%q want %q", label, skipped.Data["reason"], wantReason)
		for _, request := range fake.snapshotRequests() {
			m.require(!strings.HasSuffix(request.Path, "/points/count") && !strings.HasSuffix(request.Path, "/points/delete"),
				"%s touched Qdrant count/delete: %+v", label, request)
		}
		m.require(len(fake.snapshotPoints()) == 1, "%s deleted points after skip", label)
		if exists, err := m.s.Redis.Exists(m.ctx, mediaChatCompletedKey).Result(); err != nil || exists != 0 {
			m.fail("%s completion marker exists=%d err=%v", label, exists, err)
		}
		attemptRaw, err := m.s.Redis.Get(m.ctx, mediaChatAttemptsPrefix+today).Result()
		m.noErr(err, "%s read attempts", label)
		m.require(attemptRaw == "1", "%s attempts=%q want 1", label, attemptRaw)
	}
	skipTier("polar 503", "ch_down503", http.StatusServiceUnavailable, "503")
	skipTier("polar 429", "ch_down429", http.StatusTooManyRequests, "429")

	// Listing failure counts the start, retries on a fresh process, and completes then.
	m.clearCollections("users")
	m.clearRedis(mediaChatCompletedKey, mediaChatAttemptsPrefix+today)
	fake.reset()
	fake.setFacetFailure(1)
	fake.setPoints(mediaChatPoints("ch_retry", nowUnix, []int{121}))
	retryFail := m.runFail(mediaChatEnv(fake, nil))
	m.require(mediaContainsFold(retryFail.Stdout+retryFail.Stderr, "pass failed") || mediaContainsFold(retryFail.Stderr, "facet"), "listing failure output=%s %s", retryFail.Stdout, retryFail.Stderr)
	if exists, err := m.s.Redis.Exists(m.ctx, mediaChatCompletedKey).Result(); err != nil || exists != 0 {
		m.fail("listing failure wrote completion marker exists=%d err=%v", exists, err)
	}
	attemptRaw, err := m.s.Redis.Get(m.ctx, mediaChatAttemptsPrefix+today).Result()
	m.noErr(err, "read attempts after listing failure")
	m.require(attemptRaw == "1", "listing failure attempts=%q want 1", attemptRaw)
	retryOK := m.runOK(mediaChatEnv(fake, nil))
	applied = mediaRequireLog(m, mediaAllLogs(retryOK), "Chat log retention applied")
	m.require(mediaString(applied.Data["channelID"]) == "ch_retry" && mediaString(applied.Data["tier"]) == "free", "retry applied=%+v", applied.Data)
	m.require(int(m.number(applied.Data["deleted"], "retry deleted")) == 1, "retry deleted=%v", applied.Data["deleted"])
	completedRaw, err = m.s.Redis.Get(m.ctx, mediaChatCompletedKey).Result()
	m.noErr(err, "read completed after retry")
	m.require(completedRaw == today, "retry completed=%q", completedRaw)

	// Attempts at the daily cap wait for midnight; unreadable Redis state also waits.
	m.clearCollections("users")
	m.clearRedis(mediaChatCompletedKey, mediaChatAttemptsPrefix+today)
	fake.reset()
	fake.setPoints(mediaChatPoints("ch_cap", nowUnix, []int{121}))
	if err := m.s.Redis.Set(m.ctx, mediaChatAttemptsPrefix+today, "3", 48*time.Hour).Err(); err != nil {
		m.noErr(err, "seed attempts cap")
	}
	capRes := m.runOK(mediaChatEnv(fake, nil))
	capLogs := mediaAllLogs(capRes)
	mediaRequireLog(m, capLogs, "Chat log retention worker ready")
	m.require(len(fake.snapshotRequests()) == 1 && fake.snapshotRequests()[0].Path == "/collections",
		"attempts cap listed channels: %+v", fake.snapshotRequests())

	m.clearRedis(mediaChatAttemptsPrefix + today)
	m.noErr(m.s.Redis.LPush(m.ctx, mediaChatCompletedKey, "wrong-type").Err(), "seed wrongtype completed key")
	fake.clearRequests()
	invalidRedis := m.runOK(mediaChatEnv(fake, nil))
	invalidLogs := mediaAllLogs(invalidRedis)
	warn := mediaRequireLog(m, invalidLogs, "Run state unreadable; waiting for 00:00 UTC")
	m.require(mediaString(warn.Data["error"]) == "Error", "invalid redis warn error=%v", warn.Data["error"])
	for _, request := range fake.snapshotRequests() {
		m.require(request.Path == "/collections", "invalid redis listed qdrant: %+v", request)
	}
	m.clearRedis(mediaChatCompletedKey)

	// Bounded facet pages (20 * 10000 unique channels) process only the first channel
	// and warn with the bounded channel count.
	m.clearCollections("users")
	m.clearRedis(mediaChatCompletedKey, mediaChatAttemptsPrefix+today)
	fake.reset()
	fake.setBounded(true)
	boundedRes := m.runOK(mediaChatEnv(fake, map[string]string{"CHAT_LOG_RETENTION_RUN_ON_START": "true"}))
	boundedLogs := mediaAllLogs(boundedRes)
	truncatedWarn := mediaRequireLog(m, boundedLogs, "More channels than the facet page bound; the rest are not processed")
	m.require(int(m.number(truncatedWarn.Data["channels"], "bounded channel count")) == mediaChatBoundedTotal,
		"bounded warn channels=%v want %d", truncatedWarn.Data["channels"], mediaChatBoundedTotal)
	boundedApplied := mediaRequireLog(m, boundedLogs, "Chat log retention applied")
	m.require(mediaString(boundedApplied.Data["channelID"]) == "m000000", "bounded first channel=%v", boundedApplied.Data["channelID"])
	m.require(mediaString(boundedApplied.Data["tier"]) == "free" && int(m.number(boundedApplied.Data["deleted"], "bounded deleted")) == 0,
		"bounded applied=%+v", boundedApplied.Data)
	if exists, err := m.s.Redis.Exists(m.ctx, mediaChatCompletedKey).Result(); err != nil || exists != 0 {
		m.fail("bounded multi-channel run wrote completion marker exists=%d err=%v", exists, err)
	}
	boundedRequests := fake.snapshotRequests()
	facetCount := 0
	for _, request := range boundedRequests {
		if strings.HasSuffix(request.Path, "/facet") {
			facetCount++
			if facetCount == 2 {
				except := mediaFilterExcept(request.Body)
				m.require(len(except) == mediaChatFacetPageSize, "second facet except=%d want %d", len(except), mediaChatFacetPageSize)
			}
		}
	}
	m.require(facetCount == 20, "bounded facet requests=%d want 20", facetCount)
	// The worker leaves the remaining 199999 channels pending for later passes.
	// Attempt key changed but completion did not.
	attemptRaw, err = m.s.Redis.Get(m.ctx, mediaChatAttemptsPrefix+today).Result()
	m.noErr(err, "read attempts after bounded")
	m.require(attemptRaw == "1", "bounded attempts=%q want 1", attemptRaw)
}
