package domain

import (
	"context"
	"errors"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"
)

type fakeCreditGiftsDeps struct {
	calls []string
	err   error
}

func (f *fakeCreditGiftsDeps) AcceptCreditGiftPaidOrder(_ context.Context, orderID string) error {
	f.calls = append(f.calls, orderID)
	return f.err
}

const testGiftProductID = "6e0c530d-affc-44be-a51b-e11453ef1fa7"

func TestPolarGiftsHandlerInvokesAcceptForMatchingPaidOrder(t *testing.T) {
	deps := &fakeCreditGiftsDeps{}
	handler := NewPolarGiftsHandler(deps)
	err := handler.Handle(context.Background(), Envelope{
		Source: "polar-webhook",
		Type:   "billing.order.paid",
		Payload: bson.M{
			"productId": testGiftProductID,
			"orderId":   "order-utf8-ñ😀",
			"paid":      true,
		},
	})
	if err != nil {
		t.Fatalf("Handle error: %v", err)
	}
	if len(deps.calls) != 1 || deps.calls[0] != "order-utf8-ñ😀" {
		t.Fatalf("calls = %#v, want one paid order", deps.calls)
	}
}

func TestPolarGiftsHandlerIgnoresNonGiftEvents(t *testing.T) {
	deps := &fakeCreditGiftsDeps{}
	handler := NewPolarGiftsHandler(deps)
	cases := []Envelope{
		{Source: "twitch-eventsub", Type: "billing.order.paid", Payload: bson.M{"productId": testGiftProductID, "orderId": "o", "paid": true}},
		{Source: "polar-webhook", Type: "billing.customer.state.changed", Payload: bson.M{"productId": testGiftProductID, "orderId": "o", "paid": true}},
		{Source: "polar-webhook", Type: "billing.order.paid", Payload: bson.M{"productId": "other-pack", "orderId": "o", "paid": true}},
		{Source: "polar-webhook", Type: "billing.order.paid", Payload: bson.M{"productId": "other-pack-😀", "orderId": "o", "paid": true}},
		{Source: "polar-webhook", Type: "billing.order.paid", Payload: bson.M{"productId": 42, "orderId": "o", "paid": true}},
	}
	for i, event := range cases {
		if err := handler.Handle(context.Background(), event); err != nil {
			t.Fatalf("case %d error: %v", i, err)
		}
	}
	if len(deps.calls) != 0 {
		t.Fatalf("calls = %#v, want none", deps.calls)
	}
}

func TestPolarGiftsHandlerRejectsUnpaidOrInvalidOrder(t *testing.T) {
	deps := &fakeCreditGiftsDeps{}
	handler := NewPolarGiftsHandler(deps)
	payloads := []bson.M{
		{"productId": testGiftProductID, "orderId": "o", "paid": false},
		{"productId": testGiftProductID, "orderId": "o", "paid": "true"},
		{"productId": testGiftProductID, "orderId": "o"},
		{"productId": testGiftProductID, "orderId": 17, "paid": true},
		{"productId": testGiftProductID, "paid": true},
	}
	for i, payload := range payloads {
		err := handler.Handle(context.Background(), Envelope{Source: "polar-webhook", Type: "billing.order.paid", Payload: payload})
		if err == nil || err.Error() != "Gift requires a paid order" {
			t.Fatalf("case %d err = %v, want Gift requires a paid order", i, err)
		}
	}
	if len(deps.calls) != 0 {
		t.Fatalf("calls = %#v, want none", deps.calls)
	}
}

func TestPolarGiftsHandlerPropagatesDependencyError(t *testing.T) {
	want := errors.New("provider unavailable")
	deps := &fakeCreditGiftsDeps{err: want}
	handler := NewPolarGiftsHandler(deps)
	err := handler.Handle(context.Background(), Envelope{
		Source: "polar-webhook",
		Type:   "billing.order.paid",
		Payload: bson.M{
			"productId": testGiftProductID,
			"orderId":   "order-1",
			"paid":      true,
		},
	})
	if !errors.Is(err, want) {
		t.Fatalf("err = %v, want dependency error", err)
	}
}
