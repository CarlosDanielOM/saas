package commandai

import (
	"context"
	"regexp"
	"sort"
	"strings"
	"sync"

	"dimacron/internal/ast"
)

// CatalogEntry mirrors AstCatalogEntry in utils/ai/ast_catalog/types.ts.
type CatalogEntry struct {
	Name          string   `json:"name"`
	Description   string   `json:"description"`
	Syntax        string   `json:"syntax"`
	Category      string   `json:"category"`
	Examples      []string `json:"examples"`
	Aliases       []string `json:"aliases"`
	LegacyAliases []string `json:"legacyAliases,omitempty"`
	MinUserLevel  int      `json:"minUserLevel"`
	Keywords      []string `json:"keywords"`
	Destructive   bool     `json:"destructive"`
	Deprecated    string   `json:"deprecated,omitempty"`
	PlanTier      string   `json:"planTier,omitempty"`
	Surfaces      []string `json:"surfaces"`
}

// CatalogIndex is the generated AST command catalog, name index and lazily
// built embedding index (utils/ai/ast_catalog/index.ts). Vector state can be
// shared per Env across command service instances; standalone indexes keep
// their own state.
type CatalogIndex struct {
	Entries []CatalogEntry
	byName  map[string]int
	key     string

	stateMu sync.RWMutex
	state   *catalogVectorState
}

func trimmedStrings(values []string) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		trimmed := jsTrim(value)
		if trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func lowerTrimmedStrings(values []string) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		trimmed := strings.ToLower(jsTrim(value))
		if trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func containsStringValue(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

// BuildCatalog mirrors buildCatalogFromRegistry from build_catalog.ts.
func BuildCatalog(registered []ast.RegisteredFunction) *CatalogIndex {
	entries := make([]CatalogEntry, 0, len(registered))
	canonical := make(map[string]int)
	for _, item := range registered {
		meta := item.Meta
		if meta.AliasOf != "" {
			continue
		}
		minLevel := meta.MinUserLevel
		if minLevel <= 0 {
			minLevel = 1
		}
		surfaces := append([]string(nil), meta.Surfaces...)
		if len(surfaces) == 0 {
			surfaces = []string{"action", "authoring"}
		}
		entry := CatalogEntry{
			Name:         item.Name,
			Description:  jsTrim(meta.Description),
			Syntax:       jsTrim(meta.Syntax),
			Category:     jsTrim(meta.Category),
			Examples:     trimmedStrings(meta.Examples),
			Aliases:      []string{},
			MinUserLevel: minLevel,
			Keywords:     lowerTrimmedStrings(meta.Keywords),
			Destructive:  meta.Destructive,
			Surfaces:     surfaces,
		}
		if entry.Aliases == nil {
			entry.Aliases = []string{}
		}
		if meta.Deprecated != "" {
			entry.Deprecated = meta.Deprecated
		}
		if meta.PlanTier != "" {
			entry.PlanTier = string(meta.PlanTier)
		}
		canonical[item.Name] = len(entries)
		entries = append(entries, entry)
	}
	for _, item := range registered {
		meta := item.Meta
		if meta.AliasOf == "" {
			continue
		}
		index, ok := canonical[meta.AliasOf]
		if !ok {
			continue
		}
		entry := &entries[index]
		if meta.Legacy {
			if !containsStringValue(entry.LegacyAliases, item.Name) {
				entry.LegacyAliases = append(entry.LegacyAliases, item.Name)
			}
		} else if !containsStringValue(entry.Aliases, item.Name) {
			entry.Aliases = append(entry.Aliases, item.Name)
		}
	}
	byName := make(map[string]int)
	for index := range entries {
		entry := &entries[index]
		byName[strings.ToLower(entry.Name)] = index
		for _, alias := range entry.Aliases {
			byName[strings.ToLower(alias)] = index
		}
		for _, alias := range entry.LegacyAliases {
			byName[strings.ToLower(alias)] = index
		}
	}
	texts := make([]string, len(entries))
	for index := range entries {
		texts[index] = buildEntryEmbeddingText(entries[index])
	}
	return &CatalogIndex{
		Entries: entries,
		byName:  byName,
		key:     "commandai:" + catalogVectorCacheKey(texts),
		state:   &catalogVectorState{},
	}
}

// buildEntryEmbeddingText mirrors buildEntryEmbeddingText in build_catalog.ts.
// Keep stable: the runtime index and any future re-embedding must produce the
// same documents.
func buildEntryEmbeddingText(entry CatalogEntry) string {
	parts := []string{entry.Name}
	if len(entry.Aliases) > 0 {
		parts = append(parts, "Also known as: "+strings.Join(entry.Aliases, ", "))
	}
	parts = append(parts, entry.Description)
	parts = append(parts, "Syntax: "+entry.Syntax)
	if len(entry.Keywords) > 0 {
		parts = append(parts, "Keywords: "+strings.Join(entry.Keywords, ", "))
	}
	return strings.Join(parts, ". ")
}

func normalizeCatalogLookup(raw string) string {
	text := strings.ToLower(jsTrim(raw))
	if strings.HasPrefix(text, "$(") && strings.HasSuffix(text, ")") {
		text = jsTrim(text[2 : len(text)-1])
	}
	fields := strings.FieldsFunc(text, func(r rune) bool {
		return r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == '\f' || r == '\v' || r == '\ufeff'
	})
	if len(fields) == 0 {
		return ""
	}
	return fields[0]
}

// Find mirrors findAstCatalogEntry: exact lookup by canonical name or alias.
func (c *CatalogIndex) Find(name string) *CatalogEntry {
	if c == nil {
		return nil
	}
	index, ok := c.byName[normalizeCatalogLookup(name)]
	if !ok {
		return nil
	}
	entry := c.Entries[index]
	return &entry
}

func keywordHits(entry CatalogEntry, query string) int {
	hits := 0
	for _, keyword := range entry.Keywords {
		if keyword == "" {
			continue
		}
		pattern, err := regexp.Compile(`(?i)\b` + regexp.QuoteMeta(keyword) + `\b`)
		if err != nil {
			continue
		}
		if pattern.MatchString(query) {
			hits++
		}
	}
	return hits
}

func containsEntryCandidate(candidates []int, index int) bool {
	for _, candidate := range candidates {
		if candidate == index {
			return true
		}
	}
	return false
}

// Search mirrors searchAstCatalog using the current vector index snapshot.
// Without a configured runtime or before warm-up completes it degrades to
// exact name, name containment and keyword search.
func (c *CatalogIndex) Search(rawQuery, surface string, maxUserLevel, limit int) ([]CatalogEntry, bool) {
	return c.SearchContext(context.Background(), rawQuery, surface, maxUserLevel, limit)
}

// SearchContext is Search with a request context for the query embedding.
func (c *CatalogIndex) SearchContext(ctx context.Context, rawQuery, surface string, maxUserLevel, limit int) ([]CatalogEntry, bool) {
	return c.searchWithVectors(ctx, rawQuery, surface, maxUserLevel, limit, c.vectorsSnapshot())
}

func (c *CatalogIndex) searchWithVectors(ctx context.Context, rawQuery, surface string, maxUserLevel, limit int, vectors [][]float32) ([]CatalogEntry, bool) {
	if c == nil {
		return []CatalogEntry{}, false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if surface == "" {
		surface = "action"
	}
	if maxUserLevel == 0 {
		maxUserLevel = 1
	}
	if limit < 1 {
		limit = 1
	}
	if limit > 10 {
		limit = 10
	}
	query := strings.ToLower(jsTrim(rawQuery))
	if query == "" {
		return []CatalogEntry{}, false
	}
	candidates := make([]int, 0)
	for index := range c.Entries {
		entry := c.Entries[index]
		if !containsStringValue(entry.Surfaces, surface) || entry.MinUserLevel > maxUserLevel {
			continue
		}
		candidates = append(candidates, index)
	}
	if exactIndex, ok := c.byName[normalizeCatalogLookup(rawQuery)]; ok && containsEntryCandidate(candidates, exactIndex) {
		return []CatalogEntry{c.Entries[exactIndex]}, vectors != nil
	}
	vectorsReady := vectors != nil && len(vectors) == len(c.Entries)
	var queryVector []float32
	if vectorsReady {
		if embeddings := c.embeddingsSnapshot(); embeddings != nil {
			embedding := embeddings.GenerateEmbedding(ctx, rawQuery, astCatalogModel, "query")
			if !embedding.Error && len(embedding.Embedding) > 0 {
				queryVector = float32Vector(embedding.Embedding)
			}
		}
	}
	type scoredEntry struct {
		index int
		score float64
		name  string
	}
	scored := make([]scoredEntry, 0, len(candidates))
	for _, index := range candidates {
		entry := c.Entries[index]
		name := strings.ToLower(entry.Name)
		score := 0.0
		if name == query {
			score += 100
		} else {
			for _, alias := range entry.Aliases {
				if strings.ToLower(alias) == query {
					score += 100
					break
				}
			}
		}
		if len([]rune(query)) >= 4 && strings.Contains(query, name) {
			score += 10
		}
		hits := keywordHits(entry, query)
		if hits > 4 {
			hits = 4
		}
		score += float64(hits * 2)
		if queryVector != nil && vectorsReady && index < len(vectors) && vectors[index] != nil {
			score += cosineFloat32(queryVector, vectors[index])
		}
		if score > 0 {
			scored = append(scored, scoredEntry{index: index, score: score, name: entry.Name})
		}
	}
	sort.SliceStable(scored, func(i, j int) bool {
		if scored[i].score != scored[j].score {
			return scored[i].score > scored[j].score
		}
		return scored[i].name < scored[j].name
	})
	if len(scored) > limit {
		scored = scored[:limit]
	}
	matches := make([]CatalogEntry, 0, len(scored))
	for _, item := range scored {
		matches = append(matches, c.Entries[item.index])
	}
	return matches, queryVector != nil
}
