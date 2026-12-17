package clips

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"dimacron/internal/doc"
	"dimacron/internal/platform"
)

// RenderClipEmailInput carries the dynamic values for the finished email.
type RenderClipEmailInput struct {
	To            string
	Subject       string
	StreamerName  string
	ApprovedCount float64
	DashboardURL  string
	Language      string
}

// NotificationService ports sendClipCompletionNotification over injected
// rendering, provider delivery, persistence and clock boundaries.
type NotificationService struct {
	Render           func(ctx context.Context, input RenderClipEmailInput) (*NotificationPayload, error)
	Send             func(ctx context.Context, payload *NotificationPayload, idempotencyKey string) (SendResult, error)
	Save             func(ctx context.Context, rec *Recommendation) error
	Clock            platform.Clock
	RetryDelay       time.Duration
	DashboardBaseURL string
}

// VodClipAnalysisFinishedSubject ports getVodClipAnalysisFinishedSubject.
func VodClipAnalysisFinishedSubject(language string) string {
	if resolveEmailLanguage(language) == "es" {
		return "Tus momentos para clip del VOD están listos"
	}
	return "Your VOD clip moments are ready to review"
}

func resolveEmailLanguage(language string) string {
	if language == "es" {
		return "es"
	}
	return "en"
}

// SendClipCompletionNotification ports sendClipCompletionNotification.
func (s *NotificationService) SendClipCompletionNotification(
	ctx context.Context,
	rec *Recommendation,
	user *User,
	channelID string,
	channel string,
) error {
	if rec == nil {
		return errors.New("clip recommendation notification requires a recommendation")
	}
	if rec.NotificationStatus == "sent" {
		return nil
	}
	ctx = ensureContext(ctx)
	attemptedAt := ClockNow(s.Clock)

	if rec.NotificationPayload == nil {
		var account *UserAccount
		if user != nil {
			for index := range user.Accounts {
				item := &user.Accounts[index]
				if item.Type == "twitch" && item.ID == channelID {
					account = item
					break
				}
			}
		}
		accountEmail := ""
		if account != nil {
			accountEmail = account.Email
		}
		email := accountEmail
		if email == "" && user != nil {
			email = user.Email
		}
		if email == "" {
			rec.NotificationStatus = "not_required"
			rec.NotificationLastAttempt = TimePointer(attemptedAt)
			rec.NotificationError = ""
			rec.NotificationNextRetryAt = nil
			rec.NotifiedAt = nil
			return s.Save(ctx, rec)
		}
		language := "en"
		if user != nil && user.Language != "" {
			language = user.Language
		}
		streamerName := channel
		if streamerName == "" && account != nil {
			streamerName = account.Name
		}
		if streamerName == "" && user != nil {
			streamerName = user.Name
		}
		if streamerName == "" {
			streamerName = "streamer"
		}
		dashboardChannel := channel
		if dashboardChannel == "" {
			dashboardChannel = channelID
		}
		dashboardBase := s.DashboardBaseURL
		if dashboardBase == "" {
			dashboardBase = "https://domdimabot.com"
		}
		dashboardURL := dashboardBase + "/" + encodeURIComponentJS(dashboardChannel) + "/modules/clip-recommendations"
		subject := VodClipAnalysisFinishedSubject(language)
		if s.Render == nil {
			return errors.New("clip notification renderer is not configured")
		}
		payload, err := s.Render(ctx, RenderClipEmailInput{
			To:            email,
			Subject:       subject,
			StreamerName:  streamerName,
			ApprovedCount: rec.ApprovedCount,
			DashboardURL:  dashboardURL,
			Language:      language,
		})
		if err != nil {
			return err
		}
		rec.NotificationPayload = payload
	}

	// Persist the actual rendered body before sending; retries never render again.
	rec.NotificationLastAttempt = TimePointer(attemptedAt)
	rec.NotificationStatus = "pending"
	if s.Save == nil {
		return errors.New("clip notification storage is not configured")
	}
	if err := s.Save(ctx, rec); err != nil {
		return err
	}

	if s.Send == nil {
		return errors.New("clip notification sender is not configured")
	}
	idempotencyID := rec.QueueJobID
	if idempotencyID == "" {
		idempotencyID = rec.ID
	}
	result, err := s.Send(ctx, rec.NotificationPayload, "clip-recommendation-complete:"+idempotencyID)
	if err != nil {
		return err
	}
	if result.Error {
		retryDelay := s.RetryDelay
		if retryDelay <= 0 {
			retryDelay = time.Hour
		}
		rec.NotificationStatus = "failed"
		rec.NotificationError = doc.LimitRunes(result.Message, ClipNotificationErrorRunes)
		nextRetry := attemptedAt.Add(retryDelay)
		rec.NotificationNextRetryAt = &nextRetry
	} else {
		notifiedAt := ClockNow(s.Clock)
		rec.NotificationStatus = "sent"
		rec.NotifiedAt = &notifiedAt
		rec.NotificationError = ""
		rec.NotificationNextRetryAt = nil
	}
	if err := s.Save(ctx, rec); err != nil {
		return err
	}
	return nil
}

func encodeURIComponentJS(value string) string {
	var out strings.Builder
	for index := 0; index < len(value); index++ {
		ch := value[index]
		if (ch >= 'A' && ch <= 'Z') || (ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9') ||
			ch == '-' || ch == '_' || ch == '.' || ch == '!' || ch == '~' || ch == '*' || ch == '\'' ||
			ch == '(' || ch == ')' {
			out.WriteByte(ch)
		} else {
			fmt.Fprintf(&out, "%%%02X", ch)
		}
	}
	return out.String()
}

func escapeHTMLEmail(value string) string {
	if !strings.ContainsAny(value, `&<>"'`) {
		return value
	}
	var out strings.Builder
	out.Grow(len(value) + 16)
	for index := 0; index < len(value); index++ {
		switch value[index] {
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
			out.WriteByte(value[index])
		}
	}
	return out.String()
}

// RenderClipEmailPayload renders the native Go port of
// vod-clip-analysis-finished.tsx and email-layout.tsx (dark palette).
func RenderClipEmailPayload(input RenderClipEmailInput, from string) *NotificationPayload {
	if from == "" {
		from = "DomDimaBot <noreply@notifications.domdimabot.com>"
	}
	subject := input.Subject
	if subject == "" {
		subject = VodClipAnalysisFinishedSubject(input.Language)
	}
	language := resolveEmailLanguage(input.Language)
	type translation struct {
		preview    func(float64) string
		kicker     string
		title      func(string) string
		countLabel func(float64) string
		body       string
		temporary  string
		cta        string
		tagline    string
		dashboard  string
		help       string
		why        string
	}
	translations := map[string]translation{
		"en": {
			preview: func(count float64) string {
				suffix := "s"
				if count == 1 {
					suffix = ""
				}
				return "We found " + FormatJSNumber(count) + " likely clip moment" + suffix + " in your latest VOD."
			},
			kicker: "VOD analysis finished",
			title:  func(name string) string { return name + ", your clip picks are ready" },
			countLabel: func(count float64) string {
				suffix := "s"
				if count == 1 {
					suffix = ""
				}
				return "likely clip moment" + suffix + " in your latest VOD"
			},
			body:      "Watch each preview, keep the ones you like and skip the rest.",
			temporary: "Previews are temporary. Confirm the moments you want to keep from your dashboard.",
			cta:       "Review clip moments",
			tagline:   "Chat bot, alerts and stream tools for Twitch.",
			dashboard: "Dashboard",
			help:      "Help docs",
			why:       "You received this email because you have a DomDimaBot account.",
		},
		"es": {
			preview: func(count float64) string {
				suffix := "s"
				moment := "s"
				if count == 1 {
					suffix = ""
					moment = ""
				}
				return "Encontramos " + FormatJSNumber(count) + " posible" + suffix + " momento" + moment + " para clip en tu último VOD."
			},
			kicker: "Análisis del VOD terminado",
			title:  func(name string) string { return name + ", tus clips sugeridos están listos" },
			countLabel: func(count float64) string {
				suffix := "s"
				if count == 1 {
					suffix = ""
				}
				return "posible" + suffix + " momento" + suffix + " para clip en tu último VOD"
			},
			body:      "Mira cada preview, guarda los que te gusten y descarta el resto.",
			temporary: "Los previews son temporales. Confirma los momentos que quieras guardar desde tu panel.",
			cta:       "Revisar momentos",
			tagline:   "Bot de chat, alertas y herramientas para tu stream en Twitch.",
			dashboard: "Panel",
			help:      "Ayuda",
			why:       "Recibes este correo porque tienes una cuenta de DomDimaBot.",
		},
	}
	t := translations[language]
	countNumber := JSOrNumber(input.ApprovedCount, 0)
	if math.IsNaN(countNumber) || math.IsInf(countNumber, 0) {
		countNumber = 0
	}
	if countNumber < 0 {
		countNumber = 0
	}
	countText := FormatJSNumber(countNumber)

	const (
		siteURL    = "https://domdimabot.com"
		brandURL   = "https://domdimabot.com/assets/brand"
		docsURL    = "https://docs.domdimabot.com"
		discordURL = "https://discord.gg/HdubYrkPXt"
		fontFamily = "'Plus Jakarta Sans', -apple-system, BlinkMacSystemFont, 'Segoe UI', Roboto, 'Helvetica Neue', Arial, sans-serif"
		heroGlow   = "radial-gradient(120% 140% at 0% 0%, rgba(139,92,246,0.28) 0%, rgba(139,92,246,0) 55%), radial-gradient(90% 120% at 100% 0%, rgba(239,68,68,0.14) 0%, rgba(239,68,68,0) 50%)"
	)
	docPath := ""
	if language == "es" {
		docPath = "es/"
	}
	docsURLFull := docsURL + "/" + docPath
	titleText := escapeHTMLEmail(t.title(input.StreamerName))
	dashboardEscaped := escapeHTMLEmail(input.DashboardURL)
	previewText := escapeHTMLEmail(t.preview(countNumber))
	kickerText := escapeHTMLEmail(t.kicker)
	countLabel := escapeHTMLEmail(t.countLabel(countNumber))
	bodyText := escapeHTMLEmail(t.body)
	temporaryText := escapeHTMLEmail(t.temporary)
	ctaText := escapeHTMLEmail(t.cta)
	footerTagline := escapeHTMLEmail(t.tagline)
	footerDashboard := escapeHTMLEmail(t.dashboard)
	footerHelp := escapeHTMLEmail(t.help)
	footerWhy := escapeHTMLEmail(t.why)

	var out strings.Builder
	out.WriteString(`<!DOCTYPE html PUBLIC "-//W3C//DTD XHTML 1.0 Transitional//EN" "http://www.w3.org/TR/xhtml1/DTD/xhtml1-transitional.dtd">`)
	fmt.Fprintf(&out, `<html lang="%s" dir="ltr"><head><meta charset="utf-8"><meta name="color-scheme" content="dark"><meta name="supported-color-schemes" content="dark"><style>`, language)
	out.WriteString(`@import url('https://fonts.googleapis.com/css2?family=Plus+Jakarta+Sans:wght@400;600;700;800&display=swap');`)
	out.WriteString(`@media only screen and (max-width: 520px) {.lf-shell { padding: 20px 12px 32px !important; }.lf-pad { padding-left: 22px !important; padding-right: 22px !important; }.lf-title { font-size: 25px !important; line-height: 32px !important; }.lf-btn { display: block !important; text-align: center !important; }.lf-stat { font-size: 20px !important; }.lf-tile { padding: 12px 10px !important; }}`)
	out.WriteString(`</style></head><body style="margin:0;padding:0;background-color:#0f1115;font-family:`)
	out.WriteString(fontFamily)
	out.WriteString(`;-webkit-text-size-adjust:100%;">`)
	fmt.Fprintf(&out, `<div data-skip-in-text="true" style="display:none;overflow:hidden;line-height:1px;opacity:0;max-height:0;max-width:0">%s</div>`, previewText)
	out.WriteString(`<table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0" style="background-color:#0f1115;"><tbody><tr><td align="center"><table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0" style="max-width:600px;margin:0 auto;"><tbody><tr><td>`)
	out.WriteString(`<table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0"><tbody><tr><td class="lf-shell" style="padding:32px 16px 40px;">`)
	out.WriteString(`<table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0"><tbody><tr><td style="padding:0 4px 18px;">`)
	fmt.Fprintf(&out, `<a href="%s" style="text-decoration:none;color:#f5f7fb;">`, siteURL)
	fmt.Fprintf(&out, `<img src="%s/mark-on-dark.png" width="30" height="32" alt="" style="display:inline-block;vertical-align:middle;border:0;"/><img src="%s/wordmark-on-dark.png" width="94" height="28" alt="DomDimaBot" style="display:inline-block;vertical-align:middle;margin-left:8px;border:0;color:#f5f7fb;font-weight:700;"/>`, brandURL, brandURL)
	out.WriteString(`</a></td></tr></tbody></table>`)
	out.WriteString(`<table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0" style="background-color:#171a21;border:1px solid #262b37;border-radius:20px;box-shadow:0 18px 40px rgba(0,0,0,0.35);overflow:hidden;"><tbody>`)
	out.WriteString(`<tr><td class="lf-pad" style="background-color:#1b1628;background-image:`)
	out.WriteString(heroGlow)
	out.WriteString(`;border-radius:19px 19px 0 0;border-bottom:1px solid #262b37;padding:30px 36px 28px;">`)
	fmt.Fprintf(&out, `<p style="margin:0 0 10px;font-size:12px;line-height:16px;font-weight:700;letter-spacing:0.08em;text-transform:uppercase;color:#c4b5fd;"><span style="color:#fbbf24;font-size:14px;">●</span>&nbsp; %s</p>`, kickerText)
	fmt.Fprintf(&out, `<p class="lf-title" style="margin:0;font-size:28px;line-height:36px;font-weight:800;letter-spacing:-0.01em;color:#f5f7fb;">%s</p>`, titleText)
	out.WriteString(`</td></tr>`)
	out.WriteString(`<tr><td class="lf-pad" style="padding:28px 36px 32px;">`)
	out.WriteString(`<table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0" style="background-color:#1d2230;border:1px solid #262b37;border-radius:16px;margin:0 0 18px;"><tbody><tr>`)
	fmt.Fprintf(&out, `<td width="1" style="width:1%%;white-space:nowrap;padding-right:18px;vertical-align:middle;"><p style="margin:0;font-size:52px;line-height:56px;font-weight:800;color:#fbbf24;letter-spacing:-0.02em;">%s</p></td>`, countText)
	fmt.Fprintf(&out, `<td style="vertical-align:middle;"><p style="margin:0;font-size:16px;line-height:23px;font-weight:700;color:#f5f7fb;">%s</p></td>`, countLabel)
	out.WriteString(`</tr></tbody></table>`)
	fmt.Fprintf(&out, `<p style="margin:0 0 16px;font-size:16px;line-height:25px;color:#a7b0c2;">%s</p>`, bodyText)
	out.WriteString(`<table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0" style="background-color:#2a2414;border:1px solid #5c4a17;border-radius:14px;padding:16px 18px;margin:0 0 22px;"><tbody><tr><td>`)
	fmt.Fprintf(&out, `<p style="margin:0;font-size:14px;line-height:21px;color:#a7b0c2;"><span style="color:#fbbf24;font-weight:800;">⏱&nbsp; </span>%s</p>`, temporaryText)
	out.WriteString(`</td></tr></tbody></table>`)
	out.WriteString(`<table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0"><tbody><tr><td style="padding:8px 0 4px;">`)
	fmt.Fprintf(&out, `<a href="%s" class="lf-btn" target="_blank" style="background-color:#7c3aed;color:#ffffff;border-radius:12px;padding:15px 26px;font-size:16px;line-height:20px;font-weight:700;text-decoration:none;font-family:%s;display:inline-block;">%s&nbsp;&nbsp;→</a>`, dashboardEscaped, fontFamily, ctaText)
	out.WriteString(`</td></tr></tbody></table>`)
	out.WriteString(`</td></tr></tbody></table>`)
	out.WriteString(`<table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0"><tbody><tr><td style="padding:22px 8px 0;text-align:center;">`)
	fmt.Fprintf(&out, `<p style="margin:0 0 6px;font-size:13px;line-height:20px;color:#a7b0c2;"><strong style="color:#f5f7fb;">DomDimaBot</strong> · %s</p>`, footerTagline)
	fmt.Fprintf(&out, `<p style="margin:0 0 10px;font-size:13px;line-height:20px;color:#a7b0c2;"><a href="%s" style="color:#a7b0c2;text-decoration:underline;">%s</a>&nbsp;&nbsp;·&nbsp;&nbsp;<a href="%s" style="color:#a7b0c2;text-decoration:underline;">%s</a>&nbsp;&nbsp;·&nbsp;&nbsp;<a href="%s" style="color:#a7b0c2;text-decoration:underline;">%s</a></p>`, siteURL, footerDashboard, docsURLFull, footerHelp, discordURL, "Discord")
	fmt.Fprintf(&out, `<p style="margin:0;font-size:12px;line-height:18px;color:#7d8698;">%s</p>`, footerWhy)
	out.WriteString(`</td></tr></tbody></table>`)
	out.WriteString(`</td></tr></tbody></table>`)
	out.WriteString(`</td></tr></tbody></table>`)
	out.WriteString(`</td></tr></tbody></table>`)
	out.WriteString(`</body></html>`)
	html := out.String()

	plainLines := []string{
		t.title(input.StreamerName),
		t.preview(countNumber),
		countText + " " + t.countLabel(countNumber),
		t.body,
		t.temporary,
		t.cta + ": " + input.DashboardURL,
		"DomDimaBot · " + t.tagline,
		t.dashboard + ": " + siteURL + " · " + t.help + ": " + docsURLFull + " · Discord: " + discordURL,
		t.why,
	}
	text := strings.Join(plainLines, "\n")
	return &NotificationPayload{
		From:    from,
		To:      []string{input.To},
		Subject: subject,
		HTML:    html,
		Text:    text,
	}
}
