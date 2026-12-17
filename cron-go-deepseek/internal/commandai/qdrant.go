package commandai

import (
	"context"
	"math"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"dimacron/internal/memory"
	"dimacron/internal/platform"
)

const (
	RRFK               = 60
	SemanticCollection = "twitch_chat_logs"
	MemoryCollection   = "twitch_channel_memories"
	ExplicitMinScore   = 0.55
	PrimaryMinScore    = 0.75
	FallbackMinScore   = 0.69
)

func hasSearchableText(text string) bool {
	for _, r := range text {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			return true
		}
	}
	return false
}

func buildHybridSearches(params HybridSearchParams) []any {
	dense := map[string]any{
		"query":           params.Embedding,
		"filter":          params.Filter,
		"limit":           params.Limit,
		"score_threshold": params.MinScore,
		"with_payload":    true,
		"with_vector":     false,
	}
	text := jsTrim(params.Text)
	if !hasSearchableText(text) || len(params.TextFields) == 0 {
		return []any{dense}
	}
	keywordQuery := func(field string) map[string]any {
		return map[string]any{
			"query":  map[string]any{"text": text},
			"using":  field,
			"filter": params.Filter,
			"params": map[string]any{"idf": map[string]any{"corpus": params.IDFCorpus}},
			"limit":  params.Limit,
		}
	}
	searches := make([]any, 0, len(params.TextFields)+2)
	searches = append(searches, dense)
	prefetch := make([]any, 0, len(params.TextFields))
	for _, field := range params.TextFields {
		kw := keywordQuery(field)
		kw["with_payload"] = true
		kw["with_vector"] = false
		searches = append(searches, kw)
		prefetch = append(prefetch, keywordQuery(field))
	}
	rescored := map[string]any{
		"prefetch":        prefetch,
		"query":           params.Embedding,
		"filter":          params.Filter,
		"limit":           params.Limit * len(params.TextFields),
		"score_threshold": params.MinScore,
		"with_payload":    false,
		"with_vector":     false,
	}
	searches = append(searches, rescored)
	return searches
}

type hybridBuilder struct {
	id          string
	payload     map[string]any
	cosine      *float64
	denseRank   int
	keywordRank int
}

func mergeHybridResults(responses []HybridSearchResponse, textFieldCount int, minScore float64) HybridSearchResult {
	var densePoints []HybridPoint
	if len(responses) > 0 {
		densePoints = responses[0].Points
	}
	var keywordLists [][]HybridPoint
	if textFieldCount > 0 && len(responses) == textFieldCount+2 {
		keywordLists = make([][]HybridPoint, 0, textFieldCount)
		for index := 1; index < 1+textFieldCount; index++ {
			keywordLists = append(keywordLists, responses[index].Points)
		}
	}
	var rescoredPoints []HybridPoint
	if len(keywordLists) > 0 {
		rescoredPoints = responses[len(responses)-1].Points
	}

	byID := make(map[string]*hybridBuilder)
	order := make([]string, 0)
	for index, point := range densePoints {
		id := point.ID
		if _, exists := byID[id]; exists {
			continue
		}
		payload := point.Payload
		if payload == nil {
			payload = map[string]any{}
		}
		score := point.Score
		byID[id] = &hybridBuilder{id: id, payload: payload, cosine: &score, denseRank: index + 1}
		order = append(order, id)
	}

	keywordIDs := make(map[string]struct{})
	for _, list := range keywordLists {
		for index, point := range list {
			id := point.ID
			keywordIDs[id] = struct{}{}
			existing, exists := byID[id]
			if exists {
				if existing.keywordRank == 0 || index+1 < existing.keywordRank {
					existing.keywordRank = index + 1
				}
				if len(existing.payload) == 0 && point.Payload != nil {
					existing.payload = point.Payload
				}
			} else {
				payload := point.Payload
				if payload == nil {
					payload = map[string]any{}
				}
				byID[id] = &hybridBuilder{id: id, payload: payload, keywordRank: index + 1}
				order = append(order, id)
			}
		}
	}
	for _, point := range rescoredPoints {
		if existing, exists := byID[point.ID]; exists && existing.cosine == nil {
			score := point.Score
			existing.cosine = &score
		}
	}

	candidates := make([]HybridCandidate, 0, len(order))
	for index, id := range order {
		builder := byID[id]
		if builder == nil || builder.cosine == nil {
			continue
		}
		cosine := *builder.cosine
		if math.IsNaN(cosine) || math.IsInf(cosine, 0) || cosine < minScore {
			continue
		}
		fused := 0.0
		if builder.denseRank > 0 {
			fused += 1.0 / float64(RRFK+builder.denseRank)
		}
		if builder.keywordRank > 0 {
			fused += 1.0 / float64(RRFK+builder.keywordRank)
		}
		candidates = append(candidates, HybridCandidate{
			ID:          id,
			Payload:     builder.payload,
			Cosine:      cosine,
			DenseRank:   builder.denseRank,
			KeywordRank: builder.keywordRank,
			FusedScore:  fused,
			Order:       index,
		})
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		if candidates[i].FusedScore != candidates[j].FusedScore {
			return candidates[i].FusedScore > candidates[j].FusedScore
		}
		return candidates[i].Cosine > candidates[j].Cosine
	})
	return HybridSearchResult{
		Candidates:     candidates,
		DenseMatches:   len(densePoints),
		KeywordMatches: len(keywordIDs),
	}
}

func isFiniteNumber(value float64) bool {
	return !math.IsNaN(value) && !math.IsInf(value, 0)
}

type SemanticChatParams struct {
	ChannelID        string
	Query            string
	Limit            int
	PrimaryMinScore  *float64
	FallbackMinScore *float64
}

type SemanticPassResult struct {
	Pass        string
	Threshold   float64
	RawMatches  int
	KeptMatches int
}

type SemanticChatItem struct {
	Score        float64
	FusedScore   float64
	KeywordMatch bool
	ChannelID    string
	Username     string
	UserID       string
	Message      string
	Timestamp    float64
	Language     string
}

type SemanticChatResult struct {
	Error        bool
	Message      string
	Items        []SemanticChatItem
	SelectedPass string
	PassResults  []SemanticPassResult
}

func parseSemanticCandidate(candidate HybridCandidate) (SemanticChatItem, bool) {
	payload := candidate.Payload
	if payload == nil {
		payload = map[string]any{}
	}
	rawMessage := payload["message"]
	if !jsTruthy(rawMessage) {
		rawMessage = ""
	}
	message := jsTrim(jsString(rawMessage))
	rawChannel := payload["channel_id"]
	if !jsTruthy(rawChannel) {
		rawChannel = ""
	}
	channelID := jsTrim(jsString(rawChannel))
	if message == "" || channelID == "" {
		return SemanticChatItem{}, false
	}
	username := "unknown"
	if value := payload["username"]; jsTruthy(value) {
		username = jsString(value)
	}
	userID := "unknown"
	if value := payload["user_id"]; jsTruthy(value) {
		userID = jsString(value)
	}
	timestamp := 0.0
	if value := payload["timestamp"]; jsTruthy(value) {
		number := jsNumber(value)
		if !math.IsNaN(number) {
			timestamp = number
		}
	}
	language := ""
	if value := payload["language"]; jsTruthy(value) {
		language = jsString(value)
	}
	return SemanticChatItem{
		Score:        candidate.Cosine,
		FusedScore:   candidate.FusedScore,
		KeywordMatch: candidate.KeywordRank > 0,
		ChannelID:    channelID,
		Username:     username,
		UserID:       userID,
		Message:      message,
		Timestamp:    timestamp,
		Language:     language,
	}, true
}

func selectChatPass(channelID string, candidates []HybridCandidate, threshold float64, limit int) (int, []SemanticChatItem) {
	parsed := make([]SemanticChatItem, 0)
	for _, candidate := range candidates {
		if math.IsNaN(candidate.Cosine) || math.IsInf(candidate.Cosine, 0) || candidate.Cosine < threshold {
			continue
		}
		item, ok := parseSemanticCandidate(candidate)
		if !ok || item.ChannelID != channelID {
			continue
		}
		parsed = append(parsed, item)
	}
	raw := len(parsed)
	sort.SliceStable(parsed, func(i, j int) bool {
		if parsed[i].FusedScore != parsed[j].FusedScore {
			return parsed[i].FusedScore > parsed[j].FusedScore
		}
		if parsed[i].Score != parsed[j].Score {
			return parsed[i].Score > parsed[j].Score
		}
		return parsed[i].Timestamp > parsed[j].Timestamp
	})
	unique := make(map[string]struct{})
	items := make([]SemanticChatItem, 0)
	for _, item := range parsed {
		if utf8.RuneCountInString(item.Message) < 3 {
			continue
		}
		if _, exists := unique[item.Message]; exists {
			continue
		}
		unique[item.Message] = struct{}{}
		items = append(items, item)
		if limit >= 0 && len(items) >= limit {
			break
		}
	}
	if limit < 0 {
		items = items[:0]
	}
	return raw, items
}

func retrieveSemanticChatContext(ctx context.Context, deps *Deps, params SemanticChatParams) SemanticChatResult {
	if params.ChannelID == "" || params.Query == "" || params.Limit == 0 {
		return SemanticChatResult{
			Error: true, Message: "Missing required parameters",
			Items: []SemanticChatItem{}, SelectedPass: "none", PassResults: []SemanticPassResult{},
		}
	}
	queryText := jsTrim(params.Query)
	embeddingMessage := "Failed to generate embedding"
	if deps != nil && deps.Embeddings != nil {
		embedding := deps.Embeddings.GenerateEmbedding(ctx, queryText, "lfm2.5-embedding-350m", "query")
		if embedding.Error || len(embedding.Embedding) == 0 {
			if embedding.Message != "" {
				embeddingMessage = embedding.Message
			}
			return SemanticChatResult{
				Error: true, Message: embeddingMessage,
				Items: []SemanticChatItem{}, SelectedPass: "none", PassResults: []SemanticPassResult{},
			}
		}
		primary := PrimaryMinScore
		if params.PrimaryMinScore != nil {
			primary = *params.PrimaryMinScore
		}
		fallback := FallbackMinScore
		if params.FallbackMinScore != nil {
			fallback = *params.FallbackMinScore
		}
		channelFilter := map[string]any{
			"must": []any{map[string]any{"key": "channel_id", "match": map[string]any{"value": params.ChannelID}}},
		}
		if deps.Hybrid == nil {
			return SemanticChatResult{
				Error: true, Message: "Failed to retrieve semantic memory",
				Items: []SemanticChatItem{}, SelectedPass: "none", PassResults: []SemanticPassResult{},
			}
		}
		hybrid, err := deps.Hybrid.HybridSearch(ctx, HybridSearchParams{
			Collection: SemanticCollection,
			Embedding:  embedding.Embedding,
			Text:       queryText,
			TextFields: []string{"message"},
			Filter:     channelFilter,
			IDFCorpus:  channelFilter,
			Limit:      params.Limit * 3,
			MinScore:   math.Min(primary, fallback),
		})
		if err != nil {
			deps.logError(ctx, "retrieveSemanticChatContext", "Failed to retrieve semantic memory", map[string]any{
				"function": "retrieveSemanticChatContext",
				"error":    boundFieldText(err.Error(), 256),
			}, platform.LogDestinationBoth, params.ChannelID)
			return SemanticChatResult{
				Error: true, Message: "Failed to retrieve semantic memory",
				Items: []SemanticChatItem{}, SelectedPass: "none", PassResults: []SemanticPassResult{},
			}
		}
		rawHigh, highItems := selectChatPass(params.ChannelID, hybrid.Candidates, primary, params.Limit)
		passResults := []SemanticPassResult{{
			Pass: "high", Threshold: primary, RawMatches: rawHigh, KeptMatches: len(highItems),
		}}
		items := highItems
		selectedPass := "none"
		if len(items) > 0 {
			selectedPass = "high"
		} else {
			rawFallback, fallbackItems := selectChatPass(params.ChannelID, hybrid.Candidates, fallback, params.Limit)
			passResults = append(passResults, SemanticPassResult{
				Pass: "fallback", Threshold: fallback, RawMatches: rawFallback, KeptMatches: len(fallbackItems),
			})
			if len(fallbackItems) > 0 {
				items = fallbackItems
				selectedPass = "fallback"
			}
		}
		keywordMatches := 0
		for _, item := range items {
			if item.KeywordMatch {
				keywordMatches++
			}
		}
		deps.debug(ctx, "", "Semantic memory retrieved", map[string]any{
			"message":        "Semantic memory retrieved",
			"channel_id":     params.ChannelID,
			"requestedLimit": params.Limit,
			"retrieved":      len(items),
			"keywordMatches": keywordMatches,
			"selectedPass":   selectedPass,
		}, platform.LogDestinationCache, params.ChannelID)
		return SemanticChatResult{
			Error: false, Items: items, SelectedPass: selectedPass, PassResults: passResults,
		}
	}
	return SemanticChatResult{
		Error: true, Message: embeddingMessage,
		Items: []SemanticChatItem{}, SelectedPass: "none", PassResults: []SemanticPassResult{},
	}
}

type RetrieveMemoryParams struct {
	ChannelID    string
	Query        string
	Limit        int
	MinScore     *float64
	Mode         string
	SubjectScope string
}

type RetrievedMemoryItem struct {
	Score           float64
	FusedScore      float64
	KeywordMatch    bool
	QdrantPointID   string
	MemoryID        string
	ChannelID       string
	MemoryType      string
	Status          string
	Risk            string
	Confidence      float64
	SubjectScope    string
	SubjectUsername string
	SubjectUserID   string
	Content         string
	Summary         string
	UpdatedAt       float64
}

type RetrieveMemoryResult struct {
	Error   bool
	Message string
	Items   []RetrievedMemoryItem
}

func parseMemoryCandidate(candidate HybridCandidate) (RetrievedMemoryItem, bool) {
	payload := candidate.Payload
	if payload == nil {
		payload = map[string]any{}
	}
	contentRaw := payload["content"]
	if !jsTruthy(contentRaw) {
		contentRaw = ""
	}
	content := jsTrim(jsString(contentRaw))
	channelRaw := payload["channel_id"]
	if !jsTruthy(channelRaw) {
		channelRaw = ""
	}
	channelID := jsTrim(jsString(channelRaw))
	memoryID := ""
	if jsTruthy(payload["memory_id"]) {
		memoryID = jsString(payload["memory_id"])
	}
	if memoryID == "" && candidate.ID != "" {
		memoryID = candidate.ID
	}
	if content == "" || channelID == "" || memoryID == "" {
		return RetrievedMemoryItem{}, false
	}
	valueOr := func(key, fallback string) string {
		if jsTruthy(payload[key]) {
			return jsString(payload[key])
		}
		return fallback
	}
	confidence := 0.0
	if jsTruthy(payload["confidence"]) {
		confidence = jsNumber(payload["confidence"])
	}
	updatedAt := 0.0
	if jsTruthy(payload["updated_at"]) {
		number := jsNumber(payload["updated_at"])
		if !math.IsNaN(number) {
			updatedAt = number
		}
	}
	subjectUsername := ""
	if jsTruthy(payload["subject_username"]) {
		subjectUsername = jsString(payload["subject_username"])
	}
	subjectUserID := ""
	if jsTruthy(payload["subject_user_id"]) {
		subjectUserID = jsString(payload["subject_user_id"])
	}
	summaryFallback := content
	if jsTruthy(payload["summary"]) {
		summaryFallback = jsString(payload["summary"])
	}
	return RetrievedMemoryItem{
		Score:           candidate.Cosine,
		FusedScore:      candidate.FusedScore,
		KeywordMatch:    candidate.KeywordRank > 0,
		QdrantPointID:   candidate.ID,
		MemoryID:        memoryID,
		ChannelID:       channelID,
		MemoryType:      valueOr("memory_type", "channel_lore"),
		Status:          valueOr("status", "confirmed"),
		Risk:            valueOr("risk", "low"),
		Confidence:      confidence,
		SubjectScope:    valueOr("subject_scope", "channel"),
		SubjectUsername: subjectUsername,
		SubjectUserID:   subjectUserID,
		Content:         content,
		Summary:         summaryFallback,
		UpdatedAt:       updatedAt,
	}, true
}

func selectMemoryItems(candidates []HybridCandidate, channelID string, limit int, minScore float64, passiveGate bool) []RetrievedMemoryItem {
	items := make([]RetrievedMemoryItem, 0)
	for _, candidate := range candidates {
		item, ok := parseMemoryCandidate(candidate)
		if !ok {
			continue
		}
		if item.ChannelID != channelID || item.Status != "confirmed" {
			continue
		}
		if math.IsNaN(item.Score) || math.IsInf(item.Score, 0) || item.Score < minScore {
			continue
		}
		if passiveGate && !memory.IsPassiveMemoryRelevant(item.Score, item.KeywordMatch) {
			continue
		}
		items = append(items, item)
	}
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].FusedScore != items[j].FusedScore {
			return items[i].FusedScore > items[j].FusedScore
		}
		if items[i].Score != items[j].Score {
			return items[i].Score > items[j].Score
		}
		return items[i].UpdatedAt > items[j].UpdatedAt
	})
	if limit < 0 {
		return []RetrievedMemoryItem{}
	}
	if len(items) > limit {
		items = items[:limit]
	}
	return items
}

func retrieveChannelMemoryContext(ctx context.Context, deps *Deps, params RetrieveMemoryParams) RetrieveMemoryResult {
	if params.ChannelID == "" || params.Query == "" || params.Limit == 0 {
		return RetrieveMemoryResult{Error: true, Message: "Missing required parameters", Items: []RetrievedMemoryItem{}}
	}
	queryText := params.Query
	embeddingMessage := "Failed to generate embedding"
	if deps == nil || deps.Embeddings == nil {
		return RetrieveMemoryResult{Error: true, Message: embeddingMessage, Items: []RetrievedMemoryItem{}}
	}
	embedding := deps.Embeddings.GenerateEmbedding(ctx, queryText, "lfm2.5-embedding-350m", "query")
	if embedding.Error || len(embedding.Embedding) == 0 {
		if embedding.Message != "" {
			embeddingMessage = embedding.Message
		}
		return RetrieveMemoryResult{Error: true, Message: embeddingMessage, Items: []RetrievedMemoryItem{}}
	}
	mode := params.Mode
	if mode == "" {
		mode = "passive"
	}
	minScore := memory.PassiveCandidateScore
	if mode == "explicit" {
		minScore = ExplicitMinScore
	}
	if params.MinScore != nil {
		minScore = *params.MinScore
	}
	channelCondition := map[string]any{"key": "channel_id", "match": map[string]any{"value": params.ChannelID}}
	must := []any{
		channelCondition,
		map[string]any{"key": "status", "match": map[string]any{"value": "confirmed"}},
	}
	subjectScope := params.SubjectScope
	if subjectScope == "" {
		subjectScope = "channel"
	}
	if subjectScope == "channel" {
		must = append(must, map[string]any{"key": "subject_scope", "match": map[string]any{"value": "channel"}})
	}
	filter := map[string]any{"must": must}
	idfCorpus := map[string]any{"must": []any{channelCondition}}
	if deps.Hybrid == nil {
		return RetrieveMemoryResult{Error: true, Message: "Failed to retrieve channel memory context", Items: []RetrievedMemoryItem{}}
	}
	hybrid, err := deps.Hybrid.HybridSearch(ctx, HybridSearchParams{
		Collection: MemoryCollection,
		Embedding:  embedding.Embedding,
		Text:       queryText,
		TextFields: []string{"summary", "content"},
		Filter:     filter,
		IDFCorpus:  idfCorpus,
		Limit:      params.Limit * 8,
		MinScore:   minScore,
	})
	if err != nil {
		deps.logError(ctx, "retrieveChannelMemoryContext", "Failed to retrieve channel memory context", map[string]any{
			"function": "retrieveChannelMemoryContext",
			"error":    boundFieldText(err.Error(), 256),
		}, platform.LogDestinationBoth, params.ChannelID)
		return RetrieveMemoryResult{Error: true, Message: "Failed to retrieve channel memory context", Items: []RetrievedMemoryItem{}}
	}
	passiveGate := mode != "explicit" && params.MinScore == nil
	items := selectMemoryItems(hybrid.Candidates, params.ChannelID, params.Limit, minScore, passiveGate)
	keywordMatches := 0
	for _, item := range items {
		if item.KeywordMatch {
			keywordMatches++
		}
	}
	deps.debug(ctx, "", "Channel memory context retrieved", map[string]any{
		"message":        "Channel memory context retrieved",
		"channelID":      params.ChannelID,
		"requestedLimit": params.Limit,
		"retrieved":      len(items),
		"keywordMatches": keywordMatches,
		"minScore":       minScore,
		"mode":           mode,
	}, platform.LogDestinationCache, params.ChannelID)
	return RetrieveMemoryResult{Error: false, Items: items}
}

func parseSearchableText(value string) bool {
	return strings.TrimSpace(value) != ""
}
