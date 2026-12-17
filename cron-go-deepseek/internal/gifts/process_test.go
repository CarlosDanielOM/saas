package gifts

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/platform"
)

type testClock struct {
	now time.Time
}

func (c *testClock) Now() time.Time { return c.now }
func (c *testClock) After(time.Duration) <-chan time.Time {
	ch := make(chan time.Time)
	return ch
}
func (c *testClock) Sleep(context.Context, time.Duration) error { return nil }

type memoryStore struct {
	clock        *testClock
	gifts        map[string]*Gift
	users        map[bson.ObjectID]*User
	rejectFence  bool
	releaseCalls int
	acceptCalls  int
	lastLease    time.Duration
	updateFields []bson.M
}

func cloneGift(g *Gift) *Gift {
	if g == nil {
		return nil
	}
	c := *g
	return &c
}

func (s *memoryStore) ClaimDue(_ context.Context, now time.Time, token string, lease time.Duration) (*Gift, error) {
	ids := make([]string, 0, len(s.gifts))
	for id := range s.gifts {
		ids = append(ids, id)
	}
	// Deterministic insertion order is not needed by these single-gift tests.
	for _, id := range ids {
		gift := s.gifts[id]
		if gift == nil || gift.NextAttemptAt.After(now) {
			continue
		}
		if gift.LeaseUntil != nil && gift.LeaseUntil.After(now) {
			continue
		}
		eligible := false
		switch gift.Status {
		case GiftStatusExpired:
			eligible = false
		case GiftStatusDelivered:
			eligible = gift.AnnouncedAt == nil && gift.AnnouncementStoppedAt == nil
		default:
			eligible = true
		}
		if !eligible {
			continue
		}
		gift.LeaseToken = token
		leaseUntil := now.Add(lease)
		gift.LeaseUntil = &leaseUntil
		gift.UpdatedAt = now
		s.lastLease = lease
		return cloneGift(gift), nil
	}
	return nil, nil
}

func (s *memoryStore) fenced(gift *Gift, token string, fenceNow time.Time) bool {
	return gift != nil && gift.LeaseToken == token && gift.LeaseUntil != nil && gift.LeaseUntil.After(fenceNow)
}

func (s *memoryStore) UpdateFenced(_ context.Context, id, token string, fenceNow time.Time, fields bson.M) (bool, error) {
	if s.rejectFence {
		return false, nil
	}
	gift := s.gifts[id]
	if !s.fenced(gift, token, fenceNow) {
		return false, nil
	}
	applyGiftFields(gift, fields)
	gift.UpdatedAt = fenceNow
	s.updateFields = append(s.updateFields, fields)
	return true, nil
}

func (s *memoryStore) ExistsFenced(_ context.Context, id, token string, fenceNow time.Time) (bool, error) {
	if s.rejectFence {
		return false, nil
	}
	return s.fenced(s.gifts[id], token, fenceNow), nil
}

func (s *memoryStore) ExpireIfUnpaid(_ context.Context, id, token string, fenceNow time.Time, guard bson.M) (bool, error) {
	gift := s.gifts[id]
	if !s.fenced(gift, token, fenceNow) || gift.PaidAt != nil {
		return false, nil
	}
	if guard != nil {
		if raw, ok := guard["checkoutId"]; ok {
			if condition, ok := raw.(bson.M); ok {
				if exists, ok := condition["$exists"].(bool); ok && !exists && gift.CheckoutID != "" {
					return false, nil
				}
			}
		}
	}
	gift.Status = GiftStatusExpired
	expiredAt := fenceNow
	gift.ExpiredAt = &expiredAt
	gift.LastError = ""
	gift.UpdatedAt = fenceNow
	return true, nil
}

func (s *memoryStore) ReleaseLease(_ context.Context, id, token string, now, nextAttemptAt time.Time) error {
	s.releaseCalls++
	gift := s.gifts[id]
	if !s.fenced(gift, token, now) {
		return nil
	}
	gift.NextAttemptAt = nextAttemptAt
	gift.LeaseToken = ""
	gift.LeaseUntil = nil
	gift.UpdatedAt = now
	return nil
}

func (s *memoryStore) GiftPaidExists(_ context.Context, id string) (bool, error) {
	gift := s.gifts[id]
	return gift != nil && gift.PaidAt != nil, nil
}

func (s *memoryStore) FindGiftByID(_ context.Context, id string) (*Gift, error) {
	return cloneGift(s.gifts[id]), nil
}

func (s *memoryStore) FindGiftForUser(_ context.Context, id string, userID bson.ObjectID) (*Gift, error) {
	gift := s.gifts[id]
	if gift == nil || (gift.BuyerID != userID && gift.RecipientID != userID) {
		return nil, nil
	}
	return cloneGift(gift), nil
}

func memoryNumber(value any) float64 {
	switch v := value.(type) {
	case float64:
		return v
	case float32:
		return float64(v)
	case int:
		return float64(v)
	case int64:
		return float64(v)
	default:
		return 0
	}
}

func (s *memoryStore) UpsertReservation(_ context.Context, id string, setOnInsert bson.M, now time.Time) error {
	if existing := s.gifts[id]; existing != nil {
		existing.UpdatedAt = now
		return nil
	}
	gift := &Gift{ID: id, CreatedAt: now, UpdatedAt: now, NextAttemptAt: now}
	for key, value := range setOnInsert {
		switch key {
		case "buyerId":
			if parsed, ok := value.(bson.ObjectID); ok {
				gift.BuyerID = parsed
			}
		case "recipientId":
			if parsed, ok := value.(bson.ObjectID); ok {
				gift.RecipientID = parsed
			}
		case "buyerLogin":
			gift.BuyerLogin, _ = value.(string)
		case "recipientLogin":
			gift.RecipientLogin, _ = value.(string)
		case "recipientName":
			gift.RecipientName, _ = value.(string)
		case "recipientChannelId":
			gift.RecipientChannelID, _ = value.(string)
		case "productId":
			gift.ProductID, _ = value.(string)
		case "fulfillmentProductId":
			gift.FulfillmentProductID, _ = value.(string)
		case "benefitId":
			gift.BenefitID, _ = value.(string)
		case "credits":
			gift.Credits = memoryNumber(value)
		case "priceAmount":
			gift.PriceAmount = memoryNumber(value)
		case "priceCurrency":
			gift.PriceCurrency, _ = value.(string)
		case "status":
			gift.Status, _ = value.(string)
		case "noRefundsAcknowledgedAt":
			if parsed, ok := toTime(value); ok {
				gift.NoRefundsAcknowledgedAt = parsed
			}
		case "nextAttemptAt":
			if parsed, ok := toTime(value); ok {
				gift.NextAttemptAt = parsed
			}
		}
	}
	s.gifts[id] = gift
	return nil
}

func (s *memoryStore) ClaimPurchaseCreate(_ context.Context, id string, now time.Time) (bool, error) {
	gift := s.gifts[id]
	if gift == nil || gift.PurchaseCreateStartedAt != nil {
		return false, nil
	}
	started := now
	gift.PurchaseCreateStartedAt = &started
	gift.UpdatedAt = now
	return true, nil
}

func (s *memoryStore) SetPurchaseCheckout(_ context.Context, id, checkoutID, checkoutURL, buyerCustomerID string, now time.Time) error {
	gift := s.gifts[id]
	if gift == nil || gift.PaidAt != nil {
		return nil
	}
	gift.CheckoutID = checkoutID
	gift.CheckoutURL = checkoutURL
	if buyerCustomerID != "" {
		gift.BuyerCustomerID = buyerCustomerID
	}
	gift.NextAttemptAt = now
	gift.UpdatedAt = now
	return nil
}

func (s *memoryStore) AcceptPaidOrder(_ context.Context, id string, order GiftOrder, now time.Time) error {
	s.acceptCalls++
	gift := s.gifts[id]
	if gift == nil || gift.PaidAt != nil {
		return nil
	}
	gift.PaidOrderID = order.ID
	gift.BuyerCustomerID = order.CustomerID
	paidAt := now
	gift.PaidAt = &paidAt
	gift.Status = GiftStatusPaymentReceived
	gift.NextAttemptAt = now
	gift.UpdatedAt = now
	return nil
}

func (s *memoryStore) FindUserByID(_ context.Context, id bson.ObjectID) (*User, error) {
	return s.users[id], nil
}

func (s *memoryStore) FindCurrentPlanUser(_ context.Context, channelID, customerID string) (*User, error) {
	for _, user := range s.users {
		for _, account := range user.Accounts {
			if account.Type == "twitch" && account.ID == channelID {
				if customerID != "" && user.PolarSHCustomerID != customerID {
					continue
				}
				return user, nil
			}
		}
	}
	return nil, nil
}

func (s *memoryStore) FindUserByLogin(context.Context, string) (*User, error) { return nil, nil }

func (s *memoryStore) SearchUsersByLogin(context.Context, string, bson.ObjectID) ([]User, error) {
	return nil, nil
}

func (s *memoryStore) UpdateUserCustomerMapping(_ context.Context, recipientID bson.ObjectID, customerID string, now time.Time) (int64, error) {
	user := s.users[recipientID]
	if user == nil {
		return 0, nil
	}
	if user.PolarSHCustomerID != "" && user.PolarSHCustomerID != customerID {
		return 0, nil
	}
	user.PolarSHCustomerID = customerID
	return 1, nil
}

type fakeProvider struct {
	getProduct       func(context.Context, string) (GiftProduct, error)
	getCustomer      func(context.Context, string) (map[string]any, error)
	getCustomerState func(context.Context, string) (map[string]any, error)
	createCheckout   func(context.Context, string, map[string]any) (GiftCheckout, error)
	getCheckout      func(context.Context, string) (GiftCheckout, error)
	confirmCheckout  func(context.Context, string) error
	listCheckouts    func(context.Context, string, string, int) (GiftCheckoutPage, error)
	getOrder         func(context.Context, string) (GiftOrder, error)
	listOrders       func(context.Context, string) (GiftOrderPage, error)
	listGrants       func(context.Context, string, int) (GiftGrantPage, error)
	calls            []string
	lastCheckoutBody map[string]any
	lastIdempotency  string
	confirmSecret    string
}

func (p *fakeProvider) GetProduct(ctx context.Context, id string) (GiftProduct, error) {
	p.calls = append(p.calls, "product:"+id)
	if p.getProduct != nil {
		return p.getProduct(ctx, id)
	}
	return GiftProduct{}, errors.New("unexpected GetProduct")
}
func (p *fakeProvider) GetCustomer(ctx context.Context, id string) (map[string]any, error) {
	p.calls = append(p.calls, "customer:"+id)
	if p.getCustomer != nil {
		return p.getCustomer(ctx, id)
	}
	return nil, errors.New("unexpected GetCustomer")
}
func (p *fakeProvider) GetCustomerState(ctx context.Context, id string) (map[string]any, error) {
	p.calls = append(p.calls, "state:"+id)
	if p.getCustomerState != nil {
		return p.getCustomerState(ctx, id)
	}
	return nil, errors.New("unexpected GetCustomerState")
}
func (p *fakeProvider) CreateCheckout(ctx context.Context, key string, body map[string]any) (GiftCheckout, error) {
	p.calls = append(p.calls, "create:"+key)
	p.lastIdempotency = key
	p.lastCheckoutBody = body
	if p.createCheckout != nil {
		return p.createCheckout(ctx, key, body)
	}
	return GiftCheckout{}, errors.New("unexpected CreateCheckout")
}
func (p *fakeProvider) GetCheckout(ctx context.Context, id string) (GiftCheckout, error) {
	p.calls = append(p.calls, "checkout:"+id)
	if p.getCheckout != nil {
		return p.getCheckout(ctx, id)
	}
	return GiftCheckout{}, errors.New("unexpected GetCheckout")
}
func (p *fakeProvider) ConfirmCheckout(ctx context.Context, secret string) error {
	p.calls = append(p.calls, "confirm")
	p.confirmSecret = secret
	if p.confirmCheckout != nil {
		return p.confirmCheckout(ctx, secret)
	}
	return errors.New("unexpected ConfirmCheckout")
}
func (p *fakeProvider) ListCheckouts(ctx context.Context, productID, userID string, page int) (GiftCheckoutPage, error) {
	p.calls = append(p.calls, "listCheckouts")
	if p.listCheckouts != nil {
		return p.listCheckouts(ctx, productID, userID, page)
	}
	return GiftCheckoutPage{}, nil
}
func (p *fakeProvider) GetOrder(ctx context.Context, id string) (GiftOrder, error) {
	p.calls = append(p.calls, "order:"+id)
	if p.getOrder != nil {
		return p.getOrder(ctx, id)
	}
	return GiftOrder{}, errors.New("unexpected GetOrder")
}
func (p *fakeProvider) ListOrders(ctx context.Context, checkoutID string) (GiftOrderPage, error) {
	p.calls = append(p.calls, "listOrders")
	if p.listOrders != nil {
		return p.listOrders(ctx, checkoutID)
	}
	return GiftOrderPage{}, nil
}
func (p *fakeProvider) ListGrants(ctx context.Context, customerID string, page int) (GiftGrantPage, error) {
	p.calls = append(p.calls, "listGrants")
	if p.listGrants != nil {
		return p.listGrants(ctx, customerID, page)
	}
	return GiftGrantPage{}, nil
}

type fakeChat struct {
	calls   int
	channel string
	message string
	result  chatResult
}

func (f *fakeChat) Send(_ context.Context, channelID, message string) chatResult {
	f.calls++
	f.channel = channelID
	f.message = message
	return f.result
}

type giftHarness struct {
	t            *testing.T
	clock        *testClock
	client       *Client
	store        *memoryStore
	provider     *fakeProvider
	chat         *fakeChat
	buyer        User
	recipient    User
	refreshCalls int
	pair         GiftPackPair
	paidProduct  GiftProduct
	freeProduct  GiftProduct
}

const (
	testBuyerCustomer     = "11111111-1111-4111-8111-111111111111"
	testRecipientCustomer = "22222222-2222-4222-8222-222222222222"
)

func newGiftHarness(t *testing.T) *giftHarness {
	t.Helper()
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	clock := &testClock{now: now}
	buyerOID, _ := bson.ObjectIDFromHex("aaaaaaaaaaaaaaaaaaaaaaaa")
	recipientOID, _ := bson.ObjectIDFromHex("bbbbbbbbbbbbbbbbbbbbbbbb")
	buyer := User{
		ID:                buyerOID,
		Name:              "Buyer Ñandú 😀",
		Email:             "buyer@example.invalid",
		PolarSHCustomerID: testBuyerCustomer,
		Accounts:          []UserAccount{{Type: "twitch", ID: "411", Name: "BuyerLogin"}},
	}
	recipient := User{
		ID:                recipientOID,
		Name:              "Recipient Ñandú 😀",
		Language:          "es",
		PolarSHCustomerID: testRecipientCustomer,
		Accounts:          []UserAccount{{Type: "twitch", ID: "422", Name: "RecipientLogin"}},
	}
	pair := GiftPackPairs[0]
	paid, free := validPairProducts(pair)
	env := &platform.Env{
		Clock: clock,
		Vars: platform.MapVars{
			"BILLING_ALLOWED_REDIRECT_HOSTS": "domdimabot.com,www.domdimabot.com",
			"BILLING_SUCCESS_URL":            "https://domdimabot.com/credits?gift=return",
			"BILLING_RETURN_URL":             "https://domdimabot.com/credits",
		},
	}
	client := New(env)
	store := &memoryStore{
		clock: clock,
		gifts: map[string]*Gift{},
		users: map[bson.ObjectID]*User{buyer.ID: &buyer, recipient.ID: &recipient},
	}
	provider := &fakeProvider{}
	chat := &fakeChat{}
	client.store = store
	client.provider = provider
	client.chat = chat
	h := &giftHarness{
		t: t, clock: clock, client: client, store: store, provider: provider, chat: chat,
		buyer: buyer, recipient: recipient, pair: pair, paidProduct: paid, freeProduct: free,
	}
	client.refreshCredits = func(context.Context, *Gift) error {
		h.refreshCalls++
		return nil
	}
	provider.getProduct = func(_ context.Context, id string) (GiftProduct, error) {
		if id == paid.ID {
			return paid, nil
		}
		if id == free.ID {
			return free, nil
		}
		return GiftProduct{}, errors.New("unknown product")
	}
	provider.getCustomer = func(_ context.Context, id string) (map[string]any, error) {
		if id == testRecipientCustomer {
			return map[string]any{"id": id, "external_id": recipient.ID.Hex(), "deleted_at": nil}, nil
		}
		if id == testBuyerCustomer {
			return map[string]any{"id": id, "external_id": buyer.ID.Hex(), "deleted_at": nil}, nil
		}
		return map[string]any{}, nil
	}
	return h
}

func (h *giftHarness) addGift(gift *Gift) {
	h.store.gifts[gift.ID] = gift
}

func (h *giftHarness) makeDue(id string) {
	gift := h.store.gifts[id]
	if gift != nil {
		gift.NextAttemptAt = h.clock.Now().Add(-time.Second)
	}
}

func (h *giftHarness) purchaseCheckoutFor(gift *Gift) GiftCheckout {
	return GiftCheckout{
		ID:                 gift.CheckoutID,
		URL:                "https://polar.sh/checkout/" + gift.CheckoutID,
		ClientSecret:       "secret_purchase",
		Status:             "open",
		ProductID:          testStringPtr(gift.ProductID),
		CustomerID:         testStringPtr(testBuyerCustomer),
		CustomerExternalID: testStringPtr(h.buyer.ID.Hex()),
		Amount:             testFloatPtr(gift.PriceAmount),
		DiscountAmount:     testFloatPtr(0),
		TotalAmount:        testFloatPtr(gift.PriceAmount),
		Currency:           gift.PriceCurrency,
		Metadata:           map[string]any{"source": GiftSourcePurchase, "gift_id": gift.ID},
		ExpiresAt:          testStringPtr(h.clock.Now().Add(20 * time.Hour).Format(time.RFC3339Nano)),
	}
}

func (h *giftHarness) purchaseOrderFor(gift *Gift) GiftOrder {
	return GiftOrder{
		ID:             gift.PaidOrderID,
		Paid:           true,
		Status:         "paid",
		ProductID:      gift.ProductID,
		CheckoutID:     testStringPtr(gift.CheckoutID),
		CustomerID:     testBuyerCustomer,
		Customer:       GiftOrderCustomer{ID: testBuyerCustomer, ExternalID: testStringPtr(h.buyer.ID.Hex())},
		TotalAmount:    testFloatPtr(gift.PriceAmount + 8),
		DiscountAmount: testFloatPtr(0),
		RefundedAmount: testFloatPtr(0),
		Currency:       gift.PriceCurrency,
		Metadata:       map[string]any{"source": GiftSourcePurchase, "gift_id": gift.ID},
	}
}

func (h *giftHarness) newUnpaidGift(age time.Duration) *Gift {
	gift := &Gift{
		ID:                      strings.Repeat("a", 64),
		BuyerID:                 h.buyer.ID,
		RecipientID:             h.recipient.ID,
		BuyerLogin:              "giftbuyer",
		RecipientLogin:          "giftrecipient",
		RecipientName:           "Recipient Ñandú",
		RecipientChannelID:      "422",
		ProductID:               h.pair.ProductID,
		FulfillmentProductID:    h.pair.FulfillmentProductID,
		BenefitID:               "benefit-1",
		Credits:                 h.pair.Credits,
		PriceAmount:             100,
		PriceCurrency:           "usd",
		Status:                  GiftStatusAwaitingPayment,
		CheckoutID:              "co_purchase",
		CheckoutURL:             "https://polar.sh/checkout/co_purchase",
		NoRefundsAcknowledgedAt: h.clock.Now().Add(-age),
		NextAttemptAt:           h.clock.Now().Add(-time.Second),
		CreatedAt:               h.clock.Now().Add(-age),
		UpdatedAt:               h.clock.Now().Add(-age),
	}
	h.addGift(gift)
	return gift
}

func (h *giftHarness) newPaidGift(status string) *Gift {
	now := h.clock.Now()
	paidAt := now.Add(-time.Minute)
	gift := &Gift{
		ID:                      strings.Repeat("b", 64),
		BuyerID:                 h.buyer.ID,
		RecipientID:             h.recipient.ID,
		BuyerLogin:              "giftbuyer",
		RecipientLogin:          "giftrecipient",
		RecipientName:           "Recipient Ñandú",
		RecipientChannelID:      "422",
		ProductID:               h.pair.ProductID,
		FulfillmentProductID:    h.pair.FulfillmentProductID,
		BenefitID:               "benefit-1",
		Credits:                 h.pair.Credits,
		PriceAmount:             100,
		PriceCurrency:           "usd",
		Status:                  status,
		CheckoutID:              "co_purchase",
		CheckoutURL:             "https://polar.sh/checkout/co_purchase",
		PaidOrderID:             "order_paid",
		BuyerCustomerID:         testBuyerCustomer,
		PaidAt:                  &paidAt,
		NoRefundsAcknowledgedAt: now.Add(-10 * time.Minute),
		NextAttemptAt:           now.Add(-time.Second),
		CreatedAt:               now.Add(-10 * time.Minute),
		UpdatedAt:               now.Add(-time.Minute),
	}
	h.addGift(gift)
	return gift
}

func TestProcessCreditGiftUnpaidPollingAndExpiry(t *testing.T) {
	h := newGiftHarness(t)
	gift := h.newUnpaidGift(5 * time.Minute)
	h.provider.listOrders = func(context.Context, string) (GiftOrderPage, error) {
		return GiftOrderPage{Items: nil, Pagination: GiftPagination{MaxPage: testFloatPtr(1)}}, nil
	}
	h.provider.getCheckout = func(_ context.Context, id string) (GiftCheckout, error) {
		return h.purchaseCheckoutFor(gift), nil
	}
	claimed, err := h.client.ProcessCreditGift(context.Background())
	if err != nil || !claimed {
		t.Fatalf("pass 1 claimed=%v err=%v", claimed, err)
	}
	if h.store.lastLease != 120*time.Second {
		t.Fatalf("lease = %s, want 120s", h.store.lastLease)
	}
	stored := h.store.gifts[gift.ID]
	if stored.Status != GiftStatusAwaitingPayment || stored.LeaseToken != "" || stored.LeaseUntil != nil {
		t.Fatalf("stored after pass 1 = %+v", stored)
	}
	if !stored.NextAttemptAt.Equal(h.clock.Now().Add(30 * time.Second)) {
		t.Fatalf("young unpaid next = %s, want +30s", stored.NextAttemptAt)
	}

	// Older than 30 minutes polls every 5 minutes.
	gift.CreatedAt = h.clock.Now().Add(-2 * time.Hour)
	h.makeDue(gift.ID)
	if claimed, err = h.client.ProcessCreditGift(context.Background()); err != nil || !claimed {
		t.Fatalf("pass 2 claimed=%v err=%v", claimed, err)
	}
	if !h.store.gifts[gift.ID].NextAttemptAt.Equal(h.clock.Now().Add(5 * time.Minute)) {
		t.Fatalf("old unpaid next = %s, want +5m", h.store.gifts[gift.ID].NextAttemptAt)
	}

	// An open checkout an hour past expiry closes the gift as expired.
	closed := h.purchaseCheckoutFor(gift)
	closed.ExpiresAt = testStringPtr(h.clock.Now().Add(-2 * time.Hour).Format(time.RFC3339Nano))
	h.provider.getCheckout = func(context.Context, string) (GiftCheckout, error) { return closed, nil }
	h.makeDue(gift.ID)
	if claimed, err = h.client.ProcessCreditGift(context.Background()); err != nil || !claimed {
		t.Fatalf("pass 3 claimed=%v err=%v", claimed, err)
	}
	stored = h.store.gifts[gift.ID]
	if stored.Status != GiftStatusExpired || stored.ExpiredAt == nil || stored.LastError != "" {
		t.Fatalf("expired stored = %+v", stored)
	}
	h.makeDue(gift.ID)
	if claimed, err = h.client.ProcessCreditGift(context.Background()); err != nil || claimed {
		t.Fatalf("expired gift must never be claimed: claimed=%v err=%v", claimed, err)
	}
}

func TestProcessCreditGiftReservationWithoutCheckoutExpiryAndRaceGuard(t *testing.T) {
	h := newGiftHarness(t)
	gift := h.newUnpaidGift(time.Hour)
	gift.CheckoutID = ""
	gift.CheckoutURL = ""
	h.makeDue(gift.ID)
	if claimed, err := h.client.ProcessCreditGift(context.Background()); err != nil || !claimed {
		t.Fatalf("young reservation claimed=%v err=%v", claimed, err)
	}
	if !h.store.gifts[gift.ID].NextAttemptAt.Equal(h.clock.Now().Add(time.Minute)) {
		t.Fatalf("reservation next = %s, want +60s", h.store.gifts[gift.ID].NextAttemptAt)
	}
	gift.CreatedAt = h.clock.Now().Add(-72 * time.Hour)
	h.makeDue(gift.ID)
	if claimed, err := h.client.ProcessCreditGift(context.Background()); err != nil || !claimed {
		t.Fatalf("old reservation claimed=%v err=%v", claimed, err)
	}
	if h.store.gifts[gift.ID].Status != GiftStatusExpired {
		t.Fatalf("old reservation status = %s", h.store.gifts[gift.ID].Status)
	}

	// Race: a checkout appears while the recovery scan runs. The conditional
	// expiry filter checkoutId:{$exists:false} must not overwrite it.
	raced := h.newUnpaidGift(72 * time.Hour)
	raced.ID = strings.Repeat("c", 64)
	raced.CheckoutID = ""
	raced.CheckoutURL = ""
	started := h.clock.Now().Add(-72 * time.Hour)
	raced.PurchaseCreateStartedAt = &started
	h.addGift(raced)
	h.provider.listCheckouts = func(_ context.Context, _, _ string, _ int) (GiftCheckoutPage, error) {
		h.store.gifts[raced.ID].CheckoutID = "co_late"
		return GiftCheckoutPage{Items: nil, Pagination: GiftPagination{MaxPage: testFloatPtr(1)}}, nil
	}
	h.makeDue(raced.ID)
	if claimed, err := h.client.ProcessCreditGift(context.Background()); err != nil || !claimed {
		t.Fatalf("raced reservation claimed=%v err=%v", claimed, err)
	}
	if h.store.gifts[raced.ID].Status != GiftStatusAwaitingPayment {
		t.Fatalf("race expiry overwrote payment reservation: %+v", h.store.gifts[raced.ID])
	}
}

func TestProcessCreditGiftPaidFlowCreateConfirmGrantDeliverAnnounce(t *testing.T) {
	h := newGiftHarness(t)
	gift := h.newPaidGift(GiftStatusPaymentReceived)
	purchaseOrder := h.purchaseOrderFor(gift)

	fulfillmentCheckout := GiftCheckout{}
	confirmCalled := false
	var createBody map[string]any
	h.provider.getOrder = func(_ context.Context, id string) (GiftOrder, error) {
		if id == gift.PaidOrderID {
			return purchaseOrder, nil
		}
		return GiftOrder{}, errors.New("unexpected order")
	}
	h.provider.createCheckout = func(_ context.Context, key string, body map[string]any) (GiftCheckout, error) {
		if key != "gift-fulfillment:"+gift.ID {
			t.Fatalf("idempotency key = %q", key)
		}
		createBody = body
		fulfillmentCheckout = GiftCheckout{
			ID:                 "co_fulfill",
			URL:                "https://polar.sh/checkout/co_fulfill",
			ClientSecret:       "secret_fulfill",
			Status:             "open",
			ProductID:          testStringPtr(gift.FulfillmentProductID),
			CustomerID:         testStringPtr(testRecipientCustomer),
			CustomerExternalID: testStringPtr(h.recipient.ID.Hex()),
			Amount:             testFloatPtr(0),
			DiscountAmount:     testFloatPtr(0),
			TotalAmount:        testFloatPtr(0),
			Currency:           "usd",
			Metadata: map[string]any{
				"source":          GiftSourceFulfillment,
				"gift_id":         gift.ID,
				"parent_order_id": gift.PaidOrderID,
				"credits":         gift.Credits,
				"rollover":        true,
			},
		}
		return fulfillmentCheckout, nil
	}
	h.provider.getCheckout = func(_ context.Context, id string) (GiftCheckout, error) {
		if id != "co_fulfill" {
			t.Fatalf("unexpected checkout %q", id)
		}
		return fulfillmentCheckout, nil
	}
	h.provider.confirmCheckout = func(context.Context, string) error {
		confirmCalled = true
		fulfillmentCheckout.Status = "succeeded"
		return nil
	}
	h.provider.listOrders = func(_ context.Context, checkoutID string) (GiftOrderPage, error) {
		if checkoutID != "co_fulfill" {
			return GiftOrderPage{}, nil
		}
		return GiftOrderPage{Items: []GiftOrder{{
			ID:             "order_fulfill",
			Paid:           true,
			Status:         "paid",
			ProductID:      gift.FulfillmentProductID,
			CheckoutID:     testStringPtr("co_fulfill"),
			CustomerID:     testRecipientCustomer,
			Customer:       GiftOrderCustomer{ID: testRecipientCustomer, ExternalID: testStringPtr(h.recipient.ID.Hex())},
			TotalAmount:    testFloatPtr(0),
			DiscountAmount: testFloatPtr(0),
			RefundedAmount: testFloatPtr(0),
			Currency:       "usd",
			Metadata: map[string]any{
				"source":          GiftSourceFulfillment,
				"gift_id":         gift.ID,
				"parent_order_id": gift.PaidOrderID,
			},
		}}, Pagination: GiftPagination{MaxPage: testFloatPtr(1)}}, nil
	}
	grantedAt := h.clock.Now().UTC().Format(time.RFC3339Nano)
	h.provider.listGrants = func(_ context.Context, customerID string, _ int) (GiftGrantPage, error) {
		if customerID != testRecipientCustomer {
			t.Fatalf("grant customer = %q", customerID)
		}
		return GiftGrantPage{Items: []GiftGrant{{
			ID:         "grant_1",
			OrderID:    testStringPtr("order_fulfill"),
			CustomerID: testRecipientCustomer,
			BenefitID:  "benefit-1",
			IsGranted:  true,
			GrantedAt:  testStringPtr(grantedAt),
			Benefit: GiftGrantBenefit{
				ID:   "benefit-1",
				Type: "meter_credit",
				Properties: &GiftBenefitProperties{
					MeterID:  AICreditsMeterID,
					Units:    testFloatPtr(gift.Credits),
					Rollover: testBoolPtr(true),
				},
			},
		}}, Pagination: GiftPagination{MaxPage: testFloatPtr(1)}}, nil
	}

	// Pass 1: paid -> verify buyer order, recipient customer, create the
	// free benefit-bearing fulfillment checkout only once.
	claimed, err := h.client.ProcessCreditGift(context.Background())
	if err != nil || !claimed {
		t.Fatalf("pass 1 claimed=%v err=%v", claimed, err)
	}
	stored := h.store.gifts[gift.ID]
	if stored.Status != GiftStatusDelivering || stored.FulfillmentCheckoutID != "co_fulfill" ||
		stored.FulfillmentCreateStartedAt == nil || stored.RecipientCustomerID != testRecipientCustomer {
		t.Fatalf("after create = %+v", stored)
	}
	if !stored.NextAttemptAt.Equal(h.clock.Now().Add(5 * time.Second)) {
		t.Fatalf("after create next = %s, want +5s", stored.NextAttemptAt)
	}
	if createBody["customer_id"] != testRecipientCustomer || createBody["external_customer_id"] != h.recipient.ID.Hex() ||
		createBody["allow_discount_codes"] != false {
		t.Fatalf("create body = %+v", createBody)
	}
	products, _ := createBody["products"].([]string)
	if len(products) != 1 || products[0] != gift.FulfillmentProductID {
		t.Fatalf("create products = %#v", createBody["products"])
	}
	metadata, _ := createBody["metadata"].(map[string]any)
	if metadata["source"] != GiftSourceFulfillment || metadata["gift_id"] != gift.ID ||
		metadata["parent_order_id"] != gift.PaidOrderID || metadata["credits"] != gift.Credits || metadata["rollover"] != true {
		t.Fatalf("create metadata = %+v", metadata)
	}
	if h.chat.calls != 0 || h.refreshCalls != 0 {
		t.Fatalf("side effects before credit: chat=%d refresh=%d", h.chat.calls, h.refreshCalls)
	}

	// Pass 2: open fulfillment checkout -> verify paid order again -> confirm.
	h.makeDue(gift.ID)
	if claimed, err = h.client.ProcessCreditGift(context.Background()); err != nil || !claimed {
		t.Fatalf("pass 2 claimed=%v err=%v", claimed, err)
	}
	if !confirmCalled || h.provider.confirmSecret != "secret_fulfill" {
		t.Fatalf("confirm not performed: called=%v secret=%q", confirmCalled, h.provider.confirmSecret)
	}
	if h.chat.calls != 0 || h.refreshCalls != 0 {
		t.Fatalf("side effects before native grant: chat=%d refresh=%d", h.chat.calls, h.refreshCalls)
	}

	// Pass 3: succeeded checkout -> order + confirmed permanent grant ->
	// refresh real recipient credits -> delivered. No chat yet.
	h.makeDue(gift.ID)
	if claimed, err = h.client.ProcessCreditGift(context.Background()); err != nil || !claimed {
		t.Fatalf("pass 3 claimed=%v err=%v", claimed, err)
	}
	stored = h.store.gifts[gift.ID]
	if stored.Status != GiftStatusDelivered || stored.GrantID != "grant_1" || stored.DeliveredAt == nil ||
		stored.FulfillmentOrderID != "order_fulfill" || stored.LastError != "" {
		t.Fatalf("delivered state = %+v", stored)
	}
	if h.refreshCalls != 1 || h.chat.calls != 0 {
		t.Fatalf("after grant refresh=%d chat=%d", h.refreshCalls, h.chat.calls)
	}

	// Pass 4: announced once in offline recipient chat using Spanish grouping.
	h.chat.result = chatResult{Error: false, Type: "success", MessageID: "msg-😀"}
	h.makeDue(gift.ID)
	if claimed, err = h.client.ProcessCreditGift(context.Background()); err != nil || !claimed {
		t.Fatalf("pass 4 claimed=%v err=%v", claimed, err)
	}
	stored = h.store.gifts[gift.ID]
	if stored.Status != GiftStatusDelivered || stored.AnnouncedAt == nil || stored.AnnouncementAttempts != 1 ||
		stored.AnnouncementMessageID != "msg-😀" {
		t.Fatalf("announced state = %+v", stored)
	}
	if h.chat.calls != 1 || h.chat.channel != "422" ||
		!strings.Contains(h.chat.message, "@giftbuyer regaló 40.000 créditos permanentes de IA a @giftrecipient") {
		t.Fatalf("chat calls=%d channel=%q message=%q", h.chat.calls, h.chat.channel, h.chat.message)
	}
	if h.refreshCalls != 1 {
		t.Fatalf("grant was refreshed again: %d", h.refreshCalls)
	}

	// Pass 5: delivered + announced is no longer claimable; no duplicate chat.
	h.makeDue(gift.ID)
	if claimed, err = h.client.ProcessCreditGift(context.Background()); err != nil || claimed {
		t.Fatalf("already announced gift claimed=%v err=%v", claimed, err)
	}
	if h.chat.calls != 1 {
		t.Fatalf("duplicate chat calls = %d", h.chat.calls)
	}
}

func TestProcessCreditGiftFailureBackoffAndNeedsSupport(t *testing.T) {
	h := newGiftHarness(t)
	gift := h.newPaidGift(GiftStatusPaymentReceived)
	h.provider.getOrder = func(context.Context, string) (GiftOrder, error) {
		return h.purchaseOrderFor(gift), nil
	}
	createCalls := 0
	h.provider.createCheckout = func(context.Context, string, map[string]any) (GiftCheckout, error) {
		createCalls++
		return GiftCheckout{}, &GiftProviderError{Status: 503}
	}
	h.provider.listCheckouts = func(context.Context, string, string, int) (GiftCheckoutPage, error) {
		return GiftCheckoutPage{Items: nil, Pagination: GiftPagination{MaxPage: testFloatPtr(1)}}, nil
	}
	// Pass 1: provider fails after fulfillmentCreateStartedAt was persisted.
	if claimed, err := h.client.ProcessCreditGift(context.Background()); err != nil || !claimed {
		t.Fatalf("pass 1 claimed=%v err=%v", claimed, err)
	}
	stored := h.store.gifts[gift.ID]
	if stored.Attempts != 1 || stored.LastError != "Gift provider request failed (503)" ||
		stored.Status != GiftStatusDelivering || stored.FulfillmentCreateStartedAt == nil ||
		!stored.NextAttemptAt.Equal(h.clock.Now().Add(15*time.Second)) {
		t.Fatalf("after first failure = %+v", stored)
	}
	// Subsequent passes recover the uncertain checkout without another POST.
	wantAttempts := []int64{2, 3, 4, 5}
	wantDelays := []time.Duration{30 * time.Second, 60 * time.Second, 120 * time.Second, 240 * time.Second}
	for i := range wantAttempts {
		h.makeDue(gift.ID)
		if claimed, err := h.client.ProcessCreditGift(context.Background()); err != nil || !claimed {
			t.Fatalf("retry %d claimed=%v err=%v", i+2, claimed, err)
		}
		stored = h.store.gifts[gift.ID]
		if stored.Attempts != wantAttempts[i] {
			t.Fatalf("retry %d attempts = %d, want %d", i+2, stored.Attempts, wantAttempts[i])
		}
		if stored.LastError != "Gift fulfillment checkout creation is uncertain; reconciliation required" {
			t.Fatalf("retry %d lastError = %q", i+2, stored.LastError)
		}
		if !stored.NextAttemptAt.Equal(h.clock.Now().Add(wantDelays[i])) {
			t.Fatalf("retry %d next = %s, want +%s", i+2, stored.NextAttemptAt, wantDelays[i])
		}
	}
	if stored.Status != GiftStatusNeedsSupport {
		t.Fatalf("status after 5 paid failures = %s, want needs_support", stored.Status)
	}
	if createCalls != 1 {
		t.Fatalf("create calls = %d, want exactly one attempted create", createCalls)
	}
}

func TestProcessCreditGiftUnpaidProviderErrorsNeverNeedSupport(t *testing.T) {
	h := newGiftHarness(t)
	gift := h.newUnpaidGift(time.Minute)
	h.provider.listOrders = func(context.Context, string) (GiftOrderPage, error) {
		return GiftOrderPage{}, &GiftProviderError{Status: 503}
	}
	for i := 0; i < 8; i++ {
		h.makeDue(gift.ID)
		if claimed, err := h.client.ProcessCreditGift(context.Background()); err != nil || !claimed {
			t.Fatalf("pass %d claimed=%v err=%v", i+1, claimed, err)
		}
	}
	stored := h.store.gifts[gift.ID]
	if stored.Status != GiftStatusAwaitingPayment || stored.Attempts != 8 ||
		stored.LastError != "Gift provider request failed (503)" {
		t.Fatalf("unpaid provider errors = %+v", stored)
	}
	if !stored.NextAttemptAt.Equal(h.clock.Now().Add(30 * time.Minute)) {
		t.Fatalf("capped backoff next = %s, want +30m", stored.NextAttemptAt)
	}
}

func TestProcessCreditGiftChatFailureStopsAfterFiveAndHeldStopsImmediately(t *testing.T) {
	h := newGiftHarness(t)
	gift := h.newPaidGift(GiftStatusDelivered)
	now := h.clock.Now()
	gift.DeliveredAt = &now
	h.chat.result = chatResult{Error: true, Type: "error", Message: "rejected"}
	for i := 0; i < 5; i++ {
		h.makeDue(gift.ID)
		if claimed, err := h.client.ProcessCreditGift(context.Background()); err != nil || !claimed {
			t.Fatalf("chat pass %d claimed=%v err=%v", i+1, claimed, err)
		}
		stored := h.store.gifts[gift.ID]
		if stored.AnnouncementAttempts != int64(i+1) || stored.Attempts != int64(i+1) ||
			stored.LastError != "Gift chat announcement failed" || stored.Status != GiftStatusDelivered {
			t.Fatalf("chat pass %d state = %+v", i+1, stored)
		}
	}
	stored := h.store.gifts[gift.ID]
	if stored.AnnouncementStoppedAt == nil || h.chat.calls != 5 {
		t.Fatalf("expected stopped after 5 chat failures: stopped=%v calls=%d", stored.AnnouncementStoppedAt, h.chat.calls)
	}
	h.makeDue(gift.ID)
	if claimed, err := h.client.ProcessCreditGift(context.Background()); err != nil || claimed {
		t.Fatalf("stopped announcement claimed=%v err=%v", claimed, err)
	}

	held := h.newPaidGift(GiftStatusDelivered)
	held.ID = strings.Repeat("d", 64)
	held.DeliveredAt = &now
	h.addGift(held)
	h.chat.calls = 0
	h.chat.result = chatResult{Error: true, Type: "held_for_moderation", Message: "held"}
	h.makeDue(held.ID)
	if claimed, err := h.client.ProcessCreditGift(context.Background()); err != nil || !claimed {
		t.Fatalf("held pass claimed=%v err=%v", claimed, err)
	}
	heldStored := h.store.gifts[held.ID]
	if heldStored.AnnouncementStoppedAt == nil || heldStored.LastError != "Gift announcement held for moderation" ||
		heldStored.Attempts != 0 || h.chat.calls != 1 {
		t.Fatalf("held state = %+v chat=%d", heldStored, h.chat.calls)
	}
	h.makeDue(held.ID)
	if claimed, err := h.client.ProcessCreditGift(context.Background()); err != nil || claimed {
		t.Fatalf("held gift claimed again=%v err=%v", claimed, err)
	}
}

func TestProcessCreditGiftLeaseLostReturnsErrorAfterFinally(t *testing.T) {
	h := newGiftHarness(t)
	gift := h.newPaidGift(GiftStatusDelivered)
	now := h.clock.Now()
	gift.DeliveredAt = &now
	h.store.rejectFence = true
	claimed, err := h.client.ProcessCreditGift(context.Background())
	if err == nil || err.Error() != "Gift processing lease lost" || !claimed {
		t.Fatalf("lease lost claimed=%v err=%v", claimed, err)
	}
	if h.store.releaseCalls != 1 {
		t.Fatalf("release calls = %d, want 1", h.store.releaseCalls)
	}
	if h.chat.calls != 0 {
		t.Fatalf("chat called after lost lease: %d", h.chat.calls)
	}
}

func TestAcceptCreditGiftPaidOrderRecordsPaymentAndRevivesExpired(t *testing.T) {
	h := newGiftHarness(t)
	gift := h.newUnpaidGift(time.Hour)
	gift.Status = GiftStatusExpired
	expiredAt := h.clock.Now().Add(-time.Minute)
	gift.ExpiredAt = &expiredAt
	h.provider.getOrder = func(_ context.Context, id string) (GiftOrder, error) {
		if id != "order_paid" {
			t.Fatalf("order id = %q", id)
		}
		order := h.purchaseOrderFor(gift)
		order.ID = id
		return order, nil
	}
	h.provider.getCheckout = func(_ context.Context, id string) (GiftCheckout, error) {
		if id != gift.CheckoutID {
			t.Fatalf("checkout id = %q", id)
		}
		return h.purchaseCheckoutFor(gift), nil
	}
	if err := h.client.AcceptCreditGiftPaidOrder(context.Background(), "order_paid"); err != nil {
		t.Fatalf("AcceptCreditGiftPaidOrder error: %v", err)
	}
	stored := h.store.gifts[gift.ID]
	if stored.Status != GiftStatusPaymentReceived || stored.PaidOrderID != "order_paid" ||
		stored.PaidAt == nil || stored.BuyerCustomerID != testBuyerCustomer || h.store.acceptCalls != 1 {
		t.Fatalf("accepted payment state = %+v", stored)
	}
	if !stored.PaidAt.Equal(h.clock.Now()) || !stored.NextAttemptAt.Equal(h.clock.Now()) {
		t.Fatalf("paidAt/nextAttemptAt = %v/%v", stored.PaidAt, stored.NextAttemptAt)
	}
}

func TestProcessCreditGiftUnpaidPollingBoundaryAtThirtyMinutes(t *testing.T) {
	h := newGiftHarness(t)
	gift := h.newUnpaidGift(30 * time.Minute)
	h.provider.listOrders = func(context.Context, string) (GiftOrderPage, error) {
		return GiftOrderPage{Pagination: GiftPagination{MaxPage: testFloatPtr(1)}}, nil
	}
	h.provider.getCheckout = func(context.Context, string) (GiftCheckout, error) {
		return h.purchaseCheckoutFor(gift), nil
	}
	claimed, err := h.client.ProcessCreditGift(context.Background())
	if err != nil || !claimed {
		t.Fatalf("claimed=%v err=%v", claimed, err)
	}
	if got := h.store.gifts[gift.ID].NextAttemptAt; !got.Equal(h.clock.Now().Add(5 * time.Minute)) {
		t.Fatalf("age exactly 30m next = %s, want +5m", got)
	}
}

func TestProcessCreditGiftPaidDuringPollReleasesForImmediateDelivery(t *testing.T) {
	h := newGiftHarness(t)
	gift := h.newUnpaidGift(time.Minute)
	h.provider.listOrders = func(context.Context, string) (GiftOrderPage, error) {
		return GiftOrderPage{Pagination: GiftPagination{MaxPage: testFloatPtr(1)}}, nil
	}
	h.provider.getCheckout = func(context.Context, string) (GiftCheckout, error) {
		paidAt := h.clock.Now()
		h.store.gifts[gift.ID].PaidAt = &paidAt
		return h.purchaseCheckoutFor(gift), nil
	}
	claimed, err := h.client.ProcessCreditGift(context.Background())
	if err != nil || !claimed {
		t.Fatalf("claimed=%v err=%v", claimed, err)
	}
	stored := h.store.gifts[gift.ID]
	if stored.PaidAt == nil {
		t.Fatalf("webhook paidAt lost: %+v", stored)
	}
	if !stored.NextAttemptAt.Equal(h.clock.Now().Add(time.Second)) {
		t.Fatalf("next after concurrent payment = %s, want +1s", stored.NextAttemptAt)
	}
}

func TestProcessCreditGiftRecoversReservedPurchaseCheckout(t *testing.T) {
	h := newGiftHarness(t)
	gift := h.newUnpaidGift(10 * time.Minute)
	gift.CheckoutID = ""
	gift.CheckoutURL = ""
	started := h.clock.Now().Add(-9 * time.Minute)
	gift.PurchaseCreateStartedAt = &started
	h.makeDue(gift.ID)
	recovered := h.purchaseCheckoutFor(gift)
	recovered.ID = "co_recovered"
	recovered.URL = "https://polar.sh/checkout/co_recovered"
	h.provider.listCheckouts = func(_ context.Context, productID, userID string, page int) (GiftCheckoutPage, error) {
		if productID != gift.ProductID || userID != h.buyer.ID.Hex() || page != 1 {
			t.Fatalf("recovery query product=%q user=%q page=%d", productID, userID, page)
		}
		return GiftCheckoutPage{Items: []GiftCheckout{recovered}, Pagination: GiftPagination{MaxPage: testFloatPtr(1)}}, nil
	}
	h.provider.listOrders = func(_ context.Context, checkoutID string) (GiftOrderPage, error) {
		if checkoutID != "co_recovered" {
			t.Fatalf("order lookup checkout = %q", checkoutID)
		}
		return GiftOrderPage{Pagination: GiftPagination{MaxPage: testFloatPtr(1)}}, nil
	}
	h.provider.getCheckout = func(_ context.Context, id string) (GiftCheckout, error) {
		if id != "co_recovered" {
			t.Fatalf("checkout lookup id = %q", id)
		}
		return recovered, nil
	}
	claimed, err := h.client.ProcessCreditGift(context.Background())
	if err != nil || !claimed {
		t.Fatalf("claimed=%v err=%v", claimed, err)
	}
	stored := h.store.gifts[gift.ID]
	if stored.CheckoutID != "co_recovered" || stored.BuyerCustomerID != testBuyerCustomer ||
		stored.Status != GiftStatusAwaitingPayment || !stored.NextAttemptAt.Equal(h.clock.Now().Add(30*time.Second)) {
		t.Fatalf("recovered reservation state = %+v", stored)
	}
}

func TestProcessCreditGiftRecoversUncertainFulfillmentCheckout(t *testing.T) {
	h := newGiftHarness(t)
	gift := h.newPaidGift(GiftStatusDelivering)
	started := h.clock.Now().Add(-time.Minute)
	gift.FulfillmentCreateStartedAt = &started
	recovered := GiftCheckout{
		ID:                 "co_fulfill_recovered",
		URL:                "https://polar.sh/checkout/co_fulfill_recovered",
		ClientSecret:       "secret_fulfill",
		Status:             "succeeded",
		ProductID:          testStringPtr(gift.FulfillmentProductID),
		CustomerID:         testStringPtr(testRecipientCustomer),
		CustomerExternalID: testStringPtr(h.recipient.ID.Hex()),
		Amount:             testFloatPtr(0),
		DiscountAmount:     testFloatPtr(0),
		TotalAmount:        testFloatPtr(0),
		Currency:           "usd",
		Metadata: map[string]any{
			"source":          GiftSourceFulfillment,
			"gift_id":         gift.ID,
			"parent_order_id": gift.PaidOrderID,
		},
	}
	h.provider.listCheckouts = func(_ context.Context, productID, userID string, page int) (GiftCheckoutPage, error) {
		if productID != gift.FulfillmentProductID || userID != h.recipient.ID.Hex() || page != 1 {
			t.Fatalf("fulfillment recovery product=%q user=%q page=%d", productID, userID, page)
		}
		return GiftCheckoutPage{Items: []GiftCheckout{recovered}, Pagination: GiftPagination{MaxPage: testFloatPtr(1)}}, nil
	}
	claimed, err := h.client.ProcessCreditGift(context.Background())
	if err != nil || !claimed {
		t.Fatalf("claimed=%v err=%v", claimed, err)
	}
	stored := h.store.gifts[gift.ID]
	if stored.Status != GiftStatusDelivering || stored.FulfillmentCheckoutID != "co_fulfill_recovered" ||
		stored.RecipientCustomerID != testRecipientCustomer || stored.LastError != "" ||
		!stored.NextAttemptAt.Equal(h.clock.Now().Add(5*time.Second)) {
		t.Fatalf("recovered fulfillment state = %+v", stored)
	}
	for _, call := range h.provider.calls {
		if strings.HasPrefix(call, "create:") {
			t.Fatalf("uncertain fulfillment checkout was recreated: %v", h.provider.calls)
		}
	}
}
