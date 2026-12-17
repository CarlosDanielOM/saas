package gifts

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"dimacron/internal/platform"
	"dimacron/internal/polarhttp"
)

const (
	polarTimeout = 15 * time.Second
)

// giftProvider is the Polar business boundary used by the gifting service.
// The concrete polarProvider is the only implementation that performs HTTP.
type giftProvider interface {
	GetProduct(ctx context.Context, productID string) (GiftProduct, error)
	GetCustomer(ctx context.Context, customerID string) (map[string]any, error)
	GetCustomerState(ctx context.Context, customerID string) (map[string]any, error)
	CreateCheckout(ctx context.Context, idempotencyKey string, body map[string]any) (GiftCheckout, error)
	GetCheckout(ctx context.Context, checkoutID string) (GiftCheckout, error)
	ConfirmCheckout(ctx context.Context, clientSecret string) error
	ListCheckouts(ctx context.Context, productID, externalCustomerID string, page int) (GiftCheckoutPage, error)
	GetOrder(ctx context.Context, orderID string) (GiftOrder, error)
	ListOrders(ctx context.Context, checkoutID string) (GiftOrderPage, error)
	ListGrants(ctx context.Context, customerID string, page int) (GiftGrantPage, error)
}

type polarProvider struct {
	env *platform.Env
}

func newPolarProvider(env *platform.Env) *polarProvider {
	return &polarProvider{env: env}
}

func giftPolarBaseURL(vars platform.Vars) string {
	return polarhttp.BaseURL(vars)
}

// giftPolarRequest mirrors giftPolarRequest in credit_gift_provider.ts:
// redirect:error, a 15 second timeout, bearer auth, JSON bodies with
// unescaped UTF-8, non-2xx GiftProviderError statuses, and the exact
// connection/configuration error messages. It never logs provider bodies or
// paths that can contain checkout client secrets.
func giftPolarRequest(ctx context.Context, env *platform.Env, method, path string, body any, headers map[string]string, out any) error {
	var doer platform.Doer
	if env != nil {
		doer = env.HTTP
	}
	err := polarhttp.Do(ctx, polarhttp.Request{
		Method: method, Path: path, Body: body, Headers: headers, Out: out,
		Vars: envVars(env), Doer: doer, Timeout: polarTimeout,
		TokenError: "Gift provider is not configured", RejectRedirects: true,
	})
	if err == nil {
		return nil
	}
	var statusErr *polarhttp.StatusError
	if errors.As(err, &statusErr) {
		return &GiftProviderError{Status: statusErr.Status}
	}
	if polarhttp.IsConnectionError(err) {
		return errors.New("Gift provider connection interrupted")
	}
	return err
}

func (p *polarProvider) GetProduct(ctx context.Context, productID string) (GiftProduct, error) {
	var product GiftProduct
	err := giftPolarRequest(ctx, p.env, http.MethodGet, "/v1/products/"+encodeURIComponent(productID), nil, nil, &product)
	return product, err
}

func (p *polarProvider) GetCustomer(ctx context.Context, customerID string) (map[string]any, error) {
	var customer map[string]any
	err := giftPolarRequest(ctx, p.env, http.MethodGet, "/v1/customers/"+encodeURIComponent(customerID), nil, nil, &customer)
	if customer == nil {
		customer = map[string]any{}
	}
	return customer, err
}

func (p *polarProvider) GetCustomerState(ctx context.Context, customerID string) (map[string]any, error) {
	var state map[string]any
	err := giftPolarRequest(ctx, p.env, http.MethodGet, "/v1/customers/"+encodeURIComponent(customerID)+"/state", nil, nil, &state)
	if state == nil {
		state = map[string]any{}
	}
	return state, err
}

func (p *polarProvider) CreateCheckout(ctx context.Context, idempotencyKey string, body map[string]any) (GiftCheckout, error) {
	var checkout GiftCheckout
	headers := map[string]string{}
	if idempotencyKey != "" {
		headers["Idempotency-Key"] = idempotencyKey
	}
	err := giftPolarRequest(ctx, p.env, http.MethodPost, "/v1/checkouts/", body, headers, &checkout)
	return checkout, err
}

func (p *polarProvider) GetCheckout(ctx context.Context, checkoutID string) (GiftCheckout, error) {
	var checkout GiftCheckout
	err := giftPolarRequest(ctx, p.env, http.MethodGet, "/v1/checkouts/"+encodeURIComponent(checkoutID), nil, nil, &checkout)
	return checkout, err
}

func (p *polarProvider) ConfirmCheckout(ctx context.Context, clientSecret string) error {
	return giftPolarRequest(ctx, p.env, http.MethodPost, "/v1/checkouts/client/"+encodeURIComponent(clientSecret)+"/confirm", map[string]any{}, nil, nil)
}

func (p *polarProvider) ListCheckouts(ctx context.Context, productID, externalCustomerID string, page int) (GiftCheckoutPage, error) {
	query := url.Values{}
	query.Set("product_id", productID)
	query.Set("external_customer_id", externalCustomerID)
	query.Set("limit", "100")
	query.Set("page", strconv.Itoa(page))
	query.Set("sorting", "-created_at")
	var result GiftCheckoutPage
	err := giftPolarRequest(ctx, p.env, http.MethodGet, "/v1/checkouts/?"+query.Encode(), nil, nil, &result)
	return result, err
}

func (p *polarProvider) GetOrder(ctx context.Context, orderID string) (GiftOrder, error) {
	var order GiftOrder
	err := giftPolarRequest(ctx, p.env, http.MethodGet, "/v1/orders/"+encodeURIComponent(orderID), nil, nil, &order)
	return order, err
}

func (p *polarProvider) ListOrders(ctx context.Context, checkoutID string) (GiftOrderPage, error) {
	query := url.Values{}
	query.Set("checkout_id", checkoutID)
	query.Set("limit", "2")
	var result GiftOrderPage
	err := giftPolarRequest(ctx, p.env, http.MethodGet, "/v1/orders/?"+query.Encode(), nil, nil, &result)
	return result, err
}

func (p *polarProvider) ListGrants(ctx context.Context, customerID string, page int) (GiftGrantPage, error) {
	query := url.Values{}
	query.Set("customer_id", customerID)
	query.Set("limit", "100")
	query.Set("page", strconv.Itoa(page))
	query.Set("sorting", "-created_at")
	var result GiftGrantPage
	err := giftPolarRequest(ctx, p.env, http.MethodGet, "/v1/benefit-grants/?"+query.Encode(), nil, nil, &result)
	return result, err
}

// ValidateGiftPair mirrors validateGiftPair: the paid product has no benefits,
// the free fulfillment product has exactly one permanent meter credit
// benefit for the configured pack, and prices/visibility are well formed.
func ValidateGiftPair(paid, free GiftProduct) (ValidatedGiftPair, error) {
	var pair *GiftPackPair
	for i := range GiftPackPairs {
		candidate := &GiftPackPairs[i]
		if candidate.ProductID == paid.ID && candidate.FulfillmentProductID == free.ID {
			pair = candidate
			break
		}
	}
	if pair == nil || paid.IsArchived || free.IsArchived || paid.IsRecurring || free.IsRecurring ||
		paid.Visibility == "draft" || free.Visibility == "draft" {
		return ValidatedGiftPair{}, errors.New("Gift pack is unavailable")
	}
	filterPrices := func(product GiftProduct) []GiftProductPrice {
		out := make([]GiftProductPrice, 0, len(product.Prices))
		for _, price := range product.Prices {
			if price.Type == "one_time" && price.AmountType == "fixed" && !price.IsArchived {
				out = append(out, price)
			}
		}
		return out
	}
	purchasePrices := filterPrices(paid)
	deliveryPrices := filterPrices(free)
	if len(purchasePrices) != 1 || len(deliveryPrices) != 1 ||
		purchasePrices[0].PriceAmount == nil || !isSafeInteger(*purchasePrices[0].PriceAmount) ||
		*purchasePrices[0].PriceAmount <= 0 || purchasePrices[0].PriceCurrency == "" ||
		deliveryPrices[0].PriceAmount == nil || *deliveryPrices[0].PriceAmount != 0 ||
		strings.ToLower(deliveryPrices[0].PriceCurrency) != strings.ToLower(purchasePrices[0].PriceCurrency) ||
		len(paid.Benefits) != 0 || len(free.Benefits) != 1 {
		return ValidatedGiftPair{}, errors.New("Gift pack prices or benefits are invalid")
	}
	benefit := free.Benefits[0]
	if benefit.ID == "" || benefit.Type != "meter_credit" || benefit.IsDeleted ||
		benefit.Properties == nil || benefit.Properties.MeterID != AICreditsMeterID ||
		benefit.Properties.Units == nil || *benefit.Properties.Units != pair.Credits ||
		benefit.Properties.Rollover == nil || *benefit.Properties.Rollover != true {
		return ValidatedGiftPair{}, errors.New("Gift pack must grant the configured permanent credits")
	}
	name := strings.TrimSpace(paid.Name)
	if name == "" {
		name = "Gift credits"
	}
	return ValidatedGiftPair{
		Offer: GiftOffer{
			ID:            paid.ID,
			Name:          name,
			Credits:       pair.Credits,
			Rollover:      true,
			PriceAmount:   *purchasePrices[0].PriceAmount,
			PriceCurrency: strings.ToLower(purchasePrices[0].PriceCurrency),
		},
		FulfillmentProductID: free.ID,
		BenefitID:            benefit.ID,
	}, nil
}

func (c *Client) loadGiftPair(ctx context.Context, productID string) (ValidatedGiftPair, error) {
	var pair *GiftPackPair
	for i := range GiftPackPairs {
		if GiftPackPairs[i].ProductID == productID {
			pair = &GiftPackPairs[i]
			break
		}
	}
	if pair == nil {
		return ValidatedGiftPair{}, errors.New("Unknown gift pack")
	}
	paid, err := c.provider.GetProduct(ctx, pair.ProductID)
	if err != nil {
		return ValidatedGiftPair{}, err
	}
	free, err := c.provider.GetProduct(ctx, pair.FulfillmentProductID)
	if err != nil {
		return ValidatedGiftPair{}, err
	}
	return ValidateGiftPair(paid, free)
}

// LoadGiftPair exports loadGiftPair for API callers.
func (c *Client) LoadGiftPair(ctx context.Context, productID string) (ValidatedGiftPair, error) {
	return c.loadGiftPair(ctx, productID)
}

// RecoverGiftCheckout exports recoverGiftCheckout for API callers.
func (c *Client) RecoverGiftCheckout(ctx context.Context, giftID, productID, userID string) (*GiftCheckout, error) {
	return c.recoverGiftCheckout(ctx, giftID, productID, userID)
}

// GetGiftCheckoutOrder exports getGiftCheckoutOrder for reconciliation.
func (c *Client) GetGiftCheckoutOrder(ctx context.Context, checkoutID string) (*GiftOrder, error) {
	return c.getGiftCheckoutOrder(ctx, checkoutID)
}

// GetGiftCreditGrant exports getGiftCreditGrant for reconciliation.
func (c *Client) GetGiftCreditGrant(ctx context.Context, orderID, customerID, benefitID string, credits float64) (*GiftGrant, error) {
	return c.getGiftCreditGrant(ctx, orderID, customerID, benefitID, credits)
}

// GetGiftPackCatalog loads and validates every configured gift pack.
func (c *Client) GetGiftPackCatalog(ctx context.Context) (GiftCatalog, error) {
	offers := make([]GiftOffer, 0, len(GiftPackPairs))
	for _, pair := range GiftPackPairs {
		loaded, err := c.loadGiftPair(ctx, pair.ProductID)
		if err != nil {
			return GiftCatalog{}, err
		}
		offers = append(offers, loaded.Offer)
	}
	return GiftCatalog{Offers: offers}, nil
}

// recoverGiftCheckout mirrors recoverGiftCheckout: a bounded five-page scan
// that never turns an ambiguous create into a second create.
func (c *Client) recoverGiftCheckout(ctx context.Context, giftID, productID, userID string) (*GiftCheckout, error) {
	matches := make([]GiftCheckout, 0)
	for page := 1; page <= 5; page++ {
		result, err := c.provider.ListCheckouts(ctx, productID, userID, page)
		if err != nil {
			return nil, err
		}
		for _, item := range result.Items {
			if value, ok := metadataString(item.Metadata, "gift_id"); ok && value == giftID {
				matches = append(matches, item)
			}
		}
		if result.Pagination.MaxPage != nil && float64(page) >= *result.Pagination.MaxPage {
			if len(matches) > 1 {
				return nil, errors.New("Multiple gift checkouts require support")
			}
			if len(matches) == 0 {
				return nil, nil
			}
			return &matches[0], nil
		}
	}
	return nil, errors.New("Gift checkout recovery requires support")
}

// getGiftCheckoutOrder mirrors getGiftCheckoutOrder.
func (c *Client) getGiftCheckoutOrder(ctx context.Context, checkoutID string) (*GiftOrder, error) {
	result, err := c.provider.ListOrders(ctx, checkoutID)
	if err != nil {
		return nil, err
	}
	if len(result.Items) > 1 {
		return nil, errors.New("Multiple gift orders require support")
	}
	if len(result.Items) == 0 {
		return nil, nil
	}
	return &result.Items[0], nil
}

// getGiftCreditGrant mirrors getGiftCreditGrant: only a granted, unrevoked,
// confirmed permanent meter_credit grant for the expected order, customer,
// benefit and units counts as delivered.
func (c *Client) getGiftCreditGrant(ctx context.Context, orderID, customerID, benefitID string, credits float64) (*GiftGrant, error) {
	for page := 1; page <= 5; page++ {
		result, err := c.provider.ListGrants(ctx, customerID, page)
		if err != nil {
			return nil, err
		}
		for i := range result.Items {
			grant := &result.Items[i]
			if grant.OrderID == nil || *grant.OrderID != orderID ||
				grant.CustomerID != customerID || grant.BenefitID != benefitID {
				continue
			}
			if grant.IsRevoked {
				return nil, errors.New("Gift credit grant was revoked")
			}
			if !grant.IsGranted {
				return nil, nil
			}
			validGrantedAt := grant.GrantedAt != nil && isValidJSTime(*grant.GrantedAt)
			if !validGrantedAt || grant.Benefit.ID != benefitID || grant.Benefit.Type != "meter_credit" ||
				grant.Benefit.Properties == nil || grant.Benefit.Properties.MeterID != AICreditsMeterID ||
				grant.Benefit.Properties.Units == nil || *grant.Benefit.Properties.Units != credits ||
				grant.Benefit.Properties.Rollover == nil || !*grant.Benefit.Properties.Rollover {
				return nil, errors.New("Gift grant permanent credit confirmation is missing")
			}
			return grant, nil
		}
		if result.Pagination.MaxPage != nil && float64(page) >= *result.Pagination.MaxPage {
			return nil, nil
		}
	}
	return nil, errors.New("Gift credit grant lookup requires support")
}

func isSafeInteger(value float64) bool {
	if math.IsNaN(value) || math.IsInf(value, 0) || math.Trunc(value) != value {
		return false
	}
	return math.Abs(value) <= 9007199254740991
}

func envVars(env *platform.Env) platform.Vars {
	if env != nil && env.Vars != nil {
		return env.Vars
	}
	return platform.OSVars{}
}

// marshalJSON matches JSON.stringify's unescaped HTML characters and emits
// native UTF-8 bytes without UTF-16 surrogate emulation.
func marshalJSON(value any) ([]byte, error) {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// encodeURIComponent percent-encodes UTF-8 bytes and keeps the unreserved set
// including !'()* that encodeURIComponent does not escape.
func encodeURIComponent(value string) string {
	const hexDigits = "0123456789ABCDEF"
	var out strings.Builder
	for i := 0; i < len(value); i++ {
		ch := value[i]
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') ||
			ch == '-' || ch == '_' || ch == '.' || ch == '!' || ch == '~' || ch == '*' || ch == '\'' || ch == '(' || ch == ')' {
			out.WriteByte(ch)
			continue
		}
		out.WriteByte('%')
		out.WriteByte(hexDigits[ch>>4])
		out.WriteByte(hexDigits[ch&0x0f])
	}
	return out.String()
}

func metadataString(metadata map[string]any, key string) (string, bool) {
	if metadata == nil {
		return "", false
	}
	value, ok := metadata[key]
	if !ok {
		return "", false
	}
	text, ok := value.(string)
	return text, ok
}

func ptrString(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func itoa(value int) string {
	return strconv.Itoa(value)
}

func newUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		now := time.Now().UnixNano()
		for i := 0; i < 8; i++ {
			b[i] = byte(now >> (8 * i))
		}
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}
