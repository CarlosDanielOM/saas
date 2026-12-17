package email

import (
	"fmt"
	"html"
	"math"
	"strconv"
	"strings"
)

// ActivationReminderParams configures the activation reminder email template.
type ActivationReminderParams struct {
	StreamerName   string
	ActivationLink string
	Language       string
	Theme          string
}

type activationCopy struct {
	preview     string
	kicker      string
	titleFmt    string
	lead        string
	unlockLabel string
	unlocks     []string
	button      string
	fallback    string
	expired     string
	note        string
	subject     string
}

var activationTranslations = map[string]activationCopy{
	"en": {
		preview:     "Approve the bot on Twitch and it’s ready for your next stream.",
		kicker:      "One step left",
		titleFmt:    "%s, your bot isn’t in your chat yet",
		lead:        "You signed up for DomDimaBot but haven’t approved its Twitch permissions. It takes under a minute, and the Free plan is enough to start.",
		unlockLabel: "What you get once it’s on",
		unlocks: []string{
			"Custom commands and timers in your chat",
			"Alerts, text to speech and channel rewards",
			"Chat moderation and follow-bot protection",
		},
		button:   "Activate my bot",
		fallback: "Button not working? Open this link:",
		expired:  "Link expired? Log in at domdimabot.com and click “Activate Bot” in the top bar.",
		note:     "This is a one-time reminder. Already activated, or didn’t sign up? You can ignore this email.",
		subject:  "One step left: activate your DomDimaBot",
	},
	"es": {
		preview:     "Aprueba el bot en Twitch y estará listo para tu próximo stream.",
		kicker:      "Te falta un paso",
		titleFmt:    "%s, tu bot aún no está en tu chat",
		lead:        "Te registraste en DomDimaBot pero no has aprobado sus permisos de Twitch. Toma menos de un minuto y el plan Gratis basta para empezar.",
		unlockLabel: "Lo que tendrás al encenderlo",
		unlocks: []string{
			"Comandos y temporizadores en tu chat",
			"Alertas, texto a voz y recompensas del canal",
			"Moderación del chat y protección contra bots de follows",
		},
		button:   "Activar mi bot",
		fallback: "¿El botón no funciona? Abre este enlace:",
		expired:  "¿El enlace expiró? Inicia sesión en domdimabot.com y haz clic en “Activar Bot” en la barra superior.",
		note:     "Este es un recordatorio único. ¿Ya activaste tu cuenta o no te registraste? Puedes ignorar este correo.",
		subject:  "Te falta un paso: activa tu DomDimaBot",
	},
}

// ActivationReminderSubject returns the localized subject for activation reminders.
func ActivationReminderSubject(language string) string {
	return activationTranslations[ResolveLanguage(language)].subject
}

// RenderActivationReminder renders localized Live First HTML and plain-text bodies
// matching activation-reminder.tsx.
func RenderActivationReminder(from, to string, params ActivationReminderParams) Message {
	lang := ResolveLanguage(params.Language)
	t := activationTranslations[lang]
	p := resolvePalette(params.Theme)
	title := fmt.Sprintf(t.titleFmt, params.StreamerName)

	var body strings.Builder
	body.WriteString(renderPrimaryButtonHTML(params.ActivationLink, t.button))

	body.WriteString(`<table width="100%" border="0" cellpadding="0" cellspacing="0" role="presentation" style="margin:26px 0 0"><tbody><tr><td>`)
	body.WriteString(renderSectionLabelHTML(p, t.unlockLabel))
	for _, item := range t.unlocks {
		fmt.Fprintf(&body,
			`<table width="100%%" border="0" cellpadding="0" cellspacing="0" role="presentation" style="margin-bottom:8px"><tbody><tr>`+
				`<td style="width:26px;vertical-align:top"><p style="margin:0;font-size:15px;line-height:22px;font-weight:800;color:%s">✓</p></td>`+
				`<td style="vertical-align:top"><p style="margin:0;font-size:15px;line-height:22px;color:%s">%s</p></td>`+
				`</tr></tbody></table>`,
			p.ok, p.fg, html.EscapeString(item),
		)
	}
	body.WriteString(`</td></tr></tbody></table>`)

	fmt.Fprintf(&body, `<table width="100%%" border="0" cellpadding="0" cellspacing="0" role="presentation" style="border-top:1px solid %s;margin:22px 0 0;padding-top:6px"><tbody><tr><td>`, p.line)
	body.WriteString(renderParagraphHTML(p, t.expired, "margin:14px 0 0;font-size:13px;line-height:20px"))
	body.WriteString(renderLinkFallbackHTML(p, params.ActivationLink, t.fallback))
	body.WriteString(`</td></tr></tbody></table>`)

	htmlBody := renderLayoutHTML(layoutSpec{
		preview:    t.preview,
		language:   lang,
		palette:    p,
		kicker:     t.kicker,
		kickerTone: "live",
		title:      title,
		lead:       t.lead,
		bodyHTML:   body.String(),
		note:       t.note,
	})

	var text strings.Builder
	text.WriteString(strings.ToUpper(t.kicker) + "\n")
	text.WriteString(title + "\n\n")
	text.WriteString(t.lead + "\n\n")
	fmt.Fprintf(&text, "%s: %s\n\n", t.button, params.ActivationLink)
	text.WriteString(t.unlockLabel + "\n")
	for _, item := range t.unlocks {
		text.WriteString("- " + item + "\n")
	}
	text.WriteString("\n" + t.expired + "\n")
	fmt.Fprintf(&text, "%s %s\n\n", t.fallback, params.ActivationLink)
	text.WriteString(t.note + "\n\n")
	text.WriteString(renderFooterText(lang, siteURL))

	return buildRenderedMessage(from, to, t.subject, htmlBody, text.String())
}

// VodClipAnalysisFinishedParams configures the VOD clip completion email template.
type VodClipAnalysisFinishedParams struct {
	StreamerName  string
	ApprovedCount int
	DashboardURL  string
	Language      string
	Theme         string
}

type vodCopy struct {
	subject   string
	kicker    string
	titleFmt  string
	body      string
	temporary string
	cta       string
}

var vodTranslations = map[string]vodCopy{
	"en": {
		subject:   "Your VOD clip moments are ready to review",
		kicker:    "VOD analysis finished",
		titleFmt:  "%s, your clip picks are ready",
		body:      "Watch each preview, keep the ones you like and skip the rest.",
		temporary: "Previews are temporary. Confirm the moments you want to keep from your dashboard.",
		cta:       "Review clip moments",
	},
	"es": {
		subject:   "Tus momentos para clip del VOD están listos",
		kicker:    "Análisis del VOD terminado",
		titleFmt:  "%s, tus clips sugeridos están listos",
		body:      "Mira cada preview, guarda los que te gusten y descarta el resto.",
		temporary: "Los previews son temporales. Confirma los momentos que quieras guardar desde tu panel.",
		cta:       "Revisar momentos",
	},
}

func vodPreviewText(lang string, count int) string {
	if lang == "es" {
		s := "s"
		if count == 1 {
			s = ""
		}
		return fmt.Sprintf("Encontramos %d posible%s momento%s para clip en tu último VOD.", count, s, s)
	}
	s := "s"
	if count == 1 {
		s = ""
	}
	return fmt.Sprintf("We found %d likely clip moment%s in your latest VOD.", count, s)
}

func vodCountLabel(lang string, count int) string {
	if lang == "es" {
		s := "s"
		if count == 1 {
			s = ""
		}
		return fmt.Sprintf("posible%s momento%s para clip en tu último VOD", s, s)
	}
	s := "s"
	if count == 1 {
		s = ""
	}
	return fmt.Sprintf("likely clip moment%s in your latest VOD", s)
}

// VodClipAnalysisFinishedSubject returns the localized subject for VOD clip completion emails.
func VodClipAnalysisFinishedSubject(language string) string {
	return vodTranslations[ResolveLanguage(language)].subject
}

// RenderVodClipAnalysisFinished renders localized Live First HTML and plain-text bodies
// matching vod-clip-analysis-finished.tsx.
func RenderVodClipAnalysisFinished(from, to string, params VodClipAnalysisFinishedParams) Message {
	lang := ResolveLanguage(params.Language)
	t := vodTranslations[lang]
	p := resolvePalette(params.Theme)
	count := max(0, params.ApprovedCount)
	title := fmt.Sprintf(t.titleFmt, params.StreamerName)
	countLabel := vodCountLabel(lang, count)

	var body strings.Builder
	fmt.Fprintf(&body,
		`<table width="100%%" border="0" cellpadding="0" cellspacing="0" role="presentation" style="background-color:%s;border:1px solid %s;border-radius:16px;padding:18px 20px;margin:0 0 18px"><tbody><tr>`+
			`<td style="width:1%%;white-space:nowrap;padding-right:18px;vertical-align:middle"><p style="margin:0;font-size:52px;line-height:56px;font-weight:800;color:%s;letter-spacing:-0.02em">%d</p></td>`+
			`<td style="vertical-align:middle"><p style="margin:0;font-size:16px;line-height:23px;font-weight:700;color:%s">%s</p></td>`+
			`</tr></tbody></table>`,
		p.raised, p.line, p.gold, count, p.fg, html.EscapeString(countLabel),
	)
	body.WriteString(renderParagraphHTML(p, t.body, ""))
	calloutInner := fmt.Sprintf(
		`<p style="margin:0;font-size:14px;line-height:21px;color:%s"><span style="color:%s;font-weight:800">⏱&nbsp; </span>%s</p>`,
		p.muted, p.gold, html.EscapeString(t.temporary),
	)
	body.WriteString(renderCalloutHTML(p, "gold", calloutInner))
	body.WriteString(renderPrimaryButtonHTML(params.DashboardURL, t.cta))

	htmlBody := renderLayoutHTML(layoutSpec{
		preview:    vodPreviewText(lang, count),
		language:   lang,
		palette:    p,
		kicker:     t.kicker,
		kickerTone: "gold",
		title:      title,
		bodyHTML:   body.String(),
	})

	var text strings.Builder
	text.WriteString(strings.ToUpper(t.kicker) + "\n")
	text.WriteString(title + "\n\n")
	fmt.Fprintf(&text, "%d %s\n\n", count, countLabel)
	text.WriteString(t.body + "\n\n")
	text.WriteString(t.temporary + "\n\n")
	fmt.Fprintf(&text, "%s: %s\n\n", t.cta, params.DashboardURL)
	text.WriteString(renderFooterText(lang, siteURL))

	return buildRenderedMessage(from, to, t.subject, htmlBody, text.String())
}

// StreamSummaryStats holds numeric stream metrics shown in StreamSummaryEmail.
type StreamSummaryStats struct {
	AverageViewers float64
	PeakViewers    float64
	Follows        float64
	Subs           float64
	Bits           float64
	Donations      float64
}

// StreamSummaryParams configures the stream recap email template.
type StreamSummaryParams struct {
	StreamerName    string
	StreamDate      string
	StreamDuration  float64
	Headline        string
	RecapSnippet    string
	Highlights      []string
	Stats           StreamSummaryStats
	MemoryCount     int
	FullSummaryLink string
	DashboardLink   string
	Language        string
	Theme           string
}

type summaryCopy struct {
	kicker          string
	avgViewers      string
	peakViewers     string
	follows         string
	subs            string
	bits            string
	duration        string
	recapLabel      string
	highlightsLabel string
	button          string
	note            string
	subjectFmt      string
}

var summaryTranslations = map[string]summaryCopy{
	"en": {
		kicker:          "Stream recap",
		avgViewers:      "Avg viewers",
		peakViewers:     "Peak viewers",
		follows:         "New follows",
		subs:            "Subs",
		bits:            "Bits",
		duration:        "Stream time",
		recapLabel:      "Recap",
		highlightsLabel: "Highlights",
		button:          "Read the full recap",
		note:            "Recaps are written by AI from your chat and stream events, so double-check anything important.",
		subjectFmt:      "Your stream recap — %s",
	},
	"es": {
		kicker:          "Resumen del stream",
		avgViewers:      "Promedio",
		peakViewers:     "Pico",
		follows:         "Seguidores",
		subs:            "Subs",
		bits:            "Bits",
		duration:        "Duración",
		recapLabel:      "Resumen",
		highlightsLabel: "Momentos destacados",
		button:          "Leer el resumen completo",
		note:            "Los resúmenes los escribe una IA a partir de tu chat y los eventos del stream; revisa lo importante.",
		subjectFmt:      "Tu resumen del stream — %s",
	},
}

// StreamSummarySubject returns the localized subject for stream summary emails.
func StreamSummarySubject(streamDate, language string) string {
	return fmt.Sprintf(summaryTranslations[ResolveLanguage(language)].subjectFmt, streamDate)
}

// RenderStreamSummary renders localized Live First HTML and plain-text bodies
// matching stream-summary.tsx.
func RenderStreamSummary(from, to string, params StreamSummaryParams) Message {
	lang := ResolveLanguage(params.Language)
	t := summaryTranslations[lang]
	p := resolvePalette(params.Theme)

	type statTile struct {
		value string
		label string
		tone  string
	}
	followsTone := ""
	if params.Stats.Follows == 0 {
		followsTone = "muted"
	}
	subsTone := ""
	if params.Stats.Subs == 0 {
		subsTone = "muted"
	}
	bitsTone := "muted"
	if params.Stats.Bits != 0 {
		bitsTone = "gold"
	}

	tiles := []statTile{
		{value: formatCompactNumber(params.Stats.AverageViewers), label: t.avgViewers},
		{value: formatCompactNumber(params.Stats.PeakViewers), label: t.peakViewers},
		{value: formatDurationMinutes(params.StreamDuration), label: t.duration},
		{value: formatCompactNumber(params.Stats.Follows), label: t.follows, tone: followsTone},
		{value: formatCompactNumber(params.Stats.Subs), label: t.subs, tone: subsTone},
		{value: formatCompactNumber(params.Stats.Bits), label: t.bits, tone: bitsTone},
	}

	var shownHighlights []string
	for _, h := range params.Highlights {
		if h != "" {
			shownHighlights = append(shownHighlights, h)
			if len(shownHighlights) == 5 {
				break
			}
		}
	}

	var heroExtra string
	var memLine string
	if params.MemoryCount > 0 {
		memLine = formatMemoriesCopy(lang, params.MemoryCount)
		heroExtra = fmt.Sprintf(
			`<p style="margin:16px 0 0;display:inline-block;padding:6px 12px;border-radius:999px;background-color:%s;border:1px solid %s;font-size:13px;line-height:18px;font-weight:600;color:%s">✦&nbsp; %s</p>`,
			p.okSoft, p.line, p.ok, html.EscapeString(memLine),
		)
	}

	var body strings.Builder
	rows := [][]statTile{tiles[:3], tiles[3:6]}
	for rowIdx, row := range rows {
		marginBottom := "24px"
		if rowIdx == 0 {
			marginBottom = "8px"
		}
		fmt.Fprintf(&body, `<table width="100%%" border="0" cellpadding="0" cellspacing="0" role="presentation" style="table-layout:fixed;width:100%%;margin-bottom:%s"><tbody><tr>`, marginBottom)
		for idx, tile := range row {
			padLeft := "4px"
			if idx == 0 {
				padLeft = "0"
			}
			padRight := "4px"
			if idx == len(row)-1 {
				padRight = "0"
			}
			valColor := p.fg
			if tile.tone == "gold" {
				valColor = p.gold
			} else if tile.tone == "muted" {
				valColor = p.faint
			}
			fmt.Fprintf(&body,
				`<td style="width:33.33%%;vertical-align:top;padding-left:%s;padding-right:%s">`+
					`<table width="100%%" border="0" cellpadding="0" cellspacing="0" role="presentation" class="lf-tile" style="background-color:%s;border:1px solid %s;border-radius:14px;padding:14px 12px"><tbody><tr><td>`+
					`<p class="lf-stat" style="margin:0;font-size:26px;line-height:30px;font-weight:800;color:%s;letter-spacing:-0.01em;white-space:nowrap">%s</p>`+
					`<p style="margin:4px 0 0;font-size:11px;line-height:15px;font-weight:700;letter-spacing:0.06em;text-transform:uppercase;color:%s">%s</p>`+
					`</td></tr></tbody></table></td>`,
				padLeft, padRight, p.raised, p.line, valColor, html.EscapeString(tile.value), p.muted, html.EscapeString(tile.label),
			)
		}
		body.WriteString(`</tr></tbody></table>`)
	}

	if params.RecapSnippet != "" {
		body.WriteString(`<table width="100%" border="0" cellpadding="0" cellspacing="0" role="presentation" style="margin:0 0 22px"><tbody><tr><td>`)
		body.WriteString(renderSectionLabelHTML(p, t.recapLabel))
		fmt.Fprintf(&body, `<p style="margin:0;padding:2px 0 2px 14px;border-left:3px solid %s;font-size:15px;line-height:24px;color:%s">%s</p>`,
			p.accent, p.fg, html.EscapeString(params.RecapSnippet))
		body.WriteString(`</td></tr></tbody></table>`)
	}

	if len(shownHighlights) > 0 {
		body.WriteString(`<table width="100%" border="0" cellpadding="0" cellspacing="0" role="presentation" style="margin:0 0 22px"><tbody><tr><td>`)
		body.WriteString(renderSectionLabelHTML(p, t.highlightsLabel))
		for idx, h := range shownHighlights {
			fmt.Fprintf(&body,
				`<table width="100%%" border="0" cellpadding="0" cellspacing="0" role="presentation" style="margin-bottom:8px"><tbody><tr>`+
					`<td style="width:24px;vertical-align:top"><p style="margin:0;font-size:15px;line-height:22px;font-weight:800;color:%s">%d</p></td>`+
					`<td style="vertical-align:top"><p style="margin:0;font-size:15px;line-height:22px;color:%s">%s</p></td>`+
					`</tr></tbody></table>`,
				p.accentText, idx+1, p.muted, html.EscapeString(h),
			)
		}
		body.WriteString(`</td></tr></tbody></table>`)
	}

	body.WriteString(renderPrimaryButtonHTML(params.FullSummaryLink, t.button))

	peakText := formatCompactNumber(params.Stats.PeakViewers)
	preview := fmt.Sprintf("%s — peak of %s viewers.", params.Headline, peakText)
	if lang == "es" {
		preview = fmt.Sprintf("%s — pico de %s espectadores.", params.Headline, peakText)
	}

	dashLink := params.DashboardLink
	if dashLink == "" {
		dashLink = siteURL
	}
	htmlBody := renderLayoutHTML(layoutSpec{
		preview:       preview,
		language:      lang,
		palette:       p,
		kicker:        t.kicker + " · " + params.StreamDate,
		kickerTone:    "live",
		title:         params.Headline,
		heroExtraHTML: heroExtra,
		bodyHTML:      body.String(),
		note:          t.note,
		dashboardLink: dashLink,
	})

	var text strings.Builder
	fmt.Fprintf(&text, "%s · %s\n", strings.ToUpper(t.kicker), params.StreamDate)
	text.WriteString(params.Headline + "\n")
	if memLine != "" {
		text.WriteString(memLine + "\n")
	}
	text.WriteString("\n")
	for _, tile := range tiles {
		fmt.Fprintf(&text, "%s: %s\n", tile.label, tile.value)
	}
	text.WriteString("\n")
	if params.RecapSnippet != "" {
		text.WriteString(t.recapLabel + "\n" + params.RecapSnippet + "\n\n")
	}
	if len(shownHighlights) > 0 {
		text.WriteString(t.highlightsLabel + "\n")
		for idx, h := range shownHighlights {
			fmt.Fprintf(&text, "%d. %s\n", idx+1, h)
		}
		text.WriteString("\n")
	}
	fmt.Fprintf(&text, "%s: %s\n\n", t.button, params.FullSummaryLink)
	text.WriteString(t.note + "\n\n")
	text.WriteString(renderFooterText(lang, dashLink))

	return buildRenderedMessage(from, to, StreamSummarySubject(params.StreamDate, lang), htmlBody, text.String())
}

func formatMemoriesCopy(lang string, count int) string {
	if lang == "es" {
		if count == 1 {
			return "El bot guardó 1 recuerdo nuevo de este stream"
		}
		return fmt.Sprintf("El bot guardó %d recuerdos nuevos de este stream", count)
	}
	if count == 1 {
		return "The bot saved 1 new memory from this stream"
	}
	return fmt.Sprintf("The bot saved %d new memories from this stream", count)
}

func formatDurationMinutes(minutes float64) string {
	if math.IsNaN(minutes) || math.IsInf(minutes, 0) || minutes < 0 {
		minutes = 0
	}
	safe := int64(math.Round(minutes))
	hours := safe / 60
	mins := safe % 60
	if hours > 0 {
		return fmt.Sprintf("%dh %02dm", hours, mins)
	}
	return fmt.Sprintf("%dm", mins)
}

func formatCompactNumber(value float64) string {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		value = 0
	}
	if value >= 1_000_000 {
		rounded := math.Round(value/100_000) / 10
		return trimTrailingZero(fmt.Sprintf("%.1f", rounded)) + "M"
	}
	if value >= 10_000 {
		return strconv.FormatInt(int64(math.Round(value/1000)), 10) + "k"
	}
	if value >= 1000 {
		rounded := math.Round(value/100) / 10
		return trimTrailingZero(fmt.Sprintf("%.1f", rounded)) + "k"
	}
	return strconv.FormatInt(int64(math.Round(value)), 10)
}

func trimTrailingZero(s string) string {
	return strings.TrimSuffix(s, ".0")
}

func buildRenderedMessage(from, to, subject, htmlBody, textBody string) Message {
	if from == "" {
		from = DefaultFrom
	}
	var recipients []string
	if to != "" {
		recipients = []string{to}
	}
	return Message{
		From:    from,
		To:      recipients,
		Subject: subject,
		HTML:    htmlBody,
		Text:    textBody,
	}
}
