package billing

import (
	"context"
	"math"
	"regexp"

	"github.com/redis/go-redis/v9"
)

// The logo banner discount (dimabot/LOGO_BANNER_DISCOUNT.md, part 5): while
// the Overlay Studio verifier keeps twitch:<channel>:brand-banner:verified
// (TTL 45 s), charges whose work happens then cost ceil(credits * 9 / 10).
// A charge carries the discount and its label only when it saves at least one
// credit; 0 or fewer credits are never touched. The TypeScript copy is
// dimabot/src/utils/brand_banner_discount.ts and both run the same vectors
// (dimabot/src/utils/brand_banner_discount.vectors.json).
const (
	BrandBannerDiscount    = "brand_banner"
	BrandBannerDiscountBPS = 1000
)

// DiscountMode says how a charge meets the discount.
type DiscountMode int

const (
	// DiscountApply: billing discounts the credits it computes when Eligible.
	DiscountApply DiscountMode = iota
	// DiscountPreapplied: the credits are already discounted; ListCredits is
	// the price before it. Billing only labels it, never discounts again.
	DiscountPreapplied
)

// Discount is the discriminated discount input of a charge. The zero value is
// "apply, not eligible": charges that never get the discount (summaries).
type Discount struct {
	Mode        DiscountMode
	Eligible    bool
	ListCredits float64
}

// ApplyDiscount is the input for charges whose eligibility was read when the
// work happened.
func ApplyDiscount(eligible bool) Discount { return Discount{Mode: DiscountApply, Eligible: eligible} }

// PreappliedDiscount is the input for credits that are already discounted.
func PreappliedDiscount(listCredits float64) Discount {
	return Discount{Mode: DiscountPreapplied, ListCredits: listCredits}
}

const maxSafeInteger = 1<<53 - 1

func safeInteger(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0) && v == math.Trunc(v) && math.Abs(v) <= maxSafeInteger
}

// DiscountedCredits is ceil(credits * 9 / 10) in integer maths for a positive
// safe integer; anything else comes back unchanged.
func DiscountedCredits(credits float64) float64 {
	if !safeInteger(credits) || credits <= 0 || credits > maxSafeInteger/9 {
		return credits
	}
	n := int64(credits) * 9
	q := n / 10
	if n%10 != 0 {
		q++
	}
	return float64(q)
}

// DiscountCanSave reports whether a charge of this size can save anything;
// below 10 credits the rounding gives it all back.
func DiscountCanSave(credits float64) bool { return DiscountedCredits(credits) < credits }

// ResolveDiscount returns what a charge bills and, when the discount saved at
// least one credit, the list price before it (otherwise 0, false).
func ResolveDiscount(credits float64, d Discount) (float64, float64, bool) {
	if !safeInteger(credits) || credits <= 0 {
		return credits, 0, false
	}
	switch d.Mode {
	case DiscountApply:
		if !d.Eligible {
			return credits, 0, false
		}
		if discounted := DiscountedCredits(credits); discounted < credits {
			return discounted, credits, true
		}
	case DiscountPreapplied:
		list := d.ListCredits
		if safeInteger(list) && list > credits && DiscountedCredits(list) == credits {
			return credits, list, true
		}
	}
	return credits, 0, false
}

// ReceiptDiscount validates the discount fields of a receipt or Polar event:
// both or neither, only a brand_banner list price above the credits paid.
func ReceiptDiscount(discount any, listCredits any, credits any) (float64, bool) {
	list, ok := number(listCredits)
	paid, paidOK := number(credits)
	if discount != BrandBannerDiscount || !ok || !paidOK || paid <= 0 || !(list > paid) {
		return 0, false
	}
	return list, true
}

// BrandBannerVerifiedKey is the verifier's eligibility key.
func BrandBannerVerifiedKey(channelID string) string {
	return "twitch:" + channelID + ":brand-banner:verified"
}

var channelPattern = regexp.MustCompile(`^[\w-]{1,64}$`)

// BrandBannerEligible reads the channel's eligibility through the client's
// cache connection; false when the cache is unavailable.
func (c *Client) BrandBannerEligible(ctx context.Context, channelID string) bool {
	if c == nil || c.env == nil || c.env.Redis == nil {
		return false
	}
	cache, err := c.env.Redis.Client(ctx, "BrandBannerDiscount")
	if err != nil {
		return false
	}
	return BrandBannerEligible(ctx, cache, channelID)
}

// BrandBannerEligible is one GET of the verifier's key. It fails closed: any
// error, an empty value or an invalid channel is "not eligible".
func BrandBannerEligible(ctx context.Context, cache redis.Cmdable, channelID string) bool {
	if cache == nil || !channelPattern.MatchString(channelID) {
		return false
	}
	value, err := cache.Get(ctx, BrandBannerVerifiedKey(channelID)).Result()
	return err == nil && value != ""
}
