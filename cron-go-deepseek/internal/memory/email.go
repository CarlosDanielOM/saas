package memory

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	emailclient "dimacron/internal/integrations/email"
	"dimacron/internal/platform"
)

type streamSummaryCopy struct {
	kicker          string
	preview         func(headline, peak string) string
	avgViewers      string
	peakViewers     string
	follows         string
	subs            string
	bits            string
	duration        string
	memories        func(count int) string
	recapLabel      string
	highlightsLabel string
	button          string
	note            string
	subject         func(date string) string
}

var streamSummaryTranslations = map[string]streamSummaryCopy{
	"en": {
		kicker:      "Stream recap",
		preview:     func(headline, peak string) string { return headline + " — peak of " + peak + " viewers." },
		avgViewers:  "Avg viewers",
		peakViewers: "Peak viewers",
		follows:     "New follows",
		subs:        "Subs",
		bits:        "Bits",
		duration:    "Stream time",
		memories: func(count int) string {
			if count == 1 {
				return "The bot saved 1 new memory from this stream"
			}
			return fmt.Sprintf("The bot saved %d new memories from this stream", count)
		},
		recapLabel:      "Recap",
		highlightsLabel: "Highlights",
		button:          "Read the full recap",
		note:            "Recaps are written by AI from your chat and stream events, so double-check anything important.",
		subject:         func(date string) string { return "Your stream recap — " + date },
	},
	"es": {
		kicker:      "Resumen del stream",
		preview:     func(headline, peak string) string { return headline + " — pico de " + peak + " espectadores." },
		avgViewers:  "Promedio",
		peakViewers: "Pico",
		follows:     "Seguidores",
		subs:        "Subs",
		bits:        "Bits",
		duration:    "Duración",
		memories: func(count int) string {
			if count == 1 {
				return "El bot guardó 1 recuerdo nuevo de este stream"
			}
			return fmt.Sprintf("El bot guardó %d recuerdos nuevos de este stream", count)
		},
		recapLabel:      "Resumen",
		highlightsLabel: "Momentos destacados",
		button:          "Leer el resumen completo",
		note:            "Los resúmenes los escribe una IA a partir de tu chat y los eventos del stream; revisa lo importante.",
		subject:         func(date string) string { return "Tu resumen del stream — " + date },
	},
}

func resolveEmailLanguage(language string) string {
	if language == "es" {
		return "es"
	}
	return "en"
}

// GetStreamSummaryEmailSubject mirrors getStreamSummaryEmailSubject.
func GetStreamSummaryEmailSubject(date string, language string) string {
	return streamSummaryTranslations[resolveEmailLanguage(language)].subject(date)
}

func formatSummaryDuration(minutes float64) string {
	number := JSNumberFromAny(minutes)
	if math.IsNaN(number) || math.IsInf(number, 0) {
		number = 0
	}
	safe := int(math.Max(0, platform.RoundJS(number)))
	hours := safe / 60
	mins := safe % 60
	if hours > 0 {
		return fmt.Sprintf("%dh %02dm", hours, mins)
	}
	return fmt.Sprintf("%dm", mins)
}

func toFixed1(value float64) string {
	rounded := math.Floor(value*10+0.5) / 10
	return strconv.FormatFloat(rounded, 'f', 1, 64)
}

func trimZero(text string) string {
	return strings.TrimSuffix(text, ".0")
}

func formatSummaryNumber(value any) string {
	num := JSNumberFromAny(value)
	if math.IsNaN(num) || math.IsInf(num, 0) {
		num = 0
	}
	if num >= 1_000_000 {
		return trimZero(toFixed1(num/1_000_000)) + "M"
	}
	if num >= 10_000 {
		return strconv.FormatInt(int64(platform.RoundJS(num/1000)), 10) + "k"
	}
	if num >= 1000 {
		return trimZero(toFixed1(num/1000)) + "k"
	}
	return strconv.FormatInt(int64(platform.RoundJS(num)), 10)
}

var englishWeekdays = []string{"Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday"}
var englishMonths = []string{"January", "February", "March", "April", "May", "June", "July", "August", "September", "October", "November", "December"}
var spanishWeekdays = []string{"domingo", "lunes", "martes", "miércoles", "jueves", "viernes", "sábado"}
var spanishMonths = []string{"enero", "febrero", "marzo", "abril", "mayo", "junio", "julio", "agosto", "septiembre", "octubre", "noviembre", "diciembre"}

// FormatStreamSummaryDate mirrors toLocaleDateString(locale,{weekday:'long',
// year:'numeric',month:'long',day:'numeric'}) for en-US and es-ES.
func FormatStreamSummaryDate(startedAt, language string) string {
	if strings.TrimSpace(startedAt) == "" {
		if language == "es" {
			return "Stream Reciente"
		}
		return "Recent Stream"
	}
	parsed, ok := parseISOTime(startedAt)
	if !ok {
		if language == "es" {
			return "Stream Reciente"
		}
		return "Recent Stream"
	}
	local := parsed.In(time.Local)
	weekday := int(local.Weekday())
	month := int(local.Month()) - 1
	if language == "es" {
		return fmt.Sprintf("%s, %d de %s de %d", spanishWeekdays[weekday], local.Day(), spanishMonths[month], local.Year())
	}
	return fmt.Sprintf("%s, %s %d, %d", englishWeekdays[weekday], englishMonths[month], local.Day(), local.Year())
}

func escapeEmailHTML(value string) string {
	var out strings.Builder
	out.Grow(len(value) + 16)
	for i := 0; i < len(value); i++ {
		switch value[i] {
		case '&':
			out.WriteString("&amp;")
		case '<':
			out.WriteString("&lt;")
		case '>':
			out.WriteString("&gt;")
		case '"':
			out.WriteString("&quot;")
		case '\'':
			out.WriteString("&#x27;")
		default:
			out.WriteByte(value[i])
		}
	}
	return out.String()
}

// StreamSummaryEmailParams carries the rendered summary email fields.
type StreamSummaryEmailParams struct {
	StreamerName    string
	StreamDate      string
	StreamDuration  float64
	Headline        string
	RecapSnippet    string
	Highlights      []string
	AverageViewers  float64
	PeakViewers     float64
	Follows         float64
	Subs            float64
	Bits            float64
	Donations       float64
	MemoryCount     int
	FullSummaryLink string
	DashboardLink   string
	Language        string
}

// RenderStreamSummaryEmail renders the dark Live First stream recap HTML.
func RenderStreamSummaryEmail(params StreamSummaryEmailParams) string {
	lang := resolveEmailLanguage(params.Language)
	copyText := streamSummaryTranslations[lang]
	// Dark palette from email-layout.tsx.
	bg := "#0f1115"
	tile := "#171a21"
	hero := "#1b1628"
	heroGlow := "radial-gradient(120% 140% at 0% 0%, rgba(139,92,246,0.28) 0%, rgba(139,92,246,0) 55%), radial-gradient(90% 120% at 100% 0%, rgba(239,68,68,0.14) 0%, rgba(239,68,68,0) 50%)"
	raised := "#1d2230"
	line := "#262b37"
	fg := "#f5f7fb"
	muted := "#a7b0c2"
	faint := "#7d8698"
	kicker := "#c4b5fd"
	accent := "#7c3aed"
	accentText := "#a78bfa"
	gold := "#fbbf24"
	ok := "#86efac"
	okSoft := "#16281e"
	live := "#ef4444"
	font := "'Plus Jakarta Sans', -apple-system, BlinkMacSystemFont, 'Segoe UI', Roboto, 'Helvetica Neue', Arial, sans-serif"
	siteURL := "https://domdimabot.com"
	brandURL := siteURL + "/assets/brand"
	docsURL := "https://docs.domdimabot.com"
	if lang == "es" {
		docsURL += "/es"
	}
	discordURL := "https://discord.gg/HdubYrkPXt"
	dashboardLink := params.DashboardLink
	if dashboardLink == "" {
		dashboardLink = siteURL
	}
	footer := map[string]string{
		"en": "Chat bot, alerts and stream tools for Twitch.",
		"es": "Bot de chat, alertas y herramientas para tu stream en Twitch.",
	}[lang]
	footerDashboard := map[string]string{"en": "Dashboard", "es": "Panel"}[lang]
	footerHelp := map[string]string{"en": "Help docs", "es": "Ayuda"}[lang]
	footerWhy := map[string]string{
		"en": "You received this email because you have a DomDimaBot account.",
		"es": "Recibes este correo porque tienes una cuenta de DomDimaBot.",
	}[lang]

	peakText := formatSummaryNumber(params.PeakViewers)
	preview := copyText.preview(params.Headline, peakText)
	streamDateEscaped := escapeEmailHTML(params.StreamDate)
	headlineEscaped := escapeEmailHTML(params.Headline)
	recapEscaped := escapeEmailHTML(params.RecapSnippet)
	fullSummaryEscaped := escapeEmailHTML(params.FullSummaryLink)
	dashboardEscaped := escapeEmailHTML(dashboardLink)

	var out strings.Builder
	out.WriteString(`<!DOCTYPE html PUBLIC "-//W3C//DTD XHTML 1.0 Transitional//EN" "http://www.w3.org/TR/xhtml1/DTD/xhtml1-transitional.dtd">`)
	fmt.Fprintf(&out, `<html lang="%s" dir="ltr"><head><meta charset="utf-8"><meta name="color-scheme" content="dark"><meta name="supported-color-schemes" content="dark"><style>`, lang)
	out.WriteString(`@import url('https://fonts.googleapis.com/css2?family=Plus+Jakarta+Sans:wght@400;600;700;800&display=swap');`)
	out.WriteString(`@media only screen and (max-width: 520px) {.lf-shell { padding: 20px 12px 32px !important; }.lf-pad { padding-left: 22px !important; padding-right: 22px !important; }.lf-title { font-size: 25px !important; line-height: 32px !important; }.lf-btn { display: block !important; text-align: center !important; }.lf-stat { font-size: 20px !important; }.lf-tile { padding: 12px 10px !important; }}`)
	out.WriteString(`</style></head><body style="margin:0;padding:0;background-color:`)
	out.WriteString(bg)
	out.WriteString(`;font-family:`)
	out.WriteString(font)
	out.WriteString(`;-webkit-text-size-adjust:100%;">`)
	fmt.Fprintf(&out, `<div data-skip-in-text="true" style="display:none;overflow:hidden;line-height:1px;opacity:0;max-height:0;max-width:0">%s</div>`, escapeEmailHTML(preview))
	fmt.Fprintf(&out, `<table role="presentation" width="100%%" cellpadding="0" cellspacing="0" border="0" style="background-color:%s;"><tbody><tr><td align="center"><table role="presentation" width="100%%" cellpadding="0" cellspacing="0" border="0" style="max-width:600px;margin:0 auto;"><tbody><tr><td>`, bg)
	fmt.Fprintf(&out, `<table role="presentation" width="100%%" cellpadding="0" cellspacing="0" border="0"><tbody><tr><td class="lf-shell" style="padding:32px 16px 40px;">`)
	// Brand header.
	out.WriteString(`<table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0"><tbody><tr><td style="padding:0 4px 18px;">`)
	fmt.Fprintf(&out, `<a href="%s" style="text-decoration:none;color:%s;">`, siteURL, fg)
	fmt.Fprintf(&out, `<img src="%s/mark-on-dark.png" width="30" height="32" alt="" style="display:inline-block;vertical-align:middle;border:0;"/><img src="%s/wordmark-on-dark.png" width="94" height="28" alt="DomDimaBot" style="display:inline-block;vertical-align:middle;margin-left:8px;border:0;color:%s;font-weight:700;"/>`, brandURL, brandURL, fg)
	out.WriteString(`</a></td></tr></tbody></table>`)
	// Card.
	fmt.Fprintf(&out, `<table role="presentation" width="100%%" cellpadding="0" cellspacing="0" border="0" style="background-color:%s;border:1px solid %s;border-radius:20px;box-shadow:0 18px 40px rgba(0,0,0,0.35);overflow:hidden;"><tbody>`, tile, line)
	// Hero.
	fmt.Fprintf(&out, `<tr><td class="lf-pad" style="background-color:%s;background-image:%s;border-radius:19px 19px 0 0;border-bottom:1px solid %s;padding:30px 36px 28px;">`, hero, heroGlow, line)
	fmt.Fprintf(&out, `<p style="margin:0 0 10px;font-size:12px;line-height:16px;font-weight:700;letter-spacing:0.08em;text-transform:uppercase;color:%s;"><span style="color:%s;font-size:14px;">●</span>&nbsp; %s · %s</p>`, kicker, live, escapeEmailHTML(copyText.kicker), streamDateEscaped)
	fmt.Fprintf(&out, `<p class="lf-title" style="margin:0;font-size:28px;line-height:36px;font-weight:800;letter-spacing:-0.01em;color:%s;">%s</p>`, fg, headlineEscaped)
	if params.MemoryCount > 0 {
		fmt.Fprintf(&out, `<p style="margin:16px 0 0;"><span style="display:inline-block;padding:6px 12px;border-radius:999px;background-color:%s;border:1px solid %s;font-size:13px;line-height:18px;font-weight:600;color:%s;">✦&nbsp; %s</span></p>`, okSoft, line, ok, escapeEmailHTML(copyText.memories(params.MemoryCount)))
	}
	out.WriteString(`</td></tr>`)
	// Body.
	fmt.Fprintf(&out, `<tr><td class="lf-pad" style="padding:28px 36px 32px;">`)
	tiles := []struct {
		value string
		label string
		color string
	}{
		{formatSummaryNumber(params.AverageViewers), copyText.avgViewers, fg},
		{formatSummaryNumber(params.PeakViewers), copyText.peakViewers, fg},
		{formatSummaryDuration(params.StreamDuration), copyText.duration, fg},
		{formatSummaryNumber(params.Follows), copyText.follows, func() string {
			if params.Follows == 0 {
				return faint
			}
			return fg
		}()},
		{formatSummaryNumber(params.Subs), copyText.subs, func() string {
			if params.Subs == 0 {
				return faint
			}
			return fg
		}()},
		{formatSummaryNumber(params.Bits), copyText.bits, func() string {
			if params.Bits == 0 {
				return faint
			}
			return gold
		}()},
	}
	for rowIndex := 0; rowIndex < 2; rowIndex++ {
		marginBottom := "24px"
		if rowIndex == 0 {
			marginBottom = "8px"
		}
		fmt.Fprintf(&out, `<table role="presentation" width="100%%" cellpadding="0" cellspacing="0" border="0" style="table-layout:fixed;margin-bottom:%s;"><tbody><tr>`, marginBottom)
		for col := 0; col < 3; col++ {
			tileData := tiles[rowIndex*3+col]
			fmt.Fprintf(&out, `<td width="33.33%%" valign="top" style="width:33.33%%;vertical-align:top;padding:0 4px;"><table role="presentation" width="100%%" cellpadding="0" cellspacing="0" border="0" class="lf-tile" style="background-color:%s;border:1px solid %s;border-radius:14px;"><tbody><tr><td style="padding:14px 12px;"><p class="lf-stat" style="margin:0;font-size:26px;line-height:30px;font-weight:800;color:%s;letter-spacing:-0.01em;white-space:nowrap;">%s</p><p style="margin:4px 0 0;font-size:11px;line-height:15px;font-weight:700;letter-spacing:0.06em;text-transform:uppercase;color:%s;">%s</p></td></tr></tbody></table></td>`, raised, line, tileData.color, escapeEmailHTML(tileData.value), muted, escapeEmailHTML(tileData.label))
		}
		out.WriteString(`</tr></tbody></table>`)
	}
	if params.RecapSnippet != "" {
		out.WriteString(`<table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0" style="margin:0 0 22px;"><tbody><tr><td>`)
		fmt.Fprintf(&out, `<p style="margin:0 0 10px;font-size:12px;line-height:16px;font-weight:700;letter-spacing:0.08em;text-transform:uppercase;color:%s;">%s</p>`, faint, escapeEmailHTML(copyText.recapLabel))
		fmt.Fprintf(&out, `<p style="margin:0;padding:2px 0 2px 14px;border-left:3px solid %s;font-size:15px;line-height:24px;color:%s;">%s</p>`, accent, fg, recapEscaped)
		out.WriteString(`</td></tr></tbody></table>`)
	}
	shownHighlights := make([]string, 0, 5)
	for _, highlight := range params.Highlights {
		if highlight == "" {
			continue
		}
		shownHighlights = append(shownHighlights, highlight)
		if len(shownHighlights) == 5 {
			break
		}
	}
	if len(shownHighlights) > 0 {
		out.WriteString(`<table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0" style="margin:0 0 22px;"><tbody><tr><td>`)
		fmt.Fprintf(&out, `<p style="margin:0 0 10px;font-size:12px;line-height:16px;font-weight:700;letter-spacing:0.08em;text-transform:uppercase;color:%s;">%s</p>`, faint, escapeEmailHTML(copyText.highlightsLabel))
		for index, highlight := range shownHighlights {
			fmt.Fprintf(&out, `<table role="presentation" width="100%%" cellpadding="0" cellspacing="0" border="0" style="margin-bottom:8px;"><tbody><tr><td width="24" valign="top" style="width:24px;vertical-align:top;"><p style="margin:0;font-size:15px;line-height:22px;font-weight:800;color:%s;">%d</p></td><td valign="top" style="vertical-align:top;"><p style="margin:0;font-size:15px;line-height:22px;color:%s;">%s</p></td></tr></tbody></table>`, accentText, index+1, muted, escapeEmailHTML(highlight))
		}
		out.WriteString(`</td></tr></tbody></table>`)
	}
	out.WriteString(`<table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0"><tbody><tr><td style="padding:8px 0 4px;">`)
	fmt.Fprintf(&out, `<a href="%s" class="lf-btn" target="_blank" style="background-color:#7c3aed;color:#ffffff;border-radius:12px;padding:15px 26px;font-size:16px;line-height:20px;font-weight:700;text-decoration:none;font-family:%s;display:inline-block;">%s&nbsp;&nbsp;→</a>`, fullSummaryEscaped, font, escapeEmailHTML(copyText.button))
	out.WriteString(`</td></tr></tbody></table>`)
	out.WriteString(`</td></tr></tbody></table>`) // end card
	fmt.Fprintf(&out, `<p style="margin:20px 8px 0;font-size:13px;line-height:20px;color:%s;text-align:center;">%s</p>`, faint, escapeEmailHTML(copyText.note))
	// Footer.
	out.WriteString(`<table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0"><tbody><tr><td style="padding:22px 8px 0;text-align:center;">`)
	fmt.Fprintf(&out, `<p style="margin:0 0 6px;font-size:13px;line-height:20px;color:%s;"><strong style="color:%s;">DomDimaBot</strong> · %s</p>`, muted, fg, escapeEmailHTML(footer))
	footerLinkStyle := fmt.Sprintf("color:%s;text-decoration:underline;", muted)
	fmt.Fprintf(&out, `<p style="margin:0 0 10px;font-size:13px;line-height:20px;color:%s;"><a href="%s" style="%s">%s</a>&nbsp;&nbsp;·&nbsp;&nbsp;<a href="%s" style="%s">%s</a>&nbsp;&nbsp;·&nbsp;&nbsp;<a href="%s" style="%s">%s</a></p>`, muted, dashboardEscaped, footerLinkStyle, escapeEmailHTML(footerDashboard), docsURL, footerLinkStyle, escapeEmailHTML(footerHelp), discordURL, footerLinkStyle, escapeEmailHTML("Discord"))
	fmt.Fprintf(&out, `<p style="margin:0;font-size:12px;line-height:18px;color:%s;">%s</p>`, faint, escapeEmailHTML(footerWhy))
	out.WriteString(`</td></tr></tbody></table>`)
	out.WriteString(`</td></tr></tbody></table></td></tr></tbody></table></td></tr></tbody></table></td></tr></tbody></table></body></html>`)
	return out.String()
}

// RenderStreamSummaryEmailText renders the Resend plain-text alternative.
func RenderStreamSummaryEmailText(params StreamSummaryEmailParams) string {
	lang := resolveEmailLanguage(params.Language)
	copyText := streamSummaryTranslations[lang]
	lines := []string{
		copyText.kicker + " · " + params.StreamDate,
		"",
		params.Headline,
	}
	if params.MemoryCount > 0 {
		lines = append(lines, "", "✦ "+copyText.memories(params.MemoryCount))
	}
	lines = append(lines,
		"",
		copyText.avgViewers+": "+formatSummaryNumber(params.AverageViewers),
		copyText.peakViewers+": "+formatSummaryNumber(params.PeakViewers),
		copyText.duration+": "+formatSummaryDuration(params.StreamDuration),
		copyText.follows+": "+formatSummaryNumber(params.Follows),
		copyText.subs+": "+formatSummaryNumber(params.Subs),
		copyText.bits+": "+formatSummaryNumber(params.Bits),
	)
	if params.RecapSnippet != "" {
		lines = append(lines, "", copyText.recapLabel+":", params.RecapSnippet)
	}
	highlights := make([]string, 0, 5)
	for _, item := range params.Highlights {
		if item != "" {
			highlights = append(highlights, item)
			if len(highlights) == 5 {
				break
			}
		}
	}
	if len(highlights) > 0 {
		lines = append(lines, "", copyText.highlightsLabel+":")
		for index, item := range highlights {
			lines = append(lines, fmt.Sprintf("%d. %s", index+1, item))
		}
	}
	lines = append(lines, "", copyText.button+": "+params.FullSummaryLink, "", copyText.note, "", "DomDimaBot · https://domdimabot.com")
	return strings.Join(lines, "\n")
}

func sendStreamSummaryEmail(ctx context.Context, env *platform.Env, to, subject, html, text string) error {
	if env == nil {
		return errors.New("Email service not configured")
	}
	return emailclient.SendMessage(ctx, env, emailclient.Message{
		From:    StreamSummaryEmailFrom,
		To:      to,
		Subject: subject,
		HTML:    html,
		Text:    &text,
	})
}
