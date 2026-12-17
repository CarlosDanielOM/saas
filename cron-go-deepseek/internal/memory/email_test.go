package memory

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"dimacron/internal/platform"
)

func TestStreamSummaryEmailSubjectAndDate(t *testing.T) {
	if got := GetStreamSummaryEmailSubject("Oct 21", "en"); got != "Your stream recap — Oct 21" {
		t.Fatalf("en subject = %q", got)
	}
	if got := GetStreamSummaryEmailSubject("21 oct", "es"); got != "Tu resumen del stream — 21 oct" {
		t.Fatalf("es subject = %q", got)
	}
	if got := GetStreamSummaryEmailSubject("date", "fr"); got != "Your stream recap — date" {
		t.Fatalf("unknown language subject = %q", got)
	}
	oldLocal := time.Local
	time.Local = time.UTC
	defer func() { time.Local = oldLocal }()
	started := "2026-06-05T18:00:00.000Z"
	if got := FormatStreamSummaryDate(started, "en"); got != "Friday, June 5, 2026" {
		t.Fatalf("en date = %q", got)
	}
	if got := FormatStreamSummaryDate(started, "es"); got != "viernes, 5 de junio de 2026" {
		t.Fatalf("es date = %q", got)
	}
	if got := FormatStreamSummaryDate("", "en"); got != "Recent Stream" {
		t.Fatalf("empty en date = %q", got)
	}
	if got := FormatStreamSummaryDate("", "es"); got != "Stream Reciente" {
		t.Fatalf("empty es date = %q", got)
	}
}

func TestRenderStreamSummaryEmailMultibyteAndBounds(t *testing.T) {
	params := StreamSummaryEmailParams{
		StreamerName:    "Canal🎬",
		StreamDate:      "viernes, 5 de junio de 2026",
		StreamDuration:  187,
		Headline:        "Título <script>alert('x')</script> 🎬",
		RecapSnippet:    "Resumen con café ☕ y música 🎶",
		Highlights:      []string{"h1", "h2", "", "h3", "h4", "h5", "h6"},
		AverageViewers:  1250,
		PeakViewers:     3480,
		Follows:         0,
		Subs:            15,
		Bits:            45000,
		MemoryCount:     3,
		FullSummaryLink: "https://domdimabot.com/Canal%F0%9F%8E%AC/modules/stream-summaries",
		DashboardLink:   "https://domdimabot.com",
		Language:        "es",
	}
	html := RenderStreamSummaryEmail(params)
	for _, want := range []string{
		"/assets/brand/mark-on-dark.png",
		"/assets/brand/wordmark-on-dark.png",
		"https://discord.gg/HdubYrkPXt",
		"1.3k",
		"3.5k",
		"45k",
		"3h 07m",
		"Resumen del stream",
		"El bot guardó 3 recuerdos nuevos de este stream",
		"/modules/stream-summaries",
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("html missing %q", want)
		}
	}
	if strings.Contains(html, "<script>") || !strings.Contains(html, "&lt;script&gt;") {
		t.Fatalf("headline not escaped: %s", html)
	}
	if strings.Contains(html, "display:flex") {
		t.Fatal("html must not use flexbox")
	}
	if strings.Contains(html, ">h6<") || !strings.Contains(html, "h5") {
		t.Fatalf("highlights are not capped at 5")
	}
	text := RenderStreamSummaryEmailText(params)
	if runeLen(text) <= 200 || !strings.Contains(text, "Título <script>alert('x')</script> 🎬") || !strings.Contains(text, "Resumen del stream") {
		t.Fatalf("text = %q", text)
	}
}

func TestSendStreamSummaryEmailResendPayloadAndErrors(t *testing.T) {
	var captured map[string]any
	var auth, path string
	doer := platform.DoerFunc(func(req *http.Request) (*http.Response, error) {
		auth = req.Header.Get("Authorization")
		path = req.URL.String()
		captured = readRequestBody(t, req)
		return jsonResponse(200, `{"id":"email-1"}`), nil
	})
	env := &platform.Env{
		Vars: platform.MapVars{
			"RESEND_API_KEY":  "test-resend-key",
			"RESEND_BASE_URL": "http://resend.local",
		},
		HTTP: doer,
	}
	err := sendStreamSummaryEmail(context.Background(), env, "to@example.test", "Subject 🎬", "<b>html</b>", "text")
	if err != nil {
		t.Fatalf("send err = %v", err)
	}
	if auth != "Bearer test-resend-key" || path != "http://resend.local/emails" {
		t.Fatalf("auth=%q path=%q", auth, path)
	}
	if captured["from"] != StreamSummaryEmailFrom || captured["subject"] != "Subject 🎬" || captured["html"] != "<b>html</b>" || captured["text"] != "text" {
		t.Fatalf("payload = %#v", captured)
	}
	toList, _ := captured["to"].([]any)
	if len(toList) != 1 || toList[0] != "to@example.test" {
		t.Fatalf("to = %#v", captured["to"])
	}

	providerErr := platform.DoerFunc(func(req *http.Request) (*http.Response, error) {
		return jsonResponse(422, `{"message":"invalid recipient"}`), nil
	})
	if err := sendStreamSummaryEmail(context.Background(), &platform.Env{
		Vars: platform.MapVars{"RESEND_API_KEY": "key", "RESEND_BASE_URL": "http://resend.local"},
		HTTP: providerErr,
	}, "to@example.test", "s", "h", "t"); err == nil || err.Error() != "invalid recipient" {
		t.Fatalf("provider error = %v", err)
	}

	if err := sendStreamSummaryEmail(context.Background(), &platform.Env{Vars: platform.MapVars{}}, "to@example.test", "s", "h", "t"); err == nil || err.Error() != "Email service not configured" {
		t.Fatalf("missing key error = %v", err)
	}
	if err := sendStreamSummaryEmail(context.Background(), &platform.Env{Vars: platform.MapVars{"RESEND_API_KEY": "key"}, HTTP: doerReturning(200, "not-json")}, "to@example.test", "s", "h", "t"); err == nil || !strings.Contains(err.Error(), "Unable to fetch data") {
		t.Fatalf("malformed success response = %v", err)
	}
}
