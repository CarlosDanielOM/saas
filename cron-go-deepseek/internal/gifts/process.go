package gifts

import (
	"context"
	"errors"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

const (
	giftLeaseDuration    = 120 * time.Second
	unpaidFastWindow     = 30 * time.Minute
	noCheckoutExpiry     = 48 * time.Hour
	defaultRetryDelay    = 5 * time.Second
	unpaidFastRetry      = 30 * time.Second
	unpaidSlowRetry      = 5 * time.Minute
	noCheckoutRetry      = 60 * time.Second
	maxFailureBackoff    = 30 * time.Minute
	failureBackoffBase   = 15 * time.Second
	maxFailureExponent   = 7
	needsSupportAttempts = 5
	announcementMaxTries = 5
)

var errLeaseLost = errors.New("Gift processing lease lost")

func errorText(err error) string {
	if err == nil {
		return ""
	}
	if text := err.Error(); text != "" {
		return text
	}
	return "Gift delivery failed"
}

func toInt64(value any) (int64, bool) {
	switch v := value.(type) {
	case int64:
		return v, true
	case int:
		return int64(v), true
	case int32:
		return int64(v), true
	case float64:
		return int64(v), true
	default:
		return 0, false
	}
}

func toTime(value any) (time.Time, bool) {
	switch v := value.(type) {
	case time.Time:
		return v, true
	case *time.Time:
		if v == nil {
			return time.Time{}, false
		}
		return *v, true
	default:
		return time.Time{}, false
	}
}

func applyGiftFields(gift *Gift, fields bson.M) {
	if gift == nil {
		return
	}
	for key, value := range fields {
		switch key {
		case "checkoutId":
			if text, ok := value.(string); ok {
				gift.CheckoutID = text
			}
		case "checkoutUrl":
			if text, ok := value.(string); ok {
				gift.CheckoutURL = text
			}
		case "paidOrderId":
			if text, ok := value.(string); ok {
				gift.PaidOrderID = text
			}
		case "buyerCustomerId":
			if text, ok := value.(string); ok {
				gift.BuyerCustomerID = text
			}
		case "paidAt":
			if parsed, ok := toTime(value); ok {
				gift.PaidAt = &parsed
			}
		case "status":
			if text, ok := value.(string); ok {
				gift.Status = text
			}
		case "lastError":
			if text, ok := value.(string); ok {
				gift.LastError = text
			}
		case "fulfillmentCreateStartedAt":
			if parsed, ok := toTime(value); ok {
				gift.FulfillmentCreateStartedAt = &parsed
			}
		case "fulfillmentCheckoutId":
			if text, ok := value.(string); ok {
				gift.FulfillmentCheckoutID = text
			}
		case "fulfillmentOrderId":
			if text, ok := value.(string); ok {
				gift.FulfillmentOrderID = text
			}
		case "recipientCustomerId":
			if text, ok := value.(string); ok {
				gift.RecipientCustomerID = text
			}
		case "grantId":
			if text, ok := value.(string); ok {
				gift.GrantID = text
			}
		case "deliveredAt":
			if parsed, ok := toTime(value); ok {
				gift.DeliveredAt = &parsed
			}
		case "expiredAt":
			if parsed, ok := toTime(value); ok {
				gift.ExpiredAt = &parsed
			}
		case "announcedAt":
			if parsed, ok := toTime(value); ok {
				gift.AnnouncedAt = &parsed
			}
		case "announcementMessageId":
			if text, ok := value.(string); ok {
				gift.AnnouncementMessageID = text
			}
		case "announcementStoppedAt":
			if parsed, ok := toTime(value); ok {
				gift.AnnouncementStoppedAt = &parsed
			}
		case "announcementAttempts":
			if number, ok := toInt64(value); ok {
				gift.AnnouncementAttempts = number
			}
		case "attempts":
			if number, ok := toInt64(value); ok {
				gift.Attempts = number
			}
		}
	}
}

func (c *Client) updateGift(ctx context.Context, gift *Gift, token string, fields bson.M) error {
	fenceNow := c.now()
	matched, err := c.store.UpdateFenced(ctx, gift.ID, token, fenceNow, fields)
	if err != nil {
		return err
	}
	if !matched {
		return errLeaseLost
	}
	applyGiftFields(gift, fields)
	return nil
}

func (c *Client) aliveGift(ctx context.Context, gift *Gift, token string) error {
	ok, err := c.store.ExistsFenced(ctx, gift.ID, token, c.now())
	if err != nil {
		return err
	}
	if !ok {
		return errLeaseLost
	}
	return nil
}

func (c *Client) expireGiftIfUnpaid(ctx context.Context, gift *Gift, token string, guard bson.M) error {
	now := c.now()
	matched, err := c.store.ExpireIfUnpaid(ctx, gift.ID, token, now, guard)
	if err != nil {
		return err
	}
	if matched {
		gift.Status = GiftStatusExpired
		expiredAt := now
		gift.ExpiredAt = &expiredAt
		gift.LastError = ""
	}
	return nil
}

// ProcessCreditGift mirrors processCreditGift: claim one due gift under a
// 120 s lease and a random UUID token, run exactly one bounded stage, release
// the lease with the computed retry delay, and preserve every fence/race
// guard. Stage errors are recorded on the gift (attempts, backoff,
// needs_support after five paid failures); only claim/fence/release/storage
// failures escape to the worker loop.
func (c *Client) ProcessCreditGift(ctx context.Context) (bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	now := c.now()
	token := newUUID()
	gift, err := c.store.ClaimDue(ctx, now, token, giftLeaseDuration)
	if err != nil {
		return false, err
	}
	if gift == nil {
		return false, nil
	}
	delay := defaultRetryDelay
	stageErr := c.processClaimedGift(ctx, gift, token, &delay)
	var catchErr error
	if stageErr != nil {
		message := errorText(stageErr)
		c.logError(ctx, "Credit gift processing failed", map[string]any{
			"giftId": gift.ID,
			"stage":  gift.Status,
			"error":  message,
		})
		attempts := gift.Attempts + 1
		exponent := attempts - 1
		if exponent < 0 {
			exponent = 0
		}
		if exponent > maxFailureExponent {
			exponent = maxFailureExponent
		}
		delay = failureBackoffBase * time.Duration(int64(1)<<uint(exponent))
		if delay > maxFailureBackoff {
			delay = maxFailureBackoff
		}
		fields := bson.M{
			"attempts":  attempts,
			"lastError": message,
		}
		if gift.DeliveredAt != nil {
			if gift.AnnouncementAttempts >= announcementMaxTries {
				fields["announcementStoppedAt"] = c.now()
			}
		} else if attempts >= needsSupportAttempts && gift.PaidAt != nil {
			fields["status"] = GiftStatusNeedsSupport
		}
		if err := c.updateGift(ctx, gift, token, fields); err != nil {
			catchErr = err
		}
	}
	// Finally: release the lease unless the lease fence was lost. A payment
	// recorded by the webhook while this pass was polling must become due now
	// instead of after the unpaid polling delay.
	if gift.PaidAt == nil {
		if paid, paidErr := c.store.GiftPaidExists(ctx, gift.ID); paidErr == nil && paid {
			delay = time.Second
		}
	}
	releaseNow := c.now()
	if err := c.store.ReleaseLease(ctx, gift.ID, token, releaseNow, releaseNow.Add(delay)); err != nil {
		return true, err
	}
	if catchErr != nil {
		return true, catchErr
	}
	return true, nil
}

func (c *Client) processClaimedGift(ctx context.Context, gift *Gift, token string, delay *time.Duration) error {
	if gift.PaidAt == nil {
		buyer, err := c.store.FindUserByID(ctx, gift.BuyerID)
		if err != nil {
			return err
		}
		if buyer == nil {
			return errors.New("Gift buyer no longer exists")
		}
		age := c.now().Sub(gift.CreatedAt)
		if gift.CheckoutID == "" {
			var recovered *GiftCheckout
			if gift.PurchaseCreateStartedAt != nil {
				recovered, err = c.recoverGiftCheckout(ctx, gift.ID, gift.ProductID, gift.BuyerID.Hex())
				if err != nil {
					return err
				}
			}
			if recovered == nil {
				if age > noCheckoutExpiry {
					return c.expireGiftIfUnpaid(ctx, gift, token, bson.M{"checkoutId": bson.M{"$exists": false}})
				}
				*delay = noCheckoutRetry
				return nil
			}
			if err := requireCheckout(*recovered, *gift, *buyer, false); err != nil {
				return err
			}
			fields := bson.M{"checkoutId": recovered.ID}
			if customerID := ptrString(recovered.CustomerID); customerID != "" {
				fields["buyerCustomerId"] = customerID
			}
			if err := c.updateGift(ctx, gift, token, fields); err != nil {
				return err
			}
		}
		order, err := c.getGiftCheckoutOrder(ctx, gift.CheckoutID)
		if err != nil {
			return err
		}
		if order == nil {
			open, err := c.provider.GetCheckout(ctx, gift.CheckoutID)
			if err != nil {
				return err
			}
			if err := requireCheckout(open, *gift, *buyer, false); err != nil {
				return err
			}
			if CheckoutClosedUnpaid(open, c.now()) {
				return c.expireGiftIfUnpaid(ctx, gift, token, nil)
			}
		}
		if order == nil || !order.Paid {
			if age < unpaidFastWindow {
				*delay = unpaidFastRetry
			} else {
				*delay = unpaidSlowRetry
			}
			return nil
		}
		checkout, err := c.provider.GetCheckout(ctx, gift.CheckoutID)
		if err != nil {
			return err
		}
		if err := requireCheckout(checkout, *gift, *buyer, false); err != nil {
			return err
		}
		clone := *gift
		clone.BuyerCustomerID = ptrString(checkout.CustomerID)
		if err := ValidateGiftOrder(*order, clone, *buyer, false); err != nil {
			return err
		}
		paidAt := c.now()
		fields := bson.M{
			"paidOrderId":     order.ID,
			"buyerCustomerId": order.CustomerID,
			"paidAt":          paidAt,
			"status":          GiftStatusPaymentReceived,
			"lastError":       "",
		}
		return c.updateGift(ctx, gift, token, fields)
	}

	recipient, err := c.store.FindUserByID(ctx, gift.RecipientID)
	if err != nil {
		return err
	}
	if recipient == nil {
		return errors.New("Gift recipient account changed or disappeared")
	}
	account := TwitchAccount(recipient)
	if account == nil || account.ID != gift.RecipientChannelID {
		return errors.New("Gift recipient account changed or disappeared")
	}

	if gift.DeliveredAt != nil {
		if gift.AnnouncedAt != nil || gift.AnnouncementStoppedAt != nil {
			return nil
		}
		if err := c.aliveGift(ctx, gift, token); err != nil {
			return err
		}
		if err := c.updateGift(ctx, gift, token, bson.M{"announcementAttempts": gift.AnnouncementAttempts + 1}); err != nil {
			return err
		}
		result := c.chat.Send(ctx, gift.RecipientChannelID, GiftAnnouncement(*gift, recipientLanguage(recipient)))
		if result.Error {
			if result.Type == "held_for_moderation" {
				stoppedAt := c.now()
				return c.updateGift(ctx, gift, token, bson.M{
					"announcementStoppedAt": stoppedAt,
					"lastError":             "Gift announcement held for moderation",
				})
			}
			return errors.New("Gift chat announcement failed")
		}
		announcedAt := c.now()
		fields := bson.M{
			"announcedAt": announcedAt,
			"lastError":   "",
		}
		if result.MessageID != "" {
			fields["announcementMessageId"] = result.MessageID
		}
		return c.updateGift(ctx, gift, token, fields)
	}

	if gift.FulfillmentCheckoutID == "" {
		pair, err := c.loadGiftPair(ctx, gift.ProductID)
		if err != nil {
			return err
		}
		if pair.FulfillmentProductID != gift.FulfillmentProductID || pair.BenefitID != gift.BenefitID ||
			pair.Offer.Credits != gift.Credits || pair.Offer.PriceAmount != gift.PriceAmount ||
			pair.Offer.PriceCurrency != gift.PriceCurrency {
			return errors.New("Gift pack configuration changed after purchase")
		}
		var checkout *GiftCheckout
		if gift.FulfillmentCreateStartedAt != nil {
			recovered, err := c.recoverGiftCheckout(ctx, gift.ID, gift.FulfillmentProductID, gift.RecipientID.Hex())
			if err != nil {
				return err
			}
			if recovered == nil {
				return errors.New("Gift fulfillment checkout creation is uncertain; reconciliation required")
			}
			checkout = recovered
		} else {
			buyer, err := c.store.FindUserByID(ctx, gift.BuyerID)
			if err != nil {
				return err
			}
			if buyer == nil {
				return errors.New("Gift buyer no longer exists")
			}
			paid, err := c.provider.GetOrder(ctx, gift.PaidOrderID)
			if err != nil {
				return err
			}
			if err := ValidateGiftOrder(paid, *gift, *buyer, false); err != nil {
				return err
			}
			if err := c.verifyGiftCustomer(ctx, *recipient); err != nil {
				return err
			}
			startedAt := c.now()
			if err := c.updateGift(ctx, gift, token, bson.M{
				"fulfillmentCreateStartedAt": startedAt,
				"status":                     GiftStatusDelivering,
			}); err != nil {
				return err
			}
			if err := c.aliveGift(ctx, gift, token); err != nil {
				return err
			}
			customer, err := customerPayload(*recipient)
			if err != nil {
				return err
			}
			body := map[string]any{
				"products":             []string{gift.FulfillmentProductID},
				"customer_id":          customer["customer_id"],
				"external_customer_id": customer["external_customer_id"],
				"customer_email":       customer["customer_email"],
				"customer_name":        customer["customer_name"],
				"allow_discount_codes": false,
				"metadata": map[string]any{
					"source":          GiftSourceFulfillment,
					"gift_id":         gift.ID,
					"parent_order_id": gift.PaidOrderID,
					"credits":         gift.Credits,
					"rollover":        true,
				},
			}
			created, err := c.provider.CreateCheckout(ctx, "gift-fulfillment:"+gift.ID, body)
			if err != nil {
				return err
			}
			checkout = &created
		}
		if err := requireCheckout(*checkout, *gift, *recipient, true); err != nil {
			return err
		}
		fields := bson.M{
			"fulfillmentCheckoutId": checkout.ID,
			"status":                GiftStatusDelivering,
			"lastError":             "",
		}
		if recipientCustomerID := ptrString(checkout.CustomerID); recipientCustomerID != "" {
			fields["recipientCustomerId"] = recipientCustomerID
		}
		return c.updateGift(ctx, gift, token, fields)
	}

	checkout, err := c.provider.GetCheckout(ctx, gift.FulfillmentCheckoutID)
	if err != nil {
		return err
	}
	if err := requireCheckout(checkout, *gift, *recipient, true); err != nil {
		return err
	}
	if checkout.Status == "open" {
		buyer, err := c.store.FindUserByID(ctx, gift.BuyerID)
		if err != nil {
			return err
		}
		if buyer == nil {
			return errors.New("Gift buyer no longer exists")
		}
		paid, err := c.provider.GetOrder(ctx, gift.PaidOrderID)
		if err != nil {
			return err
		}
		if err := ValidateGiftOrder(paid, *gift, *buyer, false); err != nil {
			return err
		}
		if err := c.aliveGift(ctx, gift, token); err != nil {
			return err
		}
		if checkout.ClientSecret == "" {
			return errors.New("Gift fulfillment checkout secret missing")
		}
		if err := c.provider.ConfirmCheckout(ctx, checkout.ClientSecret); err != nil {
			return err
		}
		return nil
	}
	if checkout.Status == "failed" || checkout.Status == "expired" {
		return errors.New("Gift fulfillment checkout failed or expired")
	}
	order, err := c.getGiftCheckoutOrder(ctx, gift.FulfillmentCheckoutID)
	if err != nil {
		return err
	}
	if order == nil || !order.Paid {
		return nil
	}
	if gift.RecipientCustomerID == "" && ptrString(checkout.CustomerID) != "" {
		if err := c.updateGift(ctx, gift, token, bson.M{
			"recipientCustomerId": ptrString(checkout.CustomerID),
		}); err != nil {
			return err
		}
	}
	if err := ValidateGiftOrder(*order, *gift, *recipient, true); err != nil {
		return err
	}
	if err := c.updateGift(ctx, gift, token, bson.M{"fulfillmentOrderId": order.ID}); err != nil {
		return err
	}
	grant, err := c.getGiftCreditGrant(ctx, order.ID, order.CustomerID, gift.BenefitID, gift.Credits)
	if err != nil {
		return err
	}
	if grant == nil {
		return nil
	}
	if err := c.refreshCredits(ctx, gift); err != nil {
		return err
	}
	deliveredAt := c.now()
	return c.updateGift(ctx, gift, token, bson.M{
		"grantId":     grant.ID,
		"deliveredAt": deliveredAt,
		"status":      GiftStatusDelivered,
		"lastError":   "",
	})
}
