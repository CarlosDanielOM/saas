package commandai

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"dimacron/internal/integrations/growth"
	"dimacron/internal/memory"
	"dimacron/internal/platform"
)

type lifecycleBlockingEmbeddings struct {
	started chan struct{}
	once    sync.Once
	mu      sync.Mutex
	docs    int
	queries int
}

func newLifecycleBlockingEmbeddings() *lifecycleBlockingEmbeddings {
	return &lifecycleBlockingEmbeddings{started: make(chan struct{})}
}

func (f *lifecycleBlockingEmbeddings) GenerateEmbedding(ctx context.Context, _ string, model, kind string) memory.EmbeddingResult {
	f.mu.Lock()
	if kind == "document" {
		f.docs++
	} else {
		f.queries++
	}
	f.mu.Unlock()
	if kind == "document" {
		f.once.Do(func() { close(f.started) })
		if ctx != nil {
			<-ctx.Done()
		}
		return memory.EmbeddingResult{Error: true, Message: "fixture warm-up canceled"}
	}
	return memory.EmbeddingResult{Embedding: []float64{1}, Model: model}
}

func (f *lifecycleBlockingEmbeddings) documentCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.docs
}

type lifecycleTestCache struct {
	mu    sync.Mutex
	inner *fakeCache
}

func newLifecycleTestCache() *lifecycleTestCache {
	return &lifecycleTestCache{inner: newFakeCache()}
}

func (c *lifecycleTestCache) Get(ctx context.Context, key string) (string, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.inner.Get(ctx, key)
}

func (c *lifecycleTestCache) Set(ctx context.Context, key, value string, ttl time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.inner.Set(ctx, key, value, ttl)
}

func (c *lifecycleTestCache) Exists(ctx context.Context, key string) (int64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.inner.Exists(ctx, key)
}

func (c *lifecycleTestCache) Del(ctx context.Context, key string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.inner.Del(ctx, key)
}

func (c *lifecycleTestCache) HIncrBy(ctx context.Context, key, field string, incr int64) (int64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.inner.HIncrBy(ctx, key, field, incr)
}

func (c *lifecycleTestCache) Expire(ctx context.Context, key string, ttl time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.inner.Expire(ctx, key, ttl)
}

func (c *lifecycleTestCache) LRange(ctx context.Context, key string, start, stop int64) ([]string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.inner.LRange(ctx, key, start, stop)
}

type lifecycleTestPolar struct {
	mu        sync.Mutex
	usages    []platform.AIUsage
	ctxErrs   []error
	started   chan struct{}
	startOnce sync.Once
	release   <-chan struct{}
}

func newLifecycleTestPolar() *lifecycleTestPolar {
	return &lifecycleTestPolar{started: make(chan struct{})}
}

func (p *lifecycleTestPolar) SendAIUsage(ctx context.Context, usage platform.AIUsage) (platform.Delivery, error) {
	p.startOnce.Do(func() { close(p.started) })
	if p.release != nil {
		<-p.release
	}
	p.mu.Lock()
	p.usages = append(p.usages, usage)
	p.ctxErrs = append(p.ctxErrs, ctx.Err())
	p.mu.Unlock()
	return platform.Delivery{Recorded: true}, nil
}

func (p *lifecycleTestPolar) snapshot() ([]platform.AIUsage, []error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	usages := append([]platform.AIUsage(nil), p.usages...)
	errs := append([]error(nil), p.ctxErrs...)
	return usages, errs
}

type lifecycleTestGrowth struct {
	mu         sync.Mutex
	milestones []growth.Milestone
	channels   []string
	started    chan struct{}
	startOnce  sync.Once
	release    <-chan struct{}
}

func newLifecycleTestGrowth() *lifecycleTestGrowth {
	return &lifecycleTestGrowth{started: make(chan struct{})}
}

func (g *lifecycleTestGrowth) RecordChannel(ctx context.Context, channel string, milestone growth.Milestone, _ string) {
	g.startOnce.Do(func() { close(g.started) })
	if g.release != nil {
		<-g.release
	}
	_ = ctx
	g.mu.Lock()
	g.channels = append(g.channels, channel)
	g.milestones = append(g.milestones, milestone)
	g.mu.Unlock()
}

func (g *lifecycleTestGrowth) snapshot() []growth.Milestone {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]growth.Milestone(nil), g.milestones...)
}

func TestCatalogVectorsSharedPerEnvFailureThrottleIsolationAndShutdown(t *testing.T) {
	entries := catalogTestEntries()
	env := &platform.Env{Vars: platform.MapVars{}}
	embeddings := &catalogTestEmbeddings{}
	embeddings.setDocErr(true)
	cache := newCatalogTestCache()
	clock := newCatalogTestClock(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC))
	logger := &catalogTestLogger{}
	makeDeps := func(target *platform.Env) *Deps {
		return &Deps{
			Vars:       platform.MapVars{},
			Log:        logger,
			Clock:      clock,
			Cache:      cache,
			Embeddings: embeddings,
			env:        target,
		}
	}
	first := NewServiceWithDeps(makeDeps(env), ServiceOptions{CatalogEntries: entries})
	second := NewServiceWithDeps(makeDeps(env), ServiceOptions{CatalogEntries: entries})

	if first.catalog.EnsureVectors(context.Background()) {
		t.Fatal("first warm-up should fail while document embeddings fail")
	}
	if got := len(embeddings.callsFor("document")); got != 1 {
		t.Fatalf("first failed document calls = %d, want 1", got)
	}
	if second.catalog.EnsureVectors(context.Background()) {
		t.Fatal("second service ignored the shared failure throttle")
	}
	if got := len(embeddings.callsFor("document")); got != 1 {
		t.Fatalf("shared failure retried too early: calls=%d", got)
	}
	clock.advance(29 * time.Second)
	if second.catalog.EnsureVectors(context.Background()) {
		t.Fatal("shared failure throttle expired before 30 seconds")
	}
	clock.advance(2 * time.Second)
	embeddings.setDocErr(false)
	if !first.catalog.EnsureVectors(context.Background()) {
		t.Fatal("retry after shared throttle interval failed")
	}
	if !second.catalog.EnsureVectors(context.Background()) {
		t.Fatal("second service did not reuse shared vectors")
	}
	if got := len(embeddings.callsFor("document")); got != len(first.catalog.Entries)+1 {
		t.Fatalf("shared document calls = %d, want %d", got, len(first.catalog.Entries)+1)
	}
	matches, vectorUsed := second.catalog.SearchContext(context.Background(), "intención semántica", "action", 7, 3)
	if !vectorUsed || len(matches) == 0 || matches[0].Name != "alpha.action" {
		t.Fatalf("shared vector search = %#v vector=%v", matches, vectorUsed)
	}

	// A different environment keeps its own provider state and vectors.
	otherEnv := &platform.Env{Vars: platform.MapVars{}}
	otherEmbeddings := &catalogTestEmbeddings{}
	otherDeps := &Deps{
		Vars:       platform.MapVars{},
		Log:        logger,
		Clock:      clock,
		Cache:      newCatalogTestCache(),
		Embeddings: otherEmbeddings,
		env:        otherEnv,
	}
	other := NewServiceWithDeps(otherDeps, ServiceOptions{CatalogEntries: entries})
	if other.catalog.vectorsSnapshot() != nil {
		t.Fatal("new environment inherited another environment's vectors")
	}
	if !other.catalog.EnsureVectors(context.Background()) {
		t.Fatal("second environment warm-up failed")
	}
	if got := len(otherEmbeddings.callsFor("document")); got != len(other.catalog.Entries) {
		t.Fatalf("second environment document calls = %d, want %d", got, len(other.catalog.Entries))
	}

	// Lazy warm-up is tracked by the env and canceled/joined by Close.
	shutdownEnv := &platform.Env{Vars: platform.MapVars{}}
	blocking := newLifecycleBlockingEmbeddings()
	shutdownDeps := &Deps{
		Vars:       platform.MapVars{},
		Log:        logger,
		Clock:      clock,
		Cache:      newCatalogTestCache(),
		Embeddings: blocking,
		env:        shutdownEnv,
	}
	shutdownService := NewServiceWithDeps(shutdownDeps, ServiceOptions{CatalogEntries: entries})
	tc := ToolContext{Tags: ChatMessageTags{UserLevel: 7}}
	result := toMap(shutdownService.toolAstDocs(context.Background(), map[string]any{"query": "alpha"}, tc))
	if result["vectorSearchUsed"] != false {
		t.Fatalf("pre-warmup search used vectors: %#v", result)
	}
	select {
	case <-blocking.started:
	case <-time.After(2 * time.Second):
		t.Fatal("lazy warm-up did not start")
	}
	closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := shutdownEnv.Close(closeCtx); err != nil {
		t.Fatalf("Env.Close warm-up join error = %v", err)
	}
	afterDeps := &Deps{
		Vars:       platform.MapVars{},
		Log:        logger,
		Clock:      clock,
		Cache:      newCatalogTestCache(),
		Embeddings: blocking,
		env:        shutdownEnv,
	}
	after := NewServiceWithDeps(afterDeps, ServiceOptions{CatalogEntries: entries})
	_ = after.toolAstDocs(context.Background(), map[string]any{"query": "alpha"}, tc)
	if got := blocking.documentCalls(); got != 1 {
		t.Fatalf("closed env started another warm-up: document calls=%d", got)
	}
}

func TestChatBillingAndGrowthRunOffResponseAndDrainOnClose(t *testing.T) {
	h := newTestHarness()
	env := &platform.Env{Vars: platform.MapVars{}}
	polar := newLifecycleTestPolar()
	polarRelease := make(chan struct{})
	polar.release = polarRelease
	growthRecorder := newLifecycleTestGrowth()
	growthRelease := make(chan struct{})
	growthRecorder.release = growthRelease
	h.deps.Cache = newLifecycleTestCache()
	h.deps.Polar = polar
	h.deps.Growth = growthRecorder
	h.deps.env = env
	h.doer.responses = []fakeDoerResponse{{
		status: 200,
		body: h.providerJSON("Hola ñ😀", map[string]any{
			"prompt_tokens":     10,
			"completion_tokens": 5,
			"total_tokens":      15,
			"cost_details": map[string]any{
				"upstream_inference_prompt_cost":      0.01,
				"upstream_inference_completions_cost": 0.02,
			},
		}),
	}}
	service := h.service()
	response := service.ExecuteAICommand(context.Background(), h.streamer(), UserContext{Username: "Viewer", UserLevel: 5}, "hola", "ast_parser", ExecuteOptions{})
	if response.Error || response.Message != "Hola ñ😀" {
		t.Fatalf("response = %+v", response)
	}
	select {
	case <-polar.started:
	case <-time.After(2 * time.Second):
		t.Fatal("billing work did not start")
	}
	select {
	case <-growthRecorder.started:
	case <-time.After(2 * time.Second):
		t.Fatal("growth work did not start")
	}
	close(polarRelease)
	close(growthRelease)
	closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := env.Close(closeCtx); err != nil {
		t.Fatalf("Env.Close drain error = %v", err)
	}
	usages, ctxErrs := polar.snapshot()
	if len(usages) != 1 || len(ctxErrs) != 1 || ctxErrs[0] != nil {
		t.Fatalf("billing usages=%d ctxErrs=%#v", len(usages), ctxErrs)
	}
	if usages[0].CustomerID != "cust1" || usages[0].ChannelID != "ch1" || usages[0].Mode != "batch" {
		t.Fatalf("billing usage = %#v", usages[0])
	}
	milestones := growthRecorder.snapshot()
	if len(milestones) != 4 {
		t.Fatalf("growth milestones = %#v", milestones)
	}
	counts := map[string]int{}
	for _, milestone := range milestones {
		if milestone.Type == "module_used" {
			counts["used"]++
		} else if milestone.Type == "module_metric" {
			counts[milestone.Metric]++
		}
	}
	if counts["requests"] != 1 || counts["used"] != 1 || counts["tokens"] != 1 || counts["credits"] != 1 {
		t.Fatalf("growth milestone counts = %#v milestones=%#v", counts, milestones)
	}
}

func TestChatBillingQueueAttemptSurvivesRequestCancellation(t *testing.T) {
	h := newTestHarness()
	env := &platform.Env{Vars: platform.MapVars{}}
	polar := newLifecycleTestPolar()
	growthRecorder := newLifecycleTestGrowth()
	h.deps.Cache = newLifecycleTestCache()
	h.deps.Polar = polar
	h.deps.Growth = growthRecorder
	h.deps.env = env
	ctx, cancel := context.WithCancel(context.Background())
	h.deps.HTTP = platform.DoerFunc(func(request *http.Request) (*http.Response, error) {
		response, err := h.doer.Do(request)
		cancel()
		return response, err
	})
	h.doer.responses = []fakeDoerResponse{{
		status: 200,
		body: h.providerJSON("ok", map[string]any{
			"prompt_tokens":     2,
			"completion_tokens": 3,
			"total_tokens":      5,
			"cost_details": map[string]any{
				"upstream_inference_prompt_cost":      0.01,
				"upstream_inference_completions_cost": 0.02,
			},
		}),
	}}
	service := h.service()
	response := service.ExecuteAICommand(ctx, h.streamer(), UserContext{Username: "Viewer", UserLevel: 1}, "hi", "ast_parser", ExecuteOptions{})
	if response.Error || response.Message != "ok" {
		t.Fatalf("response = %+v", response)
	}
	closeCtx, closeCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer closeCancel()
	if err := env.Close(closeCtx); err != nil {
		t.Fatalf("Env.Close drain error = %v", err)
	}
	usages, ctxErrs := polar.snapshot()
	if len(usages) != 1 || len(ctxErrs) != 1 {
		t.Fatalf("canceled request usages=%d ctxErrs=%#v", len(usages), ctxErrs)
	}
	if ctxErrs[0] != nil {
		t.Fatalf("billing queue write inherited request cancellation: %v", ctxErrs[0])
	}
	if got := len(growthRecorder.snapshot()); got != 4 {
		t.Fatalf("growth milestones = %d, want 4", got)
	}
}

func TestBillingAndGrowthStillAttemptOnceWhenLifecycleClosed(t *testing.T) {
	env := &platform.Env{}
	if err := env.Close(context.Background()); err != nil {
		t.Fatalf("close env: %v", err)
	}
	h := newTestHarness()
	h.deps.Cache = newLifecycleTestCache()
	h.deps.env = env
	usageData := map[string]any{
		"prompt_tokens":     float64(2),
		"completion_tokens": float64(3),
		"total_tokens":      float64(5),
		"cost_details": map[string]any{
			"upstream_inference_prompt_cost":      0.01,
			"upstream_inference_completions_cost": 0.02,
		},
	}
	if err := trackUsage(context.Background(), h.deps, "ch1", h.streamer(), usageData, ModelFree, "harness_end", "req1", "sess1", nil, newAiGrowthTally()); err != nil {
		t.Fatalf("trackUsage error = %v", err)
	}
	if len(h.polar.usages) != 1 {
		t.Fatalf("closed lifecycle billing usages = %d, want 1", len(h.polar.usages))
	}
	recordAiAnswered(context.Background(), h.deps, "ch1", "req1", newAiGrowthTally())
	if len(h.growth.milestones) != 1 || h.growth.milestones[0].Type != "module_used" {
		t.Fatalf("closed lifecycle growth milestones = %#v", h.growth.milestones)
	}
}
