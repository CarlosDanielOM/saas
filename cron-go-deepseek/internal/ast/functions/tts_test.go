package functions

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"dimacron/internal/ast"
	"dimacron/internal/platform"
)

func TestChatTTSSettingsAndExpressiveTags(t *testing.T) {
	defaults := chatNormalizeTTSSettings(nil, "fixture")
	if !defaults.Enabled || defaults.Provider != "kokoro" || defaults.DefaultLanguage != "es" ||
		!defaults.SkipEmotes || !defaults.StripLinks || !defaults.NormalizeWhitespace ||
		defaults.MaxLength != 280 || defaults.FreeformTags || len(defaults.ExpressiveTags) != 75 {
		t.Fatalf("defaults = %+v", defaults)
	}
	for _, tag := range chatExpressiveTTSTags {
		if !defaults.ExpressiveTags[tag] {
			t.Fatalf("default tag %q disabled", tag)
		}
	}
	if len(chatExpressiveTTSTags) != 75 {
		t.Fatalf("expressive tags = %d, want 75", len(chatExpressiveTTSTags))
	}
	custom := chatNormalizeTTSSettings(map[string]any{
		"enabled":         false,
		"provider":        "piper",
		"defaultLanguage": "en",
		"filters": map[string]any{
			"skipEmotes":          false,
			"stripLinks":          false,
			"normalizeWhitespace": false,
			"maxLength":           5,
			"freeformTags":        true,
			"expressiveTags": map[string]any{
				"happy":    false,
				"inline":   map[string]any{"angry": false},
				"wrapping": map[string]any{"longPause": false},
			},
		},
	}, "fixture")
	if custom.Enabled || custom.Provider != "kokoro" || custom.DefaultLanguage != "en" ||
		custom.SkipEmotes || custom.StripLinks || custom.NormalizeWhitespace || custom.MaxLength != 30 ||
		!custom.FreeformTags || custom.ExpressiveTags["happy"] || custom.ExpressiveTags["angry"] ||
		custom.ExpressiveTags["long-pause"] || !custom.ExpressiveTags["whisper"] {
		t.Fatalf("custom settings = %+v", custom)
	}
	for provider, want := range map[string]string{"fish": "fish", "kokoro": "kokoro", "piper": "kokoro", "xai": "kokoro", "openrouter": "kokoro", "other": "kokoro"} {
		if got := chatNormalizeTTSProvider(provider, "kokoro"); got != want {
			t.Fatalf("provider %q = %q, want %q", provider, got, want)
		}
	}
	maxCases := []struct {
		input any
		want  int
	}{
		{nil, 30},
		{"", 30},
		{"abc", 280},
		{600, 500},
		{45.9, 45},
		{true, 30},
	}
	for _, tc := range maxCases {
		if got := chatSanitizeFixMaxLength(tc.input); got != tc.want {
			t.Fatalf("maxLength %#v = %d, want %d", tc.input, got, tc.want)
		}
	}
	settings := chatNormalizeTTSSettings(map[string]any{"defaultLanguage": "ES"}, "fixture")
	if settings.DefaultLanguage != "es" {
		t.Fatalf("non-en language = %q", settings.DefaultLanguage)
	}

	enabled := chatNormalizeExpressiveTTSTags(nil)
	enabled["angry"] = false
	if got := chatFilterExpressiveTTSTags("[happy] Hello [angry] no [made-up] [laugh]", "fish", enabled, false); got != "[happy] Hello no [laugh]" {
		t.Fatalf("fish filter = %q", got)
	}
	if got := chatFilterExpressiveTTSTags("[happy] Hola ñandú 😀 [angry] 漢字", "fish", enabled, false); got != "[happy] Hola ñandú 😀 漢字" {
		t.Fatalf("fish multibyte filter = %q", got)
	}
	if got := chatFilterExpressiveTTSTags("[anger] Stop. [whispering] Secret.", "fish", chatNormalizeExpressiveTTSTags(nil), false); got != "[angry] Stop. [whisper] Secret." {
		t.Fatalf("alias filter = %q", got)
	}
	whisperOff := chatNormalizeExpressiveTTSTags(nil)
	whisperOff["whisper"] = false
	if got := chatFilterExpressiveTTSTags("[anger] Stop. [whispering] Secret.", "fish", whisperOff, false); got != "[angry] Stop. Secret." {
		t.Fatalf("alias disabled filter = %q", got)
	}
	if got := chatFilterExpressiveTTSTags("[whisper] Keep this <loud>message</loud> [sigh]", "kokoro", nil, false); got != "Keep this message" {
		t.Fatalf("standard filter = %q", got)
	}
	freeTags := chatNormalizeExpressiveTTSTags(nil)
	freeTags["laugh"] = false
	freeformInput := "[sad in a nervous voice] Hola [laugh] [triste  y\ncansado] <made up>ok</made up> [ ] [whisper] bye"
	if got := chatFilterExpressiveTTSTags(freeformInput, "fish", freeTags, true); got != "[sad in a nervous voice] Hola [triste y cansado] ok [whisper] bye" {
		t.Fatalf("freeform filter = %q", got)
	}
	if got := chatFilterExpressiveTTSTags(freeformInput, "fish", freeTags, false); got != "Hola ok [whisper] bye" {
		t.Fatalf("freeform off filter = %q", got)
	}
	if got := chatFilterExpressiveTTSTags(freeformInput, "kokoro", freeTags, true); got != "Hola ok bye" {
		t.Fatalf("kokoro freeform filter = %q", got)
	}
	if got := chatFilterExpressiveTTSTags("<WHISPERING>secret</WHISPERING> <unknown>plain</unknown>", "fish", chatNormalizeExpressiveTTSTags(nil), false); got != "<whisper>secret</whisper> plain" {
		t.Fatalf("angle filter = %q", got)
	}
	if got := chatFilterExpressiveTTSTags("< whisper >secret< / whisper > < long - pause >", "fish", chatNormalizeExpressiveTTSTags(nil), false); got != "<whisper>secret</whisper> <long-pause>" {
		t.Fatalf("angle spacing filter = %q", got)
	}
}

func TestChatTTSNormalizeMessageAndHelpers(t *testing.T) {
	normalized := chatNormalizeTTSMessage("Hola Kappañ   chispa😀\x00mundo", chatTTSNormalizeOptions{
		SkipEmotes:          true,
		StripLinks:          true,
		NormalizeWhitespace: true,
		MaxLength:           280,
		EmoteNames:          []string{"Kappañ", "chispa😀"},
	})
	// NUL is not JS whitespace, so the NUL-joined token is not the emote "chispa😀":
	// emote stripping runs before control characters become spaces (baseline order).
	if normalized.Error || normalized.Text != "Hola chispa😀 mundo" || normalized.OriginalText != "Hola Kappañ   chispa😀\x00mundo" {
		t.Fatalf("normalized = %+v", normalized)
	}
	separated := chatNormalizeTTSMessage("Hola Kappañ   chispa😀 mundo", chatTTSNormalizeOptions{
		SkipEmotes:          true,
		StripLinks:          true,
		NormalizeWhitespace: true,
		MaxLength:           280,
		EmoteNames:          []string{"Kappañ", "chispa😀"},
	})
	if separated.Error || separated.Text != "Hola mundo" {
		t.Fatalf("separated emotes = %+v", separated)
	}
	controlOnly := chatNormalizeTTSMessage("Hola\x00\x07mundo\x7f😀", chatTTSNormalizeOptions{NormalizeWhitespace: true, MaxLength: 280})
	if controlOnly.Error || controlOnly.Text != "Hola mundo 😀" {
		t.Fatalf("control characters = %+v", controlOnly)
	}
	link := chatNormalizeTTSMessage("Mira https://example.com/ñandú?x=1 😀", chatTTSNormalizeOptions{StripLinks: true, NormalizeWhitespace: true, MaxLength: 280})
	if link.Error || link.Text != "Mira [link] 😀" {
		t.Fatalf("link normalized = %+v", link)
	}
	truncated := chatNormalizeTTSMessage("ñ😀ab", chatTTSNormalizeOptions{MaxLength: 2})
	if truncated.Error || truncated.Text != "ñ😀" || !json.Valid([]byte(`"`+truncated.Text+`"`)) {
		t.Fatalf("rune truncation = %+v", truncated)
	}
	emoteOnly := chatNormalizeTTSMessage("Kappañ", chatTTSNormalizeOptions{SkipEmotes: true, NormalizeWhitespace: true, MaxLength: 280, EmoteNames: []string{"Kappañ"}})
	if !emoteOnly.Error || emoteOnly.Message != "No speakable text remained after filtering" || emoteOnly.OriginalText != "Kappañ" {
		t.Fatalf("emote only = %+v", emoteOnly)
	}
	preserved := chatNormalizeTTSMessage("  A   B  ", chatTTSNormalizeOptions{StripLinks: true, NormalizeWhitespace: false, MaxLength: 280})
	if preserved.Error || preserved.Text != "A   B" {
		t.Fatalf("preserved whitespace = %+v", preserved)
	}
	if got := chatBuildSpokenUserMessage("Vista ñ", "Hola 😀", "es", "ast"); got != "Hola 😀" {
		t.Fatalf("ast spoken = %q", got)
	}
	if got := chatBuildSpokenUserMessage("Vista", "Hola", "en", "chat-command"); got != "Vista say: Hola" {
		t.Fatalf("en spoken = %q", got)
	}
	if got := chatBuildSpokenUserMessage("Vista", "Hola", "es", "chat-command"); got != "Vista dice: Hola" {
		t.Fatalf("es spoken = %q", got)
	}

	eventData := map[string]any{"message": map[string]any{"fragments": []any{
		map[string]any{"type": "text", "text": "hola"},
		map[string]any{"type": "emote", "text": "Kappañ"},
		map[string]any{"type": "emote", "text": "😀"},
		map[string]any{"type": "emote", "text": 5},
	}}}
	names, ok := chatEmoteNamesFromEventData(eventData)
	if !ok || len(names) != 2 || names[0] != "Kappañ" || names[1] != "😀" {
		t.Fatalf("emote names = %#v, %v", names, ok)
	}
	if names, ok := chatEmoteNamesFromEventData(map[string]any{"message": map[string]any{"fragments": []any{}}}); !ok || len(names) != 0 {
		t.Fatalf("empty fragments = %#v, %v", names, ok)
	}
	if _, ok := chatEmoteNamesFromEventData(map[string]any{"message": "text"}); ok {
		t.Fatal("string message returned emote names")
	}
	if _, ok := chatEmoteNamesFromEventData(nil); ok {
		t.Fatal("nil event returned emote names")
	}
	if !chatIsRedemptionEvent(map[string]any{"reward": map[string]any{"title": "Speak"}, "redeemed_at": "2026-11-13T12:00:00Z"}) {
		t.Fatal("redemption not detected")
	}
	if !chatIsRedemptionEvent(map[string]any{"reward": []any{}, "redeemed_at": "2026-11-13T12:00:00Z"}) {
		t.Fatal("array reward typeof object should be a redemption")
	}
	if chatIsRedemptionEvent(map[string]any{"reward": map[string]any{}, "redeemed_at": nil}) {
		t.Fatal("missing redeemed_at detected as redemption")
	}
	if chatIsRedemptionEvent(map[string]any{"reward": "yes", "redeemed_at": "x"}) {
		t.Fatal("string reward is not an object")
	}

	cloneName, message := chatTTSCloneArgument([]ast.Value{"gojo", "Hola", "chat"}, "")
	if cloneName != "gojo" || message != "Hola chat" {
		t.Fatalf("clone args = %q / %q", cloneName, message)
	}
	cloneName, message = chatTTSCloneArgument(nil, "  gojo   Hola   chat ")
	if cloneName != "gojo" || message != "Hola chat" {
		t.Fatalf("clone fallback = %q / %q", cloneName, message)
	}
	voice, message := chatTTSSplitStandardVoice([]ast.Value{"EF_DORA", "Hola", "chat"}, "")
	if voice != "ef_dora" || message != "Hola chat" {
		t.Fatalf("standard voice = %q / %q", voice, message)
	}
	voice, message = chatTTSSplitStandardVoice([]ast.Value{"ef_dora"}, "")
	if voice != "" || message != "ef_dora" {
		t.Fatalf("voice without message = %q / %q", voice, message)
	}
	voice, message = chatTTSSplitStandardVoice([]ast.Value{"gojo hello"}, "")
	if voice != "" || message != "gojo hello" {
		t.Fatalf("plain word standard = %q / %q", voice, message)
	}
	voice, message = chatTTSSplitAiVoice([]ast.Value{"voice : gojo   Welcome ñandú"}, "")
	if voice != "gojo" || message != "Welcome ñandú" {
		t.Fatalf("ai voice = %q / %q", voice, message)
	}
	voice, message = chatTTSSplitAiVoice([]ast.Value{"VOICE:gojo Welcome"}, "")
	if voice != "gojo" || message != "Welcome" {
		t.Fatalf("ai voice case = %q / %q", voice, message)
	}
	voice, message = chatTTSSplitAiVoice([]ast.Value{"gojo is here"}, "")
	if voice != "" || message != "gojo is here" {
		t.Fatalf("plain ai = %q / %q", voice, message)
	}
}

func TestChatTTSQueuePipelineAndRefusals(t *testing.T) {
	ctx := context.Background()
	defaults := chatNormalizeTTSSettings(nil, "fixture")

	// Disabled TTS never calls request or loader and records a skipped refusal.
	requestCalls := 0
	loaderCalls := 0
	var refusals []chatTTSRefusal
	disabled := defaults
	disabled.Enabled = false
	deps := chatTTSDependencies{
		LoadSettings: func(context.Context, *platform.Env, string) (chatTTSSettings, error) {
			return disabled, nil
		},
		LoadEmoteNames: func(context.Context, *platform.Env, string) []string {
			loaderCalls++
			return nil
		},
		Request: func(context.Context, *platform.Env, string, chatTTSPayload) chatTTSResult {
			requestCalls++
			return chatTTSResult{}
		},
		RecordRefusal: func(_ context.Context, _ *platform.Env, refusal chatTTSRefusal) {
			refusals = append(refusals, refusal)
		},
	}
	result := chatQueueDefaultTTS(ctx, &platform.Env{Vars: platform.MapVars{}}, chatTTSInput{
		ChannelID: "100", RawMessage: "Hola ñandú", Source: "ast", UserID: "7", UserLogin: "viewer", UserName: "Vista",
		PreferredMode: "default", HasEmoteNames: true,
	}, &deps)
	if !result.Error || result.Code != "tts_disabled" || result.Message != "TTS is disabled for this channel" ||
		requestCalls != 0 || loaderCalls != 0 || len(refusals) != 1 {
		t.Fatalf("disabled result=%+v req=%d load=%d refusals=%d", result, requestCalls, loaderCalls, len(refusals))
	}
	if refusals[0].Provider != "" || refusals[0].Source != "ast" || refusals[0].Text != "Hola ñandú" {
		t.Fatalf("disabled refusal = %+v", refusals[0])
	}
	activity := chatTTSRefusalActivity(refusals[0])
	if activity.Kind != "voice" || activity.Name != "request" || activity.Outcome != "skipped" ||
		activity.Reason != "tts_disabled" || activity.Actor.ID != "7" || activity.Actor.Login != "viewer" ||
		activity.Actor.Name != "Vista" || activity.Data["source"] != "ast" {
		t.Fatalf("disabled activity = %+v", activity)
	}

	// Provider error returns the service message and records it with the chosen provider.
	var capturedPayload chatTTSPayload
	refusals = nil
	fishSettings := defaults
	fishSettings.Provider = "fish"
	fishSettings.SkipEmotes = false
	deps = chatTTSDependencies{
		LoadSettings: func(context.Context, *platform.Env, string) (chatTTSSettings, error) {
			return fishSettings, nil
		},
		Request: func(_ context.Context, _ *platform.Env, _ string, payload chatTTSPayload) chatTTSResult {
			capturedPayload = payload
			return chatTTSResult{Error: true, Message: "Speech overlay is not connected. Open the speech URL first and try again.", Status: 409, Code: "no_speech_page"}
		},
		RecordRefusal: func(_ context.Context, _ *platform.Env, refusal chatTTSRefusal) {
			refusals = append(refusals, refusal)
		},
	}
	result = chatQueueDefaultTTS(ctx, &platform.Env{Vars: platform.MapVars{}}, chatTTSInput{
		ChannelID: "100", RawMessage: "Hola ñandú 😀", Source: "ast",
		UserID: "7", UserLogin: "viewer", UserName: "Vista ñ", UserLevel: 7,
		PreferredMode: "default", HasEmoteNames: true,
	}, &deps)
	if !result.Error || result.Message != "Speech overlay is not connected. Open the speech URL first and try again." || len(refusals) != 1 {
		t.Fatalf("provider error result=%+v refusals=%d", result, len(refusals))
	}
	if capturedPayload.Mode != "clone" || capturedPayload.Provider != "fish" || capturedPayload.Text != "Hola ñandú 😀" ||
		capturedPayload.Language != "es" || capturedPayload.RequestedBy.UserID != "7" ||
		capturedPayload.RequestedBy.UserLogin != "viewer" || capturedPayload.RequestedBy.UserName != "Vista ñ" ||
		capturedPayload.RequestedBy.UserLevel != 7 || capturedPayload.Meta.Source != "ast" ||
		capturedPayload.Meta.OriginalText != "Hola ñandú 😀" || capturedPayload.Meta.SkipEmotes || !capturedPayload.Meta.StripLinks {
		t.Fatalf("provider payload = %+v", capturedPayload)
	}
	if refusals[0].Provider != "fish" || refusals[0].Status != 409 || refusals[0].Code != "no_speech_page" {
		t.Fatalf("provider refusal = %+v", refusals[0])
	}
	activity = chatTTSRefusalActivity(refusals[0])
	if activity.Outcome != "failed" || activity.Reason != "no_speech_page" || activity.Data["provider"] != "fish" ||
		activity.Data["error"] != result.Message {
		t.Fatalf("provider activity = %+v", activity)
	}

	// Text rejection happens before request; provider is set and the emote list was supplied.
	refusals = nil
	requestCalls = 0
	rejectSettings := defaults
	rejectSettings.MaxLength = 280
	deps = chatTTSDependencies{
		LoadSettings: func(context.Context, *platform.Env, string) (chatTTSSettings, error) {
			return rejectSettings, nil
		},
		Request: func(context.Context, *platform.Env, string, chatTTSPayload) chatTTSResult {
			requestCalls++
			return chatTTSResult{}
		},
		RecordRefusal: func(_ context.Context, _ *platform.Env, refusal chatTTSRefusal) {
			refusals = append(refusals, refusal)
		},
	}
	result = chatQueueDefaultTTS(ctx, &platform.Env{Vars: platform.MapVars{}}, chatTTSInput{
		ChannelID: "100", RawMessage: "Kappañ", Source: "ast", PreferredMode: "speak",
		EmoteNames: []string{"Kappañ"}, HasEmoteNames: true,
	}, &deps)
	if !result.Error || result.Code != "text_rejected" || result.Message != "No speakable text remained after filtering" ||
		requestCalls != 0 || len(refusals) != 1 || refusals[0].Provider != "kokoro" {
		t.Fatalf("text rejection result=%+v calls=%d refusals=%+v", result, requestCalls, refusals)
	}

	// Successful multibyte filtering/truncation keeps valid UTF-8 and redemption labels.
	var successPayload chatTTSPayload
	truncSettings := defaults
	truncSettings.Provider = "fish"
	truncSettings.MaxLength = 7
	deps = chatTTSDependencies{
		LoadSettings: func(context.Context, *platform.Env, string) (chatTTSSettings, error) {
			return truncSettings, nil
		},
		Request: func(_ context.Context, _ *platform.Env, _ string, payload chatTTSPayload) chatTTSResult {
			successPayload = payload
			return chatTTSResult{Error: false, Message: "Speech sent successfully"}
		},
	}
	result = chatQueueDefaultTTS(ctx, &platform.Env{Vars: platform.MapVars{}}, chatTTSInput{
		ChannelID: "100", RawMessage: "Hola Kappañ ñandú😀😀😀", Source: "ast",
		PreferredMode: "default", EmoteNames: []string{"Kappañ"}, HasEmoteNames: true,
	}, &deps)
	if result.Error {
		t.Fatalf("success pipeline errored: %+v", result)
	}
	if successPayload.Text != "Hola ña" || !json.Valid([]byte(`"`+successPayload.Text+`"`)) {
		t.Fatalf("truncated multibyte text = %q", successPayload.Text)
	}

	redemption := defaults
	redemption.MaxLength = 280
	var redemptionPayload chatTTSPayload
	deps = chatTTSDependencies{
		LoadSettings: func(context.Context, *platform.Env, string) (chatTTSSettings, error) {
			return redemption, nil
		},
		Request: func(_ context.Context, _ *platform.Env, _ string, payload chatTTSPayload) chatTTSResult {
			redemptionPayload = payload
			return chatTTSResult{}
		},
	}
	result = chatQueueDefaultTTS(ctx, &platform.Env{Vars: platform.MapVars{}}, chatTTSInput{
		ChannelID: "100", RawMessage: "Hola [happy]", Source: "ast", Redemption: true,
		PreferredMode: "clone", CloneName: "rias_gremory", UserName: "Vista", UserLogin: "viewer",
		HasEmoteNames: true,
	}, &deps)
	if result.Error || redemptionPayload.Meta.Source != "redemption" || redemptionPayload.Text != "Hola [happy]" ||
		redemptionPayload.Mode != "clone" || redemptionPayload.Provider != "fish" || redemptionPayload.CloneName != "rias_gremory" ||
		redemptionPayload.Voice != "" || redemptionPayload.RequestedBy.UserName != "Vista" {
		t.Fatalf("redemption payload = %+v result=%+v", redemptionPayload, result)
	}
	encoded, err := chatMarshalJSONNoEscape(redemptionPayload)
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]any
	if err := json.Unmarshal(encoded, &wire); err != nil {
		t.Fatal(err)
	}
	if _, exists := wire["voice"]; exists {
		t.Fatalf("empty voice serialized: %s", encoded)
	}
	if wire["cloneName"] != "rias_gremory" {
		t.Fatalf("cloneName wire = %#v", wire["cloneName"])
	}

	var standardPayload chatTTSPayload
	standard := defaults
	deps = chatTTSDependencies{
		LoadSettings: func(context.Context, *platform.Env, string) (chatTTSSettings, error) {
			return standard, nil
		},
		Request: func(_ context.Context, _ *platform.Env, _ string, payload chatTTSPayload) chatTTSResult {
			standardPayload = payload
			return chatTTSResult{}
		},
	}
	result = chatQueueDefaultTTS(ctx, &platform.Env{Vars: platform.MapVars{}}, chatTTSInput{
		ChannelID: "100", RawMessage: "Hola", Source: "ast", PreferredMode: "kokoro",
		CloneName: "ef_dora", HasEmoteNames: true,
	}, &deps)
	if result.Error || standardPayload.Provider != "kokoro" || standardPayload.Mode != "speak" ||
		standardPayload.Voice != "ef_dora" || standardPayload.CloneName != "" {
		t.Fatalf("standard payload = %+v", standardPayload)
	}

	// Empty raw message is rejected before settings are loaded.
	settingsCalls := 0
	refusals = nil
	deps = chatTTSDependencies{
		LoadSettings: func(context.Context, *platform.Env, string) (chatTTSSettings, error) {
			settingsCalls++
			return defaults, nil
		},
		RecordRefusal: func(_ context.Context, _ *platform.Env, refusal chatTTSRefusal) {
			refusals = append(refusals, refusal)
		},
	}
	result = chatQueueDefaultTTS(ctx, &platform.Env{Vars: platform.MapVars{}}, chatTTSInput{ChannelID: "100", RawMessage: "   ", Source: "ast"}, &deps)
	if !result.Error || result.Code != "empty_text" || settingsCalls != 0 || len(refusals) != 1 ||
		refusals[0].Code != "empty_text" || chatTTSRefusalActivity(refusals[0]).Outcome != "skipped" {
		t.Fatalf("empty refusal = result %+v settings=%d refusals=%+v", result, settingsCalls, refusals)
	}

	outcomeCases := []struct {
		status int
		code   string
		o, r   string
	}{
		{403, "tts_disabled", "skipped", "tts_disabled"},
		{400, "no_voice", "failed", "no_voice"},
		{409, "", "failed", "no_speech_page"},
		{429, "", "skipped", "queue_full"},
		{403, "", "skipped", "tts_disabled"},
		{500, "", "failed", "error"},
	}
	for _, tc := range outcomeCases {
		o, r := chatTTSRequestOutcome(tc.status, tc.code)
		if o != tc.o || r != tc.r {
			t.Fatalf("outcome(%d,%q) = %s/%s want %s/%s", tc.status, tc.code, o, r, tc.o, tc.r)
		}
	}
}

func TestChatTTSStatusAndControl(t *testing.T) {
	ctx := context.Background()
	twitch := &chatTestTwitch{token: "owner-token"}
	var httpCalls []map[string]any
	var responseStatus int
	var responseBody string
	var responseErr error
	doer := platform.DoerFunc(func(request *http.Request) (*http.Response, error) {
		var raw []byte
		if request.Body != nil {
			raw, _ = io.ReadAll(request.Body)
		}
		entry := map[string]any{
			"method": request.Method,
			"url":    request.URL.String(),
			"auth":   request.Header.Get("Authorization"),
		}
		if len(raw) > 0 {
			var decoded map[string]any
			_ = json.Unmarshal(raw, &decoded)
			entry["body"] = decoded
		}
		httpCalls = append(httpCalls, entry)
		if responseErr != nil {
			return nil, responseErr
		}
		return chatTestHTTPResponse(responseStatus, responseBody), nil
	})
	env := &platform.Env{Twitch: twitch, HTTP: doer, Vars: platform.MapVars{}}
	call := chatTestCall(env, "123")

	responseStatus = 200
	responseBody = `{"error":false,"message":"TTS status","status":200,"data":{"connected":true,"playing":true,"preparing":false,"queueLength":3}}`
	value, err := chatTTSStatusHandler(ctx, call, nil)
	if err != nil || value != "TTS: connected · playing · 3 queued" {
		t.Fatalf("tts.status = %#v, %v", value, err)
	}
	if len(httpCalls) != 1 || httpCalls[0]["method"] != http.MethodGet ||
		httpCalls[0]["url"] != "http://localhost:3000/speech/123/status" || httpCalls[0]["auth"] != "Bearer owner-token" {
		t.Fatalf("status HTTP = %#v", httpCalls)
	}
	value, _ = chatTTSConnectedHandler(ctx, call, nil)
	if value != true {
		t.Fatalf("tts.connected = %#v", value)
	}
	value, _ = chatTTSQueueLengthHandler(ctx, call, nil)
	if value != int(3) {
		t.Fatalf("tts.queue.length = %#v", value)
	}

	// Usage, platform and lookup failure paths.
	if value, _ := chatTTSStatusHandler(ctx, call, []ast.Value{"extra"}); value != "Usage: $(tts.status)" {
		t.Fatalf("tts.status args = %#v", value)
	}
	if value, _ := chatTTSConnectedHandler(ctx, call, []ast.Value{"extra"}); value != false {
		t.Fatalf("tts.connected args = %#v", value)
	}
	if value, _ := chatTTSQueueLengthHandler(ctx, call, []ast.Value{"extra"}); value != int(-1) {
		t.Fatalf("tts.queue.length args = %#v", value)
	}
	kickCall := chatTestCall(env, "123")
	kickCall.Context.Platform = "kick"
	if value, _ := chatTTSStatusHandler(ctx, kickCall, nil); value != "Error: TTS status currently requires a Twitch channel" {
		t.Fatalf("tts.status kick = %#v", value)
	}
	if value, _ := chatTTSConnectedHandler(ctx, kickCall, nil); value != false {
		t.Fatalf("tts.connected kick = %#v", value)
	}
	if value, _ := chatTTSQueueLengthHandler(ctx, kickCall, nil); value != int(-1) {
		t.Fatalf("tts.queue.length kick = %#v", value)
	}

	responseStatus = 503
	responseBody = `{"error":true,"message":"fixture unavailable","status":503}`
	if value, _ := chatTTSStatusHandler(ctx, call, nil); value != "Error: fixture unavailable" {
		t.Fatalf("tts.status provider error = %#v", value)
	}
	if value, _ := chatTTSConnectedHandler(ctx, call, nil); value != false {
		t.Fatalf("tts.connected provider error = %#v", value)
	}
	if value, _ := chatTTSQueueLengthHandler(ctx, call, nil); value != int(-1) {
		t.Fatalf("tts.queue.length provider error = %#v", value)
	}
	responseStatus = 500
	responseBody = `not json`
	if value, _ := chatTTSStatusHandler(ctx, call, nil); value != "Error: TTS status is temporarily unavailable" {
		t.Fatalf("tts.status invalid JSON = %#v", value)
	}
	twitch.token = ""
	if value, _ := chatTTSStatusHandler(ctx, call, nil); value != "Error: Reconnect the channel owner’s account in the dashboard" {
		t.Fatalf("tts.status no token = %#v", value)
	}
	twitch.token = "owner-token"

	// Control success and errors.
	responseStatus = 200
	responseBody = `{"error":false,"message":"TTS control applied","status":200}`
	httpCalls = nil
	value, err = chatTTSActionHandler("skip")(ctx, call, nil)
	if err != nil || value != "" || len(httpCalls) != 1 || httpCalls[0]["method"] != http.MethodPost ||
		httpCalls[0]["url"] != "http://localhost:3000/speech/123/control" || httpCalls[0]["auth"] != "Bearer owner-token" {
		t.Fatalf("tts.skip = %#v err=%v calls=%#v", value, err, httpCalls)
	}
	body, _ := httpCalls[0]["body"].(map[string]any)
	if body["action"] != "skip" {
		t.Fatalf("control body = %#v", httpCalls[0]["body"])
	}
	if value, _ := chatTTSActionHandler("clear")(ctx, call, []ast.Value{"456"}); value != "Usage: $(tts.clear)" {
		t.Fatalf("tts.clear usage = %#v", value)
	}
	if value, _ := chatTTSActionHandler("refresh")(ctx, kickCall, nil); value != "Error: TTS controls currently require a Twitch channel" {
		t.Fatalf("tts.refresh kick = %#v", value)
	}
	responseStatus = 500
	responseBody = `{"error":true,"message":"fixture unavailable"}`
	if value, _ := chatTTSActionHandler("clear")(ctx, call, nil); value != "Error: fixture unavailable" {
		t.Fatalf("tts.clear provider error = %#v", value)
	}
	responseErr = errors.New("network down")
	if value, _ := chatTTSActionHandler("refresh")(ctx, call, nil); value != "Error: TTS controls are temporarily unavailable" {
		t.Fatalf("tts.refresh transport error = %#v", value)
	}
	responseErr = nil
	twitch.token = ""
	if value, _ := chatTTSActionHandler("skip")(ctx, call, nil); value != "Error: Reconnect the channel owner’s account in the dashboard" {
		t.Fatalf("tts.skip no token = %#v", value)
	}

	// Custom internal API base is respected.
	twitch.token = "owner-token"
	responseStatus = 200
	responseBody = `{"error":false,"message":"TTS status","data":{"connected":false,"playing":false,"preparing":false,"queueLength":0}}`
	httpCalls = nil
	customEnv := &platform.Env{Twitch: twitch, HTTP: doer, Vars: platform.MapVars{"INTERNAL_API_URL": "http://custom-api:3100"}}
	customCall := chatTestCall(customEnv, "123")
	if value, _ := chatTTSStatusHandler(ctx, customCall, nil); value != "TTS: disconnected · idle · 0 queued" {
		t.Fatalf("custom base status = %#v", value)
	}
	if len(httpCalls) != 1 || httpCalls[0]["url"] != "http://custom-api:3100/speech/123/status" {
		t.Fatalf("custom base call = %#v", httpCalls)
	}
}

func TestChatRegistrationMetadata(t *testing.T) {
	registry := ast.NewRegistry()
	if err := registerChat(registry, Adapters{}); err != nil {
		t.Fatalf("registerChat: %v", err)
	}
	names := []string{
		"announce", "announcement", "shoutout", "chat.announcement", "chat.send",
		"trigger.send",
		"ban.time", "twitch.modiversary", "twitch.streak", "raid.channel", "raid.login", "raid.viewers",
		"cheer.amount", "cheer.message", "sub.tier", "sub.months", "gifted.user", "gift.count",
		"hypetrain.progress", "hypetrain.level", "hypetrain.end", "shoutout.channel", "reward.input", "redemption.input",
		"tts.status", "tts.connected", "tts.queue.length", "tts.skip", "tts.clear", "tts.refresh",
		"tts", "tts.standard", "tts.quality", "tts.ai", "tts.speak", "tts.piper", "tts.kokoro", "tts.clone", "tts.fish",
	}
	if len(registry.Names()) != len(names) {
		t.Fatalf("registered %d names, want %d: %v", len(registry.Names()), len(names), registry.Names())
	}
	for _, name := range names {
		if _, _, ok := registry.Lookup(name); !ok {
			t.Fatalf("missing function %s", name)
		}
	}
	announce, _ := registry.GetMetadata("announce")
	if announce.Category != "chat" || announce.MinUserLevel != 7 || announce.AliasOf != "" {
		t.Fatalf("announce metadata = %+v", announce)
	}
	announcement, _ := registry.GetMetadata("announcement")
	if announcement.AliasOf != "announce" || announcement.MinUserLevel != 7 || announcement.Syntax != announce.Syntax {
		t.Fatalf("announcement metadata = %+v", announcement)
	}
	chatAnnouncement, _ := registry.GetMetadata("chat.announcement")
	if chatAnnouncement.AliasOf != "announce" {
		t.Fatalf("chat.announcement metadata = %+v", chatAnnouncement)
	}
	trigger, _ := registry.GetMetadata("trigger.send")
	if trigger.Category != "trigger" || trigger.MinUserLevel != 7 || trigger.Syntax != "trigger.send trigger_name [true|false]" {
		t.Fatalf("trigger metadata = %+v", trigger)
	}
	streak, _ := registry.GetMetadata("twitch.streak")
	if streak.Category != "event-data" || len(streak.Surfaces) != 1 || streak.Surfaces[0] != "authoring" {
		t.Fatalf("streak metadata = %+v", streak)
	}
	redemption, _ := registry.GetMetadata("redemption.input")
	if redemption.AliasOf != "reward.input" || len(redemption.Surfaces) != 1 || redemption.Surfaces[0] != "authoring" {
		t.Fatalf("redemption metadata = %+v", redemption)
	}
	status, _ := registry.GetMetadata("tts.status")
	if status.Category != "tts" || status.MinUserLevel != 1 || status.Destructive {
		t.Fatalf("status metadata = %+v", status)
	}
	skip, _ := registry.GetMetadata("tts.skip")
	if skip.Category != "tts" || skip.MinUserLevel != 7 || !skip.Destructive {
		t.Fatalf("skip metadata = %+v", skip)
	}
	speak, _ := registry.GetMetadata("tts.speak")
	if !speak.Legacy || speak.AliasOf != "tts.standard" {
		t.Fatalf("speak metadata = %+v", speak)
	}
	clone, _ := registry.GetMetadata("tts.clone")
	if !clone.Legacy || clone.AliasOf != "tts.ai" {
		t.Fatalf("clone metadata = %+v", clone)
	}
	if strings.Contains(registry.Names()[0], ".") {
		// order sanity only
	}
}
