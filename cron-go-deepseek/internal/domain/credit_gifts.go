package domain

import (
	"context"
	"errors"

	"dimacron/internal/doc"
)

// CreditGiftsDeps is the bounded dependency surface for the polar-gifts-v1
// consumer. Gifts owns paid-order acceptance; the domain package never
// imports the gifts feature package, and pack identity comes from the shared
// GiftPackProductIDs contract in core_contracts.go.
type CreditGiftsDeps interface {
	AcceptCreditGiftPaidOrder(ctx context.Context, orderID string) error
}

type polarGiftsHandler struct {
	deps CreditGiftsDeps
}

// NewPolarGiftsHandler ports the polar-gifts-v1 consumer handler from
// credit_gift_events.ts.
func NewPolarGiftsHandler(deps CreditGiftsDeps) Handler {
	return &polarGiftsHandler{deps: deps}
}

func isGiftPurchaseProduct(productID string) bool {
	for _, id := range GiftPackProductIDs {
		if id == productID {
			return true
		}
	}
	return false
}

// Handle applies the same guards as applyCreditGiftDomainEvent: only
// polar-webhook billing.order.paid events for a gift purchase product are
// accepted; a matching event must carry a string orderId and paid === true.
func (h *polarGiftsHandler) Handle(ctx context.Context, event Envelope) error {
	if event.Source != "polar-webhook" || event.Type != "billing.order.paid" {
		return nil
	}
	productValue := doc.Get(event.Payload, "productId")
	productID, productOK := productValue.(string)
	if !productOK || !isGiftPurchaseProduct(productID) {
		return nil
	}
	orderValue := doc.Get(event.Payload, "orderId")
	orderID, orderOK := orderValue.(string)
	if !orderOK || !doc.Bool(event.Payload, "paid") {
		return errors.New("Gift requires a paid order")
	}
	if h == nil || h.deps == nil {
		return errors.New("Gift dependencies are not configured")
	}
	return h.deps.AcceptCreditGiftPaidOrder(ctx, orderID)
}
