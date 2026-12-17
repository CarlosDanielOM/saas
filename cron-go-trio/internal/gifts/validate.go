package gifts

import (
	"context"
	"errors"
	"regexp"
	"time"

	"dimacron/internal/polar"
)

const (
	PurchaseSource    = "dimabot_gift_purchase"
	FulfillmentSource = "dimabot_gift_fulfillment"
)

var uuidV4 = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

// RequestError is CreditGiftRequestError: a user-facing refusal with status.
type RequestError struct {
	Message string
	Status  int
}

func (e *RequestError) Error() string { return e.Message }

// eq compares a provider value with a stored gift field; an empty field is
// undefined in the source and only matches an absent property.
func eq(v polar.Value, field string) bool {
	if field == "" {
		return !v.Present
	}
	return v.Is(field)
}

// truthyText is `value || undefined` for a provider string.
func truthyText(v polar.Value) string {
	if !v.Truthy() {
		return ""
	}
	return v.String()
}

// RequireCheckout ports requireCheckout: identity, owner, price and parent.
func RequireCheckout(c polar.Value, g *Gift, u *polar.User, fulfillment bool) error {
	product, source := g.ProductID, PurchaseSource
	if fulfillment {
		product, source = g.FulfillmentProductID, FulfillmentSource
	}
	linked := ""
	if uuidV4.MatchString(u.CustomerID) {
		linked = u.CustomerID
	}
	external := c.Get("customer_external_id")
	owner := external.Is(u.ID.Hex()) || !external.Truthy() && linked != "" && c.Get("customer_id").Is(linked)
	meta := c.Get("metadata")
	if !c.Get("id").Truthy() || !eq(c.Get("product_id"), product) || !owner || !eq(meta.Get("gift_id"), g.ID) || !meta.Get("source").Is(source) {
		return errors.New("Gift checkout identity mismatch")
	}
	amount := g.PriceAmount
	if fulfillment {
		amount = 0
	}
	if !c.Get("amount").IsNum(amount) || !c.Get("discount_amount").IsNum(0) || !eq(c.Get("currency"), g.PriceCurrency) {
		return errors.New("Gift checkout price changed")
	}
	if fulfillment && (!c.Get("total_amount").IsNum(0) || !eq(c.Get("currency"), g.PriceCurrency)) {
		return errors.New("Gift fulfillment must be free")
	}
	if fulfillment && !eq(meta.Get("parent_order_id"), g.PaidOrderID) {
		return errors.New("Gift fulfillment parent changed")
	}
	return nil
}

// ValidateOrder ports validateGiftOrder for the purchase or fulfillment order.
func ValidateOrder(o polar.Value, g *Gift, u *polar.User, fulfillment bool) error {
	customer, checkout, product, source := g.BuyerCustomerID, g.CheckoutID, g.ProductID, PurchaseSource
	if fulfillment {
		customer, checkout, product, source = g.RecipientCustomerID, g.FulfillmentCheckoutID, g.FulfillmentProductID, FulfillmentSource
	}
	external := o.Get("customer").Get("external_id")
	owner := external.Is(u.ID.Hex()) || !external.Truthy() && uuidV4.MatchString(u.CustomerID) && o.Get("customer_id").Is(u.CustomerID)
	meta := o.Get("metadata")
	total := o.Get("total_amount")
	payment := total.Number() <= 0
	if fulfillment {
		payment = !total.IsNum(0)
	}
	if !o.Get("paid").IsTrue() || !o.Get("status").Is("paid") || o.Get("subscription_id").Truthy() ||
		!o.Get("refunded_amount").IsNum(0) || !o.Get("discount_amount").IsNum(0) ||
		!eq(o.Get("checkout_id"), checkout) || !eq(o.Get("product_id"), product) || !eq(o.Get("customer_id"), customer) ||
		!eq(o.Get("customer").Get("id"), customer) || !owner || !eq(o.Get("currency"), g.PriceCurrency) ||
		!eq(meta.Get("gift_id"), g.ID) || !meta.Get("source").Is(source) || payment {
		return errors.New("Gift paid order identity or payment mismatch")
	}
	if fulfillment && !eq(meta.Get("parent_order_id"), g.PaidOrderID) {
		return errors.New("Gift parent order mismatch")
	}
	if !fulfillment && g.PaidOrderID != "" && !o.Get("id").Is(g.PaidOrderID) {
		return errors.New("Gift paid order changed")
	}
	if fulfillment && g.FulfillmentOrderID != "" && !o.Get("id").Is(g.FulfillmentOrderID) {
		return errors.New("Gift fulfillment order changed")
	}
	return nil
}

// CheckoutClosedUnpaid ports checkoutClosedUnpaid: expired, or open/failed an
// hour past expiry. A confirmed or succeeded checkout may still create its order.
func CheckoutClosedUnpaid(c polar.Value, now time.Time) bool {
	status := c.Get("status")
	if status.Is("expired") {
		return true
	}
	raw, _ := c.Get("expires_at").Str()
	expires, ok := polar.ParseDate(raw)
	return (status.Is("open") || status.Is("failed")) && ok && expires.Before(now.Add(-time.Hour))
}

// CustomerPayload ports customerPayload: only a linked Polar customer can pay
// or receive; never resolve a recipient by email.
func CustomerPayload(u *polar.User) (polar.Object, error) {
	if !uuidV4.MatchString(u.CustomerID) {
		return nil, &RequestError{Message: "This billing account is not ready. Please sign in again or contact support.", Status: 409}
	}
	return polar.Object{
		{Key: "customer_id", Value: u.CustomerID},
		{Key: "external_customer_id", Value: u.ID.Hex()},
		{Key: "customer_email", Value: polar.JSONText(u.Email)},
		{Key: "customer_name", Value: polar.JSONText(u.Name)},
	}, nil
}

// VerifyCustomer ports verifyGiftCustomer.
func VerifyCustomer(ctx context.Context, p Provider, u *polar.User) error {
	if _, err := CustomerPayload(u); err != nil {
		return err
	}
	c, err := get(ctx, p, "/v1/customers/"+u.CustomerID)
	if err != nil {
		return err
	}
	external := c.Get("external_id")
	if !c.Get("id").Is(u.CustomerID) || c.Get("deleted_at").Truthy() || external.Truthy() && !external.Is(u.ID.Hex()) {
		return &RequestError{Message: "This billing account needs support before it can receive or buy gifts.", Status: 409}
	}
	return nil
}
