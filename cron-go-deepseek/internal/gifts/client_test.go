package gifts

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"dimacron/internal/wire"
)

func checkoutRequestBody(t *testing.T, h *giftHarness, request GiftCheckoutRequest, expectedID string) map[string]any {
	t.Helper()
	body := h.provider.lastCheckoutBody
	if body == nil {
		t.Fatal("create checkout body missing")
	}
	if h.provider.lastIdempotency != "gift-purchase:"+expectedID {
		t.Fatalf("idempotency key = %q", h.provider.lastIdempotency)
	}
	if body["customer_id"] != testBuyerCustomer || body["external_customer_id"] != h.buyer.ID.Hex() ||
		body["allow_discount_codes"] != false {
		t.Fatalf("checkout customer body = %+v", body)
	}
	products, _ := body["products"].([]string)
	if len(products) != 1 || products[0] != request.ProductID {
		t.Fatalf("checkout products = %#v", body["products"])
	}
	metadata, ok := body["metadata"].(map[string]any)
	if !ok || metadata["source"] != GiftSourcePurchase || metadata["gift_id"] != expectedID ||
		metadata["recipient_id"] != h.recipient.ID.Hex() || metadata["credits"] != h.pair.Credits ||
		metadata["rollover"] != true || metadata["no_automatic_refunds"] != true {
		t.Fatalf("checkout metadata = %+v", body["metadata"])
	}
	successRaw, _ := body["success_url"].(string)
	success, err := url.Parse(successRaw)
	if err != nil || success.Query().Get("gift_id") != expectedID || success.Query().Get("gift") != "return" {
		t.Fatalf("success_url = %q err=%v", successRaw, err)
	}
	if back, _ := body["return_url"].(string); back != request.ReturnURL {
		t.Fatalf("return_url = %q, want %q", back, request.ReturnURL)
	}
	return body
}

func TestCreateCreditGiftCheckoutUsesHexIdentityAndPinnedCheckout(t *testing.T) {
	h := newGiftHarness(t)
	request := GiftCheckoutRequest{
		User:                 h.buyer,
		ProductID:            h.pair.ProductID,
		RecipientID:          h.recipient.ID.Hex(),
		RequestID:            "AAAAAAAA-AAAA-4AAA-8AAA-AAAAAAAAAAAA",
		AcknowledgeNoRefunds: true,
		SuccessURL:           "https://domdimabot.com/credits?gift=return",
		ReturnURL:            "https://domdimabot.com/credits",
	}
	expectedID := wire.SHA256Hex([]byte(h.buyer.ID.Hex() + ":" + strings.ToLower(request.RequestID)))
	createCalls := 0
	h.provider.createCheckout = func(_ context.Context, key string, body map[string]any) (GiftCheckout, error) {
		createCalls++
		h.provider.lastIdempotency = key
		h.provider.lastCheckoutBody = body
		checkoutRequestBody(t, h, request, expectedID)
		return GiftCheckout{
			ID:                 "co_purchase_flow",
			URL:                "https://polar.sh/checkout/co_purchase_flow",
			ClientSecret:       "secret_purchase_flow",
			Status:             "open",
			ProductID:          testStringPtr(h.pair.ProductID),
			CustomerID:         testStringPtr(testBuyerCustomer),
			CustomerExternalID: testStringPtr(h.buyer.ID.Hex()),
			Amount:             testFloatPtr(100),
			DiscountAmount:     testFloatPtr(0),
			TotalAmount:        testFloatPtr(100),
			Currency:           "usd",
			Metadata: map[string]any{
				"source":  GiftSourcePurchase,
				"gift_id": expectedID,
			},
			ExpiresAt: testStringPtr(h.clock.Now().Add(24 * time.Hour).Format(time.RFC3339Nano)),
		}, nil
	}
	response, err := h.client.CreateCreditGiftCheckout(context.Background(), request)
	if err != nil {
		t.Fatalf("CreateCreditGiftCheckout error: %v", err)
	}
	if createCalls != 1 {
		t.Fatalf("create calls = %d, want 1", createCalls)
	}
	if response.GiftID != expectedID || response.CheckoutID != "co_purchase_flow" ||
		response.CheckoutURL != "https://polar.sh/checkout/co_purchase_flow" ||
		response.Offer.ID != h.pair.ProductID || response.Offer.Name != "Gift Credits Pack" ||
		response.Offer.Credits != h.pair.Credits || response.Offer.PriceAmount != 100 ||
		response.Offer.PriceCurrency != "usd" || !response.Offer.Rollover ||
		response.Recipient.ID != h.recipient.ID.Hex() || response.Recipient.Login != "recipientlogin" ||
		response.Recipient.DisplayName != "RecipientLogin" {
		t.Fatalf("checkout response = %+v", response)
	}
	stored := h.store.gifts[expectedID]
	if stored == nil || stored.BuyerID != h.buyer.ID || stored.RecipientID != h.recipient.ID ||
		stored.BuyerLogin != "buyerlogin" || stored.RecipientLogin != "recipientlogin" ||
		stored.RecipientName != "RecipientLogin" || stored.RecipientChannelID != "422" ||
		stored.CheckoutID != "co_purchase_flow" || stored.CheckoutURL != "https://polar.sh/checkout/co_purchase_flow" ||
		stored.BuyerCustomerID != testBuyerCustomer || stored.Status != GiftStatusAwaitingPayment ||
		stored.PurchaseCreateStartedAt == nil || stored.Credits != h.pair.Credits || stored.PriceAmount != 100 ||
		stored.PriceCurrency != "usd" || stored.FulfillmentProductID != h.pair.FulfillmentProductID ||
		stored.BenefitID != "benefit-1" {
		t.Fatalf("stored reservation = %+v", stored)
	}
	// Repeating the same request returns the persisted checkout without a second POST.
	h.provider.createCheckout = func(context.Context, string, map[string]any) (GiftCheckout, error) {
		createCalls++
		return GiftCheckout{}, errors.New("unexpected second create")
	}
	repeat, err := h.client.CreateCreditGiftCheckout(context.Background(), request)
	if err != nil {
		t.Fatalf("repeat CreateCreditGiftCheckout error: %v", err)
	}
	if repeat.CheckoutID != response.CheckoutID || repeat.CheckoutURL != response.CheckoutURL || createCalls != 1 {
		t.Fatalf("repeat checkout = %+v createCalls=%d", repeat, createCalls)
	}
}

func TestCreateCreditGiftCheckoutUncertainCreateRecoversWithoutSecondPost(t *testing.T) {
	h := newGiftHarness(t)
	request := GiftCheckoutRequest{
		User:                 h.buyer,
		ProductID:            h.pair.ProductID,
		RecipientID:          h.recipient.ID.Hex(),
		RequestID:            "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb",
		AcknowledgeNoRefunds: true,
		SuccessURL:           "https://domdimabot.com/credits?gift=return",
		ReturnURL:            "https://domdimabot.com/credits",
	}
	expectedID := wire.SHA256Hex([]byte(h.buyer.ID.Hex() + ":" + request.RequestID))
	createCalls := 0
	h.provider.createCheckout = func(context.Context, string, map[string]any) (GiftCheckout, error) {
		createCalls++
		return GiftCheckout{}, &GiftProviderError{Status: 503}
	}
	if _, err := h.client.CreateCreditGiftCheckout(context.Background(), request); err == nil {
		t.Fatal("expected provider failure after purchase create claim")
	} else {
		var providerErr *GiftProviderError
		if !errors.As(err, &providerErr) || providerErr.Status != 503 {
			t.Fatalf("err = %v, want GiftProviderError 503", err)
		}
	}
	gift := h.store.gifts[expectedID]
	if gift == nil || gift.PurchaseCreateStartedAt == nil || gift.CheckoutID != "" || createCalls != 1 {
		t.Fatalf("after uncertain create = %+v createCalls=%d", gift, createCalls)
	}
	recoveryCalls := 0
	h.provider.listCheckouts = func(_ context.Context, _, _ string, _ int) (GiftCheckoutPage, error) {
		recoveryCalls++
		return GiftCheckoutPage{Items: nil, Pagination: GiftPagination{MaxPage: testFloatPtr(1)}}, nil
	}
	if _, err := h.client.CreateCreditGiftCheckout(context.Background(), request); err == nil ||
		err.Error() != "Checkout is being prepared; retry this same gift shortly" {
		t.Fatalf("missing recovery err = %v", err)
	}
	if createCalls != 1 || recoveryCalls != 1 {
		t.Fatalf("calls after missing recovery create=%d recovery=%d", createCalls, recoveryCalls)
	}
	recovered := GiftCheckout{
		ID:                 "co_recovered_purchase",
		URL:                "https://polar.sh/checkout/co_recovered_purchase",
		ClientSecret:       "secret_recovered_purchase",
		Status:             "open",
		ProductID:          testStringPtr(h.pair.ProductID),
		CustomerID:         testStringPtr(testBuyerCustomer),
		CustomerExternalID: testStringPtr(h.buyer.ID.Hex()),
		Amount:             testFloatPtr(100),
		DiscountAmount:     testFloatPtr(0),
		TotalAmount:        testFloatPtr(100),
		Currency:           "usd",
		Metadata: map[string]any{
			"source":  GiftSourcePurchase,
			"gift_id": expectedID,
		},
		ExpiresAt: testStringPtr(h.clock.Now().Add(24 * time.Hour).Format(time.RFC3339Nano)),
	}
	h.provider.listCheckouts = func(_ context.Context, productID, userID string, page int) (GiftCheckoutPage, error) {
		recoveryCalls++
		if productID != h.pair.ProductID || userID != h.buyer.ID.Hex() || page != 1 {
			t.Fatalf("recovery query product=%q user=%q page=%d", productID, userID, page)
		}
		return GiftCheckoutPage{Items: []GiftCheckout{recovered}, Pagination: GiftPagination{MaxPage: testFloatPtr(1)}}, nil
	}
	response, err := h.client.CreateCreditGiftCheckout(context.Background(), request)
	if err != nil {
		t.Fatalf("recovered CreateCreditGiftCheckout error: %v", err)
	}
	if createCalls != 1 || recoveryCalls != 2 {
		t.Fatalf("calls after recovery create=%d recovery=%d", createCalls, recoveryCalls)
	}
	if response.GiftID != expectedID || response.CheckoutID != "co_recovered_purchase" ||
		response.CheckoutURL != "https://polar.sh/checkout/co_recovered_purchase" {
		t.Fatalf("recovered response = %+v", response)
	}
	stored := h.store.gifts[expectedID]
	if stored == nil || stored.CheckoutID != "co_recovered_purchase" ||
		stored.CheckoutURL != "https://polar.sh/checkout/co_recovered_purchase" ||
		stored.BuyerCustomerID != testBuyerCustomer {
		t.Fatalf("stored recovered checkout = %+v", stored)
	}
}

func TestCreateCreditGiftCheckoutRejectsSelfAndFormattedObjectIDOwner(t *testing.T) {
	h := newGiftHarness(t)
	request := GiftCheckoutRequest{
		User:                 h.buyer,
		ProductID:            h.pair.ProductID,
		RecipientID:          h.buyer.ID.Hex(),
		RequestID:            "cccccccc-cccc-4ccc-8ccc-cccccccccccc",
		AcknowledgeNoRefunds: true,
	}
	if _, err := h.client.CreateCreditGiftCheckout(context.Background(), request); err == nil ||
		err.Error() != "Choose another channel to receive the gift" ||
		err.(*CreditGiftRequestError).StatusCode != 400 {
		t.Fatalf("self gift err = %v", err)
	}
	request.RecipientID = h.recipient.ID.Hex()
	h.provider.getCustomer = func(_ context.Context, id string) (map[string]any, error) {
		if id == testBuyerCustomer {
			return map[string]any{"id": id, "external_id": "ObjectID(\"" + h.buyer.ID.Hex() + "\")", "deleted_at": nil}, nil
		}
		return map[string]any{"id": id, "external_id": h.recipient.ID.Hex(), "deleted_at": nil}, nil
	}
	if _, err := h.client.CreateCreditGiftCheckout(context.Background(), request); err == nil ||
		err.Error() != "This billing account needs support before it can receive or buy gifts." ||
		err.(*CreditGiftRequestError).StatusCode != 409 {
		t.Fatalf("formatted ObjectID owner err = %v", err)
	}
}
