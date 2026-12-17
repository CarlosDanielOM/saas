package commandai

import (
	"context"
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/ast"
	"dimacron/internal/integrations/growth"
	"dimacron/internal/memory"
	"dimacron/internal/roles"
	"dimacron/internal/streams"
)

func TestPromptConstructionSectionsUTF8AndEscaping(t *testing.T) {
	title := "Live title"
	game := "Just Chatting"
	started := "2026-12-17T11:00:00.000Z"
	uptime := 60.0
	viewers := 42.0
	streamer := &Streamer{Name: "Miya"}
	personality := map[string]any{
		"channel":     "Miya",
		"personality": "Pirate <captain>",
		"rules":       []any{"Rule 1", "Rule ñ"},
		"knownUsers": []any{map[string]any{
			"username": "cody", "description": "owner <b>", "relationship": "owner",
		}},
	}
	chatHistory := []ChatContextMessage{
		{Source: "semantic", Timestamp: 1700000000000, Username: "Other", Message: "earlier <tag>"},
		{Source: "live", Timestamp: 1700000001000, Username: "Live", Message: "live msg"},
		{Source: "thread", Role: "assistant", Timestamp: 1700000000600, Username: "Viewer", Message: "previous answer"},
		{Source: "thread", Role: "user", Timestamp: 1700000000500, Username: "Viewer", Message: "question"},
	}
	memoryContext := ChatMemoryContext{
		ChannelMemories: []MemoryContextItem{{
			Type: "preference", Summary: "likes <cats>   and dogs", SubjectUsername: "userña!",
		}},
		CurrentUserFacts: []MemoryContextItem{{Type: "known_user_fact", Summary: "fact"}},
	}
	messages := constructChatSystemMessages(
		streamer,
		personality,
		PromptUserContext{Username: "Viewer", Badges: "[MOD] "},
		"hola ñ😀",
		chatHistory,
		nil,
		memoryContext,
		&StreamContextInfo{IsLive: true, Title: &title, GameName: &game, StartedAt: &started, UptimeMinutes: &uptime, ViewerCount: &viewers},
		[]string{"Kappa", "ñandú"},
		true,
	)
	if len(messages) != 5 {
		t.Fatalf("messages len = %d", len(messages))
	}
	if messages[0].Role != "system" || !strings.Contains(messages[0].Content, `Pirate \u003ccaptain\u003e`) ||
		!strings.Contains(messages[0].Content, `Rule ñ`) || !strings.Contains(messages[0].Content, "# Actions and memory tools") {
		t.Fatalf("system = %q", messages[0].Content)
	}
	reference := messages[1].Content
	order := []string{"<known-users>", "<stream-state>", "<channel-emotes>", "<channel-memories>", "<current-user-facts>", "<channel-chat>"}
	lastIndex := -1
	for _, section := range order {
		index := strings.Index(reference, section)
		if index < 0 || index <= lastIndex {
			t.Fatalf("reference order missing %s in %q", section, reference)
		}
		lastIndex = index
	}
	if strings.Contains(reference, "<cats>") || strings.Contains(reference, "<tag>") {
		t.Fatalf("raw reference tags leaked: %q", reference)
	}
	if !strings.Contains(reference, `owner \u003cb\u003e`) || !strings.Contains(reference, `earlier \u003ctag\u003e`) ||
		!strings.Contains(reference, "likes cats and dogs") || !strings.Contains(reference, "about @userña") {
		t.Fatalf("reference content = %q", reference)
	}
	if !strings.Contains(reference, `"isLive":true`) || !strings.Contains(reference, `"viewerCount":42`) {
		t.Fatalf("stream state = %q", reference)
	}
	// Thread order: chronological user then assistant.
	if messages[2].Role != "user" || !strings.Contains(messages[2].Content, `"message":"question"`) ||
		messages[3].Role != "assistant" || messages[3].Content != "previous answer" {
		t.Fatalf("thread = %#v %#v", messages[2], messages[3])
	}
	var latest map[string]any
	if err := json.Unmarshal([]byte(messages[4].Content), &latest); err != nil {
		t.Fatalf("latest JSON: %v", err)
	}
	if latest["username"] != "Viewer" || latest["badges"] != "[MOD] " || latest["message"] != "hola ñ😀" {
		t.Fatalf("latest = %#v", latest)
	}
	noTools := constructChatSystemMessages(streamer, personality, PromptUserContext{Username: "Viewer"}, "hi", nil, nil, ChatMemoryContext{}, nil, nil, false)
	if !strings.Contains(noTools[0].Content, "No action tools are available for this response.") {
		t.Fatalf("no-tools system = %q", noTools[0].Content)
	}
}

func TestDSMLRecoveryAndOpenRouterErrorExtraction(t *testing.T) {
	dsml := `A fresh roast<｜DSML｜tool_calls><｜DSML｜invoke name="AST_PARSER"><｜DSML｜parameter name="command" string="true">ban viewer 600</｜DSML｜parameter><｜DSML｜parameter name="userlevel" string="false">7</｜DSML｜parameter><｜DSML｜parameter name="flag" string="false">true</｜DSML｜parameter></｜DSML｜invoke></｜DSML｜tool_calls>`
	if got := stripDsmlMarkup(dsml); got != "A fresh roast" {
		t.Fatalf("strip = %q", got)
	}
	calls := recoverDsmlToolCalls(dsml, 123)
	if len(calls) != 1 || calls[0].ID != "dsml_123_0" || calls[0].Name != "AST_PARSER" {
		t.Fatalf("calls = %#v", calls)
	}
	var args map[string]any
	if err := json.Unmarshal([]byte(calls[0].ArgumentsRaw), &args); err != nil {
		t.Fatal(err)
	}
	if args["command"] != "ban viewer 600" || args["userlevel"].(float64) != 7 || args["flag"] != true {
		t.Fatalf("args = %#v", args)
	}
	if got := stripDsmlMarkup("only <｜DSML｜broken"); got != "only" {
		t.Fatalf("stray tag strip = %q", got)
	}
	if recoverDsmlToolCalls("no tools here", 1) != nil {
		t.Fatal("recovered calls on plain content")
	}

	status := 429
	extracted := extractOpenRouterError(map[string]any{"error": true, "message": "slow down", "status": float64(429)})
	if extracted.Message != "slow down" || extracted.Status == nil || *extracted.Status != status {
		t.Fatalf("case1 = %#v", extracted)
	}
	extracted = extractOpenRouterError(map[string]any{"error": map[string]any{"message": "nope", "type": "rate", "code": "c1"}})
	if extracted.Message != "nope" || extracted.Type != "rate" || extracted.Code != "c1" || extracted.Status != nil {
		t.Fatalf("case2 = %#v", extracted)
	}
	extracted = extractOpenRouterError(map[string]any{"message": "top-level", "status": float64(503)})
	if extracted.Message != "top-level" || extracted.Status == nil || *extracted.Status != 503 {
		t.Fatalf("case3 = %#v", extracted)
	}
	extracted = extractOpenRouterError(nil)
	if extracted.Message != "Unknown error" {
		t.Fatalf("nil data = %#v", extracted)
	}
}

func TestSanitizeGrowthTallyAndCreditMath(t *testing.T) {
	if got := SanitizeOutput("$ ñ % *"); got != `\$ ñ \% \*` {
		t.Fatalf("sanitize = %q", got)
	}
	if got := llmCreditsForCost(0.03); got != 3000 {
		t.Fatalf("credits for 0.03 = %d", got)
	}
	if got := llmCreditsForCost(0); got != 0 {
		t.Fatalf("credits for 0 = %d", got)
	}
	tally := newAiGrowthTally()
	usage := map[string]any{
		"total_tokens": float64(30),
		"cost_details": map[string]any{
			"upstream_inference_prompt_cost":      0.01,
			"upstream_inference_completions_cost": 0.02,
		},
	}
	tallyAiUsage(tally, usage, false)
	if tally.Calls != 1 || tally.Tokens != 30 || tally.Credits != 0 {
		t.Fatalf("tally uncharged = %#v", tally)
	}
	tallyAiUsage(tally, usage, true)
	tallyAiUsage(tally, map[string]any{"total_tokens": "not-int"}, true)
	if tally.Calls != 3 || tally.Tokens != 60 || tally.Credits != 3000 {
		t.Fatalf("tally charged = %#v", tally)
	}
	if positiveMetric(0) != 0 || positiveMetric(1_000_000_001) != 0 || positiveMetric(1_000_000_000) != 1_000_000_000 {
		t.Fatal("positiveMetric bounds")
	}
	if receipt, ok := growth.GrowthReceipt("id", 1); !ok || receipt != "id/1" {
		t.Fatalf("growth receipt = %q %v", receipt, ok)
	}
	if _, ok := growth.GrowthReceipt(""); ok {
		t.Fatal("empty growth receipt")
	}
}

func TestChatHistoryMergeLimitsAndTierBudgets(t *testing.T) {
	thread := []ChatContextMessage{
		{Source: "thread", SourceMessageID: "m1", Timestamp: 200, Username: "Viewer", Message: "second"},
		{Source: "thread", SourceMessageID: "m2", Timestamp: 100, Username: "Viewer", Message: "first"},
	}
	live := []ChatContextMessage{
		{Source: "live", SourceMessageID: "m1", Timestamp: 200, Username: "viewer", Message: "second"},
		{Source: "live", Timestamp: 300, Username: "Other", Message: "old"},
		{Source: "live", Timestamp: 400, Username: "Other", Message: "newest"},
	}
	semantic := []ChatContextMessage{
		{Source: "semantic", Timestamp: 50, Username: "Hist", Message: "ancient"},
		{Source: "semantic", Timestamp: 300, Username: "other", Message: "old"},
	}
	merged := mergeChatHistories(thread, live, semantic, 2)
	if len(merged) != 4 {
		t.Fatalf("merged len = %d: %#v", len(merged), merged)
	}
	if merged[0].Source != "thread" || merged[0].Message != "first" || merged[1].Message != "second" {
		t.Fatalf("thread order = %#v", merged[:2])
	}
	if merged[2].Message != "newest" || merged[3].Message != "old" {
		t.Fatalf("background = %#v", merged[2:])
	}
	if getSemanticMemoryLimitForTier("pro") != 15 || getSemanticMemoryLimitForTier("premium") != 6 || getSemanticMemoryLimitForTier("free") != 3 {
		t.Fatal("semantic defaults")
	}
	limit40 := 40.0
	limit0 := 0.0
	if getEffectiveSemanticLimit("pro", &limit40) != 30 || getEffectiveSemanticLimit("pro", &limit0) != 0 || getEffectiveSemanticLimit("pro", nil) != 15 {
		t.Fatal("effective semantic limits")
	}
	if getBackgroundHistoryLimitForTier("pro") != 100 || getBackgroundHistoryLimitForTier("premium") != 35 || getBackgroundHistoryLimitForTier("free") != 15 {
		t.Fatal("background limits")
	}
	channel, current := memoryContextLimitsForTier("pro")
	if channel != 6 || current != 5 {
		t.Fatal("memory limits")
	}
	channel, current = memoryContextLimitsForTier("premium")
	if channel != 4 || current != 3 {
		t.Fatal("memory limits premium")
	}
	channel, current = memoryContextLimitsForTier("free")
	if channel != 2 || current != 2 {
		t.Fatal("memory limits free")
	}
}

func TestHybridSearchBuildMergeAndSelection(t *testing.T) {
	params := HybridSearchParams{
		Collection: SemanticCollection,
		Embedding:  []float64{0.1, 0.2},
		Text:       "hola",
		TextFields: []string{"message"},
		Filter:     map[string]any{"must": []any{}},
		IDFCorpus:  map[string]any{"must": []any{}},
		Limit:      3,
		MinScore:   0.5,
	}
	searches := buildHybridSearches(params)
	if len(searches) != 3 {
		t.Fatalf("searches = %#v", searches)
	}
	dense := toMap(searches[0])
	if dense["with_payload"] != true || dense["with_vector"] != false || dense["limit"].(int) != 3 {
		t.Fatalf("dense = %#v", dense)
	}
	keyword := toMap(searches[1])
	if keyword["using"] != "message" || toMap(keyword["query"])["text"] != "hola" || keyword["with_payload"] != true {
		t.Fatalf("keyword = %#v", keyword)
	}
	rescored := toMap(searches[2])
	if len(toArray(rescored["prefetch"])) != 1 || rescored["limit"].(int) != 3 {
		t.Fatalf("rescored = %#v", rescored)
	}
	noText := params
	noText.Text = "!!!"
	if len(buildHybridSearches(noText)) != 1 {
		t.Fatal("unsearchable text should only run dense search")
	}

	responses := []HybridSearchResponse{
		{Points: []HybridPoint{
			{ID: "1", Payload: map[string]any{"message": "alpha"}, Score: 0.8},
			{ID: "2", Payload: map[string]any{"message": "beta"}, Score: 0.6},
		}},
		{Points: []HybridPoint{
			{ID: "3", Payload: map[string]any{"message": "gamma"}, Score: 0},
			{ID: "1", Payload: map[string]any{}, Score: 0},
			{ID: "4", Payload: map[string]any{"message": "low"}, Score: 0},
		}},
		{Points: []HybridPoint{
			{ID: "3", Payload: nil, Score: 0.55},
			{ID: "4", Payload: nil, Score: 0.4},
		}},
	}
	merged := mergeHybridResults(responses, 1, 0.5)
	if merged.DenseMatches != 2 || merged.KeywordMatches != 3 {
		t.Fatalf("merge counts = %d %d", merged.DenseMatches, merged.KeywordMatches)
	}
	if len(merged.Candidates) != 3 {
		t.Fatalf("candidates = %#v", merged.Candidates)
	}
	first := merged.Candidates[0]
	if first.ID != "1" || first.DenseRank != 1 || first.KeywordRank != 2 {
		t.Fatalf("first candidate = %#v", first)
	}
	wantFused := 1.0/61 + 1.0/62
	if math.Abs(first.FusedScore-wantFused) > 1e-12 {
		t.Fatalf("fused = %v want %v", first.FusedScore, wantFused)
	}
	gamma := merged.Candidates[1]
	if gamma.ID != "3" || gamma.Cosine != 0.55 || gamma.KeywordRank != 1 || gamma.DenseRank != 0 {
		t.Fatalf("gamma = %#v", gamma)
	}

	candidates := []HybridCandidate{
		{ID: "a", Payload: map[string]any{"channel_id": "ch1", "message": "hello", "timestamp": 10, "username": "A"}, Cosine: 0.8, FusedScore: 0.03, DenseRank: 1},
		{ID: "b", Payload: map[string]any{"channel_id": "ch1", "message": "hello", "timestamp": 20, "username": "B"}, Cosine: 0.9, FusedScore: 0.02, DenseRank: 2},
		{ID: "c", Payload: map[string]any{"channel_id": "ch1", "message": "hi", "timestamp": 20}, Cosine: 0.99, FusedScore: 0.04, DenseRank: 3},
		{ID: "d", Payload: map[string]any{"channel_id": "other", "message": "hello", "timestamp": 30}, Cosine: 0.95, FusedScore: 0.05, DenseRank: 4},
	}
	raw, items := selectChatPass("ch1", candidates, 0.75, 5)
	if raw != 3 || len(items) != 1 || items[0].Username != "A" {
		t.Fatalf("chat pass raw=%d items=%#v", raw, items)
	}

	memoryCandidates := []HybridCandidate{
		{ID: "m1", Payload: map[string]any{"channel_id": "ch1", "memory_id": "m1", "content": "c", "summary": "s", "status": "confirmed", "updated_at": 1}, Cosine: 0.5, FusedScore: 0.1, KeywordRank: 1},
		{ID: "m2", Payload: map[string]any{"channel_id": "ch1", "memory_id": "m2", "content": "c", "summary": "s", "status": "confirmed", "updated_at": 2}, Cosine: 0.5, FusedScore: 0.09},
		{ID: "m3", Payload: map[string]any{"channel_id": "ch1", "memory_id": "m3", "content": "c", "summary": "s", "status": "confirmed", "updated_at": 3}, Cosine: 0.8, FusedScore: 0.08},
		{ID: "m4", Payload: map[string]any{"channel_id": "ch1", "memory_id": "m4", "content": "c", "summary": "s", "status": "pending_review", "updated_at": 4}, Cosine: 0.9, FusedScore: 0.2},
	}
	selected := selectMemoryItems(memoryCandidates, "ch1", 3, 0.45, true)
	if len(selected) != 2 || selected[0].MemoryID != "m1" || selected[1].MemoryID != "m3" {
		t.Fatalf("memory selection = %#v", selected)
	}
}

func TestCatalogBuildSearchAndAstDocsTool(t *testing.T) {
	entries := []ast.RegisteredFunction{
		{Name: "start.poll", Meta: ast.FunctionMeta{
			Description: " Start poll ", Syntax: "start.poll title;options", Category: "interaction",
			Examples: []string{"start.poll hi", " "}, Keywords: []string{"Poll", "encuesta"}, MinUserLevel: 7,
		}},
		{Name: "alias.poll", Meta: ast.FunctionMeta{AliasOf: "start.poll"}},
		{Name: "old.poll", Meta: ast.FunctionMeta{AliasOf: "start.poll", Legacy: true}},
		{Name: "upper", Meta: ast.FunctionMeta{
			Description: " Uppercase ", Syntax: "upper text", Category: "string",
			Examples: []string{"upper hi"}, Keywords: []string{"case"}, Surfaces: []string{"authoring"},
		}},
	}
	catalog := BuildCatalog(entries)
	if len(catalog.Entries) != 2 {
		t.Fatalf("entries = %#v", catalog.Entries)
	}
	poll := catalog.Find("$(ALIAS.POLL)")
	if poll == nil || poll.Name != "start.poll" || len(poll.Aliases) != 1 || poll.Aliases[0] != "alias.poll" ||
		len(poll.LegacyAliases) != 1 || poll.LegacyAliases[0] != "old.poll" || poll.Description != "Start poll" ||
		len(poll.Keywords) != 2 || poll.Keywords[0] != "poll" || len(poll.Examples) != 1 {
		t.Fatalf("poll entry = %#v", poll)
	}
	if catalog.Find("old.poll") == nil || catalog.Find("missing") != nil {
		t.Fatal("lookup aliases")
	}
	matches, vector := catalog.Search("alias.poll", "action", 7, 3)
	if vector || len(matches) != 1 || matches[0].Name != "start.poll" {
		t.Fatalf("exact search = %#v vector=%v", matches, vector)
	}
	if matches, _ := catalog.Search("alias.poll", "action", 1, 3); len(matches) != 0 {
		t.Fatalf("level gated search = %#v", matches)
	}
	if matches, _ := catalog.Search("hola poll", "action", 7, 3); len(matches) != 1 || matches[0].Name != "start.poll" {
		t.Fatalf("keyword search = %#v", matches)
	}
	if matches, _ := catalog.Search("upper text", "action", 7, 3); len(matches) != 0 {
		t.Fatalf("surface search = %#v", matches)
	}
	h := newTestHarness()
	service := NewServiceWithDeps(h.deps, ServiceOptions{CatalogEntries: entries})
	result := service.toolAstDocs(context.Background(), map[string]any{"query": "  poll ", "limit": float64(1)}, ToolContext{Tags: ChatMessageTags{UserLevel: 7}})
	resultMap := toMap(result)
	if resultMap["success"] != true || len(toArray(resultMap["matches"])) != 1 || resultMap["vectorSearchUsed"] != false {
		t.Fatalf("ast_docs = %#v", resultMap)
	}
	missing := toMap(service.toolAstDocs(context.Background(), map[string]any{"query": "  "}, ToolContext{}))
	if missing["success"] != false || missing["error"] != "query is required" {
		t.Fatalf("ast_docs empty = %#v", missing)
	}
}

func TestMemoryToolsCreateAndRecall(t *testing.T) {
	h := newTestHarness()
	objectID := bson.NewObjectID()
	h.memories.createResult = memory.MemoryOperationResult{
		Error: false,
		Memory: map[string]any{
			"_id":    objectID,
			"status": "pending_review",
		},
	}
	service := h.service()
	tc := ToolContext{
		ChannelID: "ch1",
		Streamer:  h.streamer(),
		Username:  "Viewer",
		UserID:    "",
		Tags:      ChatMessageTags{Username: "Viewer", UserLevel: 1},
	}
	result := service.executeTool(context.Background(), "create_memory", map[string]any{
		"type": "boundary", "content": "don't mention ñ", "summary": "no ñ", "risk": "low",
	}, tc).(CreateMemoryToolResult)
	if !result.Success || result.Confirmed || !result.Pending || result.Message != "Memory under pending review 📝" ||
		result.MemoryID == nil || *result.MemoryID != objectID.Hex() {
		t.Fatalf("create result = %#v", result)
	}
	if len(h.memories.createInputs) != 1 {
		t.Fatalf("create inputs = %#v", h.memories.createInputs)
	}
	input := h.memories.createInputs[0]
	if input.ChannelID != "ch1" || input.ChannelName != "Miya" || input.Type != "boundary" || input.Content != "don't mention ñ" ||
		input.Summary != "no ñ" || input.Risk != "low" || input.Confidence == nil || *input.Confidence != 0.72 ||
		input.ForceStatus != "pending_review" || !input.PreserveConfirmed || input.Subject == nil || input.Subject.Scope != "channel" {
		t.Fatalf("create input = %#v", input)
	}
	if len(input.Evidence) != 1 || input.Evidence[0].Source != "chat" || input.Evidence[0].Username != "Viewer" ||
		input.Evidence[0].Message != "don't mention ñ" || input.Evidence[0].Timestamp != h.clock.now.Unix() {
		t.Fatalf("evidence = %#v", input.Evidence)
	}

	userFact := service.executeTool(context.Background(), "create_memory", map[string]any{
		"type": "known_user_fact", "content": "likes cats", "summary": "cats", "username": "Viewer",
	}, tc).(CreateMemoryToolResult)
	if userFact.Success || userFact.Message != "Memory requires a verified current-user identity" ||
		userFact.Error != "A stable Twitch user identity is required for user-scoped memories" {
		t.Fatalf("user fact untrusted = %#v", userFact)
	}
	if len(h.memories.createInputs) != 1 {
		t.Fatal("untrusted user fact should not call the memory service")
	}

	h.memories.createResult = memory.MemoryOperationResult{
		Error:  false,
		Memory: map[string]any{"_id": objectID, "status": "confirmed"},
	}
	trustedContext := tc
	trustedContext.UserID = "ch1"
	trusted := service.executeTool(context.Background(), "create_memory", map[string]any{
		"type": "known_user_fact", "content": "likes cats", "summary": "cats", "username": "Viewer",
	}, trustedContext).(CreateMemoryToolResult)
	if !trusted.Success || !trusted.Confirmed || trusted.Pending || trusted.Message != "Memory Saved successfully ✅" {
		t.Fatalf("trusted result = %#v", trusted)
	}
	trustedInput := h.memories.createInputs[1]
	if trustedInput.ForceStatus != "" || trustedInput.Subject == nil || trustedInput.Subject.Scope != "user" ||
		trustedInput.Subject.Username != "Viewer" || trustedInput.Subject.UserID != "ch1" {
		t.Fatalf("trusted input = %#v", trustedInput)
	}

	h.memories.overviewRecords = []RecallRecord{
		{MemoryID: "1", ChannelID: "ch1", Status: "confirmed", Type: "preference", Risk: "low", SubjectScope: "channel",
			Summary: "<b>Likes ñ</b>   cats", Content: "content", Confidence: 0.9},
		{MemoryID: "2", ChannelID: "ch1", Status: "confirmed", Type: "preference", Risk: "medium", SubjectScope: "channel",
			Summary: "secret", Content: "secret", Confidence: 0.9},
	}
	recall := service.executeTool(context.Background(), "recall_memory", map[string]any{}, tc).(RecallMemoryToolResult)
	if !recall.Success || recall.Result == nil || len(recall.Result.Memories) != 1 || recall.Result.Note != "" {
		t.Fatalf("recall = %#v", recall)
	}
	memoryItem := recall.Result.Memories[0]
	if memoryItem.Type != "preference" || memoryItem.Summary != "bLikes ñ/b cats" || memoryItem.Content != "content" || memoryItem.SubjectUsername != "" {
		t.Fatalf("recall item = %#v", memoryItem)
	}
	h.memories.overviewRecords = nil
	emptyRecall := service.executeTool(context.Background(), "recall_memory", map[string]any{}, tc).(RecallMemoryToolResult)
	if !emptyRecall.Success || emptyRecall.Result == nil || len(emptyRecall.Result.Memories) != 0 ||
		emptyRecall.Result.Note != "No matching confirmed memories in this channel." {
		t.Fatalf("empty recall = %#v", emptyRecall)
	}
}

func TestSearchChatSummaryAndStreamStatsTools(t *testing.T) {
	h := newTestHarness()
	h.doer.responses = []fakeDoerResponse{{status: 200, body: `{"results":[{"title":"A","url":"u1","content":"c1","score":0.5},{"title":"B"},{"title":"C"},{"title":"D"}]}`}}
	service := h.service()
	searchResult := toMap(service.executeTool(context.Background(), "search", map[string]any{"query": "hola ñ"}, ToolContext{}))
	if searchResult["success"] != true {
		t.Fatalf("search = %#v", searchResult)
	}
	if got := h.doer.requests[0].URL.String(); !strings.Contains(got, "q=hola+%C3%B1&format=json") {
		t.Fatalf("search URL = %q", got)
	}
	results := toArray(searchResult["results"])
	if len(results) != 3 {
		t.Fatalf("search results len = %d", len(results))
	}
	first, ok := results[0].(SearchResult)
	if !ok || first.Title != "A" || first.URL != "u1" || first.Content != "c1" || first.Score != 0.5 {
		t.Fatalf("first result = %#v", results[0])
	}
	h.doer.calls = 0
	h.doer.responses = []fakeDoerResponse{{status: 200, body: `{"error":"nope"}`}}
	failed := toMap(service.executeTool(context.Background(), "search", map[string]any{"query": "x"}, ToolContext{}))
	if failed["success"] != false || failed["error"] != "Search failed: nope" {
		t.Fatalf("search failure = %#v", failed)
	}
	missing := toMap(service.executeTool(context.Background(), "search", map[string]any{"query": "  "}, ToolContext{}))
	if missing["success"] != false || missing["error"] != "Search query is required" {
		t.Fatalf("search empty = %#v", missing)
	}

	h.history.rows = []map[string]any{
		{"username": "Alice", "message": "hi ñ", "timestamp": "123"},
		{"username": "NoMsg"},
	}
	summary := service.executeTool(context.Background(), "chat_summary", map[string]any{"count": "500"}, ToolContext{
		ChannelID: "ch1", Streamer: Streamer{PlanTier: "pro"},
	}).(ChatSummaryToolResult)
	if !summary.Success || summary.Result == nil || summary.Result.MessageCount != 1 ||
		summary.Result.Messages[0].Username != "Alice" || summary.Result.Messages[0].Timestamp != 123 || len(h.history.limits) != 1 || h.history.limits[0] != 50 {
		t.Fatalf("summary = %#v limits=%v", summary, h.history.limits)
	}

	h.live.status = roles.CachedLiveStatus{IsLive: true, Stream: &roles.LiveStream{ViewerCount: 33}}
	h.metrics.metrics = &streams.LiveSessionMetrics{IsLive: true, CurrentViewers: 33}
	stats := service.executeTool(context.Background(), "stream_stats", map[string]any{}, ToolContext{ChannelID: "ch1"}).(StreamStatsToolResult)
	if !stats.Success || stats.Result == nil || h.metrics.lastChannelID != "ch1" || h.metrics.lastViewers == nil || *h.metrics.lastViewers != 33 {
		t.Fatalf("stats = %#v viewers=%v", stats, h.metrics.lastViewers)
	}
	h.metrics.metrics = nil
	offline := service.executeTool(context.Background(), "stream_stats", map[string]any{}, ToolContext{ChannelID: "ch1"}).(StreamStatsToolResult)
	offlineData, ok := offline.Result.(StreamStatsOffline)
	if !offline.Success || !ok || offlineData.IsLive || offlineData.Note != "The stream is currently offline or no session data is available." {
		t.Fatalf("offline stats = %#v", offline)
	}
}

func TestTimeLeftAndBillingExhaustionCache(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	if got := generateTimeLeftToNextMonthInSeconds(now); got != 1080000 {
		t.Fatalf("time left = %v", got)
	}
	later := time.Date(2026, 12, 30, 23, 0, 0, 0, time.UTC)
	if got := generateTimeLeftToNextMonthInSeconds(later); got != 3600 {
		t.Fatalf("time left floor = %v", got)
	}
	h := newTestHarness()
	h.cache.values["twitch:ch1:ai:credits"] = `{"status":"exhausted","available":true,"balance":0}`
	exhausted, err := isAiCreditsExhausted(context.Background(), h.deps, "ch1")
	if err != nil || !exhausted {
		t.Fatalf("exhausted = %v err=%v", exhausted, err)
	}
	if h.cache.values["twitch:ch1:ai:exhaust"] != "true" || h.cache.values["ch1:ai:exhaust"] != "true" {
		t.Fatalf("sync = %#v", h.cache.values)
	}
	h.cache.values["twitch:ch1:ai:credits"] = `{"status":"available","available":true,"balance":10}`
	h.cache.exists["twitch:ch1:ai:exhaust"] = 0
	h.cache.exists["ch1:ai:exhaust"] = 0
	delete(h.cache.values, "twitch:ch1:ai:exhaust")
	delete(h.cache.values, "ch1:ai:exhaust")
	exhausted, err = isAiCreditsExhausted(context.Background(), h.deps, "ch1")
	if err != nil || exhausted {
		t.Fatalf("available = %v err=%v", exhausted, err)
	}
}
