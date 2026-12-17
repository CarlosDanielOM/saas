package functions

import (
	"context"
	"strings"
	"unicode/utf8"

	"dimacron/internal/ast"
	"dimacron/internal/platform"
)

func chatTTSRawArgument(args []ast.Value, fallback string) string {
	if len(args) > 0 {
		parts := make([]string, 0, len(args))
		for _, arg := range args {
			parts = append(parts, ValueString(arg))
		}
		return chatTrimJS(strings.Join(parts, " "))
	}
	return chatTrimJS(fallback)
}

func chatTTSCloneArgument(args []ast.Value, fallback string) (string, string) {
	if len(args) > 1 {
		cloneName := ""
		if Truthy(args[0]) {
			cloneName = chatTrimJS(ValueString(args[0]))
		}
		parts := make([]string, 0, len(args)-1)
		for _, arg := range args[1:] {
			parts = append(parts, ValueString(arg))
		}
		return cloneName, chatTrimJS(strings.Join(parts, " "))
	}
	raw := chatTrimJS(fallback)
	if raw == "" {
		return "", ""
	}
	tokens := chatFields(raw)
	if len(tokens) == 0 {
		return "", ""
	}
	cloneName := chatTrimJS(tokens[0])
	message := chatTrimJS(strings.Join(tokens[1:], " "))
	return cloneName, message
}

func chatTTSSplitStandardVoice(args []ast.Value, fallback string) (string, string) {
	raw := chatTTSRawArgument(args, fallback)
	tokens := chatFields(raw)
	if len(tokens) == 0 {
		return "", raw
	}
	voice := chatResolveKokoroVoice(tokens[0])
	if voice != "" && len(tokens) > 1 {
		message := chatTrimJS(strings.Join(tokens[1:], " "))
		if message != "" {
			return voice, message
		}
	}
	return "", raw
}

func chatTTSSplitAiVoice(args []ast.Value, fallback string) (string, string) {
	raw := chatTTSRawArgument(args, fallback)
	if len(raw) < 5 || !strings.EqualFold(raw[:5], "voice") {
		return "", raw
	}
	position := 5
	position = chatTTSSkipSpaces(raw, position)
	if position >= len(raw) || raw[position] != ':' {
		return "", raw
	}
	position++
	position = chatTTSSkipSpaces(raw, position)
	nameStart := position
	for position < len(raw) {
		r, size := utf8.DecodeRuneInString(raw[position:])
		if chatJSSpace(r) {
			break
		}
		position += size
	}
	voice := raw[nameStart:position]
	if voice == "" {
		return "", raw
	}
	spaceStart := position
	position = chatTTSSkipSpaces(raw, position)
	if position == spaceStart || position >= len(raw) {
		return "", raw
	}
	message := chatTrimJS(raw[position:])
	if message == "" {
		return "", raw
	}
	return voice, message
}

func chatTTSSkipSpaces(text string, position int) int {
	for position < len(text) {
		r, size := utf8.DecodeRuneInString(text[position:])
		if !chatJSSpace(r) {
			break
		}
		position += size
	}
	return position
}

func chatTTSSpeakHandler(ctx context.Context, call *ast.Call, args []ast.Value) (ast.Value, error) {
	argument := ""
	if call != nil && call.Context != nil {
		argument = call.Context.Argument
	}
	message := chatTTSRawArgument(args, argument)
	if message == "" {
		return "Usage: $(tts message)", nil
	}
	return chatQueueTTSForCall(ctx, call, "default", message, ""), nil
}

func chatTTSStandardHandler(ctx context.Context, call *ast.Call, args []ast.Value) (ast.Value, error) {
	argument := ""
	if call != nil && call.Context != nil {
		argument = call.Context.Argument
	}
	voice, message := chatTTSSplitStandardVoice(args, argument)
	if message == "" {
		return "Usage: $(tts.standard message)", nil
	}
	if voice != "" {
		return chatQueueTTSForCall(ctx, call, "kokoro", message, voice), nil
	}
	return chatQueueTTSForCall(ctx, call, "speak", message, ""), nil
}

func chatTTSLegacyStandardHandler(ttsType string) ast.Handler {
	return func(ctx context.Context, call *ast.Call, args []ast.Value) (ast.Value, error) {
		argument := ""
		if call != nil && call.Context != nil {
			argument = call.Context.Argument
		}
		message := chatTTSRawArgument(args, argument)
		if message == "" {
			return "Usage: $(" + ttsType + " message)", nil
		}
		return chatQueueTTSForCall(ctx, call, "speak", message, ""), nil
	}
}

func chatTTSQualityHandler(ctx context.Context, call *ast.Call, args []ast.Value) (ast.Value, error) {
	argument := ""
	if call != nil && call.Context != nil {
		argument = call.Context.Argument
	}
	if chatTTSRawArgument(args, argument) == "" {
		return "Usage: $(tts.quality message)", nil
	}
	language := "es"
	var env *platform.Env
	channelID := ""
	if call != nil {
		env = call.Env
		if call.Context != nil {
			channelID = call.Context.BroadcasterID
		}
	}
	if settings, err := chatLoadTTSSettings(ctx, env, channelID); err == nil {
		if settings.DefaultLanguage == "en" {
			language = "en"
		}
	}
	if language == "en" {
		return "Quality voices are coming soon.", nil
	}
	return "Las voces de Calidad llegarán pronto.", nil
}

func chatTTSAiHandler(ctx context.Context, call *ast.Call, args []ast.Value) (ast.Value, error) {
	argument := ""
	if call != nil && call.Context != nil {
		argument = call.Context.Argument
	}
	voice, message := chatTTSSplitAiVoice(args, argument)
	if message == "" {
		return "Usage: $(tts.ai message)", nil
	}
	return chatQueueTTSForCall(ctx, call, "clone", message, voice), nil
}

func chatTTSCloneHandler(ttsType string) ast.Handler {
	return func(ctx context.Context, call *ast.Call, args []ast.Value) (ast.Value, error) {
		argument := ""
		if call != nil && call.Context != nil {
			argument = call.Context.Argument
		}
		cloneName, message := chatTTSCloneArgument(args, argument)
		if cloneName == "" || message == "" {
			return "Usage: $(" + ttsType + " clone_name message)", nil
		}
		return chatQueueTTSForCall(ctx, call, "clone", message, cloneName), nil
	}
}

func chatTTSKokoroHandler(ctx context.Context, call *ast.Call, args []ast.Value) (ast.Value, error) {
	argument := ""
	if call != nil && call.Context != nil {
		argument = call.Context.Argument
	}
	voice, message := chatTTSCloneArgument(args, argument)
	if voice == "" || message == "" {
		return "Usage: $(tts.kokoro voice_name text)", nil
	}
	return chatQueueTTSForCall(ctx, call, "kokoro", message, voice), nil
}

func chatRegisterTTSFunctions(r *ast.Registry, _ Adapters) error {
	statusEntries := []struct {
		name        string
		description string
	}{
		{
			name:        "tts.status",
			description: "Reports the channel speech overlay connection, playing/preparing/idle state and waiting TTS count. Includes Global Overlay Studio. Read-only.",
		},
		{
			name:        "tts.connected",
			description: "Returns a boolean: true when a speech overlay or TTS-enabled Studio source is connected. False when disconnected or lookup fails. Read-only.",
		},
		{
			name:        "tts.queue.length",
			description: "Returns the number of waiting TTS messages, including retained Studio deliveries, excluding current speech. Duplicate OBS sources count once. Returns -1 if lookup fails. Read-only.",
		},
	}
	statusHandlers := map[string]ast.Handler{
		"tts.status":       chatTTSStatusHandler,
		"tts.connected":    chatTTSConnectedHandler,
		"tts.queue.length": chatTTSQueueLengthHandler,
	}
	for _, entry := range statusEntries {
		if err := r.Register(entry.name, statusHandlers[entry.name], ast.FunctionMeta{
			Description:  entry.description,
			Syntax:       entry.name,
			Category:     "tts",
			Examples:     []string{entry.name},
			MinUserLevel: 1,
			Keywords:     []string{"tts", "status", "connected", "queue", "estado", "cola"},
		}); err != nil {
			return err
		}
	}
	actionDescriptions := map[string]string{
		"skip":    "Stops the current TTS item and advances to the next waiting request.",
		"clear":   "Stops current TTS playback and removes all waiting TTS requests.",
		"refresh": "Resets connected speech playback and reconnects overlay sockets, discarding interrupted speech while preserving waiting TTS requests. An offline OBS source must be reopened manually.",
	}
	for _, action := range []string{"skip", "clear", "refresh"} {
		name := "tts." + action
		if err := r.Register(name, chatTTSActionHandler(action), ast.FunctionMeta{
			Description:  actionDescriptions[action],
			Syntax:       name,
			Category:     "tts",
			Examples:     []string{name},
			MinUserLevel: 7,
			Keywords:     []string{"tts", action, "speech", "queue", "voz", "cola"},
			Destructive:  true,
		}); err != nil {
			return err
		}
	}
	functions := []struct {
		name    string
		handler ast.Handler
		meta    ast.FunctionMeta
	}{
		{
			name:    "tts",
			handler: chatTTSSpeakHandler,
			meta: ast.FunctionMeta{
				Description: "Speaks a message out loud with the channel's default voice tier (Standard or AI Voices, set on the Text to Speech page).",
				Syntax:      "tts message",
				Category:    "tts",
				Examples:    []string{"tts Hello chat!"},
				Keywords:    []string{"tts", "speak", "text to speech", "hablar", "voz", "di esto"},
			},
		},
		{
			name:    "tts.standard",
			handler: chatTTSStandardHandler,
			meta: ast.FunctionMeta{
				Description: "Speaks a message with the Standard voice: the channel's female or male voice for the message language. Put a Standard voice id first (af_heart, am_michael, ef_dora, em_alex, …) to use that voice. 1 credit per 15 characters, rounded up; keeps speaking when credits run out.",
				Syntax:      "tts.standard [voice_id] message",
				Category:    "tts",
				Examples:    []string{"tts.standard Hello chat!", "tts.standard ef_dora ¡Hola chat!"},
				Keywords:    []string{"tts", "standard", "standard voice", "female voice", "male voice", "voz estándar", "voz femenina", "voz masculina", "hablar"},
			},
		},
		{
			name:    "tts.quality",
			handler: chatTTSQualityHandler,
			meta: ast.FunctionMeta{
				Description: "Quality voices are coming soon. Until they launch this queues nothing, spends no credits and replies that Quality is coming soon.",
				Syntax:      "tts.quality message",
				Category:    "tts",
				Examples:    []string{"tts.quality Hello chat!"},
				Keywords:    []string{"tts", "quality", "calidad", "coming soon", "próximamente"},
			},
		},
		{
			name:    "tts.ai",
			handler: chatTTSAiHandler,
			meta: ast.FunctionMeta{
				Description: "Speaks a message with AI Voices (cloned voices) using the channel's default AI voice. Start with voice:<name> (a built-in voice such as gojo, a saved favorite nickname, or a voice ID) to pick another. 1.5 credits per character; uses the Standard voice when credits run out or the AI voice fails.",
				Syntax:      "tts.ai [voice:name] message",
				Category:    "tts",
				Examples:    []string{"tts.ai Hello chat!", "tts.ai voice:gojo Welcome!"},
				Keywords:    []string{"tts", "ai voices", "ai voice", "clone voice", "voces ia", "voz clonada", "gojo", "rias_gremory", "carlos_bodoque", "toji_fushiguro"},
			},
		},
		{
			name:    "tts.speak",
			handler: chatTTSLegacyStandardHandler("tts.speak"),
			meta: ast.FunctionMeta{
				Description: "Older name of tts.standard.",
				Syntax:      "tts.speak message",
				Category:    "tts",
				Examples:    []string{"tts.speak Hello chat!"},
				Keywords:    []string{"tts"},
				AliasOf:     "tts.standard",
				Legacy:      true,
			},
		},
		{
			name:    "tts.piper",
			handler: chatTTSLegacyStandardHandler("tts.piper"),
			meta: ast.FunctionMeta{
				Description: "Older name of tts.standard.",
				Syntax:      "tts.piper message",
				Category:    "tts",
				Examples:    []string{"tts.piper Hello chat!"},
				Keywords:    []string{"tts"},
				AliasOf:     "tts.standard",
				Legacy:      true,
			},
		},
		{
			name:    "tts.kokoro",
			handler: chatTTSKokoroHandler,
			meta: ast.FunctionMeta{
				Description: "Older name of tts.standard with a required Standard voice id.",
				Syntax:      "tts.kokoro voice_id message",
				Category:    "tts",
				Examples:    []string{"tts.kokoro af_heart Hello chat!"},
				Keywords:    []string{"tts"},
				AliasOf:     "tts.standard",
				Legacy:      true,
			},
		},
		{
			name:    "tts.clone",
			handler: chatTTSCloneHandler("tts.clone"),
			meta: ast.FunctionMeta{
				Description: "Older name of tts.ai with a required voice name.",
				Syntax:      "tts.clone voice_name message",
				Category:    "tts",
				Examples:    []string{"tts.clone gojo Hello chat!"},
				Keywords:    []string{"tts"},
				AliasOf:     "tts.ai",
				Legacy:      true,
			},
		},
		{
			name:    "tts.fish",
			handler: chatTTSCloneHandler("tts.fish"),
			meta: ast.FunctionMeta{
				Description: "Older name of tts.ai with a required voice name.",
				Syntax:      "tts.fish voice_name message",
				Category:    "tts",
				Examples:    []string{"tts.fish gojo Hello chat!"},
				Keywords:    []string{"tts"},
				AliasOf:     "tts.ai",
				Legacy:      true,
			},
		},
	}
	for _, fn := range functions {
		if err := r.Register(fn.name, fn.handler, fn.meta); err != nil {
			return err
		}
	}
	return nil
}
