package functions

import (
	"context"
	"net/http"

	"dimacron/internal/ast"
	"dimacron/internal/platform"
)

type chatTTSInput struct {
	ChannelID     string
	RawMessage    string
	Source        string
	Redemption    bool
	PreferredMode string
	CloneName     string
	UserID        string
	UserLogin     string
	UserName      string
	UserLevel     int
	Language      string
	EmoteNames    []string
	HasEmoteNames bool
}

type chatTTSResult struct {
	Error   bool
	Message string
	Status  int
	Type    string
	Code    string
	Data    any
}

type chatTTSRequestedBy struct {
	UserID    string `json:"userID"`
	UserLogin string `json:"userLogin"`
	UserName  string `json:"userName"`
	UserLevel int    `json:"userLevel"`
}

type chatTTSMeta struct {
	Source       string `json:"source"`
	OriginalText string `json:"originalText"`
	SkipEmotes   bool   `json:"skipEmotes"`
	StripLinks   bool   `json:"stripLinks"`
}

type chatTTSPayload struct {
	Mode        string             `json:"mode"`
	Provider    string             `json:"provider"`
	Voice       string             `json:"voice,omitempty"`
	CloneName   string             `json:"cloneName,omitempty"`
	Text        string             `json:"text"`
	Language    string             `json:"language"`
	RequestedBy chatTTSRequestedBy `json:"requestedBy"`
	Meta        chatTTSMeta        `json:"meta"`
}

type chatTTSRefusal struct {
	ChannelID string
	Actor     ast.Actor
	Source    string
	Text      string
	Provider  string
	Message   string
	Status    int
	Code      string
}

type chatTTSDependencies struct {
	LoadSettings   func(ctx context.Context, env *platform.Env, channelID string) (chatTTSSettings, error)
	LoadEmoteNames func(ctx context.Context, env *platform.Env, channelID string) []string
	Request        func(ctx context.Context, env *platform.Env, channelID string, payload chatTTSPayload) chatTTSResult
	RecordRefusal  func(ctx context.Context, env *platform.Env, refusal chatTTSRefusal)
}

func chatProductionTTSDeps() chatTTSDependencies {
	return chatTTSDependencies{
		LoadSettings:   chatLoadTTSSettings,
		LoadEmoteNames: chatTTSGetEmoteNames,
		Request:        chatRequestTTS,
		RecordRefusal:  chatRecordTTSRefusal,
	}
}

func chatTTSResolveDisplayName(input chatTTSInput) string {
	if input.UserName != "" {
		return chatTrimJS(input.UserName)
	}
	if input.UserLogin != "" {
		return chatTrimJS(input.UserLogin)
	}
	return ""
}

func chatTTSRefusalActor(input chatTTSInput) ast.Actor {
	if input.UserID == "" && input.UserLogin == "" && input.UserName == "" {
		return ast.Actor{}
	}
	return ast.Actor{ID: input.UserID, Login: input.UserLogin, Name: input.UserName}
}

func chatTTSSource(input chatTTSInput) string {
	if input.Redemption {
		return "redemption"
	}
	if input.Source == "" {
		return "ast"
	}
	return input.Source
}

func chatTTSResolveMode(input chatTTSInput, settings chatTTSSettings) (string, string) {
	preferred := input.PreferredMode
	if preferred == "" {
		preferred = "default"
	}
	if preferred == "clone" {
		return "clone", "fish"
	}
	if preferred == "kokoro" || preferred == "speak" {
		return "speak", "kokoro"
	}
	if settings.Provider == "fish" {
		return "clone", "fish"
	}
	return "speak", settings.Provider
}

func chatQueueDefaultTTSRequest(
	ctx context.Context,
	env *platform.Env,
	input chatTTSInput,
	deps chatTTSDependencies,
	onProvider func(string),
) chatTTSResult {
	rawMessage := chatTrimJS(input.RawMessage)
	if rawMessage == "" {
		return chatTTSResult{Error: true, Message: "No message provided", Status: 400, Type: "error", Code: "empty_text"}
	}
	settings, err := deps.LoadSettings(ctx, env, input.ChannelID)
	if err != nil {
		return chatTTSResult{Error: true, Message: "Internal server error", Status: 500, Type: "error"}
	}
	if !settings.Enabled {
		return chatTTSResult{Error: true, Message: "TTS is disabled for this channel", Status: 403, Type: "error", Code: "tts_disabled"}
	}
	var emoteNames []string
	if input.HasEmoteNames {
		emoteNames = append([]string(nil), input.EmoteNames...)
	} else if settings.SkipEmotes {
		emoteNames = deps.LoadEmoteNames(ctx, env, input.ChannelID)
	} else {
		emoteNames = []string{}
	}
	mode, provider := chatTTSResolveMode(input, settings)
	if onProvider != nil {
		onProvider(provider)
	}
	filtered := chatFilterExpressiveTTSTags(rawMessage, provider, settings.ExpressiveTags, settings.FreeformTags)
	normalized := chatNormalizeTTSMessage(filtered, chatTTSNormalizeOptions{
		SkipEmotes:          settings.SkipEmotes,
		StripLinks:          settings.StripLinks,
		NormalizeWhitespace: settings.NormalizeWhitespace,
		MaxLength:           settings.MaxLength,
		EmoteNames:          emoteNames,
	})
	if normalized.Error {
		return chatTTSResult{Error: true, Message: normalized.Message, Status: 400, Type: "error", Code: "text_rejected"}
	}
	language := input.Language
	if language == "" {
		language = settings.DefaultLanguage
	}
	spokenMessage := chatBuildSpokenUserMessage(chatTTSResolveDisplayName(input), normalized.Text, language, input.Source)
	if chatTrimJS(spokenMessage) == "" {
		return chatTTSResult{Error: true, Message: "No message provided", Status: 400, Type: "error", Code: "empty_text"}
	}
	source := chatTTSSource(input)
	payload := chatTTSPayload{
		Mode:     mode,
		Provider: provider,
		Text:     spokenMessage,
		Language: language,
		RequestedBy: chatTTSRequestedBy{
			UserID:    input.UserID,
			UserLogin: input.UserLogin,
			UserName:  chatTTSResolveDisplayName(input),
			UserLevel: input.UserLevel,
		},
		Meta: chatTTSMeta{
			Source:       source,
			OriginalText: rawMessage,
			SkipEmotes:   settings.SkipEmotes,
			StripLinks:   settings.StripLinks,
		},
	}
	if input.CloneName != "" {
		if provider == "kokoro" {
			payload.Voice = input.CloneName
		} else {
			payload.CloneName = input.CloneName
		}
	}
	return deps.Request(ctx, env, input.ChannelID, payload)
}

func chatQueueDefaultTTS(ctx context.Context, env *platform.Env, input chatTTSInput, deps *chatTTSDependencies) chatTTSResult {
	active := chatProductionTTSDeps()
	if deps != nil {
		active = *deps
		if active.LoadSettings == nil {
			active.LoadSettings = chatLoadTTSSettings
		}
		if active.LoadEmoteNames == nil {
			active.LoadEmoteNames = chatTTSGetEmoteNames
		}
		if active.Request == nil {
			active.Request = chatRequestTTS
		}
		if active.RecordRefusal == nil {
			active.RecordRefusal = chatRecordTTSRefusal
		}
	}
	provider := ""
	result := chatQueueDefaultTTSRequest(ctx, env, input, active, func(chosen string) {
		provider = chosen
	})
	if result.Error && active.RecordRefusal != nil {
		active.RecordRefusal(ctx, env, chatTTSRefusal{
			ChannelID: input.ChannelID,
			Actor:     chatTTSRefusalActor(input),
			Source:    chatTTSSource(input),
			Text:      input.RawMessage,
			Provider:  provider,
			Message:   result.Message,
			Status:    result.Status,
			Code:      result.Code,
		})
	}
	return result
}

func chatRequestTTS(ctx context.Context, env *platform.Env, channelID string, payload chatTTSPayload) chatTTSResult {
	encoded, err := chatMarshalJSONNoEscape(payload)
	if err != nil {
		return chatTTSResult{Error: true, Message: "Internal server error"}
	}
	requestCtx, cancel := chatParseTimeoutContext(ctx, chatPublicAPITimeout)
	defer cancel()
	target := chatInternalAPIBase(env) + "/speech/" + channelID
	status, _, body, err := chatDoRequest(
		requestCtx,
		env,
		http.MethodPost,
		target,
		map[string]string{"Content-Type": "application/json"},
		encoded,
	)
	if err != nil {
		if ctx == nil || ctx.Err() == nil {
			logAstError(ctx, env, platform.LogLevelError, "requestTts", "requestTts failed", map[string]any{
				"function":  "requestTts",
				"channelID": channelID,
				"error":     err.Error(),
			})
		}
		return chatTTSResult{Error: true, Message: "Internal server error"}
	}
	data, ok := chatDecodeJSONMap(body)
	if status < 200 || status > 299 {
		message := "Error al enviar mensaje"
		if ok {
			if candidate := chatJSONFieldString(data, "message"); candidate != "" {
				message = candidate
			}
		}
		result := chatTTSResult{Error: true, Message: message, Status: status, Type: "error"}
		if ok {
			if code, okCode := data["code"].(string); okCode {
				result.Code = code
			}
		}
		return result
	}
	if !ok {
		return chatTTSResult{Error: true, Message: "Invalid response from speech service", Status: status, Type: "error"}
	}
	if Truthy(data["error"]) {
		message := chatJSONFieldString(data, "message")
		resultStatus := status
		if rawStatus, exists := data["status"]; exists {
			if number, okNumber := chatNumberValue(rawStatus); okNumber {
				resultStatus = int(number)
			}
		}
		result := chatTTSResult{Error: true, Message: message, Status: resultStatus, Type: "error"}
		if code, okCode := data["code"].(string); okCode {
			result.Code = code
		}
		return result
	}
	return chatTTSResult{Error: false, Message: "Speech sent successfully", Data: data["data"]}
}

func chatTTSRequestOutcome(status int, code string) (string, string) {
	switch code {
	case "empty_text", "tts_disabled", "text_rejected", "queue_full":
		return "skipped", code
	case "no_voice", "no_speech_page", "busy", "streamer_not_found":
		return "failed", code
	}
	switch status {
	case 403:
		return "skipped", "tts_disabled"
	case 400:
		return "skipped", "text_rejected"
	case 409:
		return "failed", "no_speech_page"
	case 429:
		return "skipped", "queue_full"
	default:
		return "failed", "error"
	}
}

func chatTTSRefusalActivity(refusal chatTTSRefusal) ast.ActivityInput {
	outcome, reason := chatTTSRequestOutcome(refusal.Status, refusal.Code)
	data := map[string]any{}
	if refusal.Source != "" {
		data["source"] = refusal.Source
	}
	if refusal.Provider != "" {
		data["provider"] = refusal.Provider
	}
	if refusal.Message != "" {
		data["error"] = refusal.Message
	}
	return ast.ActivityInput{
		Kind:      "voice",
		Name:      "request",
		ChannelID: refusal.ChannelID,
		Outcome:   outcome,
		Reason:    reason,
		Actor:     refusal.Actor,
		Text:      refusal.Text,
		Data:      data,
		Service:   "cron",
	}
}

func chatRecordTTSRefusal(ctx context.Context, env *platform.Env, refusal chatTTSRefusal) {
	chatRecordActivity(ctx, env, chatTTSRefusalActivity(refusal))
}

func chatQueueTTSForCall(ctx context.Context, call *ast.Call, mode, message, cloneName string) string {
	var contextData *ast.Context
	var env *platform.Env
	if call != nil {
		env = call.Env
		contextData = call.Context
	}
	channelID := ""
	eventData := map[string]any(nil)
	input := chatTTSInput{
		RawMessage:    message,
		Source:        "ast",
		PreferredMode: mode,
		CloneName:     cloneName,
	}
	if contextData != nil {
		channelID = contextData.BroadcasterID
		eventData = contextData.EventData
		input.UserID = contextData.UserID
		input.UserLogin = contextData.UserLogin
		input.UserName = contextData.UserDisplayName
		input.UserLevel = contextData.UserLevel
	}
	input.ChannelID = channelID
	input.Redemption = chatIsRedemptionEvent(eventData)
	if names, ok := chatEmoteNamesFromEventData(eventData); ok {
		input.EmoteNames = names
		input.HasEmoteNames = true
	}
	result := chatQueueDefaultTTS(ctx, env, input, nil)
	if result.Error {
		return result.Message
	}
	return ""
}
