// Package giftproducts is the single source of truth for the fixed Polar gift
// product catalog shared by usage reporting, gifting and commercial growth.
//
// The IDs and credit amounts mirror GIFT_PACK_PAIRS in
// dimabot/src/utils/credit_gift_provider.ts at baseline commit bb6f4075.
package giftproducts

const (
	GiftPack40kProductID                  = "6e0c530d-affc-44be-a51b-e11453ef1fa7"
	GiftPack40kFulfillmentProductID       = "f14a61f4-a572-4c05-bf4e-1b013d0dc77a"
	GiftPack40kCredits              int64 = 40_000

	GiftPack250kProductID                  = "815d0efe-1d23-4fca-8762-ae3a9253b0bc"
	GiftPack250kFulfillmentProductID       = "019b6291-80a0-4b31-bb09-feaaa9afe5eb"
	GiftPack250kCredits              int64 = 250_000

	GiftPack550kProductID                  = "7d0d5f0e-102a-4255-abf3-6f379e2da4ce"
	GiftPack550kFulfillmentProductID       = "3f6010b6-4108-4bf9-ab83-b035eeed6962"
	GiftPack550kCredits              int64 = 550_000
)

// Pair binds one paid gift product to its zero-cost fulfillment product and
// the permanent credits that fulfillment grants. Order matches GIFT_PACK_PAIRS.
type Pair struct {
	ProductID            string
	FulfillmentProductID string
	Credits              int64
}

// Pairs is the stable Polar gift product table in catalog order.
var Pairs = []Pair{
	{
		ProductID:            GiftPack40kProductID,
		FulfillmentProductID: GiftPack40kFulfillmentProductID,
		Credits:              GiftPack40kCredits,
	},
	{
		ProductID:            GiftPack250kProductID,
		FulfillmentProductID: GiftPack250kFulfillmentProductID,
		Credits:              GiftPack250kCredits,
	},
	{
		ProductID:            GiftPack550kProductID,
		FulfillmentProductID: GiftPack550kFulfillmentProductID,
		Credits:              GiftPack550kCredits,
	},
}

// ProductIDs returns the paid gift product IDs in catalog order. The returned
// slice is fresh so callers cannot mutate the shared catalog.
func ProductIDs() []string {
	ids := make([]string, len(Pairs))
	for i, pair := range Pairs {
		ids[i] = pair.ProductID
	}
	return ids
}

// FulfillmentProductIDs returns the zero-cost fulfillment product IDs in
// catalog order. The returned slice is fresh so callers cannot mutate the
// shared catalog.
func FulfillmentProductIDs() []string {
	ids := make([]string, len(Pairs))
	for i, pair := range Pairs {
		ids[i] = pair.FulfillmentProductID
	}
	return ids
}
