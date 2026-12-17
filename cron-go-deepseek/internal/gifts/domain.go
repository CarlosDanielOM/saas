package gifts

import "context"

// IsGiftPackProduct reports whether productID is one of the paid gift pack
// products.
func (c *Client) IsGiftPackProduct(productID string) bool {
	for i := range GiftPackPairs {
		if GiftPackPairs[i].ProductID == productID {
			return true
		}
	}
	return false
}

// AcceptCreditGiftPaidOrder records a verified paid gift order for the worker
// and is also the CreditGiftsDeps method used by polar-gifts-v1. It only
// records payment (pinned to the checkout), never creates a benefit checkout.
func (c *Client) AcceptCreditGiftPaidOrder(ctx context.Context, orderID string) error {
	return c.acceptCreditGiftPaidOrder(ctx, orderID)
}
