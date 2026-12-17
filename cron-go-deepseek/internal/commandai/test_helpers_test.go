package commandai

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"dimacron/internal/integrations/growth"
	"dimacron/internal/memory"
	"dimacron/internal/platform"
	"dimacron/internal/roles"
	"dimacron/internal/streams"
)

type testClock struct {
	now time.Time
}

func (c *testClock) Now() time.Time { return c.now }
func (c *testClock) After(d time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	ch <- c.now.Add(d)
	return ch
}
func (c *testClock) Sleep(ctx context.Context, _ time.Duration) error {
	if ctx != nil {
		return ctx.Err()
	}
	return nil
}

type testLogger struct {
	entries []testLogEntry
}

type testLogEntry struct {
	level   string
	worker  string
	message string
	fields  map[string]any
	opt     platform.LogOptions
}

func (l *testLogger) Log(_ context.Context, level, worker, message string, fields map[string]any, opt platform.LogOptions) error {
	copied := make(map[string]any, len(fields))
	for key, value := range fields {
		copied[key] = value
	}
	l.entries = append(l.entries, testLogEntry{level: level, worker: worker, message: message, fields: copied, opt: opt})
	return nil
}

type fakeCache struct {
	values  map[string]string
	exists  map[string]int64
	ttls    map[string]time.Duration
	hincr   map[string]map[string]int64
	lists   map[string][]string
	expires map[string]time.Duration
}

func newFakeCache() *fakeCache {
	return &fakeCache{
		values:  map[string]string{},
		exists:  map[string]int64{},
		ttls:    map[string]time.Duration{},
		hincr:   map[string]map[string]int64{},
		lists:   map[string][]string{},
		expires: map[string]time.Duration{},
	}
}

func (c *fakeCache) Get(_ context.Context, key string) (string, bool, error) {
	value, ok := c.values[key]
	return value, ok, nil
}

func (c *fakeCache) Set(_ context.Context, key, value string, ttl time.Duration) error {
	c.values[key] = value
	c.ttls[key] = ttl
	return nil
}

func (c *fakeCache) Exists(_ context.Context, key string) (int64, error) {
	return c.exists[key], nil
}

func (c *fakeCache) Del(_ context.Context, key string) error {
	delete(c.values, key)
	delete(c.exists, key)
	return nil
}

func (c *fakeCache) HIncrBy(_ context.Context, key, field string, incr int64) (int64, error) {
	if c.hincr[key] == nil {
		c.hincr[key] = map[string]int64{}
	}
	c.hincr[key][field] += incr
	return c.hincr[key][field], nil
}

func (c *fakeCache) Expire(_ context.Context, key string, ttl time.Duration) error {
	c.expires[key] = ttl
	return nil
}

func (c *fakeCache) LRange(_ context.Context, key string, start, stop int64) ([]string, error) {
	values := c.lists[key]
	if len(values) == 0 {
		return []string{}, nil
	}
	if start < 0 {
		start = 0
	}
	if stop >= int64(len(values)) {
		stop = int64(len(values) - 1)
	}
	if start > stop {
		return []string{}, nil
	}
	return append([]string(nil), values[start:stop+1]...), nil
}

type fakeAccounts struct {
	streamer *Streamer
	err      error
}

func (f *fakeAccounts) GetTwitchAccount(context.Context, string) (*Streamer, error) {
	return f.streamer, f.err
}

type fakePersonality struct {
	doc           map[string]any
	created       map[string]any
	ownerLanguage string
	learning      LearningConfig
	policy        memory.MemoryPolicySettings
	findErr       error
}

func (f *fakePersonality) Find(context.Context, string) (map[string]any, error) {
	if f.findErr != nil {
		return nil, f.findErr
	}
	if f.doc == nil {
		return nil, nil
	}
	copied := make(map[string]any, len(f.doc))
	for key, value := range f.doc {
		copied[key] = value
	}
	return copied, nil
}

func (f *fakePersonality) Create(_ context.Context, doc map[string]any) (map[string]any, error) {
	if f.created != nil {
		return f.created, nil
	}
	f.doc = doc
	return doc, nil
}

func (f *fakePersonality) OwnerLanguage(context.Context, string) (string, error) {
	return f.ownerLanguage, nil
}

func (f *fakePersonality) LearningConfig(context.Context, string) (LearningConfig, error) {
	if f.learning.CreateMinConfidence == 0 && f.learning.AutoConfirmThreshold == 0 {
		return LearningConfig{AutoConfirmThreshold: 0.82, CreateMinConfidence: 0.72, AutoConfirmEnabled: true}, nil
	}
	return f.learning, nil
}

func (f *fakePersonality) MemoryPolicy(context.Context, string) (memory.MemoryPolicySettings, error) {
	if !f.policy.AllowSensitiveMemories && !f.policy.AllowUserPreferenceMemories && !f.policy.AllowRunningJokes {
		return memory.DefaultMemoryPolicySettings(), nil
	}
	return f.policy, nil
}

type fakeMemories struct {
	knownFacts      []KnownUserFact
	knownErr        error
	validated       []memory.ValidatedMemoryContextItem
	validateErr     error
	recordedUsage   [][]string
	createResult    memory.MemoryOperationResult
	createInputs    []memory.CreateMemoryInput
	usernameRecords []RecallRecord
	overviewRecords []RecallRecord
	byIDRecords     []RecallRecord
	recallErr       error
}

func (f *fakeMemories) KnownUserFacts(context.Context, string, string, int, bool) ([]KnownUserFact, error) {
	return f.knownFacts, f.knownErr
}

func (f *fakeMemories) ValidateMemories(context.Context, string, []memory.MemoryCandidate, int, memory.MemoryPolicySettings) ([]memory.ValidatedMemoryContextItem, error) {
	return f.validated, f.validateErr
}

func (f *fakeMemories) RecordMemoryUsage(_ context.Context, _ string, memoryIDs []string) {
	f.recordedUsage = append(f.recordedUsage, append([]string(nil), memoryIDs...))
}

func (f *fakeMemories) CreateMemory(_ context.Context, input memory.CreateMemoryInput) memory.MemoryOperationResult {
	f.createInputs = append(f.createInputs, input)
	return f.createResult
}

func (f *fakeMemories) RecallByUsername(context.Context, string, string, memory.MemoryPolicySettings, time.Time) ([]RecallRecord, error) {
	return f.usernameRecords, f.recallErr
}

func (f *fakeMemories) RecallOverview(context.Context, string, memory.MemoryPolicySettings, time.Time) ([]RecallRecord, error) {
	return f.overviewRecords, f.recallErr
}

func (f *fakeMemories) RecallByIDs(context.Context, string, []string, memory.MemoryPolicySettings, time.Time) ([]RecallRecord, error) {
	return f.byIDRecords, f.recallErr
}

type fakeEmbeddings struct {
	result memory.EmbeddingResult
}

func (f *fakeEmbeddings) GenerateEmbedding(context.Context, string, string, string) memory.EmbeddingResult {
	return f.result
}

type fakeHybrid struct {
	result HybridSearchResult
	err    error
	calls  []HybridSearchParams
}

func (f *fakeHybrid) HybridSearch(_ context.Context, params HybridSearchParams) (HybridSearchResult, error) {
	f.calls = append(f.calls, params)
	return f.result, f.err
}

type fakeEmotes struct {
	names []string
	err   error
}

func (f *fakeEmotes) EmoteNames(context.Context, string) ([]string, error) {
	return f.names, f.err
}

type fakeLive struct {
	status roles.CachedLiveStatus
	err    error
}

func (f *fakeLive) CachedLiveStatus(context.Context, string) (roles.CachedLiveStatus, error) {
	return f.status, f.err
}

type fakeMetrics struct {
	metrics       *streams.LiveSessionMetrics
	lastViewers   *float64
	lastChannelID string
}

func (f *fakeMetrics) GetLiveSessionMetrics(_ context.Context, channelID string, currentViewers *float64) *streams.LiveSessionMetrics {
	f.lastChannelID = channelID
	if currentViewers != nil {
		value := *currentViewers
		f.lastViewers = &value
	} else {
		f.lastViewers = nil
	}
	return f.metrics
}

type fakeChatHistory struct {
	rows   []map[string]any
	limits []int
}

func (f *fakeChatHistory) RecentMessages(_ context.Context, _ string, limit int) []map[string]any {
	f.limits = append(f.limits, limit)
	return f.rows
}

type fakePolar struct {
	usages []platform.AIUsage
	err    error
}

func (f *fakePolar) SendAIUsage(_ context.Context, usage platform.AIUsage) (platform.Delivery, error) {
	f.usages = append(f.usages, usage)
	return platform.Delivery{Recorded: f.err == nil}, f.err
}

type fakeGrowth struct {
	milestones []growth.Milestone
	channels   []string
}

func (f *fakeGrowth) RecordChannel(_ context.Context, channel string, milestone growth.Milestone, _ string) {
	f.channels = append(f.channels, channel)
	f.milestones = append(f.milestones, milestone)
}

type fakeDoer struct {
	bodies    [][]byte
	requests  []*http.Request
	responses []fakeDoerResponse
	calls     int
}

type fakeDoerResponse struct {
	status int
	body   string
	err    error
}

func (f *fakeDoer) Do(request *http.Request) (*http.Response, error) {
	var body []byte
	if request.Body != nil {
		body, _ = io.ReadAll(request.Body)
		_ = request.Body.Close()
	}
	f.requests = append(f.requests, request)
	f.bodies = append(f.bodies, body)
	var response fakeDoerResponse
	if f.calls < len(f.responses) {
		response = f.responses[f.calls]
	} else {
		response = fakeDoerResponse{status: 500, body: `{"error":{"message":"unexpected fixture call"}}`}
	}
	f.calls++
	if response.err != nil {
		return nil, response.err
	}
	status := response.status
	if status == 0 {
		status = 200
	}
	return &http.Response{
		StatusCode: status,
		Status:     fmt.Sprintf("%d %s", status, http.StatusText(status)),
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(response.body)),
	}, nil
}

func testPersonalityDoc() map[string]any {
	return map[string]any{
		"channelID":   "ch1",
		"channel":     "Miya",
		"enabled":     true,
		"personality": "You are a pirate. Answer briefly.",
		"rules":       []any{"Be respectful", "No spoilers"},
		"learningConfig": map[string]any{
			"semanticChatHistoryEnabled": false,
			"createMinConfidence":        0.72,
			"autoConfirmThreshold":       0.82,
			"autoConfirmEnabled":         true,
		},
		"memoryPolicy": map[string]any{
			"allowSensitiveMemories":      false,
			"allowUserPreferenceMemories": true,
			"allowRunningJokes":           true,
		},
	}
}

type testHarness struct {
	deps        *Deps
	cache       *fakeCache
	logger      *testLogger
	accounts    *fakeAccounts
	personality *fakePersonality
	memories    *fakeMemories
	embeddings  *fakeEmbeddings
	hybrid      *fakeHybrid
	emotes      *fakeEmotes
	live        *fakeLive
	metrics     *fakeMetrics
	history     *fakeChatHistory
	polar       *fakePolar
	growth      *fakeGrowth
	doer        *fakeDoer
	clock       *testClock
}

func newTestHarness() *testHarness {
	h := &testHarness{
		cache:       newFakeCache(),
		logger:      &testLogger{},
		accounts:    &fakeAccounts{streamer: &Streamer{ID: "ch1", Name: "Miya", PlanTier: "pro", PolarSHCustomerID: "cust1"}},
		personality: &fakePersonality{doc: testPersonalityDoc(), learning: LearningConfig{AutoConfirmThreshold: 0.82, CreateMinConfidence: 0.72, AutoConfirmEnabled: true}},
		memories:    &fakeMemories{},
		embeddings:  &fakeEmbeddings{result: memory.EmbeddingResult{Embedding: []float64{1}}},
		hybrid:      &fakeHybrid{},
		emotes:      &fakeEmotes{},
		live:        &fakeLive{status: roles.CachedLiveStatus{IsLive: false}},
		metrics:     &fakeMetrics{},
		history:     &fakeChatHistory{},
		polar:       &fakePolar{},
		growth:      &fakeGrowth{},
		doer:        &fakeDoer{},
		clock:       &testClock{now: time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)},
	}
	h.deps = &Deps{
		Vars:          platform.MapVars{"OPENROUTER_API_KEY": "fixture-key"},
		Log:           h.logger,
		Clock:         h.clock,
		HTTP:          h.doer,
		Cache:         h.cache,
		Accounts:      h.accounts,
		Personalities: h.personality,
		Memories:      h.memories,
		Embeddings:    h.embeddings,
		Hybrid:        h.hybrid,
		Emotes:        h.emotes,
		Live:          h.live,
		StreamMetrics: h.metrics,
		ChatHistory:   h.history,
		Polar:         h.polar,
		Growth:        h.growth,
	}
	return h
}

func (h *testHarness) service() *Service {
	return NewServiceWithDeps(h.deps, ServiceOptions{})
}

func (h *testHarness) streamer() Streamer {
	return Streamer{ID: "ch1", Name: "Miya", PlanTier: "pro", PolarSHCustomerID: "cust1"}
}

func (h *testHarness) providerJSON(content string, usage map[string]any) string {
	message := map[string]any{"role": "assistant", "content": content}
	payload := map[string]any{"choices": []any{map[string]any{"message": message}}}
	if usage != nil {
		payload["usage"] = usage
	}
	encoded, err := marshalJSONNoEscape(payload)
	if err != nil {
		panic(err)
	}
	return string(encoded)
}

func decodeRequestBody(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var decoded map[string]any
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("decode request body: %v body=%s", err, body)
	}
	return decoded
}

func hasToolName(body map[string]any, name string) bool {
	tools := toArray(body["tools"])
	for _, tool := range tools {
		if toolDefinitionName(tool) == name {
			return true
		}
	}
	return false
}
