package gifts

import (
	"context"
	"errors"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/domain"
	"dimacron/internal/polar"
)

// AcceptPaidOrder ports acceptCreditGiftPaidOrder: a fast wakeup from a
// signed, journaled paid order. Worker REST reconciliation also covers
// missed webhooks, and recording never overwrites an earlier payment.
func AcceptPaidOrder(ctx context.Context, store Store, p Provider, now time.Time, orderID string) error {
	order, err := get(ctx, p, "/v1/orders/"+polar.EncodeURIComponent(orderID))
	if err != nil {
		return err
	}
	meta := order.Get("metadata")
	giftID, isText := meta.Get("gift_id").Str()
	if !meta.Get("source").Is(PurchaseSource) || !isText {
		return nil
	}
	g, err := store.Find(ctx, giftID)
	if err != nil {
		return err
	}
	if g == nil {
		return errors.New("Gift reservation missing for paid order")
	}
	// Checkout response-loss recovery owns checkout identity; the worker reconciles it.
	if g.CheckoutID == "" {
		return nil
	}
	buyer, err := store.User(ctx, g.BuyerID)
	if err != nil {
		return err
	}
	if buyer == nil {
		return errors.New("Gift buyer no longer exists")
	}
	checkout, err := get(ctx, p, "/v1/checkouts/"+g.CheckoutID)
	if err != nil {
		return err
	}
	if err := RequireCheckout(checkout, g, buyer, false); err != nil {
		return err
	}
	view := *g
	view.BuyerCustomerID = truthyText(checkout.Get("customer_id"))
	if err := ValidateOrder(order, &view, buyer, false); err != nil {
		return err
	}
	at := polar.Millis(now)
	return store.RecordPayment(ctx, g.ID, set("paidOrderId", order.Get("id").String(), "buyerCustomerId", textOrUndefined(order.Get("customer_id")),
		"paidAt", at, "status", StatusPaymentReceived, "nextAttemptAt", at))
}

// Handle ports applyCreditGiftDomainEvent with injected services.
func Handle(ctx context.Context, store Store, p Provider, now time.Time, e domain.Event) error {
	if e.Source != polar.Source || e.Type != "billing.order.paid" {
		return nil
	}
	product, _ := e.Payload["productId"].(string)
	if !IsGiftProduct(product) {
		return nil
	}
	orderID, isText := e.Payload["orderId"].(string)
	if !isText || e.Payload["paid"] != true {
		return errors.New("Gift requires a paid order")
	}
	return AcceptPaidOrder(ctx, store, p, now, orderID)
}

// Gifts is the polar-gifts-v1 handler.
func Gifts(ctx context.Context, env *core.Env, e domain.Event) error {
	store := NewStore(Database(env, "credit-gift-events"), env.Clock.Now)
	return Handle(ctx, store, NewProvider(env), env.Clock.Now(), e)
}
