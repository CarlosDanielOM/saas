package functions

import (
	"context"
	"strings"

	"dimacron/internal/ast"
	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/twitch"
)

type ttsService struct {
	env      *core.Env
	settings func(*ast.Call) (ttsSettings, error)
	emotes   func(*ast.Call) []string
	token    func(context.Context, string, twitch.Secret) (twitch.Secret, error)
	activity ast.ActivityRecorder
}

func registerTts(r *ast.Registry, d Deps) error {
	s := ttsService{
		env: d.Env, activity: d.Activity, token: d.Twitch.AccessToken,
		settings: func(c *ast.Call) (ttsSettings, error) { return ttsReadSettings(c, d) },
		emotes:   ttsEmotes(d),
	}
	return s.register(r)
}

func (s ttsService) register(r *ast.Registry) error {
	for _, m := range ttsCatalog {
		name, _, _ := strings.Cut(m.Syntax, " ")
		if err := r.Register(name, func(c *ast.Call) (ast.Value, error) {
			switch name {
			case "tts.status", "tts.connected", "tts.queue.length", "tts.skip", "tts.clear", "tts.refresh":
				return s.manage(c, name), nil
			default:
				return s.speak(c, name)
			}
		}, &m); err != nil {
			return err
		}
	}
	return nil
}

// These handlers use args.map(String), including explicit nulls.
func ttsText(args []ast.Value, fallback string) string {
	if len(args) == 0 {
		return ast.Trim(fallback)
	}
	words := make([]string, len(args))
	for i, value := range args {
		words[i] = ast.JSString(value)
	}
	return ast.Trim(strings.Join(words, " "))
}

type ttsLine struct{ text, voice, provider string }

func ttsParse(c *ast.Call, name string) (ttsLine, string) {
	line := ttsLine{text: ttsText(c.Args, c.Exec.Argument)}
	switch name {
	case "tts.kokoro", "tts.clone", "tts.fish":
		line.provider = "fish"
		usage := "Usage: $(" + name + " clone_name message)"
		if name == "tts.kokoro" {
			line.provider = "kokoro"
			usage = "Usage: $(tts.kokoro voice_name text)"
		}
		if len(c.Args) > 1 {
			if argumentTruthy(c.Args[0]) {
				line.voice = ast.Trim(ast.JSString(c.Args[0]))
			}
			line.text = ttsText(c.Args[1:], "")
		} else {
			words := strings.FieldsFunc(c.Exec.Argument, doc.IsJSSpace)
			if len(words) < 2 {
				return line, usage
			}
			line.voice, line.text = words[0], strings.Join(words[1:], " ")
		}
		if line.voice == "" || line.text == "" {
			return line, usage
		}
	case "tts.standard":
		line.provider = "kokoro"
		words := strings.FieldsFunc(line.text, doc.IsJSSpace)
		if len(words) > 1 && ttsVoices[strings.ToLower(words[0])] {
			line.voice, line.text = strings.ToLower(words[0]), strings.Join(words[1:], " ")
		}
	case "tts.quality":
		line.provider = "minimax"
		words := strings.FieldsFunc(line.text, doc.IsJSSpace)
		if len(words) > 1 {
			if canonical, ok := ttsQualityVoices[strings.ToLower(words[0])]; ok {
				line.voice, line.text = canonical, strings.Join(words[1:], " ")
			}
		}
	case "tts.speak", "tts.piper":
		line.provider = "kokoro"
	case "tts.ai":
		line.provider = "fish"
		if prefix, rest, ok := strings.Cut(line.text, ":"); ok && strings.EqualFold(ast.Trim(prefix), "voice") {
			rest = ast.Trim(rest)
			if i := strings.IndexFunc(rest, doc.IsJSSpace); i > 0 {
				line.voice, line.text = rest[:i], ast.Trim(rest[i:])
			}
		}
	}
	if line.text == "" {
		return line, "Usage: $(" + name + " message)"
	}
	return line, ""
}

func ttsSource(event map[string]any) string {
	if _, ok := event["redeemed_at"].(string); ok && (doc.Map(event, "reward") != nil || doc.Array(event, "reward") != nil) {
		return "redemption"
	}
	return "ast"
}

func (l ttsLine) payload(ec *ast.ExecutionContext, settings ttsSettings, text string) map[string]any {
	user := ec.UserDisplayName
	if user == "" {
		user = ec.UserLogin
	}
	p := map[string]any{
		"provider": l.provider, "mode": "speak", "text": text, "language": settings.language,
		"requestedBy": map[string]any{"userID": ec.UserID, "userLogin": ec.UserLogin, "userName": ast.Trim(user), "userLevel": ec.UserLevel},
		"meta":        map[string]any{"source": ttsSource(ec.EventData), "originalText": l.text, "skipEmotes": settings.skipEmotes, "stripLinks": settings.stripLinks},
	}
	if l.provider == "fish" {
		p["mode"] = "clone"
		if l.voice != "" {
			p["cloneName"] = l.voice
		}
	} else if l.voice != "" {
		p["voice"] = l.voice
	}
	return p
}

func (s ttsService) speak(c *ast.Call, name string) (ast.Value, error) {
	line, usage := ttsParse(c, name)
	if usage != "" {
		return usage, nil
	}
	settings, err := s.settings(c)
	if err != nil {
		s.refused(c.Exec, line.text, "", ttsFailure{message: "TTS settings unavailable"})
		return nil, err
	}
	if !settings.enabled {
		failure := ttsFailure{403, "tts_disabled", "TTS is disabled for this channel"}
		s.refused(c.Exec, line.text, "", failure)
		return failure.message, nil
	}
	if line.provider == "" {
		line.provider = settings.provider
	}
	names := ttsEventEmotes(c.Exec.EventData)
	if settings.skipEmotes && names == nil {
		names = s.emotes(c)
	}
	text := settings.normalize(line, names)
	failure := ttsFailure{400, "text_rejected", "No speakable text remained after filtering"}
	if text != "" {
		// Speech synthesis, provider fallback and usage accounting belong to the API.
		failure = s.queue(c, line.payload(c.Exec, settings, text))
	}
	if failure.message != "" {
		s.refused(c.Exec, line.text, line.provider, failure)
	}
	return failure.message, nil
}

type ttsFailure struct {
	status        int
	code, message string
}

func (f ttsFailure) outcome() (string, string) {
	switch f.code {
	case "empty_text", "tts_disabled", "text_rejected", "queue_full":
		return "skipped", f.code
	case "no_voice", "no_speech_page", "busy", "streamer_not_found":
		return "failed", f.code
	}
	switch f.status {
	case 403:
		return "skipped", "tts_disabled"
	case 400:
		return "skipped", "text_rejected"
	case 409:
		return "failed", "no_speech_page"
	case 429:
		return "skipped", "queue_full"
	}
	return "failed", "error"
}

func (s ttsService) refused(ec *ast.ExecutionContext, text, provider string, f ttsFailure) {
	if s.activity == nil {
		return
	}
	defer func() { recover() }()
	outcome, reason := f.outcome()
	row := ast.ActivityInput{Kind: "voice", Name: "request", ChannelID: ec.BroadcasterID, Text: text, Outcome: outcome, Reason: reason, Data: map[string]any{"source": ttsSource(ec.EventData), "error": f.message}}
	if provider != "" {
		row.Data["provider"] = provider
	}
	if ec.UserID != "" || ec.UserLogin != "" || ec.UserDisplayName != "" {
		row.Actor = &ast.ActivityActor{ID: ec.UserID, Login: ec.UserLogin, Name: ec.UserDisplayName}
	}
	s.activity.RecordActivity(row)
}
