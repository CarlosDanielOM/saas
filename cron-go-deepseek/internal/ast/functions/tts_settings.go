package functions

import (
	"context"
	"errors"
	"math"
	"regexp"
	"strings"
	"unicode/utf8"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"

	"dimacron/internal/platform"
)

var chatKokoroVoices = []string{
	"af_alloy", "af_aoede", "af_bella", "af_heart", "af_jessica", "af_kore", "af_nicole", "af_nova", "af_river", "af_sarah", "af_sky",
	"am_adam", "am_echo", "am_eric", "am_fenrir", "am_liam", "am_michael", "am_onyx", "am_puck", "am_santa",
	"bf_alice", "bf_emma", "bf_isabella", "bf_lily",
	"bm_daniel", "bm_fable", "bm_george", "bm_lewis",
	"ef_dora", "em_alex", "em_santa",
	"ff_siwis",
	"hf_alpha", "hf_beta", "hm_omega", "hm_psi",
	"if_sara", "im_nicola",
	"jf_alpha", "jf_gongitsune", "jf_nezumi", "jf_tebukuro", "jm_kumo",
	"pf_dora", "pm_alex", "pm_santa",
	"zf_xiaobei", "zf_xiaoni", "zf_xiaoxiao", "zf_xiaoyi", "zm_yunjian", "zm_yunxi", "zm_yunxia", "zm_yunyang",
}

var chatExpressiveTTSTags = []string{
	"happy", "sad", "angry", "excited", "calm", "nervous",
	"confident", "surprised", "scared", "worried", "disappointed", "curious",
	"sarcastic", "satisfied", "delighted", "upset", "frustrated", "depressed",
	"empathetic", "embarrassed", "disgusted", "moved", "proud", "relaxed",
	"grateful", "disdainful", "unhappy", "anxious", "hysterical", "indifferent",
	"uncertain", "doubtful", "confused", "regretful", "guilty", "ashamed",
	"jealous", "envious", "hopeful", "optimistic", "pessimistic", "nostalgic",
	"lonely", "bored", "contemptuous", "sympathetic", "compassionate", "determined",
	"resigned",
	"whisper", "shouting", "soft", "singing", "slow", "fast",
	"emphasis", "screaming",
	"laugh", "chuckle", "giggle", "cry", "sigh", "gasp",
	"inhale", "exhale", "sobbing", "groaning", "panting", "yawning",
	"snoring", "clear throat",
	"pause", "long-pause", "audience laughing", "background laughter",
}

var chatExpressiveTTSTagAliases = map[string]string{
	"anger":           "angry",
	"whispering":      "whisper",
	"laughing":        "laugh",
	"crying":          "cry",
	"sighing":         "sigh",
	"loud":            "shouting",
	"chuckling":       "chuckle",
	"gasping":         "gasp",
	"soft tone":       "soft",
	"crying loudly":   "cry",
	"in a hurry tone": "fast",
	"break":           "pause",
	"long-break":      "long-pause",
	"crowd laughing":  "audience laughing",
}

var (
	chatExpressiveTTSTagPattern = regexp.MustCompile(`(?i)<\s*(\/?)\s*([a-z][a-z -]*?)\s*>|\[([^\[\]]*)\]`)
	chatLinkPattern             = regexp.MustCompile(`(?i)((http|https)://)?(www\.)?[a-zA-Z0-9-]+(\.[a-zA-Z0-9-]{2,})+(:\d+)?(/\S*)?(\?\S+)?`)
)

func chatIsKokoroVoice(voice string) bool {
	for _, candidate := range chatKokoroVoices {
		if candidate == voice {
			return true
		}
	}
	return false
}

func chatResolveKokoroVoice(value any) string {
	text, ok := value.(string)
	if !ok {
		return ""
	}
	voice := strings.ToLower(chatTrimJS(text))
	if chatIsKokoroVoice(voice) {
		return voice
	}
	return ""
}

func chatIsExpressiveTTSTag(tag string) bool {
	for _, candidate := range chatExpressiveTTSTags {
		if candidate == tag {
			return true
		}
	}
	return false
}

func chatNormalizeExpressiveTTSTag(name string) string {
	normalized := strings.ToLower(chatTrimJS(name))
	if alias, ok := chatExpressiveTTSTagAliases[normalized]; ok {
		return alias
	}
	return normalized
}

func chatNormalizeTagName(rawTag string, angle bool) string {
	text := rawTag
	if angle {
		spaced := chatReplaceJSSpacesWithSingle(text)
		parts := strings.Split(spaced, "-")
		for index, part := range parts {
			parts[index] = chatTrimJS(part)
		}
		text = strings.Join(parts, "-")
	}
	return strings.ToLower(chatNormalizeWhitespace(text))
}

func chatReplaceJSSpacesWithSingle(text string) string {
	var builder strings.Builder
	builder.Grow(len(text))
	inSpace := false
	for _, r := range text {
		if chatJSSpace(r) {
			if !inSpace {
				builder.WriteByte(' ')
				inSpace = true
			}
			continue
		}
		builder.WriteRune(r)
		inSpace = false
	}
	return builder.String()
}

func chatCollapseASCIISpaces(text string) string {
	var builder strings.Builder
	builder.Grow(len(text))
	spaceRun := 0
	for i := 0; i < len(text); i++ {
		if text[i] == ' ' {
			spaceRun++
			if spaceRun > 1 {
				continue
			}
		} else {
			spaceRun = 0
		}
		builder.WriteByte(text[i])
	}
	return chatTrimJS(builder.String())
}

func chatFilterExpressiveTTSTags(rawText, provider string, enabledTags map[string]bool, freeformTags bool) string {
	matches := chatExpressiveTTSTagPattern.FindAllStringSubmatchIndex(rawText, -1)
	if len(matches) == 0 {
		return chatCollapseASCIISpaces(rawText)
	}
	var builder strings.Builder
	builder.Grow(len(rawText))
	last := 0
	for _, match := range matches {
		builder.WriteString(rawText[last:match[0]])
		angle := match[4] >= 0 && match[5] >= 0
		closing := ""
		if match[2] >= 0 && match[3] >= 0 {
			closing = rawText[match[2]:match[3]]
		}
		var rawTag string
		if angle {
			rawTag = rawText[match[4]:match[5]]
		} else {
			rawTag = rawText[match[6]:match[7]]
		}
		name := chatNormalizeTagName(rawTag, angle)
		tag := chatNormalizeExpressiveTTSTag(name)
		written := false
		if provider == "fish" && chatIsExpressiveTTSTag(tag) {
			if enabledTags != nil && enabledTags[tag] {
				if angle {
					builder.WriteString("<" + closing + tag + ">")
				} else {
					builder.WriteString("[" + tag + "]")
				}
				written = true
			}
		} else if provider == "fish" && freeformTags && !angle {
			cue := chatNormalizeWhitespace(rawTag)
			if cue != "" {
				builder.WriteString("[" + cue + "]")
				written = true
			}
		}
		if !written && !angle {
			builder.WriteByte(' ')
		}
		last = match[1]
	}
	builder.WriteString(rawText[last:])
	return chatCollapseASCIISpaces(builder.String())
}

func chatMapValue(value any) map[string]any {
	switch object := value.(type) {
	case map[string]any:
		if object == nil {
			return nil
		}
		return object
	case map[string]string:
		if object == nil {
			return nil
		}
		out := make(map[string]any, len(object))
		for key, item := range object {
			out[key] = item
		}
		return out
	case bson.M:
		if object == nil {
			return nil
		}
		return map[string]any(object)
	default:
		return nil
	}
}

func chatNullishMapLookup(source map[string]any, key string) (any, bool) {
	if source == nil {
		return nil, false
	}
	value, exists := source[key]
	if !exists || value == nil {
		return nil, false
	}
	return value, true
}

func chatNormalizeExpressiveTTSTags(input any) map[string]bool {
	values := chatMapValue(input)
	var legacyInline map[string]any
	var legacyWrapping map[string]any
	if values != nil {
		legacyInline = chatMapValue(values["inline"])
		legacyWrapping = chatMapValue(values["wrapping"])
	}
	out := make(map[string]bool, len(chatExpressiveTTSTags))
	for _, tag := range chatExpressiveTTSTags {
		legacyKey := tag
		if tag == "long-pause" {
			legacyKey = "longPause"
		}
		value, found := chatNullishMapLookup(values, tag)
		if !found {
			value, found = chatNullishMapLookup(legacyInline, legacyKey)
		}
		if !found {
			value, found = chatNullishMapLookup(legacyWrapping, legacyKey)
		}
		enabled := true
		if found {
			if flag, ok := value.(bool); ok {
				enabled = flag
			}
		}
		out[tag] = enabled
	}
	return out
}

func chatNormalizeTTSProvider(value any, fallback string) string {
	text, ok := value.(string)
	if !ok {
		return fallback
	}
	switch text {
	case "fish":
		return "fish"
	case "kokoro", "piper", "xai", "openrouter":
		return "kokoro"
	default:
		return fallback
	}
}

func chatSanitizeFixMaxLength(value any) int {
	const fallback = 280
	number, ok := ParseJavascriptNumber(value)
	if !ok || math.IsNaN(number) || math.IsInf(number, 0) {
		return fallback
	}
	truncated := math.Trunc(number)
	if truncated < 30 {
		truncated = 30
	}
	if truncated > 500 {
		truncated = 500
	}
	return int(truncated)
}

type chatTTSSettings struct {
	Enabled             bool
	Provider            string
	DefaultLanguage     string
	SkipEmotes          bool
	StripLinks          bool
	NormalizeWhitespace bool
	MaxLength           int
	ExpressiveTags      map[string]bool
	FreeformTags        bool
}

func chatDefaultTTSSettings() chatTTSSettings {
	return chatTTSSettings{
		Enabled:             true,
		Provider:            "kokoro",
		DefaultLanguage:     "es",
		SkipEmotes:          true,
		StripLinks:          true,
		NormalizeWhitespace: true,
		MaxLength:           280,
		ExpressiveTags:      chatNormalizeExpressiveTTSTags(nil),
		FreeformTags:        false,
	}
}

func chatBoolSetting(source map[string]any, key string, fallback bool) bool {
	if source == nil {
		return fallback
	}
	value, exists := source[key]
	if !exists || value == nil {
		return fallback
	}
	if flag, ok := value.(bool); ok {
		return flag
	}
	return Truthy(value)
}

func chatNormalizeTTSSettings(input map[string]any, channelID string) chatTTSSettings {
	_ = channelID
	settings := chatDefaultTTSSettings()
	if input == nil {
		return settings
	}
	if value, exists := input["enabled"]; exists && value != nil {
		if flag, ok := value.(bool); ok {
			settings.Enabled = flag
		} else {
			settings.Enabled = Truthy(value)
		}
	}
	if value, exists := input["provider"]; exists {
		settings.Provider = chatNormalizeTTSProvider(value, settings.Provider)
	}
	if value, exists := input["defaultLanguage"]; exists {
		if language, ok := value.(string); ok && language == "en" {
			settings.DefaultLanguage = "en"
		} else {
			settings.DefaultLanguage = "es"
		}
	}
	filters := chatMapValue(input["filters"])
	if filters != nil {
		settings.SkipEmotes = chatBoolSetting(filters, "skipEmotes", settings.SkipEmotes)
		settings.StripLinks = chatBoolSetting(filters, "stripLinks", settings.StripLinks)
		settings.NormalizeWhitespace = chatBoolSetting(filters, "normalizeWhitespace", settings.NormalizeWhitespace)
		if value, exists := filters["maxLength"]; exists {
			settings.MaxLength = chatSanitizeFixMaxLength(value)
		}
		settings.ExpressiveTags = chatNormalizeExpressiveTTSTags(filters["expressiveTags"])
		if value, ok := filters["freeformTags"].(bool); ok && value {
			settings.FreeformTags = true
		} else {
			settings.FreeformTags = false
		}
	}
	return settings
}

func chatLoadTTSSettings(ctx context.Context, env *platform.Env, channelID string) (chatTTSSettings, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return chatTTSSettings{}, err
	}
	database, err := chatMongoDatabase(ctx, env, "AST parser")
	if err != nil {
		return chatTTSSettings{}, err
	}
	var document bson.M
	err = database.Collection(chatChannelTTSSettingsColl).FindOne(ctx, bson.M{"channelID": channelID}).Decode(&document)
	if err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return chatNormalizeTTSSettings(nil, channelID), nil
		}
		if ctx.Err() != nil {
			return chatTTSSettings{}, ctx.Err()
		}
		return chatTTSSettings{}, err
	}
	return chatNormalizeTTSSettings(map[string]any(document), channelID), nil
}

func chatStripEmoteTokens(text string, emoteNames []string) string {
	if len(emoteNames) == 0 {
		return text
	}
	emoteSet := make(map[string]struct{}, len(emoteNames))
	for _, name := range emoteNames {
		trimmed := chatTrimJS(name)
		if trimmed != "" {
			emoteSet[trimmed] = struct{}{}
		}
	}
	if len(emoteSet) == 0 {
		return text
	}
	var builder strings.Builder
	builder.Grow(len(text))
	position := 0
	for position < len(text) {
		first, firstSize := utf8.DecodeRuneInString(text[position:])
		space := chatJSSpace(first)
		end := position + firstSize
		for end < len(text) {
			next, nextSize := utf8.DecodeRuneInString(text[end:])
			if chatJSSpace(next) != space {
				break
			}
			end += nextSize
		}
		token := text[position:end]
		if space {
			builder.WriteString(token)
		} else if _, isEmote := emoteSet[chatTrimJS(token)]; !isEmote {
			builder.WriteString(token)
		}
		position = end
	}
	return builder.String()
}

func chatStripControlCharacters(text string) string {
	var builder strings.Builder
	builder.Grow(len(text))
	for i := 0; i < len(text); i++ {
		ch := text[i]
		if ch <= 0x08 || ch == 0x0B || ch == 0x0C || (ch >= 0x0E && ch <= 0x1F) || ch == 0x7F {
			builder.WriteByte(' ')
			continue
		}
		builder.WriteByte(ch)
	}
	return builder.String()
}

type chatTTSNormalizeOptions struct {
	SkipEmotes          bool
	StripLinks          bool
	NormalizeWhitespace bool
	MaxLength           int
	EmoteNames          []string
}

type chatTTSNormalizeResult struct {
	Error        bool
	Message      string
	Text         string
	OriginalText string
}

func chatNormalizeTTSMessage(rawText string, options chatTTSNormalizeOptions) chatTTSNormalizeResult {
	originalText := rawText
	text := originalText
	if options.SkipEmotes {
		text = chatStripEmoteTokens(text, options.EmoteNames)
	}
	if options.StripLinks {
		text = chatLinkPattern.ReplaceAllString(text, "[link]")
	}
	text = chatStripControlCharacters(text)
	if options.NormalizeWhitespace {
		text = chatNormalizeWhitespace(text)
	} else {
		text = chatTrimJS(text)
	}
	if options.MaxLength > 0 {
		runes := []rune(text)
		if len(runes) > options.MaxLength {
			text = chatTrimJS(string(runes[:options.MaxLength]))
		}
	}
	if text == "" {
		return chatTTSNormalizeResult{
			Error:        true,
			Message:      "No speakable text remained after filtering",
			Text:         "",
			OriginalText: originalText,
		}
	}
	return chatTTSNormalizeResult{
		Error:        false,
		Message:      "TTS message normalized",
		Text:         text,
		OriginalText: originalText,
	}
}

func chatBuildSpokenUserMessage(userName, message, language, source string) string {
	if source == "ast" {
		return message
	}
	cleaned := chatTrimJS(userName)
	if cleaned == "" {
		return message
	}
	if language == "en" {
		return cleaned + " say: " + message
	}
	return cleaned + " dice: " + message
}

func chatEmoteNamesFromEventData(eventData map[string]any) ([]string, bool) {
	if eventData == nil {
		return nil, false
	}
	messageRaw, exists := eventData["message"]
	if !exists || messageRaw == nil {
		return nil, false
	}
	messageMap := chatMapValue(messageRaw)
	if messageMap == nil {
		return nil, false
	}
	fragmentsRaw, exists := messageMap["fragments"]
	if !exists || fragmentsRaw == nil {
		return nil, false
	}
	var fragments []any
	switch list := fragmentsRaw.(type) {
	case []any:
		fragments = list
	case bson.A:
		fragments = []any(list)
	case []map[string]any:
		fragments = make([]any, len(list))
		for index := range list {
			fragments[index] = list[index]
		}
	default:
		return nil, false
	}
	names := make([]string, 0)
	for _, raw := range fragments {
		fragment := chatMapValue(raw)
		if fragment == nil {
			continue
		}
		kind, _ := fragment["type"].(string)
		text, okText := fragment["text"].(string)
		if kind == "emote" && okText {
			names = append(names, text)
		}
	}
	return names, true
}

func chatIsRedemptionEvent(eventData map[string]any) bool {
	if eventData == nil {
		return false
	}
	reward, exists := eventData["reward"]
	if !exists || reward == nil {
		return false
	}
	switch reward.(type) {
	case map[string]any, map[string]string, []any, bson.M:
	default:
		return false
	}
	_, ok := eventData["redeemed_at"].(string)
	return ok
}
