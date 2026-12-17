package commandai

import (
	"context"
	"encoding/base64"
	"errors"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"dimacron/internal/ast"
	"dimacron/internal/memory"
	"dimacron/internal/platform"
)

type catalogTestEmbeddingCall struct {
	Text  string
	Model string
	Kind  string
}

type catalogTestEmbeddings struct {
	mu         sync.Mutex
	calls      []catalogTestEmbeddingCall
	docErr     bool
	queryErr   bool
	panicDocs  bool
	panicQuery bool
}

func (f *catalogTestEmbeddings) setDocErr(value bool) {
	f.mu.Lock()
	f.docErr = value
	f.mu.Unlock()
}

func (f *catalogTestEmbeddings) setQueryErr(value bool) {
	f.mu.Lock()
	f.queryErr = value
	f.mu.Unlock()
}

func (f *catalogTestEmbeddings) setPanicDocs(value bool) {
	f.mu.Lock()
	f.panicDocs = value
	f.mu.Unlock()
}

func (f *catalogTestEmbeddings) GenerateEmbedding(_ context.Context, text, model, kind string) memory.EmbeddingResult {
	f.mu.Lock()
	f.calls = append(f.calls, catalogTestEmbeddingCall{Text: text, Model: model, Kind: kind})
	docErr := f.docErr
	queryErr := f.queryErr
	panicDocs := f.panicDocs
	panicQuery := f.panicQuery
	f.mu.Unlock()
	if kind == "query" {
		if panicQuery {
			panic("fixture query embedding panic")
		}
		if queryErr {
			return memory.EmbeddingResult{Error: true, Message: "fixture query embedding unavailable"}
		}
		vector := make([]float64, astCatalogDim)
		if text == "intención semántica" {
			vector[0] = 1
		} else if strings.Contains(text, "beta") {
			vector[1] = 1
		}
		return memory.EmbeddingResult{Embedding: vector, Model: model}
	}
	if panicDocs {
		panic("fixture document embedding panic")
	}
	if docErr {
		return memory.EmbeddingResult{Error: true, Message: "fixture document embedding unavailable"}
	}
	vector := make([]float64, astCatalogDim)
	switch {
	case strings.HasPrefix(text, "alpha.action."):
		vector[0] = 1
	case strings.HasPrefix(text, "beta.action."):
		vector[1] = 1
	case strings.HasPrefix(text, "gamma.action."):
		vector[2] = 1
	default:
		vector[0] = 1
	}
	return memory.EmbeddingResult{Embedding: vector, Model: model}
}

func (f *catalogTestEmbeddings) callsFor(kind string) []catalogTestEmbeddingCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]catalogTestEmbeddingCall, 0, len(f.calls))
	for _, call := range f.calls {
		if call.Kind == kind {
			out = append(out, call)
		}
	}
	return out
}

type catalogTestCache struct {
	mu      sync.Mutex
	values  map[string]string
	ttls    map[string]time.Duration
	gets    int
	sets    int
	getKeys []string
	setKeys []string
	getErr  error
	setErr  error
}

func newCatalogTestCache() *catalogTestCache {
	return &catalogTestCache{
		values: map[string]string{},
		ttls:   map[string]time.Duration{},
	}
}

func (c *catalogTestCache) Get(_ context.Context, key string) (string, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gets++
	c.getKeys = append(c.getKeys, key)
	if c.getErr != nil {
		return "", false, c.getErr
	}
	value, ok := c.values[key]
	return value, ok, nil
}

func (c *catalogTestCache) Set(_ context.Context, key, value string, ttl time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sets++
	c.setKeys = append(c.setKeys, key)
	if c.setErr != nil {
		return c.setErr
	}
	c.values[key] = value
	c.ttls[key] = ttl
	return nil
}

func (c *catalogTestCache) Exists(_ context.Context, key string) (int64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.values[key]; ok {
		return 1, nil
	}
	return 0, nil
}

func (c *catalogTestCache) Del(_ context.Context, key string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.values, key)
	delete(c.ttls, key)
	return nil
}

func (c *catalogTestCache) HIncrBy(_ context.Context, _ string, _ string, incr int64) (int64, error) {
	return incr, nil
}

func (c *catalogTestCache) Expire(_ context.Context, _ string, _ time.Duration) error {
	return nil
}

func (c *catalogTestCache) LRange(_ context.Context, _ string, _ int64, _ int64) ([]string, error) {
	return []string{}, nil
}

func (c *catalogTestCache) setRaw(key, value string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.values[key] = value
}

func (c *catalogTestCache) snapshot() (map[string]string, map[string]time.Duration, int, int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	values := make(map[string]string, len(c.values))
	for key, value := range c.values {
		values[key] = value
	}
	ttls := make(map[string]time.Duration, len(c.ttls))
	for key, value := range c.ttls {
		ttls[key] = value
	}
	return values, ttls, c.gets, c.sets
}

type catalogTestClock struct {
	mu  sync.Mutex
	now time.Time
}

func newCatalogTestClock(now time.Time) *catalogTestClock {
	return &catalogTestClock{now: now}
}

func (c *catalogTestClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *catalogTestClock) After(d time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	ch <- c.Now().Add(d)
	return ch
}

func (c *catalogTestClock) Sleep(ctx context.Context, d time.Duration) error {
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
	return nil
}

func (c *catalogTestClock) advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

type catalogTestLogger struct {
	mu      sync.Mutex
	entries []testLogEntry
}

func (l *catalogTestLogger) Log(_ context.Context, level, worker, message string, fields map[string]any, opt platform.LogOptions) error {
	copied := make(map[string]any, len(fields))
	for key, value := range fields {
		copied[key] = value
	}
	l.mu.Lock()
	l.entries = append(l.entries, testLogEntry{level: level, worker: worker, message: message, fields: copied, opt: opt})
	l.mu.Unlock()
	return nil
}

func (l *catalogTestLogger) snapshot() []testLogEntry {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]testLogEntry, len(l.entries))
	copy(out, l.entries)
	return out
}

func catalogTestEntries() []ast.RegisteredFunction {
	return []ast.RegisteredFunction{
		{Name: "alpha.action", Meta: ast.FunctionMeta{
			Description: "Ajoute une action alpha", Syntax: "alpha.action", Category: "test",
			Examples: []string{"alpha.action"}, Keywords: []string{"alpha", "ñandú"},
			MinUserLevel: 1, Surfaces: []string{"action", "authoring"},
		}},
		{Name: "alpha.alias", Meta: ast.FunctionMeta{AliasOf: "alpha.action"}},
		{Name: "alpha.old", Meta: ast.FunctionMeta{AliasOf: "alpha.action", Legacy: true}},
		{Name: "beta.action", Meta: ast.FunctionMeta{
			Description: "Beta action", Syntax: "beta.action", Category: "test",
			Examples: []string{"beta.action"}, Keywords: []string{"beta"},
			MinUserLevel: 1, Surfaces: []string{"action"},
		}},
		{Name: "gamma.action", Meta: ast.FunctionMeta{
			Description: "Gamma action", Syntax: "gamma.action", Category: "test",
			Examples: []string{"gamma.action"}, Keywords: []string{"gamma"},
			MinUserLevel: 7, Surfaces: []string{"action"},
		}},
	}
}

func newCatalogTestService(entries []ast.RegisteredFunction, embeddings EmbeddingProvider, cache Cache, clock platform.Clock, logger platform.Logger) *Service {
	deps := &Deps{
		Vars:       platform.MapVars{},
		Log:        logger,
		Clock:      clock,
		Cache:      cache,
		Embeddings: embeddings,
	}
	service := NewServiceWithDeps(deps, ServiceOptions{CatalogEntries: entries})
	service.catalog.bindDeps(deps)
	return service
}

func catalogTestMatches(result map[string]any) []CatalogEntry {
	matches, _ := result["matches"].([]CatalogEntry)
	return matches
}

func catalogTestMatchName(result map[string]any, index int) string {
	matches := catalogTestMatches(result)
	if index < 0 || index >= len(matches) {
		return ""
	}
	return matches[index].Name
}

func TestCatalogVectorsLazyWarmupCacheAndCosineSearch(t *testing.T) {
	entries := catalogTestEntries()
	embeddings := &catalogTestEmbeddings{}
	cache := newCatalogTestCache()
	clock := newCatalogTestClock(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC))
	logger := &catalogTestLogger{}
	service := newCatalogTestService(entries, embeddings, cache, clock, logger)
	tc := ToolContext{Tags: ChatMessageTags{UserLevel: 7}}

	// First call starts lazy warm-up but searches the pre-warmup snapshot.
	result := toMap(service.toolAstDocs(context.Background(), map[string]any{"query": "intención semántica"}, tc))
	if result["success"] != true || result["vectorSearchUsed"] != false || len(catalogTestMatches(result)) != 0 {
		t.Fatalf("pre-warmup ast_docs = %#v", result)
	}
	if !service.catalog.EnsureVectors(context.Background()) {
		t.Fatal("vector warm-up failed")
	}
	if len(service.catalog.Entries) != 3 {
		t.Fatalf("entries = %#v", service.catalog.Entries)
	}
	docCalls := embeddings.callsFor("document")
	if len(docCalls) != len(service.catalog.Entries) {
		t.Fatalf("document embedding calls = %d, want %d", len(docCalls), len(service.catalog.Entries))
	}
	for index, entry := range service.catalog.Entries {
		wantText := buildEntryEmbeddingText(entry)
		call := docCalls[index]
		if call.Text != wantText || call.Model != astCatalogModel || call.Kind != "document" {
			t.Fatalf("document call %d = %#v, want text %q", index, call, wantText)
		}
	}
	if len(embeddings.callsFor("query")) != 0 {
		t.Fatalf("query embeddings before vector search = %#v", embeddings.callsFor("query"))
	}
	values, ttls, gets, sets := cache.snapshot()
	if gets != 1 || sets != 1 || len(values) != 1 {
		t.Fatalf("cache gets=%d sets=%d values=%d", gets, sets, len(values))
	}
	keyPattern := regexp.MustCompile(`^ast_catalog:vectors:v1:[0-9a-f]{24}$`)
	for key, value := range values {
		if !keyPattern.MatchString(key) {
			t.Fatalf("cache key = %q", key)
		}
		if ttls[key] != 30*24*time.Hour {
			t.Fatalf("cache ttl = %v", ttls[key])
		}
		decoded, err := base64.StdEncoding.DecodeString(value)
		if err != nil || len(decoded) != len(service.catalog.Entries)*astCatalogDim*4 {
			t.Fatalf("cache value bytes = %d err=%v", len(decoded), err)
		}
	}
	alpha := service.catalog.Find("alpha.action")
	if alpha == nil {
		t.Fatal("alpha entry missing")
	}
	wantAlphaText := "alpha.action. Also known as: alpha.alias. Ajoute une action alpha. Syntax: alpha.action. Keywords: alpha, ñandú"
	if got := buildEntryEmbeddingText(*alpha); got != wantAlphaText {
		t.Fatalf("embedding text = %q, want %q", got, wantAlphaText)
	}

	// Cosine search reaches alpha.action by intent without keyword overlap.
	result = toMap(service.toolAstDocs(context.Background(), map[string]any{"query": "intención semántica"}, tc))
	matches := catalogTestMatches(result)
	if result["vectorSearchUsed"] != true || len(matches) == 0 {
		t.Fatalf("semantic ast_docs = %#v", result)
	}
	if matches[0].Name != "alpha.action" {
		t.Fatalf("semantic matches = %#v", matches)
	}
	queryCalls := embeddings.callsFor("query")
	if len(queryCalls) != 1 || queryCalls[0].Text != "intención semántica" || queryCalls[0].Model != astCatalogModel || queryCalls[0].Kind != "query" {
		t.Fatalf("query calls = %#v", queryCalls)
	}

	// Exact lookup still honors surface and level authorization, and legacy
	// aliases document the canonical entry only.
	result = toMap(service.toolAstDocs(context.Background(), map[string]any{"query": "gamma.action"}, ToolContext{Tags: ChatMessageTags{UserLevel: 1}}))
	if len(catalogTestMatches(result)) != 0 {
		t.Fatalf("level-gated exact = %#v", result)
	}
	queryBeforeExact := len(embeddings.callsFor("query"))
	result = toMap(service.toolAstDocs(context.Background(), map[string]any{"query": "$(ALPHA.OLD)"}, tc))
	matches = catalogTestMatches(result)
	if result["vectorSearchUsed"] != true || len(matches) != 1 || matches[0].Name != "alpha.action" {
		t.Fatalf("legacy exact = %#v", result)
	}
	if len(embeddings.callsFor("query")) != queryBeforeExact {
		t.Fatalf("exact lookup should not embed the query: %#v", embeddings.callsFor("query"))
	}
	result = toMap(service.toolAstDocs(context.Background(), map[string]any{"query": "beta.action", "surface": "authoring"}, tc))
	if len(catalogTestMatches(result)) != 0 {
		t.Fatalf("surface-gated search = %#v", result)
	}

	// Native UTF-8 keyword fallback still matches accented keywords.
	fallbackCatalog := BuildCatalog(entries)
	fallbackMatches, vectorUsed := fallbackCatalog.Search("hola ñandú alpha", "action", 7, 3)
	if vectorUsed || len(fallbackMatches) != 1 || fallbackMatches[0].Name != "alpha.action" {
		t.Fatalf("utf8 keyword fallback = %#v vector=%v", fallbackMatches, vectorUsed)
	}
	entriesLog := logger.snapshot()
	foundReady := false
	for _, entry := range entriesLog {
		if entry.message == "AST catalog vector index ready (3 entries, dim 1024)" && entry.opt.Destination == platform.LogDestinationConsole {
			foundReady = true
		}
	}
	if !foundReady {
		t.Fatalf("logs = %#v", entriesLog)
	}
}

func TestCatalogVectorsCacheReuseCorruptRebuildAndCacheErrors(t *testing.T) {
	entries := catalogTestEntries()
	cache := newCatalogTestCache()
	clock := newCatalogTestClock(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC))
	logger := &catalogTestLogger{}
	firstEmbeddings := &catalogTestEmbeddings{}
	first := newCatalogTestService(entries, firstEmbeddings, cache, clock, logger)
	if !first.catalog.EnsureVectors(context.Background()) {
		t.Fatal("first warm-up failed")
	}
	values, _, _, _ := cache.snapshot()
	if len(values) != 1 {
		t.Fatalf("cached values = %#v", values)
	}
	var cacheKey string
	for key := range values {
		cacheKey = key
	}

	// A fresh process loads the cached Float32Array payload without calling
	// the document embedding path.
	secondEmbeddings := &catalogTestEmbeddings{}
	second := newCatalogTestService(entries, secondEmbeddings, cache, clock, logger)
	if !second.catalog.EnsureVectors(context.Background()) {
		t.Fatal("cached warm-up failed")
	}
	if len(secondEmbeddings.callsFor("document")) != 0 {
		t.Fatalf("document embeddings on cache hit = %#v", secondEmbeddings.callsFor("document"))
	}
	result := toMap(second.toolAstDocs(context.Background(), map[string]any{"query": "intención semántica"}, ToolContext{Tags: ChatMessageTags{UserLevel: 7}}))
	matches := catalogTestMatches(result)
	if result["vectorSearchUsed"] != true || len(matches) == 0 || matches[0].Name != "alpha.action" {
		t.Fatalf("cached semantic search = %#v", result)
	}

	// A corrupt cache entry is ignored and rebuilt.
	cache.setRaw(cacheKey, base64.StdEncoding.EncodeToString([]byte("short")))
	thirdEmbeddings := &catalogTestEmbeddings{}
	third := newCatalogTestService(entries, thirdEmbeddings, cache, clock, logger)
	if !third.catalog.EnsureVectors(context.Background()) {
		t.Fatal("rebuilt warm-up failed")
	}
	if len(thirdEmbeddings.callsFor("document")) != len(third.catalog.Entries) {
		t.Fatalf("document rebuild calls = %#v", thirdEmbeddings.callsFor("document"))
	}
	values, ttls, _, _ := cache.snapshot()
	decoded, err := base64.StdEncoding.DecodeString(values[cacheKey])
	if err != nil || len(decoded) != len(third.catalog.Entries)*astCatalogDim*4 || ttls[cacheKey] != 30*24*time.Hour {
		t.Fatalf("rebuilt cache value bytes=%d err=%v ttl=%v", len(decoded), err, ttls[cacheKey])
	}

	// Cache read and write failures are optimizations only; the in-memory
	// index still builds and serves searches.
	fallbackCache := newCatalogTestCache()
	fallbackCache.getErr = errors.New("fixture cache read down")
	fallbackCache.setErr = errors.New("fixture cache write down")
	fallbackEmbeddings := &catalogTestEmbeddings{}
	fallback := newCatalogTestService(entries, fallbackEmbeddings, fallbackCache, clock, logger)
	if !fallback.catalog.EnsureVectors(context.Background()) {
		t.Fatal("cache-error warm-up failed")
	}
	if len(fallbackEmbeddings.callsFor("document")) != len(fallback.catalog.Entries) {
		t.Fatalf("cache-error document calls = %#v", fallbackEmbeddings.callsFor("document"))
	}
}

func TestCatalogVectorsFailureFallbackRetryThrottleAndPanic(t *testing.T) {
	entries := catalogTestEntries()
	embeddings := &catalogTestEmbeddings{}
	embeddings.setDocErr(true)
	cache := newCatalogTestCache()
	clock := newCatalogTestClock(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC))
	logger := &catalogTestLogger{}
	service := newCatalogTestService(entries, embeddings, cache, clock, logger)
	tc := ToolContext{Tags: ChatMessageTags{UserLevel: 7}}
	if service.catalog.EnsureVectors(context.Background()) {
		t.Fatal("warm-up should fail when document embeddings fail")
	}
	if len(embeddings.callsFor("document")) != 1 {
		t.Fatalf("failed build calls = %#v", embeddings.callsFor("document"))
	}
	if _, _, _, sets := cache.snapshot(); sets != 0 {
		t.Fatalf("failed build wrote cache %d times", sets)
	}

	// Keyword fallback and the 30-second retry gate.
	before := len(embeddings.callsFor("document"))
	result := toMap(service.toolAstDocs(context.Background(), map[string]any{"query": "alpha"}, tc))
	matches := catalogTestMatches(result)
	if result["vectorSearchUsed"] != false || len(matches) != 1 || matches[0].Name != "alpha.action" {
		t.Fatalf("keyword fallback = %#v", result)
	}
	if service.catalog.EnsureVectors(context.Background()) {
		t.Fatal("throttled warm-up should stay failed")
	}
	clock.advance(29 * time.Second)
	if service.catalog.EnsureVectors(context.Background()) {
		t.Fatal("warm-up retried before retry interval")
	}
	if len(embeddings.callsFor("document")) != before {
		t.Fatalf("throttled document calls = %d, want %d", len(embeddings.callsFor("document")), before)
	}
	clock.advance(2 * time.Second)
	embeddings.setDocErr(false)
	if !service.catalog.EnsureVectors(context.Background()) {
		t.Fatal("retry after interval should succeed")
	}
	// Three canonical entries now succeed after the one failed first call.
	if got := len(embeddings.callsFor("document")); got != len(service.catalog.Entries)+1 {
		t.Fatalf("retry document calls = %d, want %d", got, len(service.catalog.Entries)+1)
	}

	// Query embedding failure degrades non-exact search to keyword matching
	// while exact lookup still reports the ready vector index.
	embeddings.setQueryErr(true)
	result = toMap(service.toolAstDocs(context.Background(), map[string]any{"query": "alpha"}, tc))
	matches = catalogTestMatches(result)
	if result["vectorSearchUsed"] != false || len(matches) != 1 || matches[0].Name != "alpha.action" {
		t.Fatalf("query-error fallback = %#v", result)
	}
	queryBefore := len(embeddings.callsFor("query"))
	result = toMap(service.toolAstDocs(context.Background(), map[string]any{"query": "alpha.alias"}, tc))
	matches = catalogTestMatches(result)
	if result["vectorSearchUsed"] != true || len(matches) != 1 || matches[0].Name != "alpha.action" {
		t.Fatalf("exact with ready vectors = %#v", result)
	}
	if len(embeddings.callsFor("query")) != queryBefore {
		t.Fatalf("exact lookup embedded query = %d", len(embeddings.callsFor("query")))
	}

	// A thrown embedding failure is caught, logged and leaves fallback working.
	panicEmbeddings := &catalogTestEmbeddings{}
	panicEmbeddings.setPanicDocs(true)
	panicCache := newCatalogTestCache()
	panicLogger := &catalogTestLogger{}
	panicService := newCatalogTestService(entries, panicEmbeddings, panicCache, clock, panicLogger)
	if panicService.catalog.EnsureVectors(context.Background()) {
		t.Fatal("panicking warm-up should fail")
	}
	if _, _, _, sets := panicCache.snapshot(); sets != 0 {
		t.Fatalf("panicking build wrote cache %d times", sets)
	}
	foundThrow := false
	for _, entry := range panicLogger.snapshot() {
		if entry.message == "AST catalog embedding threw; falling back to keyword search" && entry.fields["error"] == "fixture document embedding panic" {
			foundThrow = true
		}
	}
	if !foundThrow {
		t.Fatalf("panic logs = %#v", panicLogger.snapshot())
	}
	result = toMap(panicService.toolAstDocs(context.Background(), map[string]any{"query": "alpha"}, tc))
	matches = catalogTestMatches(result)
	if result["vectorSearchUsed"] != false || len(matches) != 1 || matches[0].Name != "alpha.action" {
		t.Fatalf("panic fallback = %#v", result)
	}
}

type catalogTestRedisClient struct {
	redis.UniversalClient
	cache *catalogTestCache
}

func (c *catalogTestRedisClient) Get(ctx context.Context, key string) *redis.StringCmd {
	if ctx == nil {
		ctx = context.Background()
	}
	cmd := redis.NewStringCmd(ctx)
	value, found, err := c.cache.Get(ctx, key)
	if err != nil {
		cmd.SetErr(err)
		return cmd
	}
	if !found {
		cmd.SetErr(redis.Nil)
		return cmd
	}
	cmd.SetVal(value)
	return cmd
}

func (c *catalogTestRedisClient) Set(ctx context.Context, key string, value any, expiration time.Duration) *redis.StatusCmd {
	if ctx == nil {
		ctx = context.Background()
	}
	cmd := redis.NewStatusCmd(ctx)
	text, _ := value.(string)
	if err := c.cache.Set(ctx, key, text, expiration); err != nil {
		cmd.SetErr(err)
		return cmd
	}
	cmd.SetVal("OK")
	return cmd
}

type catalogTestCacheProvider struct {
	mu      sync.Mutex
	client  redis.UniversalClient
	callers []string
}

func (p *catalogTestCacheProvider) Client(_ context.Context, caller string) (redis.UniversalClient, error) {
	p.mu.Lock()
	p.callers = append(p.callers, caller)
	p.mu.Unlock()
	return p.client, nil
}

func (p *catalogTestCacheProvider) recorded() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]string, len(p.callers))
	copy(out, p.callers)
	return out
}

func TestCatalogVectorCacheUsesAstCatalogCaller(t *testing.T) {
	entries := catalogTestEntries()
	cache := newCatalogTestCache()
	client := &catalogTestRedisClient{cache: cache}
	provider := &catalogTestCacheProvider{client: client}
	env := &platform.Env{Vars: platform.MapVars{}, Cache: provider}
	embeddings := &catalogTestEmbeddings{}
	clock := newCatalogTestClock(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC))
	logger := &catalogTestLogger{}
	deps := &Deps{
		Vars:       platform.MapVars{},
		Log:        logger,
		Clock:      clock,
		Cache:      &redisCache{env: env, caller: "Messages"},
		Embeddings: embeddings,
	}
	service := NewServiceWithDeps(deps, ServiceOptions{CatalogEntries: entries})
	service.catalog.bindDeps(deps)
	if !service.catalog.EnsureVectors(context.Background()) {
		t.Fatal("shared cache warm-up failed")
	}
	callers := provider.recorded()
	if len(callers) == 0 {
		t.Fatal("shared cache client was not used")
	}
	for _, caller := range callers {
		if caller != "ast-catalog" {
			t.Fatalf("cache caller = %q, want ast-catalog", caller)
		}
	}
	if _, _, _, sets := cache.snapshot(); sets != 1 {
		t.Fatalf("shared cache sets = %d, want 1", sets)
	}
}
