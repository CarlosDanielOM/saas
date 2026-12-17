package gifts

import (
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// Collection and schema literals from credit_gift.schema.ts and the users
// schema. CreditGift is a Mongoose model named "CreditGift", whose collection
// is "creditgifts"; gifts are permanent receipts and must never be TTL-expired.
const (
	GiftCollection  = "creditgifts"
	UsersCollection = "users"

	// AICreditsMeterID is the Polar meter for permanent AI credits.
	AICreditsMeterID = "5103e79b-fd74-4ba8-a287-f95574f9addf"

	GiftStatusAwaitingPayment = "awaiting_payment"
	GiftStatusPaymentReceived = "payment_received"
	GiftStatusDelivering      = "delivering"
	GiftStatusDelivered       = "delivered"
	GiftStatusNeedsSupport    = "needs_support"
	GiftStatusExpired         = "expired"

	GiftSourcePurchase    = "dimabot_gift_purchase"
	GiftSourceFulfillment = "dimabot_gift_fulfillment"

	GiftBuyerAccountSenderID = "698614112"
)

// GiftPackPair binds one paid gift product to its zero-cost fulfillment
// product and the permanent credits that fulfillment grants.
type GiftPackPair struct {
	ProductID            string
	FulfillmentProductID string
	Credits              float64
}

// GiftPackPairs mirrors GIFT_PACK_PAIRS in credit_gift_provider.ts. Order is
// the catalog/check order.
var GiftPackPairs = []GiftPackPair{
	{
		ProductID:            "6e0c530d-affc-44be-a51b-e11453ef1fa7",
		FulfillmentProductID: "f14a61f4-a572-4c05-bf4e-1b013d0dc77a",
		Credits:              40_000,
	},
	{
		ProductID:            "815d0efe-1d23-4fca-8762-ae3a9253b0bc",
		FulfillmentProductID: "019b6291-80a0-4b31-bb09-feaaa9afe5eb",
		Credits:              250_000,
	},
	{
		ProductID:            "7d0d5f0e-102a-4255-abf3-6f379e2da4ce",
		FulfillmentProductID: "3f6010b6-4108-4bf9-ab83-b035eeed6962",
		Credits:              550_000,
	},
}

// GiftPackProductIDs returns the paid gift pack product IDs in catalog order.
// It returns a fresh slice so callers cannot mutate the shared catalog.
func GiftPackProductIDs() []string {
	ids := make([]string, len(GiftPackPairs))
	for i, pair := range GiftPackPairs {
		ids[i] = pair.ProductID
	}
	return ids
}

// GiftOffer is the public offer shape returned by the gift catalog and a
// checkout response. It never includes the internal fulfillment product ID.
type GiftOffer struct {
	ID            string  `json:"id"`
	Name          string  `json:"name"`
	Credits       float64 `json:"credits"`
	Rollover      bool    `json:"rollover"`
	PriceAmount   float64 `json:"priceAmount"`
	PriceCurrency string  `json:"priceCurrency"`
}

// GiftRecipient is the public recipient lookup shape. avatarUrl is always
// null in the baseline and must never expose email or private fields.
type GiftRecipient struct {
	ID          string `json:"id"`
	Login       string `json:"login"`
	DisplayName string `json:"displayName"`
	AvatarURL   any    `json:"avatarUrl"`
}

// GiftCatalog is the public catalog response.
type GiftCatalog struct {
	Offers []GiftOffer `json:"offers"`
}

// GiftView is the public buyer/recipient gift status response.
type GiftView struct {
	ID          string            `json:"id"`
	Status      string            `json:"status"`
	Recipient   GiftViewRecipient `json:"recipient"`
	Credits     float64           `json:"credits"`
	PaidAt      *string           `json:"paidAt"`
	DeliveredAt *string           `json:"deliveredAt"`
}

// GiftViewRecipient is the recipient summary embedded in a gift view.
type GiftViewRecipient struct {
	ID          string `json:"id"`
	Login       string `json:"login"`
	DisplayName string `json:"displayName"`
}

// CheckoutResponse is returned by createCreditGiftCheckout.
type CheckoutResponse struct {
	GiftID      string                `json:"giftId"`
	CheckoutID  string                `json:"checkoutId"`
	CheckoutURL string                `json:"checkoutUrl"`
	Offer       GiftOffer             `json:"offer"`
	Recipient   GiftCheckoutRecipient `json:"recipient"`
}

// GiftCheckoutRecipient is the recipient summary embedded in checkout state.
type GiftCheckoutRecipient struct {
	ID          string `json:"id"`
	Login       string `json:"login"`
	DisplayName string `json:"displayName"`
}

// GiftCheckoutRequest is the validated API request passed to
// CreateCreditGiftCheckout.
type GiftCheckoutRequest struct {
	User                 User
	ProductID            string
	RecipientID          string
	RequestID            string
	AcknowledgeNoRefunds bool
	SuccessURL           string
	ReturnURL            string
}

// User is the subset of a users document used by gifting. Accounts preserve
// document order.
type User struct {
	ID                bson.ObjectID
	Name              string
	Email             string
	Language          string
	PolarSHCustomerID string
	PlanTier          string
	PolarPlanEventAt  *time.Time
	PolarPlanEventKey string
	Accounts          []UserAccount
	TokenBalance      float64
	Raw               bson.M
}

// UserAccount is one accounts array entry. Only Twitch identity fields matter
// to gifting; unknown fields stay in Raw when present.
type UserAccount struct {
	Type string
	ID   string
	Name string
}

// TwitchAccount mirrors twitchAccount(user): the first twitch account that
// has both an id and a name (truthy in the baseline).
func TwitchAccount(user *User) *UserAccount {
	if user == nil {
		return nil
	}
	for i := range user.Accounts {
		account := &user.Accounts[i]
		if account.Type == "twitch" && account.ID != "" && account.Name != "" {
			return account
		}
	}
	return nil
}

// Gift is the full creditgifts document shape used by the worker. Optional
// fields are pointers or empty strings so existence checks stay exact.
type Gift struct {
	ID                         string
	BuyerID                    bson.ObjectID
	RecipientID                bson.ObjectID
	BuyerLogin                 string
	RecipientLogin             string
	RecipientName              string
	RecipientChannelID         string
	ProductID                  string
	FulfillmentProductID       string
	BenefitID                  string
	Credits                    float64
	PriceAmount                float64
	PriceCurrency              string
	Status                     string
	NoRefundsAcknowledgedAt    time.Time
	PurchaseCreateStartedAt    *time.Time
	CheckoutID                 string
	CheckoutURL                string
	PaidOrderID                string
	BuyerCustomerID            string
	PaidAt                     *time.Time
	FulfillmentCreateStartedAt *time.Time
	FulfillmentCheckoutID      string
	FulfillmentOrderID         string
	RecipientCustomerID        string
	GrantID                    string
	DeliveredAt                *time.Time
	ExpiredAt                  *time.Time
	AnnouncedAt                *time.Time
	AnnouncementMessageID      string
	AnnouncementStoppedAt      *time.Time
	AnnouncementAttempts       int64
	Attempts                   int64
	NextAttemptAt              time.Time
	LastError                  string
	LeaseToken                 string
	LeaseUntil                 *time.Time
	CreatedAt                  time.Time
	UpdatedAt                  time.Time
}

// GiftProduct is the Polar product response shape used by validateGiftPair.
type GiftProduct struct {
	ID          string             `json:"id"`
	Name        string             `json:"name"`
	IsArchived  bool               `json:"is_archived"`
	IsRecurring bool               `json:"is_recurring"`
	Visibility  string             `json:"visibility"`
	Prices      []GiftProductPrice `json:"prices"`
	Benefits    []GiftBenefit      `json:"benefits"`
}

// GiftProductPrice is one product price entry.
type GiftProductPrice struct {
	Type          string   `json:"type"`
	AmountType    string   `json:"amount_type"`
	PriceAmount   *float64 `json:"price_amount"`
	PriceCurrency string   `json:"price_currency"`
	IsArchived    bool     `json:"is_archived"`
}

// GiftBenefitProperties is the Polar meter_credit configuration.
type GiftBenefitProperties struct {
	MeterID  string   `json:"meter_id"`
	Units    *float64 `json:"units"`
	Rollover *bool    `json:"rollover"`
}

// GiftBenefit is one product benefit / grant benefit.
type GiftBenefit struct {
	ID         string                 `json:"id"`
	Type       string                 `json:"type"`
	IsDeleted  bool                   `json:"is_deleted"`
	Properties *GiftBenefitProperties `json:"properties"`
}

// ValidatedGiftPair is the result of validateGiftPair.
type ValidatedGiftPair struct {
	Offer                GiftOffer
	FulfillmentProductID string
	BenefitID            string
}

// GiftCheckout is the Polar checkout response shape.
type GiftCheckout struct {
	ID                 string         `json:"id"`
	URL                string         `json:"url"`
	ClientSecret       string         `json:"client_secret"`
	Status             string         `json:"status"`
	ProductID          *string        `json:"product_id"`
	CustomerID         *string        `json:"customer_id"`
	CustomerExternalID *string        `json:"customer_external_id"`
	Amount             *float64       `json:"amount"`
	DiscountAmount     *float64       `json:"discount_amount"`
	TotalAmount        *float64       `json:"total_amount"`
	Currency           string         `json:"currency"`
	Metadata           map[string]any `json:"metadata"`
	ExpiresAt          *string        `json:"expires_at"`
}

// GiftOrderCustomer is the embedded customer on a Polar order.
type GiftOrderCustomer struct {
	ID         string  `json:"id"`
	ExternalID *string `json:"external_id"`
}

// GiftOrder is the Polar order response shape.
type GiftOrder struct {
	ID             string            `json:"id"`
	Paid           bool              `json:"paid"`
	Status         string            `json:"status"`
	ProductID      string            `json:"product_id"`
	CheckoutID     *string           `json:"checkout_id"`
	SubscriptionID *string           `json:"subscription_id"`
	CustomerID     string            `json:"customer_id"`
	Customer       GiftOrderCustomer `json:"customer"`
	NetAmount      *float64          `json:"net_amount"`
	TotalAmount    *float64          `json:"total_amount"`
	DiscountAmount *float64          `json:"discount_amount"`
	RefundedAmount *float64          `json:"refunded_amount"`
	Currency       string            `json:"currency"`
	Metadata       map[string]any    `json:"metadata"`
}

// GiftGrant is the Polar benefit grant response shape. Polar's public REST
// intentionally returns empty internal grant properties, so validation reads
// the nested benefit properties and requires them to match the pack.
type GiftGrant struct {
	ID         string           `json:"id"`
	OrderID    *string          `json:"order_id"`
	CustomerID string           `json:"customer_id"`
	BenefitID  string           `json:"benefit_id"`
	IsGranted  bool             `json:"is_granted"`
	IsRevoked  bool             `json:"is_revoked"`
	GrantedAt  *string          `json:"granted_at"`
	Benefit    GiftGrantBenefit `json:"benefit"`
}

// GiftGrantBenefit is the nested benefit shape on a grant.
type GiftGrantBenefit struct {
	ID         string                 `json:"id"`
	Type       string                 `json:"type"`
	Properties *GiftBenefitProperties `json:"properties"`
}

// GiftPagination is Polar's pagination object.
type GiftPagination struct {
	MaxPage *float64 `json:"max_page"`
}

// GiftCheckoutPage is one page of GET /v1/checkouts/.
type GiftCheckoutPage struct {
	Items      []GiftCheckout `json:"items"`
	Pagination GiftPagination `json:"pagination"`
}

// GiftOrderPage is one page of GET /v1/orders/.
type GiftOrderPage struct {
	Items      []GiftOrder    `json:"items"`
	Pagination GiftPagination `json:"pagination"`
}

// GiftGrantPage is one page of GET /v1/benefit-grants/.
type GiftGrantPage struct {
	Items      []GiftGrant    `json:"items"`
	Pagination GiftPagination `json:"pagination"`
}

// CreditGiftRequestError mirrors CreditGiftRequestError in credit_gifts.ts.
type CreditGiftRequestError struct {
	Message    string
	StatusCode int
}

func (e *CreditGiftRequestError) Error() string {
	if e == nil {
		return ""
	}
	return e.Message
}

func requestError(message string, status int) *CreditGiftRequestError {
	if status <= 0 {
		status = 400
	}
	return &CreditGiftRequestError{Message: message, StatusCode: status}
}

// GiftProviderError mirrors GiftProviderError from credit_gift_provider.ts.
type GiftProviderError struct {
	Status int
}

func (e *GiftProviderError) Error() string {
	if e == nil {
		return ""
	}
	return "Gift provider request failed (" + itoa(e.Status) + ")"
}
