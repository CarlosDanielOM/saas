package memory

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"time"

	"dimacron/internal/doc"
	"dimacron/internal/platform"
)

const openRouterMaxResponseBytes = 16 << 20

// DecisionStore resolves the channel streamer account and personality doc.
type DecisionStore interface {
	GetStreamerAccount(ctx context.Context, channelID string) (*StreamerAccount, error)
	FindPersonality(ctx context.Context, channelID string) (map[string]any, error)
}

// Decider owns stream summary generation via OpenRouter.
type Decider struct {
	env        *platform.Env
	store      DecisionStore
	http       platform.Doer
	vars       platform.Vars
	clock      platform.Clock
	now        func() time.Time
	maxActions int
	SendUsage  func(ctx context.Context, usage platform.AIUsage) error
}

// NewDecider creates the OpenRouter summary decider bound to env and store.
func NewDecider(env *platform.Env, store DecisionStore) *Decider {
	vars := platform.Vars(platform.OSVars{})
	var doer platform.Doer
	if env != nil {
		if env.Vars != nil {
			vars = env.Vars
		}
		doer = env.HTTP
	}
	clock := platform.ClockOf(env)
	decider := &Decider{
		env:        env,
		store:      store,
		http:       doer,
		vars:       vars,
		clock:      clock,
		now:        clock.Now,
		maxActions: MaxSummaryActions(vars),
	}
	return decider
}

// BackgroundSummaryModel mirrors getBackgroundSummaryModel.
func BackgroundSummaryModel(planTier string) string {
	switch planTier {
	case "pro":
		return BackgroundModelPro
	case "premium":
		return BackgroundModelPremium
	default:
		return BackgroundModelFree
	}
}

// ProviderRestriction mirrors getProviderRestriction.
func ProviderRestriction(model string) []string {
	if model == ProSummaryModelID {
		return []string{"deepseek"}
	}
	return nil
}

// SummaryMaxTokens resolves the per-model max output token budget.
func SummaryMaxTokens(model string) int {
	if value, ok := map[string]int{
		ProSummaryModelID:   ProSummaryMaxTokens,
		FlashSummaryModelID: ProSummaryMaxTokens,
	}[model]; ok {
		return value
	}
	return BackgroundSummaryMaxTokens
}

func (d *Decider) log(ctx context.Context, level, message string, fields map[string]any) {
	if d == nil || d.env == nil || d.env.Log == nil {
		return
	}
	channelID := ""
	if fields != nil {
		channelID = doc.String(fields, "channelID")
	}
	_ = d.env.Log.Log(ctx, level, "stream_memory", message, fields, platform.LogOptions{
		Destination: platform.LogDestinationBoth,
		ChannelID:   channelID,
	})
}

type openRouterMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type openRouterResponseFormat struct {
	Type       string `json:"type"`
	JSONSchema any    `json:"json_schema"`
}

type openRouterProvider struct {
	Only []string `json:"only"`
}

type openRouterRequest struct {
	Model          string                   `json:"model"`
	Messages       []openRouterMessage      `json:"messages"`
	ResponseFormat openRouterResponseFormat `json:"response_format"`
	MaxTokens      int                      `json:"max_tokens"`
	User           string                   `json:"user"`
	Provider       *openRouterProvider      `json:"provider,omitempty"`
}

type attemptHTTPResult struct {
	OK       bool
	Response map[string]any
	Error    string
}

type attemptSpec struct {
	Model          string
	IsFallback     bool
	WithCorrection bool
	PreviousError  string
}

type attemptLog struct {
	Model        string
	TryIndex     int
	IsFallback   bool
	Phase        string
	Error        string
	RawSnippet   string
	ActionsRaw   int
	ActionsValid int
}

func (d *Decider) callOpenRouter(ctx context.Context, model, systemPrompt string, userPayload any, context *StreamSummaryContext) attemptHTTPResult {
	encodedPayload, err := marshalJSONNoEscape(userPayload)
	if err != nil {
		return attemptHTTPResult{OK: false, Error: err.Error()}
	}
	body := openRouterRequest{
		Model: model,
		Messages: []openRouterMessage{
			{Role: "system", Content: systemPrompt},
			{Role: "user", Content: string(encodedPayload)},
		},
		ResponseFormat: openRouterResponseFormat{
			Type:       "json_schema",
			JSONSchema: StreamSummaryJSONSchema,
		},
		MaxTokens: SummaryMaxTokens(model),
		User:      context.ChannelID,
	}
	if only := ProviderRestriction(model); len(only) > 0 {
		body.Provider = &openRouterProvider{Only: only}
	}
	encodedBody, err := marshalJSONNoEscape(body)
	if err != nil {
		return attemptHTTPResult{OK: false, Error: err.Error()}
	}
	apiKey := ""
	if d.vars != nil {
		apiKey = d.vars.Get("OPENROUTER_API_KEY")
	}
	options := fetchRetryOptions{
		retries: OpenRouterRetries,
		delays:  []time.Duration{15 * time.Second, 30 * time.Second, 60 * time.Second},
		timeout: OpenRouterTimeout,
		retryOn: map[int]bool{429: true, 500: true, 502: true, 503: true, 504: true},
	}
	resp, err := requestWithRetry(ctx, d.clock, d.http, http.MethodPost, OpenRouterChatURL, map[string]string{
		"Content-Type":  "application/json",
		"Authorization": "Bearer " + apiKey,
		"HTTP-Referer":  "https://domdimabot.com",
		"X-Title":       "DomDimaBot",
	}, encodedBody, options)
	if err != nil {
		return attemptHTTPResult{OK: false, Error: err.Error()}
	}
	defer resp.Body.Close()
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, openRouterMaxResponseBytes+1))
	if readErr != nil {
		return attemptHTTPResult{OK: false, Error: readErr.Error()}
	}
	if len(raw) > openRouterMaxResponseBytes {
		return attemptHTTPResult{OK: false, Error: "OpenRouter response body exceeds limit"}
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return attemptHTTPResult{OK: false, Error: err.Error()}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || doc.Get(payload, "error") != nil {
		errorMessage := ""
		if errorObject := doc.Map(payload, "error"); errorObject != nil {
			errorMessage = doc.String(errorObject, "message")
		}
		if errorMessage == "" {
			errorMessage = doc.String(payload, "message")
		}
		if errorMessage == "" {
			errorMessage = fmt.Sprintf("OpenRouter HTTP %d", resp.StatusCode)
		}
		return attemptHTTPResult{OK: false, Error: errorMessage}
	}
	return attemptHTTPResult{OK: true, Response: payload}
}

func personaInfoFromDoc(personality map[string]any) struct {
	Mode        string
	TonePreset  string
	Personality string
} {
	var result struct {
		Mode        string
		TonePreset  string
		Personality string
	}
	result.Mode = "original"
	result.TonePreset = "balanced"
	result.Personality = ""
	if personality == nil {
		return result
	}
	var activeProfile map[string]any
	profiles := doc.Array(personality, "profiles")
	activeID := doc.String(personality, "activeProfileId")
	for _, item := range profiles {
		profile := doc.Map(item)
		if profile == nil {
			continue
		}
		if profileID := doc.String(profile, "profileID"); profileID == activeID {
			activeProfile = profile
			break
		}
	}
	if activeProfile == nil && len(profiles) > 0 {
		activeProfile = doc.Map(profiles[0])
	}
	if activeProfile != nil {
		if value := doc.String(activeProfile, "personaMode"); value != "" {
			result.Mode = value
		}
		if value := doc.String(activeProfile, "tonePreset"); value != "" {
			result.TonePreset = value
		}
		if value := doc.String(activeProfile, "personality"); value != "" {
			result.Personality = value
		}
	}
	if doc.String(activeProfile, "personaMode") == "" {
		if value := doc.String(personality, "personaMode"); value != "" {
			result.Mode = value
		}
	}
	if doc.String(activeProfile, "tonePreset") == "" {
		if value := doc.String(personality, "tonePreset"); value != "" {
			result.TonePreset = value
		}
	}
	if doc.String(activeProfile, "personality") == "" {
		if value := doc.String(personality, "personality"); value != "" {
			result.Personality = value
		}
	}
	return result
}

func buildSystemPrompt(context *StreamSummaryContext, previousError, previousModel string) string {
	language := "English"
	if context.Language == "es" {
		language = "Spanish"
	}
	memoryLines := make([]string, 0, len(context.ExistingMemories))
	for _, memory := range context.ExistingMemories {
		memoryLines = append(memoryLines, fmt.Sprintf("- [%s] %s: %s", memory.Type, memory.Summary, memory.Content))
	}
	approved := "(No approved memories yet - be proactive in creating new ones)"
	if len(context.ExistingMemories) > 0 {
		approved = strings.Join(memoryLines, "\n")
	}
	archivedLines := make([]string, 0, len(context.ArchivedMemories))
	for _, memory := range context.ArchivedMemories {
		archivedLines = append(archivedLines, fmt.Sprintf("- [%s] %s", memory.Type, memory.Summary))
	}
	archived := "(No archived memories)"
	if len(context.ArchivedMemories) > 0 {
		archived = strings.Join(archivedLines, "\n")
	}
	basePrompt := `You are a stream memory curator.
Your job is to identify and capture valuable knowledge from this stream that should be remembered for future interactions.

OUTPUT FORMAT: Your response must validate against the JSON schema provided via response_format.json_schema. The schema requires:
- "summary": { "headline": string, "recap": string, "highlights": string[] }
- "actions": array of memory action objects with "action" (one of: create, edit, archive, delete, noop), and contextual fields (type, summary, content, confidence, risk, reason, evidence)

CRITICAL: Generate ALL content (summary, headline, recap, highlights, memory content, summaries) in ` + language + `.
All text output must be in ` + language + `.

CRITICAL CONCEPT - What Makes a Valuable Memory:
Memories are facts, jokes, preferences, or lore that help you understand the channel and reference past events naturally in future conversations. A good memory is something YOU would want to know if you joined the channel for the first time, or something the streamer would want their AI to remember about their community.

MEMORY TYPES (use the "type" field with one of these exact strings):
- "channel_lore": Important events, traditions, recurring themes
- "running_joke": Jokes that get referenced repeatedly
- "known_user_fact": Notable facts about specific users
- "preference": Streamer preferences, habits, likes/dislikes
- "boundary": Topics or behaviors to avoid

RISK VALUES (use the "risk" field with one of: "low", "medium", "high").

APPROVED MEMORIES (golden examples):
These are memories the streamer has already confirmed as valuable. Use them as benchmarks for quality and relevance:
` + approved + `

ARCHIVED MEMORIES (lower priority context):
These are old memories for additional reference. Not all passed review or may be outdated:
` + archived + `

YOUR TASK:
1. Create memories for genuinely noteworthy moments from this stream
2. Update existing memories if facts changed or evolved
3. Archive memories that are no longer relevant or accurate
4. Delete memories that are clearly wrong (requires very high confidence)

RULES:
- If no approved memories exist: CREATE PROACTIVELY, don't wait for obvious changes - capture anything noteworthy
- If approved memories exist: use them as benchmarks for quality and relevance
- Keep actions HIGH SIGNAL — only propose memories that would genuinely help future conversations
- For create actions: include type, summary, content, confidence (0.5-1.0), risk (low/medium/high), reason, evidence
- For archive/delete: include targetMemoryId, confidence, reason, evidence
- summary.headline: short title under 120 characters
- summary.recap: short paragraph summarizing the stream
- summary.highlights: 2-6 bullet-style strings of key moments
`
	if previousError != "" {
		return basePrompt + "\n\nCORRECTION FROM PREVIOUS ATTEMPT:\nYour previous response on model \"" +
			previousModel + "\" failed validation: " + previousError +
			"\n\nYou MUST return a JSON object that strictly conforms to the schema. Do NOT include any prose, markdown fences, or commentary before or after the JSON. Output only the JSON object."
	}
	return basePrompt
}

func fallbackOutput(context *StreamSummaryContext) *SummaryOutput {
	highlights := make([]string, 0, 4)
	highlights = append(highlights, fmt.Sprintf("Stream lasted %s minutes with peak %s viewers.",
		FormatJSNumber(context.Session.DurationMinutes), FormatJSNumber(context.Session.PeakViewers)))
	if context.Session.Subs > 0 || context.Session.Follows > 0 || context.Session.Bits > 0 {
		highlights = append(highlights, fmt.Sprintf("Session gains: %s subs, %s follows, %s bits.",
			FormatJSNumber(context.Session.Subs), FormatJSNumber(context.Session.Follows), FormatJSNumber(context.Session.Bits)))
	}
	if len(context.SampledChatMessages) > 0 {
		first := context.SampledChatMessages[0]
		highlights = append(highlights, fmt.Sprintf("Chat sample started with %s: %s", first.Username, trimRuneLimit(first.Message, 90)))
	}
	if len(highlights) > 4 {
		highlights = highlights[:4]
	}
	channel := context.Session.Channel
	if channel == "" {
		channel = context.ChannelID
	}
	return &SummaryOutput{
		Summary: SummaryText{
			Headline:   "Stream summary for " + channel,
			Recap:      "No high-confidence automatic memory actions were generated, but the stream summary was captured successfully.",
			Highlights: highlights,
		},
		Actions: []MemoryAction{},
	}
}

// ProviderReportedCostUSD mirrors providerReportedCostUsd in polarsh.ts.
func ProviderReportedCostUSD(usage map[string]any) *float64 {
	if usage == nil {
		return nil
	}
	amount := func(value any) *float64 {
		number, ok := jsonNumber(value)
		if !ok || number < 0 || math.IsNaN(number) || math.IsInf(number, 0) {
			return nil
		}
		return &number
	}
	details := doc.Map(usage, "cost_details")
	prompt := amount(doc.Get(details, "upstream_inference_prompt_cost"))
	completion := amount(doc.Get(details, "upstream_inference_completions_cost"))
	if prompt != nil || completion != nil {
		sum := 0.0
		if prompt != nil {
			sum += *prompt
		}
		if completion != nil {
			sum += *completion
		}
		rounded := platform.RoundJS(sum*1e12) / 1e12
		return &rounded
	}
	if upstream := amount(doc.Get(details, "upstream_inference_cost")); upstream != nil {
		return upstream
	}
	return amount(doc.Get(usage, "cost"))
}

func firstTruthyNumber(values ...any) float64 {
	for _, value := range values {
		number := JSNumberFromAny(value)
		if number != 0 && !math.IsNaN(number) {
			return number
		}
	}
	return 0
}

func (d *Decider) recordUsage(ctx context.Context, streamer *StreamerAccount, context *StreamSummaryContext, mode string, lastResponse map[string]any, finalModel string) {
	if lastResponse == nil || streamer == nil || streamer.PolarSHCustomerID == "" {
		return
	}
	usageData := doc.Map(lastResponse, "usage")
	if usageData == nil {
		return
	}
	actualCost := firstTruthyNumber(
		doc.Get(usageData, "cost"),
		doc.Get(usageData, "upstream_inference_cost"),
		firstTruthyNumber(doc.Get(usageData, "upstream_inference_prompt_cost"), 0)+
			firstTruthyNumber(doc.Get(usageData, "upstream_inference_completions_cost"), 0),
	)
	if actualCost <= 0 {
		return
	}
	reason := "monthly_summary"
	switch mode {
	case "stream_offline":
		reason = "stream_summary"
	case "weekly_maintenance":
		reason = "weekly_summary"
	}
	resourceID := context.Session.StreamID
	if resourceID == "" {
		resourceID = context.Session.ID
	}
	var receiptCost any
	if reported := ProviderReportedCostUSD(usageData); reported != nil {
		receiptCost = *reported
	} else {
		receiptCost = nil
	}
	llmUsage := platform.LLMUsage{
		Model:            finalModel,
		PromptTokens:     int(doc.Int(usageData, "prompt_tokens")),
		CompletionTokens: int(doc.Int(usageData, "completion_tokens")),
		TotalTokens:      int(doc.Int(usageData, "total_tokens")),
	}
	usage := platform.AIUsage{
		CustomerID:      streamer.PolarSHCustomerID,
		ChannelID:       context.ChannelID,
		Reason:          reason,
		ProviderCostUSD: &actualCost,
		LLM:             &llmUsage,
		Usage: map[string]any{
			"requestId":    context.Session.ID,
			"source":       mode,
			"provider":     "openrouter",
			"resourceType": "llm_generation",
			"resourceId":   resourceID,
			"receipt":      map[string]any{"costUsd": receiptCost},
		},
	}
	var err error
	if d.SendUsage != nil {
		err = d.SendUsage(ctx, usage)
	} else if d.env != nil && d.env.Polar != nil {
		_, err = d.env.Polar.SendAIUsage(ctx, usage)
	}
	if err != nil {
		d.log(ctx, platform.LogLevelWarn, "[STREAM DECIDER] Failed to track PolarSH usage", map[string]any{
			"step":      "DECIDER_POLARSH_FAILED",
			"channelID": context.ChannelID,
			"error":     err.Error(),
		})
	}
}

type summaryUserPayload struct {
	Mode      string         `json:"mode"`
	ChannelID string         `json:"channelID"`
	Session   SessionSummary `json:"session"`
	Persona   struct {
		Mode        string `json:"mode"`
		TonePreset  string `json:"tonePreset"`
		Personality string `json:"personality"`
	} `json:"persona"`
	SampledChatMessages []SampledChatMessage    `json:"sampledChatMessages"`
	Snapshots           []SnapshotSummary       `json:"snapshots"`
	ExistingMemories    []ExistingMemorySummary `json:"existingMemories"`
	ArchivedMemories    []ExistingMemorySummary `json:"archivedMemories"`
}

// GenerateStreamSummaryDecision mirrors generateStreamSummaryDecision.
func (d *Decider) GenerateStreamSummaryDecision(ctx context.Context, context *StreamSummaryContext, mode string) DecisionResult {
	var streamer *StreamerAccount
	personalityDoc := map[string]any(nil)
	primaryModel := ""
	persona := struct {
		Mode        string
		TonePreset  string
		Personality string
	}{Mode: "original", TonePreset: "balanced", Personality: ""}

	result, err := func() (DecisionResult, error) {
		if d.store != nil {
			account, accountErr := d.store.GetStreamerAccount(ctx, context.ChannelID)
			if accountErr == nil {
				streamer = account
			}
			personality, personalityErr := d.store.FindPersonality(ctx, context.ChannelID)
			if personalityErr != nil {
				return DecisionResult{}, personalityErr
			}
			personalityDoc = personality
		}
		isProUser := streamer != nil && streamer.PlanTier == "pro"
		primaryModel = BackgroundSummaryModel("")
		if streamer != nil {
			primaryModel = BackgroundSummaryModel(streamer.PlanTier)
		}
		persona = personaInfoFromDoc(personalityDoc)
		persona.Mode = strings.TrimSpace(persona.Mode)
		persona.TonePreset = strings.TrimSpace(persona.TonePreset)
		persona.Personality = strings.TrimSpace(persona.Personality)
		if persona.Mode == "" {
			persona.Mode = "original"
		}
		if persona.TonePreset == "" {
			persona.TonePreset = "balanced"
		}

		payload := summaryUserPayload{
			Mode:                mode,
			ChannelID:           context.ChannelID,
			Session:             context.Session,
			SampledChatMessages: context.SampledChatMessages,
			Snapshots:           context.Snapshots,
			ExistingMemories:    context.ExistingMemories,
			ArchivedMemories:    context.ArchivedMemories,
		}
		payload.Persona.Mode = persona.Mode
		payload.Persona.TonePreset = persona.TonePreset
		payload.Persona.Personality = persona.Personality
		if payload.SampledChatMessages == nil {
			payload.SampledChatMessages = []SampledChatMessage{}
		}
		if payload.Snapshots == nil {
			payload.Snapshots = []SnapshotSummary{}
		}
		if payload.ExistingMemories == nil {
			payload.ExistingMemories = []ExistingMemorySummary{}
		}
		if payload.ArchivedMemories == nil {
			payload.ArchivedMemories = []ExistingMemorySummary{}
		}

		fallbackModel := ""
		if isProUser {
			fallbackModel = BackgroundModelFallback
		}
		attemptQueue := []attemptSpec{{Model: primaryModel, IsFallback: false, WithCorrection: false}}
		attemptLogs := make([]attemptLog, 0, 4)
		var lastResponse map[string]any
		var successful *SummaryOutput
		finalModelUsed := primaryModel
		usedFallback := false

		for i := 0; i < len(attemptQueue); i++ {
			spec := attemptQueue[i]
			systemPrompt := buildSystemPrompt(context, func() string {
				if spec.WithCorrection {
					return spec.PreviousError
				}
				return ""
			}(), spec.Model)
			callResult := d.callOpenRouter(ctx, spec.Model, systemPrompt, payload, context)
			if !callResult.OK {
				attemptLogs = append(attemptLogs, attemptLog{
					Model:      spec.Model,
					TryIndex:   i,
					IsFallback: spec.IsFallback,
					Phase:      "http_error",
					Error:      callResult.Error,
				})
				d.log(ctx, platform.LogLevelWarn, "[STREAM DECIDER] OpenRouter call failed", map[string]any{
					"step":         "DECIDER_HTTP_ERROR",
					"channelID":    context.ChannelID,
					"model":        spec.Model,
					"isFallback":   spec.IsFallback,
					"error":        callResult.Error,
					"attemptIndex": i,
				})
				if fallbackModel != "" && !spec.IsFallback {
					attemptQueue = append(attemptQueue, attemptSpec{Model: fallbackModel, IsFallback: true, WithCorrection: false})
				}
				continue
			}
			lastResponse = callResult.Response
			rawContent := NormalizeText(doc.Get(callResult.Response, "choices", "0", "message", "content"))
			if rawContent == "" {
				attemptLogs = append(attemptLogs, attemptLog{
					Model:      spec.Model,
					TryIndex:   i,
					IsFallback: spec.IsFallback,
					Phase:      "parse",
					Error:      "Empty content from model",
				})
				d.log(ctx, platform.LogLevelWarn, "[STREAM DECIDER] Empty content from model", map[string]any{
					"step":         "DECIDER_EMPTY_CONTENT",
					"channelID":    context.ChannelID,
					"model":        spec.Model,
					"isFallback":   spec.IsFallback,
					"attemptIndex": i,
				})
				if fallbackModel != "" && !spec.IsFallback {
					attemptQueue = append(attemptQueue, attemptSpec{Model: fallbackModel, IsFallback: true, WithCorrection: false})
				}
				continue
			}
			parseResult := ParseStreamSummaryResponse(rawContent)
			if !parseResult.OK {
				phase := "schema"
				if parseResult.Phase == "json" {
					phase = "parse"
				}
				attemptLogs = append(attemptLogs, attemptLog{
					Model:      spec.Model,
					TryIndex:   i,
					IsFallback: spec.IsFallback,
					Phase:      phase,
					Error:      parseResult.Error,
					RawSnippet: parseResult.RawSnippet,
				})
				logMessage := "[STREAM DECIDER] Schema validation failed"
				if parseResult.Phase == "json" {
					logMessage = "[STREAM DECIDER] JSON parse failed"
				}
				d.log(ctx, platform.LogLevelWarn, logMessage, map[string]any{
					"step":         "DECIDER_PARSE_FAILED",
					"channelID":    context.ChannelID,
					"model":        spec.Model,
					"isFallback":   spec.IsFallback,
					"attemptIndex": i,
					"phase":        parseResult.Phase,
					"error":        parseResult.Error,
					"rawSnippet":   parseResult.RawSnippet,
				})
				if !spec.IsFallback && !spec.WithCorrection {
					attemptQueue = append(attemptQueue, attemptSpec{Model: spec.Model, IsFallback: false, WithCorrection: true, PreviousError: parseResult.Error})
				} else if fallbackModel != "" && !spec.IsFallback {
					attemptQueue = append(attemptQueue, attemptSpec{Model: fallbackModel, IsFallback: true, WithCorrection: false})
				} else if fallbackModel != "" && spec.IsFallback && !spec.WithCorrection {
					attemptQueue = append(attemptQueue, attemptSpec{Model: fallbackModel, IsFallback: true, WithCorrection: true, PreviousError: parseResult.Error})
				}
				continue
			}
			defaultHeadline := "Stream summary for " + context.Session.Channel
			if context.Session.Channel == "" {
				defaultHeadline = "Stream summary for " + context.ChannelID
			}
			sanitized := SanitizeStreamSummaryResponse(parseResult.Data, defaultHeadline, "No stream recap was generated by the model.", d.maxActions)
			attemptLogs = append(attemptLogs, attemptLog{
				Model:        spec.Model,
				TryIndex:     i,
				IsFallback:   spec.IsFallback,
				Phase:        "ok",
				ActionsRaw:   len(parseResult.Data.Actions),
				ActionsValid: len(sanitized.Actions),
			})
			successful = &sanitized
			finalModelUsed = spec.Model
			usedFallback = spec.IsFallback
			break
		}

		d.recordUsage(ctx, streamer, context, mode, lastResponse, finalModelUsed)

		if successful != nil {
			d.log(ctx, platform.LogLevelDebug, "[STREAM DECIDER] Decision successful", map[string]any{
				"step":            "DECIDER_SUCCESS",
				"channelID":       context.ChannelID,
				"model":           finalModelUsed,
				"usedFallback":    usedFallback,
				"attemptCount":    len(attemptLogs),
				"actionsValid":    len(successful.Actions),
				"highlightsCount": len(successful.Summary.Highlights),
			})
			return DecisionResult{
				Error:        false,
				Output:       &SummaryOutput{Summary: successful.Summary, Actions: successful.Actions},
				Model:        finalModelUsed,
				UsedFallback: usedFallback,
			}, nil
		}
		attemptMaps := make([]any, 0, len(attemptLogs))
		for _, entry := range attemptLogs {
			attemptMaps = append(attemptMaps, map[string]any{
				"model":      entry.Model,
				"tryIndex":   entry.TryIndex,
				"isFallback": entry.IsFallback,
				"phase":      entry.Phase,
				"error":      entry.Error,
				"rawSnippet": entry.RawSnippet,
			})
		}
		d.log(ctx, platform.LogLevelWarn, "[STREAM DECIDER] All attempts exhausted, returning fallback", map[string]any{
			"step":         "DECIDER_FALLBACK",
			"channelID":    context.ChannelID,
			"attemptCount": len(attemptLogs),
			"attempts":     attemptMaps,
		})
		return DecisionResult{
			Error:        true,
			Message:      fmt.Sprintf("All decider attempts failed. See logs for details. (Attempts: %d)", len(attemptLogs)),
			Output:       fallbackOutput(context),
			Model:        finalModelUsed,
			UsedFallback: usedFallback,
		}, nil
	}()
	if err != nil {
		if d.env != nil && d.env.Log != nil {
			_ = d.env.Log.Log(ctx, platform.LogLevelError, "stream_memory", "Error in generateStreamSummaryDecision", map[string]any{
				"step":      "DECIDER_EXCEPTION",
				"channelID": context.ChannelID,
				"mode":      mode,
				"error":     err.Error(),
				"timestamp": ISOString(d.now()),
			}, platform.LogOptions{Destination: platform.LogDestinationBoth, ChannelID: context.ChannelID})
		}
		return DecisionResult{
			Error:   true,
			Message: "Failed to generate stream summary decision",
			Output:  fallbackOutput(context),
		}
	}
	return result
}
