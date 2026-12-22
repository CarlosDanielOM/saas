package email

import (
	"fmt"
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
	unit        string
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
		unit:        "step left",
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
		unit:        "paso más",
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

// RenderActivationReminder renders localized one-number HTML and plain-text bodies
// matching activation-reminder.tsx.
func RenderActivationReminder(from, to string, params ActivationReminderParams) Message {
	lang := ResolveLanguage(params.Language)
	t := activationTranslations[lang]
	p := resolvePalette(params.Theme)
	title := fmt.Sprintf(t.titleFmt, params.StreamerName)

	body := renderParagraphHTML(p, t.lead) +
		renderHeadingHTML(p, t.unlockLabel) +
		renderListHTML(p, t.unlocks, true) +
		renderPrimaryButtonHTML(params.ActivationLink, t.button) +
		renderSmallHTML(p, t.expired, "", "") +
		renderLinkFallbackHTML(p, params.ActivationLink, t.fallback) +
		renderSmallHTML(p, t.note, "", "")

	htmlBody := renderLayoutHTML(layoutSpec{
		preview:  t.preview,
		language: lang,
		palette:  p,
		number:   "1",
		unit:     t.unit,
		title:    title,
		bodyHTML: body,
	})

	var text strings.Builder
	text.WriteString("1 " + t.unit + "\n")
	text.WriteString(title + "\n\n")
	text.WriteString(t.lead + "\n\n")
	fmt.Fprintf(&text, "%s: %s\n\n", t.button, params.ActivationLink)
	text.WriteString(t.unlockLabel + "\n")
	for _, item := range t.unlocks {
		text.WriteString("- " + item + "\n")
	}
	text.WriteString("\n" + t.expired + "\n\n")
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
	unitOne   string
	unitMany  string
	titleFmt  string
	body      string
	temporary string
	cta       string
}

var vodTranslations = map[string]vodCopy{
	"en": {
		subject:   "Your VOD clip moments are ready to review",
		unitOne:   "clip pick",
		unitMany:  "clip picks",
		titleFmt:  "%s, your clip picks from your latest VOD are ready",
		body:      "Watch each preview, keep the ones you like and skip the rest.",
		temporary: "Previews are temporary. Confirm the moments you want to keep from your dashboard.",
		cta:       "Review clip moments",
	},
	"es": {
		subject:   "Tus momentos para clip del VOD están listos",
		unitOne:   "clip sugerido",
		unitMany:  "clips sugeridos",
		titleFmt:  "%s, los clips sugeridos de tu último VOD están listos",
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

// VodClipAnalysisFinishedSubject returns the localized subject for VOD clip completion emails.
func VodClipAnalysisFinishedSubject(language string) string {
	return vodTranslations[ResolveLanguage(language)].subject
}

// RenderVodClipAnalysisFinished renders localized one-number HTML and plain-text bodies
// matching vod-clip-analysis-finished.tsx.
func RenderVodClipAnalysisFinished(from, to string, params VodClipAnalysisFinishedParams) Message {
	lang := ResolveLanguage(params.Language)
	t := vodTranslations[lang]
	p := resolvePalette(params.Theme)
	count := max(0, params.ApprovedCount)
	title := fmt.Sprintf(t.titleFmt, params.StreamerName)
	unit := t.unitMany
	if count == 1 {
		unit = t.unitOne
	}

	htmlBody := renderLayoutHTML(layoutSpec{
		preview:  vodPreviewText(lang, count),
		language: lang,
		palette:  p,
		number:   strconv.Itoa(count),
		unit:     unit,
		title:    title,
		bodyHTML: renderParagraphHTML(p, t.body) + renderPrimaryButtonHTML(params.DashboardURL, t.cta) + renderSmallHTML(p, t.temporary, "", ""),
	})

	var text strings.Builder
	fmt.Fprintf(&text, "%d %s\n", count, unit)
	text.WriteString(title + "\n\n")
	text.WriteString(t.body + "\n")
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
	StreamerName   string
	StreamDate     string
	StreamDuration float64
	Headline       string
	RecapSnippet   string
	Highlights     []string
	Stats          StreamSummaryStats
	// Viewers holds the stream's viewer counts in time order. It draws the chart; empty hides it.
	Viewers         []float64
	MemoryCount     int
	FullSummaryLink string
	DashboardLink   string
	Language        string
	Theme           string
}

type summaryCopy struct {
	peakUnit        string
	liveUnit        string
	chartStart      string
	chartPeakFmt    string
	avgViewers      string
	follows         string
	subs            string
	duration        string
	memories        string
	highlightsLabel string
	button          string
	note            string
	subjectFmt      string
}

var summaryTranslations = map[string]summaryCopy{
	"en": {
		peakUnit:        "peak viewers",
		liveUnit:        "live",
		chartStart:      "Start",
		chartPeakFmt:    "Peak %s in",
		avgViewers:      "Average viewers",
		follows:         "New followers",
		subs:            "Subs",
		duration:        "Stream time",
		memories:        "New bot memories",
		highlightsLabel: "Moments to remember",
		button:          "Read the full recap",
		note:            "An AI wrote this from your chat and stream events, so double-check anything important.",
		subjectFmt:      "Your stream recap: %s",
	},
	"es": {
		peakUnit:        "espectadores de pico",
		liveUnit:        "en vivo",
		chartStart:      "Inicio",
		chartPeakFmt:    "Pico tras %s de stream",
		avgViewers:      "Promedio de espectadores",
		follows:         "Seguidores nuevos",
		subs:            "Subs",
		duration:        "Duración",
		memories:        "Recuerdos nuevos del bot",
		highlightsLabel: "Momentos para recordar",
		button:          "Leer el resumen completo",
		note:            "Una IA escribió esto a partir de tu chat y los eventos del stream, así que revisa lo importante.",
		subjectFmt:      "Tu resumen del stream: %s",
	},
}

// StreamSummarySubject returns the localized subject for stream summary emails.
func StreamSummarySubject(streamDate, language string) string {
	return fmt.Sprintf(summaryTranslations[ResolveLanguage(language)].subjectFmt, streamDate)
}

// RenderStreamSummary renders localized one-number HTML and plain-text bodies
// matching stream-summary.tsx.
func RenderStreamSummary(from, to string, params StreamSummaryParams) Message {
	lang := ResolveLanguage(params.Language)
	t := summaryTranslations[lang]
	p := resolvePalette(params.Theme)

	var shownHighlights []string
	for _, h := range params.Highlights {
		if h != "" {
			shownHighlights = append(shownHighlights, h)
			if len(shownHighlights) == 5 {
				break
			}
		}
	}

	number, unit := formatCount(params.Stats.PeakViewers), t.peakUnit
	if params.Stats.PeakViewers < 1 {
		number, unit = formatDurationMinutes(params.StreamDuration), t.liveUnit
	}
	rows := []factRow{
		{label: t.avgViewers, value: formatCount(params.Stats.AverageViewers)},
		{label: t.duration, value: formatDurationMinutes(params.StreamDuration)},
		{label: t.follows, value: formatCount(params.Stats.Follows)},
		{label: t.subs, value: formatCount(params.Stats.Subs)},
	}
	if params.Stats.Bits > 0 {
		rows = append(rows, factRow{label: "Bits", value: formatCount(params.Stats.Bits), tone: "gold"})
	}
	if params.MemoryCount > 0 {
		rows = append(rows, factRow{label: t.memories, value: strconv.Itoa(params.MemoryCount)})
	}

	var body strings.Builder
	if bars, peakAt := viewerBars(params.Viewers); bars != nil {
		body.WriteString(renderBarsHTML(p, bars, t.chartStart, fmt.Sprintf(t.chartPeakFmt, formatDurationMinutes(peakAt*params.StreamDuration))))
	}
	if params.RecapSnippet != "" {
		body.WriteString(renderParagraphHTML(p, params.RecapSnippet))
	}
	if len(shownHighlights) > 0 {
		body.WriteString(renderHeadingHTML(p, t.highlightsLabel))
		body.WriteString(renderListHTML(p, shownHighlights, false))
	}
	body.WriteString(renderFactsHTML(p, rows))
	body.WriteString(renderPrimaryButtonHTML(params.FullSummaryLink, t.button))
	body.WriteString(renderSmallHTML(p, t.note, "", ""))

	dashLink := params.DashboardLink
	if dashLink == "" {
		dashLink = siteURL
	}
	htmlBody := renderLayoutHTML(layoutSpec{
		preview:       number + " " + unit + ". " + params.Headline,
		language:      lang,
		palette:       p,
		number:        number,
		unit:          unit,
		title:         params.Headline,
		bodyHTML:      body.String(),
		dashboardLink: dashLink,
	})

	var text strings.Builder
	fmt.Fprintf(&text, "%s %s\n", number, unit)
	text.WriteString(params.Headline + "\n" + params.StreamDate + "\n\n")
	if params.RecapSnippet != "" {
		text.WriteString(params.RecapSnippet + "\n\n")
	}
	if len(shownHighlights) > 0 {
		text.WriteString(t.highlightsLabel + "\n")
		for idx, h := range shownHighlights {
			fmt.Fprintf(&text, "%d. %s\n", idx+1, h)
		}
		text.WriteString("\n")
	}
	text.WriteString(renderFactsText(rows) + "\n")
	fmt.Fprintf(&text, "%s: %s\n\n", t.button, params.FullSummaryLink)
	text.WriteString(t.note + "\n\n")
	text.WriteString(renderFooterText(lang, dashLink))

	return buildRenderedMessage(from, to, StreamSummarySubject(params.StreamDate, lang), htmlBody, text.String())
}

// viewerBars squeezes the samples into at most 14 bars, keeping each bar's
// highest value, and returns where the peak was as a share of the stream.
func viewerBars(samples []float64) ([]float64, float64) {
	const most = 14
	if len(samples) < 4 {
		return nil, 0
	}
	count := min(most, len(samples))
	bars := make([]float64, count)
	top, at := 0.0, 0
	for i, v := range samples {
		slot := i * count / len(samples)
		bars[slot] = max(bars[slot], v)
		if v > top {
			top, at = v, i
		}
	}
	if top <= 0 {
		return nil, 0
	}
	return bars, float64(at) / float64(len(samples)-1)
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

// formatCount writes a whole number with thousands separators, and shortens
// millions so the giant number always fits.
func formatCount(value float64) string {
	if math.IsNaN(value) || math.IsInf(value, 0) || value < 0 {
		value = 0
	}
	n := int64(math.Round(value))
	if n >= 1_000_000 {
		return strings.TrimSuffix(strconv.FormatFloat(math.Floor(value/100_000)/10, 'f', 1, 64), ".0") + "M"
	}
	if n >= 1000 {
		return fmt.Sprintf("%d,%03d", n/1000, n%1000)
	}
	return strconv.FormatInt(n, 10)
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
