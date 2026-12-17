package activationreminder

import (
	"fmt"
	"strings"
)

// The activation reminder template is a native Go port of
// dimabot/src/utils/email/templates/activation-reminder.tsx and its shared
// email-layout.tsx. Copy, links, dark/light palettes, and HTML escaping match
// the baseline React Email output.

type emailLanguage string

const (
	languageEnglish emailLanguage = "en"
	languageSpanish emailLanguage = "es"
)

type emailTheme string

const (
	themeDark  emailTheme = "dark"
	themeLight emailTheme = "light"
)

type emailPalette struct {
	theme     emailTheme
	bg        string
	tile      string
	hero      string
	heroGlow  string
	raised    string
	line      string
	fg        string
	muted     string
	faint     string
	kicker    string
	accent    string
	accentTxt string
	accentSft string
	gold      string
	goldSoft  string
	goldLine  string
	ok        string
	okSoft    string
	live      string
}

var emailPalettes = map[emailTheme]emailPalette{
	themeDark: {
		theme:     themeDark,
		bg:        "#0f1115",
		tile:      "#171a21",
		hero:      "#1b1628",
		heroGlow:  "radial-gradient(120% 140% at 0% 0%, rgba(139,92,246,0.28) 0%, rgba(139,92,246,0) 55%), radial-gradient(90% 120% at 100% 0%, rgba(239,68,68,0.14) 0%, rgba(239,68,68,0) 50%)",
		raised:    "#1d2230",
		line:      "#262b37",
		fg:        "#f5f7fb",
		muted:     "#a7b0c2",
		faint:     "#7d8698",
		kicker:    "#c4b5fd",
		accent:    "#7c3aed",
		accentTxt: "#a78bfa",
		accentSft: "#241c3a",
		gold:      "#fbbf24",
		goldSoft:  "#2a2414",
		goldLine:  "#5c4a17",
		ok:        "#86efac",
		okSoft:    "#16281e",
		live:      "#ef4444",
	},
	themeLight: {
		theme:     themeLight,
		bg:        "#f4f5f8",
		tile:      "#ffffff",
		hero:      "#f6f1ff",
		heroGlow:  "radial-gradient(120% 140% at 0% 0%, rgba(124,58,237,0.14) 0%, rgba(124,58,237,0) 55%), radial-gradient(90% 120% at 100% 0%, rgba(239,68,68,0.08) 0%, rgba(239,68,68,0) 50%)",
		raised:    "#f4f5f8",
		line:      "#e5e7ee",
		fg:        "#14151a",
		muted:     "#596273",
		faint:     "#6b7383",
		kicker:    "#6d28d9",
		accent:    "#7c3aed",
		accentTxt: "#6d28d9",
		accentSft: "#f1eafe",
		gold:      "#92400e",
		goldSoft:  "#fdf6e7",
		goldLine:  "#ecd5a3",
		ok:        "#166534",
		okSoft:    "#ecf8f0",
		live:      "#ef4444",
	},
}

const (
	emailSiteURL      = "https://domdimabot.com"
	emailBrandURL     = emailSiteURL + "/assets/brand"
	emailDocsURL      = "https://docs.domdimabot.com"
	emailDiscordURL   = "https://discord.gg/HdubYrkPXt"
	emailFontFamily   = "'Plus Jakarta Sans', -apple-system, BlinkMacSystemFont, 'Segoe UI', Roboto, 'Helvetica Neue', Arial, sans-serif"
	emailPrimaryColor = "#7c3aed"
)

type activationTranslation struct {
	preview     string
	kicker      string
	title       func(string) string
	lead        string
	unlockLabel string
	unlocks     [3]string
	button      string
	fallback    string
	expired     string
	note        string
	subject     string
}

var activationTranslations = map[emailLanguage]activationTranslation{
	languageEnglish: {
		preview:     "Approve the bot on Twitch and it’s ready for your next stream.",
		kicker:      "One step left",
		title:       func(name string) string { return name + ", your bot isn’t in your chat yet" },
		lead:        "You signed up for DomDimaBot but haven’t approved its Twitch permissions. It takes under a minute, and the Free plan is enough to start.",
		unlockLabel: "What you get once it’s on",
		unlocks: [3]string{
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
	languageSpanish: {
		preview:     "Aprueba el bot en Twitch y estará listo para tu próximo stream.",
		kicker:      "Te falta un paso",
		title:       func(name string) string { return name + ", tu bot aún no está en tu chat" },
		lead:        "Te registraste en DomDimaBot pero no has aprobado sus permisos de Twitch. Toma menos de un minuto y el plan Gratis basta para empezar.",
		unlockLabel: "Lo que tendrás al encenderlo",
		unlocks: [3]string{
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

type footerCopy struct {
	tagline   string
	dashboard string
	help      string
	discord   string
	why       string
}

var emailFooterCopy = map[emailLanguage]footerCopy{
	languageEnglish: {
		tagline:   "Chat bot, alerts and stream tools for Twitch.",
		dashboard: "Dashboard",
		help:      "Help docs",
		discord:   "Discord",
		why:       "You received this email because you have a DomDimaBot account.",
	},
	languageSpanish: {
		tagline:   "Bot de chat, alertas y herramientas para tu stream en Twitch.",
		dashboard: "Panel",
		help:      "Ayuda",
		discord:   "Discord",
		why:       "Recibes este correo porque tienes una cuenta de DomDimaBot.",
	},
}

func resolveLanguage(language string) emailLanguage {
	if language == string(languageSpanish) {
		return languageSpanish
	}
	return languageEnglish
}

func getEmailPalette(theme emailTheme) emailPalette {
	if palette, ok := emailPalettes[theme]; ok {
		return palette
	}
	return emailPalettes[themeDark]
}

func docsURL(language emailLanguage, path string) string {
	prefix := ""
	if language == languageSpanish {
		prefix = "es/"
	}
	return emailDocsURL + "/" + prefix + path
}

func activationReminderSubject(language string) string {
	return activationTranslations[resolveLanguage(language)].subject
}

func renderActivationReminder(streamerName, activationLink, language, theme string) string {
	lang := resolveLanguage(language)
	copyText := activationTranslations[lang]
	paletteTheme := themeDark
	if theme == string(themeLight) {
		paletteTheme = themeLight
	}
	p := getEmailPalette(paletteTheme)
	footer := emailFooterCopy[lang]
	isDark := p.theme == themeDark
	colorScheme := "light"
	if isDark {
		colorScheme = "dark"
	}

	escapedLink := escapeHTML(activationLink)

	var out strings.Builder
	out.WriteString(`<!DOCTYPE html PUBLIC "-//W3C//DTD XHTML 1.0 Transitional//EN" "http://www.w3.org/TR/xhtml1/DTD/xhtml1-transitional.dtd">`)
	fmt.Fprintf(&out, `<html lang="%s" dir="ltr"><head><meta charset="utf-8"><meta name="color-scheme" content="%s"><meta name="supported-color-schemes" content="%s"><style>`, lang, colorScheme, colorScheme)
	out.WriteString(`@import url('https://fonts.googleapis.com/css2?family=Plus+Jakarta+Sans:wght@400;600;700;800&display=swap');`)
	out.WriteString(`@media only screen and (max-width: 520px) {.lf-shell { padding: 20px 12px 32px !important; }.lf-pad { padding-left: 22px !important; padding-right: 22px !important; }.lf-title { font-size: 25px !important; line-height: 32px !important; }.lf-btn { display: block !important; text-align: center !important; }.lf-stat { font-size: 20px !important; }.lf-tile { padding: 12px 10px !important; }}`)
	out.WriteString(`</style></head><body style="margin:0;padding:0;background-color:`)
	out.WriteString(p.bg)
	out.WriteString(`;font-family:`)
	out.WriteString(emailFontFamily)
	out.WriteString(`;-webkit-text-size-adjust:100%;">`)

	// Preview preheader (hidden by mail clients, skipped by plain-text render).
	fmt.Fprintf(&out, `<div data-skip-in-text="true" style="display:none;overflow:hidden;line-height:1px;opacity:0;max-height:0;max-width:0">%s</div>`, escapeHTML(copyText.preview))

	out.WriteString(`<table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0" style="background-color:`)
	out.WriteString(p.bg)
	out.WriteString(`;"><tbody><tr><td align="center"><table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0" style="max-width:600px;margin:0 auto;"><tbody><tr><td>`)

	// Shell.
	fmt.Fprintf(&out, `<table role="presentation" width="100%%" cellpadding="0" cellspacing="0" border="0"><tbody><tr><td class="lf-shell" style="padding:32px 16px 40px;">`)

	// Brand header.
	out.WriteString(`<table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0"><tbody><tr><td style="padding:0 4px 18px;">`)
	fmt.Fprintf(&out, `<a href="%s" style="text-decoration:none;color:%s;">`, emailSiteURL, p.fg)
	fmt.Fprintf(&out, `<img src="%s/mark-on-%s.png" width="30" height="32" alt="" style="display:inline-block;vertical-align:middle;border:0;"/><img src="%s/wordmark-on-%s.png" width="94" height="28" alt="DomDimaBot" style="display:inline-block;vertical-align:middle;margin-left:8px;border:0;color:%s;font-weight:700;"/>`, emailBrandURL, colorScheme, emailBrandURL, colorScheme, p.fg)
	out.WriteString(`</a></td></tr></tbody></table>`)

	// Card.
	out.WriteString(`<table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0" style="background-color:`)
	out.WriteString(p.tile)
	out.WriteString(`;border:1px solid `)
	out.WriteString(p.line)
	if isDark {
		out.WriteString(`;border-radius:20px;box-shadow:0 18px 40px rgba(0,0,0,0.35);overflow:hidden;">`)
	} else {
		out.WriteString(`;border-radius:20px;box-shadow:0 10px 30px rgba(15,17,21,0.06);overflow:hidden;">`)
	}
	out.WriteString(`<tbody>`)

	// Hero.
	out.WriteString(`<tr><td class="lf-pad" style="background-color:`)
	out.WriteString(p.hero)
	out.WriteString(`;background-image:`)
	out.WriteString(p.heroGlow)
	out.WriteString(`;border-radius:19px 19px 0 0;border-bottom:1px solid `)
	out.WriteString(p.line)
	out.WriteString(`;padding:30px 36px 28px;">`)
	// Kicker.
	fmt.Fprintf(&out, `<p style="margin:0 0 10px;font-size:12px;line-height:16px;font-weight:700;letter-spacing:0.08em;text-transform:uppercase;color:%s;"><span style="color:%s;font-size:14px;">●</span>&nbsp; %s</p>`, p.kicker, p.live, escapeHTML(copyText.kicker))
	// Title.
	fmt.Fprintf(&out, `<p class="lf-title" style="margin:0;font-size:28px;line-height:36px;font-weight:800;letter-spacing:-0.01em;color:%s;">%s</p>`, p.fg, escapeHTML(copyText.title(streamerName)))
	// Lead.
	fmt.Fprintf(&out, `<p style="margin:12px 0 0;font-size:16px;line-height:25px;color:%s;">%s</p>`, p.muted, escapeHTML(copyText.lead))
	out.WriteString(`</td></tr>`)

	// Body.
	out.WriteString(`<tr><td class="lf-pad" style="padding:28px 36px 32px;">`)

	// Primary button.
	out.WriteString(`<table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0"><tbody><tr><td style="padding:8px 0 4px;">`)
	fmt.Fprintf(&out, `<a href="%s" class="lf-btn" target="_blank" style="background-color:%s;color:#ffffff;border-radius:12px;padding:15px 26px;font-size:16px;line-height:20px;font-weight:700;text-decoration:none;font-family:%s;display:inline-block;">%s&nbsp;&nbsp;→</a>`, escapedLink, emailPrimaryColor, emailFontFamily, escapeHTML(copyText.button))
	out.WriteString(`</td></tr></tbody></table>`)

	// Unlock list.
	out.WriteString(`<table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0"><tbody><tr><td style="padding-top:26px;">`)
	fmt.Fprintf(&out, `<p style="margin:0 0 10px;font-size:12px;line-height:16px;font-weight:700;letter-spacing:0.08em;text-transform:uppercase;color:%s;">%s</p>`, p.faint, escapeHTML(copyText.unlockLabel))
	for _, item := range copyText.unlocks {
		out.WriteString(`<table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0" style="margin-bottom:8px;"><tbody><tr>`)
		fmt.Fprintf(&out, `<td width="26" valign="top" style="width:26px;vertical-align:top;"><p style="margin:0;font-size:15px;line-height:22px;font-weight:800;color:%s;">✓</p></td>`, p.ok)
		fmt.Fprintf(&out, `<td valign="top" style="vertical-align:top;"><p style="margin:0;font-size:15px;line-height:22px;color:%s;">%s</p></td>`, p.fg, escapeHTML(item))
		out.WriteString(`</tr></tbody></table>`)
	}
	out.WriteString(`</td></tr></tbody></table>`)

	// Expired-link and raw fallback section.
	fmt.Fprintf(&out, `<table role="presentation" width="100%%" cellpadding="0" cellspacing="0" border="0"><tbody><tr><td style="border-top:1px solid %s;padding-top:6px;">`, p.line)
	fmt.Fprintf(&out, `<p style="margin:14px 0 0;font-size:13px;line-height:20px;color:%s;">%s</p>`, p.muted, escapeHTML(copyText.expired))
	fmt.Fprintf(&out, `<p style="margin:14px 0 0;font-size:12px;line-height:18px;color:%s;word-break:break-all;">%s <a href="%s" style="color:%s;text-decoration:underline;">%s</a></p>`, p.faint, escapeHTML(copyText.fallback), escapedLink, p.accentTxt, escapedLink)
	out.WriteString(`</td></tr></tbody></table>`)

	out.WriteString(`</td></tr></tbody></table>`) // end card

	// Note under card.
	fmt.Fprintf(&out, `<p style="margin:20px 8px 0;font-size:13px;line-height:20px;color:%s;text-align:center;">%s</p>`, p.faint, escapeHTML(copyText.note))

	// Footer.
	out.WriteString(`<table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0"><tbody><tr><td style="padding:22px 8px 0;text-align:center;">`)
	fmt.Fprintf(&out, `<p style="margin:0 0 6px;font-size:13px;line-height:20px;color:%s;"><strong style="color:%s;">DomDimaBot</strong> · %s</p>`, p.muted, p.fg, escapeHTML(footer.tagline))
	footerLinkStyle := fmt.Sprintf("color:%s;text-decoration:underline;", p.muted)
	fmt.Fprintf(&out, `<p style="margin:0 0 10px;font-size:13px;line-height:20px;color:%s;"><a href="%s" style="%s">%s</a>&nbsp;&nbsp;·&nbsp;&nbsp;<a href="%s" style="%s">%s</a>&nbsp;&nbsp;·&nbsp;&nbsp;<a href="%s" style="%s">%s</a></p>`, p.muted, emailSiteURL, footerLinkStyle, escapeHTML(footer.dashboard), docsURL(lang, ""), footerLinkStyle, escapeHTML(footer.help), emailDiscordURL, footerLinkStyle, escapeHTML(footer.discord))
	fmt.Fprintf(&out, `<p style="margin:0;font-size:12px;line-height:18px;color:%s;">%s</p>`, p.faint, escapeHTML(footer.why))
	out.WriteString(`</td></tr></tbody></table>`)

	out.WriteString(`</td></tr></tbody></table>`)
	out.WriteString(`</td></tr></tbody></table>`)
	out.WriteString(`</td></tr></tbody></table>`)
	out.WriteString(`</body></html>`)
	return out.String()
}

func escapeHTML(value string) string {
	if !strings.ContainsAny(value, `&<>"'`) {
		return value
	}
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
