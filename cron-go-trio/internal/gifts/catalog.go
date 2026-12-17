package gifts

import (
	"context"
	"errors"
	"slices"
	"sync"

	"dimacron/internal/billing"
	"dimacron/internal/polar"
)

// Pair binds a paid gift product to its free, benefit-bearing fulfillment product.
type Pair struct {
	ProductID, FulfillmentProductID string
	Credits                         float64
}

// Pairs is GIFT_PACK_PAIRS.
var Pairs = []Pair{
	{ProductID: "6e0c530d-affc-44be-a51b-e11453ef1fa7", FulfillmentProductID: "f14a61f4-a572-4c05-bf4e-1b013d0dc77a", Credits: 40_000},
	{ProductID: "815d0efe-1d23-4fca-8762-ae3a9253b0bc", FulfillmentProductID: "019b6291-80a0-4b31-bb09-feaaa9afe5eb", Credits: 250_000},
	{ProductID: "7d0d5f0e-102a-4255-abf3-6f379e2da4ce", FulfillmentProductID: "3f6010b6-4108-4bf9-ab83-b035eeed6962", Credits: 550_000},
}

// IsGiftProduct reports whether a paid product is a gift pack.
func IsGiftProduct(productID string) bool {
	return slices.ContainsFunc(Pairs, func(p Pair) bool { return p.ProductID == productID })
}

type Offer struct {
	ID, Name      string
	Credits       float64
	Rollover      bool
	PriceAmount   float64
	PriceCurrency string
}

type PairInfo struct {
	Offer                           Offer
	FulfillmentProductID, BenefitID string
}

var (
	errUnavailable   = errors.New("Gift pack is unavailable")
	errPricesInvalid = errors.New("Gift pack prices or benefits are invalid")
	errNotPermanent  = errors.New("Gift pack must grant the configured permanent credits")
)

func activePrices(p polar.Value) ([]polar.Value, bool) {
	prices, ok := p.Get("prices").Array()
	if !ok {
		return nil, false
	}
	var out []polar.Value
	for _, raw := range prices {
		c := polar.Of(raw)
		if c.Get("type").Is("one_time") && c.Get("amount_type").Is("fixed") && !c.Get("is_archived").Truthy() {
			out = append(out, c)
		}
	}
	return out, true
}

// ValidatePair ports validateGiftPair: both products live, one fixed one-time
// price each (paid > 0, fulfillment 0, same currency) and exactly one
// permanent AI credits benefit of the configured size on the free product.
func ValidatePair(paid, free polar.Value) (PairInfo, error) {
	var pair *Pair
	for i := range Pairs {
		if paid.Get("id").Is(Pairs[i].ProductID) && free.Get("id").Is(Pairs[i].FulfillmentProductID) {
			pair = &Pairs[i]
			break
		}
	}
	if pair == nil {
		return PairInfo{}, errUnavailable
	}
	for _, p := range []polar.Value{paid, free} {
		if p.Get("is_archived").Truthy() || p.Get("is_recurring").Truthy() || p.Get("visibility").Is("draft") {
			return PairInfo{}, errUnavailable
		}
	}
	purchase, ok1 := activePrices(paid)
	delivery, ok2 := activePrices(free)
	paidBenefits, ok3 := paid.Get("benefits").Array()
	freeBenefits, ok4 := free.Get("benefits").Array()
	if !ok1 || !ok2 || !ok3 || !ok4 || len(purchase) != 1 || len(delivery) != 1 {
		return PairInfo{}, errPricesInvalid
	}
	amount := purchase[0].Get("price_amount")
	currency, currencyOK := purchase[0].Get("price_currency").Str()
	deliveryCurrency, deliveryOK := delivery[0].Get("price_currency").Str()
	if !amount.SafeInteger() || amount.Number() <= 0 || !purchase[0].Get("price_currency").Truthy() || !currencyOK ||
		!delivery[0].Get("price_amount").IsNum(0) || !deliveryOK || polar.Lower(deliveryCurrency) != polar.Lower(currency) ||
		len(paidBenefits) != 0 || len(freeBenefits) != 1 {
		return PairInfo{}, errPricesInvalid
	}
	benefit := polar.Of(freeBenefits[0])
	props := benefit.Get("properties")
	if !benefit.Get("id").Truthy() || !benefit.Get("type").Is("meter_credit") || benefit.Get("is_deleted").Truthy() ||
		!props.Get("meter_id").Is(billing.MeterID) || !props.Get("rollover").IsTrue() || !props.Get("units").IsNum(pair.Credits) {
		return PairInfo{}, errNotPermanent
	}
	name := "Gift credits"
	if s, ok := paid.Get("name").Str(); ok && polar.Trim(s) != "" {
		name = polar.Trim(s)
	}
	price, _ := amount.Num()
	return PairInfo{
		Offer: Offer{ID: paid.Get("id").String(), Name: name, Credits: pair.Credits, Rollover: true,
			PriceAmount: price, PriceCurrency: polar.Lower(currency)},
		FulfillmentProductID: free.Get("id").String(),
		BenefitID:            benefit.Get("id").String(),
	}, nil
}

// LoadPair ports loadGiftPair: both products are read concurrently.
func LoadPair(ctx context.Context, p Provider, productID string) (PairInfo, error) {
	i := slices.IndexFunc(Pairs, func(x Pair) bool { return x.ProductID == productID })
	if i < 0 {
		return PairInfo{}, errors.New("Unknown gift pack")
	}
	var products [2]polar.Value
	var errs [2]error
	var wg sync.WaitGroup
	for n, id := range []string{Pairs[i].ProductID, Pairs[i].FulfillmentProductID} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			products[n], errs[n] = get(ctx, p, "/v1/products/"+id)
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return PairInfo{}, err
		}
	}
	return ValidatePair(products[0], products[1])
}
