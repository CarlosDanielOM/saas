package activationreminder

import (
	"strings"
	"testing"
)

func TestActivationReminderSubjectsAndLanguageResolution(t *testing.T) {
	if got := activationReminderSubject("es"); got != "Te falta un paso: activa tu DomDimaBot" {
		t.Fatalf("Spanish subject = %q", got)
	}
	for _, language := range []string{"en", "fr", "", "ES"} {
		if got := activationReminderSubject(language); got != "One step left: activate your DomDimaBot" {
			t.Fatalf("subject for %q = %q", language, got)
		}
	}
}

func TestRenderActivationReminderEnglishAndSpanishContent(t *testing.T) {
	link := "https://api.domdimabot.com/email/auth?token=abc.def-ghi"
	english := renderActivationReminder("Fixture", link, "en", "")
	mustContain := []string{
		"<!DOCTYPE html",
		`<html lang="en" dir="ltr">`,
		`<meta name="color-scheme" content="dark">`,
		`name="supported-color-schemes" content="dark"`,
		"@import url('https://fonts.googleapis.com/css2?family=Plus+Jakarta+Sans:wght@400;600;700;800&display=swap');",
		"https://domdimabot.com/assets/brand/mark-on-dark.png",
		"https://domdimabot.com/assets/brand/wordmark-on-dark.png",
		"https://discord.gg/HdubYrkPXt",
		"One step left",
		"Fixture, your bot isn’t in your chat yet",
		"You signed up for DomDimaBot but haven’t approved its Twitch permissions.",
		"What you get once it’s on",
		"Custom commands and timers in your chat",
		"Alerts, text to speech and channel rewards",
		"Chat moderation and follow-bot protection",
		"Activate my bot",
		"Button not working? Open this link:",
		"Link expired? Log in at domdimabot.com and click “Activate Bot” in the top bar.",
		"This is a one-time reminder. Already activated, or didn’t sign up? You can ignore this email.",
		"Chat bot, alerts and stream tools for Twitch.",
		"Dashboard",
		"Help docs",
		"You received this email because you have a DomDimaBot account.",
		"https://docs.domdimabot.com/",
		"#0f1115",
		"#7c3aed",
		"background-image:radial-gradient(120% 140%",
	}
	for _, expected := range mustContain {
		if !strings.Contains(english, expected) {
			t.Errorf("English HTML missing %q", expected)
		}
	}
	if strings.Contains(english, "display:flex") || strings.Contains(english, "cdn.domdimabot.com") {
		t.Fatal("English HTML contains forbidden flex or old CDN URL")
	}
	if count := strings.Count(english, link); count < 3 {
		t.Fatalf("activation link appears %d times, want at least 3", count)
	}

	spanish := renderActivationReminder("Fixture", link, "es", "")
	spanishExpected := []string{
		`<html lang="es" dir="ltr">`,
		"Te falta un paso",
		"Fixture, tu bot aún no está en tu chat",
		"Te registraste en DomDimaBot pero no has aprobado sus permisos de Twitch.",
		"Lo que tendrás al encenderlo",
		"Comandos y temporizadores en tu chat",
		"Alertas, texto a voz y recompensas del canal",
		"Moderación del chat y protección contra bots de follows",
		"Activar mi bot",
		"¿El botón no funciona? Abre este enlace:",
		"Activar Bot",
		"Este es un recordatorio único.",
		"Bot de chat, alertas y herramientas para tu stream en Twitch.",
		"Panel",
		"Ayuda",
		"Recibes este correo porque tienes una cuenta de DomDimaBot.",
		"https://docs.domdimabot.com/es/",
	}
	for _, expected := range spanishExpected {
		if !strings.Contains(spanish, expected) {
			t.Errorf("Spanish HTML missing %q", expected)
		}
	}
	if count := strings.Count(spanish, link); count < 3 {
		t.Fatalf("Spanish activation link appears %d times, want at least 3", count)
	}
}

func TestRenderActivationReminderEscapesUserDataAndPreservesUTF8(t *testing.T) {
	name := `Ñandú 😀 <script>alert("x")</script> & 'quote'`
	link := `https://api.example.test/auth?token=a&b="c"<d>`
	html := renderActivationReminder(name, link, "en", "")
	escapedName := `Ñandú 😀 &lt;script&gt;alert(&quot;x&quot;)&lt;/script&gt; &amp; &#x27;quote&#x27;`
	if !strings.Contains(html, escapedName) {
		t.Fatalf("escaped name missing; got snippet around name: %s", html)
	}
	if strings.Contains(html, "<script>") {
		t.Fatal("raw script tag leaked into HTML")
	}
	if strings.Count(html, "Ñandú 😀") < 1 {
		t.Fatal("multibyte name was not preserved")
	}
	escapedLink := `https://api.example.test/auth?token=a&amp;b=&quot;c&quot;&lt;d&gt;`
	if strings.Count(html, escapedLink) < 3 {
		t.Fatalf("escaped link appears %d times, want 3; html=%s", strings.Count(html, escapedLink), html)
	}
	if strings.Contains(html, `b="c"<d>`) {
		t.Fatal("raw unsafe link attribute leaked into HTML")
	}
}

func TestRenderActivationReminderLightTheme(t *testing.T) {
	html := renderActivationReminder("Fixture", "https://example.test/link", "en", "light")
	if !strings.Contains(html, "mark-on-light.png") || !strings.Contains(html, "wordmark-on-light.png") {
		t.Fatal("light theme brand images missing")
	}
	if !strings.Contains(html, "#f4f5f8") || !strings.Contains(html, "#ffffff") {
		t.Fatal("light theme palette missing")
	}
	if strings.Contains(html, "mark-on-dark.png") {
		t.Fatal("light theme contains dark brand image")
	}
}
