package email

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"dimacron/internal/core"
)

type stubHTTP func(*http.Request) (*http.Response, error)

func (f stubHTTP) Do(req *http.Request) (*http.Response, error) { return f(req) }

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

type stubLogger struct {
	warns  []string
	errors []string
}

func (l *stubLogger) Info(string, core.Fields)        {}
func (l *stubLogger) Warn(msg string, _ core.Fields)  { l.warns = append(l.warns, msg) }
func (l *stubLogger) Error(msg string, _ core.Fields) { l.errors = append(l.errors, msg) }

type fixedClock struct{ now time.Time }

func (c fixedClock) Now() time.Time                             { return c.now }
func (c fixedClock) After(time.Duration) <-chan time.Time       { ch := make(chan time.Time); return ch }
func (c fixedClock) Sleep(context.Context, time.Duration) error { return nil }

func jsonResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestSendFailsClosedWithoutKeyOrRecipient(t *testing.T) {
	called := false
	log := &stubLogger{}
	env := &core.Env{
		Vars: core.MapVars{},
		HTTP: stubHTTP(func(*http.Request) (*http.Response, error) {
			called = true
			return jsonResponse(200, `{"id":"ok"}`), nil
		}),
		Log: log,
	}
	client := New(env)

	_, err := client.Send(context.Background(), Message{To: []string{"user@example.test"}, Subject: "Hi", HTML: "<p>Hi</p>", Text: "Hi"})
	if !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("expected ErrNotConfigured, got %v", err)
	}
	if called {
		t.Fatal("expected zero HTTP requests without RESEND_API_KEY")
	}

	env.Vars = core.MapVars{"RESEND_API_KEY": "re_secret_test"}
	for _, recipients := range [][]string{nil, {}, {""}, {"   "}, {"a@b.test", ""}} {
		_, err = client.Send(context.Background(), Message{To: recipients, Subject: "Hi", HTML: "<p>Hi</p>", Text: "Hi"})
		if !errors.Is(err, ErrNoRecipient) {
			t.Fatalf("recipients %v: expected ErrNoRecipient, got %v", recipients, err)
		}
	}
	if called {
		t.Fatal("expected zero HTTP requests with missing recipients")
	}
}

func TestSendRenderedPreservesPersistedPayloadAndIdempotencyKey(t *testing.T) {
	var gotAuth, gotIdem, gotURL string
	var gotBody map[string]any
	env := &core.Env{
		Vars: core.MapVars{
			"RESEND_API_KEY":      "re_live_secret_123",
			"EMAIL_FROM":          "Default <default@example.test>",
			"RESEND_API_BASE_URL": "https://resend.test",
		},
		HTTP: stubHTTP(func(req *http.Request) (*http.Response, error) {
			gotAuth = req.Header.Get("Authorization")
			gotIdem = req.Header.Get("Idempotency-Key")
			gotURL = req.URL.String()
			raw, err := io.ReadAll(req.Body)
			if err != nil {
				t.Fatalf("read body: %v", err)
			}
			if err := json.Unmarshal(raw, &gotBody); err != nil {
				t.Fatalf("unmarshal body: %v", err)
			}
			return jsonResponse(200, `{"id":"em_123"}`), nil
		}),
	}
	client := New(env)

	persisted := Message{
		From:    "Persisted <vod@notifications.domdimabot.com>",
		To:      []string{"streamer@example.test"},
		Subject: "Tus clips están listos — Sofía 🎮",
		HTML:    "<p>Hola Sofía 🎮 配信者</p>",
		Text:    "Hola Sofía 🎮 配信者",
	}
	res, err := client.SendRendered(context.Background(), persisted, "clip-recommendation-complete:job-42")
	if err != nil {
		t.Fatalf("SendRendered failed: %v", err)
	}
	if res.ID != "em_123" {
		t.Fatalf("expected id em_123, got %q", res.ID)
	}
	if gotURL != "https://resend.test/emails" {
		t.Fatalf("unexpected URL %q", gotURL)
	}
	if gotAuth != "Bearer re_live_secret_123" {
		t.Fatalf("unexpected auth header %q", gotAuth)
	}
	if gotIdem != "clip-recommendation-complete:job-42" {
		t.Fatalf("unexpected Idempotency-Key %q", gotIdem)
	}
	if gotBody["from"] != persisted.From {
		t.Fatalf("expected persisted From %q, got %v", persisted.From, gotBody["from"])
	}
	if gotBody["html"] != persisted.HTML || gotBody["text"] != persisted.Text || gotBody["subject"] != persisted.Subject {
		t.Fatalf("persisted multibyte content altered: %+v", gotBody)
	}
	if _, leaked := gotBody["IdempotencyKey"]; leaked {
		t.Fatal("IdempotencyKey must not be serialized into JSON body")
	}
}

func TestSendProviderFailureAndNoRedirect(t *testing.T) {
	env := &core.Env{
		Vars: core.MapVars{"RESEND_API_KEY": "re_top_secret_999"},
		HTTP: stubHTTP(func(*http.Request) (*http.Response, error) {
			return jsonResponse(429, `{"statusCode":429,"name":"rate_limit_exceeded","message":"re_top_secret_999 rate limited"}`), nil
		}),
	}
	client := New(env)

	_, err := client.Send(context.Background(), Message{To: []string{"u@example.test"}, Subject: "s", HTML: "<p>a</p>", Text: "a"})
	var httpErr *HTTPError
	if !errors.As(err, &httpErr) {
		t.Fatalf("expected *HTTPError, got %v", err)
	}
	if httpErr.Status != 429 || httpErr.Name != "rate_limit_exceeded" {
		t.Fatalf("unexpected HTTPError: %+v", httpErr)
	}
	if strings.Contains(httpErr.Error(), "re_top_secret_999") {
		t.Fatalf("error string leaked secret: %q", httpErr.Error())
	}

	// Plain *http.Client injected without CheckRedirect must still reject redirects.
	redirectCalls := 0
	env.HTTP = &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			redirectCalls++
			return &http.Response{
				StatusCode: 302,
				Header:     http.Header{"Location": []string{"https://evil.example/steal"}},
				Body:       io.NopCloser(strings.NewReader("")),
				Request:    req,
			}, nil
		}),
	}
	_, err = client.Send(context.Background(), Message{To: []string{"u@example.test"}, Subject: "s", HTML: "<p>a</p>", Text: "a"})
	if err == nil || !strings.Contains(err.Error(), "redirect") {
		t.Fatalf("expected redirect error, got %v", err)
	}
	if redirectCalls != 1 {
		t.Fatalf("expected redirect not to be followed, got %d calls", redirectCalls)
	}
}

func TestActivationTokenSignVerifyAndGuards(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	log := &stubLogger{}
	env := &core.Env{
		Vars:  core.MapVars{"EMAIL_AUTH_JWT_SECRET": "super-secret-jwt-key"},
		Clock: fixedClock{now: now},
		Log:   log,
	}

	token, err := SignActivationToken(env, "507f1f77bcf86cd799439011", "sofía_配信者", now)
	if err != nil {
		t.Fatalf("SignActivationToken: %v", err)
	}
	claims, err := VerifyActivationToken(env, token, now.Add(59*time.Minute))
	if err != nil {
		t.Fatalf("VerifyActivationToken: %v", err)
	}
	if claims.UserID != "507f1f77bcf86cd799439011" || claims.Login != "sofía_配信者" {
		t.Fatalf("unexpected claims: %+v", claims)
	}

	// Expired at exact exp boundary and after.
	if _, err := VerifyActivationToken(env, token, now.Add(time.Hour)); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("expected ErrInvalidToken at exp boundary, got %v", err)
	}
	if _, err := VerifyActivationToken(env, token, now.Add(time.Hour+time.Second)); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("expected ErrInvalidToken past exp, got %v", err)
	}

	// Wrong secret rejected.
	otherEnv := &core.Env{Vars: core.MapVars{"EMAIL_AUTH_JWT_SECRET": "wrong-secret"}, Clock: fixedClock{now: now}}
	if _, err := VerifyActivationToken(otherEnv, token, now); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("expected ErrInvalidToken with wrong secret, got %v", err)
	}

	// alg:none rejected.
	enc := base64.RawURLEncoding
	noneHeader := enc.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`))
	nonePayload := enc.EncodeToString([]byte(`{"sub":"1","login":"a","exp":9999999999}`))
	if _, err := VerifyActivationToken(env, noneHeader+"."+nonePayload+".sig", now); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("expected alg:none rejection, got %v", err)
	}

	// Missing secret uses dev fallback and logs warning.
	devEnv := &core.Env{Vars: core.MapVars{}, Clock: fixedClock{now: now}, Log: log}
	devToken, err := SignActivationToken(devEnv, "u1", "", now)
	if err != nil {
		t.Fatalf("dev SignActivationToken: %v", err)
	}
	devClaims, err := VerifyActivationToken(devEnv, devToken, now)
	if err != nil || devClaims.UserID != "u1" || devClaims.Login != "" {
		t.Fatalf("dev VerifyActivationToken failed: claims=%+v err=%v", devClaims, err)
	}
	if len(log.warns) == 0 {
		t.Fatal("expected warning when EMAIL_AUTH_JWT_SECRET is unset")
	}
}

func TestTemplatesLocalizationThemesEscapingAndInvariants(t *testing.T) {
	checkCommon := func(t *testing.T, msg Message, label string) {
		t.Helper()
		if strings.Contains(msg.HTML, "%!") || strings.Contains(msg.HTML, `width="100%%"`) {
			t.Errorf("%s: malformed format output in HTML", label)
		}
		if !strings.Contains(msg.HTML, "https://domdimabot.com/assets/brand/mark-on-") ||
			!strings.Contains(msg.HTML, "https://domdimabot.com/assets/brand/wordmark-on-") {
			t.Errorf("%s: missing brand logo URL", label)
		}
		if strings.Contains(msg.HTML, "cdn.domdimabot.com") {
			t.Errorf("%s: contains broken CDN URL", label)
		}
		if strings.Contains(msg.HTML, "display:flex") || strings.Contains(msg.HTML, "display: flex") {
			t.Errorf("%s: contains flexbox", label)
		}
		lower := strings.ToLower(msg.HTML)
		if strings.Contains(lower, "reply to this email") || strings.Contains(lower, "responde a este correo") {
			t.Errorf("%s: contains reply promise", label)
		}
		if !strings.Contains(msg.HTML, "https://discord.gg/HdubYrkPXt") {
			t.Errorf("%s: missing Discord footer link", label)
		}
		if len(msg.Text) <= 200 {
			t.Errorf("%s: plain text body too short (%d bytes)", label, len(msg.Text))
		}
	}

	link := "https://api.domdimabot.com/email/auth?token=check-token"
	for _, lang := range []string{"en", "es"} {
		for _, theme := range []string{"dark", "light"} {
			rem := RenderActivationReminder("", "user@example.test", ActivationReminderParams{
				StreamerName:   `Sofía <script>🎮</script>`,
				ActivationLink: link,
				Language:       lang,
				Theme:          theme,
			})
			checkCommon(t, rem, "reminder "+lang+" "+theme)
			if strings.Count(rem.HTML, "email/auth?token=check-token") < 3 {
				t.Errorf("reminder %s %s: expected >=3 occurrences of activation link", lang, theme)
			}
			if strings.Contains(rem.HTML, "<script>") {
				t.Errorf("reminder %s %s: unescaped script tag", lang, theme)
			}
			if !strings.Contains(rem.HTML, "Sofía &lt;script&gt;🎮&lt;/script&gt;") {
				t.Errorf("reminder %s %s: multibyte/escaped name missing", lang, theme)
			}
			expectedBtn := "Activate Bot"
			if lang == "es" {
				expectedBtn = "Activar Bot"
			}
			if !strings.Contains(rem.HTML, expectedBtn) {
				t.Errorf("reminder %s %s: missing expired-link guidance %q", lang, theme, expectedBtn)
			}

			vod := RenderVodClipAnalysisFinished("", "user@example.test", VodClipAnalysisFinishedParams{
				StreamerName:  "Sofía 🎮",
				ApprovedCount: 7,
				DashboardURL:  "https://domdimabot.com/sofia/modules/clip-recommendations",
				Language:      lang,
				Theme:         theme,
			})
			checkCommon(t, vod, "vod "+lang+" "+theme)
			if !strings.Contains(vod.HTML, "modules/clip-recommendations") {
				t.Errorf("vod %s %s: missing dashboard link", lang, theme)
			}

			summary := RenderStreamSummary("", "user@example.test", StreamSummaryParams{
				StreamerName:    "Sofía",
				StreamDate:      "Oct 21",
				StreamDuration:  187,
				Headline:        "Check headline 🚀",
				RecapSnippet:    "Check recap",
				Highlights:      []string{"h1", "h2", "h3", "h4", "h5", "h6"},
				Stats:           StreamSummaryStats{AverageViewers: 1250, PeakViewers: 3480, Follows: 0, Subs: 15, Bits: 45000},
				MemoryCount:     3,
				FullSummaryLink: "https://domdimabot.com/sofia/modules/stream-summaries",
				DashboardLink:   "https://domdimabot.com",
				Language:        lang,
				Theme:           theme,
			})
			checkCommon(t, summary, "summary "+lang+" "+theme)
			for _, want := range []string{"1.3k", "3.5k", "45k", "3h 07m", "Check headline 🚀", "Check recap"} {
				if !strings.Contains(summary.HTML, want) {
					t.Errorf("summary %s %s: missing %q", lang, theme, want)
				}
			}
			if !strings.Contains(summary.HTML, "h5") || strings.Contains(summary.HTML, "h6") {
				t.Errorf("summary %s %s: expected at most 5 highlights", lang, theme)
			}
		}
	}

	// Unknown language falls back to English.
	if VodClipAnalysisFinishedSubject("fr") != VodClipAnalysisFinishedSubject("en") {
		t.Fatal("expected unknown language subject fallback to en")
	}
	fallback := RenderVodClipAnalysisFinished("", "u@example.test", VodClipAnalysisFinishedParams{
		StreamerName:  "fixture",
		ApprovedCount: 1,
		DashboardURL:  "https://domdimabot.com",
		Language:      "fr",
	})
	if !strings.Contains(fallback.HTML, "likely clip moment in your latest VOD") {
		t.Fatal("expected singular English fallback copy for count=1, lang=fr")
	}
}
