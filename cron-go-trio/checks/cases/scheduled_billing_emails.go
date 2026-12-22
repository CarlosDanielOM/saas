package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"dimacron/checks/lab"
	"dimacron/internal/billing"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// billingMailbox fakes Polar, the invoice storage and Resend.
type billingMailbox struct {
	sync.Mutex
	answers map[string]any
	on      string // the one Polar email switch left on
	mails   map[string]string
	bad     error
}

func (m *billingMailbox) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	m.Lock()
	defer m.Unlock()
	path := strings.TrimSuffix(r.URL.Path, "/")
	switch auth := r.Header.Get("Authorization"); {
	case path == "/emails" && auth == "Bearer lab-resend":
		var body struct {
			To          []string `json:"to"`
			Subject     string   `json:"subject"`
			Attachments []struct {
				Content []byte `json:"content"`
			} `json:"attachments"`
		}
		key := r.Header.Get("Idempotency-Key")
		if json.NewDecoder(r.Body).Decode(&body) != nil || len(body.To) != 1 || body.To[0] != "streamer@example.test" || m.mails[key] != "" {
			m.bad = errors.Join(m.bad, errors.New("wrong or repeated email"))
		}
		m.mails[key] = body.Subject
		if len(body.Attachments) == 1 && strings.HasPrefix(string(body.Attachments[0].Content), "%PDF-") {
			m.mails[key] += " +pdf"
		}
		io.WriteString(w, `{"id":"lab"}`)
	case r.URL.Host == "files.example.test" && auth == "":
		io.WriteString(w, "%PDF-1.7 lab")
	case path == "/v1/organizations" && auth == "Bearer lab-polar":
		flags := bson.M{}
		for _, name := range []string{"subscription_confirmation", "subscription_cycled", "subscription_cycled_after_trial", "order_confirmation", "subscription_past_due", "subscription_renewal_reminder"} {
			flags[name] = name == m.on
		}
		_ = json.NewEncoder(w).Encode(bson.M{"items": []bson.M{{"customer_email_settings": flags, "subscription_settings": bson.M{"benefit_revocation_grace_period": 2}}}})
	case m.answers[path] != nil && auth == "Bearer lab-polar" && r.Method == http.MethodGet:
		_ = json.NewEncoder(w).Encode(m.answers[path])
	default:
		m.bad = errors.Join(m.bad, fmt.Errorf("unexpected %s %s", r.Method, path))
		w.WriteHeader(http.StatusNotFound)
	}
}

func scheduledBillingEmails(ctx context.Context, s *lab.Suite) error {
	b := billingCase{ctx, s}
	const rows = "billing_emails"
	box := &billingMailbox{mails: map[string]string{}, answers: map[string]any{"/v1/subscriptions": bson.M{"items": []bson.M{}, "pagination": bson.M{"max_page": 1}}}}
	keys := map[string]string{"POLARSH_OAT": "lab-polar", "RESEND_API_KEY": "lab-resend"}
	owner := bson.NewObjectID()
	event := func(id, kind string, payload bson.M) error {
		now := time.Now().UTC()
		_, err := s.DB.Collection("domain_events").InsertOne(ctx, bson.M{"eventKey": id, "source": "polar-webhook", "sourceEventId": id, "type": kind, "topic": "domain",
			"schemaVersion": 1, "ownerUserId": owner.Hex(), "occurredAt": now, "journaledAt": now, "expiresAt": now.Add(time.Hour), "payload": payload, "metadata": bson.M{}})
		return err
	}
	order := func(id string) error { return event(id, "billing.order.paid", bson.M{"orderId": id, "paid": true}) }

	// The real binary's first start must stay silent about the past.
	if err := order("old"); err != nil {
		return err
	}
	box.answers["/v1/orders/old"] = bson.M{"id": "old", "status": "paid", "paid": true, "billing_reason": "subscription_cycle", "product_id": billing.PremiumProductID}
	server := s.Server(box)
	if err := s.Once(ctx, map[string]string{"POLARSH_OAT": "lab-polar", "RESEND_API_KEY": "lab-resend", "POLARSH_API_BASE_URL": server.URL, "RESEND_API_BASE_URL": server.URL}); err != nil {
		return err
	}
	// The old order was looked up and left to Polar.
	if err := errors.Join(box.bad, b.index(rows, "key", true, false), b.index(rows, "status nextAttemptAt", false, false), b.index(rows, "userId", false, false), b.index(rows, "expiresAt", false, true),
		b.count(rows, bson.M{"key": "state", "scannedAt": bson.M{"$type": "date"}, "off.subscription_cycled": bson.M{"$type": "date"}}, 1),
		b.count(rows, bson.M{"key": "paid:old", "status": "skipped", "reason": "polar sends it"}, 1), b.count(rows, bson.M{"status": "sent"}, 0)); err != nil {
		return err
	}
	if _, err := s.DB.Collection(rows).DeleteOne(ctx, bson.M{"key": "paid:old"}); err != nil {
		return err
	}
	if _, err := s.DB.Collection("domain_events").DeleteOne(ctx, bson.M{"eventKey": "old"}); err != nil {
		return err
	}

	user := billingUser(owner, "901", billingCustomer, "premium", time.Now().UTC())
	user["billing_reminder_days"], user["email"] = 2, "streamer@example.test"
	if _, err := s.DB.Collection("users").InsertOne(ctx, user); err != nil {
		return err
	}
	start, end := time.Now().UTC().Truncate(time.Second), time.Now().UTC().Add(47*time.Hour).Truncate(time.Second)
	customer := bson.M{"id": billingCustomer, "external_id": owner.Hex(), "email": "streamer@example.test"}
	subscription := func(id, status string) bson.M {
		return bson.M{"id": id, "status": status, "currency": "usd", "product_id": billing.PremiumProductID, "recurring_interval": "month",
			"current_period_start": start, "current_period_end": end, "past_due_at": start, "customer": customer}
	}
	bill := func(id, status string) bson.M {
		return bson.M{"id": id, "status": status, "paid": status == "paid", "billing_reason": "subscription_cycle", "currency": "usd", "product_id": billing.PremiumProductID,
			"subtotal_amount": 600, "discount_amount": 0, "tax_amount": 0, "due_amount": 600, "is_invoice_generated": true, "customer": customer, "subscription": subscription("renews", "active")}
	}
	later := subscription("later", "active") // outside the two days this streamer chose
	later["current_period_end"] = time.Now().UTC().Add(60 * time.Hour)
	box.answers = map[string]any{
		"/v1/subscriptions":                       bson.M{"items": []bson.M{subscription("renews", "active"), later}, "pagination": bson.M{"max_page": 1}},
		"/v1/subscriptions/renews":                subscription("renews", "active"),
		"/v1/subscriptions/renews/charge-preview": bson.M{"subtotal_amount": 600, "discount_amount": 0, "tax_amount": 0, "due_amount": 600},
		"/v1/subscriptions/broke":                 subscription("broke", "past_due"),
		"/v1/orders":                              bson.M{"items": []bson.M{bill("unpaid", "pending")}},
		"/v1/orders/new":                          bill("new", "paid"),
		"/v1/orders/new/invoice":                  bson.M{"url": "https://files.example.test/invoice.pdf?sig=lab"},
		"/v1/orders/quiet":                        bill("quiet", "paid"),
		"/v1/payments":                            bson.M{"items": []bson.M{{"status": "succeeded", "method": "card", "method_metadata": bson.M{"brand": "visa", "last4": "4242"}}}},
	}
	if _, err := s.DB.Collection(rows).UpdateOne(ctx, bson.M{"key": "state"}, bson.M{"$unset": bson.M{"remindersAt": ""}}); err != nil {
		return err
	}
	if err := errors.Join(order("new"), event("past", "provider.polar.subscription.past_due",
		bson.M{"providerData": bson.M{"id": "broke", "currentPeriodStart": start.Format(time.RFC3339)}})); err != nil {
		return err
	}
	// The row the API adds when a streamer activates the bot (queueWelcomeEmail).
	now := time.Now().UTC()
	welcome := "welcome:" + owner.Hex()
	if _, err := s.DB.Collection(rows).InsertOne(ctx, bson.M{"key": welcome, "kind": "welcome", "userId": owner.Hex(), "status": "pending", "attempts": 0,
		"occurredAt": now, "nextAttemptAt": now, "createdAt": now, "expiresAt": now.Add(time.Hour)}); err != nil {
		return err
	}
	// The owner's test copy from the admin site (queueTestWelcomeEmail): the address must go once it is sent.
	const test = "welcome-test:lab"
	if _, err := s.DB.Collection(rows).InsertOne(ctx, bson.M{"key": test, "kind": "welcome", "status": "pending", "attempts": 0, "occurredAt": now, "nextAttemptAt": now, "createdAt": now,
		"expiresAt": now.Add(time.Hour), "test": bson.M{"to": "streamer@example.test", "language": "es", "theme": "light"}}); err != nil {
		return err
	}
	failure, reminder := fmt.Sprintf("failed:broke:%d", start.Unix()), fmt.Sprintf("reminder:renews:%d", end.Unix())
	for range 2 { // the second pass reads the same events again
		if err := s.Injected(ctx, keys, box); err != nil {
			return err
		}
	}
	if box.bad != nil {
		return box.bad
	}
	if len(box.mails) != 5 || !strings.HasPrefix(box.mails[test], "[TEST] ") || !strings.Contains(box.mails[welcome], "DomDimaBot") || !strings.HasSuffix(box.mails["paid:new"], "+pdf") || box.mails[failure] == "" || box.mails[reminder] == "" {
		return fmt.Errorf("unexpected emails for keys: %d sent", len(box.mails))
	}
	if err := errors.Join(b.count(rows, bson.M{"status": "sent", "userId": owner.Hex(), "attempts": 1, "expiresAt": bson.M{"$type": "date"}}, 4),
		b.count(rows, bson.M{"key": test, "status": "sent", "test": bson.M{"$exists": false}}, 1),
		b.count(rows, bson.M{"status": "pending"}, 0), b.count(rows, bson.M{}, 6)); err != nil {
		return err
	}

	// While Polar's switch is on, that email is Polar's.
	box.on = "subscription_cycled_after_trial"
	if err := errors.Join(order("quiet"), s.Injected(ctx, keys, box)); err != nil {
		return err
	}
	return errors.Join(box.bad, b.count(rows, bson.M{"key": "paid:quiet", "status": "skipped", "reason": "polar sends it"}, 1), b.count(rows, bson.M{"status": "sent"}, 5))
}
