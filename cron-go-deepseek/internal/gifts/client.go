package gifts

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/domain"
	"dimacron/internal/platform"
)

var _ domain.CreditGiftsDeps = (*Client)(nil)

// Client is the concrete gifting feature boundary. New performs no I/O; Mongo,
// cache, HTTP/Twitch and Polar configuration are resolved on each call through
// env. It implements domain.CreditGiftsDeps and runs one bounded gift stage
// per ProcessCreditGift pass.
type Client struct {
	env            *platform.Env
	store          giftStore
	provider       giftProvider
	chat           chatSender
	refreshCredits func(context.Context, *Gift) error
}

// New returns a lazy gift client bound to env.
func New(env *platform.Env) *Client {
	if env == nil {
		env = &platform.Env{}
	}
	client := &Client{
		env:      env,
		store:    newMongoStore(env),
		provider: newPolarProvider(env),
		chat:     &twitchChat{env: env},
	}
	client.refreshCredits = client.refreshRecipientCredits
	return client
}

func (c *Client) vars() platform.Vars {
	if c != nil && c.env != nil && c.env.Vars != nil {
		return c.env.Vars
	}
	return platform.OSVars{}
}

func (c *Client) now() time.Time {
	if c != nil && c.env != nil && c.env.Clock != nil {
		return c.env.Clock.Now()
	}
	return time.Now()
}

func (c *Client) logError(ctx context.Context, message string, fields map[string]any) {
	if c == nil || c.env == nil || c.env.Log == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	_ = c.env.Log.Log(ctx, platform.LogLevelError, "credit-gifts", message, fields, platform.LogOptions{
		Destination: platform.LogDestinationConsole,
	})
}

func recipientView(user *User) (GiftRecipient, error) {
	account := TwitchAccount(user)
	if account == nil {
		return GiftRecipient{}, requestError("This account has no Twitch channel", 404)
	}
	return GiftRecipient{
		ID:          user.ID.Hex(),
		Login:       strings.ToLower(account.Name),
		DisplayName: account.Name,
		AvatarURL:   nil,
	}, nil
}

// FindGiftRecipient mirrors findGiftRecipient.
func (c *Client) FindGiftRecipient(ctx context.Context, login string) (GiftRecipient, error) {
	trimmed := strings.TrimSpace(login)
	trimmed = strings.TrimPrefix(trimmed, "@")
	normalized := strings.ToLower(trimmed)
	if !loginExactExpr.MatchString(normalized) {
		return GiftRecipient{}, requestError("Enter an exact Twitch channel name", 400)
	}
	user, err := c.store.FindUserByLogin(ctx, normalized)
	if err != nil {
		return GiftRecipient{}, err
	}
	if user == nil {
		return GiftRecipient{}, requestError("This channel does not have a bot account", 404)
	}
	return recipientView(user)
}

// SearchGiftRecipients mirrors searchGiftRecipients.
func (c *Client) SearchGiftRecipients(ctx context.Context, query string, buyer User) ([]GiftRecipient, error) {
	trimmed := strings.TrimSpace(query)
	trimmed = strings.TrimPrefix(trimmed, "@")
	normalized := strings.ToLower(trimmed)
	if !loginSearchExpr.MatchString(normalized) {
		return nil, requestError("Enter at least 3 characters of a Twitch channel name", 400)
	}
	users, err := c.store.SearchUsersByLogin(ctx, normalized, buyer.ID)
	if err != nil {
		return nil, err
	}
	recipients := make([]GiftRecipient, 0, len(users))
	for i := range users {
		view, err := recipientView(&users[i])
		if err != nil {
			return nil, err
		}
		recipients = append(recipients, view)
	}
	return recipients, nil
}

func giftView(gift *Gift) GiftView {
	if gift == nil {
		return GiftView{}
	}
	return GiftView{
		ID:     gift.ID,
		Status: gift.Status,
		Recipient: GiftViewRecipient{
			ID:          gift.RecipientID.Hex(),
			Login:       gift.RecipientLogin,
			DisplayName: gift.RecipientName,
		},
		Credits:     gift.Credits,
		PaidAt:      formatISO(gift.PaidAt),
		DeliveredAt: formatISO(gift.DeliveredAt),
	}
}

// GetCreditGift mirrors getCreditGift.
func (c *Client) GetCreditGift(ctx context.Context, id string, user User) (GiftView, error) {
	if !giftIDPattern.MatchString(id) {
		return GiftView{}, requestError("Gift not found", 404)
	}
	gift, err := c.store.FindGiftForUser(ctx, id, user.ID)
	if err != nil {
		return GiftView{}, err
	}
	if gift == nil {
		return GiftView{}, requestError("Gift not found", 404)
	}
	return giftView(gift), nil
}

func (c *Client) checkoutResponse(gift *Gift, pair ValidatedGiftPair, checkoutURL string) CheckoutResponse {
	return CheckoutResponse{
		GiftID:      gift.ID,
		CheckoutID:  gift.CheckoutID,
		CheckoutURL: checkoutURL,
		Offer: GiftOffer{
			ID:            gift.ProductID,
			Name:          pair.Offer.Name,
			Credits:       gift.Credits,
			Rollover:      true,
			PriceAmount:   gift.PriceAmount,
			PriceCurrency: gift.PriceCurrency,
		},
		Recipient: GiftCheckoutRecipient{
			ID:          gift.RecipientID.Hex(),
			Login:       gift.RecipientLogin,
			DisplayName: gift.RecipientName,
		},
	}
}

// CreateCreditGiftCheckout mirrors createCreditGiftCheckout: deterministic
// buyer/request _id reservation first, idempotent purchase checkout create,
// and bounded recovery when an earlier response was lost.
func (c *Client) CreateCreditGiftCheckout(ctx context.Context, request GiftCheckoutRequest) (CheckoutResponse, error) {
	if request.AcknowledgeNoRefunds != true {
		return CheckoutResponse{}, requestError("Confirm the recipient and gift refund policy", 400)
	}
	if !isUUID(request.RequestID) {
		return CheckoutResponse{}, requestError("Invalid gift purchase", 400)
	}
	recipientOID, err := bson.ObjectIDFromHex(request.RecipientID)
	if err != nil {
		return CheckoutResponse{}, requestError("Invalid gift purchase", 400)
	}
	validPack := false
	for _, pair := range GiftPackPairs {
		if pair.ProductID == request.ProductID {
			validPack = true
			break
		}
	}
	if !validPack {
		return CheckoutResponse{}, requestError("Invalid gift purchase", 400)
	}
	if request.User.ID.String() == request.RecipientID {
		return CheckoutResponse{}, requestError("Choose another channel to receive the gift", 400)
	}
	recipient, err := c.store.FindUserByID(ctx, recipientOID)
	if err != nil {
		return CheckoutResponse{}, err
	}
	if recipient == nil {
		return CheckoutResponse{}, requestError("Recipient account no longer exists", 404)
	}
	recipientInfo, err := recipientView(recipient)
	if err != nil {
		return CheckoutResponse{}, err
	}
	buyerAccount := TwitchAccount(&request.User)
	if buyerAccount == nil {
		return CheckoutResponse{}, requestError("A bot account is required", 403)
	}
	recipientAccount := TwitchAccount(recipient)
	hash := sha256.Sum256([]byte(request.User.ID.String() + ":" + strings.ToLower(request.RequestID)))
	id := hex.EncodeToString(hash[:])
	success, err := c.redirectURL(request.SuccessURL, "BILLING_SUCCESS_URL")
	if err != nil {
		return CheckoutResponse{}, err
	}
	query := success.Query()
	query.Set("gift_id", id)
	query.Set("gift", "return")
	success.RawQuery = query.Encode()
	back, err := c.redirectURL(request.ReturnURL, "BILLING_RETURN_URL")
	if err != nil {
		return CheckoutResponse{}, err
	}
	pair, err := c.loadGiftPair(ctx, request.ProductID)
	if err != nil {
		return CheckoutResponse{}, err
	}
	if err := c.verifyGiftCustomer(ctx, request.User); err != nil {
		return CheckoutResponse{}, err
	}
	if err := c.verifyGiftCustomer(ctx, *recipient); err != nil {
		return CheckoutResponse{}, err
	}
	now := c.now()
	setOnInsert := bson.M{
		"buyerId":                 request.User.ID,
		"recipientId":             recipient.ID,
		"buyerLogin":              strings.ToLower(buyerAccount.Name),
		"recipientLogin":          recipientInfo.Login,
		"recipientName":           recipientInfo.DisplayName,
		"recipientChannelId":      recipientAccount.ID,
		"productId":               pair.Offer.ID,
		"fulfillmentProductId":    pair.FulfillmentProductID,
		"benefitId":               pair.BenefitID,
		"credits":                 pair.Offer.Credits,
		"priceAmount":             pair.Offer.PriceAmount,
		"priceCurrency":           pair.Offer.PriceCurrency,
		"status":                  GiftStatusAwaitingPayment,
		"noRefundsAcknowledgedAt": now,
		"nextAttemptAt":           now,
	}
	if err := c.store.UpsertReservation(ctx, id, setOnInsert, now); err != nil {
		return CheckoutResponse{}, err
	}
	gift, err := c.store.FindGiftByID(ctx, id)
	if err != nil {
		return CheckoutResponse{}, err
	}
	if gift == nil {
		return CheckoutResponse{}, errors.New("Gift reservation missing")
	}
	if gift.ProductID != request.ProductID || gift.RecipientID.String() != request.RecipientID {
		return CheckoutResponse{}, requestError("A gift request cannot change recipient or pack; start a new gift", 409)
	}
	if gift.PaidAt != nil {
		return CheckoutResponse{}, requestError("This gift has already been paid for", 409)
	}
	if gift.Status == GiftStatusExpired {
		return CheckoutResponse{}, requestError("This gift checkout expired. Start a new gift.", 409)
	}
	if gift.CheckoutID != "" && gift.CheckoutURL != "" {
		return c.checkoutResponse(gift, pair, gift.CheckoutURL), nil
	}
	claimed, err := c.store.ClaimPurchaseCreate(ctx, id, now)
	if err != nil {
		return CheckoutResponse{}, err
	}
	var checkout *GiftCheckout
	if claimed {
		customer, err := customerPayload(request.User)
		if err != nil {
			return CheckoutResponse{}, err
		}
		createBody := map[string]any{
			"products":             []string{gift.ProductID},
			"customer_id":          customer["customer_id"],
			"external_customer_id": customer["external_customer_id"],
			"customer_email":       customer["customer_email"],
			"customer_name":        customer["customer_name"],
			"allow_discount_codes": false,
			"success_url":          success.String(),
			"return_url":           back.String(),
			"metadata": map[string]any{
				"source":               GiftSourcePurchase,
				"gift_id":              id,
				"recipient_id":         gift.RecipientID.String(),
				"credits":              gift.Credits,
				"rollover":             true,
				"no_automatic_refunds": true,
			},
		}
		created, err := c.provider.CreateCheckout(ctx, "gift-purchase:"+id, createBody)
		if err != nil {
			return CheckoutResponse{}, err
		}
		checkout = &created
	} else {
		recovered, err := c.recoverGiftCheckout(ctx, id, gift.ProductID, gift.BuyerID.Hex())
		if err != nil {
			return CheckoutResponse{}, err
		}
		if recovered == nil {
			return CheckoutResponse{}, requestError("Checkout is being prepared; retry this same gift shortly", 409)
		}
		checkout = recovered
	}
	if err := requireCheckout(*checkout, *gift, request.User, false); err != nil {
		return CheckoutResponse{}, err
	}
	if checkout.Status != "open" {
		return CheckoutResponse{}, requestError("This checkout is no longer open; check the gift delivery status", 409)
	}
	if err := c.store.SetPurchaseCheckout(ctx, id, checkout.ID, checkout.URL, ptrString(checkout.CustomerID), c.now()); err != nil {
		return CheckoutResponse{}, err
	}
	gift.CheckoutID = checkout.ID
	gift.CheckoutURL = checkout.URL
	return c.checkoutResponse(gift, pair, checkout.URL), nil
}

func (c *Client) acceptCreditGiftPaidOrder(ctx context.Context, orderID string) error {
	order, err := c.provider.GetOrder(ctx, orderID)
	if err != nil {
		return err
	}
	source, sourceOK := metadataString(order.Metadata, "source")
	giftID, giftOK := metadataString(order.Metadata, "gift_id")
	if !sourceOK || source != GiftSourcePurchase || !giftOK {
		return nil
	}
	gift, err := c.store.FindGiftByID(ctx, giftID)
	if err != nil {
		return err
	}
	if gift == nil {
		return errors.New("Gift reservation missing for paid order")
	}
	if gift.CheckoutID == "" {
		return nil
	}
	buyer, err := c.store.FindUserByID(ctx, gift.BuyerID)
	if err != nil {
		return err
	}
	if buyer == nil {
		return errors.New("Gift buyer no longer exists")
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
	if err := ValidateGiftOrder(order, clone, *buyer, false); err != nil {
		return err
	}
	return c.store.AcceptPaidOrder(ctx, gift.ID, order, c.now())
}
