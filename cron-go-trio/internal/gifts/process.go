package gifts

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/polar"
	"dimacron/internal/twitch"
)

const (
	unpaidFastWindow = 30 * time.Minute // poll every 30 s while the buyer is likely paying
	noCheckoutExpiry = 48 * time.Hour   // a reservation without a checkout can never be paid
	heldMessage      = "Gift announcement held for moderation"
)

var errLeaseLost = errors.New("Gift processing lease lost")

type ChatResult = twitch.ChatResult

// SendChat sends plain text as the bot; failures are results, not errors.
type SendChat func(ctx context.Context, channelID, message string) ChatResult

// Processor runs one bounded stage of one gift per call.
type Processor struct {
	Env      *core.Env
	Store    Store
	Provider Provider
	Now      func() time.Time
	Token    func() string
	SendChat SendChat
	// Refresh links the recipient's customer, drops the cached snapshot and
	// re-reads the real meter (never a fabricated local balance).
	Refresh func(ctx context.Context, g *Gift) error
	Log     core.Logger
}

// Result reports a claimed gift and whether its stage failed (recorded).
type Result struct{ Processed, Failed bool }

// NewUUID is crypto.randomUUID.
func NewUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

type run struct {
	p     *Processor
	g     *Gift
	token string
	delay time.Duration
}

func (r *run) now() time.Time { return polar.Millis(r.p.Now()) }

func (r *run) update(ctx context.Context, p Patch) error {
	ok, err := r.p.Store.Update(ctx, r.g.ID, r.token, p)
	if err != nil {
		return err
	}
	if !ok {
		return errLeaseLost
	}
	r.g.Apply(p)
	return nil
}

func (r *run) alive(ctx context.Context) error {
	ok, err := r.p.Store.Alive(ctx, r.g.ID, r.token)
	if err != nil {
		return err
	}
	if !ok {
		return errLeaseLost
	}
	return nil
}

// RetryDelay is the stage failure backoff: 15 s doubling, capped at 30 minutes.
func RetryDelay(attempts int) time.Duration {
	return min(30*time.Minute, 15*time.Second<<min(attempts-1, 7))
}

// ProcessOne ports processCreditGift. A stage failure is recorded on the gift
// and reported as Failed; an error means bookkeeping itself failed.
func (p *Processor) ProcessOne(ctx context.Context) (Result, error) {
	token := p.Token()
	g, err := p.Store.Claim(ctx, polar.Millis(p.Now()), token)
	if err != nil || g == nil {
		return Result{}, err
	}
	finish := core.BeginWorkerItem(p.Env, g.NextAttemptAt)
	r := &run{p: p, g: g, token: token, delay: 5 * time.Second}
	res := Result{Processed: true}
	var failure error
	if stageErr := r.stage(ctx); stageErr != nil {
		res.Failed = true
		message := stageErr.Error()
		if p.Log != nil {
			p.Log.Error("Credit gift processing failed", core.Fields{"giftId": g.ID, "stage": g.Status, "error": message})
		}
		attempts := g.Attempts + 1
		r.delay = RetryDelay(attempts)
		patch := set("attempts", int32(attempts), "lastError", message)
		if !g.DeliveredAt.IsZero() {
			if g.AnnouncementAttempts >= 5 {
				patch = append(patch, set("announcementStoppedAt", r.now())...)
			}
		} else if attempts >= 5 && !g.PaidAt.IsZero() {
			// Only received money can need support; unpaid gifts keep retrying
			// until paid or expired.
			patch = append(patch, set("status", StatusNeedsSupport)...)
		}
		failure = r.update(ctx, patch)
	}
	// The paid-order consumer records payment without the lease; deliver
	// promptly instead of keeping the unpaid polling delay.
	if g.PaidAt.IsZero() {
		if paid, err := p.Store.Paid(ctx, g.ID); err == nil && paid {
			r.delay = time.Second
		}
	}
	if err := p.Store.Release(ctx, g.ID, token, r.now().Add(r.delay)); err != nil {
		failure = err
	}
	if res.Failed {
		finish(core.ErrPassFailed)
		if failure == nil && g.Status != StatusNeedsSupport && g.AnnouncementStoppedAt.IsZero() {
			core.WorkerRetry(p.Env)
		}
	} else {
		finish(failure)
	}
	return res, failure
}

func (r *run) buyer(ctx context.Context) (*polar.User, error) {
	u, err := r.p.Store.User(ctx, r.g.BuyerID)
	if err != nil {
		return nil, err
	}
	if u == nil {
		return nil, errors.New("Gift buyer no longer exists")
	}
	return u, nil
}

func (r *run) checkout(ctx context.Context, id string) (polar.Value, error) {
	return get(ctx, r.p.Provider, "/v1/checkouts/"+id)
}

func (r *run) stage(ctx context.Context) error {
	if r.g.PaidAt.IsZero() {
		return r.unpaid(ctx)
	}
	g := r.g
	recipient, err := r.p.Store.User(ctx, g.RecipientID)
	if err != nil {
		return err
	}
	if recipient == nil {
		return errors.New("Gift recipient account changed or disappeared")
	}
	if account, ok := recipient.TwitchAccount(); !ok || account.ID != g.RecipientChannelID {
		return errors.New("Gift recipient account changed or disappeared")
	}
	if !g.DeliveredAt.IsZero() {
		return r.announce(ctx, recipient)
	}
	if g.FulfillmentCheckoutID == "" {
		return r.createFulfillment(ctx, recipient)
	}
	return r.fulfill(ctx, recipient)
}

// unpaid: before payment only the buyer and the checkout matter.
func (r *run) unpaid(ctx context.Context) error {
	g := r.g
	buyer, err := r.buyer(ctx)
	if err != nil {
		return err
	}
	age := r.p.Now().Sub(g.CreatedAt)
	// Never over a payment: the paid-order consumer records paidAt without the
	// lease, so the write re-checks it.
	expire := func(noCheckout bool) error {
		patch := set("status", StatusExpired, "expiredAt", r.now(), "lastError", "")
		ok, err := r.p.Store.Expire(ctx, g.ID, r.token, patch, noCheckout)
		if err == nil && ok {
			g.Apply(patch)
		}
		return err
	}
	if g.CheckoutID == "" {
		var recovered *polar.Value
		if !g.PurchaseCreateStartedAt.IsZero() {
			if recovered, err = RecoverCheckout(ctx, r.p.Provider, g.ID, g.ProductID, g.BuyerID.Hex()); err != nil {
				return err
			}
		}
		if recovered == nil {
			if age > noCheckoutExpiry {
				return expire(true)
			}
			r.delay = time.Minute
			return nil
		}
		if err := RequireCheckout(*recovered, g, buyer, false); err != nil {
			return err
		}
		if err := r.update(ctx, set("checkoutId", recovered.Get("id").String(), "buyerCustomerId", undefinedIfEmpty(truthyText(recovered.Get("customer_id"))))); err != nil {
			return err
		}
	}
	order, err := CheckoutOrder(ctx, r.p.Provider, g.CheckoutID)
	if err != nil {
		return err
	}
	if order == nil {
		open, err := r.checkout(ctx, g.CheckoutID)
		if err != nil {
			return err
		}
		if err := RequireCheckout(open, g, buyer, false); err != nil {
			return err
		}
		if CheckoutClosedUnpaid(open, r.p.Now()) {
			return expire(false)
		}
	}
	if order == nil || !order.Get("paid").Truthy() {
		r.delay = 5 * time.Minute
		if age < unpaidFastWindow {
			r.delay = 30 * time.Second
		}
		return nil
	}
	checkout, err := r.checkout(ctx, g.CheckoutID)
	if err != nil {
		return err
	}
	if err := RequireCheckout(checkout, g, buyer, false); err != nil {
		return err
	}
	view := *g
	view.BuyerCustomerID = truthyText(checkout.Get("customer_id"))
	if err := ValidateOrder(*order, &view, buyer, false); err != nil {
		return err
	}
	return r.update(ctx, set("paidOrderId", order.Get("id").String(), "buyerCustomerId", textOrUndefined(order.Get("customer_id")),
		"paidAt", r.now(), "status", StatusPaymentReceived, "lastError", ""))
}

// announce posts the thank-you once; Helix chat works in offline channels too.
func (r *run) announce(ctx context.Context, recipient *polar.User) error {
	g := r.g
	if !g.AnnouncedAt.IsZero() || !g.AnnouncementStoppedAt.IsZero() {
		return nil
	}
	if err := r.alive(ctx); err != nil {
		return err
	}
	if err := r.update(ctx, set("announcementAttempts", int32(g.AnnouncementAttempts+1))); err != nil {
		return err
	}
	language := recipient.Language
	if language == "" {
		language = "en"
	}
	result := r.p.SendChat(ctx, g.RecipientChannelID, Announcement(g, language))
	if result.Error {
		if result.Type == "held_for_moderation" {
			return r.update(ctx, set("announcementStoppedAt", r.now(), "lastError", heldMessage))
		}
		return errors.New("Gift chat announcement failed")
	}
	return r.update(ctx, set("announcedAt", r.now(), "announcementMessageId", announcementMessageID(result), "lastError", ""))
}

// createFulfillment reserves, then creates the zero-cost benefit checkout
// once; an uncertain create is only ever recovered, never repeated.
func (r *run) createFulfillment(ctx context.Context, recipient *polar.User) error {
	g := r.g
	pair, err := LoadPair(ctx, r.p.Provider, g.ProductID)
	if err != nil {
		return err
	}
	if pair.FulfillmentProductID != g.FulfillmentProductID || pair.BenefitID != g.BenefitID || pair.Offer.Credits != g.Credits ||
		pair.Offer.PriceAmount != g.PriceAmount || pair.Offer.PriceCurrency != g.PriceCurrency {
		return errors.New("Gift pack configuration changed after purchase")
	}
	var checkout polar.Value
	if !g.FulfillmentCreateStartedAt.IsZero() {
		recovered, err := RecoverCheckout(ctx, r.p.Provider, g.ID, g.FulfillmentProductID, g.RecipientID.Hex())
		if err != nil {
			return err
		}
		if recovered == nil {
			return errors.New("Gift fulfillment checkout creation is uncertain; reconciliation required")
		}
		checkout = *recovered
	} else {
		// Recheck payment before the first benefit-bearing checkout exists.
		buyer, err := r.buyer(ctx)
		if err != nil {
			return err
		}
		paid, err := get(ctx, r.p.Provider, "/v1/orders/"+g.PaidOrderID)
		if err != nil {
			return err
		}
		if err := ValidateOrder(paid, g, buyer, false); err != nil {
			return err
		}
		if err := VerifyCustomer(ctx, r.p.Provider, recipient); err != nil {
			return err
		}
		if err := r.update(ctx, set("fulfillmentCreateStartedAt", r.now(), "status", StatusDelivering)); err != nil {
			return err
		}
		if err := r.alive(ctx); err != nil {
			return err
		}
		body, err := fulfillmentBody(g, recipient)
		if err != nil {
			return err
		}
		if checkout, err = r.p.Provider.Request(ctx, http.MethodPost, "/v1/checkouts/", "gift-fulfillment:"+g.ID, body); err != nil {
			return err
		}
	}
	if err := RequireCheckout(checkout, g, recipient, true); err != nil {
		return err
	}
	return r.update(ctx, set("fulfillmentCheckoutId", checkout.Get("id").String(),
		"recipientCustomerId", undefinedIfEmpty(truthyText(checkout.Get("customer_id"))), "status", StatusDelivering, "lastError", ""))
}

// FulfillmentBody is the checkout create payload in source property order.
func fulfillmentBody(g *Gift, recipient *polar.User) ([]byte, error) {
	customer, err := CustomerPayload(recipient)
	if err != nil {
		return nil, err
	}
	body := polar.Object{{Key: "products", Value: []string{g.FulfillmentProductID}}}
	body = append(body, customer...)
	body = append(body, polar.Field{Key: "allow_discount_codes", Value: false}, polar.Field{Key: "metadata", Value: polar.Object{
		{Key: "source", Value: FulfillmentSource}, {Key: "gift_id", Value: g.ID}, {Key: "parent_order_id", Value: textField(g.PaidOrderID)},
		{Key: "credits", Value: g.Credits}, {Key: "rollover", Value: true},
	}})
	return polar.Stringify(body)
}

// fulfill confirms the persisted zero-cost checkout, then waits for its order
// and the granted permanent credits before marking delivery.
func (r *run) fulfill(ctx context.Context, recipient *polar.User) error {
	g := r.g
	checkout, err := r.checkout(ctx, g.FulfillmentCheckoutID)
	if err != nil {
		return err
	}
	if err := RequireCheckout(checkout, g, recipient, true); err != nil {
		return err
	}
	status := checkout.Get("status")
	if status.Is("open") {
		// Confirm only a known, persisted, zero-cost checkout; never a replacement.
		buyer, err := r.buyer(ctx)
		if err != nil {
			return err
		}
		paid, err := get(ctx, r.p.Provider, "/v1/orders/"+g.PaidOrderID)
		if err != nil {
			return err
		}
		if err := ValidateOrder(paid, g, buyer, false); err != nil {
			return err
		}
		if err := r.alive(ctx); err != nil {
			return err
		}
		secret := checkout.Get("client_secret")
		if !secret.Truthy() {
			return errors.New("Gift fulfillment checkout secret missing")
		}
		_, err = r.p.Provider.Request(ctx, http.MethodPost, "/v1/checkouts/client/"+polar.EncodeURIComponent(secret.String())+"/confirm", "", []byte("{}"))
		return err
	}
	if status.Is("failed") || status.Is("expired") {
		return errors.New("Gift fulfillment checkout failed or expired")
	}
	order, err := CheckoutOrder(ctx, r.p.Provider, g.FulfillmentCheckoutID)
	if err != nil {
		return err
	}
	if order == nil || !order.Get("paid").Truthy() {
		return nil
	}
	// The customer ID may only exist after confirmation.
	if g.RecipientCustomerID == "" && checkout.Get("customer_id").Truthy() {
		if err := r.update(ctx, set("recipientCustomerId", checkout.Get("customer_id").String())); err != nil {
			return err
		}
	}
	if err := ValidateOrder(*order, g, recipient, true); err != nil {
		return err
	}
	if err := r.update(ctx, set("fulfillmentOrderId", order.Get("id").String())); err != nil {
		return err
	}
	grant, err := CreditGrant(ctx, r.p.Provider, order.Get("id").String(), order.Get("customer_id").String(), g.BenefitID, g.Credits)
	if err != nil || grant == nil {
		return err
	}
	if err := r.p.Refresh(ctx, g); err != nil {
		return err
	}
	return r.update(ctx, set("grantId", grant.Get("id").String(), "deliveredAt", r.now(), "status", StatusDelivered, "lastError", ""))
}

func undefinedIfEmpty(s string) any {
	if s == "" {
		return polar.Undefined
	}
	return s
}

// textOrUndefined stores a provider string; absent stays undefined.
func textOrUndefined(v polar.Value) any {
	if s, ok := v.Str(); ok {
		return s
	}
	if v.Null() {
		return nil
	}
	return polar.Undefined
}

func textField(s string) any {
	if s == "" {
		return polar.Undefined
	}
	return s
}
