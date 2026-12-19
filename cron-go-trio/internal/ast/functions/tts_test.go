package functions

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"dimacron/internal/ast"
	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/twitch"
	"go.mongodb.org/mongo-driver/v2/bson"
)

type ttsTestHTTP func(*http.Request) (*http.Response, error)

func (f ttsTestHTTP) Do(r *http.Request) (*http.Response, error) { return f(r) }
func ttsResponse(status int, body string) (*http.Response, error) {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
}

type ttsRows []ast.ActivityInput

func (r *ttsRows) RecordActivity(a ast.ActivityInput) { *r = append(*r, a) }

func TestTtsOwnerAuthorityAndStatus(t *testing.T) {
	tokens, requests := 0, 0
	body := "{\"data\":{\"playing\":true,\"preparing\":true,\"connected\":true,\"queueLength\":2}}"
	s := ttsService{env: &core.Env{Vars: core.MapVars{"NODE_ENV": "production"}}, token: func(_ context.Context, id string, rejected twitch.Secret) (twitch.Secret, error) {
		tokens++
		if id != "42" || rejected != "" {
			t.Fatal("wrong owner")
		}
		return "fixture", nil
	}}
	s.env.HTTP = ttsTestHTTP(func(req *http.Request) (*http.Response, error) {
		requests++
		if _, ok := req.Context().Deadline(); !ok || req.Header.Get("Authorization") != "Bearer fixture" || req.URL.Host != "dima-server:3000" {
			t.Fatal("owner boundary or timeout")
		}
		switch req.URL.Path {
		case "/speech/42/control":
			data, _ := io.ReadAll(req.Body)
			if req.Method != "POST" || string(data) != "{\"action\":\"clear\"}" {
				t.Fatal(string(data))
			}
		case "/speech/42/status":
			if req.Method != "GET" {
				t.Fatal(req.Method)
			}
		default:
			t.Fatal(req.URL.Path)
		}
		return ttsResponse(200, body)
	})
	reg := ast.NewRegistry()
	if err := s.register(reg); err != nil {
		t.Fatal(err)
	}
	if len(reg.All()) != 15 {
		t.Fatal(reg.All())
	}
	eng, err := ast.NewEngine(nil, ast.Options{Functions: reg})
	if err != nil {
		t.Fatal(err)
	}
	ec := ast.NewExecutionContext()
	ec.BroadcasterID, ec.UserID = "42", "99"
	for _, name := range []string{"tts.skip", "tts.clear", "tts.refresh"} {
		entry, _ := reg.Lookup(name)
		if !entry.Metadata.Destructive || entry.Metadata.MinUserLevel != 7 {
			t.Fatal(name)
		}
		ec.UserLevel = 6
		out, err := eng.Render(t.Context(), "$("+name+")", ec)
		if err != nil || out.Text != ast.PermissionDeniedMessage(name, 7, 6) || tokens != 0 || requests != 0 {
			t.Fatal(out.Text, err)
		}
	}
	ec.UserLevel = 7
	out, err := eng.Render(t.Context(), "$(tts.clear)$(tts.status)", ec)
	if err != nil || out.Text != "TTS: connected · playing · 2 queued" || tokens != 2 || requests != 2 {
		t.Fatal(out.Text, err)
	}
	c := &ast.Call{Ctx: t.Context(), Exec: ec}
	body = "{\"data\":{\"playing\":false,\"preparing\":false,\"connected\":true,\"queueLength\":1.5}}"
	if s.manage(c, "tts.connected") != false || s.manage(c, "tts.queue.length") != float64(-1) || s.manage(c, "tts.status") != "Error: Unable to read TTS status" {
		t.Fatal("malformed status accepted")
	}
	body = "invalid"
	if s.manage(c, "tts.clear") != "Error: TTS controls are temporarily unavailable" {
		t.Fatal("bad control response")
	}
	ec.Platform = "kick"
	if s.manage(c, "tts.clear") != "Error: TTS controls currently require a Twitch channel" || tokens != 6 {
		t.Fatal(tokens)
	}
}

func TestTtsQueueRefusalAndAmbiguousFailure(t *testing.T) {
	ec := ast.NewExecutionContext()
	ec.BroadcasterID, ec.UserID, ec.UserLogin, ec.UserDisplayName = "42", "99", "chatter", " Zoë "
	ec.EventData = map[string]any{"reward": bson.M{}, "redeemed_at": "now", "message": bson.M{"fragments": bson.A{bson.M{"type": "emote", "text": "外部"}}}}
	c := &ast.Call{Ctx: t.Context(), Exec: ec, Args: []any{"voice", ":", "gojo", "外部 [laughing] 🎤 https://site.test/a"}}
	settings := ttsNormalizeSettings(bson.M{"defaultLanguage": "en"})
	var rows ttsRows
	requests := 0
	s := ttsService{env: &core.Env{Vars: core.MapVars{"INTERNAL_API_URL": "http://speech.test"}}, activity: &rows,
		settings: func(*ast.Call) (ttsSettings, error) { return settings, nil }}
	s.env.HTTP = ttsTestHTTP(func(req *http.Request) (*http.Response, error) {
		requests++
		raw, _ := io.ReadAll(req.Body)
		p, err := doc.ParseObject(raw)
		if req.Header.Get("Authorization") != "" || req.Method != "POST" || req.URL.String() != "http://speech.test/speech/42" || err != nil {
			t.Fatal("speech API", err)
		}
		for key, want := range map[string]string{"mode": "clone", "provider": "fish", "cloneName": "gojo", "language": "en", "text": "[laugh] 🎤 [link]", "requestedBy.userName": "Zoë", "requestedBy.userID": "99", "meta.source": "redemption", "meta.originalText": "外部 [laughing] 🎤 https://site.test/a"} {
			if doc.String(p, key) != want {
				t.Fatalf("%s = %v", key, doc.Get(p, key))
			}
		}
		if requests == 1 {
			return ttsResponse(429, "{\"message\":\"Full\",\"code\":\"queue_full\"}")
		}
		return nil, errors.New("uncertain write")
	})
	for i, want := range []string{"Full", "Internal server error"} {
		got, err := s.speak(c, "tts.ai")
		if got != want || err != nil || requests != i+1 || len(rows) != requests {
			t.Fatal(got, err, requests, rows)
		}
	}
	if rows[0].Outcome != "skipped" || rows[0].Reason != "queue_full" || rows[0].Actor.ID != "99" || rows[0].Data["source"] != "redemption" || rows[0].Data["provider"] != "fish" || rows[1].Outcome != "failed" {
		t.Fatal(rows)
	}
	c.Args = []any{"外部 [laugh]"}
	if got, _ := s.speak(c, "tts.standard"); got != "No speakable text remained after filtering" || rows[2].Reason != "text_rejected" {
		t.Fatal(got)
	}
	settings.enabled = false
	if got, _ := s.speak(c, "tts"); got != "TTS is disabled for this channel" || rows[3].Data["provider"] != nil {
		t.Fatal(got)
	}
	if got, _ := s.speak(c, "tts.quality"); got != "TTS is disabled for this channel" {
		t.Fatal(got)
	}
	s.settings = func(*ast.Call) (ttsSettings, error) { return ttsSettings{}, errors.New("offline") }
	if _, err := s.speak(c, "tts.quality"); err == nil || requests != 2 {
		t.Fatal(err, requests)
	}
}

func TestTtsLegacyParsingAndUTF8Filtering(t *testing.T) {
	for _, test := range []struct{ name, raw, voice, text string }{
		{"tts.standard", "AF_HEART hola  🌞", "af_heart", "hola 🌞"},
		{"tts.speak", "af_heart hola", "", "af_heart hola"},
		{"tts.piper", "af_heart hola", "", "af_heart hola"},
		{"tts.standard", "af_heart", "", "af_heart"},
		{"tts.quality", "english_trustworth_man hello chat", "English_Trustworth_Man", "hello chat"},
		{"tts.quality", "hello chat", "", "hello chat"},
		{"tts.ai", "VOICE : gojo 🔊", "gojo", "🔊"},
		{"tts.clone", "gojo escucha", "gojo", "escucha"},
		{"tts.kokoro", "ef_dora habla", "ef_dora", "habla"},
		{"tts.fish", "gojo escucha", "gojo", "escucha"},
	} {
		line, msg := ttsParse(&ast.Call{Exec: &ast.ExecutionContext{Argument: test.raw}}, test.name)
		if msg != "" || line.voice != test.voice || line.text != test.text {
			t.Error(test, line, msg)
		}
	}
	s := ttsNormalizeSettings(bson.M{"provider": "piper", "filters": bson.M{"freeformTags": true, "maxLength": 1, "expressiveTags": bson.M{"clear throat": false, "inline": bson.M{"longPause": false}}}, "queue": bson.M{"maxItems": "35"}})
	if s.maxItems != 20 || s.maxLength != 30 || s.provider != "kokoro" {
		t.Fatal(s)
	}
	l := ttsLine{text: "[clear  throat] <long - pause>[ Suave   🦊 ]\x00 <loud>sí</loud>", provider: "fish"}
	if got := s.normalize(l, nil); got != doc.LimitRunes("[Suave 🦊] <shouting>sí</shouting>", 30) {
		t.Fatal(got)
	}
	l.text = strings.Repeat("🎵", 31)
	if got := s.normalize(l, nil); got != strings.Repeat("🎵", 30) {
		t.Fatal(got)
	}
	if ttsEventEmotes(map[string]any{"message": bson.M{"fragments": bson.A{}}}) == nil {
		t.Fatal("empty list must suppress Helix fallback")
	}
}

func TestTtsDefaultAndStandardSpeech(t *testing.T) {
	settings := ttsNormalizeSettings(bson.M{"provider": "fish"})
	var bodies []bson.D
	s := ttsService{
		env: &core.Env{Vars: core.MapVars{}, HTTP: ttsTestHTTP(func(req *http.Request) (*http.Response, error) {
			data, _ := io.ReadAll(req.Body)
			p, err := doc.ParseObject(data)
			if err != nil {
				t.Fatal(err)
			}
			bodies = append(bodies, p)
			return ttsResponse(200, "{\"error\":false}")
		})},
		settings: func(*ast.Call) (ttsSettings, error) { return settings, nil },
		emotes:   func(*ast.Call) []string { return []string{"Kappa", "channelWave"} },
	}
	r := ast.NewRegistry()
	if err := s.register(r); err != nil {
		t.Fatal(err)
	}
	engine, err := ast.NewEngine(nil, ast.Options{Functions: r})
	if err != nil {
		t.Fatal(err)
	}
	ec := ast.NewExecutionContext()
	ec.BroadcasterID = "42"
	ec.Argument = "Kappa hola channelWave"
	out, err := engine.Render(t.Context(), "$(tts)$(tts.standard ef_dora Hola)$(tts.piper ef_dora Hola)", ec)
	if err != nil || out.Text != "" || len(bodies) != 3 {
		t.Fatal(out.Text, err, bodies)
	}
	for i, want := range []struct{ provider, voice, text string }{
		{"fish", "", "hola"}, {"kokoro", "ef_dora", "Hola"}, {"kokoro", "", "ef_dora Hola"},
	} {
		p := bodies[i]
		if doc.String(p, "provider") != want.provider || doc.String(p, "voice") != want.voice || doc.String(p, "text") != want.text || doc.String(p, "meta.source") != "ast" {
			t.Fatal(p)
		}
	}
}
