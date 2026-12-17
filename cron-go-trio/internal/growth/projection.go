package growth

import (
	"math"
	"strings"
	"time"
	"unicode/utf8"

	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// Gift purchases count for the buyer. Fulfillment products and free plans
// are deliberately absent. Never infer a product from the amount.
var products = map[string]string{
	"55c8d1d0-5cb8-405c-bcf2-d8dbb9ba0134": "premium",
	"1468eea1-7ad0-40d2-b828-4d4cd6b4abdc": "pro",
	"45c32959-3fa2-41a6-855c-bbeafcf9ce3c": "pack",
	"2f446a84-69a9-42f6-96ed-6be2b31fdf0c": "pack",
	"4315e89b-bf47-4ddd-a889-e6be6056853d": "pack",
	"44d391d1-8952-408d-ad51-06200404d3ad": "pack",
	"44a6baba-e057-4af7-82c4-ec8ddd528913": "pack",
	"ac85860a-dee1-4399-9c32-932229d112c1": "pack",
	"6e0c530d-affc-44be-a51b-e11453ef1fa7": "pack",
	"815d0efe-1d23-4fca-8762-ae3a9253b0bc": "pack",
	"7d0d5f0e-102a-4255-abf3-6f379e2da4ce": "pack",
}

const polarTypes = "billing.order.paid billing.subscription.updated provider.polar.subscription.created provider.polar.subscription.active provider.polar.subscription.canceled provider.polar.subscription.uncanceled provider.polar.subscription.past_due provider.polar.subscription.revoked"

type ownerKey struct{ channel, customer, pinned string }
type owner struct{ id, plan string }
type projection struct {
	source, skip, subscription string
	at                         time.Time
	key                        ownerKey
	receipt                    []string
	draft                      M
}

func skip(reason string) projection { return projection{skip: reason} }

func first(values ...any) any {
	for _, v := range values {
		if v != nil {
			return v
		}
	}
	return nil
}

func lifecycle(sub M, period, at time.Time) string {
	end := doc.Time(sub["endedAt"])
	status := text(sub["status"])
	if !in(status, "active trialing past_due unpaid canceled") {
		return ""
	}
	if !end.IsZero() && !end.After(at.Add(time.Minute)) {
		return "ended"
	}
	switch status {
	case "active":
		if sub["cancelAtPeriodEnd"] == true {
			return "canceling"
		}
	case "unpaid":
		return "past_due"
	case "canceled":
		if !end.IsZero() || period.After(at) {
			return "canceling"
		}
		return "ended"
	}
	return status
}

func projectPolar(row M, cutoff time.Time) projection {
	kind := text(row["type"])
	if !in(kind, polarTypes) {
		return skip("ignored")
	}
	at, eventKey := doc.Time(row["occurredAt"]), text(row["eventKey"])
	subject, p := doc.Map(row["subject"]), doc.Map(row["payload"])
	customer := text(subject["id"])
	if at.IsZero() || eventKey == "" || p == nil || subject["provider"] != "polar" || subject["kind"] != "customer" || customer == "" {
		return skip("invalid")
	}
	if at.Before(cutoff) {
		return skip("pre_cutoff")
	}
	pinned := strings.ToLower(text(row["ownerUserId"]))
	if !lowerHex(pinned, 24) {
		pinned = ""
	}
	draft := M{}
	result := projection{source: "polar", key: ownerKey{customer: customer, pinned: pinned}, at: at, receipt: []string{"journal", eventKey}, draft: draft}
	sub := p
	id, interval, period := p["subscriptionId"], p["cadence"], p["periodEnd"]
	var count any
	paid := kind == "billing.order.paid"
	if paid || kind == "billing.subscription.updated" {
		if p["customerId"] != customer {
			return skip("invalid")
		}
	} else {
		sub = doc.Map(p["providerData"])
		if first(sub["customerId"], doc.Map(sub["customer"])["id"]) != customer {
			return skip("invalid")
		}
		id, interval, count = sub["id"], sub["recurringInterval"], sub["recurringIntervalCount"]
		period = sub["currentPeriodEnd"]
		if sub["status"] == "canceled" {
			period = first(sub["endsAt"], sub["endedAt"], period)
		} else if sub["cancelAtPeriodEnd"] == true {
			period = first(period, sub["endsAt"])
		}
	}
	product := products[text(sub["productId"])]
	amount := number(sub["amount"])
	if paid {
		order := text(p["orderId"])
		if order == "" || p["paid"] != true {
			return skip("invalid")
		}
		if product == "" {
			return skip("ignored")
		}
		if _, ok := p["totalAmount"]; !ok {
			return skip("unpriced")
		}
		amount = number(p["totalAmount"])
		if math.Trunc(amount) != amount || amount < 0 || amount > 9007199254740991 {
			return skip("invalid")
		}
		if amount == 0 {
			return skip("zero_amount")
		}
		result.receipt = []string{"order", order}
		draft["type"] = "subscription_paid"
	} else if product == "" || product == "pack" {
		return skip("ignored")
	}
	if amount > 0 && amount <= 1e9 && math.Trunc(amount) == amount && strings.EqualFold(text(sub["currency"]), "usd") {
		draft["amount_cents"] = int64(amount)
	}
	if product == "pack" {
		draft["type"] = "pack_paid"
		return result
	}
	result.subscription = text(id)
	if result.subscription == "" {
		return skip("invalid")
	}
	switch interval {
	case "month", "monthly":
		draft["cadence"] = "monthly"
	case "year", "yearly":
		draft["cadence"] = "yearly"
	default:
		return skip("invalid")
	}
	if count != nil && number(count) != 1 {
		return skip("ignored")
	}
	draft["plan"] = product
	until := doc.Time(period)
	if !until.IsZero() {
		draft["period_end"] = iso(until)
	}
	if !paid {
		status := lifecycle(sub, until, at)
		if status == "" {
			return skip("ignored")
		}
		draft["type"], draft["status"] = "subscription_state", status
	}
	return result
}

func usageFeature(r M) string {
	if r["source"] == "moderation" || r["operation"] == "contextual_moderation" {
		return "moderation"
	}
	switch r["category"] {
	case "tts":
		return "tts"
	case "ai_chat", "ai_agent", "memory":
		return "ai"
	case "clip_recommendation":
		return "clips"
	}
	return "other"
}

func grantKind(v any) string {
	switch v {
	case "purchased_pack":
		return "pack"
	case "subscription_credits", "monthly_reset", "activation":
		return "plan"
	}
	return "other"
}

func nearest(n float64) float64 {
	// Halfway values go toward positive infinity, including negative grants.
	a := math.Floor(n)
	if n-a >= 0.5 {
		return a + 1
	}
	return a
}

func projectUsage(r M, cutoff time.Time) projection {
	at := doc.Time(r["occurredAt"])
	channel, customer, entry := text(r["channelID"]), text(r["customerId"]), text(r["entryId"])
	raw := number(r["credits"])
	if at.IsZero() || channel == "" || customer == "" || entry == "" || math.IsNaN(raw) || math.IsInf(raw, 0) {
		return skip("invalid")
	}
	if at.Before(cutoff) {
		return skip("pre_cutoff")
	}
	if channel == "698614112" {
		return skip("bot")
	}
	credits := nearest(raw)
	if math.Abs(credits) > 1e12 {
		return skip("invalid")
	}
	draft := M{"credits": int64(math.Abs(credits))}
	switch {
	case r["entryKind"] == "usage" && credits >= 0:
		draft["type"], draft["feature"] = "usage", usageFeature(r)
		usd := number(r["costUsd"])
		if usd >= 0 && !math.IsInf(usd, 0) {
			if nanos := nearest(usd * 1e9); nanos <= 1e14 {
				draft["cost_nanos"] = int64(nanos)
			}
		} else if r["model"] == "kokoro-82m/self-hosted" {
			draft["cost_nanos"] = int64(0)
		}
	case r["entryKind"] != "adjustment" && r["entryKind"] != "usage":
		return skip("invalid")
	case credits < 0:
		draft["type"], draft["kind"] = "grant", grantKind(r["adjustmentType"])
	case credits > 0:
		draft["type"] = "debit"
	default:
		return skip("ignored")
	}
	return projection{source: "usage", at: at, key: ownerKey{channel: channel, customer: customer}, receipt: []string{"receipt", channel, customer, entry}, draft: draft}
}

func validPart(s string) bool {
	return s != "" && utf8.ValidString(s) && utf8.RuneCountInString(s) <= 1024
}

func (p projection) finalize(key string, user owner) (string, error) {
	for _, part := range p.receipt {
		if !validPart(part) {
			return "", invalidEvent
		}
	}
	if !validID(user.id, 512) || len(p.receipt) == 0 {
		return "", invalidEvent
	}
	e := bson.M{"creator_ref": mac(key, "creator", user.id), "plan": user.plan, "occurred_at": iso(p.at)}
	for k, v := range p.draft {
		e[k] = v
	}
	parts := append([]string{text(e["type"]), p.source}, p.receipt...)
	e["event_id"] = mac(key, "commercial/event", parts...)[:32]
	if p.subscription != "" {
		if !validPart(p.subscription) {
			return "", invalidEvent
		}
		e["subscription_ref"] = mac(key, "commercial/subscription", "polar", p.subscription)
	}
	return serialize(e)
}
