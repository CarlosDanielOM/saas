package email

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func at(value string) time.Time {
	t, err := time.Parse(time.RFC3339, value)
	if err != nil {
		panic(err)
	}
	return t
}

// billingSamples renders every billing email. EMAIL_SAMPLES_DIR saves all
// emails as HTML files for looking at them in a browser.
func billingSamples(lang, theme string) map[string]Message {
	const from, to, usage = DefaultFrom, "check@example.test", "https://domdimabot.com/mikaplays/usage"
	base := BillingParams{Name: "mikaplays", Language: lang, Theme: theme, Plan: "Premium", Credits: 200_000, Card: "Visa", Last4: "4242",
		Start: at("2027-01-11T15:57:00Z"), End: at("2027-02-11T15:57:00Z"), Invoice: true,
		Charge:    Charge{Currency: "usd", Subtotal: 600, Total: 600},
		ManageURL: "https://domdimabot.com/mikaplays/profile#plan", SettingsURL: "https://domdimabot.com/mikaplays/profile#renewal-reminder"}
	with := func(edit func(*BillingParams)) BillingParams { p := base; edit(&p); return p }
	reminder := func(now string) BillingParams {
		return with(func(p *BillingParams) { p.Now, p.End = at(now), at("2027-01-11T15:57:00Z") })
	}
	failed := func(now string) BillingParams {
		return with(func(p *BillingParams) {
			p.Now, p.FailedAt = at(now), at("2027-01-11T15:57:00Z")
			p.GraceEnd, p.NextTry, p.FixBefore = at("2027-01-13T15:57:00Z"), at("2027-01-13T16:02:00Z"), at("2027-02-01T15:57:00Z")
		})
	}
	tax := func(p *BillingParams) {
		p.Charge = Charge{Currency: "usd", Subtotal: 1500, Discount: 150, Tax: 257, Total: 1607}
	}
	return map[string]Message{
		"reminder-3": RenderRenewalReminder(from, to, reminder("2027-01-08T16:00:00Z")),
		"reminder-1": RenderRenewalReminder(from, to, reminder("2027-01-10T16:00:00Z")),
		"reminder-0": RenderRenewalReminder(from, to, reminder("2027-01-11T01:00:00Z")),
		"reminder-tax": RenderRenewalReminder(from, to, with(func(p *BillingParams) {
			tax(p)
			p.Now, p.End, p.Card, p.Last4 = at("2027-01-09T16:00:00Z"), at("2027-01-11T15:57:00Z"), "Link", ""
		})),
		"paid":     RenderPlanPayment(from, to, base),
		"paid-tax": RenderPlanPayment(from, to, with(func(p *BillingParams) { tax(p); p.Plan, p.Credits, p.Invoice = "Pro", 800_000, false })),
		"zero": RenderPlanPayment(from, to, with(func(p *BillingParams) {
			p.Plan, p.Credits, p.Charge = "Pro", 800_000, Charge{Currency: "usd", Subtotal: 1500, Discount: 1500}
		})),
		"zero-first":   RenderPlanStartedFree(from, to, with(func(p *BillingParams) { p.Charge = Charge{Currency: "usd", Subtotal: 600, Discount: 600} })),
		"zero-balance": RenderPlanPayment(from, to, with(func(p *BillingParams) { p.Charge = Charge{Currency: "usd", Subtotal: 600} })),
		"pack-balance": RenderCreditPack(from, to, with(func(p *BillingParams) {
			p.Credits, p.Permanent, p.Charge = 250_000, true, Charge{Currency: "usd", Subtotal: 500}
		}), usage),
		"trial": RenderTrialStarted(from, to, with(func(p *BillingParams) {
			p.End, p.Charge = at("2027-01-25T15:57:00Z"), Charge{Currency: "usd", Subtotal: 600, Discount: 60, Total: 540}
		})),
		"failed": RenderPaymentFailed(from, to, failed("2027-01-11T16:00:00Z")),
		"failed-far": RenderPaymentFailed(from, to, with(func(p *BillingParams) {
			*p = failed("2027-01-11T16:00:00Z")
			p.NextTry, p.Card, p.Last4 = at("2027-01-18T16:00:00Z"), "", ""
		})),
		"failed-link": RenderPaymentFailed(from, to, with(func(p *BillingParams) { *p = failed("2027-01-12T16:30:00Z"); p.Card, p.Last4 = "Link", "" })),
		"failed-late": RenderPaymentFailed(from, to, failed("2027-01-14T16:00:00Z")),
		"pack": RenderCreditPack(from, to, with(func(p *BillingParams) {
			p.Credits, p.Permanent, p.Charge = 250_000, true, Charge{Currency: "usd", Subtotal: 500, Total: 500}
		}), usage),
		"pack-recharge": RenderCreditPack(from, to, with(func(p *BillingParams) {
			p.Credits, p.Charge, p.Invoice = 110_000, Charge{Currency: "usd", Subtotal: 200, Tax: 38, Total: 238}, false
		}), usage),
		"gift-bought": RenderCreditPack(from, to, with(func(p *BillingParams) {
			p.Credits, p.Permanent, p.Recipient, p.Charge = 550_000, true, "lunaplays", Charge{Currency: "usd", Subtotal: 1000, Total: 1000}
		}), usage),
		"gift-received":  RenderGiftReceived(from, to, with(func(p *BillingParams) { p.Credits, p.Buyer = 550_000, "tomasdev" }), usage),
		"welcome":        RenderWelcome(from, to, WelcomeParams{StreamerName: "mikaplays", DashboardURL: "https://domdimabot.com", Language: lang, Theme: theme}),
		"welcome-gift":   RenderWelcome(from, to, WelcomeParams{StreamerName: "mikaplays", DashboardURL: "https://domdimabot.com", DiscountCode: "HELLO<10>", Language: lang, Theme: theme}),
		"old-activation": RenderActivationReminder(from, to, ActivationReminderParams{StreamerName: "mikaplays", ActivationLink: "https://api.domdimabot.com/email/auth?token=eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJ1c2VySWQiOiI2NWYifQ.abc", Language: lang, Theme: theme}),
		"old-clips":      RenderVodClipAnalysisFinished(from, to, VodClipAnalysisFinishedParams{StreamerName: "mikaplays", ApprovedCount: 7, DashboardURL: "https://domdimabot.com/mikaplays/modules/clip-recommendations", Language: lang, Theme: theme}),
		"old-recap": RenderStreamSummary(from, to, StreamSummaryParams{StreamerName: "mikaplays", StreamDate: "Friday, January 8, 2027", StreamDuration: 214, Headline: "Two raids, nine attempts and one very loud boss win",
			RecapSnippet: "You opened with a chill cave run, then two raids landed back to back and chat doubled. The boss went down on the ninth try.",
			Highlights:   []string{"Raid from lunaplays with 84 viewers", "Boss down on attempt nine"}, MemoryCount: 3, Language: lang, Theme: theme,
			Stats:           StreamSummaryStats{AverageViewers: 186, PeakViewers: 312, Follows: 27, Subs: 9, Bits: 1450},
			Viewers:         []float64{40, 64, 80, 98, 132, 141, 158, 149, 176, 238, 264, 251, 287, 312, 274, 203},
			FullSummaryLink: "https://domdimabot.com/mikaplays/modules/stream-summaries", DashboardLink: "https://domdimabot.com"}),
	}
}

func TestBillingEmails(t *testing.T) {
	want := map[string]map[string][]string{
		"en": {
			"reminder-3":    {"renews on Monday, January 11", ">Fri 8<", ">Today<", ">$6.00<", "before January 11 at 15:57 UTC", "AI credits reset to", "200,000", "Visa ending in 4242"},
			"reminder-1":    {">1 <span", ">day<", ">Sun 10<", ">Mon 11<"},
			"reminder-0":    {">Today<"},
			"reminder-tax":  {"Discount", "−$1.50", "Tax", "$2.57", "Total", "$16.07", "Paid with", "Link"},
			"paid":          {">$6.00 <span", ">paid<", "Thanks, mikaplays. Premium is on until February 11", "Premium, January 11 to February 11", "invoice is attached"},
			"paid-tax":      {"$16.07", "800,000", "download your invoice"},
			"zero":          {">$0.00 <span", ">due<", "−$15.00", "Your discount covers your Pro plan until February 11", ">Renewed<"},
			"zero-first":    {">$0.00 <span", ">Started<"},
			"trial":         {">14 <span", "free days", "First payment, January 25", "$5.40", "Cancel before January 25 at 15:57 UTC"},
			"failed":        {">2 <span", "days left", "We’ll try again on Wednesday, January 13", "If that doesn’t work either, your channel moves to Free", "before February 1"},
			"failed-far":    {"charge your payment method", "by Wednesday, January 13"},
			"failed-late":   {">$6.00 <span", "unpaid", "your channel is on Free for now"},
			"pack":          {">$5.00 <span", "250,000 AI credits are yours", "Never expire"},
			"pack-recharge": {"$2.38", "Expire when your plan renews", "Get my invoice"},
			"gift-bought":   {"on its way to lunaplays"},
			"gift-received": {">550,000 <span", "a gift from tomasdev"},
			"welcome":       {">3 <span", "quick steps", "!commands", "New command", "docs.domdimabot.com/getting-started/"},
			"welcome-gift":  {"HELLO&lt;10&gt;", "Welcome gift"},
			"old-recap":     {">312 <span", "peak viewers", "Peak 3h 05m in", "1,450", "Moments to remember"},
		},
		"es": {
			"reminder-3":    {"se renueva el lunes 11 de enero", ">Vie 8<", ">Hoy<", "$6.00 USD", "Visa con terminación\u00a04242"},
			"paid":          {">$6.00 <span", "USD pagados", "Premium, del 11 de enero al 11 de febrero"},
			"zero":          {"USD por pagar", "Tu descuento cubre tu plan Pro hasta el 11 de febrero"},
			"trial":         {"días gratis", "Primer pago, 25 de enero"},
			"failed":        {"días más", "otra vez el miércoles 13 de enero"},
			"gift-received": {"créditos de IA"},
			"welcome":       {"pasos rápidos", "Nuevo comando", "docs.domdimabot.com/es/getting-started/"},
		},
	}
	dir := os.Getenv("EMAIL_SAMPLES_DIR")
	for _, lang := range []string{"en", "es"} {
		for _, theme := range []string{"dark", "light"} {
			for name, msg := range billingSamples(lang, theme) {
				label := name + "-" + lang + "-" + theme
				if dir != "" {
					if err := os.WriteFile(filepath.Join(dir, label+".html"), []byte(msg.HTML), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				for _, bad := range []string{"%!", "%%", "%s", "%d", "display:flex", "<nil>", "0001"} {
					if strings.Contains(msg.HTML, bad) || strings.Contains(msg.Text, bad) || strings.Contains(msg.Subject, bad) {
						t.Errorf("%s contains %q", label, bad)
					}
				}
				if msg.Subject == "" || len(msg.Text) < 150 || !strings.Contains(msg.HTML, `alt="DomDimaBot"`) {
					t.Errorf("%s: incomplete message", label)
				}
				for _, text := range want[lang][name] {
					if !strings.Contains(msg.HTML, text) {
						t.Errorf("%s misses %q", label, text)
					}
				}
			}
		}
	}
}

func TestBillingEmailsEscapeNames(t *testing.T) {
	msg := RenderGiftReceived(DefaultFrom, "check@example.test", BillingParams{Name: "<b>x</b>", Buyer: "<script>", Credits: 1}, "https://domdimabot.com")
	if strings.Contains(msg.HTML, "<script>") || strings.Contains(msg.HTML, "<b>x</b>") {
		t.Fatal("names must be escaped")
	}
}

func TestMoney(t *testing.T) {
	for _, c := range []struct {
		lang, currency string
		minor          int64
		want           string
	}{{"en", "usd", 600, "$6.00"}, {"es", "usd", 5, "$0.05 USD"}, {"en", "eur", 1234, "12.34 EUR"}, {"en", "usd", 123456, "$1,234.56"}, {"en", "usd", -150, "−$1.50"}} {
		if got := money(c.lang, c.currency, c.minor); got != c.want {
			t.Errorf("money(%s, %s, %d) = %q, want %q", c.lang, c.currency, c.minor, got, c.want)
		}
	}
}
