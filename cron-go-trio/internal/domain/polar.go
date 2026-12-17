package domain

import (
	"regexp"
	"strings"
)

var currency = regexp.MustCompile(`^[a-z]{3}$`)

func validatePolar(e Event, original string) error {
	p, m, s := e.Payload, e.Metadata, e.Subject
	mapped := map[string]string{"order.paid": "billing.order.paid", "subscription.updated": "billing.subscription.updated", "customer.state_changed": "billing.customer.state.changed"}[original]
	if e.Topic != "domain" || e.ChannelID != "" || e.StreamID != "" || s["provider"] != "polar" || !optional(m, text, "externalCustomerId", "legacyTwitchChannelId") {
		return invalid("invalid Polar identity")
	}
	if mapped == "" {
		data := doc(p["providerData"])
		customer := doc(data["customer"])
		if e.Type != "provider.polar."+original || m["unmapped"] != true || !text(data["id"]) || data["customer"] != nil && customer == nil {
			return invalid("Polar providerData")
		}
		id := data["customerId"]
		if id != nil && customer["id"] != nil && (!text(id) || str(id) != str(customer["id"])) {
			return invalid("Polar customer identities mismatch")
		}
		if id == nil {
			id = customer["id"]
		}
		if strings.HasPrefix(original, "customer.") {
			id = data["id"]
		}
		kind := "customer"
		if id == nil {
			id = data["id"]
			kind = "resource"
		}
		if !text(id) || s["kind"] != kind || s["id"] != str(id) {
			return invalid("Polar providerData/subject mismatch")
		}
		return nil
	}
	if e.Type != mapped || has(m, "unmapped") && m["unmapped"] != false || !text(p["customerId"]) || s["kind"] != "customer" || s["id"] != str(p["customerId"]) {
		return invalid("Polar customerId/subject mismatch")
	}
	if !optional(p, text, "orderId", "subscriptionId", "productId", "status") || has(p, "cadence") && !oneOf(p["cadence"], "monthly", "yearly") ||
		!nullableDate(p["periodEnd"]) || has(p, "currency") && !currency.MatchString(str(p["currency"])) || !optional(p, count, "amount", "totalAmount") ||
		!optional(p, boolean, "cancelAtPeriodEnd", "paid") || !optional(p, date, "endedAt", "trialStart", "trialEnd") {
		return invalid("Polar billing fields")
	}
	if original == "order.paid" && (!texts(p, "orderId", "status") || p["paid"] != true || has(p, "subscriptionId") && !has(p, "cadence")) {
		return invalid("invalid paid order")
	}
	if original == "subscription.updated" && !texts(p, "subscriptionId", "productId", "status", "cadence") {
		return invalid("subscription fields")
	}
	if has(p, "activeSubscriptions") || has(p, "grantedBenefits") {
		subs, grants := array(p["activeSubscriptions"]), array(p["grantedBenefits"])
		if original != "customer.state_changed" || subs == nil || grants == nil {
			return invalid("entitlement snapshots")
		}
		for _, v := range subs {
			sub := doc(v)
			if !texts(sub, "id", "productId", "status") || !optional(sub, nullableDate, "currentPeriodEnd", "endsAt", "trialStart", "trialEnd") {
				return invalid("entitlement subscription")
			}
		}
		for _, v := range grants {
			if !texts(doc(v), "id", "benefitId") {
				return invalid("entitlement grant")
			}
		}
	}
	if original == "customer.state_changed" || has(p, "meters") {
		meters := array(p["meters"])
		if meters == nil {
			return invalid("meters must be an array")
		}
		for _, v := range meters {
			meter := doc(v)
			if !text(meter["meter_id"]) || !optional(meter, func(v any) bool { _, ok := number(v); return ok }, "consumed_units", "credited_units", "balance") {
				return invalid("meter fields")
			}
		}
	}
	return nil
}
