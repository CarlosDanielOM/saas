package billingemails

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"dimacron/internal/billing"
	"dimacron/internal/core"
	"dimacron/internal/email"
	"dimacron/internal/polar"
	"go.mongodb.org/mongo-driver/v2/bson"
)

const (
	ownerID = "65f000000000000000000001"
	packID  = "aaaaaaaa-0000-4000-8000-000000000001"
)

type obj = map[string]any

type mail struct {
	key, to, subject, text string
	pdf                    bool
}

// world is a fake Polar, Resend, journal and clock.
type world struct {
	core.RealClock
	t        *testing.T
	now      time.Time
	on       map[string]bool // Polar switches that are on
	resend   []int           // statuses to answer first, then 200
	name     string          // Resend error name
	answers  map[string]any  // path to JSON body, or an int status
	posts    int
	mails    []mail
	user     *polar.User
	journal  []event
	rows     map[string]*row
	gifts    map[string]*gift
	mem      memory
	reasons  map[string]string
	pdfAuth  string
	settings int
}

func (w *world) Now() time.Time          { return w.now }
func (*world) Info(string, core.Fields)  {}
func (*world) Warn(string, core.Fields)  {}
func (*world) Error(string, core.Fields) {}
func (w *world) Do(r *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	path := strings.TrimSuffix(r.URL.Path, "/")
	switch {
	case r.URL.Host == "api.resend.com":
		var m email.Message
		if err := json.NewDecoder(r.Body).Decode(&m); err != nil {
			w.t.Fatal(err)
		}
		if len(w.resend) > 0 {
			status := w.resend[0]
			w.resend = w.resend[1:]
			rec.WriteHeader(status)
			fmt.Fprintf(rec, `{"name":%q}`, w.name)
			break
		}
		w.mails = append(w.mails, mail{r.Header.Get("Idempotency-Key"), m.To[0], m.Subject, m.Text, len(m.Attachments) == 1})
		io.WriteString(rec, `{"id":"1"}`)
	case r.URL.Host == "files.test":
		w.pdfAuth = r.Header.Get("Authorization")
		io.WriteString(rec, "%PDF-1.7 test")
	case path == "/v1/organizations":
		if w.settings != 0 {
			rec.WriteHeader(w.settings)
			break
		}
		flags := obj{}
		for _, name := range switches {
			flags[name] = w.on[name]
		}
		json.NewEncoder(rec).Encode(obj{"items": []any{obj{"customer_email_settings": flags, "subscription_settings": obj{"benefit_revocation_grace_period": 2}}}})
	default:
		if r.Method == http.MethodPost {
			w.posts++
			path = "POST " + path
		}
		switch a := w.answers[path].(type) {
		case nil:
			rec.WriteHeader(http.StatusNotFound)
		case int:
			rec.WriteHeader(a)
		default:
			json.NewEncoder(rec).Encode(a)
		}
	}
	return rec.Result(), nil
}

func (w *world) memory(context.Context) (memory, error)             { return w.mem, nil }
func (w *world) remember(_ context.Context, m memory) error         { w.mem = m; return nil }
func (w *world) events(context.Context, time.Time) ([]event, error) { return w.journal, nil }
func (w *world) add(_ context.Context, r row) error {
	if w.rows[r.Key] == nil {
		w.rows[r.Key] = &r
	}
	return nil
}
func (w *world) claim(_ context.Context, now time.Time, welcome bool) (*row, error) {
	for _, r := range w.rows {
		if r.Status == pending && !r.NextAttemptAt.After(now) && welcome == (r.Kind == kindWelcome) {
			r.Attempts++
			r.NextAttemptAt = now.Add(lease)
			c := *r
			return &c, nil
		}
	}
	return nil, nil
}
func (w *world) retry(_ context.Context, r *row, at time.Time, reason string) error {
	kept := w.rows[r.Key]
	kept.NextAttemptAt, kept.InvoiceAsked, kept.InvoiceSince, kept.TriedAt = at, r.InvoiceAsked, r.InvoiceSince, r.TriedAt
	w.reasons[r.Key] = reason
	return nil
}
func (w *world) finish(_ context.Context, r *row, status, reason string, _ time.Time) error {
	w.rows[r.Key].Status = status
	w.reasons[r.Key] = reason
	return nil
}
func (w *world) gift(_ context.Context, field, id string) (*gift, error) {
	return w.gifts[field+id], nil
}
func (w *world) health(context.Context) (map[string]any, error) { return nil, nil }

type fakeUsers struct {
	polar.Users
	w *world
}

func (f fakeUsers) FindByID(_ context.Context, id bson.ObjectID, _ bool) (*polar.User, error) {
	if f.w.user != nil && f.w.user.ID == id {
		return f.w.user, nil
	}
	return nil, nil
}
func (f fakeUsers) FindLinked(context.Context, string) (*polar.User, error) { return f.w.user, nil }

func newWorld(t *testing.T) *world {
	id, _ := bson.ObjectIDFromHex(ownerID)
	return &world{t: t, now: at("2027-01-11T16:00:00Z"), on: map[string]bool{}, answers: map[string]any{}, rows: map[string]*row{}, gifts: map[string]*gift{}, reasons: map[string]string{},
		user: &polar.User{ID: id, Language: "en", Accounts: []polar.Account{{Type: "twitch", ID: "1", Name: "MikaPlays"}}}}
}

func at(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

func (w *world) run() core.Outcome {
	w.t.Helper()
	env := &core.Env{Vars: core.MapVars{"POLARSH_OAT": "polar-token", "RESEND_API_KEY": "resend"}, Clock: w, HTTP: w, Log: w}
	out, err := worker{env, w, fakeUsers{w: w}, polarAPI{env, billing.New(env)}, email.New(env), context.Background()}.pass(context.Background())
	if err != nil {
		w.t.Fatal(err)
	}
	return out
}

func (w *world) start() *world { w.run(); w.now = w.now.Add(time.Minute); return w }

func sub(status, end string) obj {
	return obj{"id": "s1", "status": status, "currency": "usd", "product_id": billing.PremiumProductID, "recurring_interval": "month",
		"current_period_start": "2027-01-11T15:57:00Z", "current_period_end": end, "past_due_at": "2027-01-11T16:00:30Z", "trial_end": nil,
		"customer": obj{"id": "c1", "external_id": ownerID, "email": "mika@example.test", "default_payment_method_id": "pm1"}}
}

func paidOrder(reason, product string, subtotal, due int) obj {
	return obj{"id": "o1", "status": "paid", "paid": true, "billing_reason": reason, "currency": "usd", "product_id": product, "is_invoice_generated": true,
		"subtotal_amount": subtotal, "discount_amount": subtotal - due, "tax_amount": 0, "due_amount": due, "next_payment_attempt_at": nil,
		"customer": sub("", "2027-02-11T15:57:00Z")["customer"], "subscription": sub("active", "2027-02-11T15:57:00Z"), "product": obj{"name": "Pack"}}
}

func (w *world) pay(o obj) {
	w.answers["/v1/orders/o1"] = o
	w.answers["/v1/orders/o1/invoice"] = obj{"url": "https://files.test/i.pdf?sig=1"}
	w.answers["/v1/payments"] = obj{"items": []any{obj{"status": "succeeded", "method": "card", "method_metadata": obj{"brand": "visa", "last4": "4242"}}}}
	e := event{Type: orderPaid, OwnerID: ownerID, OccurredAt: w.now}
	e.Payload.OrderID = "o1"
	w.journal = []event{e}
}

func (w *world) expect(key, status, reason string, mails int) {
	w.t.Helper()
	r := w.rows[key]
	if r == nil || r.Status != status || !strings.Contains(w.reasons[key], reason) || len(w.mails) != mails {
		w.t.Fatalf("%s: row %+v reason %q, %d mails, want %s %q %d", key, r, w.reasons[key], len(w.mails), status, reason, mails)
	}
}

func TestPaidOrders(t *testing.T) {
	cases := map[string]struct {
		order   obj
		edit    func(*world, obj)
		subject string
		text    []string
		pdf     bool
	}{
		"renewal":    {paidOrder("subscription_cycle", billing.PremiumProductID, 600, 600), nil, "$6.00", []string{"Visa ending in 4242", "February 11", "/mikaplays/profile#plan"}, true},
		"zero":       {paidOrder("subscription_cycle", billing.ProProductID, 1500, 0), nil, "Pro", []string{"$0.00", "Your discount covers"}, true},
		"first zero": {paidOrder("subscription_create", billing.PremiumProductID, 600, 0), nil, "nothing to pay", []string{"Started"}, true},
		"on balance": {paidOrder("subscription_cycle", billing.PremiumProductID, 600, 0), func(_ *world, o obj) { o["discount_amount"] = 0 },
			"nothing to pay", []string{"Your balance covers", "From your balance: −$6.00"}, true},
		"debt": {paidOrder("subscription_cycle", billing.PremiumProductID, 600, 700), func(_ *world, o obj) { o["discount_amount"] = 0 },
			"$7.00", []string{"Earlier balance owed: $1.00"}, true},
		"pack on balance": {paidOrder("purchase", packID, 500, 0), func(_ *world, o obj) { o["discount_amount"] = 0 },
			"nothing to pay", []string{"From your balance: −$5.00"}, true},
		"no period end": {paidOrder("subscription_cycle", billing.PremiumProductID, 600, 600), func(_ *world, o obj) {
			o["subscription"].(obj)["current_period_end"] = nil
		}, "$6.00", []string{"January 11 to February 11"}, true},
		"credit pack": {paidOrder("purchase", packID, 500, 500), nil, "250,000", []string{"Never expire", "/mikaplays/usage"}, true},
		"trial": {paidOrder("subscription_create", billing.PremiumProductID, 0, 0), func(w *world, o obj) {
			o["subscription"].(obj)["trial_end"] = "2027-01-25T15:57:00Z"
			o["subscription"].(obj)["trial_start"] = "2027-01-11T15:57:00Z"
			o["subscription"].(obj)["current_period_end"] = nil
			w.answers["/v1/subscriptions/s1/charge-preview"] = obj{"subtotal_amount": 600, "discount_amount": 60, "tax_amount": 0, "due_amount": 540}
		}, "trial", []string{"14 free days", "$5.40", "January 25"}, false},
		"gift bought": {paidOrder("purchase", "815d0efe-1d23-4fca-8762-ae3a9253b0bc", 500, 500), func(w *world, _ obj) {
			w.gifts["paidOrderIdo1"] = &gift{Credits: 250_000, RecipientName: "LunaPlays"}
		}, "250,000", []string{"on its way to LunaPlays"}, true},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t).start()
			w.pay(c.order)
			w.answers["/v1/products/"+packID] = obj{"benefits": []any{obj{"type": "meter_credit", "properties": obj{"units": 250000, "rollover": true}}}}
			if c.edit != nil {
				c.edit(w, c.order)
			}
			w.run()
			w.now = w.now.Add(time.Minute)
			w.run() // the journal still returns the event
			w.expect("paid:o1", sent, "", 1)
			m := w.mails[0]
			if m.key != "paid:o1" || m.to != "mika@example.test" || m.pdf != c.pdf || !strings.Contains(m.subject, c.subject) {
				t.Fatalf("mail %+v", m)
			}
			for _, want := range c.text {
				if !strings.Contains(m.text, want) {
					t.Errorf("missing %q in\n%s", want, m.text)
				}
			}
			if w.pdfAuth != "" {
				t.Error("the Polar token reached the file host")
			}
		})
	}
}

func TestOrdersNotSent(t *testing.T) {
	for name, c := range map[string]struct {
		edit   func(*world, obj)
		reason string
	}{
		"polar still sends":     {func(w *world, _ obj) { w.on[cycled] = true }, "polar sends it"},
		"trial switch still on": {func(w *world, _ obj) { w.on[afterTrial] = true }, "polar sends it"},
		"before the switch":     {func(w *world, _ obj) { w.journal[0].OccurredAt = w.now.Add(-time.Hour) }, "polar sends it"},
		"plan change":           {func(_ *world, o obj) { o["billing_reason"] = "subscription_update" }, "left to Polar"},
		"free plan":             {func(_ *world, o obj) { o["product_id"] = billing.FreeProductID }, "free plan"},
		"refunded":              {func(_ *world, o obj) { o["status"] = "refunded" }, "refunded"},
		"deleted account":       {func(w *world, _ obj) { w.user = nil }, "no account"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t).start()
			o := paidOrder("subscription_cycle", billing.PremiumProductID, 600, 600)
			w.pay(o)
			c.edit(w, o)
			w.run()
			w.expect("paid:o1", skipped, c.reason, 0)
		})
	}
}

func TestInvoiceIsMadeThenWaitedForThenGivenUp(t *testing.T) {
	w := newWorld(t).start()
	o := paidOrder("subscription_cycle", billing.PremiumProductID, 600, 600)
	o["is_invoice_generated"] = false
	w.pay(o)
	w.answers["/v1/orders/o1/invoice"] = 404
	w.answers["POST /v1/orders/o1/invoice"] = obj{}
	for range 10 {
		w.run()
		w.expect("paid:o1", pending, "waiting for the invoice", 0)
		w.now = w.now.Add(time.Minute)
	}
	w.run()
	w.expect("paid:o1", sent, "plan payment", 1)
	if w.posts != 1 || w.mails[0].pdf || !strings.Contains(w.mails[0].text, "download your invoice") {
		t.Fatalf("posts %d, mail %+v", w.posts, w.mails[0])
	}
	w = newWorld(t).start()
	w.pay(o)
	w.answers["POST /v1/orders/o1/invoice"] = 422
	w.run()
	w.expect("paid:o1", sent, "plan payment", 1) // no pointless wait

	// Polar already made it: read it, also when the email is hours late.
	w = newWorld(t).start()
	w.pay(o)
	w.answers["/v1/orders/o1"] = 503
	w.run()
	w.now = w.now.Add(3 * time.Hour)
	w.answers["/v1/orders/o1"] = o
	w.answers["POST /v1/orders/o1/invoice"] = 500
	w.run()
	w.expect("paid:o1", pending, "waiting for the invoice", 0)
	w.answers["POST /v1/orders/o1/invoice"], w.now = 409, w.now.Add(2*time.Minute)
	w.run()
	w.expect("paid:o1", sent, "plan payment", 1)
	if !w.mails[0].pdf {
		t.Fatal("the invoice was left out")
	}
}

func TestGiftWaitsForItsCredits(t *testing.T) {
	w := newWorld(t).start()
	w.pay(paidOrder("purchase", "019b6291-80a0-4b31-bb09-feaaa9afe5eb", 0, 0))
	g := &gift{Credits: 250_000, BuyerLogin: "tomasdev"}
	w.gifts["fulfillmentOrderIdo1"] = g
	w.run()
	w.expect("paid:o1", pending, waitingForGift, 0)
	w.now = w.now.Add(50 * time.Hour) // longer than other emails may wait
	w.run()
	w.expect("paid:o1", pending, waitingForGift, 0)
	order := w.answers["/v1/orders/o1"]
	w.answers["/v1/orders/o1"], w.now = 503, w.now.Add(time.Hour) // a short outage must not end the wait
	w.run()
	w.expect("paid:o1", pending, "503", 0)
	w.answers["/v1/orders/o1"], w.resend = order, []int{500}
	g.DeliveredAt, w.now = w.now, w.now.Add(2*time.Hour)
	w.run()
	w.expect("paid:o1", pending, "500", 0)
	w.now = w.now.Add(2 * time.Hour)
	w.run()
	w.expect("paid:o1", sent, "gift received", 1)
	if !strings.Contains(w.mails[0].subject, "tomasdev sent you 250,000") {
		t.Fatal(w.mails[0].subject)
	}
}

func TestFailedPayment(t *testing.T) {
	begin := func() *world {
		w := newWorld(t).start()
		e := event{Type: pastDue, OwnerID: ownerID, OccurredAt: w.now}
		e.Payload.Data.ID, e.Payload.Data.CurrentPeriodStart = "s1", "2027-01-11T15:57:00.000Z"
		w.journal = []event{e, e}
		w.answers["/v1/subscriptions/s1"] = sub("past_due", "2027-02-11T15:57:00Z")
		o := paidOrder("subscription_cycle", billing.PremiumProductID, 600, 600)
		o["status"], o["paid"], o["next_payment_attempt_at"] = "pending", false, "2027-01-13T16:00:30Z"
		w.answers["/v1/orders"] = obj{"items": []any{o}}
		w.answers["/v1/payments"] = obj{"items": []any{obj{"status": "failed", "method": "link", "method_metadata": nil}}}
		return w
	}
	key := fmt.Sprintf("failed:s1:%d", at("2027-01-11T15:57:00Z").Unix())
	w := begin()
	w.run()
	w.expect(key, sent, "payment failed", 1)
	for _, want := range []string{"your payment method (Link)", "Update payment method", "January 13", "February 1"} {
		if !strings.Contains(w.mails[0].text, want) {
			t.Errorf("missing %q in\n%s", want, w.mails[0].text)
		}
	}
	w = begin()
	w.answers["/v1/subscriptions/s1"] = sub("active", "2027-02-11T15:57:00Z")
	w.run()
	w.expect(key, skipped, "active", 0)
	w = begin()
	w.on[declined] = true
	w.run()
	w.expect(key, skipped, "polar sends it", 0)
}

func TestReminderFollowsTheStreamersChoice(t *testing.T) {
	key := fmt.Sprintf("reminder:s1:%d", at("2027-01-11T15:57:00Z").Unix())
	begin := func(days int, s obj) *world {
		w := newWorld(t)
		w.user.ReminderDays = days
		w.answers["/v1/subscriptions"] = obj{"items": []any{s}, "pagination": obj{"max_page": 1}}
		w.answers["/v1/subscriptions/s1"] = s
		w.answers["/v1/subscriptions/s1/charge-preview"] = obj{"subtotal_amount": 600, "discount_amount": 0, "tax_amount": 0, "due_amount": 600}
		w.answers["/v1/customers/c1/payment-methods"] = obj{"items": []any{obj{"id": "pm1", "type": "card", "method_metadata": obj{"brand": "mastercard", "last4": "0005"}}}}
		return w
	}
	for days, first := range map[int]string{0: "2027-01-08T15:57:00Z", 3: "2027-01-08T15:57:00Z", 2: "2027-01-09T15:57:00Z", 1: "2027-01-10T15:57:00Z"} {
		w := begin(days, sub("active", "2027-01-11T15:57:00Z"))
		w.now = at(first).Add(-time.Minute)
		w.run()
		if len(w.rows) != 0 {
			t.Fatalf("%d days: too early", days)
		}
		for range 3 {
			w.now = w.now.Add(time.Hour)
			w.run()
		}
		w.expect(key, sent, "", 1)
		if m := w.mails[0]; !strings.Contains(m.subject, "renews on January 11") || !strings.Contains(m.text, "Mastercard ending in 0005") || !strings.Contains(m.text, "#renewal-reminder") {
			t.Fatalf("%+v", m)
		}
	}
	for name, edit := range map[string]func(obj){
		"canceling": func(s obj) { s["cancel_at_period_end"] = true },
		"pausing":   func(s obj) { s["pause_at_period_end"] = true },
		"trial":     func(s obj) { s["status"] = "trialing" },
		"free":      func(s obj) { s["product_id"] = billing.FreeProductID },
	} {
		s := sub("active", "2027-01-11T15:57:00Z")
		edit(s)
		w := begin(3, s)
		w.now = at("2027-01-09T00:00:00Z")
		w.run()
		if len(w.rows) != 0 {
			t.Errorf("%s: reminder planned", name)
		}
	}
	w := begin(3, sub("active", "2027-01-11T15:57:00Z"))
	w.now = at("2027-01-09T00:00:00Z")
	w.answers["/v1/subscriptions/s1/charge-preview"] = obj{"subtotal_amount": 1500, "discount_amount": 1500, "due_amount": 0}
	w.run()
	w.expect(key, skipped, "nothing due", 0)
	canceled := sub("active", "2027-01-11T15:57:00Z")
	canceled["cancel_at_period_end"] = true
	w = begin(3, sub("active", "2027-01-11T15:57:00Z"))
	w.now = at("2027-01-09T00:00:00Z")
	w.answers["/v1/subscriptions/s1"] = canceled // canceled since the list was read
	w.run()
	w.expect(key, skipped, "no longer renews", 0)
}

func TestResendAnswers(t *testing.T) {
	for _, c := range []struct {
		status             int
		name, want, reason string
	}{
		{409, "invalid_idempotent_request", sent, "plan payment"},
		{409, "concurrent_idempotent_requests", pending, "409"},
		{429, "rate_limit_exceeded", pending, "429"},
		{500, "", pending, "500"},
		{422, "validation_error", failed, "422"},
	} {
		w := newWorld(t).start()
		w.pay(paidOrder("subscription_cycle", billing.PremiumProductID, 600, 600))
		w.resend, w.name = []int{c.status}, c.name
		w.run()
		w.expect("paid:o1", c.want, c.reason, 0)
		if c.want == pending {
			w.now = w.now.Add(time.Minute)
			w.run()
			w.expect("paid:o1", sent, "", 1)
		}
	}
	// Never retry after Resend forgets the key.
	w := newWorld(t).start()
	w.pay(paidOrder("subscription_cycle", billing.PremiumProductID, 600, 600))
	for range 200 {
		w.resend = []int{500}
		w.run()
		w.now = w.now.Add(30 * time.Minute)
	}
	w.expect("paid:o1", failed, "500", 0)
}

func TestWelcome(t *testing.T) {
	begin := func(r row) *world {
		w := newWorld(t)
		r.Key, r.Kind, r.Status, r.NextAttemptAt, r.CreatedAt = "welcome:x", kindWelcome, pending, w.now, w.now
		w.rows[r.Key] = &r
		w.user.Accounts[0].Email = "mika@example.test"
		return w
	}
	w := begin(row{UserID: ownerID})
	w.resend = []int{500}
	w.run()
	w.expect("welcome:x", pending, "500", 0)
	w.now = w.now.Add(time.Minute)
	w.run()
	w.expect("welcome:x", sent, "welcome", 1)
	if m := w.mails[0]; m.to != "mika@example.test" || m.key != "welcome:x" || !strings.Contains(m.text, "MikaPlays") || !strings.Contains(m.text, "!commands") || strings.Contains(m.text, "Welcome gift") {
		t.Fatalf("%+v", m)
	}
	w = begin(row{UserID: ownerID})
	w.user = nil
	w.run()
	w.expect("welcome:x", skipped, noAccount, 0)
	w = begin(row{UserID: ownerID})
	w.user.Accounts[0].Email = ""
	w.run()
	w.expect("welcome:x", skipped, "no email address", 0)
	w = begin(row{Test: &testCopy{To: " "}})
	w.run()
	w.expect("welcome:x", skipped, "no email address", 0)
	w = begin(row{Test: &testCopy{To: "owner@example.test", Language: "es", Theme: "light"}})
	w.run()
	w.expect("welcome:x", sent, "test", 1)
	if m := w.mails[0]; m.to != "owner@example.test" || !strings.HasPrefix(m.subject, "[TEST] Te damos") {
		t.Fatalf("%+v", m)
	}
}

func TestUnreadableSettingsHoldBackOnlyBillingEmails(t *testing.T) {
	w := newWorld(t).start()
	w.rows["welcome:x"] = &row{Key: "welcome:x", Kind: kindWelcome, Status: pending, UserID: ownerID, NextAttemptAt: w.now, CreatedAt: w.now}
	w.user.Accounts[0].Email = "mika@example.test"
	w.pay(paidOrder("subscription_cycle", billing.PremiumProductID, 600, 600))
	w.settings = 403
	env := &core.Env{Vars: core.MapVars{"POLARSH_OAT": "x", "RESEND_API_KEY": "x"}, Clock: w, HTTP: w, Log: w}
	if _, err := (worker{env, w, fakeUsers{w: w}, polarAPI{env, billing.New(env)}, email.New(env), context.Background()}).pass(context.Background()); err == nil || len(w.mails) != 1 || w.mails[0].key != "welcome:x" {
		t.Fatalf("err %v, %d mails", err, len(w.mails))
	}
	w.settings = 0
	w.run()
	w.expect("paid:o1", sent, "", 2)
}
