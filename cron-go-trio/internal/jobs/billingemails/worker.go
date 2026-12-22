// Package billingemails sends our own billing emails: renewal reminders,
// payments, failed payments, credit packs and gifts. Polar can send most of
// them too, so each kind waits until its switch in Polar is off. It also sends
// the welcome email, from a row the API adds when a streamer activates the bot.
package billingemails

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"dimacron/internal/billing"
	"dimacron/internal/core"
	"dimacron/internal/email"
	"dimacron/internal/gifts"
	"dimacron/internal/polar"
	"go.mongodb.org/mongo-driver/v2/bson"
)

const (
	orderPaid = "billing.order.paid"
	pastDue   = "provider.polar.subscription.past_due"

	kindOrder    = "order"
	kindFailed   = "failed"
	kindReminder = "reminder"
	kindWelcome  = "welcome"

	batchSize     = 20
	reminderScan  = time.Hour
	defaultDays   = 3
	invoiceWait   = 10 * time.Minute
	dunningPeriod = 21 * 24 * time.Hour // Polar's last retry, then it ends the plan
	// Resend remembers an idempotency key for 24 hours. Never retry past it.
	giveUp = 23 * time.Hour
	// Before the first try there is no key to forget. A gift's credits or a
	// Polar outage can take days to sort out.
	waitLimit = 7 * 24 * time.Hour
)

// Polar's customer email switches that cover the same moments as ours.
const (
	confirmed  = "subscription_confirmation"
	cycled     = "subscription_cycled"
	afterTrial = "subscription_cycled_after_trial"
	purchased  = "order_confirmation"
	declined   = "subscription_past_due"
	longCycles = "subscription_renewal_reminder" // Polar: yearly plans only
)

var switches = []string{confirmed, cycled, afterTrial, purchased, declined, longCycles}

type mailer interface {
	Send(context.Context, email.Message) (email.SendResult, error)
	From() string
	DashboardURL() string
}

type worker struct {
	env      *core.Env
	rows     store
	users    polar.Users
	polar    polarAPI
	mail     mailer
	stopping context.Context
}

// verdict ends one attempt: a zero again settles the row.
type verdict struct {
	status, reason string
	again          time.Duration
}

func skip(reason string) (verdict, error) { return verdict{status: skipped, reason: reason}, nil }
func later(wait time.Duration, reason string) (verdict, error) {
	return verdict{reason: reason, again: wait}, nil
}

func (w worker) pass(ctx context.Context) (core.Outcome, error) {
	var out core.Outcome
	// First, so a Polar outage never holds back a welcome.
	if err := w.drain(ctx, &out, true, memory{}, settings{}); err != nil {
		return out, err
	}
	now := w.env.Clock.Now().UTC()
	mem, err := w.rows.memory(ctx)
	if err != nil {
		return out, err
	}
	org, err := w.polar.settings(ctx)
	if err != nil {
		return out, err // nothing is lost: the journal keeps the events
	}
	mem.observe(org, now)
	if mem.ScannedAt.IsZero() {
		mem.ScannedAt = now // first start: never write about the past
	}
	if err = w.collect(ctx, mem.ScannedAt.Add(-overlap), now); err != nil {
		return out, err
	}
	mem.ScannedAt = now
	if now.Sub(mem.RemindersAt) >= reminderScan {
		if err = w.schedule(ctx, now); err != nil {
			w.env.Log.Error("Renewal reminders could not be scheduled, retrying", core.Fields{"worker": "billing_emails", "error": err.Error()})
			out.Failed = true
		} else {
			mem.RemindersAt = now
		}
	}
	if err = w.rows.remember(ctx, mem); err != nil {
		return out, err
	}
	err = w.drain(ctx, &out, false, mem, org)
	out.Ready = out.Events == batchSize
	return out, err
}

// drain settles the welcome rows or all the others.
func (w worker) drain(ctx context.Context, out *core.Outcome, welcome bool, mem memory, org settings) error {
	for out.Events < batchSize && w.stopping.Err() == nil {
		r, err := w.rows.claim(ctx, w.env.Clock.Now().UTC(), welcome)
		if err != nil || r == nil {
			return err
		}
		out.Events++
		finish := core.BeginWorkerItem(w.env, r.OccurredAt)
		failure, err := w.settle(ctx, r, mem, org)
		finish(errors.Join(failure, err))
		if err != nil {
			return err
		}
		out.Failed = out.Failed || failure != nil
	}
	return nil
}

// observe records since when each Polar switch is off. An event from before
// that moment was Polar's to send.
func (m *memory) observe(org settings, now time.Time) {
	off := map[string]time.Time{}
	for _, name := range switches {
		if *org.emails[name] {
			continue
		}
		off[name] = now
		if since, ok := m.Off[name]; ok {
			off[name] = since
		}
	}
	m.Off = off
}

func (m memory) ours(at time.Time, names ...string) bool {
	return !slices.ContainsFunc(names, func(name string) bool {
		since, ok := m.Off[name]
		return !ok || at.Before(since)
	})
}

func newRow(kind, key string, occurred, now time.Time) row {
	return row{Key: key, Kind: kind, OccurredAt: occurred.UTC(), Status: pending, NextAttemptAt: now, CreatedAt: now, ExpiresAt: now.Add(rowTTL)}
}

// collect turns new Polar webhooks into rows.
func (w worker) collect(ctx context.Context, since, now time.Time) error {
	events, err := w.rows.events(ctx, since)
	if err != nil {
		return err
	}
	for _, e := range events {
		var r row
		switch {
		case e.Type == orderPaid && e.Payload.OrderID != "":
			r = newRow(kindOrder, "paid:"+e.Payload.OrderID, e.OccurredAt, now)
			r.OrderID = e.Payload.OrderID
		case e.Type == pastDue && e.Payload.Data.ID != "":
			start, err := time.Parse(time.RFC3339, e.Payload.Data.CurrentPeriodStart)
			if err != nil {
				start = e.OccurredAt
			}
			r = newRow(kindFailed, fmt.Sprintf("failed:%s:%d", e.Payload.Data.ID, start.Unix()), e.OccurredAt, now)
			r.SubscriptionID = e.Payload.Data.ID
		default:
			continue
		}
		r.UserID = e.OwnerID
		if err := w.rows.add(ctx, r); err != nil {
			return err
		}
	}
	return nil
}

// schedule adds a reminder for each plan inside its streamer's window.
func (w worker) schedule(ctx context.Context, now time.Time) error {
	subs, err := w.polar.subscriptions(ctx)
	if err != nil {
		return err
	}
	for _, s := range subs {
		left := s.PeriodEnd.Sub(now)
		if !s.renewing() || left <= reminderScan || left > defaultDays*24*time.Hour {
			continue
		}
		u, err := w.owner(ctx, "", s.Customer)
		if err != nil {
			return err
		}
		if u == nil || left > time.Duration(reminderDays(u))*24*time.Hour {
			continue
		}
		r := newRow(kindReminder, fmt.Sprintf("reminder:%s:%d", s.ID, s.PeriodEnd.Unix()), now, now)
		r.SubscriptionID, r.UserID, r.PeriodEnd = s.ID, u.ID.Hex(), s.PeriodEnd
		if err := w.rows.add(ctx, r); err != nil {
			return err
		}
	}
	return nil
}

func reminderDays(u *polar.User) int {
	if u.ReminderDays >= 1 && u.ReminderDays <= defaultDays {
		return u.ReminderDays
	}
	return defaultDays
}

// settle runs one attempt and stores its result. The first error is the
// email's own problem, the second is ours and stops the pass.
func (w worker) settle(ctx context.Context, r *row, mem memory, org settings) (failure, err error) {
	var v verdict
	switch r.Kind {
	case kindOrder:
		v, failure = w.order(ctx, r, mem)
	case kindFailed:
		v, failure = w.failed(ctx, r, mem, org)
	case kindReminder:
		v, failure = w.reminder(ctx, r, mem)
	case kindWelcome:
		v, failure = w.welcome(ctx, r)
	default:
		v = verdict{status: failed, reason: "unknown kind"}
	}
	now := w.env.Clock.Now().UTC()
	if failure != nil {
		v = verdict{reason: failure.Error(), again: min(time.Minute<<min(r.Attempts-1, 6), time.Hour)}
		var refused *email.HTTPError
		if errors.As(failure, &refused) && (refused.Status == 400 || refused.Status == 422) {
			v = verdict{status: failed, reason: failure.Error()}
		}
	}
	fields := core.Fields{"worker": "billing_emails", "key": r.Key, "attempts": r.Attempts, "reason": v.reason}
	next := now.Add(v.again)
	if v.again > 0 && (next.Sub(r.CreatedAt) > waitLimit || !r.TriedAt.IsZero() && next.Sub(r.TriedAt) > giveUp) {
		v = verdict{status: failed, reason: v.reason}
	}
	if v.again > 0 {
		if failure != nil {
			core.WorkerRetry(w.env)
			w.env.Log.Warn("Billing email will be retried", fields)
		}
		return failure, w.rows.retry(ctx, r, next, v.reason)
	}
	switch v.status {
	case sent:
		w.env.Log.Info("Billing email sent", fields)
	case failed:
		w.env.Log.Error("Billing email could not be sent", fields)
	}
	return failure, w.rows.finish(ctx, r, v.status, v.reason, now)
}

// owner finds the account behind a customer. A known account that no longer
// exists was deleted, and gets no more email.
func (w worker) owner(ctx context.Context, userID string, c customer) (*polar.User, error) {
	if userID == "" {
		external := ""
		if c.ExternalID != nil {
			external = *c.ExternalID
		}
		var err error
		userID, err = polar.ResolveOwner(ctx, w.users, bson.M{"kind": "customer", "provider": "polar", "id": c.ID}, external, "")
		if err != nil || userID == "" {
			return nil, err
		}
	}
	id, err := bson.ObjectIDFromHex(userID)
	if err != nil {
		return nil, nil
	}
	return w.users.FindByID(ctx, id, false)
}

type recipient struct {
	to, site string
	params   email.BillingParams
}

func (w worker) recipient(u *polar.User, c customer) recipient {
	r := recipient{to: strings.TrimSpace(c.Email), site: w.mail.DashboardURL()}
	if r.to == "" {
		r.to, _ = u.Email.StringValueOK()
	}
	account, _ := u.TwitchAccount()
	if account.Name != "" {
		r.site += "/" + strings.ToLower(account.Name)
	}
	r.params = email.BillingParams{Name: account.Name, Language: u.Language, Now: w.env.Clock.Now().UTC(),
		ManageURL: r.site + "/profile#plan", SettingsURL: r.site + "/profile#renewal-reminder"}
	return r
}

func (r *recipient) plan(s subscription) {
	tier := billing.PlanTier(s.ProductID)
	r.params.Plan = map[string]string{billing.Pro: "Pro", billing.Premium: "Premium"}[tier]
	r.params.Credits = billing.CreditLimit(tier)
	r.params.Yearly = s.Interval == "year"
	r.params.Start, r.params.End = s.PeriodStart, s.PeriodEnd
	switch { // Polar may leave it out once a plan has ended
	case !s.PeriodEnd.IsZero():
	case r.params.Yearly:
		r.params.End = s.PeriodStart.AddDate(1, 0, 0)
	default:
		r.params.End = s.PeriodStart.AddDate(0, 1, 0)
	}
}

func (r *recipient) card(p payment) {
	switch {
	case p.Method == "card" && p.Metadata.Last4 != "":
		r.params.Card, r.params.Last4 = brand(p.Metadata.Brand), p.Metadata.Last4
	case p.Method != "" && p.Method != "card":
		r.params.Card = brand(p.Method)
	}
}

// brand turns Stripe's "american_express" or "link" into a name.
func brand(s string) string {
	switch s = strings.ToLower(s); s {
	case "":
		return "Card"
	case "amex", "american_express":
		return "American Express"
	case "paypal":
		return "PayPal"
	}
	words := strings.Split(s, "_")
	for i, word := range words {
		if word != "" {
			words[i] = strings.ToUpper(word[:1]) + word[1:]
		}
	}
	return strings.Join(words, " ")
}

func (w worker) send(ctx context.Context, r *row, m email.Message, name string) (verdict, error) {
	m.IdempotencyKey = r.Key
	if r.TriedAt.IsZero() {
		r.TriedAt = w.env.Clock.Now().UTC()
	}
	_, err := w.mail.Send(ctx, m)
	var refused *email.HTTPError
	// The same key with other content: an earlier attempt already went out.
	if errors.As(err, &refused) && refused.Status == 409 && refused.Name == "invalid_idempotent_request" {
		err = nil
	}
	return verdict{status: sent, reason: name}, err
}

const waitingForGift = "waiting for the gift credits"

// order writes about one paid order.
func (w worker) order(ctx context.Context, r *row, mem memory) (verdict, error) {
	o, err := w.polar.order(ctx, r.OrderID)
	if err != nil {
		return verdict{}, err
	}
	if o.Status != "paid" {
		return skip("order is " + o.Status)
	}
	var polarSwitches []string
	switch o.Reason {
	case "subscription_cycle":
		// Polar does not say which of the two it used, so both must be off.
		polarSwitches = []string{cycled, afterTrial}
	case "subscription_create":
		polarSwitches = []string{confirmed}
	case "purchase":
		polarSwitches = []string{purchased}
	default:
		return skip("left to Polar: " + o.Reason)
	}
	if o.ProductID == billing.FreeProductID {
		return skip("free plan")
	}
	if !mem.ours(r.OccurredAt, polarSwitches...) {
		return skip("polar sends it")
	}
	u, err := w.owner(ctx, r.UserID, o.Customer)
	if err != nil {
		return verdict{}, err
	}
	if u == nil {
		return skip(noAccount)
	}
	to := w.recipient(u, o.Customer)
	to.params.Charge = o.charge()
	usage := to.site + "/usage"

	if o.Reason == "purchase" {
		paid := slices.IndexFunc(gifts.Pairs, func(p gifts.Pair) bool { return p.ProductID == o.ProductID })
		free := slices.IndexFunc(gifts.Pairs, func(p gifts.Pair) bool { return p.FulfillmentProductID == o.ProductID })
		switch {
		case free >= 0:
			g, err := w.rows.gift(ctx, "fulfillmentOrderId", o.ID)
			if err != nil {
				return verdict{}, err
			}
			if g == nil || g.DeliveredAt.IsZero() {
				return later(5*time.Minute, waitingForGift)
			}
			to.params.Credits, to.params.Buyer, to.params.Permanent = g.Credits, g.BuyerLogin, true
			return w.send(ctx, r, email.RenderGiftReceived(w.mail.From(), to.to, to.params, usage), "gift received")
		case paid >= 0:
			g, err := w.rows.gift(ctx, "paidOrderId", o.ID)
			if err != nil {
				return verdict{}, err
			}
			if g == nil {
				return later(5*time.Minute, "waiting for the gift record")
			}
			to.params.Credits, to.params.Recipient, to.params.Permanent = g.Credits, g.RecipientName, true
		default:
			to.params.Credits, to.params.Permanent, err = w.polar.packCredits(ctx, o.ProductID)
			if err != nil {
				return verdict{}, err
			}
			if to.params.Credits == 0 || o.Subtotal == 0 {
				return skip("not a credit pack sale")
			}
		}
		to.params.Product = o.ProductInfo.Name
	} else {
		o.Subscribed.ProductID = o.ProductID // the plan may have changed since
		to.plan(o.Subscribed)
		if to.params.Plan == "" {
			return skip("unknown plan")
		}
	}

	if o.Reason == "subscription_create" && o.Subscribed.TrialEnd.After(r.OccurredAt) {
		if o.Subscribed.Currency == "" {
			o.Subscribed.Currency = o.Currency
		}
		if to.params.Charge, err = w.polar.preview(ctx, o.Subscribed); err != nil {
			return verdict{}, err
		}
		to.params.End = o.Subscribed.TrialEnd
		if !o.Subscribed.TrialStart.IsZero() {
			to.params.Start = o.Subscribed.TrialStart
		}
		return w.send(ctx, r, email.RenderTrialStarted(w.mail.From(), to.to, to.params), "trial started")
	}
	if o.Reason != "purchase" && o.Subtotal == 0 {
		return skip("nothing charged")
	}

	if r.InvoiceSince.IsZero() {
		r.InvoiceSince = w.env.Clock.Now().UTC()
	}
	pdf, err := w.polar.invoice(ctx, o, &r.InvoiceAsked)
	if pdf == nil && !errors.Is(err, errNoInvoice) && w.env.Clock.Now().Sub(r.InvoiceSince) < invoiceWait {
		return later(time.Minute, "waiting for the invoice")
	}
	if ctx.Err() != nil {
		return verdict{}, ctx.Err()
	}
	to.params.Invoice = pdf != nil
	if o.Due > 0 {
		to.card(w.polar.orderCard(ctx, o.ID))
	}
	var m email.Message
	name := "plan payment"
	switch {
	case o.Reason == "purchase":
		m, name = email.RenderCreditPack(w.mail.From(), to.to, to.params, usage), "credit pack"
	case o.Reason == "subscription_create" && o.Due == 0:
		m, name = email.RenderPlanStartedFree(w.mail.From(), to.to, to.params), "plan started, nothing due"
	default:
		m = email.RenderPlanPayment(w.mail.From(), to.to, to.params)
	}
	if pdf != nil {
		m.Attachments = []email.Attachment{{Filename: "DomDimaBot-invoice.pdf", Content: pdf}}
	}
	return w.send(ctx, r, m, name)
}

// failed writes about a renewal Polar could not charge, if it is still unpaid.
func (w worker) failed(ctx context.Context, r *row, mem memory, org settings) (verdict, error) {
	if !mem.ours(r.OccurredAt, declined) {
		return skip("polar sends it")
	}
	s, err := w.polar.subscription(ctx, r.SubscriptionID)
	if err != nil {
		return verdict{}, err
	}
	if s.Status != "past_due" {
		return skip("subscription is " + s.Status)
	}
	u, err := w.owner(ctx, r.UserID, s.Customer)
	if err != nil {
		return verdict{}, err
	}
	if u == nil {
		return skip(noAccount)
	}
	o, err := w.polar.unpaidOrder(ctx, s.ID)
	if err != nil {
		return verdict{}, err
	}
	if o == nil || o.Due == 0 {
		return later(10*time.Minute, "waiting for the unpaid order")
	}
	to := w.recipient(u, s.Customer)
	to.plan(s)
	if to.params.Plan == "" {
		return skip("unknown plan")
	}
	to.params.Charge = o.charge()
	to.params.FailedAt = s.PastDueAt
	if s.PastDueAt.IsZero() {
		to.params.FailedAt = r.OccurredAt
	}
	to.params.GraceEnd = to.params.FailedAt.AddDate(0, 0, org.graceDays)
	to.params.FixBefore = to.params.FailedAt.Add(dunningPeriod)
	to.params.NextTry = o.NextTry
	to.card(w.polar.orderCard(ctx, o.ID))
	return w.send(ctx, r, email.RenderPaymentFailed(w.mail.From(), to.to, to.params), "payment failed")
}

// reminder checks the plan again right before writing about its renewal.
func (w worker) reminder(ctx context.Context, r *row, mem memory) (verdict, error) {
	if !r.PeriodEnd.After(w.env.Clock.Now()) {
		return skip("too late")
	}
	s, err := w.polar.subscription(ctx, r.SubscriptionID)
	if err != nil {
		return verdict{}, err
	}
	if !s.renewing() || s.PeriodEnd.Unix() != r.PeriodEnd.Unix() {
		return skip("no longer renews then")
	}
	if s.Interval == "year" && !mem.ours(r.OccurredAt, longCycles) {
		return skip("polar sends it")
	}
	u, err := w.owner(ctx, r.UserID, s.Customer)
	if err != nil {
		return verdict{}, err
	}
	if u == nil {
		return skip(noAccount)
	}
	charge, err := w.polar.preview(ctx, s)
	if err != nil {
		return verdict{}, err
	}
	if charge.Total <= 0 {
		return skip("nothing due")
	}
	to := w.recipient(u, s.Customer)
	if s.Pending != nil && s.Pending.ProductID != "" {
		s.ProductID = s.Pending.ProductID
	}
	to.plan(s)
	if to.params.Plan == "" {
		return skip("unknown plan")
	}
	to.params.Charge = charge
	to.card(w.polar.savedCard(ctx, s.Customer))
	return w.send(ctx, r, email.RenderRenewalReminder(w.mail.From(), to.to, to.params), "renewal reminder")
}

// welcome greets a streamer who activated the bot, or sends the owner's test copy.
func (w worker) welcome(ctx context.Context, r *row) (verdict, error) {
	p := email.WelcomeParams{StreamerName: "Streamer", DashboardURL: w.mail.DashboardURL(), DiscountCode: w.env.Vars.Get("DEFAULT_DISCOUNT_CODE")}
	if t := r.Test; t != nil {
		if strings.TrimSpace(t.To) == "" {
			return skip("no email address")
		}
		p.Language, p.Theme = t.Language, t.Theme
		m := email.RenderWelcome(w.mail.From(), t.To, p)
		m.Subject = "[TEST] " + m.Subject
		return w.send(ctx, r, m, "test")
	}
	id, err := bson.ObjectIDFromHex(r.UserID)
	if err != nil {
		return skip(noAccount)
	}
	u, err := w.users.FindByID(ctx, id, false)
	if err != nil {
		return verdict{}, err
	}
	if u == nil {
		return skip(noAccount)
	}
	account, _ := u.TwitchAccount()
	to, _ := u.Email.StringValueOK()
	if to = strings.TrimSpace(to); to == "" {
		to = strings.TrimSpace(account.Email)
	}
	if to == "" {
		return skip("no email address")
	}
	if account.Name != "" {
		p.StreamerName = account.Name
	}
	p.Language = u.Language
	return w.send(ctx, r, email.RenderWelcome(w.mail.From(), to, p), "welcome")
}

func delay(out *core.Outcome) time.Duration {
	if out != nil && out.Ready && !out.Failed {
		return 0
	}
	return time.Minute
}

func Run(ctx context.Context, env *core.Env) error {
	return core.Run(ctx, env, core.Spec{
		Name: "billing-emails", Prefix: "billing_emails", BatchMetric: "batch_emails",
		DryRun:    "Billing emails: renewal reminders, payments, failed payments, credit packs and gifts, each sent once while Polar's own email for it is off; also the welcome email",
		OnFailure: core.Retry, Watchdog: 10 * time.Minute,
		Setup: func(stop context.Context) (core.Runtime, error) {
			db, err := env.Mongo.Database(stop, "billing-emails")
			if err != nil {
				return core.Runtime{}, err
			}
			rows := mongoStore{db}
			health := func(ctx context.Context) (core.Health, error) { return rows.health(ctx) }
			if env.Vars.Get("POLARSH_OAT") == "" || env.Vars.Get("RESEND_API_KEY") == "" {
				env.Log.Warn("Billing emails are off: Polar or Resend is not configured", core.Fields{"worker": "billing_emails"})
				idle := func(context.Context) (core.Outcome, error) { return core.Outcome{}, nil }
				return core.Runtime{Pass: idle, Delay: delay, Health: health}, nil
			}
			w := worker{env, rows, polar.New(env, "billing-emails").Users, polarAPI{env, billing.New(env)}, email.New(env), stop}
			return core.Runtime{Pass: w.pass, Delay: delay, Health: health}, nil
		},
	})
}
