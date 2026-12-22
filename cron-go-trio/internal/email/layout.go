package email

import (
	"fmt"
	"html"
	"math"
	"strings"
	"unicode/utf8"
)

const (
	siteURL    = "https://domdimabot.com"
	brandURL   = siteURL + "/assets/brand"
	docsURL    = "https://docs.domdimabot.com"
	discordURL = "https://discord.gg/HdubYrkPXt"
	fontStack  = "'Plus Jakarta Sans', -apple-system, BlinkMacSystemFont, 'Segoe UI', Roboto, 'Helvetica Neue', Arial, sans-serif"
)

// ResolveLanguage returns "es" for Spanish and "en" for everything else.
func ResolveLanguage(language string) string {
	if language == "es" {
		return "es"
	}
	return "en"
}

// palette holds one theme. Every text color passes WCAG AA on the surface it is
// used on (page, card, hero).
type palette struct {
	theme, bg, tile, hero, line, fg, muted, faint string
	accentText, gold, ok, bar                     string
	// Date strip and badge cells: background and text.
	onBg, onFg, nowBg, nowFg, offBg, offFg, okBg, okFg, warnBg, warnFg string
}

var darkPalette = palette{
	theme: "dark", bg: "#0f1115", tile: "#171a21", hero: "#221a3d", line: "#2a2f3b",
	fg: "#f5f7fb", muted: "#a7b0c2", faint: "#8b94a6",
	accentText: "#c4b5fd", gold: "#fbbf24", ok: "#86efac", bar: "#3a4152",
	onBg: "#7c3aed", onFg: "#ffffff", nowBg: "#f5f7fb", nowFg: "#0f1115", offBg: "#242936", offFg: "#a7b0c2",
	okBg: "#86efac", okFg: "#08210f", warnBg: "#fbbf24", warnFg: "#1a1405",
}

var lightPalette = palette{
	theme: "light", bg: "#f4f5f8", tile: "#ffffff", hero: "#efe8ff", line: "#e0e3eb",
	fg: "#14151a", muted: "#505869", faint: "#5b6373",
	accentText: "#6d28d9", gold: "#8a3f0c", ok: "#166534", bar: "#cdd2de",
	onBg: "#7c3aed", onFg: "#ffffff", nowBg: "#14151a", nowFg: "#ffffff", offBg: "#eceef3", offFg: "#505869",
	okBg: "#166534", okFg: "#ffffff", warnBg: "#8a3f0c", warnFg: "#ffffff",
}

func resolvePalette(theme string) palette {
	if theme == "light" {
		return lightPalette
	}
	return darkPalette
}

type footerCopy struct {
	dashboard string
	help      string
	discord   string
	why       string
}

var footerByLang = map[string]footerCopy{
	"en": {
		dashboard: "Dashboard",
		help:      "Help docs",
		discord:   "Discord",
		why:       "You received this email because you have a DomDimaBot account.",
	},
	"es": {
		dashboard: "Panel",
		help:      "Ayuda",
		discord:   "Discord",
		why:       "Recibes este correo porque tienes una cuenta de DomDimaBot.",
	},
}

func localizedDocsURL(lang, path string) string {
	if lang == "es" {
		return docsURL + "/es/" + path
	}
	return docsURL + "/" + path
}

// layoutSpec is one email in the "one number" design: a dark card whose top
// answers the question with a single giant number, then the details.
type layoutSpec struct {
	preview  string
	language string
	palette  palette
	number   string // the giant number, e.g. "3" or "$6.00"
	unit     string // small word after it, e.g. "days"
	tone     string // "", "ok" (paid) or "warn" (needs action)
	title    string
	bodyHTML string

	dashboardLink string
}

const (
	presentationTable = `<table width="100%" border="0" cellpadding="0" cellspacing="0" role="presentation"`
	// The same markup for use inside a format string.
	presentationTableF = `<table width="100%%" border="0" cellpadding="0" cellspacing="0" role="presentation"`
)

// renderHeroNumberHTML sizes the number by its length. When number and unit
// cannot share one line on a phone, the unit moves below it there.
func renderHeroNumberHTML(p palette, number, unit, tone string) string {
	color := p.fg
	switch tone {
	case "ok":
		color = p.ok
	case "warn":
		color = p.gold
	}
	digits := utf8.RuneCountInString(number)
	size, line, class, digitWidth := 124, 110, "lf-num", 50
	if digits > 3 {
		size, class, digitWidth = 104, "lf-num lf-num-long", 38
	}
	unitClass := "lf-unit"
	if digits*digitWidth+utf8.RuneCountInString(unit)*14 > 280 {
		unitClass = "lf-unit lf-unit-below"
	}
	unitStyle := "white-space:nowrap"
	// The same on a wide screen, where the text is about 1.4 times larger.
	if digits*digitWidth*14/10+utf8.RuneCountInString(unit)*17 > 440 {
		unitStyle = "display:block;line-height:44px"
	}
	out := fmt.Sprintf(`<p class="%s" style="margin:0;font-size:%dpx;line-height:%dpx;font-weight:800;letter-spacing:-0.06em;color:%s">%s`,
		class, size, line, color, html.EscapeString(number))
	if unit != "" {
		out += fmt.Sprintf(` <span class="%s" style="font-size:32px;letter-spacing:-0.02em;%s">%s</span>`, unitClass, unitStyle, html.EscapeString(unit))
	}
	return out + `</p>`
}

func renderLayoutHTML(spec layoutSpec) string {
	lang := ResolveLanguage(spec.language)
	p := spec.palette
	f := footerByLang[lang]
	dashLink := spec.dashboardLink
	if dashLink == "" {
		dashLink = siteURL
	}

	var b strings.Builder
	b.Grow(8192)

	b.WriteString(`<!DOCTYPE html PUBLIC "-//W3C//DTD XHTML 1.0 Transitional//EN" "http://www.w3.org/TR/xhtml1/DTD/xhtml1-transitional.dtd">`)
	fmt.Fprintf(&b, `<html dir="ltr" lang="%s">`, html.EscapeString(lang))
	b.WriteString(`<head>`)
	b.WriteString(`<meta content="text/html; charset=UTF-8" http-equiv="Content-Type"/>`)
	b.WriteString(`<meta name="viewport" content="width=device-width"/>`)
	fmt.Fprintf(&b, `<meta name="color-scheme" content="%s"/>`, p.theme)
	fmt.Fprintf(&b, `<meta name="supported-color-schemes" content="%s"/>`, p.theme)
	b.WriteString(`<style>
@import url('https://fonts.googleapis.com/css2?family=Plus+Jakarta+Sans:wght@400;600;700;800&display=swap');
@media only screen and (max-width: 520px) {
  .lf-shell { padding: 22px 12px 32px !important; }
  .lf-pad { padding-left: 20px !important; padding-right: 20px !important; }
  .lf-num { font-size: 88px !important; line-height: 84px !important; }
  .lf-num-long { font-size: 68px !important; line-height: 72px !important; }
  .lf-unit { font-size: 25px !important; }
  .lf-unit-below { display: block !important; line-height: 32px !important; }
  .lf-title { font-size: 22px !important; line-height: 29px !important; }
  .lf-btn { display: block !important; text-align: center !important; }
}
</style>`)
	fmt.Fprintf(&b, `<title>%s</title></head>`, html.EscapeString(spec.title))

	fmt.Fprintf(&b, `<body style="margin:0;padding:0;background-color:%s;font-family:%s;-webkit-text-size-adjust:100%%">`,
		p.bg, fontStack)
	// Preheader text: shown in the inbox list, hidden in the message.
	fmt.Fprintf(&b, `<div style="display:none;overflow:hidden;line-height:1px;opacity:0;max-height:0;max-width:0">%s</div>`,
		html.EscapeString(spec.preview))
	// The full-width table keeps the page color in clients that drop body styles.
	fmt.Fprintf(&b, presentationTableF+` bgcolor="%s" style="background-color:%s"><tbody><tr><td align="center">`, p.bg, p.bg)
	b.WriteString(presentationTable + ` align="center" style="width:100%;max-width:600px;margin:0 auto;text-align:left">`)
	b.WriteString(`<tbody><tr><td class="lf-shell" style="padding:32px 16px 40px">`)

	// The alt text carries its own color, so the name reads when images are blocked.
	fmt.Fprintf(&b, `<a href="%s" style="display:block;padding:0 4px 18px;text-decoration:none" target="_blank"><img src="%s/wordmark-on-%s.png" width="121" height="36" alt="DomDimaBot" style="display:block;border:0;color:%s;font-size:14px;line-height:20px;font-weight:800"/></a>`,
		html.EscapeString(siteURL), brandURL, p.theme, p.fg)

	fmt.Fprintf(&b, presentationTableF+` style="background-color:%s;border:1px solid %s;border-radius:20px;border-collapse:separate"><tbody>`,
		p.tile, p.line)
	fmt.Fprintf(&b, `<tr><td class="lf-pad" bgcolor="%s" style="background-color:%s;border-radius:19px 19px 0 0;padding:30px 36px 28px">`, p.hero, p.hero)
	b.WriteString(renderHeroNumberHTML(p, spec.number, spec.unit, spec.tone))
	fmt.Fprintf(&b, `<h1 class="lf-title" style="margin:12px 0 0;font-size:27px;line-height:35px;font-weight:700;letter-spacing:-0.015em;color:%s">%s</h1>`,
		p.fg, html.EscapeString(spec.title))
	b.WriteString(`</td></tr>`)
	fmt.Fprintf(&b, `<tr><td class="lf-pad" style="padding:30px 36px 34px">%s</td></tr></tbody></table>`, spec.bodyHTML)

	link := func(href, label string) string {
		return fmt.Sprintf(`<a href="%s" style="color:%s;text-decoration:underline" target="_blank">%s</a>`, html.EscapeString(href), p.muted, html.EscapeString(label))
	}
	fmt.Fprintf(&b, `<p style="margin:22px 4px 0;font-size:14px;line-height:22px;color:%s;text-align:center">%s&nbsp;&nbsp; · &nbsp;&nbsp;%s&nbsp;&nbsp; · &nbsp;&nbsp;%s</p>`,
		p.muted, link(dashLink, f.dashboard), link(localizedDocsURL(lang, ""), f.help), link(discordURL, f.discord))
	fmt.Fprintf(&b, `<p style="margin:6px 4px 0;font-size:13px;line-height:20px;color:%s;text-align:center">%s</p>`,
		p.faint, html.EscapeString(f.why))

	b.WriteString(`</td></tr></tbody></table></td></tr></tbody></table></body></html>`)
	return b.String()
}

func renderFooterText(lang, dashboardLink string) string {
	f := footerByLang[ResolveLanguage(lang)]
	if dashboardLink == "" {
		dashboardLink = siteURL
	}
	var b strings.Builder
	b.WriteString("---\nDomDimaBot\n")
	fmt.Fprintf(&b, "%s: %s\n", f.dashboard, dashboardLink)
	fmt.Fprintf(&b, "%s: %s\n", f.help, localizedDocsURL(lang, ""))
	fmt.Fprintf(&b, "%s: %s\n", f.discord, discordURL)
	b.WriteString(f.why)
	return b.String()
}

// renderPrimaryButtonHTML draws the action. Solid #7c3aed with white passes AA in both themes.
func renderPrimaryButtonHTML(href, label string) string {
	return fmt.Sprintf(
		`<a href="%s" class="lf-btn" target="_blank" style="display:inline-block;background-color:#7c3aed;color:#ffffff;border-radius:12px;padding:15px 28px;font-size:16px;line-height:20px;font-weight:700;text-align:center;text-decoration:none;font-family:%s">%s</a>`,
		html.EscapeString(href), fontStack, html.EscapeString(label),
	)
}

func renderHeadingHTML(p palette, label string) string {
	return fmt.Sprintf(`<h2 style="margin:0 0 10px;font-size:18px;line-height:24px;font-weight:800;color:%s">%s</h2>`, p.fg, html.EscapeString(label))
}

func renderParagraphHTML(p palette, text string) string {
	return fmt.Sprintf(`<p style="margin:0 0 22px;font-size:16px;line-height:26px;color:%s">%s</p>`, p.muted, html.EscapeString(text))
}

// renderSmallHTML is the quiet line under the button. A link, when given,
// follows the text on its own line.
func renderSmallHTML(p palette, text, href, label string) string {
	out := html.EscapeString(text)
	if href != "" {
		if out != "" {
			out += "<br/>"
		}
		out += fmt.Sprintf(`<a href="%s" style="color:%s;text-decoration:underline" target="_blank">%s</a>`, html.EscapeString(href), p.accentText, html.EscapeString(label))
	}
	return fmt.Sprintf(`<p style="margin:20px 0 0;font-size:14px;line-height:21px;color:%s">%s</p>`, p.muted, out)
}

func renderLinkFallbackHTML(p palette, href, label string) string {
	escapedHref := html.EscapeString(href)
	return fmt.Sprintf(
		`<p style="margin:14px 0 0;font-size:13px;line-height:19px;color:%s;word-break:break-all">%s <a href="%s" style="color:%s;text-decoration:underline" target="_blank">%s</a></p>`,
		p.faint, html.EscapeString(label), escapedHref, p.accentText, escapedHref,
	)
}

// factRow is one "label ... value" line; tone "gold" marks Bits.
type factRow struct{ label, value, tone string }

func renderFactsHTML(p palette, rows []factRow) string {
	var b strings.Builder
	fmt.Fprintf(&b, presentationTableF+` style="border-bottom:1px solid %s;margin:0 0 24px"><tbody>`, p.line)
	for _, row := range rows {
		color := p.fg
		if row.tone == "gold" {
			color = p.gold
		}
		wrap := ""
		if utf8.RuneCountInString(row.value) <= 14 { // amounts and counts stay on one line
			wrap = ";white-space:nowrap"
		}
		fmt.Fprintf(&b, `<tr><td style="padding:12px 0;font-size:16px;line-height:22px;color:%s;border-top:1px solid %s">%s</td>`+
			`<td align="right" style="padding:12px 0 12px 10px;font-size:16px;line-height:22px;font-weight:700;color:%s;text-align:right;border-top:1px solid %s%s">%s</td></tr>`,
			p.muted, p.line, html.EscapeString(row.label), color, p.line, wrap, html.EscapeString(row.value))
	}
	b.WriteString(`</tbody></table>`)
	return b.String()
}

func renderFactsText(rows []factRow) string {
	var b strings.Builder
	for _, row := range rows {
		fmt.Fprintf(&b, "%s: %s\n", row.label, row.value)
	}
	return b.String()
}

// stripCell is one cell of the date strip; tone is "on", "now", "off", "ok" or "warn".
type stripCell struct{ title, sub, tone string }

func renderStripHTML(p palette, cells []stripCell) string {
	var b strings.Builder
	b.WriteString(presentationTable + ` style="table-layout:fixed;margin:0 0 24px"><tbody><tr>`)
	for i, cell := range cells {
		bg, fg := p.offBg, p.offFg
		switch cell.tone {
		case "on":
			bg, fg = p.onBg, p.onFg
		case "now":
			bg, fg = p.nowBg, p.nowFg
		case "ok":
			bg, fg = p.okBg, p.okFg
		case "warn":
			bg, fg = p.warnBg, p.warnFg
		}
		if i > 0 {
			b.WriteString(`<td width="6" style="width:6px;font-size:0;line-height:0">&nbsp;</td>`)
		}
		sub := html.EscapeString(cell.sub)
		if sub == "" {
			sub = "&nbsp;"
		}
		fmt.Fprintf(&b, `<td bgcolor="%s" style="background-color:%s;border-radius:10px;padding:12px 2px;text-align:center;vertical-align:middle">`+
			`<p style="margin:0;font-size:14px;line-height:20px;font-weight:700;color:%s">%s</p><p style="margin:0;font-size:13px;line-height:18px;color:%s">%s</p></td>`,
			bg, bg, fg, html.EscapeString(cell.title), fg, sub)
	}
	b.WriteString(`</tr></tbody></table>`)
	return b.String()
}

func renderStripText(cells []stripCell) string {
	var b strings.Builder
	for _, cell := range cells {
		if cell.sub != "" {
			fmt.Fprintf(&b, "%s: %s\n", cell.title, cell.sub)
		}
	}
	return b.String()
}

// renderBarsHTML draws the viewer chart with table cells, so it needs no image.
func renderBarsHTML(p palette, bars []float64, start, peak string) string {
	top, at := 0.0, 0
	for i, v := range bars {
		if v > top {
			top, at = v, i
		}
	}
	if len(bars) < 4 || top <= 0 {
		return ""
	}
	const height = 104.0
	var b strings.Builder
	fmt.Fprintf(&b, presentationTableF+` aria-hidden="true" style="table-layout:fixed;border-bottom:1px solid %s"><tbody><tr>`, p.line)
	for i, v := range bars {
		color := p.bar
		if i == at {
			color = "#8b5cf6"
		}
		fmt.Fprintf(&b, `<td style="vertical-align:bottom;height:%.0fpx;padding:0 2px"><div style="height:%.0fpx;background-color:%s;border-radius:4px 4px 0 0;font-size:0;line-height:0">&nbsp;</div></td>`,
			height, max(3, math.Round(v/top*height)), color)
	}
	b.WriteString(`</tr></tbody></table>`)
	fmt.Fprintf(&b, presentationTableF+` style="margin:0 0 26px"><tbody><tr><td style="padding:8px 0 0;font-size:13px;line-height:18px;color:%s">%s</td>`+
		`<td align="right" style="padding:8px 0 0;font-size:13px;line-height:18px;font-weight:700;color:%s;text-align:right">%s</td></tr></tbody></table>`,
		p.muted, html.EscapeString(start), p.accentText, html.EscapeString(peak))
	return b.String()
}

// renderListHTML draws numbered or checked lines.
func renderListHTML(p palette, items []string, checks bool) string {
	var b strings.Builder
	b.WriteString(presentationTable + ` style="margin:0 0 24px"><tbody>`)
	for i, item := range items {
		mark, color := fmt.Sprint(i+1), p.accentText
		if checks {
			mark, color = "✓", p.ok
		}
		fmt.Fprintf(&b, `<tr><td style="width:26px;vertical-align:top;padding:0 0 8px;font-size:16px;line-height:24px;font-weight:800;color:%s">%s</td>`+
			`<td style="vertical-align:top;padding:0 0 8px;font-size:16px;line-height:24px;color:%s">%s</td></tr>`,
			color, mark, p.fg, html.EscapeString(item))
	}
	b.WriteString(`</tbody></table>`)
	return b.String()
}
