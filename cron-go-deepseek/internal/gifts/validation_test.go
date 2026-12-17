package gifts

import (
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/platform"
)

func testBoolPtr(value bool) *bool        { return &value }
func testFloatPtr(value float64) *float64 { return &value }
func testStringPtr(value string) *string  { return &value }

func validPairProducts(pair GiftPackPair) (GiftProduct, GiftProduct) {
	paid := GiftProduct{
		ID:   pair.ProductID,
		Name: " Gift Credits Pack ",
		Prices: []GiftProductPrice{{
			Type: "one_time", AmountType: "fixed", PriceAmount: testFloatPtr(100), PriceCurrency: "USD",
		}},
		Benefits: []GiftBenefit{},
	}
	free := GiftProduct{
		ID: pair.FulfillmentProductID,
		Prices: []GiftProductPrice{{
			Type: "one_time", AmountType: "fixed", PriceAmount: testFloatPtr(0), PriceCurrency: "usd",
		}},
		Benefits: []GiftBenefit{{
			ID:   "benefit-1",
			Type: "meter_credit",
			Properties: &GiftBenefitProperties{
				MeterID:  AICreditsMeterID,
				Units:    testFloatPtr(pair.Credits),
				Rollover: testBoolPtr(true),
			},
		}},
	}
	return paid, free
}

func TestValidateGiftPairAcceptsAllConfiguredPacks(t *testing.T) {
	if len(GiftPackPairs) != 3 {
		t.Fatalf("pack count = %d, want 3", len(GiftPackPairs))
	}
	wantCredits := []float64{40000, 250000, 550000}
	for i, pair := range GiftPackPairs {
		paid, free := validPairProducts(pair)
		validated, err := ValidateGiftPair(paid, free)
		if err != nil {
			t.Fatalf("pair %d error: %v", i, err)
		}
		if validated.Offer.Credits != wantCredits[i] || validated.Offer.PriceCurrency != "usd" ||
			validated.Offer.Name != "Gift Credits Pack" || !validated.Offer.Rollover ||
			validated.FulfillmentProductID != pair.FulfillmentProductID || validated.BenefitID != "benefit-1" {
			t.Fatalf("pair %d = %+v", i, validated)
		}
	}
	if GiftPackProductIDs()[0] != "6e0c530d-affc-44be-a51b-e11453ef1fa7" {
		t.Fatalf("product IDs = %v", GiftPackProductIDs())
	}
}

func TestValidateGiftPairRejectsUnavailableAndInvalidPricing(t *testing.T) {
	pair := GiftPackPairs[0]
	cases := []struct {
		name   string
		mutate func(*GiftProduct, *GiftProduct)
		want   string
	}{
		{"unknown pair", func(p *GiftProduct, _ *GiftProduct) { p.ID = "other" }, "Gift pack is unavailable"},
		{"archived paid", func(p *GiftProduct, _ *GiftProduct) { p.IsArchived = true }, "Gift pack is unavailable"},
		{"recurring free", func(_ *GiftProduct, f *GiftProduct) { f.IsRecurring = true }, "Gift pack is unavailable"},
		{"draft free", func(_ *GiftProduct, f *GiftProduct) { f.Visibility = "draft" }, "Gift pack is unavailable"},
		{"no purchase price", func(p *GiftProduct, _ *GiftProduct) { p.Prices = nil }, "Gift pack prices or benefits are invalid"},
		{"two purchase prices", func(p *GiftProduct, _ *GiftProduct) {
			p.Prices = append(p.Prices, p.Prices[0])
		}, "Gift pack prices or benefits are invalid"},
		{"free price nonzero", func(_ *GiftProduct, f *GiftProduct) {
			f.Prices[0].PriceAmount = testFloatPtr(1)
		}, "Gift pack prices or benefits are invalid"},
		{"purchase price zero", func(p *GiftProduct, _ *GiftProduct) {
			p.Prices[0].PriceAmount = testFloatPtr(0)
		}, "Gift pack prices or benefits are invalid"},
		{"purchase price fraction", func(p *GiftProduct, _ *GiftProduct) {
			p.Prices[0].PriceAmount = testFloatPtr(1.5)
		}, "Gift pack prices or benefits are invalid"},
		{"purchase price unsafe", func(p *GiftProduct, _ *GiftProduct) {
			p.Prices[0].PriceAmount = testFloatPtr(9007199254740992)
		}, "Gift pack prices or benefits are invalid"},
		{"currency mismatch", func(_ *GiftProduct, f *GiftProduct) {
			f.Prices[0].PriceCurrency = "eur"
		}, "Gift pack prices or benefits are invalid"},
		{"archived price ignored", func(p *GiftProduct, _ *GiftProduct) {
			p.Prices[0].IsArchived = true
		}, "Gift pack prices or benefits are invalid"},
		{"paid has benefits", func(p *GiftProduct, _ *GiftProduct) {
			p.Benefits = []GiftBenefit{{ID: "x"}}
		}, "Gift pack prices or benefits are invalid"},
		{"free no benefits", func(_ *GiftProduct, f *GiftProduct) { f.Benefits = nil }, "Gift pack prices or benefits are invalid"},
		{"benefit type", func(_ *GiftProduct, f *GiftProduct) { f.Benefits[0].Type = "usage" }, "Gift pack must grant the configured permanent credits"},
		{"benefit meter", func(_ *GiftProduct, f *GiftProduct) { f.Benefits[0].Properties.MeterID = "meter" }, "Gift pack must grant the configured permanent credits"},
		{"benefit units", func(_ *GiftProduct, f *GiftProduct) { f.Benefits[0].Properties.Units = testFloatPtr(123) }, "Gift pack must grant the configured permanent credits"},
		{"benefit rollover false", func(_ *GiftProduct, f *GiftProduct) { f.Benefits[0].Properties.Rollover = testBoolPtr(false) }, "Gift pack must grant the configured permanent credits"},
		{"benefit rollover missing", func(_ *GiftProduct, f *GiftProduct) { f.Benefits[0].Properties.Rollover = nil }, "Gift pack must grant the configured permanent credits"},
		{"benefit deleted", func(_ *GiftProduct, f *GiftProduct) { f.Benefits[0].IsDeleted = true }, "Gift pack must grant the configured permanent credits"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			paid, free := validPairProducts(pair)
			tc.mutate(&paid, &free)
			_, err := ValidateGiftPair(paid, free)
			if err == nil || err.Error() != tc.want {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
	nameFallbackPaid, nameFallbackFree := validPairProducts(pair)
	nameFallbackPaid.Name = "   "
	validated, err := ValidateGiftPair(nameFallbackPaid, nameFallbackFree)
	if err != nil || validated.Offer.Name != "Gift credits" {
		t.Fatalf("fallback name = %q, err %v", validated.Offer.Name, err)
	}
}

func testGiftForValidation() (Gift, User, GiftOrder) {
	userOID, _ := bson.ObjectIDFromHex("0123456789abcdef01234567")
	pair := GiftPackPairs[0]
	customer := "11111111-1111-4111-8111-111111111111"
	user := User{
		ID:                userOID,
		Name:              "Buyer Ñandú 😀",
		Email:             "buyer@example.invalid",
		PolarSHCustomerID: customer,
		Accounts:          []UserAccount{{Type: "twitch", ID: "411", Name: "BuyerLogin"}},
	}
	gift := Gift{
		ID:                    strings.Repeat("a", 64),
		BuyerID:               userOID,
		RecipientID:           userOID,
		ProductID:             pair.ProductID,
		FulfillmentProductID:  pair.FulfillmentProductID,
		BenefitID:             "benefit-1",
		Credits:               pair.Credits,
		PriceAmount:           100,
		PriceCurrency:         "usd",
		Status:                GiftStatusPaymentReceived,
		CheckoutID:            "checkout-1",
		FulfillmentCheckoutID: "fulfillment-1",
		BuyerCustomerID:       customer,
		PaidOrderID:           "order-1",
		RecipientCustomerID:   "22222222-2222-4222-8222-222222222222",
	}
	order := GiftOrder{
		ID:             "order-1",
		Paid:           true,
		Status:         "paid",
		ProductID:      pair.ProductID,
		CheckoutID:     testStringPtr("checkout-1"),
		SubscriptionID: nil,
		CustomerID:     customer,
		Customer: GiftOrderCustomer{
			ID:         customer,
			ExternalID: testStringPtr(userOID.Hex()),
		},
		NetAmount:      testFloatPtr(100),
		TotalAmount:    testFloatPtr(100),
		DiscountAmount: testFloatPtr(0),
		RefundedAmount: testFloatPtr(0),
		Currency:       "usd",
		Metadata: map[string]any{
			"source":  GiftSourcePurchase,
			"gift_id": gift.ID,
		},
	}
	return gift, user, order
}

func TestValidateGiftOrderChecksIdentityPaymentAndParent(t *testing.T) {
	gift, user, order := testGiftForValidation()
	if err := ValidateGiftOrder(order, gift, user, false); err != nil {
		t.Fatalf("valid order rejected: %v", err)
	}
	badOrders := []struct {
		name   string
		mutate func(*GiftOrder)
	}{
		{"unpaid", func(o *GiftOrder) { o.Paid = false }},
		{"status", func(o *GiftOrder) { o.Status = "pending" }},
		{"subscription", func(o *GiftOrder) { o.SubscriptionID = testStringPtr("sub") }},
		{"refund", func(o *GiftOrder) { o.RefundedAmount = testFloatPtr(1) }},
		{"discount", func(o *GiftOrder) { o.DiscountAmount = testFloatPtr(1) }},
		{"checkout", func(o *GiftOrder) { o.CheckoutID = testStringPtr("other") }},
		{"product", func(o *GiftOrder) { o.ProductID = "other" }},
		{"customer id", func(o *GiftOrder) { o.CustomerID = "other" }},
		{"customer nested id", func(o *GiftOrder) { o.Customer.ID = "other" }},
		{"owner mismatch", func(o *GiftOrder) { o.Customer.ExternalID = testStringPtr("other") }},
		{"currency", func(o *GiftOrder) { o.Currency = "eur" }},
		{"gift metadata", func(o *GiftOrder) { o.Metadata["gift_id"] = "other" }},
		{"source metadata", func(o *GiftOrder) { o.Metadata["source"] = "other" }},
		{"zero total", func(o *GiftOrder) { o.TotalAmount = testFloatPtr(0) }},
	}
	for _, tc := range badOrders {
		t.Run(tc.name, func(t *testing.T) {
			copyOrder := order
			copyOrder.Metadata = map[string]any{"source": order.Metadata["source"], "gift_id": order.Metadata["gift_id"]}
			tc.mutate(&copyOrder)
			err := ValidateGiftOrder(copyOrder, gift, user, false)
			if err == nil || err.Error() != "Gift paid order identity or payment mismatch" {
				t.Fatalf("err = %v", err)
			}
		})
	}
	changed := order
	changed.ID = "order-2"
	if err := ValidateGiftOrder(changed, gift, user, false); err == nil || err.Error() != "Gift paid order changed" {
		t.Fatalf("paid order change err = %v", err)
	}
	fulfillment := GiftOrder{
		ID:             "fulfillment-order-1",
		Paid:           true,
		Status:         "paid",
		ProductID:      gift.FulfillmentProductID,
		CheckoutID:     testStringPtr("fulfillment-1"),
		CustomerID:     gift.RecipientCustomerID,
		Customer:       GiftOrderCustomer{ID: gift.RecipientCustomerID, ExternalID: testStringPtr(user.ID.Hex())},
		TotalAmount:    testFloatPtr(0),
		RefundedAmount: testFloatPtr(0),
		DiscountAmount: testFloatPtr(0),
		Currency:       "usd",
		Metadata: map[string]any{
			"source":          GiftSourceFulfillment,
			"gift_id":         gift.ID,
			"parent_order_id": "order-1",
		},
	}
	if err := ValidateGiftOrder(fulfillment, gift, user, true); err != nil {
		t.Fatalf("valid fulfillment rejected: %v", err)
	}
	fulfillment.Metadata["parent_order_id"] = "other"
	if err := ValidateGiftOrder(fulfillment, gift, user, true); err == nil || err.Error() != "Gift parent order mismatch" {
		t.Fatalf("fulfillment parent metadata err = %v", err)
	}
	fulfillment.Metadata["parent_order_id"] = "order-1"
	fulfillment.TotalAmount = testFloatPtr(1)
	if err := ValidateGiftOrder(fulfillment, gift, user, true); err == nil || err.Error() != "Gift paid order identity or payment mismatch" {
		t.Fatalf("fulfillment paid total err = %v", err)
	}
	fulfillment.TotalAmount = testFloatPtr(0)
	fulfillment.Metadata["parent_order_id"] = "other"
	giftWithFulfillment := gift
	giftWithFulfillment.FulfillmentOrderID = "fulfillment-order-other"
	fulfillment.Metadata["source"] = GiftSourcePurchase
	if err := ValidateGiftOrder(fulfillment, giftWithFulfillment, user, true); err == nil || err.Error() != "Gift paid order identity or payment mismatch" {
		t.Fatalf("changed fulfillment err = %v", err)
	}
	fulfillment.Metadata["source"] = GiftSourceFulfillment
	fulfillment.Metadata["parent_order_id"] = "order-1"
	if err := ValidateGiftOrder(fulfillment, giftWithFulfillment, user, true); err == nil || err.Error() != "Gift fulfillment order changed" {
		t.Fatalf("changed fulfillment order err = %v", err)
	}
}

func TestRequireCheckoutChecksExactOwnerPriceAndParent(t *testing.T) {
	gift, user, _ := testGiftForValidation()
	checkout := GiftCheckout{
		ID:                 "checkout-1",
		URL:                "https://polar.sh/checkout/checkout-1",
		ClientSecret:       "secret",
		Status:             "open",
		ProductID:          testStringPtr(gift.ProductID),
		CustomerID:         testStringPtr(user.PolarSHCustomerID),
		CustomerExternalID: testStringPtr(user.ID.Hex()),
		Amount:             testFloatPtr(100),
		DiscountAmount:     testFloatPtr(0),
		TotalAmount:        testFloatPtr(100),
		Currency:           "usd",
		Metadata:           map[string]any{"gift_id": gift.ID, "source": GiftSourcePurchase},
	}
	if err := requireCheckout(checkout, gift, user, false); err != nil {
		t.Fatalf("valid checkout rejected: %v", err)
	}
	badIdentities := []struct {
		name   string
		mutate func(*GiftCheckout)
	}{
		{"product", func(c *GiftCheckout) { c.ProductID = testStringPtr("other") }},
		{"owner", func(c *GiftCheckout) { c.CustomerExternalID = testStringPtr("other") }},
		{"metadata gift", func(c *GiftCheckout) { c.Metadata["gift_id"] = "other" }},
		{"metadata source", func(c *GiftCheckout) { c.Metadata["source"] = "other" }},
		{"missing id", func(c *GiftCheckout) { c.ID = "" }},
	}
	for _, tc := range badIdentities {
		t.Run(tc.name, func(t *testing.T) {
			copyCheckout := checkout
			copyCheckout.Metadata = map[string]any{"gift_id": checkout.Metadata["gift_id"], "source": checkout.Metadata["source"]}
			tc.mutate(&copyCheckout)
			if err := requireCheckout(copyCheckout, gift, user, false); err == nil || err.Error() != "Gift checkout identity mismatch" {
				t.Fatalf("err = %v", err)
			}
		})
	}
	priceCases := []struct {
		name   string
		mutate func(*GiftCheckout)
	}{
		{"amount", func(c *GiftCheckout) { c.Amount = testFloatPtr(99) }},
		{"discount", func(c *GiftCheckout) { c.DiscountAmount = testFloatPtr(1) }},
		{"currency", func(c *GiftCheckout) { c.Currency = "eur" }},
	}
	for _, tc := range priceCases {
		t.Run(tc.name, func(t *testing.T) {
			copyCheckout := checkout
			copyCheckout.Metadata = map[string]any{"gift_id": checkout.Metadata["gift_id"], "source": checkout.Metadata["source"]}
			tc.mutate(&copyCheckout)
			if err := requireCheckout(copyCheckout, gift, user, false); err == nil || err.Error() != "Gift checkout price changed" {
				t.Fatalf("err = %v", err)
			}
		})
	}
	fulfillment := GiftCheckout{
		ID:                 "fulfillment-1",
		Status:             "open",
		ProductID:          testStringPtr(gift.FulfillmentProductID),
		CustomerID:         testStringPtr(gift.RecipientCustomerID),
		CustomerExternalID: testStringPtr(user.ID.Hex()),
		Amount:             testFloatPtr(0),
		DiscountAmount:     testFloatPtr(0),
		TotalAmount:        testFloatPtr(0),
		Currency:           "usd",
		Metadata: map[string]any{
			"gift_id":         gift.ID,
			"source":          GiftSourceFulfillment,
			"parent_order_id": gift.PaidOrderID,
		},
	}
	if err := requireCheckout(fulfillment, gift, user, true); err != nil {
		t.Fatalf("valid fulfillment checkout rejected: %v", err)
	}
	fulfillment.Amount = testFloatPtr(1)
	if err := requireCheckout(fulfillment, gift, user, true); err == nil || err.Error() != "Gift checkout price changed" {
		t.Fatalf("paid fulfillment err = %v", err)
	}
	fulfillment.Amount = testFloatPtr(0)
	fulfillment.TotalAmount = testFloatPtr(0)
	fulfillment.Metadata["parent_order_id"] = "other"
	if err := requireCheckout(fulfillment, gift, user, true); err == nil || err.Error() != "Gift fulfillment parent changed" {
		t.Fatalf("parent change err = %v", err)
	}
}

func TestCheckoutClosedUnpaidBoundaries(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	oldEnough := now.Add(-2 * time.Hour).Format(time.RFC3339Nano)
	oneHourAgo := now.Add(-time.Hour).Format(time.RFC3339Nano)
	future := now.Add(time.Hour).Format(time.RFC3339Nano)
	cases := []struct {
		status string
		expiry *string
		want   bool
	}{
		{"expired", nil, true},
		{"open", &future, false},
		{"open", &oneHourAgo, false},
		{"open", testStringPtr(now.Add(-time.Hour - time.Millisecond).Format(time.RFC3339Nano)), true},
		{"open", &oldEnough, true},
		{"failed", &oldEnough, true},
		{"failed", nil, false},
		{"confirmed", &oldEnough, false},
		{"succeeded", &oldEnough, false},
		{"open", testStringPtr("not-a-date"), false},
	}
	for _, tc := range cases {
		checkout := GiftCheckout{Status: tc.status, ExpiresAt: tc.expiry}
		if got := CheckoutClosedUnpaid(checkout, now); got != tc.want {
			t.Fatalf("CheckoutClosedUnpaid(%s, %v) = %v, want %v", tc.status, tc.expiry, got, tc.want)
		}
	}
}

func TestIdentityValidationRejectsFormattedObjectIDAndTrimsUTF8Whitespace(t *testing.T) {
	gift, user, order := testGiftForValidation()
	order.Customer.ExternalID = testStringPtr("ObjectID(\"" + user.ID.Hex() + "\")")
	if err := ValidateGiftOrder(order, gift, user, false); err == nil ||
		err.Error() != "Gift paid order identity or payment mismatch" {
		t.Fatalf("formatted order owner err = %v", err)
	}
	checkout := GiftCheckout{
		ID:                 "checkout-1",
		URL:                "https://polar.sh/checkout/checkout-1",
		ClientSecret:       "secret",
		Status:             "open",
		ProductID:          testStringPtr(gift.ProductID),
		CustomerID:         testStringPtr(user.PolarSHCustomerID),
		CustomerExternalID: testStringPtr(user.ID.Hex()),
		Amount:             testFloatPtr(100),
		DiscountAmount:     testFloatPtr(0),
		TotalAmount:        testFloatPtr(100),
		Currency:           "usd",
		Metadata:           map[string]any{"gift_id": gift.ID, "source": GiftSourcePurchase},
	}
	if err := requireCheckout(checkout, gift, user, false); err != nil {
		t.Fatalf("valid hex checkout owner rejected: %v", err)
	}
	checkout.CustomerExternalID = testStringPtr("ObjectID(\"" + user.ID.Hex() + "\")")
	if err := requireCheckout(checkout, gift, user, false); err == nil ||
		err.Error() != "Gift checkout identity mismatch" {
		t.Fatalf("formatted checkout owner err = %v", err)
	}
	payload, err := customerPayload(user)
	external, _ := payload["external_customer_id"].(string)
	if err != nil || external != user.ID.Hex() || strings.Contains(external, "ObjectID") {
		t.Fatalf("customerPayload external id = %q err=%v", external, err)
	}

	pair := GiftPackPairs[0]
	paid, free := validPairProducts(pair)
	paid.Name = " \ufeff "
	validated, err := ValidateGiftPair(paid, free)
	if err != nil || validated.Offer.Name != "Gift credits" {
		t.Fatalf("BOM blank product name = %q err=%v", validated.Offer.Name, err)
	}
	client := New(&platform.Env{Vars: platform.MapVars{
		"BILLING_ALLOWED_REDIRECT_HOSTS": "domdimabot.com, \ufeffexample.test",
	}})
	if parsed, err := client.redirectURL("https://example.test/return", "BILLING_RETURN_URL"); err != nil || parsed.Host != "example.test" {
		t.Fatalf("BOM padded redirect host = %v err=%v", parsed, err)
	}
}

func TestCustomerPayloadAndRedirectURL(t *testing.T) {
	_, user, _ := testGiftForValidation()
	payload, err := customerPayload(user)
	if err != nil || payload["customer_id"] != user.PolarSHCustomerID {
		t.Fatalf("payload = %+v, err %v", payload, err)
	}
	if payload["customer_email"] != "buyer@example.invalid" || payload["customer_name"] != "Buyer Ñandú 😀" {
		t.Fatalf("payload multibyte/email = %+v", payload)
	}
	badUser := user
	badUser.PolarSHCustomerID = "not-a-uuid"
	if _, err := customerPayload(badUser); err == nil || err.(*CreditGiftRequestError).StatusCode != 409 ||
		err.Error() != "This billing account is not ready. Please sign in again or contact support." {
		t.Fatalf("bad customer err = %v", err)
	}
	client := New(&platform.Env{Vars: platform.MapVars{
		"BILLING_SUCCESS_URL":            "https://domdimabot.com/credits?gift=return",
		"BILLING_ALLOWED_REDIRECT_HOSTS": "domdimabot.com, example.test",
	}})
	if parsed, err := client.redirectURL("", "BILLING_SUCCESS_URL"); err != nil || parsed.Host != "domdimabot.com" {
		t.Fatalf("default redirect = %v, err %v", parsed, err)
	}
	if parsed, err := client.redirectURL("https://example.test/return?a=1", "BILLING_RETURN_URL"); err != nil || parsed.Host != "example.test" {
		t.Fatalf("allowed redirect = %v, err %v", parsed, err)
	}
	for _, value := range []string{
		"http://domdimabot.com/credits",
		"https://evil.test/credits",
		"https://user:pass@domdimabot.com/credits",
		"https://domdimabot.com:8443/credits",
		"://bad",
	} {
		if _, err := client.redirectURL(value, "BILLING_RETURN_URL"); err == nil || err.Error() != "Invalid return URL" {
			t.Fatalf("redirect %q err = %v", value, err)
		}
	}
}
