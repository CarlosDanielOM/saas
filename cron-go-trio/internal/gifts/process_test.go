package gifts

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"dimacron/internal/billing"
	"dimacron/internal/polar"
	"go.mongodb.org/mongo-driver/v2/bson"
)

const (
	giftID     = "0f3c5e7a9b1d2f4a6c8e0b2d4f6a8c0e1f3a5c7e9b1d3f5a7c9e1b3d5f7a9c0e"
	buyerCust  = "11111111-1111-4111-8111-111111111111"
	recipCust  = "22222222-2222-4222-9222-222222222222"
	product    = "6e0c530d-affc-44be-a51b-e11453ef1fa7"
	fulfilment = "f14a61f4-a572-4c05-bf4e-1b013d0dc77a"
	benefitID  = "ben-1"
)

type world struct {
	t         *testing.T
	now       time.Time
	store     *fakeStore
	provider  *fakeProvider
	proc      *Processor
	chat      []string
	chatReply ChatResult
	refreshed int
	log       *logs
	buyer     *polar.User
	recipient *polar.User
}

func newWorld(t *testing.T, g *Gift) *world {
	w := &world{t: t, now: time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC), provider: newProvider(), log: &logs{}}
	w.store = newStore(func() time.Time { return w.now }, g)
	w.buyer = userDoc(t, bson.M{"_id": g.BuyerID, "polar_sh_customer_id": buyerCust, "email": "comprador@example.com", "name": "Zoë",
		"accounts": bson.A{bson.M{"type": "twitch", "id": "100", "name": "Zoë_Buyer"}}})
	w.recipient = userDoc(t, bson.M{"_id": g.RecipientID, "polar_sh_customer_id": recipCust, "email": "ñandú@example.com", "name": nil, "language": "es",
		"accounts": bson.A{bson.M{"type": "twitch", "id": "200", "name": "Recipiente"}}})
	w.store.users[g.BuyerID], w.store.users[g.RecipientID] = w.buyer, w.recipient
	w.proc = &Processor{Store: w.store, Provider: w.provider, Now: func() time.Time { return w.now }, Token: NewUUID, Log: w.log,
		SendChat: func(_ context.Context, channel, message string) ChatResult {
			w.chat = append(w.chat, channel+"|"+message)
			return w.chatReply
		},
		Refresh: func(context.Context, *Gift) error { w.refreshed++; return nil }}
	return w
}

func baseGift(now time.Time) *Gift {
	return &Gift{ID: giftID, BuyerID: bson.NewObjectID(), RecipientID: bson.NewObjectID(), BuyerLogin: "zoë_buyer", RecipientLogin: "recipiente",
		RecipientName: "Recipiente", RecipientChannelID: "200", ProductID: product, FulfillmentProductID: fulfilment, BenefitID: benefitID,
		Credits: 40000, PriceAmount: 499, PriceCurrency: "usd", Status: StatusAwaitingPayment,
		NextAttemptAt: now, CreatedAt: now.Add(-time.Minute)}
}

func paidGift(now time.Time) *Gift {
	g := baseGift(now)
	g.CheckoutID, g.BuyerCustomerID, g.PaidOrderID, g.PaidAt, g.Status = "chk1", buyerCust, "ord1", now.Add(-time.Minute), StatusPaymentReceived
	return g
}

func (w *world) gift() *Gift { return w.store.gifts[giftID] }

func (w *world) process() Result {
	w.t.Helper()
	r, err := w.proc.ProcessOne(context.Background())
	if err != nil {
		w.t.Fatalf("ProcessOne: %v", err)
	}
	return r
}

func (w *world) purchaseCheckout(status string) map[string]any {
	return map[string]any{"id": "chk1", "url": "https://polar.test/c", "client_secret": "s", "status": status, "product_id": product,
		"customer_id": buyerCust, "customer_external_id": w.gift().BuyerID.Hex(), "amount": 499, "discount_amount": 0, "total_amount": 499,
		"currency": "usd", "expires_at": "2026-06-02T11:00:00Z", "metadata": map[string]any{"source": PurchaseSource, "gift_id": giftID}}
}

func (w *world) purchaseOrder() map[string]any {
	return map[string]any{"id": "ord1", "paid": true, "status": "paid", "product_id": product, "checkout_id": "chk1", "subscription_id": nil,
		"customer_id": buyerCust, "customer": map[string]any{"id": buyerCust, "external_id": w.gift().BuyerID.Hex()},
		"net_amount": 499, "total_amount": 499, "discount_amount": 0, "refunded_amount": 0, "currency": "usd",
		"metadata": map[string]any{"source": PurchaseSource, "gift_id": giftID}}
}

func (w *world) fulfillmentCheckout(status string) map[string]any {
	return map[string]any{"id": "fchk", "url": "u", "client_secret": "sec/ret é", "status": status, "product_id": fulfilment,
		"customer_id": recipCust, "customer_external_id": w.gift().RecipientID.Hex(), "amount": 0, "discount_amount": 0, "total_amount": 0,
		"currency": "usd", "metadata": map[string]any{"source": FulfillmentSource, "gift_id": giftID, "parent_order_id": "ord1"}}
}

func (w *world) fulfillmentOrder() map[string]any {
	return map[string]any{"id": "ford", "paid": true, "status": "paid", "product_id": fulfilment, "checkout_id": "fchk", "subscription_id": nil,
		"customer_id": recipCust, "customer": map[string]any{"id": recipCust, "external_id": w.gift().RecipientID.Hex()},
		"total_amount": 0, "discount_amount": 0, "refunded_amount": 0, "currency": "usd",
		"metadata": map[string]any{"source": FulfillmentSource, "gift_id": giftID, "parent_order_id": "ord1"}}
}

func (w *world) products() {
	w.provider.set("GET /v1/products/"+product, map[string]any{"id": product, "name": "  Regalo 🎁 ", "is_archived": false, "is_recurring": false,
		"visibility": "public", "benefits": []any{}, "prices": []any{
			map[string]any{"type": "one_time", "amount_type": "fixed", "price_amount": 499, "price_currency": "USD", "is_archived": false},
			map[string]any{"type": "one_time", "amount_type": "fixed", "price_amount": 999, "price_currency": "usd", "is_archived": true}}})
	w.provider.set("GET /v1/products/"+fulfilment, map[string]any{"id": fulfilment, "visibility": "private", "prices": []any{
		map[string]any{"type": "one_time", "amount_type": "fixed", "price_amount": 0, "price_currency": "usd"}},
		"benefits": []any{map[string]any{"id": benefitID, "type": "meter_credit", "properties": map[string]any{"meter_id": billing.MeterID, "units": 40000, "rollover": true}}}})
}

func checkoutSearch(productID, userHex string) string {
	return "GET /v1/checkouts/?product_id=" + productID + "&external_customer_id=" + userHex + "&limit=100&page=1&sorting=-created_at"
}

func TestUnpaidReservationWithoutCheckoutWaitsThenExpires(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	w := newWorld(t, baseGift(now))
	if r := w.process(); !r.Processed || r.Failed {
		t.Fatalf("result = %+v", r)
	}
	if g := w.gift(); !g.NextAttemptAt.Equal(w.now.Add(time.Minute)) || g.LeaseToken != "" || len(w.provider.calls) != 0 {
		t.Fatalf("gift = %+v calls %v", g, w.provider.calls)
	}
	w.now = w.now.Add(49 * time.Hour)
	w.process()
	if g := w.gift(); g.Status != StatusExpired || g.ExpiredAt.IsZero() {
		t.Fatalf("not expired: %+v", g)
	}
	if r := w.process(); r.Processed {
		t.Fatal("expired gift claimed again")
	}
}

func TestRecoveredCheckoutPaidInOnePass(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	g := baseGift(now)
	g.PurchaseCreateStartedAt = now.Add(-30 * time.Second)
	w := newWorld(t, g)
	w.provider.set(checkoutSearch(product, g.BuyerID.Hex()), map[string]any{"items": []any{w.purchaseCheckout("confirmed")}, "pagination": map[string]any{"max_page": 1}})
	w.provider.set("GET /v1/orders/?checkout_id=chk1&limit=2", map[string]any{"items": []any{w.purchaseOrder()}})
	w.provider.set("GET /v1/checkouts/chk1", w.purchaseCheckout("succeeded"))
	w.process()
	got := w.gift()
	if got.CheckoutID != "chk1" || got.PaidOrderID != "ord1" || got.Status != StatusPaymentReceived || got.PaidAt.IsZero() || got.BuyerCustomerID != buyerCust {
		t.Fatalf("gift = %+v", got)
	}
	if !got.NextAttemptAt.Equal(w.now.Add(5 * time.Second)) {
		t.Fatalf("next = %v", got.NextAttemptAt)
	}
	if len(w.provider.called("POST")) != 0 {
		t.Fatal("recovery must never create a checkout")
	}
}

func TestUnpaidCheckoutPollingAndExpiry(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	g := baseGift(now)
	g.CheckoutID = "chk1"
	w := newWorld(t, g)
	w.provider.set("GET /v1/orders/?checkout_id=chk1&limit=2", map[string]any{"items": []any{}})
	w.provider.set("GET /v1/checkouts/chk1", w.purchaseCheckout("open"))
	w.process()
	if !w.gift().NextAttemptAt.Equal(w.now.Add(30 * time.Second)) {
		t.Fatal("young unpaid gift must poll every 30 s")
	}
	w.now = w.now.Add(time.Hour)
	w.process()
	if !w.gift().NextAttemptAt.Equal(w.now.Add(5 * time.Minute)) {
		t.Fatal("older unpaid gift must poll every 5 minutes")
	}
	w.now = time.Date(2026, 6, 2, 12, 0, 1, 0, time.UTC) // an hour past expires_at
	w.process()
	if w.gift().Status != StatusExpired {
		t.Fatalf("open checkout past expiry not closed: %+v", w.gift())
	}
}

func TestPaymentRecordedDuringPassIsDeliveredPromptly(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	g := baseGift(now)
	g.CheckoutID = "chk1"
	w := newWorld(t, g)
	w.provider.set("GET /v1/orders/?checkout_id=chk1&limit=2", map[string]any{"items": []any{}})
	w.provider.set("GET /v1/checkouts/chk1", w.purchaseCheckout("open"))
	w.provider.hooks["GET /v1/checkouts/chk1"] = func() {
		_ = w.store.RecordPayment(context.Background(), giftID, set("paidAt", w.now, "status", StatusPaymentReceived))
	}
	w.process()
	if !w.gift().NextAttemptAt.Equal(w.now.Add(time.Second)) || w.gift().Status != StatusPaymentReceived {
		t.Fatalf("webhook payment delayed: %+v", w.gift())
	}
}

func TestFulfillmentCreateIsReservedAndExact(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	w := newWorld(t, paidGift(now))
	w.products()
	w.provider.set("GET /v1/orders/ord1", w.purchaseOrder())
	w.provider.set("GET /v1/customers/"+recipCust, map[string]any{"id": recipCust, "external_id": w.gift().RecipientID.Hex(), "deleted_at": nil})
	w.provider.set("POST /v1/checkouts/", w.fulfillmentCheckout("open"))
	w.process()
	g := w.gift()
	if g.Status != StatusDelivering || g.FulfillmentCheckoutID != "fchk" || g.RecipientCustomerID != recipCust || g.FulfillmentCreateStartedAt.IsZero() {
		t.Fatalf("gift = %+v", g)
	}
	posts := w.provider.called("POST /v1/checkouts/")
	want := `{"products":["` + fulfilment + `"],"customer_id":"` + recipCust + `","external_customer_id":"` + g.RecipientID.Hex() +
		`","customer_email":"ñandú@example.com","customer_name":null,"allow_discount_codes":false,"metadata":{"source":"dimabot_gift_fulfillment","gift_id":"` +
		giftID + `","parent_order_id":"ord1","credits":40000,"rollover":true}}`
	if len(posts) != 1 || posts[0].Key != "gift-fulfillment:"+giftID || posts[0].Body != want {
		t.Fatalf("posts = %+v\nwant %s", posts, want)
	}
}

func TestFulfillment503ReservesThenRecoversWithoutAnotherPost(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 123000000, time.UTC)
	// Match a paid Mongo receipt, including integer pack fields and an absent
	// fulfillment reservation. A failed create must persist that reservation.
	raw, err := bson.Marshal(bson.M{
		"_id": giftID, "buyerId": bson.NewObjectID(), "recipientId": bson.NewObjectID(), "recipientChannelId": "200",
		"productId": product, "fulfillmentProductId": fulfilment, "benefitId": benefitID,
		"priceAmount": int32(499), "credits": int32(40000), "priceCurrency": "usd", "attempts": int32(0),
		"checkoutId": "chk1", "buyerCustomerId": buyerCust, "paidOrderId": "ord1", "paidAt": now.Add(-time.Minute),
		"status": StatusPaymentReceived, "nextAttemptAt": now,
	})
	if err != nil {
		t.Fatal(err)
	}
	var g Gift
	if err := bson.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	w := newWorld(t, &g)
	w.now = now // The BSON due time includes milliseconds.
	w.products()
	w.provider.set("GET /v1/orders/ord1", w.purchaseOrder())
	w.provider.set("GET /v1/customers/"+recipCust, map[string]any{"id": recipCust, "external_id": g.RecipientID.Hex()})
	w.provider.errs["POST /v1/checkouts/"] = &ProviderError{Status: 503}
	if r := w.process(); !r.Processed || !r.Failed {
		t.Fatalf("create result = %+v, clock = %v, next attempt = %v, last error = %q", r, w.now, g.NextAttemptAt, g.LastError)
	}
	if g.Attempts != 1 || g.LastError != "Gift provider request failed (503)" {
		t.Fatalf("create attempts = %d, last error = %q", g.Attempts, g.LastError)
	}
	if g.Status != StatusDelivering || !g.FulfillmentCreateStartedAt.Equal(now) || g.FulfillmentCheckoutID != "" {
		t.Fatalf("create status = %q, reservation = %v, checkout = %q", g.Status, g.FulfillmentCreateStartedAt, g.FulfillmentCheckoutID)
	}
	if g.LeaseToken != "" || !g.LeaseUntil.IsZero() || !g.NextAttemptAt.Equal(now.Add(15*time.Second)) {
		t.Fatalf("create lease held = %t, lease until = %v, next attempt = %v", g.LeaseToken != "", g.LeaseUntil, g.NextAttemptAt)
	}
	calls := len(w.provider.calls)
	w.now = g.NextAttemptAt.Add(-time.Millisecond)
	if r := w.process(); r.Processed || r.Failed || len(w.provider.calls) != calls {
		t.Fatalf("early retry result = %+v, additional provider calls = %d", r, len(w.provider.calls)-calls)
	}
	w.now = now.Add(15 * time.Second)
	search := checkoutSearch(fulfilment, g.RecipientID.Hex())
	w.provider.set(search, map[string]any{
		"items": []any{w.fulfillmentCheckout("open")}, "pagination": map[string]any{"max_page": 1},
	})
	if r := w.process(); !r.Processed || r.Failed {
		t.Fatalf("recovery result = %+v, last error = %q", r, g.LastError)
	}
	if g.FulfillmentCheckoutID != "fchk" || g.RecipientCustomerID != recipCust || g.Status != StatusDelivering {
		t.Fatalf("recovered checkout = %q, recipient = %q, status = %q", g.FulfillmentCheckoutID, g.RecipientCustomerID, g.Status)
	}
	if g.LastError != "" || g.Attempts != 1 || !g.FulfillmentCreateStartedAt.Equal(now) {
		t.Fatalf("recovery last error = %q, attempts = %d, reservation = %v", g.LastError, g.Attempts, g.FulfillmentCreateStartedAt)
	}
	if g.LeaseToken != "" || !g.LeaseUntil.IsZero() || !g.NextAttemptAt.Equal(w.now.Add(5*time.Second)) {
		t.Fatalf("recovery lease held = %t, lease until = %v, next attempt = %v", g.LeaseToken != "", g.LeaseUntil, g.NextAttemptAt)
	}
	if n := len(w.provider.called(search)); n != 1 {
		t.Fatalf("checkout searches = %d, want 1", n)
	}
	if posts := w.provider.called("POST"); len(posts) != 1 || posts[0].Key != "gift-fulfillment:"+giftID {
		t.Fatalf("expected one POST with the gift idempotency key, got %d POSTs", len(posts))
	}
	if g.GrantID != "" || !g.DeliveredAt.IsZero() || w.refreshed != 0 || len(w.chat) != 0 {
		t.Fatalf("premature grant = %q, delivery = %v, refreshes = %d, messages = %d", g.GrantID, g.DeliveredAt, w.refreshed, len(w.chat))
	}
}

func TestUncertainFulfillmentNeverRecreatesAndEscalates(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	g := paidGift(now)
	g.FulfillmentCreateStartedAt, g.Status, g.Attempts = now.Add(-time.Minute), StatusDelivering, 3
	w := newWorld(t, g)
	w.products()
	w.provider.set(checkoutSearch(fulfilment, g.RecipientID.Hex()), map[string]any{"items": []any{}, "pagination": map[string]any{"max_page": 1}})
	r := w.process()
	if !r.Failed || w.gift().Attempts != 4 || w.gift().LastError != "Gift fulfillment checkout creation is uncertain; reconciliation required" {
		t.Fatalf("first failure = %+v %+v", r, w.gift())
	}
	if !w.gift().NextAttemptAt.Equal(w.now.Add(RetryDelay(4))) || RetryDelay(4) != 2*time.Minute || RetryDelay(20) != 30*time.Minute {
		t.Fatal("backoff wrong")
	}
	w.now = w.gift().NextAttemptAt
	w.process()
	if w.gift().Status != StatusNeedsSupport || len(w.provider.called("POST")) != 0 {
		t.Fatalf("paid gift not escalated: %+v", w.gift())
	}
	if !strings.Contains(strings.Join(w.log.lines, "\n"), `"stage":"delivering"`) {
		t.Fatal("stage not logged")
	}
}

func TestUnpaidProviderFailuresNeverNeedSupport(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	g := baseGift(now)
	g.CheckoutID, g.Attempts = "chk1", 9
	w := newWorld(t, g)
	w.provider.errs["GET /v1/orders/?checkout_id=chk1&limit=2"] = &ProviderError{Status: 500}
	w.process()
	if w.gift().Status != StatusAwaitingPayment || w.gift().LastError != "Gift provider request failed (500)" {
		t.Fatalf("gift = %+v", w.gift())
	}
}

func TestConfirmAndDeliver(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	g := paidGift(now)
	g.FulfillmentCheckoutID, g.RecipientCustomerID, g.Status, g.FulfillmentCreateStartedAt = "fchk", recipCust, StatusDelivering, now
	w := newWorld(t, g)
	w.provider.set("GET /v1/checkouts/fchk", w.fulfillmentCheckout("open"))
	w.provider.set("GET /v1/orders/ord1", w.purchaseOrder())
	w.provider.set("POST /v1/checkouts/client/sec%2Fret%20%C3%A9/confirm", map[string]any{"id": "fchk"})
	w.process()
	confirm := w.provider.called("POST /v1/checkouts/client/")
	if len(confirm) != 1 || confirm[0].Body != "{}" || confirm[0].Key != "" {
		t.Fatalf("confirm = %+v", confirm)
	}
	// Next pass: order paid but grant not yet granted, then granted.
	w.now = w.gift().NextAttemptAt
	w.provider.set("GET /v1/checkouts/fchk", w.fulfillmentCheckout("succeeded"))
	w.provider.set("GET /v1/orders/?checkout_id=fchk&limit=2", map[string]any{"items": []any{w.fulfillmentOrder()}})
	grants := "GET /v1/benefit-grants/?customer_id=" + recipCust + "&limit=100&page=1&sorting=-created_at"
	grant := map[string]any{"id": "gr1", "order_id": "ford", "customer_id": recipCust, "benefit_id": benefitID, "is_granted": false, "is_revoked": false}
	w.provider.set(grants, map[string]any{"items": []any{grant}, "pagination": map[string]any{"max_page": 1}})
	w.process()
	if w.gift().Status != StatusDelivering || w.gift().FulfillmentOrderID != "ford" || w.refreshed != 0 {
		t.Fatalf("delivered before the grant: %+v", w.gift())
	}
	grant["is_granted"], grant["granted_at"] = true, "2026-06-01T12:00:03.123456Z"
	grant["benefit"] = map[string]any{"id": benefitID, "type": "meter_credit", "properties": map[string]any{"meter_id": billing.MeterID, "units": 40000, "rollover": true}}
	w.provider.set(grants, map[string]any{"items": []any{grant}, "pagination": map[string]any{"max_page": 1}})
	w.now = w.gift().NextAttemptAt
	w.process()
	if got := w.gift(); got.Status != StatusDelivered || got.GrantID != "gr1" || got.DeliveredAt.IsZero() || w.refreshed != 1 {
		t.Fatalf("not delivered: %+v", got)
	}
}

func TestAnnouncementOutcomes(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	delivered := func() *Gift {
		g := paidGift(now)
		g.Status, g.DeliveredAt, g.BuyerLogin = StatusDelivered, now, "zoë_bü yer💜"
		return g
	}
	w := newWorld(t, delivered())
	w.chatReply = ChatResult{MessageID: "m1"}
	w.process()
	want := "200|🎁 @zo_byer regaló 40.000 créditos permanentes de IA a @recipiente. ¡Ya están disponibles! ¡Gracias!"
	if len(w.chat) != 1 || w.chat[0] != want || w.gift().AnnouncementMessageID != "m1" || w.gift().AnnouncedAt.IsZero() || w.gift().AnnouncementAttempts != 1 {
		t.Fatalf("chat %q gift %+v", w.chat, w.gift())
	}
	if r := w.process(); r.Processed {
		t.Fatal("announced gift claimed again")
	}
	held := newWorld(t, delivered())
	held.chatReply = ChatResult{Error: true, Type: "held_for_moderation"}
	held.process()
	if g := held.gift(); g.AnnouncementStoppedAt.IsZero() || g.LastError != heldMessage {
		t.Fatalf("held = %+v", g)
	}
	failing := newWorld(t, delivered())
	failing.gift().AnnouncementAttempts = 4
	failing.chatReply = ChatResult{Error: true, Type: "error"}
	if r := failing.process(); !r.Failed || failing.gift().AnnouncementStoppedAt.IsZero() || failing.gift().AnnouncementAttempts != 5 {
		t.Fatalf("fifth failure not stopped: %+v", failing.gift())
	}
}

func TestLeaseLossAbortsWithoutForeignWrites(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	g := baseGift(now)
	g.PurchaseCreateStartedAt = now
	w := newWorld(t, g)
	w.provider.set(checkoutSearch(product, g.BuyerID.Hex()), map[string]any{"items": []any{w.purchaseCheckout("open")}, "pagination": map[string]any{"max_page": 1}})
	w.store.onUpdate = func(g *Gift, _ Patch) { g.LeaseToken = "another-worker" }
	if _, err := w.proc.ProcessOne(context.Background()); err == nil || err.Error() != "Gift processing lease lost" {
		t.Fatalf("err = %v", err)
	}
	if got := w.gift(); got.CheckoutID != "" || got.Attempts != 0 || got.LeaseToken != "another-worker" {
		t.Fatalf("wrote without the lease: %+v", got)
	}
}

func TestConcurrentClaimsProcessOnce(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	w := newWorld(t, baseGift(now))
	var wg sync.WaitGroup
	results := make([]Result, 8)
	for i := range results {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i], _ = w.proc.ProcessOne(context.Background())
		}()
	}
	wg.Wait()
	n := 0
	for _, r := range results {
		if r.Processed {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d workers processed one due gift", n)
	}
}

func TestPaidOrderConsumer(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	g := baseGift(now)
	g.CheckoutID = "chk1"
	w := newWorld(t, g)
	w.provider.set("GET /v1/orders/ord%201", w.purchaseOrder())
	w.provider.set("GET /v1/checkouts/chk1", w.purchaseCheckout("succeeded"))
	ev := event(bson.M{"customerId": buyerCust, "orderId": "ord 1", "paid": true, "status": "paid", "productId": product})
	if err := Handle(context.Background(), w.store, w.provider, now, ev); err != nil {
		t.Fatal(err)
	}
	if got := w.gift(); got.Status != StatusPaymentReceived || !got.PaidAt.Equal(now) || got.PaidOrderID != "ord1" || !got.NextAttemptAt.Equal(now) {
		t.Fatalf("gift = %+v", got)
	}
	// Replay never moves an earlier payment.
	if err := Handle(context.Background(), w.store, w.provider, now.Add(time.Hour), ev); err != nil || !w.gift().PaidAt.Equal(now) {
		t.Fatal("replay overwrote payment")
	}
	calls := len(w.provider.calls)
	ev.Payload["productId"] = billing.ProProductID
	if err := Handle(context.Background(), w.store, w.provider, now, ev); err != nil || len(w.provider.calls) != calls {
		t.Fatal("non-gift order reached the provider")
	}
	ev.Payload["productId"], ev.Payload["paid"] = product, false
	if err := Handle(context.Background(), w.store, w.provider, now, ev); err == nil || err.Error() != "Gift requires a paid order" {
		t.Fatalf("unpaid err = %v", err)
	}
}

func TestPaidOrderConsumerRejectsForeignOrders(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	g := baseGift(now)
	g.CheckoutID = "chk1"
	w := newWorld(t, g)
	order := w.purchaseOrder()
	order["customer"] = map[string]any{"id": buyerCust, "external_id": bson.NewObjectID().Hex()}
	w.provider.set("GET /v1/orders/ord1", order)
	w.provider.set("GET /v1/checkouts/chk1", w.purchaseCheckout("succeeded"))
	if err := AcceptPaidOrder(context.Background(), w.store, w.provider, now, "ord1"); err == nil {
		t.Fatal("order of another external customer accepted")
	}
	if !w.gift().PaidAt.IsZero() {
		t.Fatal("foreign order recorded")
	}
	other := w.purchaseOrder()
	other["metadata"] = map[string]any{"source": "dimabot_credit_pack", "gift_id": giftID}
	w.provider.set("GET /v1/orders/ord1", other)
	if err := AcceptPaidOrder(context.Background(), w.store, w.provider, now, "ord1"); err != nil || !w.gift().PaidAt.IsZero() {
		t.Fatal("non-gift order handled")
	}
}
