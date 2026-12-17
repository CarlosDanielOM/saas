package gifts

import (
	"context"
	"errors"
	"net/url"
	"regexp"
	"strings"
	"time"

	"dimacron/internal/doc"
)

var (
	uuidV4Pattern   = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	giftIDPattern   = regexp.MustCompile(`^[a-f0-9]{64}$`)
	loginExactExpr  = regexp.MustCompile(`^[a-z0-9_]{1,25}$`)
	loginSearchExpr = regexp.MustCompile(`^[a-z0-9_]{3,25}$`)
)

func isUUID(value string) bool {
	return uuidV4Pattern.MatchString(value)
}

func jsTruthy(value any) bool {
	switch v := value.(type) {
	case nil:
		return false
	case bool:
		return v
	case string:
		return v != ""
	case float64:
		return v != 0 && v == v
	case float32:
		return v != 0 && v == v
	case int:
		return v != 0
	case int8:
		return v != 0
	case int16:
		return v != 0
	case int32:
		return v != 0
	case int64:
		return v != 0
	case uint:
		return v != 0
	case uint8:
		return v != 0
	case uint16:
		return v != 0
	case uint32:
		return v != 0
	case uint64:
		return v != 0
	default:
		return true
	}
}

func truthyStringPtr(value *string) bool {
	return value != nil && *value != ""
}

func pointerStringEqual(value *string, expected string) bool {
	return value != nil && *value == expected
}

func numberPtrEqual(value *float64, expected float64) bool {
	return value != nil && *value == expected
}

func numberPtrNotEqual(value *float64, expected float64) bool {
	if value == nil {
		return true
	}
	return *value != expected
}

func numberPtrLteZero(value *float64) bool {
	if value == nil {
		return false
	}
	return *value <= 0
}

func parseJSTime(value string) (time.Time, bool) {
	text := strings.TrimSpace(value)
	if text == "" {
		return time.Time{}, false
	}
	layouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02T15:04:05.999999999Z0700",
		"2006-01-02 15:04:05Z07:00",
		"2006-01-02 15:04:05",
		"2006-01-02",
		"2006-01",
		"2006",
	}
	for _, layout := range layouts {
		if parsed, err := time.Parse(layout, text); err == nil {
			return parsed, true
		}
	}
	return time.Time{}, false
}

func isValidJSTime(value string) bool {
	_, ok := parseJSTime(value)
	return ok
}

// customerPayload mirrors customerPayload in credit_gifts.ts.
func customerPayload(user User) (map[string]any, error) {
	if !isUUID(user.PolarSHCustomerID) {
		return nil, requestError("This billing account is not ready. Please sign in again or contact support.", 409)
	}
	return map[string]any{
		"customer_id":          user.PolarSHCustomerID,
		"external_customer_id": user.ID.Hex(),
		"customer_email":       user.Email,
		"customer_name":        user.Name,
	}, nil
}

// verifyGiftCustomer refuses payment until the Polar customer exists and is
// linked to this exact local account and not deleted.
func (c *Client) verifyGiftCustomer(ctx context.Context, user User) error {
	if _, err := customerPayload(user); err != nil {
		return err
	}
	customer, err := c.provider.GetCustomer(ctx, user.PolarSHCustomerID)
	if err != nil {
		return err
	}
	id, _ := doc.Get(customer, "id").(string)
	deleted := doc.Get(customer, "deleted_at")
	external := doc.Get(customer, "external_id")
	externalMatches := false
	if text, ok := external.(string); ok && text == user.ID.Hex() {
		externalMatches = true
	}
	if id != user.PolarSHCustomerID || jsTruthy(deleted) || (jsTruthy(external) && !externalMatches) {
		return requestError("This billing account needs support before it can receive or buy gifts.", 409)
	}
	return nil
}

// requireCheckout mirrors requireCheckout: checkout identity, ownership,
// metadata, exact pack price and zero-cost free fulfillment are all pinned.
func requireCheckout(checkout GiftCheckout, gift Gift, user User, fulfillment bool) error {
	productID := gift.ProductID
	source := GiftSourcePurchase
	if fulfillment {
		productID = gift.FulfillmentProductID
		source = GiftSourceFulfillment
	}
	linkedCustomer := ""
	if isUUID(user.PolarSHCustomerID) {
		linkedCustomer = user.PolarSHCustomerID
	}
	externalID := ptrString(checkout.CustomerExternalID)
	customerID := ptrString(checkout.CustomerID)
	ownerMatches := (checkout.CustomerExternalID != nil && *checkout.CustomerExternalID == user.ID.Hex()) ||
		(externalID == "" && linkedCustomer != "" && checkout.CustomerID != nil && customerID == linkedCustomer)
	metadataGiftID, giftOK := metadataString(checkout.Metadata, "gift_id")
	metadataSource, sourceOK := metadataString(checkout.Metadata, "source")
	if checkout.ID == "" || checkout.ProductID == nil || *checkout.ProductID != productID ||
		!ownerMatches || !giftOK || metadataGiftID != gift.ID || !sourceOK || metadataSource != source {
		return errors.New("Gift checkout identity mismatch")
	}
	expectedAmount := gift.PriceAmount
	if fulfillment {
		expectedAmount = 0
	}
	if !numberPtrEqual(checkout.Amount, expectedAmount) ||
		numberPtrNotEqual(checkout.DiscountAmount, 0) ||
		checkout.Currency != gift.PriceCurrency {
		return errors.New("Gift checkout price changed")
	}
	if fulfillment && (!numberPtrEqual(checkout.TotalAmount, 0) || checkout.Currency != gift.PriceCurrency) {
		return errors.New("Gift fulfillment must be free")
	}
	if fulfillment {
		parentOrderID, ok := metadataString(checkout.Metadata, "parent_order_id")
		if !ok || parentOrderID != gift.PaidOrderID {
			return errors.New("Gift fulfillment parent changed")
		}
	}
	return nil
}

// ValidateGiftOrder mirrors validateGiftOrder for both the paid buyer order
// and the zero-cost recipient fulfillment order.
func ValidateGiftOrder(order GiftOrder, gift Gift, user User, fulfillment bool) error {
	customer := gift.BuyerCustomerID
	checkoutID := gift.CheckoutID
	productID := gift.ProductID
	source := GiftSourcePurchase
	if fulfillment {
		customer = gift.RecipientCustomerID
		checkoutID = gift.FulfillmentCheckoutID
		productID = gift.FulfillmentProductID
		source = GiftSourceFulfillment
	}
	ownerMatches := (order.Customer.ExternalID != nil && *order.Customer.ExternalID == user.ID.Hex()) ||
		(!truthyStringPtr(order.Customer.ExternalID) && isUUID(user.PolarSHCustomerID) && order.CustomerID == user.PolarSHCustomerID)
	metadataGiftID, giftOK := metadataString(order.Metadata, "gift_id")
	metadataSource, sourceOK := metadataString(order.Metadata, "source")
	identityMismatch := !order.Paid || order.Status != "paid" || truthyStringPtr(order.SubscriptionID) ||
		numberPtrNotEqual(order.RefundedAmount, 0) || numberPtrNotEqual(order.DiscountAmount, 0) ||
		!pointerStringEqual(order.CheckoutID, checkoutID) || order.ProductID != productID ||
		order.CustomerID != customer || order.Customer.ID != customer || !ownerMatches ||
		order.Currency != gift.PriceCurrency || !giftOK || metadataGiftID != gift.ID ||
		!sourceOK || metadataSource != source
	if fulfillment {
		identityMismatch = identityMismatch || numberPtrNotEqual(order.TotalAmount, 0)
	} else {
		identityMismatch = identityMismatch || numberPtrLteZero(order.TotalAmount)
	}
	if identityMismatch {
		return errors.New("Gift paid order identity or payment mismatch")
	}
	if fulfillment {
		parentOrderID, ok := metadataString(order.Metadata, "parent_order_id")
		if !ok || parentOrderID != gift.PaidOrderID {
			return errors.New("Gift parent order mismatch")
		}
	}
	if !fulfillment && gift.PaidOrderID != "" && order.ID != gift.PaidOrderID {
		return errors.New("Gift paid order changed")
	}
	if fulfillment && gift.FulfillmentOrderID != "" && order.ID != gift.FulfillmentOrderID {
		return errors.New("Gift fulfillment order changed")
	}
	return nil
}

// CheckoutClosedUnpaid mirrors checkoutClosedUnpaid. Polar keeps a checkout
// open for 24 hours; an open/failed checkout an hour past its own expiry can
// no longer be paid, while confirmed/succeeded may still be creating an order.
func CheckoutClosedUnpaid(checkout GiftCheckout, now time.Time) bool {
	if checkout.Status == "expired" {
		return true
	}
	if checkout.ExpiresAt == nil || *checkout.ExpiresAt == "" {
		return false
	}
	expires, ok := parseJSTime(*checkout.ExpiresAt)
	if !ok {
		return false
	}
	return (checkout.Status == "open" || checkout.Status == "failed") &&
		expires.Before(now.Add(-60*time.Minute))
}

// redirectURL mirrors redirectUrl: HTTPS only, no embedded credentials, and
// only allowlisted redirect hosts for billing return URLs.
func (c *Client) redirectURL(raw, fallbackEnv string) (*url.URL, error) {
	vars := c.vars()
	value := raw
	if value == "" {
		value = vars.Get(fallbackEnv)
	}
	if value == "" {
		value = "https://domdimabot.com"
	}
	parsed, err := url.Parse(value)
	if err != nil {
		return nil, requestError("Invalid return URL", 400)
	}
	if !strings.EqualFold(parsed.Scheme, "https") {
		return nil, requestError("Invalid return URL", 400)
	}
	if parsed.User != nil {
		password, _ := parsed.User.Password()
		if parsed.User.Username() != "" || password != "" {
			return nil, requestError("Invalid return URL", 400)
		}
	}
	hostsRaw := vars.Get("BILLING_ALLOWED_REDIRECT_HOSTS")
	if hostsRaw == "" {
		hostsRaw = "domdimabot.com,www.domdimabot.com"
	}
	allowed := make(map[string]bool)
	for _, entry := range strings.Split(hostsRaw, ",") {
		host := strings.ToLower(strings.TrimSpace(entry))
		if host != "" {
			allowed[host] = true
		}
	}
	hostname := strings.ToLower(parsed.Hostname())
	if hostname == "" {
		return nil, requestError("Invalid return URL", 400)
	}
	host := hostname
	if port := parsed.Port(); port != "" && port != "443" {
		host += ":" + port
	}
	if !allowed[host] {
		return nil, requestError("Invalid return URL", 400)
	}
	return parsed, nil
}

func formatISO(value *time.Time) *string {
	if value == nil {
		return nil
	}
	text := value.UTC().Format("2006-01-02T15:04:05.000Z")
	return &text
}
