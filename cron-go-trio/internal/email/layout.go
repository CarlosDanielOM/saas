package email

import (
	"fmt"
	"html"
	"strings"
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

type palette struct {
	theme      string
	bg         string
	tile       string
	hero       string
	heroGlow   string
	raised     string
	line       string
	fg         string
	muted      string
	faint      string
	kicker     string
	accent     string
	accentText string
	accentSoft string
	gold       string
	goldSoft   string
	goldLine   string
	ok         string
	okSoft     string
	live       string
}

var darkPalette = palette{
	theme:      "dark",
	bg:         "#0f1115",
	tile:       "#171a21",
	hero:       "#1b1628",
	heroGlow:   "radial-gradient(120% 140% at 0% 0%, rgba(139,92,246,0.28) 0%, rgba(139,92,246,0) 55%), radial-gradient(90% 120% at 100% 0%, rgba(239,68,68,0.14) 0%, rgba(239,68,68,0) 50%)",
	raised:     "#1d2230",
	line:       "#262b37",
	fg:         "#f5f7fb",
	muted:      "#a7b0c2",
	faint:      "#7d8698",
	kicker:     "#c4b5fd",
	accent:     "#7c3aed",
	accentText: "#a78bfa",
	accentSoft: "#241c3a",
	gold:       "#fbbf24",
	goldSoft:   "#2a2414",
	goldLine:   "#5c4a17",
	ok:         "#86efac",
	okSoft:     "#16281e",
	live:       "#ef4444",
}

var lightPalette = palette{
	theme:      "light",
	bg:         "#f4f5f8",
	tile:       "#ffffff",
	hero:       "#f6f1ff",
	heroGlow:   "radial-gradient(120% 140% at 0% 0%, rgba(124,58,237,0.14) 0%, rgba(124,58,237,0) 55%), radial-gradient(90% 120% at 100% 0%, rgba(239,68,68,0.08) 0%, rgba(239,68,68,0) 50%)",
	raised:     "#f4f5f8",
	line:       "#e5e7ee",
	fg:         "#14151a",
	muted:      "#596273",
	faint:      "#6b7383",
	kicker:     "#6d28d9",
	accent:     "#7c3aed",
	accentText: "#6d28d9",
	accentSoft: "#f1eafe",
	gold:       "#92400e",
	goldSoft:   "#fdf6e7",
	goldLine:   "#ecd5a3",
	ok:         "#166534",
	okSoft:     "#ecf8f0",
	live:       "#ef4444",
}

func resolvePalette(theme string) palette {
	if theme == "light" {
		return lightPalette
	}
	return darkPalette
}

type footerCopy struct {
	tagline   string
	dashboard string
	help      string
	discord   string
	why       string
}

var footerByLang = map[string]footerCopy{
	"en": {
		tagline:   "Chat bot, alerts and stream tools for Twitch.",
		dashboard: "Dashboard",
		help:      "Help docs",
		discord:   "Discord",
		why:       "You received this email because you have a DomDimaBot account.",
	},
	"es": {
		tagline:   "Bot de chat, alertas y herramientas para tu stream en Twitch.",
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

type layoutSpec struct {
	preview       string
	language      string
	palette       palette
	kicker        string
	kickerTone    string // "accent", "live", "ok", "gold"
	title         string
	lead          string
	heroExtraHTML string
	bodyHTML      string
	note          string
	dashboardLink string
}

func renderLayoutHTML(spec layoutSpec) string {
	lang := ResolveLanguage(spec.language)
	p := spec.palette
	f := footerByLang[lang]
	isDark := p.theme == "dark"
	modeName := "light"
	shadow := "0 10px 30px rgba(15,17,21,0.06)"
	if isDark {
		modeName = "dark"
		shadow = "0 18px 40px rgba(0,0,0,0.35)"
	}

	dotColor := p.accentText
	switch spec.kickerTone {
	case "live":
		dotColor = p.live
	case "ok":
		dotColor = p.ok
	case "gold":
		dotColor = p.gold
	}

	dashLink := spec.dashboardLink
	if dashLink == "" {
		dashLink = siteURL
	}

	var b strings.Builder
	b.Grow(4096)

	b.WriteString(`<!DOCTYPE html PUBLIC "-//W3C//DTD XHTML 1.0 Transitional//EN" "http://www.w3.org/TR/xhtml1/DTD/xhtml1-transitional.dtd">`)
	fmt.Fprintf(&b, `<html dir="ltr" lang="%s">`, html.EscapeString(lang))
	b.WriteString(`<head>`)
	b.WriteString(`<meta content="text/html; charset=UTF-8" http-equiv="Content-Type"/>`)
	fmt.Fprintf(&b, `<meta name="color-scheme" content="%s"/>`, modeName)
	fmt.Fprintf(&b, `<meta name="supported-color-schemes" content="%s"/>`, modeName)
	b.WriteString(`<style>
@import url('https://fonts.googleapis.com/css2?family=Plus+Jakarta+Sans:wght@400;600;700;800&display=swap');
@media only screen and (max-width: 520px) {
  .lf-shell { padding: 20px 12px 32px !important; }
  .lf-pad { padding-left: 22px !important; padding-right: 22px !important; }
  .lf-title { font-size: 25px !important; line-height: 32px !important; }
  .lf-btn { display: block !important; text-align: center !important; }
  .lf-stat { font-size: 20px !important; }
  .lf-tile { padding: 12px 10px !important; }
}
</style>`)
	b.WriteString(`</head>`)

	// Preheader preview text (hidden in mail clients).
	fmt.Fprintf(&b, `<div style="display:none;overflow:hidden;line-height:1px;opacity:0;max-height:0;max-width:0">%s</div>`,
		html.EscapeString(spec.preview))

	fmt.Fprintf(&b, `<body style="margin:0;padding:0;background-color:%s;font-family:%s;-webkit-text-size-adjust:100%%">`,
		p.bg, fontStack)
	b.WriteString(`<table align="center" width="100%" border="0" cellpadding="0" cellspacing="0" role="presentation" style="width:100%;max-width:600px;margin:0 auto">`)
	b.WriteString(`<tbody><tr><td class="lf-shell" style="padding:32px 16px 40px">`)

	// Brand header
	b.WriteString(`<table align="center" width="100%" border="0" cellpadding="0" cellspacing="0" role="presentation" style="padding:0 4px 18px"><tbody><tr><td>`)
	fmt.Fprintf(&b, `<a href="%s" style="text-decoration:none" target="_blank">`, html.EscapeString(siteURL))
	fmt.Fprintf(&b, `<img src="%s/mark-on-%s.png" width="30" height="32" alt="" style="display:inline-block;vertical-align:middle;border:0"/>`,
		brandURL, modeName)
	fmt.Fprintf(&b, `<img src="%s/wordmark-on-%s.png" width="94" height="28" alt="DomDimaBot" style="display:inline-block;vertical-align:middle;margin-left:8px;border:0;color:%s;font-weight:700"/>`,
		brandURL, modeName, p.fg)
	b.WriteString(`</a></td></tr></tbody></table>`)

	// Card container
	fmt.Fprintf(&b, `<table align="center" width="100%%" border="0" cellpadding="0" cellspacing="0" role="presentation" style="background-color:%s;border:1px solid %s;border-radius:20px;box-shadow:%s">`,
		p.tile, p.line, shadow)
	b.WriteString(`<tbody>`)

	// Hero section
	fmt.Fprintf(&b, `<tr><td class="lf-pad" style="background-color:%s;background-image:%s;border-radius:19px 19px 0 0;border-bottom:1px solid %s;padding:30px 36px 28px">`,
		p.hero, p.heroGlow, p.line)
	fmt.Fprintf(&b, `<p style="margin:0 0 10px;font-size:12px;line-height:16px;font-weight:700;letter-spacing:0.08em;text-transform:uppercase;color:%s"><span style="color:%s;font-size:14px">●</span>&nbsp; %s</p>`,
		p.kicker, dotColor, html.EscapeString(spec.kicker))
	fmt.Fprintf(&b, `<p class="lf-title" style="margin:0;font-size:28px;line-height:36px;font-weight:800;letter-spacing:-0.01em;color:%s">%s</p>`,
		p.fg, html.EscapeString(spec.title))
	if spec.lead != "" {
		fmt.Fprintf(&b, `<p style="margin:12px 0 0;font-size:16px;line-height:25px;color:%s">%s</p>`,
			p.muted, html.EscapeString(spec.lead))
	}
	if spec.heroExtraHTML != "" {
		b.WriteString(spec.heroExtraHTML)
	}
	b.WriteString(`</td></tr>`)

	// Card body
	b.WriteString(`<tr><td class="lf-pad" style="padding:28px 36px 32px">`)
	b.WriteString(spec.bodyHTML)
	b.WriteString(`</td></tr></tbody></table>`)

	// Optional note under card
	if spec.note != "" {
		fmt.Fprintf(&b, `<p style="margin:20px 8px 0;font-size:13px;line-height:20px;color:%s;text-align:center">%s</p>`,
			p.faint, html.EscapeString(spec.note))
	}

	// Footer
	fmt.Fprintf(&b, `<table align="center" width="100%%" border="0" cellpadding="0" cellspacing="0" role="presentation" style="margin:24px 0 0;padding:18px 8px 0;border-top:1px solid %s;text-align:center"><tbody><tr><td>`,
		p.line)
	fmt.Fprintf(&b, `<p style="margin:0 0 10px;font-size:13px;line-height:19px;color:%s">%s</p>`,
		p.faint, html.EscapeString(f.tagline))
	fmt.Fprintf(&b, `<p style="margin:0 0 10px;font-size:13px;line-height:19px;color:%s">`, p.muted)
	fmt.Fprintf(&b, `<a href="%s" style="color:%s;text-decoration:underline" target="_blank">%s</a>`,
		html.EscapeString(dashLink), p.muted, html.EscapeString(f.dashboard))
	b.WriteString(`&nbsp;&nbsp;·&nbsp;&nbsp;`)
	fmt.Fprintf(&b, `<a href="%s" style="color:%s;text-decoration:underline" target="_blank">%s</a>`,
		html.EscapeString(localizedDocsURL(lang, "")), p.muted, html.EscapeString(f.help))
	b.WriteString(`&nbsp;&nbsp;·&nbsp;&nbsp;`)
	fmt.Fprintf(&b, `<a href="%s" style="color:%s;text-decoration:underline" target="_blank">%s</a>`,
		html.EscapeString(discordURL), p.muted, html.EscapeString(f.discord))
	b.WriteString(`</p>`)
	fmt.Fprintf(&b, `<p style="margin:0;font-size:12px;line-height:18px;color:%s">%s</p>`,
		p.faint, html.EscapeString(f.why))
	b.WriteString(`</td></tr></tbody></table>`)

	b.WriteString(`</td></tr></tbody></table></body></html>`)
	return b.String()
}

func renderFooterText(lang, dashboardLink string) string {
	f := footerByLang[ResolveLanguage(lang)]
	if dashboardLink == "" {
		dashboardLink = siteURL
	}
	var b strings.Builder
	b.WriteString("---\n")
	b.WriteString("DomDimaBot — " + f.tagline + "\n")
	fmt.Fprintf(&b, "%s: %s\n", f.dashboard, dashboardLink)
	fmt.Fprintf(&b, "%s: %s\n", f.help, localizedDocsURL(lang, ""))
	fmt.Fprintf(&b, "%s: %s\n", f.discord, discordURL)
	b.WriteString(f.why)
	return b.String()
}

func renderPrimaryButtonHTML(href, label string) string {
	return fmt.Sprintf(
		`<table width="100%%" border="0" cellpadding="0" cellspacing="0" role="presentation" style="padding:8px 0 4px"><tbody><tr><td>`+
			`<a href="%s" class="lf-btn" target="_blank" style="display:inline-block;background-color:#7c3aed;color:#ffffff;border-radius:12px;padding:15px 26px;font-size:16px;line-height:20px;font-weight:700;text-decoration:none;font-family:%s">%s&nbsp;&nbsp;→</a>`+
			`</td></tr></tbody></table>`,
		html.EscapeString(href), fontStack, html.EscapeString(label),
	)
}

func renderSectionLabelHTML(p palette, label string) string {
	return fmt.Sprintf(
		`<p style="margin:0 0 10px;font-size:12px;line-height:16px;font-weight:700;letter-spacing:0.08em;text-transform:uppercase;color:%s">%s</p>`,
		p.faint, html.EscapeString(label),
	)
}

func renderParagraphHTML(p palette, text, extraStyle string) string {
	style := fmt.Sprintf("margin:0 0 16px;font-size:16px;line-height:25px;color:%s", p.muted)
	if extraStyle != "" {
		style += ";" + extraStyle
	}
	return fmt.Sprintf(`<p style="%s">%s</p>`, style, html.EscapeString(text))
}

func renderLinkFallbackHTML(p palette, href, label string) string {
	escapedHref := html.EscapeString(href)
	return fmt.Sprintf(
		`<p style="margin:14px 0 0;font-size:12px;line-height:18px;color:%s;word-break:break-all">%s <a href="%s" style="color:%s;text-decoration:underline" target="_blank">%s</a></p>`,
		p.faint, html.EscapeString(label), escapedHref, p.accentText, escapedHref,
	)
}

func renderCalloutHTML(p palette, tone, innerHTML string) string {
	bg, border := p.accentSoft, p.line
	switch tone {
	case "gold":
		bg, border = p.goldSoft, p.goldLine
	case "ok":
		bg, border = p.okSoft, p.line
	}
	return fmt.Sprintf(
		`<table width="100%%" border="0" cellpadding="0" cellspacing="0" role="presentation" style="background-color:%s;border:1px solid %s;border-radius:14px;padding:16px 18px;margin:0 0 22px"><tbody><tr><td>%s</td></tr></tbody></table>`,
		bg, border, innerHTML,
	)
}
