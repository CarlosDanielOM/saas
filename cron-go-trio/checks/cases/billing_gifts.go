package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"time"

	"dimacron/checks/lab"
	"go.mongodb.org/mongo-driver/v2/bson"
)

const billingFreeProduct = "f14a61f4-a572-4c05-bf4e-1b013d0dc77a"

func billingGifts(ctx context.Context, s *lab.Suite) error {
	b := billingCase{ctx, s}
	const (
		collection        = "creditgifts"
		paidProduct       = "6e0c530d-affc-44be-a51b-e11453ef1fa7"
		recipientCustomer = "22222222-2222-4222-8222-222222222222"
		cache             = "twitch:222:ai:credits"
	)
	buyer, recipient := bson.NewObjectID(), bson.NewObjectID()
	now := time.Now().UTC().Truncate(time.Millisecond)
	created := now.Add(-49 * time.Hour)
	receiver := billingUser(recipient, "222", recipientCustomer, "free", created)
	receiver["language"] = "es"
	if _, err := s.DB.Collection("users").InsertMany(ctx, []bson.M{billingUser(buyer, "111", billingCustomer, "free", created), receiver}); err != nil {
		return err
	}
	gift := func(id string) bson.M {
		return bson.M{"_id": id, "createdAt": created, "updatedAt": created, "noRefundsAcknowledgedAt": created,
			"buyerId": buyer, "recipientId": recipient, "buyerLogin": "buyer", "recipientLogin": "amiga", "recipientName": "Amiga", "recipientChannelId": "222",
			"productId": paidProduct, "fulfillmentProductId": billingFreeProduct, "benefitId": "benefit", "priceAmount": 100, "priceCurrency": "usd", "credits": 40000,
			"status": "awaiting_payment", "attempts": 0, "announcementAttempts": 0, "nextAttemptAt": created}
	}
	locked := gift("locked")
	locked["leaseToken"] = "other"
	locked["leaseUntil"] = now.Add(time.Hour)
	gifts := s.DB.Collection(collection)
	if _, err := gifts.InsertMany(ctx, []bson.M{locked, gift("abandoned")}); err != nil {
		return err
	}
	if err := s.Once(ctx); err != nil {
		return err
	}
	missing := bson.M{"$exists": false}
	if err := errors.Join(b.index(collection, "nextAttemptAt leaseUntil", false, false), b.index(collection, "checkoutId", false, false),
		b.count(collection, bson.M{"_id": "abandoned", "status": "expired", "expiredAt": bson.M{"$type": "date"}, "leaseToken": missing, "leaseUntil": missing}, 1),
		b.count(collection, bson.M{"_id": "locked", "leaseToken": "other", "status": "awaiting_payment"}, 1)); err != nil {
		return err
	}

	id := billingHash(buyer.Hex() + ":33333333-3333-4333-8333-333333333333")
	purchase := gift(id)
	purchase["checkoutId"] = "purchase"
	purchase["buyerCustomerId"] = billingCustomer
	if _, err := gifts.InsertOne(ctx, purchase); err != nil {
		return err
	}
	if err := s.Redis.MSet(ctx, cache, "stale", "twitch:222:ai:exhaust", "true", "222:ai:exhaust", "true", "app:twitch:token", "lab-app").Err(); err != nil {
		return err
	}
	// A recorded stage failure still fails --once. Require both the failed
	// pass and the exact durable reason before advancing the retry clock.
	stage := func(label string, delay time.Duration, wantError string, fields bson.M, calls ...billingCall) error {
		if err := b.inject(now, wantError != "", calls...); err != nil {
			return fmt.Errorf("%s: %w", label, err)
		}
		fields["_id"] = id
		fields["lastError"] = wantError
		fields["leaseToken"] = missing
		fields["leaseUntil"] = missing
		fields["nextAttemptAt"] = now.Add(delay)
		if err := b.count(collection, fields, 1); err != nil {
			return fmt.Errorf("%s: %w", label, err)
		}
		now = now.Add(delay)
		return nil
	}
	buyMeta := bson.M{"source": "dimabot_gift_purchase", "gift_id": id}
	freeMeta := bson.M{"source": "dimabot_gift_fulfillment", "gift_id": id, "parent_order_id": "paid", "rollover": true, "credits": 40000}
	checkout := func(checkoutID, product, customer string, uid bson.ObjectID, amount int, meta bson.M) bson.M {
		return bson.M{"id": checkoutID, "product_id": product, "customer_id": customer, "customer_external_id": uid.Hex(),
			"amount": amount, "discount_amount": 0, "currency": "usd", "total_amount": amount, "metadata": meta, "status": "succeeded"}
	}
	order := func(orderID string, c bson.M) bson.M {
		return bson.M{"id": orderID, "paid": true, "status": "paid", "subscription_id": nil, "refunded_amount": 0, "discount_amount": 0, "currency": "usd",
			"checkout_id": c["id"], "product_id": c["product_id"], "customer_id": c["customer_id"], "customer": bson.M{"id": c["customer_id"], "external_id": c["customer_external_id"]},
			"total_amount": c["total_amount"], "metadata": c["metadata"]}
	}
	orders := func(checkoutID string, item bson.M) billingCall {
		return billingGet("/v1/orders", map[string]string{"checkout_id": checkoutID, "limit": "2"}, bson.M{"items": bson.A{item}})
	}
	bought := checkout("purchase", paidProduct, billingCustomer, buyer, 100, buyMeta)
	paid := order("paid", bought)
	readPaid := billingGet("/v1/orders/paid", nil, paid)
	if err := stage("record payment", 5*time.Second, "", bson.M{"status": "payment_received", "paidOrderId": "paid", "paidAt": now, "fulfillmentCreateStartedAt": missing},
		orders("purchase", paid), billingGet("/v1/checkouts/purchase", nil, bought)); err != nil {
		return err
	}

	product := func(productID string, amount int, benefits bson.A) billingCall {
		return billingGet("/v1/products/"+productID, nil, bson.M{"id": productID, "prices": bson.A{bson.M{"type": "one_time", "amount_type": "fixed", "price_amount": amount, "price_currency": "usd"}}, "benefits": benefits})
	}
	benefit := bson.M{"id": "benefit", "type": "meter_credit", "properties": bson.M{"meter_id": billingMeter, "units": 40000, "rollover": true}}
	paidPack, freePack := product(paidProduct, 100, bson.A{}), product(billingFreeProduct, 0, bson.A{benefit})
	// A lost response must leave a durable reservation. The next pass may
	// reconcile it but must never POST a second benefit-bearing checkout.
	reservedAt := now
	create := billingCall{route: "POST /v1/checkouts", status: 503, response: bson.M{}, check: func(r *http.Request) error {
		var body map[string]any
		if r.Header.Get("Idempotency-Key") != "gift-fulfillment:"+id || json.NewDecoder(r.Body).Decode(&body) != nil {
			return errors.New("invalid fulfillment request")
		}
		return errors.Join(billingFields(body, map[string]any{"products": []any{billingFreeProduct}, "customer_id": recipientCustomer, "external_customer_id": recipient.Hex(), "allow_discount_codes": false,
			"customer_email": receiver["email"], "customer_name": receiver["name"],
			"metadata": map[string]any{"source": "dimabot_gift_fulfillment", "gift_id": id, "parent_order_id": "paid", "credits": 40000.0, "rollover": true}}),
			b.count(collection, bson.M{"_id": id, "fulfillmentCreateStartedAt": reservedAt, "status": "delivering", "leaseUntil": reservedAt.Add(2 * time.Minute), "leaseToken": bson.M{"$type": "string", "$ne": ""}}, 1))
	}}
	reserved := bson.M{"status": "delivering", "attempts": 1, "fulfillmentCreateStartedAt": reservedAt, "fulfillmentCheckoutId": missing,
		"recipientCustomerId": missing, "fulfillmentOrderId": missing, "grantId": missing, "deliveredAt": missing}
	if err := stage("uncertain creation", 15*time.Second, "Gift provider request failed (503)", reserved,
		paidPack, freePack, readPaid, billingGet("/v1/customers/"+recipientCustomer, nil, bson.M{"id": recipientCustomer, "external_id": recipient.Hex()}), create); err != nil {
		return err
	}
	// One millisecond before the retry, require no requests and the same
	// durable state, including the error, lease release and nextAttemptAt.
	if err := b.inject(now.Add(-time.Millisecond), false); err != nil {
		return fmt.Errorf("early recovery: %w", err)
	}
	if err := b.count(collection, reserved, 1); err != nil {
		return fmt.Errorf("reservation changed before retry: %w", err)
	}
	free := checkout("free", billingFreeProduct, recipientCustomer, recipient, 0, freeMeta)
	open := maps.Clone(free)
	open["status"] = "open"
	open["client_secret"] = "lab-confirm"
	recoverCall := billingGet("/v1/checkouts", map[string]string{"product_id": billingFreeProduct, "external_customer_id": recipient.Hex(), "limit": "100", "sorting": "-created_at", "page": "1"},
		bson.M{"items": bson.A{open}, "pagination": bson.M{"max_page": 1}})
	if err := stage("recover checkout", 5*time.Second, "", bson.M{"status": "delivering", "attempts": 1, "fulfillmentCreateStartedAt": reservedAt,
		"fulfillmentCheckoutId": "free", "recipientCustomerId": recipientCustomer, "fulfillmentOrderId": missing, "grantId": missing, "deliveredAt": missing},
		paidPack, freePack, recoverCall); err != nil {
		return err
	}
	confirm := billingCall{route: "POST /v1/checkouts/client/lab-confirm/confirm", response: free, check: func(r *http.Request) error {
		var body map[string]any
		if json.NewDecoder(r.Body).Decode(&body) != nil || body == nil || len(body) != 0 {
			return errors.New("expected empty confirmation object")
		}
		return nil
	}}
	if err := stage("confirm known checkout", 5*time.Second, "", bson.M{"status": "delivering", "deliveredAt": missing}, billingGet("/v1/checkouts/free", nil, open), readPaid, confirm); err != nil {
		return err
	}

	readFree := billingGet("/v1/checkouts/free", nil, free)
	freeOrder := orders("free", order("free-order", free))
	grants := func(granted, revoked bool) billingCall {
		grant := bson.M{"id": "native-grant", "order_id": "free-order", "customer_id": recipientCustomer, "benefit_id": "benefit", "is_revoked": revoked, "is_granted": granted, "granted_at": now, "benefit": benefit}
		return billingGet("/v1/benefit-grants", map[string]string{"customer_id": recipientCustomer, "limit": "100", "sorting": "-created_at", "page": "1"},
			bson.M{"items": bson.A{grant}, "pagination": bson.M{"max_page": 1}})
	}
	if err := stage("pending grant", 5*time.Second, "", bson.M{"fulfillmentOrderId": "free-order", "status": "delivering", "grantId": missing, "deliveredAt": missing}, readFree, freeOrder, grants(false, false)); err != nil {
		return err
	}
	if err := stage("revoked grant", 30*time.Second, "Gift credit grant was revoked",
		bson.M{"attempts": 2, "status": "delivering", "fulfillmentOrderId": "free-order", "grantId": missing, "deliveredAt": missing}, readFree, freeOrder, grants(true, true)); err != nil {
		return err
	}
	if err := b.value(cache, "stale"); err != nil {
		return err
	}
	state := billingGet("/v1/customers/"+recipientCustomer+"/state", nil, bson.M{"id": recipientCustomer, "active_subscriptions": bson.A{}, "active_meters": bson.A{bson.M{"meter_id": billingMeter, "credited_units": 40000, "consumed_units": 26500, "balance": 13500}}})
	if err := stage("verified native grant", 5*time.Second, "", bson.M{"status": "delivered", "deliveredAt": now, "grantId": "native-grant", "announcedAt": missing}, readFree, freeOrder, grants(true, false), state); err != nil {
		return err
	}
	raw, err := s.Redis.Get(ctx, cache).Result()
	if err != nil {
		return err
	}
	var balance map[string]any
	if err := json.Unmarshal([]byte(raw), &balance); err != nil {
		return err
	}
	if err := errors.Join(billingFields(balance, map[string]any{"version": 3.0, "used": 26500.0, "limit": 65000.0, "balance": 38500.0, "meterId": billingMeter, "hasCreditPack": true, "status": "available", "available": true}),
		b.ttl(cache, 300*time.Second), b.absent("twitch:222:ai:exhaust", "222:ai:exhaust", billingReceiptQ)); err != nil {
		return err
	}
	chat := billingCall{route: "POST /helix/chat/messages", response: bson.M{"data": bson.A{bson.M{"is_sent": true, "message_id": "chat-once"}}}, check: func(r *http.Request) error {
		var body map[string]any
		if r.Header.Get("Client-Id") != "lab-client" || json.NewDecoder(r.Body).Decode(&body) != nil {
			return errors.New("invalid Helix request")
		}
		return billingFields(body, map[string]any{"sender_id": "698614112", "broadcaster_id": "222", "for_source_only": true,
			"message": "🎁 @buyer regaló 40.000 créditos permanentes de IA a @amiga. ¡Ya están disponibles! ¡Gracias!"})
	}}
	if err := stage("announce delivery", 5*time.Second, "", bson.M{"announcedAt": now, "announcementAttempts": 1, "announcementMessageId": "chat-once"}, chat); err != nil {
		return err
	}
	if err := b.inject(now, false); err != nil {
		return fmt.Errorf("terminal gift replay: %w", err)
	}
	return errors.Join(b.count(collection, bson.M{"_id": id, "announcementAttempts": 1, "status": "delivered", "attempts": 2, "nextAttemptAt": now}, 1),
		b.count("users", bson.M{"plan_tier": "free"}, 2), b.absent("twitch:111:ai:credits", billingReceiptQ))
}
