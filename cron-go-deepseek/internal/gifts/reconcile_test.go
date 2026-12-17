package gifts

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestGetGiftCreditGrantPagesAndRejectsUnconfirmed(t *testing.T) {
	h := newGiftHarness(t)
	calls := 0
	grantedAt := h.clock.Now().UTC().Format(time.RFC3339Nano)
	validGrant := GiftGrant{
		ID:         "grant-1",
		OrderID:    testStringPtr("order-1"),
		CustomerID: "cust-1",
		BenefitID:  "benefit-1",
		IsGranted:  true,
		GrantedAt:  testStringPtr(grantedAt),
		Benefit: GiftGrantBenefit{
			ID:   "benefit-1",
			Type: "meter_credit",
			Properties: &GiftBenefitProperties{
				MeterID:  AICreditsMeterID,
				Units:    testFloatPtr(40000),
				Rollover: testBoolPtr(true),
			},
		},
	}
	h.provider.listGrants = func(_ context.Context, customerID string, page int) (GiftGrantPage, error) {
		calls++
		if customerID != "cust-1" {
			t.Fatalf("customer = %q", customerID)
		}
		if page == 1 {
			return GiftGrantPage{Items: []GiftGrant{{ID: "other", OrderID: testStringPtr("other-order")}}, Pagination: GiftPagination{MaxPage: testFloatPtr(2)}}, nil
		}
		return GiftGrantPage{Items: []GiftGrant{validGrant}, Pagination: GiftPagination{MaxPage: testFloatPtr(2)}}, nil
	}
	grant, err := h.client.GetGiftCreditGrant(context.Background(), "order-1", "cust-1", "benefit-1", 40000)
	if err != nil || grant == nil || grant.ID != "grant-1" || calls != 2 {
		t.Fatalf("grant = %+v err=%v calls=%d", grant, err, calls)
	}

	revoked := validGrant
	revoked.IsRevoked = true
	h.provider.listGrants = func(context.Context, string, int) (GiftGrantPage, error) {
		return GiftGrantPage{Items: []GiftGrant{revoked}, Pagination: GiftPagination{MaxPage: testFloatPtr(1)}}, nil
	}
	if _, err := h.client.GetGiftCreditGrant(context.Background(), "order-1", "cust-1", "benefit-1", 40000); err == nil || err.Error() != "Gift credit grant was revoked" {
		t.Fatalf("revoked err = %v", err)
	}

	notGranted := validGrant
	notGranted.IsGranted = false
	h.provider.listGrants = func(context.Context, string, int) (GiftGrantPage, error) {
		return GiftGrantPage{Items: []GiftGrant{notGranted}, Pagination: GiftPagination{MaxPage: testFloatPtr(1)}}, nil
	}
	if grant, err := h.client.GetGiftCreditGrant(context.Background(), "order-1", "cust-1", "benefit-1", 40000); err != nil || grant != nil {
		t.Fatalf("not granted = %+v err=%v", grant, err)
	}

	badUnits := validGrant
	badUnits.Benefit = validGrant.Benefit
	props := *validGrant.Benefit.Properties
	props.Units = testFloatPtr(250000)
	badUnits.Benefit.Properties = &props
	h.provider.listGrants = func(context.Context, string, int) (GiftGrantPage, error) {
		return GiftGrantPage{Items: []GiftGrant{badUnits}, Pagination: GiftPagination{MaxPage: testFloatPtr(1)}}, nil
	}
	if _, err := h.client.GetGiftCreditGrant(context.Background(), "order-1", "cust-1", "benefit-1", 40000); err == nil || err.Error() != "Gift grant permanent credit confirmation is missing" {
		t.Fatalf("bad units err = %v", err)
	}

	h.provider.listGrants = func(context.Context, string, int) (GiftGrantPage, error) {
		return GiftGrantPage{Items: nil, Pagination: GiftPagination{}}, nil
	}
	if _, err := h.client.GetGiftCreditGrant(context.Background(), "order-1", "cust-1", "benefit-1", 40000); err == nil || err.Error() != "Gift credit grant lookup requires support" {
		t.Fatalf("missing pagination err = %v", err)
	}
}

func TestGetGiftCreditGrantRequiresEveryPermanentConfirmationField(t *testing.T) {
	h := newGiftHarness(t)
	grantedAt := h.clock.Now().UTC().Format(time.RFC3339Nano)
	makeGrant := func() GiftGrant {
		return GiftGrant{
			ID:         "grant-1",
			OrderID:    testStringPtr("order-1"),
			CustomerID: "cust-1",
			BenefitID:  "benefit-1",
			IsGranted:  true,
			GrantedAt:  testStringPtr(grantedAt),
			Benefit: GiftGrantBenefit{
				ID:   "benefit-1",
				Type: "meter_credit",
				Properties: &GiftBenefitProperties{
					MeterID:  AICreditsMeterID,
					Units:    testFloatPtr(40000),
					Rollover: testBoolPtr(true),
				},
			},
		}
	}
	const missing = "Gift grant permanent credit confirmation is missing"
	cases := []struct {
		name   string
		mutate func(*GiftGrant)
	}{
		{"missing granted_at", func(g *GiftGrant) { g.GrantedAt = nil }},
		{"empty granted_at", func(g *GiftGrant) { g.GrantedAt = testStringPtr("") }},
		{"invalid granted_at", func(g *GiftGrant) { g.GrantedAt = testStringPtr("not-a-date") }},
		{"benefit id", func(g *GiftGrant) { g.Benefit.ID = "other" }},
		{"benefit type", func(g *GiftGrant) { g.Benefit.Type = "usage" }},
		{"benefit properties missing", func(g *GiftGrant) { g.Benefit.Properties = nil }},
		{"meter id", func(g *GiftGrant) { g.Benefit.Properties.MeterID = "other" }},
		{"units missing", func(g *GiftGrant) { g.Benefit.Properties.Units = nil }},
		{"units wrong", func(g *GiftGrant) { g.Benefit.Properties.Units = testFloatPtr(250000) }},
		{"rollover missing", func(g *GiftGrant) { g.Benefit.Properties.Rollover = nil }},
		{"rollover false", func(g *GiftGrant) { g.Benefit.Properties.Rollover = testBoolPtr(false) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			grant := makeGrant()
			tc.mutate(&grant)
			h.provider.listGrants = func(context.Context, string, int) (GiftGrantPage, error) {
				return GiftGrantPage{Items: []GiftGrant{grant}, Pagination: GiftPagination{MaxPage: testFloatPtr(1)}}, nil
			}
			if _, err := h.client.GetGiftCreditGrant(context.Background(), "order-1", "cust-1", "benefit-1", 40000); err == nil || err.Error() != missing {
				t.Fatalf("err = %v, want %q", err, missing)
			}
		})
	}
	revoked := makeGrant()
	revoked.IsGranted = false
	revoked.IsRevoked = true
	h.provider.listGrants = func(context.Context, string, int) (GiftGrantPage, error) {
		return GiftGrantPage{Items: []GiftGrant{revoked}, Pagination: GiftPagination{MaxPage: testFloatPtr(1)}}, nil
	}
	if _, err := h.client.GetGiftCreditGrant(context.Background(), "order-1", "cust-1", "benefit-1", 40000); err == nil || err.Error() != "Gift credit grant was revoked" {
		t.Fatalf("ungranted revoked err = %v", err)
	}
	h.provider.listGrants = func(context.Context, string, int) (GiftGrantPage, error) {
		other := makeGrant()
		other.OrderID = testStringPtr("other-order")
		return GiftGrantPage{Items: []GiftGrant{other}, Pagination: GiftPagination{MaxPage: testFloatPtr(1)}}, nil
	}
	if grant, err := h.client.GetGiftCreditGrant(context.Background(), "order-1", "cust-1", "benefit-1", 40000); err != nil || grant != nil {
		t.Fatalf("nonmatching last page = %+v err=%v", grant, err)
	}
}

func TestRecoverGiftCheckoutAndOrderBounds(t *testing.T) {
	h := newGiftHarness(t)
	matching := func(id string) GiftCheckout {
		return GiftCheckout{ID: id, Metadata: map[string]any{"gift_id": "gift-😀"}}
	}
	h.provider.listCheckouts = func(_ context.Context, _, _ string, page int) (GiftCheckoutPage, error) {
		if page == 1 {
			return GiftCheckoutPage{Items: []GiftCheckout{matching("co-1"), {ID: "unrelated", Metadata: map[string]any{"gift_id": "other"}}}, Pagination: GiftPagination{MaxPage: testFloatPtr(2)}}, nil
		}
		return GiftCheckoutPage{Items: []GiftCheckout{matching("co-2")}, Pagination: GiftPagination{MaxPage: testFloatPtr(2)}}, nil
	}
	if _, err := h.client.RecoverGiftCheckout(context.Background(), "gift-😀", "prod", "user"); err == nil || err.Error() != "Multiple gift checkouts require support" {
		t.Fatalf("multiple checkouts err = %v", err)
	}
	h.provider.listCheckouts = func(context.Context, string, string, int) (GiftCheckoutPage, error) {
		return GiftCheckoutPage{Items: []GiftCheckout{matching("co-1")}, Pagination: GiftPagination{MaxPage: testFloatPtr(1)}}, nil
	}
	checkout, err := h.client.RecoverGiftCheckout(context.Background(), "gift-😀", "prod", "user")
	if err != nil || checkout == nil || checkout.ID != "co-1" {
		t.Fatalf("checkout = %+v err=%v", checkout, err)
	}
	h.provider.listCheckouts = func(context.Context, string, string, int) (GiftCheckoutPage, error) {
		return GiftCheckoutPage{Items: nil, Pagination: GiftPagination{}}, nil
	}
	if _, err := h.client.RecoverGiftCheckout(context.Background(), "gift-😀", "prod", "user"); err == nil || err.Error() != "Gift checkout recovery requires support" {
		t.Fatalf("unbounded recovery err = %v", err)
	}

	h.provider.listOrders = func(context.Context, string) (GiftOrderPage, error) {
		return GiftOrderPage{Items: []GiftOrder{{ID: "o1"}, {ID: "o2"}}}, nil
	}
	if _, err := h.client.GetGiftCheckoutOrder(context.Background(), "co"); err == nil || err.Error() != "Multiple gift orders require support" {
		t.Fatalf("multiple orders err = %v", err)
	}
	h.provider.listOrders = func(context.Context, string) (GiftOrderPage, error) {
		return GiftOrderPage{Items: nil}, nil
	}
	if order, err := h.client.GetGiftCheckoutOrder(context.Background(), "co"); err != nil || order != nil {
		t.Fatalf("empty orders = %+v err=%v", order, err)
	}
}

func TestLocalValidationRejectsBeforeStorage(t *testing.T) {
	client := New(nil)
	if _, err := client.FindGiftRecipient(context.Background(), "bad login!"); err == nil || err.Error() != "Enter an exact Twitch channel name" {
		t.Fatalf("bad recipient login err = %v", err)
	}
	if _, err := client.SearchGiftRecipients(context.Background(), "@ab", User{}); err == nil || err.Error() != "Enter at least 3 characters of a Twitch channel name" {
		t.Fatalf("short search err = %v", err)
	}
	if _, err := client.GetCreditGift(context.Background(), "not-a-gift", User{}); err == nil || err.Error() != "Gift not found" {
		t.Fatalf("gift id err = %v", err)
	}
	if _, err := client.CreateCreditGiftCheckout(context.Background(), GiftCheckoutRequest{}); err == nil || err.Error() != "Confirm the recipient and gift refund policy" {
		t.Fatalf("checkout confirm err = %v", err)
	}
	if _, err := client.LoadGiftPair(context.Background(), "unknown"); err == nil || err.Error() != "Unknown gift pack" {
		t.Fatalf("unknown pack err = %v", err)
	}
	var providerErr *GiftProviderError
	if errors.As(errors.New("x"), &providerErr) {
		t.Fatal("unexpected provider error")
	}
}
