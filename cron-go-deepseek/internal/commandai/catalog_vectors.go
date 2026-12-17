package commandai

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"math"
	"sync"
	"time"

	"dimacron/internal/memory"
	"dimacron/internal/platform"
	"dimacron/internal/wire"
)

// Constants from utils/ai/ast_catalog/build_catalog.ts and index.ts.
const (
	astCatalogModel             = "lfm2.5-embedding-350m"
	astCatalogDim               = 1024
	astCatalogBatchSize         = 32
	astCatalogRetryInterval     = 30 * time.Second
	astCatalogVectorCacheTTL    = 30 * 24 * time.Hour
	astCatalogVectorCachePrefix = "ast_catalog:vectors:v1:"
)

type catalogVectorCache interface {
	Get(ctx context.Context, key string) (string, bool, error)
	Set(ctx context.Context, key, value string, ttl time.Duration) error
}

// batchEmbeddingProvider is implemented by the shared embeddings transport.
// Simpler single-vector fakes keep using EmbeddingProvider's sequential
// one-text fallback below.
type batchEmbeddingProvider interface {
	GenerateEmbeddings(ctx context.Context, texts []string, model, kind string) memory.BatchEmbeddingResult
}

type catalogRuntime struct {
	embeddings EmbeddingProvider
	cache      catalogVectorCache
	clock      platform.Clock
	deps       *Deps
	env        *platform.Env
}

type catalogBuild struct {
	done chan struct{}
	ok   bool
}

type catalogVectorState struct {
	mu                sync.Mutex
	runtime           catalogRuntime
	vectors           [][]float32
	build             *catalogBuild
	lastFailedAttempt time.Time
}

func (rt catalogRuntime) configured() bool {
	return rt.embeddings != nil || rt.cache != nil
}

func (rt catalogRuntime) now() time.Time {
	if rt.clock != nil {
		return rt.clock.Now()
	}
	return time.Now()
}

func (rt catalogRuntime) logDebug(message string) {
	if rt.deps == nil {
		return
	}
	rt.deps.debug(context.Background(), "astCatalog.ensureVectors", message, map[string]any{
		"function": "astCatalog.ensureVectors",
		"message":  message,
	}, platform.LogDestinationConsole, "")
}

func (rt catalogRuntime) logError(message, errText string) {
	if rt.deps == nil {
		return
	}
	fields := map[string]any{
		"function": "astCatalog.ensureVectors",
		"message":  message,
	}
	if errText != "" {
		fields["error"] = errText
	}
	rt.deps.logError(context.Background(), "astCatalog.ensureVectors", message, fields, platform.LogDestinationConsole, "")
}

func catalogRuntimeFromDeps(deps *Deps) catalogRuntime {
	if deps == nil {
		return catalogRuntime{}
	}
	var cache catalogVectorCache
	if deps.Cache != nil {
		if shared, ok := deps.Cache.(*redisCache); ok {
			if shared != nil && shared.env != nil {
				// The catalog uses its own shared cache client caller name.
				cache = &redisCache{env: shared.env, caller: "ast-catalog"}
			}
		} else {
			cache = deps.Cache
		}
	}
	return catalogRuntime{
		embeddings: deps.Embeddings,
		cache:      cache,
		clock:      deps.rawClock(),
		deps:       deps,
		env:        deps.env,
	}
}

func (c *CatalogIndex) vectorState() *catalogVectorState {
	if c == nil {
		return nil
	}
	c.stateMu.RLock()
	state := c.state
	c.stateMu.RUnlock()
	if state != nil {
		return state
	}
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	if c.state == nil {
		c.state = &catalogVectorState{}
	}
	return c.state
}

func (c *CatalogIndex) bindDeps(deps *Deps) {
	if c == nil {
		return
	}
	runtime := catalogRuntimeFromDeps(deps)
	state := c.vectorState()
	if deps != nil && deps.env != nil && c.key != "" {
		shared := deps.env.AIShared(c.key, func() any { return &catalogVectorState{} })
		if value, ok := shared.(*catalogVectorState); ok && value != nil {
			state = value
			c.stateMu.Lock()
			c.state = value
			c.stateMu.Unlock()
		}
	}
	state.mu.Lock()
	state.runtime = runtime
	state.mu.Unlock()
}

func (c *CatalogIndex) vectorsSnapshot() [][]float32 {
	state := c.vectorState()
	if state == nil {
		return nil
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	return state.vectors
}

func (c *CatalogIndex) embeddingsSnapshot() EmbeddingProvider {
	state := c.vectorState()
	if state == nil {
		return nil
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	return state.runtime.embeddings
}

func vectorsReadyLocked(state *catalogVectorState, entryCount int) bool {
	return state.vectors != nil && len(state.vectors) == entryCount
}

func throttledLocked(state *catalogVectorState, rt catalogRuntime) bool {
	if state.lastFailedAttempt.IsZero() {
		return false
	}
	return rt.now().Sub(state.lastFailedAttempt) < astCatalogRetryInterval
}

func beginBuildLocked(state *catalogVectorState) *catalogBuild {
	build := &catalogBuild{done: make(chan struct{})}
	state.build = build
	return build
}

// EnsureVectors builds the in-memory vector index lazily. It never panics;
// false means only keyword matching is available. Failed attempts are retried
// at most once per 30 seconds (utils/ai/ast_catalog/index.ts).
func (c *CatalogIndex) EnsureVectors(ctx context.Context) bool {
	if c == nil {
		return false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	state := c.vectorState()
	state.mu.Lock()
	if vectorsReadyLocked(state, len(c.Entries)) {
		state.mu.Unlock()
		return true
	}
	if state.build != nil {
		build := state.build
		state.mu.Unlock()
		select {
		case <-build.done:
			return build.ok
		case <-ctx.Done():
			return false
		}
	}
	rt := state.runtime
	if !rt.configured() || throttledLocked(state, rt) {
		state.mu.Unlock()
		return false
	}
	build := beginBuildLocked(state)
	state.mu.Unlock()
	return c.runBuild(ctx, state, rt, build)
}

// startWarmup launches at most one background build. When the index is not
// ready yet the current search proceeds with keyword matching.
func (c *CatalogIndex) startWarmup(ctx context.Context) {
	if c == nil {
		return
	}
	state := c.vectorState()
	state.mu.Lock()
	rt := state.runtime
	if !rt.configured() || vectorsReadyLocked(state, len(c.Entries)) || state.build != nil || throttledLocked(state, rt) {
		state.mu.Unlock()
		return
	}
	build := beginBuildLocked(state)
	state.mu.Unlock()

	run := func(runCtx context.Context) {
		if runCtx == nil {
			runCtx = context.Background()
		}
		_ = c.runBuild(runCtx, state, rt, build)
	}
	if rt.env != nil {
		if rt.env.StartAIBackground(run) {
			return
		}
		// Closed or bounded lifecycle: release waiters instead of spawning
		// untracked work and throttle retries until the environment recovers.
		c.abortBuild(state, rt, build, true)
		return
	}
	if ctx == nil {
		ctx = context.Background()
	} else {
		ctx = context.WithoutCancel(ctx)
	}
	go run(ctx)
}

func (c *CatalogIndex) abortBuild(state *catalogVectorState, rt catalogRuntime, build *catalogBuild, throttle bool) {
	state.mu.Lock()
	if state.build == build {
		state.build = nil
	}
	if throttle {
		state.lastFailedAttempt = rt.now()
	}
	build.ok = false
	state.mu.Unlock()
	close(build.done)
}

func (c *CatalogIndex) runBuild(ctx context.Context, state *catalogVectorState, rt catalogRuntime, build *catalogBuild) (ok bool) {
	released := false
	release := func() {
		if released {
			return
		}
		released = true
		close(build.done)
	}
	defer func() {
		if recovered := recover(); recovered != nil {
			state.mu.Lock()
			state.lastFailedAttempt = rt.now()
			build.ok = false
			if state.build == build {
				state.build = nil
			}
			state.mu.Unlock()
			release()
			rt.logError("AST catalog embedding threw; falling back to keyword search", fmt.Sprint(recovered))
			ok = false
		}
	}()
	built, builtOK := c.buildVectors(ctx, rt)
	state.mu.Lock()
	if builtOK {
		state.vectors = built
	} else {
		state.lastFailedAttempt = rt.now()
	}
	build.ok = builtOK
	if state.build == build {
		state.build = nil
	}
	state.mu.Unlock()
	if builtOK {
		rt.logDebug(fmt.Sprintf("AST catalog vector index ready (%d entries, dim %d)", len(c.Entries), astCatalogDim))
	} else {
		rt.logError("AST catalog embedding failed; falling back to keyword search", "")
	}
	release()
	return builtOK
}

func (c *CatalogIndex) buildVectors(ctx context.Context, rt catalogRuntime) ([][]float32, bool) {
	texts := make([]string, len(c.Entries))
	for index := range c.Entries {
		texts[index] = buildEntryEmbeddingText(c.Entries[index])
	}
	cacheKey := catalogVectorCacheKey(texts)
	if cached, ok := loadCachedVectors(ctx, rt.cache, cacheKey, len(c.Entries)); ok {
		return cached, true
	}
	if rt.embeddings == nil {
		return nil, false
	}
	collected, ok := embedCatalogEntryTexts(ctx, rt.embeddings, texts)
	if !ok || len(collected) != len(texts) {
		return nil, false
	}
	saveCachedVectors(ctx, rt.cache, cacheKey, collected, len(c.Entries))
	return collected, true
}

func embedCatalogEntryTexts(ctx context.Context, embeddings EmbeddingProvider, texts []string) ([][]float32, bool) {
	if ctx == nil {
		ctx = context.Background()
	}
	if batch, ok := embeddings.(batchEmbeddingProvider); ok {
		return embedCatalogEntryTextsBatch(ctx, batch, texts)
	}
	return embedCatalogEntryTextsSingle(ctx, embeddings, texts)
}

// embedCatalogEntryTextsBatch mirrors index.ts: sequential 32-entry windows,
// no concurrent fanout, and any failed or short batch fails the whole build.
func embedCatalogEntryTextsBatch(ctx context.Context, embeddings batchEmbeddingProvider, texts []string) ([][]float32, bool) {
	collected := make([][]float32, 0, len(texts))
	for start := 0; start < len(texts); start += astCatalogBatchSize {
		if ctx.Err() != nil {
			return nil, false
		}
		end := start + astCatalogBatchSize
		if end > len(texts) {
			end = len(texts)
		}
		batch := texts[start:end]
		result := embeddings.GenerateEmbeddings(ctx, batch, astCatalogModel, "document")
		if result.Error || len(result.Embeddings) != len(batch) {
			return nil, false
		}
		if ctx.Err() != nil {
			return nil, false
		}
		for _, embedding := range result.Embeddings {
			if len(embedding) == 0 {
				return nil, false
			}
			collected = append(collected, float32Vector(embedding))
		}
	}
	if len(collected) != len(texts) {
		return nil, false
	}
	return collected, true
}

func embedCatalogEntryTextsSingle(ctx context.Context, embeddings EmbeddingProvider, texts []string) ([][]float32, bool) {
	collected := make([][]float32, 0, len(texts))
	for _, text := range texts {
		if ctx.Err() != nil {
			return nil, false
		}
		result := embeddings.GenerateEmbedding(ctx, text, astCatalogModel, "document")
		if result.Error || len(result.Embedding) == 0 {
			return nil, false
		}
		if ctx.Err() != nil {
			return nil, false
		}
		collected = append(collected, float32Vector(result.Embedding))
	}
	if len(collected) != len(texts) {
		return nil, false
	}
	return collected, true
}

func catalogVectorCacheKey(texts []string) string {
	encoded, err := wire.MarshalJSON([]any{astCatalogModel, astCatalogDim, texts})
	if err != nil {
		encoded = []byte("[]")
	}
	digest := sha256.Sum256(encoded)
	return astCatalogVectorCachePrefix + hex.EncodeToString(digest[:])[:24]
}

func float32Vector(values []float64) []float32 {
	out := make([]float32, len(values))
	for index, value := range values {
		out[index] = float32(value)
	}
	return out
}

func cosineFloat32(a, b []float32) float64 {
	dot := 0.0
	for index := range a {
		if index >= len(b) {
			return math.NaN()
		}
		dot += float64(a[index]) * float64(b[index])
	}
	return dot
}

func loadCachedVectors(ctx context.Context, cache catalogVectorCache, key string, entryCount int) ([][]float32, bool) {
	if cache == nil {
		return nil, false
	}
	raw, found, err := cache.Get(ctx, key)
	if err != nil || !found || raw == "" {
		return nil, false
	}
	totalFloats := entryCount * astCatalogDim
	if totalFloats < 0 || totalFloats > (int(^uint(0)>>1))/4 {
		return nil, false
	}
	byteCount := totalFloats * 4
	if len(raw) != base64.StdEncoding.EncodedLen(byteCount) {
		return nil, false
	}
	bytes, decodeErr := base64.StdEncoding.DecodeString(raw)
	if decodeErr != nil || len(bytes) != byteCount {
		return nil, false
	}
	vectors := make([][]float32, entryCount)
	offset := 0
	for index := 0; index < entryCount; index++ {
		vector := make([]float32, astCatalogDim)
		for dim := 0; dim < astCatalogDim; dim++ {
			bits := binary.LittleEndian.Uint32(bytes[offset : offset+4])
			offset += 4
			vector[dim] = math.Float32frombits(bits)
		}
		vectors[index] = vector
	}
	return vectors, true
}

func saveCachedVectors(ctx context.Context, cache catalogVectorCache, key string, vectors [][]float32, entryCount int) {
	if cache == nil {
		return
	}
	totalFloats := entryCount * astCatalogDim
	if totalFloats < 0 || totalFloats > (int(^uint(0)>>1))/4 {
		return
	}
	bytes := make([]byte, totalFloats*4)
	for index := 0; index < entryCount && index < len(vectors); index++ {
		vector := vectors[index]
		limit := len(vector)
		if limit > astCatalogDim {
			limit = astCatalogDim
		}
		for dim := 0; dim < limit; dim++ {
			offset := (index*astCatalogDim + dim) * 4
			binary.LittleEndian.PutUint32(bytes[offset:offset+4], math.Float32bits(vector[dim]))
		}
	}
	_ = cache.Set(ctx, key, base64.StdEncoding.EncodeToString(bytes), astCatalogVectorCacheTTL)
}
