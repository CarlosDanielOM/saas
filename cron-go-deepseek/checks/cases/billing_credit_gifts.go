package main

import (
	"context"
	"net/http"
	"strings"
	"time"

	"dimacron/checks/lab"

	"go.mongodb.org/mongo-driver/v2/bson"
)

const (
	billingGiftFixtureID        = "a1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d7e8f90"
	billingGiftPaidOrderID      = "order-billing-gift-paid"
	billingGiftPurchaseCheckID  = "checkout-billing-gift-purchase"
	billingGiftFreeCheckID      = "checkout-billing-gift-free"
	billingGiftFreeOrderID      = "order-billing-gift-free"
	billingGiftBenefitID        = "benefit-billing-gift-credits"
	billingGiftGrantID          = "grant-billing-gift-credits"
	billingGiftBuyerCustomer    = "11111111-1111-4111-8111-111111111111"
	billingGiftRecipientCust    = "22222222-2222-4222-8222-222222222222"
	billingGiftBuyerIDHex       = "aa0000000000000000000001"
	billingGiftRecipientIDHex   = "bb0000000000000000000002"
	billingGiftBuyerChannel     = "910001"
	billingGiftRecipientChannel = "910002"
	billingGiftRecipientName    = "Récipient 日本語 😀"
	billingGiftRecipientEmail   = "récipient+語@example.invalid"
)

func init() {
	lab.Register("credit-gifts", billingGuard(billingTestCreditGifts))
}

type billingGiftSeed struct {
	buyerID           bson.ObjectID
	recipientID       bson.ObjectID
	buyerCustomer     string
	recipientCustomer string
	benefitID         string
	giftID            string
	buyerChannel      string
	recipientChannel  string
	recipientName     string
	recipientEmail    string
	startedAt         time.Time
}

func billingGiftProduct(id, name string, amount float64) map[string]any {
	return map[string]any{
		"id": id, "name": name, "is_archived": false, "is_recurring": false, "visibility": "public",
		"prices": []any{map[string]any{
			"type": "one_time", "amount_type": "fixed", "price_amount": amount,
			"price_currency": "usd", "is_archived": false,
		}},
		"benefits": []any{},
	}
}

func billingGiftFreeProductBody(id, name string) map[string]any {
	return map[string]any{
		"id": id, "name": name, "is_archived": false, "is_recurring": false, "visibility": "public",
		"prices": []any{map[string]any{
			"type": "one_time", "amount_type": "fixed", "price_amount": 0,
			"price_currency": "usd", "is_archived": false,
		}},
		"benefits": []any{map[string]any{
			"id": billingGiftBenefitID, "type": "meter_credit", "is_deleted": false,
			"properties": map[string]any{
				"meter_id": billingAICreditsMeterID, "units": 40000, "rollover": true,
			},
		}},
	}
}

func billingSeedGiftUsers(ctx context.Context, s *lab.Suite, now time.Time) billingGiftSeed {
	seed := billingGiftSeed{
		buyerCustomer:     billingGiftBuyerCustomer,
		recipientCustomer: billingGiftRecipientCust,
		benefitID:         billingGiftBenefitID,
		giftID:            billingGiftFixtureID,
		buyerChannel:      billingGiftBuyerChannel,
		recipientChannel:  billingGiftRecipientChannel,
		recipientName:     billingGiftRecipientName,
		recipientEmail:    billingGiftRecipientEmail,
		startedAt:         now,
	}
	buyerID, err := bson.ObjectIDFromHex(billingGiftBuyerIDHex)
	billingNoErr(err, "parse buyer object id")
	recipientID, err := bson.ObjectIDFromHex(billingGiftRecipientIDHex)
	billingNoErr(err, "parse recipient object id")
	seed.buyerID = buyerID
	seed.recipientID = recipientID
	billingInsertOne(ctx, s, "users", bson.M{
		"_id": buyerID, "name": "Acheteur 語 😀", "email": "acheteur@example.invalid",
		"language": "en", "plan_tier": "free", "polar_sh_customer_id": seed.buyerCustomer,
		"token_balance": 0,
		"accounts": bson.A{bson.M{
			"type": "twitch", "id": seed.buyerChannel, "name": "giftbuyer",
		}},
		"updated_at": now,
	})
	billingInsertOne(ctx, s, "users", bson.M{
		"_id": recipientID, "name": seed.recipientName, "email": seed.recipientEmail,
		"language": "es", "plan_tier": "free", "polar_sh_customer_id": seed.recipientCustomer,
		"token_balance": 0,
		"accounts": bson.A{bson.M{
			"type": "twitch", "id": seed.recipientChannel, "name": "giftrecipient",
		}},
		"updated_at": now,
	})
	return seed
}

func billingSeedPaidGift(ctx context.Context, s *lab.Suite, seed billingGiftSeed, extra bson.M) {
	gift := bson.M{
		"_id":     seed.giftID,
		"buyerId": seed.buyerID, "recipientId": seed.recipientID,
		"buyerLogin": "giftbuyer", "recipientLogin": "giftrecipient",
		"recipientName":      seed.recipientName,
		"recipientChannelId": seed.recipientChannel,
		"productId":          billingGiftPaidProduct, "fulfillmentProductId": billingGiftFreeProduct,
		"benefitId": seed.benefitID,
		"credits":   float64(40000), "priceAmount": float64(100), "priceCurrency": "usd",
		"status":               "payment_received",
		"checkoutId":           billingGiftPurchaseCheckID,
		"paidOrderId":          billingGiftPaidOrderID,
		"buyerCustomerId":      seed.buyerCustomer,
		"paidAt":               bson.NewDateTimeFromTime(seed.startedAt.Add(-time.Minute)),
		"createdAt":            seed.startedAt.Add(-10 * time.Minute),
		"updatedAt":            seed.startedAt.Add(-time.Minute),
		"nextAttemptAt":        seed.startedAt.Add(-time.Second),
		"attempts":             int64(0),
		"announcementAttempts": int64(0),
		"lastError":            "",
	}
	for key, value := range extra {
		gift[key] = value
	}
	billingInsertOne(ctx, s, "creditgifts", gift)
}

func billingTestCreditGifts(ctx context.Context, s *lab.Suite) {
	billingTestCreditGiftsDryRun(ctx, s)
	billingTestCreditGiftsDelivery(ctx, s)
	billingTestCreditGiftsRecovery(ctx, s)
	billingTestCreditGiftsUncertain(ctx, s)
	billingTestCreditGiftsFailure(ctx, s)
}

func billingTestCreditGiftsDryRun(ctx context.Context, s *lab.Suite) {
	billingReset(ctx, s)
	now := time.Now().UTC()
	seed := billingSeedGiftUsers(ctx, s, now)
	billingSeedPaidGift(ctx, s, seed, nil)
	server := billingNewHTTPServer(func(request billingRecordedRequest) billingHTTPResponse {
		return billingHTTPResponse{Status: 500, Body: map[string]any{"error": "dry run must not call provider"}}
	})
	defer server.Close()
	env := map[string]string{
		"POLARSH_API_BASE_URL": server.URL(), "POLARSH_OAT": "billing-polar-oat-test",
		"POLARSH_ENVIRONMENT": "sandbox",
	}
	res := billingRunDryRun(ctx, s, env)
	billingRequire(strings.TrimSpace(res.Stdout) == `{"worker":"credit-gifts"}`, "dry-run output = %q", res.Stdout)
	billingRequire(len(server.Requests()) == 0, "dry-run made %d provider requests", len(server.Requests()))
	gift, ok := billingFindOne(ctx, s, "creditgifts", bson.M{"_id": seed.giftID})
	billingRequire(ok, "seeded gift disappeared")
	billingRequireString(gift, "status", "payment_received")
	billingRequireAbsent(gift, "leaseToken")
	billingRequireAbsent(gift, "leaseUntil")
}

func billingTestCreditGiftsDelivery(ctx context.Context, s *lab.Suite) {
	billingReset(ctx, s)
	now := time.Now().UTC()
	seed := billingSeedGiftUsers(ctx, s, now)
	billingSeedPaidGift(ctx, s, seed, nil)

	products := map[string]any{
		billingGiftPaidProduct: billingGiftProduct(billingGiftPaidProduct, "40,000 permanent AI credits", 100),
		billingGiftFreeProduct: billingGiftFreeProductBody(billingGiftFreeProduct, "40,000 permanent AI credits fulfillment"),
	}
	paidOrder := map[string]any{
		"id": billingGiftPaidOrderID, "paid": true, "status": "paid",
		"product_id": billingGiftPaidProduct, "checkout_id": billingGiftPurchaseCheckID,
		"subscription_id": nil, "customer_id": seed.buyerCustomer,
		"customer":   map[string]any{"id": seed.buyerCustomer, "external_id": seed.buyerID.Hex()},
		"net_amount": 100, "total_amount": 108, "discount_amount": 0, "refunded_amount": 0,
		"currency": "usd",
		"metadata": map[string]any{"source": "dimabot_gift_purchase", "gift_id": seed.giftID},
	}
	freeCheckout := map[string]any{
		"id": billingGiftFreeCheckID, "url": "https://polar.invalid/checkout/free",
		"client_secret": "billing-free-secret", "status": "succeeded",
		"product_id": billingGiftFreeProduct, "customer_id": seed.recipientCustomer,
		"customer_external_id": seed.recipientID.Hex(),
		"amount":               0, "discount_amount": 0, "total_amount": 0, "currency": "usd",
		"metadata": map[string]any{
			"source": "dimabot_gift_fulfillment", "gift_id": seed.giftID,
			"parent_order_id": billingGiftPaidOrderID, "credits": 40000, "rollover": true,
		},
		"expires_at": nil,
	}
	freeOrder := map[string]any{
		"id": billingGiftFreeOrderID, "paid": true, "status": "paid",
		"product_id": billingGiftFreeProduct, "checkout_id": billingGiftFreeCheckID,
		"subscription_id": nil, "customer_id": seed.recipientCustomer,
		"customer":   map[string]any{"id": seed.recipientCustomer, "external_id": seed.recipientID.Hex()},
		"net_amount": 0, "total_amount": 0, "discount_amount": 0, "refunded_amount": 0,
		"currency": "usd",
		"metadata": map[string]any{
			"source": "dimabot_gift_fulfillment", "gift_id": seed.giftID,
			"parent_order_id": billingGiftPaidOrderID, "credits": 40000, "rollover": true,
		},
	}
	grant := map[string]any{
		"id": billingGiftGrantID, "order_id": billingGiftFreeOrderID,
		"customer_id": seed.recipientCustomer, "benefit_id": seed.benefitID,
		"is_granted": true, "is_revoked": false,
		"granted_at": "2026-12-17T12:00:00.000Z",
		"benefit": map[string]any{
			"id": seed.benefitID, "type": "meter_credit",
			"properties": map[string]any{
				"meter_id": billingAICreditsMeterID, "units": 40000, "rollover": true,
			},
		},
	}
	customerState := map[string]any{
		"id": seed.recipientCustomer, "external_id": seed.recipientID.Hex(), "deleted_at": nil,
		"active_meters": []any{map[string]any{
			"meter_id": billingAICreditsMeterID, "limit": 40000,
			"credited_units": 40000, "balance": 40000, "consumed_units": 0,
			"modified_at": time.Now().UTC().Format("2006-01-02T15:04:05.000Z"),
		}},
		"active_subscriptions": []any{},
	}
	server := billingNewHTTPServer(func(request billingRecordedRequest) billingHTTPResponse {
		switch {
		case request.Method == http.MethodGet && strings.HasPrefix(request.Path, "/v1/products/"):
			id := strings.TrimPrefix(request.Path, "/v1/products/")
			if product, ok := products[id]; ok {
				return billingHTTPResponse{Body: product}
			}
			return billingHTTPResponse{Status: 404, Body: map[string]any{"error": "not_found"}}
		case request.Method == http.MethodGet && request.Path == "/v1/orders/"+billingGiftPaidOrderID:
			return billingHTTPResponse{Body: paidOrder}
		case request.Method == http.MethodGet && request.Path == "/v1/customers/"+seed.recipientCustomer:
			return billingHTTPResponse{Body: map[string]any{
				"id": seed.recipientCustomer, "external_id": seed.recipientID.Hex(), "deleted_at": nil,
			}}
		case request.Method == http.MethodGet && request.Path == "/v1/customers/"+seed.recipientCustomer+"/state":
			return billingHTTPResponse{Body: customerState}
		case request.Method == http.MethodGet && request.Path == "/v1/orders/" && request.Query.Get("checkout_id") == billingGiftFreeCheckID:
			return billingHTTPResponse{Body: map[string]any{
				"items": []any{freeOrder}, "pagination": map[string]any{"max_page": 1},
			}}
		case request.Method == http.MethodGet && request.Path == "/v1/checkouts/"+billingGiftFreeCheckID:
			return billingHTTPResponse{Body: freeCheckout}
		case request.Method == http.MethodPost && request.Path == "/v1/checkouts/":
			return billingHTTPResponse{Body: freeCheckout}
		case request.Method == http.MethodGet && request.Path == "/v1/benefit-grants/":
			return billingHTTPResponse{Body: map[string]any{
				"items": []any{grant}, "pagination": map[string]any{"max_page": 1},
			}}
		default:
			return billingHTTPResponse{Status: 404, Body: map[string]any{"error": "unexpected", "path": request.Path}}
		}
	})
	defer server.Close()
	env := map[string]string{
		"POLARSH_API_BASE_URL": server.URL(), "POLARSH_OAT": "billing-polar-oat-test",
		"POLARSH_ENVIRONMENT": "sandbox",
	}

	staleCredits := `{"version":3,"used":999,"limit":25000,"balance":0,"available":true,"status":"exhausted"}`
	creditsKey := "twitch:" + seed.recipientChannel + ":ai:credits"
	billingNoErr(s.Redis.Set(ctx, creditsKey, staleCredits, 5*time.Minute).Err(), "seed stale credits cache")
	billingNoErr(s.Redis.Set(ctx, "twitch:"+seed.recipientChannel+":ai:exhaust", "true", 5*time.Minute).Err(), "seed canonical exhaust")
	billingNoErr(s.Redis.Set(ctx, seed.recipientChannel+":ai:exhaust", "true", 5*time.Minute).Err(), "seed legacy exhaust")

	pass1 := billingRunOK(ctx, s, env)
	billingRequire(pass1.ExitCode == 0, "pass1 exit = %d", pass1.ExitCode)
	gift, ok := billingFindOne(ctx, s, "creditgifts", bson.M{"_id": seed.giftID})
	billingRequire(ok, "gift missing after pass1")
	billingRequireString(gift, "status", "delivering")
	billingRequireString(gift, "fulfillmentCheckoutId", billingGiftFreeCheckID)
	billingRequireString(gift, "recipientCustomerId", seed.recipientCustomer)
	billingRequireAbsent(gift, "fulfillmentOrderId")
	billingRequireAbsent(gift, "grantId")
	billingRequireAbsent(gift, "deliveredAt")
	billingRequireAbsent(gift, "leaseToken")
	billingRequireAbsent(gift, "leaseUntil")
	billingRequireNumber(gift, "attempts", 0)
	billingRequireString(gift, "lastError", "")
	billingRequirePresentDate(gift, "fulfillmentCreateStartedAt")
	billingRequireTimeNear(billingRequireDate(gift, "nextAttemptAt"), time.Now().UTC().Add(5*time.Second), 6*time.Second, "pass1 nextAttemptAt")

	billingRequire(server.CountRequests(http.MethodPost, "/v1/checkouts/") == 1, "expected exactly one fulfillment checkout create, got %d", server.CountRequests(http.MethodPost, "/v1/checkouts/"))
	billingRequire(server.CountRequests(http.MethodGet, "/v1/customers/"+seed.recipientCustomer+"/state") == 0, "state read before grant")
	var createRequest *billingRecordedRequest
	for _, request := range server.Requests() {
		if request.Method == http.MethodPost && request.Path == "/v1/checkouts/" {
			copy := request
			createRequest = &copy
			break
		}
	}
	billingRequire(createRequest != nil, "fulfillment create request missing")
	billingRequire(createRequest.Header.Get("Idempotency-Key") == "gift-fulfillment:"+seed.giftID, "idempotency key = %q", createRequest.Header.Get("Idempotency-Key"))
	createBody := billingJSONMap(createRequest.Body)
	productsSent := billingSlice(createBody["products"])
	billingRequire(len(productsSent) == 1 && productsSent[0] == billingGiftFreeProduct, "create products = %#v", productsSent)
	billingRequireString(createBody, "customer_id", seed.recipientCustomer)
	billingRequireString(createBody, "external_customer_id", seed.recipientID.Hex())
	billingRequireString(createBody, "customer_name", billingGiftRecipientName)
	billingRequireString(createBody, "customer_email", billingGiftRecipientEmail)
	billingRequireBool(createBody, "allow_discount_codes", false)
	createMeta := billingChild(createBody, "metadata")
	billingRequireString(createMeta, "source", "dimabot_gift_fulfillment")
	billingRequireString(createMeta, "gift_id", seed.giftID)
	billingRequireString(createMeta, "parent_order_id", billingGiftPaidOrderID)
	billingRequireNumber(createMeta, "credits", 40000)
	billingRequireBool(createMeta, "rollover", true)
	billingRequire(strings.Contains(string(createRequest.Body), billingGiftRecipientName), "provider body did not preserve recipient name bytes")

	rawStale, err := s.Redis.Get(ctx, creditsKey).Result()
	billingNoErr(err, "read cache after pass1")
	billingRequire(rawStale == staleCredits, "pass1 unexpectedly rewrote credits cache: %q", rawStale)

	// Make the gift due again so the second bounded pass confirms the grant and marks delivery.
	billingUpdateOne(ctx, s, "creditgifts", bson.M{"_id": seed.giftID}, bson.M{"$set": bson.M{"nextAttemptAt": time.Now().UTC().Add(-time.Second)}})
	pass2 := billingRunOK(ctx, s, env)
	billingRequire(pass2.ExitCode == 0, "pass2 exit = %d", pass2.ExitCode)
	gift, ok = billingFindOne(ctx, s, "creditgifts", bson.M{"_id": seed.giftID})
	billingRequire(ok, "gift missing after pass2")
	billingRequireString(gift, "status", "delivered")
	billingRequireString(gift, "grantId", billingGiftGrantID)
	billingRequireString(gift, "fulfillmentOrderId", billingGiftFreeOrderID)
	billingRequireString(gift, "fulfillmentCheckoutId", billingGiftFreeCheckID)
	billingRequireString(gift, "recipientCustomerId", seed.recipientCustomer)
	billingRequireString(gift, "lastError", "")
	billingRequireAbsent(gift, "leaseToken")
	billingRequireAbsent(gift, "leaseUntil")
	billingRequirePresentDate(gift, "fulfillmentCreateStartedAt")
	billingRequirePresentDate(gift, "deliveredAt")
	billingRequireTimeNear(billingRequireDate(gift, "nextAttemptAt"), time.Now().UTC().Add(5*time.Second), 6*time.Second, "pass2 nextAttemptAt")
	billingRequire(server.CountRequests(http.MethodPost, "/v1/checkouts/") == 1, "duplicate fulfillment create on pass2: %d", server.CountRequests(http.MethodPost, "/v1/checkouts/"))
	billingRequire(server.CountRequests(http.MethodGet, "/v1/checkouts/"+billingGiftFreeCheckID) >= 1, "pass2 did not poll the fulfillment checkout")
	billingRequire(server.CountRequests(http.MethodGet, "/v1/benefit-grants/") >= 1, "pass2 did not verify the benefit grant")
	billingRequire(server.CountRequests(http.MethodGet, "/v1/customers/"+seed.recipientCustomer+"/state") == 1, "grant should refresh recipient credits once, got %d state reads", server.CountRequests(http.MethodGet, "/v1/customers/"+seed.recipientCustomer+"/state"))

	rawCredits, err := s.Redis.Get(ctx, creditsKey).Result()
	billingNoErr(err, "read refreshed credits cache")
	cached := billingJSONMap([]byte(rawCredits))
	billingRequireNumber(cached, "version", 3)
	billingRequireNumber(cached, "used", 0)
	billingRequireNumber(cached, "limit", 65000)
	billingRequireNumber(cached, "balance", 65000)
	billingRequireBool(cached, "hasCreditPack", true)
	billingRequireBool(cached, "available", true)
	billingRequireString(cached, "status", "available")
	billingRequireString(cached, "meterId", billingAICreditsMeterID)
	exhaustCanonical, err := s.Redis.Exists(ctx, "twitch:"+seed.recipientChannel+":ai:exhaust").Result()
	billingNoErr(err, "check canonical exhaust")
	billingRequire(exhaustCanonical == 0, "canonical exhaust key was not cleared on write")
	exhaustLegacy, err := s.Redis.Exists(ctx, seed.recipientChannel+":ai:exhaust").Result()
	billingNoErr(err, "check legacy exhaust")
	billingRequire(exhaustLegacy == 0, "legacy exhaust key was not cleared on write")

	recipientDoc, ok := billingFindOne(ctx, s, "users", bson.M{"_id": seed.recipientID})
	billingRequire(ok, "recipient missing")
	billingRequireString(recipientDoc, "polar_sh_customer_id", seed.recipientCustomer)
	billingRequirePresentDate(recipientDoc, "updated_at")

	// Delivered rows are terminal once announced: a replay pass must not call Polar or grant again.
	billingRequireMetric(ctx, s, "worker", "credit_gifts.batch_gifts", "ok")
	billingRequireMetric(ctx, s, "queue_run", "credit_gifts.project_batch", "ok")
	deliveredAt := billingRequireDate(gift, "deliveredAt")
	billingUpdateOne(ctx, s, "creditgifts", bson.M{"_id": seed.giftID}, bson.M{"$set": bson.M{
		"nextAttemptAt": time.Now().UTC().Add(-time.Second),
		"announcedAt":   time.Now().UTC(),
	}})
	beforeReplay := len(server.Requests())
	billingRunOK(ctx, s, env)
	billingRequire(len(server.Requests()) == beforeReplay, "replay made %d provider requests", len(server.Requests())-beforeReplay)
	replayed, ok := billingFindOne(ctx, s, "creditgifts", bson.M{"_id": seed.giftID})
	billingRequire(ok, "gift missing after replay")
	billingRequireString(replayed, "status", "delivered")
	billingRequireString(replayed, "grantId", billingGiftGrantID)
	billingRequireSameTime(billingRequireDate(replayed, "deliveredAt"), deliveredAt, "deliveredAt after replay")
}

func billingRequireSameTime(actual, want time.Time, label string) {
	billingRequire(actual.Equal(want), "%s = %s, want %s", label, actual.Format(time.RFC3339Nano), want.Format(time.RFC3339Nano))
}

func billingTestCreditGiftsRecovery(ctx context.Context, s *lab.Suite) {
	billingReset(ctx, s)
	now := time.Now().UTC()
	seed := billingSeedGiftUsers(ctx, s, now)
	billingSeedPaidGift(ctx, s, seed, bson.M{
		"status": "delivering", "attempts": int64(2),
		"fulfillmentCreateStartedAt": bson.NewDateTimeFromTime(now.Add(-2 * time.Minute)),
	})
	recovered := map[string]any{
		"id": "checkout-billing-recovered", "url": "https://polar.invalid/checkout/recovered",
		"client_secret": "billing-recovered-secret", "status": "open",
		"product_id": billingGiftFreeProduct, "customer_id": seed.recipientCustomer,
		"customer_external_id": seed.recipientID.Hex(),
		"amount":               0, "discount_amount": 0, "total_amount": 0, "currency": "usd",
		"metadata": map[string]any{
			"source": "dimabot_gift_fulfillment", "gift_id": seed.giftID,
			"parent_order_id": billingGiftPaidOrderID, "credits": 40000, "rollover": true,
		},
	}
	products := map[string]any{
		billingGiftPaidProduct: billingGiftProduct(billingGiftPaidProduct, "40,000 permanent AI credits", 100),
		billingGiftFreeProduct: billingGiftFreeProductBody(billingGiftFreeProduct, "40,000 permanent AI credits fulfillment"),
	}
	server := billingNewHTTPServer(func(request billingRecordedRequest) billingHTTPResponse {
		switch {
		case request.Method == http.MethodGet && strings.HasPrefix(request.Path, "/v1/products/"):
			if product, ok := products[strings.TrimPrefix(request.Path, "/v1/products/")]; ok {
				return billingHTTPResponse{Body: product}
			}
			return billingHTTPResponse{Status: 404, Body: map[string]any{"error": "not_found"}}
		case request.Method == http.MethodGet && request.Path == "/v1/checkouts/":
			if request.Query.Get("product_id") == billingGiftFreeProduct && request.Query.Get("external_customer_id") == seed.recipientID.Hex() {
				return billingHTTPResponse{Body: map[string]any{
					"items": []any{recovered}, "pagination": map[string]any{"max_page": 1},
				}}
			}
			return billingHTTPResponse{Body: map[string]any{"items": []any{}, "pagination": map[string]any{"max_page": 1}}}
		case request.Method == http.MethodPost && request.Path == "/v1/checkouts/":
			return billingHTTPResponse{Status: 500, Body: map[string]any{"error": "must not create duplicate checkout"}}
		default:
			return billingHTTPResponse{Status: 404, Body: map[string]any{"error": "unexpected", "path": request.Path}}
		}
	})
	defer server.Close()
	env := map[string]string{
		"POLARSH_API_BASE_URL": server.URL(), "POLARSH_OAT": "billing-polar-oat-test",
	}
	billingRunOK(ctx, s, env)
	billingRequire(server.CountRequests(http.MethodPost, "/v1/checkouts/") == 0, "recovery created a duplicate checkout")
	gift, ok := billingFindOne(ctx, s, "creditgifts", bson.M{"_id": seed.giftID})
	billingRequire(ok, "gift missing after recovery")
	billingRequireString(gift, "status", "delivering")
	billingRequireString(gift, "fulfillmentCheckoutId", "checkout-billing-recovered")
	billingRequireString(gift, "recipientCustomerId", seed.recipientCustomer)
	billingRequireAbsent(gift, "leaseToken")
	billingRequireAbsent(gift, "leaseUntil")
	billingRequireNumber(gift, "attempts", 2)
	billingRequireTimeNear(billingRequireDate(gift, "nextAttemptAt"), time.Now().UTC().Add(5*time.Second), 6*time.Second, "recovery nextAttemptAt")
}

func billingTestCreditGiftsUncertain(ctx context.Context, s *lab.Suite) {
	billingReset(ctx, s)
	now := time.Now().UTC()
	seed := billingSeedGiftUsers(ctx, s, now)
	billingSeedPaidGift(ctx, s, seed, bson.M{
		"status": "delivering", "attempts": int64(0),
		"fulfillmentCreateStartedAt": bson.NewDateTimeFromTime(now.Add(-time.Minute)),
	})
	products := map[string]any{
		billingGiftPaidProduct: billingGiftProduct(billingGiftPaidProduct, "40,000 permanent AI credits", 100),
		billingGiftFreeProduct: billingGiftFreeProductBody(billingGiftFreeProduct, "40,000 permanent AI credits fulfillment"),
	}
	server := billingNewHTTPServer(func(request billingRecordedRequest) billingHTTPResponse {
		switch {
		case request.Method == http.MethodGet && strings.HasPrefix(request.Path, "/v1/products/"):
			if product, ok := products[strings.TrimPrefix(request.Path, "/v1/products/")]; ok {
				return billingHTTPResponse{Body: product}
			}
			return billingHTTPResponse{Status: 404, Body: map[string]any{"error": "not_found"}}
		case request.Method == http.MethodGet && request.Path == "/v1/checkouts/":
			return billingHTTPResponse{Body: map[string]any{
				"items": []any{}, "pagination": map[string]any{"max_page": 1},
			}}
		case request.Method == http.MethodPost && request.Path == "/v1/checkouts/":
			return billingHTTPResponse{Status: 500, Body: map[string]any{"error": "must not create duplicate checkout"}}
		default:
			return billingHTTPResponse{Status: 404, Body: map[string]any{"error": "unexpected", "path": request.Path}}
		}
	})
	defer server.Close()
	env := map[string]string{
		"POLARSH_API_BASE_URL": server.URL(), "POLARSH_OAT": "billing-polar-oat-test",
	}
	res := billingRunOK(ctx, s, env)
	billingRequire(res.ExitCode == 0, "uncertain gift pass exit = %d", res.ExitCode)
	billingRequire(server.CountRequests(http.MethodPost, "/v1/checkouts/") == 0, "uncertain create issued a duplicate POST")
	gift, ok := billingFindOne(ctx, s, "creditgifts", bson.M{"_id": seed.giftID})
	billingRequire(ok, "gift missing after uncertain create")
	billingRequireNumber(gift, "attempts", 1)
	billingRequireString(gift, "status", "delivering")
	billingRequireString(gift, "lastError", "Gift fulfillment checkout creation is uncertain; reconciliation required")
	billingRequireAbsent(gift, "fulfillmentCheckoutId")
	billingRequireAbsent(gift, "leaseToken")
	billingRequireAbsent(gift, "leaseUntil")
	billingRequireTimeNear(billingRequireDate(gift, "nextAttemptAt"), time.Now().UTC().Add(15*time.Second), 8*time.Second, "uncertain nextAttemptAt")
}

func billingTestCreditGiftsFailure(ctx context.Context, s *lab.Suite) {
	billingReset(ctx, s)
	now := time.Now().UTC()
	seed := billingSeedGiftUsers(ctx, s, now)
	billingSeedPaidGift(ctx, s, seed, bson.M{"attempts": int64(4)})
	server := billingNewHTTPServer(func(request billingRecordedRequest) billingHTTPResponse {
		if request.Method == http.MethodGet && strings.HasPrefix(request.Path, "/v1/products/") {
			return billingHTTPResponse{Status: 503, Body: map[string]any{"error": "provider_unavailable"}}
		}
		return billingHTTPResponse{Status: 404, Body: map[string]any{"error": "unexpected", "path": request.Path}}
	})
	defer server.Close()
	env := map[string]string{
		"POLARSH_API_BASE_URL": server.URL(), "POLARSH_OAT": "billing-polar-oat-test",
	}
	res := billingRunOK(ctx, s, env)
	billingRequire(res.ExitCode == 0, "failed gift stage must stay in the retry path, exit = %d", res.ExitCode)
	gift, ok := billingFindOne(ctx, s, "creditgifts", bson.M{"_id": seed.giftID})
	billingRequire(ok, "gift missing after failed stage")
	billingRequireNumber(gift, "attempts", 5)
	billingRequireString(gift, "status", "needs_support")
	billingRequireString(gift, "lastError", "Gift provider request failed (503)")
	billingRequireAbsent(gift, "leaseToken")
	billingRequireAbsent(gift, "leaseUntil")
	billingRequireAbsent(gift, "deliveredAt")
	billingRequireTimeNear(billingRequireDate(gift, "nextAttemptAt"), time.Now().UTC().Add(240*time.Second), 20*time.Second, "failed nextAttemptAt")
	billingRequire(server.CountRequests(http.MethodGet, "/v1/products/"+billingGiftPaidProduct) == 1, "failure pass product reads = %d", server.CountRequests(http.MethodGet, "/v1/products/"+billingGiftPaidProduct))
	billingRequire(server.CountRequests(http.MethodPost, "/v1/checkouts/") == 0, "failure pass must not create checkout")
}
