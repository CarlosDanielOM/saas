package commandai

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"time"

	"dimacron/internal/doc"
	"dimacron/internal/memory"
	"dimacron/internal/platform"
	"dimacron/internal/wire"
)

var outputSanitizer = strings.NewReplacer("$", `\$`, "%", `\%`, "*", `\*`)

// SanitizeOutput mirrors sanitizeOutput in command.ai.ts.
func SanitizeOutput(output string) string {
	return outputSanitizer.Replace(output)
}

// NewService builds the production command AI service over the shared platform
// environment. ASTExecutor and CatalogEntries are supplied by the functions
// package to avoid an import cycle.
func NewService(env *platform.Env, options ServiceOptions) *Service {
	deps := newEnvDeps(env)
	deps.env = env
	return NewServiceWithDeps(deps, options)
}

// NewServiceWithDeps builds a service over injected dependencies (offline tests).
func NewServiceWithDeps(deps *Deps, options ServiceOptions) *Service {
	if deps == nil {
		deps = &Deps{}
	}
	service := &Service{
		deps: deps,
		ast:  options.ASTExecutor,
	}
	service.catalog = BuildCatalog(options.CatalogEntries)
	if deps.env != nil {
		service.catalog.bindDeps(deps)
	}
	return service
}

func selectChatModel(planTier string, isExhausted bool) string {
	if isExhausted {
		return ModelExhausted
	}
	switch planTier {
	case "pro":
		return ModelPro
	case "premium":
		return ModelPremium
	default:
		return ModelFree
	}
}

func getTokenLimit(_ string) int {
	return DefaultTokenLimit
}

// ExecuteAICommand mirrors executeAiCommand in command.ai.ts for the AST $(ai)
// invocation.
func (s *Service) ExecuteAICommand(ctx context.Context, streamer Streamer, user UserContext, prompt, reason string, options ExecuteOptions) AICommandResponse {
	if ctx == nil {
		ctx = context.Background()
	}
	if !jsTruthy(prompt) || jsTrim(prompt) == "" {
		return AICommandResponse{Error: true, Message: "[AI: No prompt provided]"}
	}
	channelID := streamer.ID
	if channelID == "" {
		return AICommandResponse{Error: true, Message: "[AI: Channel context unavailable]"}
	}
	userLevel := user.UserLevel
	if userLevel == 0 {
		userLevel = 1
	}
	tags := ChatMessageTags{
		Badges:    []Badge{},
		Username:  user.Username,
		UserLevel: userLevel,
	}
	response, err := s.Chat(ctx, ServiceChatOptions{
		ChannelID:    channelID,
		Message:      prompt,
		Streamer:     streamer,
		Tags:         tags,
		DisableTools: options.DisableTools,
		Invocation:   "command",
	})
	if err != nil {
		if s != nil && s.deps != nil {
			s.deps.logError(ctx, "executeAiCommand", "Unexpected error in AI command", map[string]any{
				"function":  "executeAiCommand",
				"error":     "Unexpected error in AI command",
				"err":       boundFieldText(err.Error(), 256),
				"channelId": channelID,
			}, platform.LogDestinationBoth, channelID)
		}
		return AICommandResponse{Error: true, Message: "[AI: Connection error]"}
	}
	if response.Error {
		if s != nil && s.deps != nil {
			s.deps.logError(ctx, "executeAiCommand", "Chat harness returned error", map[string]any{
				"function":  "executeAiCommand",
				"error":     "Chat harness returned error",
				"details":   boundFieldText(response.Message, 256),
				"channelId": channelID,
			}, platform.LogDestinationBoth, channelID)
		}
		message := response.Message
		if message == "" {
			message = "[AI: Service error]"
		}
		return AICommandResponse{Error: true, Message: message}
	}
	return AICommandResponse{Error: false, Message: SanitizeOutput(response.Message)}
}

func mapToPromptMessages(messages []PromptMessage) []any {
	out := make([]any, 0, len(messages))
	for _, message := range messages {
		out = append(out, map[string]any{"role": message.Role, "content": message.Content})
	}
	return out
}

func learningConfigMap(personality map[string]any) map[string]any {
	if personality == nil {
		return nil
	}
	return doc.Map(personality, "learningConfig")
}

func memoryPolicyMap(personality map[string]any) map[string]any {
	if personality == nil {
		return nil
	}
	return doc.Map(personality, "memoryPolicy")
}

func semanticFlag(config map[string]any, key string, fallback bool) bool {
	if config == nil {
		return fallback
	}
	value, exists := config[key]
	if !exists || value == nil {
		return fallback
	}
	return jsTruthy(value)
}

func semanticLimit(config map[string]any) *float64 {
	if config == nil {
		return nil
	}
	value, exists := config["semanticChatHistoryLimit"]
	if !exists || value == nil {
		return nil
	}
	number := jsNumber(value)
	if math.IsNaN(number) || math.IsInf(number, 0) {
		return nil
	}
	return &number
}

func semanticScore(config map[string]any, key string, fallback float64) *float64 {
	value := fallback
	if config != nil {
		if raw, exists := config[key]; exists && raw != nil {
			number := jsNumber(raw)
			if !math.IsNaN(number) && !math.IsInf(number, 0) {
				value = number
			}
		}
	}
	return &value
}

func policyBool(policy map[string]any, key string, fallback bool) bool {
	if policy == nil {
		return fallback
	}
	value, exists := policy[key]
	if !exists || value == nil {
		return fallback
	}
	return jsTruthy(value)
}

func policyExplicitFalse(policy map[string]any, key string) bool {
	if policy == nil {
		return false
	}
	value, exists := policy[key]
	if !exists || value == nil {
		return false
	}
	if flag, ok := value.(bool); ok {
		return !flag
	}
	return false
}

func getAIStreamContext(ctx context.Context, deps *Deps, channelID string) *StreamContextInfo {
	if channelID == "" || deps == nil || deps.Live == nil {
		return nil
	}
	live, err := deps.Live.CachedLiveStatus(ctx, channelID)
	if err != nil {
		deps.logError(ctx, "getAIStreamContext", "getAIStreamContext failed", map[string]any{
			"function":  "getAIStreamContext",
			"channelID": channelID,
			"error":     boundFieldText(err.Error(), 256),
		}, platform.LogDestinationCache, channelID)
		return nil
	}
	if !live.IsLive || live.Stream == nil {
		return &StreamContextInfo{IsLive: false}
	}
	var startedAtPtr *string
	var uptimePtr *float64
	if live.Stream.StartedAt != "" {
		startedMS, ok := parseDateMilliseconds(live.Stream.StartedAt)
		if !ok {
			deps.logError(ctx, "getAIStreamContext", "getAIStreamContext failed", map[string]any{
				"function":  "getAIStreamContext",
				"channelID": channelID,
				"error":     "invalid started_at",
			}, platform.LogDestinationCache, channelID)
			return nil
		}
		startedISO := wire.FormatISO(time.UnixMilli(int64(math.Trunc(startedMS))).UTC())
		startedAtPtr = &startedISO
		nowMS := deps.rawClock().Now().UnixMilli()
		minutes := math.Max(0, jsRound(float64(nowMS-int64(math.Trunc(startedMS)))/60000))
		uptimePtr = &minutes
	}
	info := &StreamContextInfo{IsLive: true, StartedAt: startedAtPtr, UptimeMinutes: uptimePtr}
	if live.Stream.Title != "" {
		title := live.Stream.Title
		info.Title = &title
	}
	if live.Stream.GameName != "" {
		game := live.Stream.GameName
		info.GameName = &game
	}
	viewers := float64(live.Stream.ViewerCount)
	info.ViewerCount = &viewers
	return info
}

func getChannelEmoteNames(ctx context.Context, deps *Deps, channelID string) []string {
	if channelID == "" || deps == nil || deps.Emotes == nil {
		return nil
	}
	names, err := deps.Emotes.EmoteNames(ctx, channelID)
	if err != nil {
		return nil
	}
	return names
}

func getMemoryContext(
	ctx context.Context,
	deps *Deps,
	channelID string,
	message string,
	userID string,
	planTier string,
	personality map[string]any,
) ChatMemoryContext {
	memoryContext := ChatMemoryContext{
		ChannelMemories:  []MemoryContextItem{},
		CurrentUserFacts: []MemoryContextItem{},
	}
	if deps == nil || deps.Memories == nil {
		return memoryContext
	}
	channelLimit, currentUserLimit := memoryContextLimitsForTier(planTier)
	policyMap := memoryPolicyMap(personality)
	effectivePolicy := memory.MemoryPolicySettings{
		AllowSensitiveMemories:      policyBool(policyMap, "allowSensitiveMemories", false),
		AllowUserPreferenceMemories: policyBool(policyMap, "allowUserPreferenceMemories", true),
		AllowRunningJokes:           policyBool(policyMap, "allowRunningJokes", true),
	}
	skipUserFacts := policyExplicitFalse(policyMap, "allowUserPreferenceMemories")

	channelResult := retrieveChannelMemoryContext(ctx, deps, RetrieveMemoryParams{
		ChannelID:    channelID,
		Query:        message,
		Limit:        channelLimit,
		SubjectScope: "any",
	})

	var currentFacts []KnownUserFact
	if !skipUserFacts {
		facts, err := deps.Memories.KnownUserFacts(ctx, channelID, userID, currentUserLimit, effectivePolicy.AllowSensitiveMemories)
		if err != nil {
			deps.logError(ctx, "chat.memoryRetrieval", "chat.memoryRetrieval failed", map[string]any{
				"function":  "chat.memoryRetrieval",
				"error":     "chat.memoryRetrieval failed",
				"err":       boundFieldText(err.Error(), 256),
				"channelID": channelID,
			}, platform.LogDestinationBoth, channelID)
			return memoryContext
		}
		currentFacts = facts
	} else {
		currentFacts = []KnownUserFact{}
	}

	channelMemories := make([]MemoryContextItem, 0)
	if !channelResult.Error {
		candidates := make([]memory.MemoryCandidate, 0, len(channelResult.Items))
		for _, item := range channelResult.Items {
			candidates = append(candidates, memory.MemoryCandidate{MemoryID: item.MemoryID, Score: item.Score})
		}
		validated, err := deps.Memories.ValidateMemories(ctx, channelID, candidates, channelLimit, effectivePolicy)
		if err != nil {
			deps.logError(ctx, "chat.memoryRetrieval", "chat.memoryRetrieval failed", map[string]any{
				"function":  "chat.memoryRetrieval",
				"error":     "chat.memoryRetrieval failed",
				"err":       boundFieldText(err.Error(), 256),
				"channelID": channelID,
			}, platform.LogDestinationBoth, channelID)
			return memoryContext
		}
		for _, item := range validated {
			score := item.Score
			channelMemories = append(channelMemories, MemoryContextItem{
				MemoryID:        item.MemoryID,
				Type:            item.MemoryType,
				Summary:         item.Summary,
				SubjectUsername: item.SubjectUsername,
				RelevanceScore:  &score,
			})
		}
	}
	currentUserFacts := make([]MemoryContextItem, 0, len(currentFacts))
	for _, fact := range currentFacts {
		currentUserFacts = append(currentUserFacts, MemoryContextItem{
			MemoryID: fact.MemoryID,
			Type:     fact.MemoryType,
			Summary:  fact.Summary,
		})
	}
	memoryContext.ChannelMemories = channelMemories
	memoryContext.CurrentUserFacts = currentUserFacts

	memoryIDs := make([]string, 0, len(channelMemories)+len(currentUserFacts))
	for _, item := range channelMemories {
		memoryIDs = append(memoryIDs, item.MemoryID)
	}
	for _, item := range currentUserFacts {
		memoryIDs = append(memoryIDs, item.MemoryID)
	}
	deps.Memories.RecordMemoryUsage(ctx, channelID, memoryIDs)
	deps.debug(ctx, "chat.memoryRetrieval", "[AI Harness] Confirmed memory context retrieved", map[string]any{
		"message":              "[AI Harness] Confirmed memory context retrieved",
		"channelID":            channelID,
		"channelMemoryCount":   len(channelMemories),
		"currentUserFactCount": len(currentUserFacts),
	}, platform.LogDestinationConsole, channelID)
	return memoryContext
}

func serializeLastResponse(content string, usageValue any, hasUsage bool, model string, now time.Time) (string, error) {
	payload := map[string]any{
		"messageData": map[string]any{"content": content},
		"model":       model,
		"timestamp":   wire.FormatISO(now),
	}
	if hasUsage {
		payload["usageData"] = usageValue
	}
	encoded, err := marshalJSONNoEscape(payload)
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}

func resultSuccess(encoded []byte) bool {
	var parsed map[string]any
	if err := json.Unmarshal(encoded, &parsed); err != nil {
		return false
	}
	success, _ := parsed["success"].(bool)
	return success
}

// Chat runs the command-path unified AI harness mirrored from ai.ts.
func (s *Service) Chat(ctx context.Context, options ServiceChatOptions) (RouterResponse, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if s == nil || s.deps == nil {
		return RouterResponse{}, errors.New("commandai: service is not configured")
	}
	deps := s.deps
	if deps.Cache == nil {
		return RouterResponse{}, errCacheUnavailable
	}
	channelID := options.ChannelID
	message := options.Message
	streamerOption := options.Streamer
	tags := options.Tags
	disableTools := options.DisableTools
	invocation := options.Invocation
	if invocation == "" {
		invocation = "chat"
	}
	if err := ctx.Err(); err != nil {
		return RouterResponse{}, err
	}
	isExhausted, err := isAiCreditsExhausted(ctx, deps, channelID)
	if err != nil {
		return RouterResponse{}, err
	}
	var streamerData *Streamer
	if deps.Accounts != nil {
		found, lookupErr := deps.Accounts.GetTwitchAccount(ctx, channelID)
		if lookupErr != nil {
			if ctx.Err() != nil {
				return RouterResponse{}, ctx.Err()
			}
		} else {
			streamerData = found
		}
	}
	effectivePersonality, err := getChannelPersonality(ctx, deps, channelID, streamerData)
	if err != nil {
		return RouterResponse{}, err
	}
	if invocation == "chat" {
		if effectivePersonality != nil {
			if enabled, ok := effectivePersonality["enabled"].(bool); ok && !enabled {
				return RouterResponse{Error: true, Message: "AI chat responses are disabled for this channel"}, nil
			}
		}
	}
	selectedModel := selectChatModel(streamerOption.PlanTier, isExhausted)
	maxTokens := getTokenLimit(selectedModel)
	now := deps.rawClock().Now()
	sessionID := uuidV7(now)
	traceID := uuidV7(now)
	growthTally := newAiGrowthTally()
	requested := false

	formattedBadges := formatBadges(tags.Badges).FormattedBadges
	username := firstNonEmpty(tags.Username, tags.ChatterUserName, tags.ChatterUserLogin, "Anonymous")
	userID := firstNonEmpty(tags.ChatterUserID, tags.UserID, tags.ID)
	promptUserContext := PromptUserContext{Username: username, Badges: formattedBadges}
	usageActor := usageActorFromTags(tags)

	liveHistory := make([]ChatContextMessage, 0, len(options.History))
	for _, item := range options.History {
		liveHistory = append(liveHistory, ChatContextMessage{
			Source:    "live",
			Timestamp: item.Timestamp,
			Badges:    item.Badges,
			Username:  item.Username,
			Message:   item.Message,
		})
	}
	threadHistory := make([]ChatContextMessage, 0, len(options.ThreadHistory))
	for _, item := range options.ThreadHistory {
		threadHistory = append(threadHistory, ChatContextMessage{
			Role:            item.Role,
			Source:          "thread",
			SourceMessageID: item.SourceMessageID,
			Timestamp:       item.Timestamp,
			Badges:          item.Badges,
			Username:        item.Username,
			Message:         item.Message,
		})
	}

	learningConfig := learningConfigMap(effectivePersonality)
	semanticEnabled := semanticFlag(learningConfig, "semanticChatHistoryEnabled", true)
	semanticHistory := make([]ChatContextMessage, 0)
	if semanticEnabled {
		effectiveLimit := getEffectiveSemanticLimit(streamerOption.PlanTier, semanticLimit(learningConfig))
		primary := semanticScore(learningConfig, "semanticChatHistoryPrimaryMinScore", PrimaryMinScore)
		fallback := semanticScore(learningConfig, "semanticChatHistoryFallbackMinScore", FallbackMinScore)
		semanticResult := retrieveSemanticChatContext(ctx, deps, SemanticChatParams{
			ChannelID:        channelID,
			Query:            message,
			Limit:            effectiveLimit,
			PrimaryMinScore:  primary,
			FallbackMinScore: fallback,
		})
		if !semanticResult.Error && len(semanticResult.Items) > 0 {
			for _, item := range semanticResult.Items {
				score := item.Score
				semanticHistory = append(semanticHistory, ChatContextMessage{
					Source:           "semantic",
					Timestamp:        item.Timestamp,
					Badges:           "",
					Username:         item.Username,
					Message:          item.Message,
					RelevanceScore:   &score,
					HasRelevanceData: true,
				})
			}
			deps.debug(ctx, "chat.semanticRetrieval", "[AI Harness] Semantic chat history retrieved", map[string]any{
				"message":       "[AI Harness] Semantic chat history retrieved",
				"channelID":     channelID,
				"semanticCount": len(semanticHistory),
				"liveCount":     len(liveHistory),
			}, platform.LogDestinationConsole, channelID)
		}
	}

	memoryContext := getMemoryContext(ctx, deps, channelID, message, userID, streamerOption.PlanTier, effectivePersonality)
	backgroundLimit := getBackgroundHistoryLimitForTier(streamerOption.PlanTier)
	chatHistory := mergeChatHistories(threadHistory, liveHistory, semanticHistory, backgroundLimit)

	streamContext := getAIStreamContext(ctx, deps, channelID)
	emoteNames := getChannelEmoteNames(ctx, deps, channelID)
	systemMessages := constructChatSystemMessages(
		streamerData,
		effectivePersonality,
		promptUserContext,
		message,
		chatHistory,
		nil,
		memoryContext,
		streamContext,
		emoteNames,
		!disableTools,
	)
	messages := mapToPromptMessages(systemMessages)

	toolDefinitions := []any{}
	if !disableTools {
		toolDefinitions = getToolDefinitions()
	}
	allowedTools := make(map[string]bool)
	for _, definition := range toolDefinitions {
		if name := toolDefinitionName(definition); name != "" {
			allowedTools[name] = true
		}
	}
	providerRound := 0
	toolCallCount := 0
	astParserAttempts := 0

	toolStreamer := streamerOption
	if streamerData != nil {
		toolStreamer = *streamerData
	}

	for toolCallCount < MaxToolCalls {
		if err := ctx.Err(); err != nil {
			return RouterResponse{}, err
		}
		roundID := traceID
		if !requested {
			requested = true
			recordAiRequested(ctx, deps, channelID, traceID)
		}
		_ = providerRound
		data, callErr := callOpenRouter(ctx, deps, selectedModel, messages, toolDefinitions, channelID, maxTokens, sessionID, traceID, nil)
		if callErr != nil {
			return RouterResponse{}, callErr
		}
		if jsTruthy(data["error"]) {
			extracted := extractOpenRouterError(data)
			deps.logError(ctx, "aiHarness", "OpenRouter API error", map[string]any{
				"function": "aiHarness",
				"error":    "OpenRouter API error",
				"extractedError": map[string]any{
					"message": extracted.Message,
					"type":    extracted.Type,
					"code":    extracted.Code,
					"status":  extracted.Status,
				},
				"sessionId": sessionID,
				"traceId":   traceID,
				"model":     selectedModel,
				"channelId": channelID,
			}, platform.LogDestinationBoth, channelID)
			messageText := extracted.Message
			if messageText == "" {
				messageText = "API error occurred"
			}
			status := 0
			if extracted.Status != nil {
				status = *extracted.Status
			} else if value, ok := statusNumber(data["status"]); ok {
				status = value
			}
			errorType := extracted.Type
			if errorType == "" {
				errorType = extracted.Code
			}
			if errorType == "" {
				errorType = "api_error"
			}
			return RouterResponse{Error: true, Message: messageText, Status: status, Type: errorType}, nil
		}

		assistantMessage := firstAssistantMessage(data)
		if assistantMessage != nil {
			existingToolCalls := toArray(assistantMessage["tool_calls"])
			content, hasContent := assistantMessage["content"]
			contentString, isContentString := content.(string)
			if len(existingToolCalls) == 0 && hasContent && isContentString && strings.Contains(contentString, DSMLToolCallsMarker) {
				recovered := recoverDsmlToolCalls(contentString, deps.rawClock().Now().UnixMilli())
				cleaned := stripDsmlMarkup(contentString)
				if len(recovered) > 0 {
					names := make([]string, 0, len(recovered))
					for _, call := range recovered {
						names = append(names, call.Name)
					}
					deps.debug(ctx, "", "[AI Harness] Recovered DSML tool calls from content", map[string]any{
						"message":   "[AI Harness] Recovered DSML tool calls from content",
						"toolCalls": names,
						"sessionId": sessionID,
						"traceId":   traceID,
					}, platform.LogDestinationConsole, channelID)
					assistantMessage["tool_calls"] = toolCallsToMaps(recovered)
					if cleaned == "" {
						delete(assistantMessage, "content")
					} else {
						assistantMessage["content"] = cleaned
					}
				} else {
					deps.debug(ctx, "", "[AI Harness] Stripped unparseable DSML markup from content", map[string]any{
						"message":   "[AI Harness] Stripped unparseable DSML markup from content",
						"sessionId": sessionID,
						"traceId":   traceID,
					}, platform.LogDestinationConsole, channelID)
					assistantMessage["content"] = cleaned
				}
			}
		}

		toolCallsRaw := []any{}
		if assistantMessage != nil {
			toolCallsRaw = toArray(assistantMessage["tool_calls"])
		}
		hasToolCalls := !disableTools && assistantMessage != nil && len(toolCallsRaw) > 0

		usageValue, hasUsageKey := data["usage"]
		if hasUsageMap := toMap(usageValue); hasUsageMap != nil {
			reason := "harness_end"
			if hasToolCalls {
				reason = "harness_tools"
			}
			if err := trackUsage(ctx, deps, channelID, streamerOption, hasUsageMap, selectedModel, reason, roundID, sessionID, usageActor, growthTally); err != nil {
				return RouterResponse{}, err
			}
		}

		if !hasToolCalls {
			content := ""
			if assistantMessage != nil {
				if text, ok := assistantMessage["content"].(string); ok {
					content = text
				}
			}
			if channelID != "" {
				encoded, encodeErr := serializeLastResponse(content, usageValue, hasUsageKey, selectedModel, deps.rawClock().Now())
				if encodeErr != nil {
					return RouterResponse{}, encodeErr
				}
				if setErr := deps.Cache.Set(ctx, channelID+":chatbot:response:last", encoded, LastResponseTTL); setErr != nil {
					return RouterResponse{}, setErr
				}
			}
			recordAiAnswered(ctx, deps, channelID, traceID, growthTally)
			return RouterResponse{Error: false, Message: content}, nil
		}

		toolCalls, parseErr := parseToolCallsFromAssistant(assistantMessage)
		if parseErr != nil {
			return RouterResponse{}, parseErr
		}
		names := make([]string, 0, len(toolCalls))
		for _, call := range toolCalls {
			names = append(names, call.Name)
		}
		deps.debug(ctx, "", "[AI Harness] AI requested tool calls", map[string]any{
			"message":   "[AI Harness] AI requested tool calls",
			"toolCalls": names,
			"sessionId": sessionID,
			"traceId":   traceID,
		}, platform.LogDestinationConsole, channelID)
		messages = append(messages, assistantMessage)

		for _, toolCall := range toolCalls {
			toolCallCount++
			if toolCallCount >= MaxToolCalls {
				deps.debug(ctx, "", "[AI Harness] Max tool calls reached, stopping", map[string]any{
					"message":   "[AI Harness] Max tool calls reached, stopping",
					"sessionId": sessionID,
					"traceId":   traceID,
				}, platform.LogDestinationConsole, channelID)
				break
			}
			if err := ctx.Err(); err != nil {
				return RouterResponse{}, err
			}
			command := ""
			if argMap := toMap(toolCall.Arguments); argMap != nil {
				if text, ok := argMap["command"].(string); ok {
					command = jsTrim(text)
				}
			}
			_ = command
			if !allowedTools[toolCall.Name] {
				encoded, _ := marshalJSONNoEscape(map[string]any{"success": false, "error": "Tool or action unavailable for this request"})
				messages = append(messages, map[string]any{
					"role":         "tool",
					"tool_call_id": toolCall.ID,
					"content":      string(encoded),
				})
				continue
			}
			toolContext := ToolContext{
				ChannelID: channelID,
				Streamer:  toolStreamer,
				Username:  username,
				UserID:    userID,
				Tags:      tags,
				Origin:    "",
			}
			if toolCall.Name == "AST_PARSER" {
				astParserAttempts++
				if astParserAttempts > MaxASTAttempts {
					encoded, _ := marshalJSONNoEscape(map[string]any{
						"success": false,
						"error":   "AST command attempts exhausted for this turn. Do not retry the AST_PARSER tool again. Respond to the user normally and explain the action could not be completed.",
					})
					messages = append(messages, map[string]any{
						"role":         "tool",
						"tool_call_id": toolCall.ID,
						"content":      string(encoded),
					})
					deps.debug(ctx, "", "[AI Harness] AST_PARSER budget exhausted, refusing retry", map[string]any{
						"message":   "[AI Harness] AST_PARSER budget exhausted, refusing retry",
						"sessionId": sessionID,
						"traceId":   traceID,
						"attempts":  astParserAttempts,
					}, platform.LogDestinationConsole, channelID)
					continue
				}
			}
			result := s.executeTool(ctx, toolCall.Name, toolCall.Arguments, toolContext)
			encodedResult, encodeErr := marshalJSONNoEscape(result)
			if encodeErr != nil {
				return RouterResponse{}, encodeErr
			}
			messages = append(messages, map[string]any{
				"role":         "tool",
				"tool_call_id": toolCall.ID,
				"content":      string(encodedResult),
			})
			deps.debug(ctx, "", "[AI Harness] Tool executed", map[string]any{
				"message":   "[AI Harness] Tool executed",
				"toolName":  toolCall.Name,
				"success":   resultSuccess(encodedResult),
				"sessionId": sessionID,
				"traceId":   traceID,
			}, platform.LogDestinationConsole, channelID)
		}
		if toolCallCount >= MaxToolCalls {
			break
		}
	}

	deps.debug(ctx, "", "[AI Harness] Max tool calls exceeded, making final request", map[string]any{
		"message":   "[AI Harness] Max tool calls exceeded, making final request",
		"sessionId": sessionID,
		"traceId":   traceID,
	}, platform.LogDestinationConsole, channelID)
	if err := ctx.Err(); err != nil {
		return RouterResponse{}, err
	}
	finalData, finalErr := callOpenRouter(ctx, deps, selectedModel, messages, []any{}, channelID, maxTokens, sessionID, traceID, nil)
	if finalErr != nil {
		return RouterResponse{}, finalErr
	}
	if jsTruthy(finalData["error"]) {
		extracted := extractOpenRouterError(finalData)
		deps.logError(ctx, "aiHarness.final", "OpenRouter API error after tool execution", map[string]any{
			"function": "aiHarness.final",
			"error":    "OpenRouter API error after tool execution",
			"extractedError": map[string]any{
				"message": extracted.Message,
				"type":    extracted.Type,
				"code":    extracted.Code,
				"status":  extracted.Status,
			},
			"sessionId": sessionID,
			"traceId":   traceID,
			"model":     selectedModel,
			"channelId": channelID,
		}, platform.LogDestinationBoth, channelID)
		messageText := extracted.Message
		if messageText == "" {
			messageText = "AI error after tool execution"
		}
		status := 0
		if extracted.Status != nil {
			status = *extracted.Status
		} else if value, ok := statusNumber(finalData["status"]); ok {
			status = value
		}
		return RouterResponse{Error: true, Message: messageText, Status: status}, nil
	}
	finalContent := stripDsmlMarkup(assistantContent(finalData))
	if finalUsage := mapField(finalData, "usage"); finalUsage != nil {
		if err := trackUsage(ctx, deps, channelID, streamerOption, finalUsage, selectedModel, "harness_end", traceID, sessionID, usageActor, growthTally); err != nil {
			return RouterResponse{}, err
		}
	}
	recordAiAnswered(ctx, deps, channelID, traceID, growthTally)
	return RouterResponse{Error: false, Message: finalContent}, nil
}
