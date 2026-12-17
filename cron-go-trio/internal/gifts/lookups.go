package gifts

import (
	"context"
	"errors"
	"math"
	"strconv"

	"dimacron/internal/billing"
	"dimacron/internal/polar"
)

// page reads a list response's items and pagination.max_page; a missing
// items array or pagination object is a TypeError in the source.
func page(v polar.Value) ([]any, float64, error) {
	items, ok := v.Get("items").Array()
	if !ok {
		return nil, 0, errUnexpected
	}
	pagination := v.Get("pagination")
	if !pagination.Present || pagination.V == nil {
		return nil, 0, errUnexpected
	}
	return items, pagination.Get("max_page").Number(), nil
}

// lastPage is JavaScript `page >= max_page` (NaN never compares).
func lastPage(n int, max float64) bool { return !math.IsNaN(max) && float64(n) >= max }

// RecoverCheckout ports recoverGiftCheckout: a bounded scan for the checkout
// tagged with this gift. An ambiguous create never becomes a second create.
func RecoverCheckout(ctx context.Context, p Provider, giftID, productID, userID string) (*polar.Value, error) {
	var matches []polar.Value
	for n := 1; n <= 5; n++ {
		query := polar.SearchParams("product_id", productID, "external_customer_id", userID, "limit", "100", "page", strconv.Itoa(n), "sorting", "-created_at")
		res, err := get(ctx, p, "/v1/checkouts/?"+query)
		if err != nil {
			return nil, err
		}
		items, max, err := page(res)
		if err != nil {
			return nil, err
		}
		for _, raw := range items {
			c := polar.Of(raw)
			if c.Get("metadata").Get("gift_id").Is(giftID) {
				matches = append(matches, c)
			}
		}
		if lastPage(n, max) {
			if len(matches) > 1 {
				return nil, errors.New("Multiple gift checkouts require support")
			}
			if len(matches) == 0 {
				return nil, nil
			}
			return &matches[0], nil
		}
	}
	return nil, errors.New("Gift checkout recovery requires support")
}

// CheckoutOrder ports getGiftCheckoutOrder.
func CheckoutOrder(ctx context.Context, p Provider, checkoutID string) (*polar.Value, error) {
	res, err := get(ctx, p, "/v1/orders/?"+polar.SearchParams("checkout_id", checkoutID, "limit", "2"))
	if err != nil {
		return nil, err
	}
	items, ok := res.Get("items").Array()
	if !ok {
		return nil, errUnexpected
	}
	if len(items) > 1 {
		return nil, errors.New("Multiple gift orders require support")
	}
	if len(items) == 0 {
		return nil, nil
	}
	order := polar.Of(items[0])
	return &order, nil
}

// CreditGrant ports getGiftCreditGrant. Public REST returns empty grant
// properties; Polar sets is_granted only after the meter credit event exists.
func CreditGrant(ctx context.Context, p Provider, orderID, customerID, benefitID string, credits float64) (*polar.Value, error) {
	for n := 1; n <= 5; n++ {
		query := polar.SearchParams("customer_id", customerID, "limit", "100", "page", strconv.Itoa(n), "sorting", "-created_at")
		res, err := get(ctx, p, "/v1/benefit-grants/?"+query)
		if err != nil {
			return nil, err
		}
		items, max, err := page(res)
		if err != nil {
			return nil, err
		}
		for _, raw := range items {
			g := polar.Of(raw)
			if !g.Get("order_id").Is(orderID) || !g.Get("customer_id").Is(customerID) || !g.Get("benefit_id").Is(benefitID) {
				continue
			}
			if g.Get("is_revoked").Truthy() {
				return nil, errors.New("Gift credit grant was revoked")
			}
			if !g.Get("is_granted").Truthy() {
				return nil, nil
			}
			grantedAt, isText := g.Get("granted_at").Str()
			_, parsed := polar.ParseDate(grantedAt)
			benefit := g.Get("benefit")
			props := benefit.Get("properties")
			if !g.Get("granted_at").Truthy() || !isText || !parsed || !benefit.Get("id").Is(benefitID) ||
				!benefit.Get("type").Is("meter_credit") || !props.Get("meter_id").Is(billing.MeterID) ||
				!props.Get("units").IsNum(credits) || !props.Get("rollover").IsTrue() {
				return nil, errors.New("Gift grant permanent credit confirmation is missing")
			}
			return &g, nil
		}
		if lastPage(n, max) {
			return nil, nil
		}
	}
	return nil, errors.New("Gift credit grant lookup requires support")
}
