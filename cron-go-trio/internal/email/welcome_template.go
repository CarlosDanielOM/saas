package email

import (
	"fmt"
	"html"
	"strconv"
	"strings"
)

// WelcomeParams configures the email a streamer gets after activating the bot.
type WelcomeParams struct {
	StreamerName string
	DashboardURL string
	DiscountCode string // empty hides the gift
	Language     string
	Theme        string
}

type welcomeStep struct{ title, body string }

type welcomeCopy struct {
	subject, preview, unit, titleFmt, lead string
	steps                                  []welcomeStep
	giftLabel, giftBody, button            string
	helpPrefix, helpGuide, helpMiddle      string
}

// Approving the permissions already puts the bot in the chat, so the steps
// start with trying it. Names match the site's menus and buttons.
var welcomeTranslations = map[string]welcomeCopy{
	"en": {
		subject:  "Welcome to DomDimaBot: your bot is in your chat",
		preview:  "Three quick steps to try it out.",
		unit:     "quick steps",
		titleFmt: "You’re in, %s!",
		lead:     "DomDimaBot is connected to your Twitch channel and already in your chat. Try these next. It takes about 5 minutes.",
		steps: []welcomeStep{
			{"Say hi to the bot", "Type !commands in your Twitch chat and it answers."},
			{"Create your first command", "Open Commands, select New command, name it hello, write a reply and save it. Then type !hello in your chat."},
			{"Pick your modules", "Text to speech, alerts, chat moderation, clips and analytics. Each card shows its plan."},
		},
		giftLabel: "Welcome gift", giftBody: "Use this code at checkout if you upgrade to Premium or Pro.",
		button:     "Open my dashboard",
		helpPrefix: "Stuck on a step? The ", helpGuide: "getting started guide", helpMiddle: " walks through each one, or ask us on ",
	},
	"es": {
		subject:  "Te damos la bienvenida a DomDimaBot: tu bot ya está en tu chat",
		preview:  "Tres pasos rápidos para probarlo.",
		unit:     "pasos rápidos",
		titleFmt: "¡Listo, %s!",
		lead:     "DomDimaBot está conectado a tu canal de Twitch y ya está en tu chat. Prueba esto ahora. Toma unos 5 minutos.",
		steps: []welcomeStep{
			{"Saluda al bot", "Escribe !commands en tu chat de Twitch y te responde."},
			{"Crea tu primer comando", "Abre Comandos, selecciona Nuevo comando, llámalo hello, escribe una respuesta y guárdalo. Luego escribe !hello en tu chat."},
			{"Elige tus módulos", "Texto a voz, alertas, moderación del chat, clips y analíticas. Cada tarjeta muestra su plan."},
		},
		giftLabel: "Regalo de bienvenida", giftBody: "Usa este código al pagar si mejoras a Premium o Pro.",
		button:     "Abrir mi panel",
		helpPrefix: "¿Te atoraste en un paso? La ", helpGuide: "guía de inicio", helpMiddle: " explica cada uno, o pregúntanos en ",
	},
}

// RenderWelcome renders the welcome email. It exists only here.
func RenderWelcome(from, to string, params WelcomeParams) Message {
	lang := ResolveLanguage(params.Language)
	t := welcomeTranslations[lang]
	p := resolvePalette(params.Theme)
	title := fmt.Sprintf(t.titleFmt, params.StreamerName)
	number := strconv.Itoa(len(t.steps))
	guide := localizedDocsURL(lang, "getting-started/")

	var body, text strings.Builder
	body.WriteString(renderParagraphHTML(p, t.lead))
	body.WriteString(renderStepsHTML(p, t.steps))
	fmt.Fprintf(&text, "%s %s\n%s\n\n%s\n\n", number, t.unit, title, t.lead)
	for i, step := range t.steps {
		fmt.Fprintf(&text, "%d. %s\n   %s\n", i+1, step.title, step.body)
	}
	text.WriteString("\n")
	if params.DiscountCode != "" {
		small := `<p style="margin:0;font-size:14px;line-height:20px;color:` + p.muted + `">`
		fmt.Fprintf(&body, `<div style="background-color:%s;border-radius:12px;padding:16px 18px;margin:0 0 24px">%s%s</p>`+
			`<p style="margin:4px 0;font-size:24px;line-height:30px;font-weight:800;color:%s">%s</p>%s%s</p></div>`,
			p.offBg, small, html.EscapeString(t.giftLabel), p.fg, html.EscapeString(params.DiscountCode), small, html.EscapeString(t.giftBody))
		fmt.Fprintf(&text, "%s: %s\n%s\n\n", t.giftLabel, params.DiscountCode, t.giftBody)
	}
	body.WriteString(renderPrimaryButtonHTML(params.DashboardURL, t.button))
	link := func(href, label string) string {
		return fmt.Sprintf(`<a href="%s" style="color:%s;text-decoration:underline" target="_blank">%s</a>`, html.EscapeString(href), p.accentText, html.EscapeString(label))
	}
	fmt.Fprintf(&body, `<p style="margin:20px 0 0;font-size:14px;line-height:21px;color:%s">%s%s%s%s.</p>`, p.muted,
		html.EscapeString(t.helpPrefix), link(guide, t.helpGuide), html.EscapeString(t.helpMiddle), link(discordURL, "Discord"))
	fmt.Fprintf(&text, "%s: %s\n\n%s%s%sDiscord.\n%s\n%s\n\n", t.button, params.DashboardURL, t.helpPrefix, t.helpGuide, t.helpMiddle, guide, discordURL)
	text.WriteString(renderFooterText(lang, params.DashboardURL))

	return buildRenderedMessage(from, to, t.subject, renderLayoutHTML(layoutSpec{
		preview: t.preview, language: lang, palette: p, number: number, unit: t.unit, title: title, bodyHTML: body.String(), dashboardLink: params.DashboardURL,
	}), text.String())
}

func renderStepsHTML(p palette, steps []welcomeStep) string {
	var b strings.Builder
	b.WriteString(presentationTable + ` style="margin:0 0 16px"><tbody>`)
	for i, step := range steps {
		fmt.Fprintf(&b, `<tr><td style="width:26px;vertical-align:top;padding:0 0 14px;font-size:16px;line-height:24px;font-weight:800;color:%s">%d</td>`+
			`<td style="vertical-align:top;padding:0 0 14px;font-size:16px;line-height:24px;font-weight:700;color:%s">%s`+
			`<div style="font-size:15px;line-height:22px;font-weight:400;color:%s">%s</div></td></tr>`,
			p.accentText, i+1, p.fg, html.EscapeString(step.title), p.muted, html.EscapeString(step.body))
	}
	b.WriteString(`</tbody></table>`)
	return b.String()
}
