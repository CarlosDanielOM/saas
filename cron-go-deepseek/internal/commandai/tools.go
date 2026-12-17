package commandai

import (
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/memory"
	"dimacron/internal/platform"
)

type ASTParserToolResult struct {
	Success        bool          `json:"success"`
	Result         string        `json:"result,omitempty"`
	Error          string        `json:"error,omitempty"`
	Docs           *CatalogEntry `json:"docs,omitempty"`
	RetryHint      string        `json:"retryHint,omitempty"`
	OutcomeUnknown bool          `json:"outcomeUnknown,omitempty"`
}

type SearchResult struct {
	Title   string  `json:"title"`
	URL     string  `json:"url"`
	Content string  `json:"content"`
	Score   float64 `json:"score"`
}

type ChatSummaryMessage struct {
	Username  string  `json:"username"`
	Message   string  `json:"message"`
	Timestamp float64 `json:"timestamp"`
}

type ChatSummaryResultData struct {
	MessageCount int                  `json:"messageCount"`
	Messages     []ChatSummaryMessage `json:"messages"`
}

type ChatSummaryToolResult struct {
	Success bool                   `json:"success"`
	Result  *ChatSummaryResultData `json:"result,omitempty"`
	Error   string                 `json:"error,omitempty"`
}

type StreamStatsOffline struct {
	IsLive bool   `json:"isLive"`
	Note   string `json:"note"`
}

type StreamStatsToolResult struct {
	Success bool   `json:"success"`
	Result  any    `json:"result,omitempty"`
	Error   string `json:"error,omitempty"`
}

type RecallMemoryItem struct {
	Type            string `json:"type"`
	Summary         string `json:"summary"`
	Content         string `json:"content"`
	SubjectUsername string `json:"subjectUsername,omitempty"`
}

type RecallMemoryResultData struct {
	Memories []RecallMemoryItem `json:"memories"`
	Note     string             `json:"note,omitempty"`
}

type RecallMemoryToolResult struct {
	Success bool                    `json:"success"`
	Result  *RecallMemoryResultData `json:"result,omitempty"`
	Error   string                  `json:"error,omitempty"`
}

type CreateMemoryToolResult struct {
	Success        bool    `json:"success"`
	Confirmed      bool    `json:"confirmed"`
	Pending        bool    `json:"pending"`
	Message        string  `json:"message"`
	MemoryID       *string `json:"memoryId,omitempty"`
	Error          string  `json:"error,omitempty"`
	OutcomeUnknown bool    `json:"outcomeUnknown,omitempty"`
}

var (
	astFailurePattern = regexp.MustCompile(`(?i)usage:|\[parse error|\[loop error|^error\b|\berror |not found|invalid |is disabled|failed to|unauthorized|incorrect user authorization|does not have (valid |the )?permissions`)
	banSelfPattern    = regexp.MustCompile(`(?i)^\$?\(?ban\.self(?:\s|\))`)
	recallTermPattern = regexp.MustCompile(`[\p{L}\p{N}_]{4,}`)
	recallSuffix      = regexp.MustCompile(`(?:ing|ed|es|s)$`)
)

func looksLikeAstFailure(result string) bool {
	return astFailurePattern.MatchString(result)
}

func isPermissionDenied(result string) bool {
	return strings.Contains(strings.ToLower(result), "permission denied")
}

func (s *Service) buildFailureDocs(command string) (*CatalogEntry, string) {
	if s == nil || s.catalog == nil {
		return nil, ""
	}
	trimmed := jsTrim(command)
	firstToken := ""
	if fields := strings.Fields(trimmed); len(fields) > 0 {
		firstToken = fields[0]
	}
	if firstToken == "" {
		return nil, ""
	}
	docs := s.catalog.Find(firstToken)
	if docs == nil {
		return nil, ""
	}
	return docs, "Command failed. Documentation for the attempted command is attached in docs. You may retry exactly once with the corrected syntax; if it fails again, respond normally."
}

func toolArgs(args any) map[string]any {
	if m := toMap(args); m != nil {
		return m
	}
	return map[string]any{}
}

func argStringValue(m map[string]any, key string) string {
	value, exists := m[key]
	if !exists || value == nil {
		return ""
	}
	return jsString(value)
}

func clampActualLevel(raw int) int {
	level := raw
	if level < 1 {
		level = 1
	}
	if level > 10 {
		level = 10
	}
	return level
}

func numericArgument(value any) (float64, bool) {
	switch typed := value.(type) {
	case float64:
		if math.IsNaN(typed) || math.IsInf(typed, 0) {
			return 0, false
		}
		return typed, true
	case float32:
		f := float64(typed)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return 0, false
		}
		return f, true
	case int:
		return float64(typed), true
	case int8:
		return float64(typed), true
	case int16:
		return float64(typed), true
	case int32:
		return float64(typed), true
	case int64:
		return float64(typed), true
	case uint:
		return float64(typed), true
	case uint8:
		return float64(typed), true
	case uint16:
		return float64(typed), true
	case uint32:
		return float64(typed), true
	case uint64:
		return float64(typed), true
	default:
		return 0, false
	}
}

func (s *Service) accountOrNil(ctx context.Context, channelID string) *Streamer {
	if s == nil || s.deps == nil || s.deps.Accounts == nil {
		return nil
	}
	account, err := s.deps.Accounts.GetTwitchAccount(ctx, channelID)
	if err != nil {
		if ctx != nil && ctx.Err() != nil {
			return nil
		}
		return nil
	}
	return account
}

func (s *Service) toolASTParser(ctx context.Context, args any, tc ToolContext) any {
	m := toolArgs(args)
	commandValue, exists := m["command"]
	command, isString := commandValue.(string)
	if !exists || !isString || command == "" {
		return ASTParserToolResult{Success: false, Error: "Command is required and must be a string"}
	}
	if tc.ChannelID == "" {
		return ASTParserToolResult{Success: false, Error: "Channel ID is missing from context"}
	}
	userlevel, numeric := numericArgument(m["userlevel"])
	if !numeric || userlevel < 1 || userlevel > 9 {
		return ASTParserToolResult{Success: false, Error: "Userlevel must be a number between 1 and 9"}
	}
	actualLevel := clampActualLevel(tc.Tags.UserLevel)
	effective := int(math.Trunc(math.Min(userlevel, float64(actualLevel))))
	if effective < 1 {
		effective = 1
	}
	identityLevel := actualLevel
	var identityTags []string
	if tc.Tags.Identity != nil {
		identityLevel = tc.Tags.Identity.Level
		identityTags = append([]string(nil), tc.Tags.Identity.Tags...)
	}
	streamer := s.accountOrNil(ctx, tc.ChannelID)
	userPlan := "free"
	streamerID := ""
	streamerName := ""
	if streamer != nil {
		if streamer.PlanTier != "" {
			userPlan = streamer.PlanTier
		}
		streamerID = streamer.ID
		streamerName = streamer.Name
	}
	astCommand := jsTrim(command)
	if !strings.HasPrefix(astCommand, "$(") {
		astCommand = "$(" + astCommand + ")"
	}
	if s == nil || s.ast == nil {
		docs, hint := s.buildFailureDocs(command)
		return ASTParserToolResult{Success: false, Error: "AST execution is unavailable", Docs: docs, RetryHint: hint}
	}
	value, err := s.ast(ctx, ASTExecuteInput{
		ChannelID:     tc.ChannelID,
		Username:      tc.Username,
		UserID:        astParserToolUserID(tc),
		UserPlan:      userPlan,
		UserLevel:     effective,
		IdentityLevel: identityLevel,
		IdentityTags:  identityTags,
		StreamerID:    streamerID,
		StreamerName:  streamerName,
		Command:       astCommand,
	})
	if err != nil {
		if s.deps != nil {
			s.deps.logError(ctx, "astParserTool", "AST Parser tool error", map[string]any{
				"function":  "astParserTool",
				"error":     "AST Parser tool error",
				"channelID": tc.ChannelID,
				"userlevel": userlevel,
				"err":       boundFieldText(errString(err), 256),
				"timestamp": formatJSTimestamp(s.deps.rawClock().Now()),
			}, platform.LogDestinationConsole, tc.ChannelID)
		}
		docs, hint := s.buildFailureDocs(command)
		result := ASTParserToolResult{
			Success:   false,
			Error:     err.Error(),
			Docs:      docs,
			RetryHint: hint,
		}
		if tc.Origin == "oauth_desktop" {
			result.OutcomeUnknown = true
		}
		return result
	}
	resultStr := "Command executed successfully"
	if value != nil {
		resultStr = jsString(value)
	}
	if resultStr == "" || resultStr == "undefined" || resultStr == "null" {
		return ASTParserToolResult{Success: true, Result: "Command executed successfully"}
	}
	if looksLikeAstFailure(resultStr) {
		if isPermissionDenied(resultStr) || banSelfPattern.MatchString(jsTrim(command)) {
			return ASTParserToolResult{Success: false, Error: resultStr}
		}
		docs, hint := s.buildFailureDocs(command)
		return ASTParserToolResult{Success: false, Error: resultStr, Docs: docs, RetryHint: hint}
	}
	return ASTParserToolResult{Success: true, Result: resultStr}
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func (s *Service) toolSearch(ctx context.Context, args any) any {
	m := toolArgs(args)
	query, ok := m["query"].(string)
	if !ok || !jsTruthy(query) || jsTrim(query) == "" {
		return map[string]any{"success": false, "error": "Search query is required"}
	}
	target := SearchURL + "?q=" + url.QueryEscape(query) + "&format=json"
	if s.deps != nil {
		s.deps.debug(ctx, "searchTool", "[Search Tool] Executing search", map[string]any{
			"message": "[Search Tool] Executing search",
		}, platform.LogDestinationConsole, "")
	}
	if s.deps == nil || s.deps.HTTP == nil {
		return map[string]any{"success": false, "error": "HTTP client is not configured"}
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return map[string]any{"success": false, "error": err.Error()}
	}
	response, err := s.deps.HTTP.Do(request)
	if err != nil {
		if s.deps != nil {
			s.deps.logError(ctx, "searchTool", "Search tool error", map[string]any{
				"function": "searchTool",
				"error":    "Search tool error",
				"err":      boundFieldText(err.Error(), 256),
			}, platform.LogDestinationBoth, "")
		}
		return map[string]any{"success": false, "error": err.Error()}
	}
	if response == nil {
		return map[string]any{"success": false, "error": "Search tool returned no response"}
	}
	defer func() {
		if response.Body != nil {
			_ = response.Body.Close()
		}
	}()
	var raw []byte
	if response.Body != nil {
		raw, err = io.ReadAll(io.LimitReader(response.Body, 8<<20))
		if err != nil {
			return map[string]any{"success": false, "error": err.Error()}
		}
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return map[string]any{"success": false, "error": err.Error()}
	}
	if payload == nil {
		return map[string]any{"success": false, "error": "Unknown search error"}
	}
	if jsTruthy(payload["error"]) {
		errorText := jsString(payload["error"])
		if s.deps != nil {
			s.deps.logError(ctx, "searchTool", "Search API error", map[string]any{
				"function": "searchTool",
				"error":    "Search API error",
				"details":  boundFieldText(errorText, 256),
			}, platform.LogDestinationBoth, "")
		}
		return map[string]any{"success": false, "error": "Search failed: " + errorText}
	}
	rawResults := payload["results"]
	if !jsTruthy(rawResults) {
		return map[string]any{"success": true, "results": []SearchResult{}}
	}
	results := toArray(rawResults)
	if results == nil {
		return map[string]any{"success": false, "error": "Search results are invalid"}
	}
	if len(results) == 0 {
		return map[string]any{"success": true, "results": []SearchResult{}}
	}
	limit := len(results)
	if limit > 3 {
		limit = 3
	}
	formatted := make([]SearchResult, 0, limit)
	for _, rawResult := range results[:limit] {
		item := toMap(rawResult)
		if item == nil {
			continue
		}
		title := "Untitled"
		if value := item["title"]; jsTruthy(value) {
			title = jsString(value)
		}
		urlText := ""
		if value := item["url"]; jsTruthy(value) {
			urlText = jsString(value)
		}
		content := ""
		if value := item["content"]; jsTruthy(value) {
			content = jsString(value)
		}
		score := 0.0
		if value := item["score"]; jsTruthy(value) {
			number := jsNumber(value)
			if !math.IsNaN(number) && !math.IsInf(number, 0) {
				score = number
			}
		}
		formatted = append(formatted, SearchResult{Title: title, URL: urlText, Content: content, Score: score})
	}
	if s.deps != nil {
		s.deps.debug(ctx, "searchTool", "[Search Tool] Search completed", map[string]any{
			"message":     "[Search Tool] Search completed",
			"resultCount": len(formatted),
		}, platform.LogDestinationConsole, "")
	}
	return map[string]any{"success": true, "results": formatted}
}

func (s *Service) toolAstDocs(ctx context.Context, args any, tc ToolContext) any {
	m := toolArgs(args)
	query, ok := m["query"].(string)
	query = jsTrim(query)
	if !ok || query == "" {
		return map[string]any{"success": false, "error": "query is required"}
	}
	surface := "action"
	if value, ok := m["surface"].(string); ok && value == "authoring" {
		surface = "authoring"
	}
	actualLevel := clampActualLevel(tc.Tags.UserLevel)
	limit := 3
	if rawLimit, exists := m["limit"]; exists && rawLimit != nil {
		number := jsNumber(rawLimit)
		if !math.IsNaN(number) && !math.IsInf(number, 0) {
			clamped := math.Max(1, math.Min(10, number))
			limit = int(math.Trunc(clamped))
		} else {
			limit = 0
		}
	}
	var matches []CatalogEntry
	vectorUsed := false
	if s != nil && s.catalog != nil {
		// Lazy index warm-up: search degrades to keyword matching until ready.
		s.catalog.bindDeps(s.deps)
		vectors := s.catalog.vectorsSnapshot()
		s.catalog.startWarmup(ctx)
		matches, vectorUsed = s.catalog.searchWithVectors(ctx, query, surface, actualLevel, limit, vectors)
	}
	if matches == nil {
		matches = []CatalogEntry{}
	}
	return map[string]any{"success": true, "matches": matches, "vectorSearchUsed": vectorUsed}
}

func maxChatSummaryMessages(planTier string) int {
	switch planTier {
	case "pro":
		return 50
	case "premium":
		return 30
	default:
		return 20
	}
}

func (s *Service) toolChatSummary(ctx context.Context, args any, tc ToolContext) any {
	if tc.ChannelID == "" {
		return ChatSummaryToolResult{Success: false, Error: "Channel ID is missing from context"}
	}
	m := toolArgs(args)
	maxMessages := maxChatSummaryMessages(tc.Streamer.PlanTier)
	requested := float64(maxMessages)
	if raw, exists := m["count"]; exists && raw != nil {
		number := jsNumber(raw)
		if !math.IsNaN(number) && number != 0 {
			requested = number
		}
	}
	limitFloat := math.Max(1, math.Min(requested, float64(maxMessages)))
	limit := int(math.Trunc(limitFloat))
	if limit < 1 {
		limit = 1
	}
	var rows []map[string]any
	if s != nil && s.deps != nil && s.deps.ChatHistory != nil {
		rows = s.deps.ChatHistory.RecentMessages(ctx, tc.ChannelID, limit)
	}
	messages := make([]ChatSummaryMessage, 0)
	for _, row := range rows {
		username := "unknown"
		if value := row["username"]; jsTruthy(value) {
			username = jsString(value)
		}
		message := ""
		if value := row["message"]; jsTruthy(value) {
			message = jsString(value)
		}
		timestamp := 0.0
		if value := row["timestamp"]; jsTruthy(value) {
			number := jsNumber(value)
			if !math.IsNaN(number) && !math.IsInf(number, 0) {
				timestamp = number
			}
		}
		if message == "" {
			continue
		}
		messages = append(messages, ChatSummaryMessage{Username: username, Message: message, Timestamp: timestamp})
	}
	return ChatSummaryToolResult{
		Success: true,
		Result:  &ChatSummaryResultData{MessageCount: len(messages), Messages: messages},
	}
}

func (s *Service) toolStreamStats(ctx context.Context, tc ToolContext) any {
	if tc.ChannelID == "" {
		return StreamStatsToolResult{Success: false, Error: "Channel ID is missing from context"}
	}
	if s == nil || s.deps == nil || s.deps.Live == nil {
		return StreamStatsToolResult{Success: false, Error: "Live status is unavailable"}
	}
	liveStatus, err := s.deps.Live.CachedLiveStatus(ctx, tc.ChannelID)
	if err != nil {
		return StreamStatsToolResult{Success: false, Error: err.Error()}
	}
	var currentViewers *float64
	if liveStatus.IsLive {
		viewers := 0.0
		if liveStatus.Stream != nil {
			viewers = float64(liveStatus.Stream.ViewerCount)
		}
		currentViewers = &viewers
	}
	var metrics any
	if s.deps.StreamMetrics != nil {
		liveMetrics := s.deps.StreamMetrics.GetLiveSessionMetrics(ctx, tc.ChannelID, currentViewers)
		if liveMetrics != nil {
			metrics = liveMetrics
		}
	}
	if metrics == nil {
		return StreamStatsToolResult{
			Success: true,
			Result:  StreamStatsOffline{IsLive: false, Note: "The stream is currently offline or no session data is available."},
		}
	}
	return StreamStatsToolResult{Success: true, Result: metrics}
}

func cleanTextForMemory(value string, maxLength int) string {
	cleaned := collapseWhitespace(stripAngleBrackets(value))
	return limitRunes(cleaned, maxLength)
}

func recallRankForQuestion(record RecallRecord, query, username string) float64 {
	lowerQuery := strings.ToLower(query)
	usernameLower := strings.ToLower(username)
	terms := make([]string, 0)
	for _, term := range recallTermPattern.FindAllString(lowerQuery, -1) {
		if term == usernameLower {
			continue
		}
		term = recallSuffix.ReplaceAllString(term, "")
		terms = append(terms, term)
	}
	text := strings.ToLower(record.Summary + " " + record.Content)
	overlap := 0
	for _, term := range terms {
		if utf8.RuneCountInString(term) >= 3 && strings.Contains(text, term) {
			overlap++
		}
	}
	confidence := record.Confidence
	if math.IsNaN(confidence) || math.IsInf(confidence, 0) {
		confidence = 0
	}
	if confidence < 0 {
		confidence = 0
	}
	if confidence > 1 {
		confidence = 1
	}
	return float64(overlap*10) + confidence
}

func selectValidatedRecallMemories(records []RecallRecord, channelID string, policy memory.MemoryPolicySettings, limit int, now time.Time) []RecallRecord {
	if limit < 0 {
		limit = 0
	}
	out := make([]RecallRecord, 0, limit)
	for _, record := range records {
		if record.ChannelID != channelID || record.Status != memory.MemoryStatusConfirmed {
			continue
		}
		if record.ExpiresAt != nil && !record.ExpiresAt.After(now) {
			continue
		}
		if memory.GetMemoryPolicyViolation(record.Type, record.Risk, record.SubjectScope, policy) != "" {
			continue
		}
		out = append(out, record)
		if len(out) >= limit {
			break
		}
	}
	return out
}

func isValidObjectIDHex(value string) bool {
	if len(value) != 24 {
		return false
	}
	_, err := bson.ObjectIDFromHex(value)
	return err == nil
}

func (s *Service) toolRecallMemory(ctx context.Context, args any, tc ToolContext) any {
	channelID := jsTrim(tc.ChannelID)
	if channelID == "" {
		return RecallMemoryToolResult{Success: false, Error: "Channel ID is missing from context"}
	}
	m := toolArgs(args)
	query := limitRunes(jsTrim(argStringValue(m, "query")), 300)
	usernameRaw := jsTrim(argStringValue(m, "username"))
	username := limitRunes(jsTrim(strings.TrimPrefix(usernameRaw, "@")), 40)
	mode := "overview"
	if value, ok := m["mode"].(string); ok && value == "overview" {
		mode = "overview"
	} else if query != "" {
		mode = "search"
	}
	limit := 3
	switch tc.Streamer.PlanTier {
	case "pro":
		limit = 8
	case "premium":
		limit = 5
	}
	if s == nil || s.deps == nil || s.deps.Personalities == nil || s.deps.Memories == nil {
		return RecallMemoryToolResult{Success: false, Error: "Memory store is unavailable"}
	}
	policy, err := s.deps.Personalities.MemoryPolicy(ctx, channelID)
	if err != nil {
		return RecallMemoryToolResult{Success: false, Error: err.Error()}
	}
	now := s.deps.rawClock().Now()
	var records []RecallRecord
	if username != "" {
		records, err = s.deps.Memories.RecallByUsername(ctx, channelID, username, policy, now)
	} else if mode == "overview" {
		records, err = s.deps.Memories.RecallOverview(ctx, channelID, policy, now)
	} else {
		retrieved := retrieveChannelMemoryContext(ctx, s.deps, RetrieveMemoryParams{
			ChannelID: channelID, Query: query, Limit: limit * 5, Mode: "explicit", SubjectScope: "any",
		})
		if retrieved.Error {
			message := retrieved.Message
			if message == "" {
				message = "Memory search failed"
			}
			return RecallMemoryToolResult{Success: false, Error: message}
		}
		ids := make([]string, 0, len(retrieved.Items))
		for _, item := range retrieved.Items {
			if isValidObjectIDHex(item.MemoryID) {
				ids = append(ids, item.MemoryID)
			}
		}
		if len(ids) == 0 {
			records = []RecallRecord{}
		} else {
			records, err = s.deps.Memories.RecallByIDs(ctx, channelID, ids, policy, now)
		}
	}
	if err != nil {
		return RecallMemoryToolResult{Success: false, Error: err.Error()}
	}
	if username != "" && mode == "search" {
		sort.SliceStable(records, func(i, j int) bool {
			left := recallRankForQuestion(records[i], query, username)
			right := recallRankForQuestion(records[j], query, username)
			if left != right {
				return left > right
			}
			return records[i].UpdatedAt.After(records[j].UpdatedAt)
		})
	}
	selected := selectValidatedRecallMemories(records, channelID, policy, limit, now)
	memories := make([]RecallMemoryItem, 0, len(selected))
	for _, record := range selected {
		item := RecallMemoryItem{
			Type:    record.Type,
			Summary: cleanTextForMemory(record.Summary, 180),
			Content: cleanTextForMemory(record.Content, 400),
		}
		if record.SubjectScope == "user" && record.SubjectUsername != "" {
			item.SubjectUsername = cleanTextForMemory(record.SubjectUsername, 40)
		}
		memories = append(memories, item)
	}
	result := &RecallMemoryResultData{Memories: memories}
	if len(memories) == 0 {
		result.Note = "No matching confirmed memories in this channel."
	}
	return RecallMemoryToolResult{Success: true, Result: result}
}

func resolveChatMemorySubject(memoryType, requestedUsername, triggeringUsername, triggeringUserID string) (*memory.MemorySubjectInput, string) {
	requestedUsername = jsTrim(requestedUsername)
	triggeringUsername = jsTrim(triggeringUsername)
	triggeringUserID = jsTrim(triggeringUserID)
	requiresUserSubject := memoryType == "known_user_fact" || requestedUsername != ""
	if !requiresUserSubject {
		return &memory.MemorySubjectInput{Scope: "channel", Username: "", UserID: ""}, ""
	}
	if triggeringUsername == "" || triggeringUserID == "" {
		return nil, "A stable Twitch user identity is required for user-scoped memories"
	}
	if requestedUsername != "" && strings.ToLower(requestedUsername) != strings.ToLower(triggeringUsername) {
		return nil, "Chat users can only create memories about themselves"
	}
	return &memory.MemorySubjectInput{Scope: "user", Username: triggeringUsername, UserID: triggeringUserID}, ""
}

func hasModeratorBadge(badges []Badge) bool {
	for _, badge := range badges {
		if badge.SetID == "moderator" || badge.SetID == "lead_moderator" {
			return true
		}
	}
	return false
}

func idValueString(value any) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		return typed
	case bson.ObjectID:
		return typed.Hex()
	case *bson.ObjectID:
		if typed != nil {
			return typed.Hex()
		}
		return ""
	default:
		return jsString(value)
	}
}

func (s *Service) createMemoryFailure(ctx context.Context, channelID, message, errorText string, outcomeUnknown bool) CreateMemoryToolResult {
	if s != nil && s.deps != nil && errorText != "" {
		s.deps.logError(ctx, "createMemoryTool.execute", errorText, map[string]any{
			"function":  "createMemoryTool.execute",
			"error":     boundFieldText(errorText, 256),
			"channelID": channelID,
		}, platform.LogDestinationBoth, channelID)
	}
	result := CreateMemoryToolResult{
		Success:   false,
		Confirmed: false,
		Pending:   false,
		Message:   message,
		Error:     errorText,
	}
	if outcomeUnknown {
		result.OutcomeUnknown = true
	}
	return result
}

func (s *Service) toolCreateMemory(ctx context.Context, args any, tc ToolContext) any {
	if s == nil || s.deps == nil || s.deps.Personalities == nil || s.deps.Memories == nil {
		return s.createMemoryFailure(ctx, tc.ChannelID, "Failed to save memory", "Memory store is unavailable", tc.Origin == "oauth_desktop")
	}
	m := toolArgs(args)
	memoryType := argStringValue(m, "type")
	content := argStringValue(m, "content")
	summary := argStringValue(m, "summary")
	risk := "low"
	if rawRisk, exists := m["risk"]; exists && rawRisk != nil {
		text, ok := rawRisk.(string)
		if !ok {
			return CreateMemoryToolResult{
				Success:   false,
				Confirmed: false,
				Pending:   false,
				Message:   "Failed to save memory",
				Error:     memory.ValidateChannelMemoryRisk(""),
			}
		}
		if text != "" {
			risk = text
		}
	}
	if validationError := memory.ValidateChannelMemoryEnums(memoryType, risk); validationError != "" {
		return CreateMemoryToolResult{
			Success:   false,
			Confirmed: false,
			Pending:   false,
			Message:   "Failed to save memory",
			Error:     validationError,
		}
	}
	requestedUsername := argStringValue(m, "username")

	learningConfig, err := s.deps.Personalities.LearningConfig(ctx, tc.ChannelID)
	if err != nil {
		return s.createMemoryFailure(ctx, tc.ChannelID, "Failed to save memory", err.Error(), tc.Origin == "oauth_desktop")
	}
	confidence := learningConfig.CreateMinConfidence
	triggeringUsername := firstNonEmpty(tc.Username, tc.Tags.Username, tc.Tags.ChatterUserName, "unknown")
	triggeringUserID := firstNonEmpty(tc.UserID, tc.Tags.ChatterUserID, tc.Tags.UserID)
	triggeringMessage := firstNonEmpty(tc.Tags.Message, tc.Tags.Text, content)
	timestamp := s.deps.rawClock().Now().Unix()
	source := "chat"
	if tc.Origin == "oauth_desktop" {
		source = "oauth_desktop"
	}
	subject, subjectError := resolveChatMemorySubject(memoryType, requestedUsername, triggeringUsername, triggeringUserID)
	if subject == nil {
		return CreateMemoryToolResult{
			Success:   false,
			Confirmed: false,
			Pending:   false,
			Message:   "Memory requires a verified current-user identity",
			Error:     subjectError,
		}
	}
	isTrustedActor := triggeringUserID == tc.ChannelID || hasModeratorBadge(tc.Tags.Badges)
	forceStatus := ""
	if !isTrustedActor {
		forceStatus = "pending_review"
	}
	result := s.deps.Memories.CreateMemory(ctx, memory.CreateMemoryInput{
		ChannelID:   tc.ChannelID,
		ChannelName: tc.Streamer.Name,
		Type:        memoryType,
		Risk:        risk,
		Confidence:  &confidence,
		Subject:     subject,
		Content:     content,
		Summary:     summary,
		Evidence: []memory.MemoryEvidenceInput{{
			Source:    source,
			Username:  triggeringUsername,
			UserID:    triggeringUserID,
			Message:   triggeringMessage,
			Timestamp: timestamp,
		}},
		CreatedBy: &memory.MemoryActorInput{
			Source:   source,
			Username: triggeringUsername,
			UserID:   triggeringUserID,
		},
		ForceStatus:       forceStatus,
		PreserveConfirmed: true,
	})
	if result.Error {
		return CreateMemoryToolResult{
			Success:   false,
			Confirmed: false,
			Pending:   false,
			Message:   "Failed to save memory",
			Error:     result.Message,
		}
	}
	memoryStatus := ""
	wasConfirmed := false
	memoryID := ""
	if result.Memory != nil {
		memoryStatus = stringField(result.Memory, "status")
		wasConfirmed = memoryStatus == "confirmed"
		if value, exists := result.Memory["_id"]; exists {
			memoryID = idValueString(value)
		}
	}
	s.deps.debug(ctx, "createMemoryTool", "[Create Memory Tool] Memory creation result", map[string]any{
		"message":              "[Create Memory Tool] Memory creation result",
		"channelID":            tc.ChannelID,
		"type":                 memoryType,
		"confidence":           confidence,
		"autoConfirmThreshold": learningConfig.AutoConfirmThreshold,
		"wasConfirmed":         wasConfirmed,
		"memoryStatus":         memoryStatus,
	}, platform.LogDestinationConsole, tc.ChannelID)
	if wasConfirmed {
		return CreateMemoryToolResult{
			Success:   true,
			Confirmed: true,
			Pending:   false,
			Message:   "Memory Saved successfully ✅",
			MemoryID:  &memoryID,
		}
	}
	return CreateMemoryToolResult{
		Success:   true,
		Confirmed: false,
		Pending:   true,
		Message:   "Memory under pending review 📝",
		MemoryID:  &memoryID,
	}
}

func (s *Service) executeTool(ctx context.Context, name string, args any, tc ToolContext) any {
	switch name {
	case "search":
		return s.toolSearch(ctx, args)
	case "AST_PARSER":
		return s.toolASTParser(ctx, args, tc)
	case "ast_docs":
		return s.toolAstDocs(ctx, args, tc)
	case "chat_summary":
		return s.toolChatSummary(ctx, args, tc)
	case "stream_stats":
		return s.toolStreamStats(ctx, tc)
	case "recall_memory":
		return s.toolRecallMemory(ctx, args, tc)
	case "create_memory":
		return s.toolCreateMemory(ctx, args, tc)
	default:
		return map[string]any{"success": false, "error": "Tool '" + name + "' not found in registry"}
	}
}
