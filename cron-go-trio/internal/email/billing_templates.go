package email

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Billing emails exist only here: the billing-emails worker is their one sender.
// All dates are UTC, like the dates on Polar's invoices.

// Charge is what one order or upcoming renewal costs, in the currency's minor unit.
type Charge struct {
	Currency string
	Subtotal int64
	Discount int64 // positive
	Tax      int64
	Total    int64 // what the customer pays, balance already applied
}

// BillingParams is shared by every billing email. Unused fields stay empty.
type BillingParams struct {
	Name     string // streamer name for the greeting
	Language string
	Theme    string

	Plan    string // "Premium" or "Pro"
	Yearly  bool
	Start   time.Time // period covered by the payment
	End     time.Time // period end, or when the plan renews
	Charge  Charge
	Card    string // "Visa" and Last4, or a wallet name with no digits
	Last4   string
	Credits int // AI credits of the plan or pack

	ManageURL string
	Invoice   bool // the PDF is attached

	// Renewal reminder.
	Now         time.Time
	SettingsURL string

	// Failed payment.
	FailedAt  time.Time
	GraceEnd  time.Time // paid features stop
	NextTry   time.Time // zero when Polar has no retry planned
	FixBefore time.Time // the subscription ends

	// Credit packs and gifts.
	Product   string
	Permanent bool   // unused credits never expire
	Recipient string // gift bought
	Buyer     string // gift received
}

type monthNames [12]string

var (
	monthsEN      = monthNames{"January", "February", "March", "April", "May", "June", "July", "August", "September", "October", "November", "December"}
	monthsES      = monthNames{"enero", "febrero", "marzo", "abril", "mayo", "junio", "julio", "agosto", "septiembre", "octubre", "noviembre", "diciembre"}
	weekdaysES    = [7]string{"domingo", "lunes", "martes", "miércoles", "jueves", "viernes", "sábado"}
	monthsShortES = monthNames{"ene", "feb", "mar", "abr", "may", "jun", "jul", "ago", "sep", "oct", "nov", "dic"}
	weekShortES   = [7]string{"Dom", "Lun", "Mar", "Mié", "Jue", "Vie", "Sáb"}
)

// longDate is "January 11" or "11 de enero".
func longDate(lang string, t time.Time) string {
	t = t.UTC()
	if lang == "es" {
		return fmt.Sprintf("%d de %s", t.Day(), monthsES[t.Month()-1])
	}
	return fmt.Sprintf("%s %d", monthsEN[t.Month()-1], t.Day())
}

// weekdayDate is "Monday, January 11" or "lunes 11 de enero".
func weekdayDate(lang string, t time.Time) string {
	if lang == "es" {
		return weekdaysES[t.UTC().Weekday()] + " " + longDate(lang, t)
	}
	return t.UTC().Weekday().String() + ", " + longDate(lang, t)
}

// cellDate is "Jan 11" or "11 ene".
func cellDate(lang string, t time.Time) string {
	t = t.UTC()
	if lang == "es" {
		return fmt.Sprintf("%d %s", t.Day(), monthsShortES[t.Month()-1])
	}
	return t.Format("Jan 2")
}

// cellDay is "Mon 11" or "Lun 11".
func cellDay(lang string, t time.Time) string {
	t = t.UTC()
	if lang == "es" {
		return fmt.Sprintf("%s %d", weekShortES[t.Weekday()], t.Day())
	}
	return t.Format("Mon 2")
}

func utcDay(t time.Time) time.Time { return t.UTC().Truncate(24 * time.Hour) }

// DaysBetween counts calendar days in UTC.
func DaysBetween(from, to time.Time) int {
	return int(utcDay(to).Sub(utcDay(from)) / (24 * time.Hour))
}

// money is "$6.00". Spanish rows name the currency, because "$" also means pesos.
func money(lang, currency string, minor int64) string {
	currency = strings.ToUpper(currency)
	sign := ""
	if minor < 0 {
		sign, minor = "−", -minor
	}
	amount := fmt.Sprintf("%d.%02d", minor/100, minor%100)
	if minor >= 100_000 {
		amount = fmt.Sprintf("%s.%02d", formatCount(float64(minor/100)), minor%100)
	}
	if currency == "" || currency == "USD" {
		if lang == "es" {
			return sign + "$" + amount + " USD"
		}
		return sign + "$" + amount
	}
	return sign + amount + " " + currency
}

// heroMoney splits the amount for the giant number and the word after it.
func heroMoney(lang string, c Charge, minor int64, word string) (string, string) {
	number, currency, found := strings.Cut(money(lang, c.Currency, minor), " ")
	if found {
		return number, currency + " " + word
	}
	return number, word
}

func (p BillingParams) cardName(lang string) string {
	if p.Card == "" {
		return ""
	}
	if p.Last4 == "" {
		return p.Card
	}
	if lang == "es" {
		return fmt.Sprintf("%s con terminación\u00a0%s", p.Card, p.Last4)
	}
	return fmt.Sprintf("%s ending in %s", p.Card, p.Last4)
}

func pick(lang, en, es string) string {
	if lang == "es" {
		return es
	}
	return en
}

func (p BillingParams) periodWord(lang string) string {
	if p.Yearly {
		return pick(lang, "1 year", "1 año")
	}
	return pick(lang, "1 month", "1 mes")
}

func (p BillingParams) planOn(lang string) string {
	return pick(lang, p.Plan+" on", p.Plan+" activo")
}

// chargeRows lists what was bought, then only the lines that change the total.
func (p BillingParams) chargeRows(lang, label, total string) []factRow {
	c := p.Charge
	rows := []factRow{{label: label, value: money(lang, c.Currency, c.Subtotal)}}
	if c.Discount > 0 {
		rows = append(rows, factRow{label: pick(lang, "Discount", "Descuento"), value: money(lang, c.Currency, -c.Discount)})
	}
	if c.Tax > 0 {
		rows = append(rows, factRow{label: pick(lang, "Tax", "Impuestos"), value: money(lang, c.Currency, c.Tax)})
	}
	if balance := c.Subtotal - c.Discount + c.Tax - c.Total; balance > 0 {
		rows = append(rows, factRow{label: pick(lang, "From your balance", "De tu saldo"), value: money(lang, c.Currency, -balance)})
	} else if balance < 0 {
		rows = append(rows, factRow{label: pick(lang, "Earlier balance owed", "Saldo pendiente anterior"), value: money(lang, c.Currency, -balance)})
	}
	return append(rows, factRow{label: total, value: money(lang, c.Currency, c.Total)})
}

func (p BillingParams) cardRow(lang string, rows []factRow) []factRow {
	if name := p.cardName(lang); name != "" && p.Charge.Total > 0 {
		label := pick(lang, "Card", "Tarjeta")
		if p.Last4 == "" {
			label = pick(lang, "Paid with", "Método de pago")
		}
		rows = append(rows, factRow{label: label, value: name})
	}
	return rows
}

func (p BillingParams) creditsRow(lang string, rows []factRow) []factRow {
	if p.Credits > 0 {
		rows = append(rows, factRow{label: pick(lang, "AI credits reset to", "Tus créditos de IA vuelven a"), value: formatCount(float64(p.Credits))})
	}
	return rows
}

func (p BillingParams) invoiceNote(lang string) string {
	if p.Invoice {
		return pick(lang, "Your invoice is attached to this email as a PDF.", "Tu factura va adjunta en este correo como PDF.")
	}
	return pick(lang, "You can download your invoice from “Manage my plan”.", "Puedes descargar tu factura desde “Administrar mi plan”.")
}

func manageLabel(lang string) string { return pick(lang, "Manage my plan", "Administrar mi plan") }

// billingMail is one billing email before rendering, shared by HTML and text.
type billingMail struct {
	subject, number, unit, tone, title string
	strip                              []stripCell
	rows                               []factRow
	paragraph                          string
	button, href                       string
	small, smallHref, smallLabel       string
}

func renderBilling(from, to, lang, theme string, m billingMail) Message {
	p := resolvePalette(theme)
	var body, text strings.Builder
	fmt.Fprintf(&text, "%s %s\n%s\n\n", m.number, m.unit, m.title)
	if len(m.strip) > 0 {
		body.WriteString(renderStripHTML(p, m.strip))
		text.WriteString(renderStripText(m.strip) + "\n")
	}
	if len(m.rows) > 0 {
		body.WriteString(renderFactsHTML(p, m.rows))
		text.WriteString(renderFactsText(m.rows) + "\n")
	}
	if m.paragraph != "" {
		body.WriteString(renderParagraphHTML(p, m.paragraph))
		text.WriteString(m.paragraph + "\n\n")
	}
	body.WriteString(renderPrimaryButtonHTML(m.href, m.button))
	fmt.Fprintf(&text, "%s: %s\n\n", m.button, m.href)
	if m.small != "" || m.smallHref != "" {
		body.WriteString(renderSmallHTML(p, m.small, m.smallHref, m.smallLabel))
		if m.small != "" {
			text.WriteString(m.small + "\n")
		}
		if m.smallHref != "" {
			fmt.Fprintf(&text, "%s: %s\n", m.smallLabel, m.smallHref)
		}
		text.WriteString("\n")
	}
	text.WriteString(renderFooterText(lang, siteURL))
	html := renderLayoutHTML(layoutSpec{
		preview: m.title, language: lang, palette: p,
		number: m.number, unit: m.unit, tone: m.tone, title: m.title, bodyHTML: body.String(),
	})
	return buildRenderedMessage(from, to, m.subject, html, text.String())
}

// RenderRenewalReminder tells the streamer when the plan renews and what it will cost.
func RenderRenewalReminder(from, to string, p BillingParams) Message {
	lang := ResolveLanguage(p.Language)
	days := max(0, DaysBetween(p.Now, p.End))
	m := billingMail{
		subject: fmt.Sprintf(pick(lang, "Your %s plan renews on %s", "Tu plan %s se renueva el %s"), p.Plan, longDate(lang, p.End)),
		number:  strconv.Itoa(days),
		unit:    pick(lang, "days", "días"),
		title:   fmt.Sprintf(pick(lang, "Hey %s, your %s plan renews on %s", "Hola, %s. Tu plan %s se renueva el %s"), p.Name, p.Plan, weekdayDate(lang, p.End)),
		button:  manageLabel(lang), href: p.ManageURL,
		paragraph: fmt.Sprintf(pick(lang, "You don’t need to do anything to keep %s.", "No tienes que hacer nada para conservar %s."), p.Plan),
		small: fmt.Sprintf(pick(lang, "Want to change plan or cancel? Do it before %s at %s UTC and you won’t be charged.",
			"¿Quieres cambiar de plan o cancelar? Hazlo antes del %s a las %s UTC y no se te cobrará."), longDate(lang, p.End), p.End.UTC().Format("15:04")),
		smallHref: p.SettingsURL, smallLabel: pick(lang, "Change when this reminder arrives", "Cambiar cuándo llega este recordatorio"),
	}
	switch days {
	case 0:
		m.number, m.unit = pick(lang, "Today", "Hoy"), ""
	case 1:
		m.unit = pick(lang, "day", "día")
	}
	if days >= 1 && days <= 3 {
		for i := 0; i < days; i++ {
			day := utcDay(p.Now).AddDate(0, 0, i)
			cell := stripCell{title: cellDay(lang, day), tone: "off"}
			if i == 0 {
				cell.sub, cell.tone = pick(lang, "Today", "Hoy"), "now"
			}
			m.strip = append(m.strip, cell)
		}
		amount, _ := heroMoney(lang, p.Charge, p.Charge.Total, "")
		m.strip = append(m.strip, stripCell{title: cellDay(lang, p.End), sub: amount, tone: "on"})
	}
	m.rows = p.chargeRows(lang, p.Plan+", "+p.periodWord(lang), pick(lang, "Total", "Total"))
	if len(m.rows) == 2 { // nothing between the price and the total
		m.rows = m.rows[:1]
	}
	m.rows = p.creditsRow(lang, p.cardRow(lang, m.rows))
	return renderBilling(from, to, lang, p.Theme, m)
}

// RenderPlanPayment covers renewals and first payments, including the ones a
// discount covers completely.
func RenderPlanPayment(from, to string, p BillingParams) Message {
	lang := ResolveLanguage(p.Language)
	period := fmt.Sprintf(pick(lang, "%s, %s to %s", "%s, del %s al %s"), p.Plan, longDate(lang, p.Start), longDate(lang, p.End))
	m := billingMail{tone: "ok", button: manageLabel(lang), href: p.ManageURL, small: p.invoiceNote(lang)}
	first, next, total := pick(lang, "Paid", "Pagado"), pick(lang, "Next payment", "Próximo pago"), pick(lang, "Total paid", "Total pagado")
	if p.Charge.Total > 0 {
		m.number, m.unit = heroMoney(lang, p.Charge, p.Charge.Total, pick(lang, "paid", "pagados"))
		m.subject = fmt.Sprintf(pick(lang, "Payment received: %s for %s", "Recibimos tu pago: %s por %s"), money(lang, p.Charge.Currency, p.Charge.Total), p.Plan)
		m.title = fmt.Sprintf(pick(lang, "Thanks, %s. %s is on until %s", "Gracias, %s. %s está activo hasta el %s"), p.Name, p.Plan, longDate(lang, p.End))
	} else {
		first, next, total = pick(lang, "Renewed", "Renovado"), pick(lang, "Next renewal", "Se renueva"), "Total"
		m.number, m.unit = heroMoney(lang, p.Charge, 0, pick(lang, "due", "por pagar"))
		m.subject = fmt.Sprintf(pick(lang, "Your %s plan renewed: nothing to pay", "Tu plan %s se renovó: no hay nada que pagar"), p.Plan)
		covers := pick(lang, "Your discount covers your %s plan until %s", "Tu descuento cubre tu plan %s hasta el %s")
		if p.Charge.Discount < p.Charge.Subtotal {
			covers = pick(lang, "Your balance covers your %s plan until %s", "Tu saldo cubre tu plan %s hasta el %s")
		}
		m.title = fmt.Sprintf(covers, p.Plan, longDate(lang, p.End))
	}
	m.strip = []stripCell{
		{cellDate(lang, p.Start), first, "ok"},
		{p.periodWord(lang), p.planOn(lang), "off"},
		{cellDate(lang, p.End), next, "now"},
	}
	m.rows = p.creditsRow(lang, p.cardRow(lang, p.chargeRows(lang, period, total)))
	return renderBilling(from, to, lang, p.Theme, m)
}

// RenderPlanStartedFree is the first email of a plan a discount covers completely.
func RenderPlanStartedFree(from, to string, p BillingParams) Message {
	msg := RenderPlanPayment(from, to, p)
	lang := ResolveLanguage(p.Language)
	msg.Subject = fmt.Sprintf(pick(lang, "Your %s plan is on: nothing to pay", "Tu plan %s está activo: no hay nada que pagar"), p.Plan)
	started, renewed := pick(lang, "Started", "Empezó"), pick(lang, "Renewed", "Renovado")
	msg.HTML = strings.Replace(msg.HTML, ">"+renewed+"<", ">"+started+"<", 1)
	msg.Text = strings.Replace(msg.Text, ": "+renewed+"\n", ": "+started+"\n", 1)
	return msg
}

// RenderTrialStarted confirms a free trial. Charge is the first real payment.
func RenderTrialStarted(from, to string, p BillingParams) Message {
	lang := ResolveLanguage(p.Language)
	days := DaysBetween(p.Start, p.End)
	first := money(lang, p.Charge.Currency, p.Charge.Total)
	m := billingMail{
		tone:    "ok",
		subject: fmt.Sprintf(pick(lang, "Your %s trial is on until %s", "Tu prueba de %s está activa hasta el %s"), p.Plan, longDate(lang, p.End)),
		title:   fmt.Sprintf(pick(lang, "Welcome to %s, %s. Your free trial is on until %s", "Ya tienes %s, %s. Tu prueba gratis dura hasta el %s"), p.Plan, p.Name, longDate(lang, p.End)),
		number:  strconv.Itoa(days),
		unit:    pick(lang, "free days", "días gratis"),
		strip: []stripCell{
			{cellDate(lang, p.Start), pick(lang, "Started", "Empezó"), "ok"},
			{fmt.Sprintf(pick(lang, "%d days", "%d días"), days), p.planOn(lang), "off"},
			{cellDate(lang, p.End), pick(lang, "First payment", "Primer pago"), "now"},
		},
		button: manageLabel(lang), href: p.ManageURL,
		small: fmt.Sprintf(pick(lang, "Cancel before %s at %s UTC and you won’t be charged.", "Cancela antes del %s a las %s UTC y no se te cobrará."),
			longDate(lang, p.End), p.End.UTC().Format("15:04")),
	}
	m.rows = []factRow{{label: fmt.Sprintf(pick(lang, "First payment, %s", "Primer pago, %s"), longDate(lang, p.End)), value: first}}
	if p.Credits > 0 {
		m.rows = append(m.rows, factRow{label: pick(lang, "AI credits", "Créditos de IA"), value: formatCount(float64(p.Credits))})
	}
	return renderBilling(from, to, lang, p.Theme, m)
}

// RenderPaymentFailed says what happened, what still works and until when.
func RenderPaymentFailed(from, to string, p BillingParams) Message {
	lang := ResolveLanguage(p.Language)
	card := pick(lang, "your payment method", "tu método de pago")
	button, renewed := pick(lang, "Update payment method", "Actualizar método de pago"), pick(lang, "A new payment method", "Un método de pago nuevo")
	if p.Last4 != "" {
		card = pick(lang, "your ", "tu ") + p.cardName(lang)
		button, renewed = pick(lang, "Update my card", "Actualizar mi tarjeta"), pick(lang, "A new card", "Una tarjeta nueva")
	} else if p.Card != "" {
		card += " (" + p.Card + ")"
	}
	amount := money(lang, p.Charge.Currency, p.Charge.Total)
	m := billingMail{
		tone:    "warn",
		subject: fmt.Sprintf(pick(lang, "Your %s payment didn’t go through", "No pudimos cobrar tu plan %s"), p.Plan),
		title:   fmt.Sprintf(pick(lang, "Your %s payment for %s didn’t go through", "No pudimos cobrar %s de tu plan %s"), amount, p.Plan),
		button:  button, href: p.ManageURL,
	}
	retry := ""
	if p.NextTry.After(p.Now) {
		retry = fmt.Sprintf(pick(lang, " We’ll try again on %s.", " Lo intentaremos otra vez el %s."), weekdayDate(lang, p.NextTry))
	}
	keeps := pick(lang, " Your commands and the Standard voice keep working there.", " Ahí siguen funcionando tus comandos y la voz Estándar.")
	left := int((p.GraceEnd.Sub(p.Now) + 24*time.Hour - time.Second) / (24 * time.Hour))
	if p.GraceEnd.After(p.Now) {
		m.number, m.unit = strconv.Itoa(left), pick(lang, "days left", "días más")
		if left == 1 {
			m.unit = pick(lang, "day left", "día más")
		}
		if retry != "" && DaysBetween(p.NextTry, p.GraceEnd) == 0 {
			m.paragraph = fmt.Sprintf(pick(lang, "We couldn’t charge %s.%s If that doesn’t work either, your channel moves to Free.%s",
				"No pudimos hacer el cobro a %s.%s Si tampoco funciona, tu canal pasa al plan Gratis.%s"), card, retry, keeps)
		} else {
			m.paragraph = fmt.Sprintf(pick(lang, "We couldn’t charge %s.%s If the payment hasn’t gone through by %s, your channel moves to Free.%s",
				"No pudimos hacer el cobro a %s.%s Si el pago no se completa a más tardar el %s, tu canal pasa al plan Gratis.%s"),
				card, retry, weekdayDate(lang, p.GraceEnd), keeps)
		}
		m.strip = []stripCell{
			{cellDate(lang, p.FailedAt), pick(lang, "Failed", "Falló"), "warn"},
			{fmt.Sprintf(pick(lang, "%d days", "%d días"), left), p.planOn(lang), "off"},
		}
		if left == 1 {
			m.strip[1].title = pick(lang, "1 day", "1 día")
		}
		if p.NextTry.After(p.Now) {
			m.strip = append(m.strip, stripCell{cellDate(lang, p.NextTry), pick(lang, "We try again", "Otro intento"), "now"})
		}
	} else {
		m.number, m.unit = heroMoney(lang, p.Charge, p.Charge.Total, pick(lang, "unpaid", "sin pagar"))
		m.paragraph = fmt.Sprintf(pick(lang, "We couldn’t charge %s, so your channel is on Free for now.%s%s",
			"No pudimos hacer el cobro a %s, así que tu canal está en el plan Gratis por ahora.%s%s"), card, retry, keeps)
	}
	if p.FixBefore.After(p.Now) {
		m.small = fmt.Sprintf(pick(lang, "%s is charged right away. Fix it any time before %s and you keep your %s plan.",
			"%s se cobra de inmediato. Arréglalo antes del %s y conservas tu plan %s."), renewed, longDate(lang, p.FixBefore), p.Plan)
	}
	return renderBilling(from, to, lang, p.Theme, m)
}

// RenderCreditPack confirms a one-time credit purchase, for the buyer's own
// channel or, with Recipient set, as a gift.
func RenderCreditPack(from, to string, p BillingParams, usageURL string) Message {
	lang := ResolveLanguage(p.Language)
	credits := formatCount(float64(p.Credits))
	m := billingMail{
		tone:    "ok",
		subject: fmt.Sprintf(pick(lang, "Payment received: %s for %s AI credits", "Recibimos tu pago: %s por %s créditos de IA"), money(lang, p.Charge.Currency, p.Charge.Total), credits),
		title:   fmt.Sprintf(pick(lang, "Thanks, %s. %s AI credits are yours", "Gracias, %s. %s créditos de IA son tuyos"), p.Name, credits),
		button:  pick(lang, "See my credits", "Ver mis créditos"), href: usageURL,
	}
	m.number, m.unit = heroMoney(lang, p.Charge, p.Charge.Total, pick(lang, "paid", "pagados"))
	if p.Charge.Total <= 0 {
		m.number, m.unit = heroMoney(lang, p.Charge, 0, pick(lang, "due", "por pagar"))
		m.subject = fmt.Sprintf(pick(lang, "Your %s AI credits: nothing to pay", "Tus %s créditos de IA: no hay nada que pagar"), credits)
	}
	m.rows = p.cardRow(lang, p.chargeRows(lang, fmt.Sprintf(pick(lang, "%s AI credits", "%s créditos de IA"), credits), pick(lang, "Total paid", "Total pagado")))
	unused := factRow{label: pick(lang, "Unused credits", "Créditos sin usar"), value: pick(lang, "Never expire", "No vencen")}
	if !p.Permanent {
		unused.value = pick(lang, "Expire when your plan renews", "Vencen al renovarse tu plan")
	}
	if p.Recipient != "" {
		m.title = fmt.Sprintf(pick(lang, "Thanks, %s. Your gift is on its way to %s", "Gracias, %s. Tu regalo va en camino a %s"), p.Name, p.Recipient)
		m.button, m.href = pick(lang, "Open my dashboard", "Abrir mi panel"), siteURL
	} else {
		m.rows = append(m.rows, unused)
	}
	m.small = pick(lang, "Your invoice is attached to this email as a PDF.", "Tu factura va adjunta en este correo como PDF.")
	if !p.Invoice {
		m.small, m.smallHref, m.smallLabel = "", p.ManageURL, pick(lang, "Get my invoice", "Obtener mi factura")
	}
	return renderBilling(from, to, lang, p.Theme, m)
}

// RenderGiftReceived tells a streamer that someone gave them credits.
func RenderGiftReceived(from, to string, p BillingParams, usageURL string) Message {
	lang := ResolveLanguage(p.Language)
	credits := formatCount(float64(p.Credits))
	m := billingMail{
		tone: "ok", number: credits, unit: pick(lang, "AI credits", "créditos de IA"),
		subject: fmt.Sprintf(pick(lang, "%s sent you %s AI credits", "%s te regaló %s créditos de IA"), p.Buyer, credits),
		title:   fmt.Sprintf(pick(lang, "%s, you got a gift from %s", "%s, recibiste un regalo de %s"), p.Name, p.Buyer),
		rows: []factRow{
			{label: pick(lang, "Added to your balance", "Agregados a tu saldo"), value: credits},
			{label: pick(lang, "Unused credits", "Créditos sin usar"), value: pick(lang, "Never expire", "No vencen")},
		},
		paragraph: pick(lang, "Use them for AI chat replies, AI voices and the other AI tools.", "Úsalos para las respuestas de la IA en tu chat, las voces de IA y las demás herramientas de IA."),
		button:    pick(lang, "See my credits", "Ver mis créditos"), href: usageURL,
	}
	return renderBilling(from, to, lang, p.Theme, m)
}
