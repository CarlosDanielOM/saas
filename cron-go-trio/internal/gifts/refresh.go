package gifts

import (
	"context"
	"errors"

	"dimacron/internal/billing"
	"dimacron/internal/polar"
)

// CreditsReader re-reads a channel's verified Polar credits.
type CreditsReader func(ctx context.Context, user billing.User, channelID string) error

// NewRefresh ports refreshRecipientCredits: pin the recipient's Polar link to
// the fulfillment customer, drop the cached snapshot and refresh the actual
// meter, including existing debt.
func NewRefresh(store Store, cache polar.Cache, read CreditsReader) func(context.Context, *Gift) error {
	return func(ctx context.Context, g *Gift) error {
		matched, err := store.LinkRecipientCustomer(ctx, g.RecipientID, g.RecipientCustomerID)
		if err != nil {
			return err
		}
		if !matched {
			return errors.New("Gift recipient customer mapping changed")
		}
		if err := cache.Del(ctx, polar.CreditsKey(g.RecipientChannelID)); err != nil {
			return err
		}
		user, err := store.User(ctx, g.RecipientID)
		if err != nil {
			return err
		}
		if user == nil {
			return errors.New("Gift recipient account disappeared")
		}
		return read(ctx, user.Billing(), g.RecipientChannelID)
	}
}

// BillingReader uses the shared billing client with requireVerified.
func BillingReader(client *billing.Client) CreditsReader {
	return func(ctx context.Context, user billing.User, channelID string) error {
		_, err := client.GetCredits(ctx, user, channelID, true)
		return err
	}
}
