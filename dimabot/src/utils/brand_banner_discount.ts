/**
 * The logo banner discount (dimabot/LOGO_BANNER_DISCOUNT.md, part 5): while the Overlay Studio verifier finds a
 * DomDimaBot logo banner live in OBS during a live Twitch stream, it keeps `twitch:<channelId>:brand-banner:verified`
 * (TTL 45 s). Charges whose work happens while that key exists cost ceil(credits × 9 / 10) credits.
 *
 * Owner rules (2026-12-21): rounded up, in integer maths (7 → 7, 30 → 27); a charge carries the discount (and its
 * label) only when it saves at least one credit, so 1–9 credit charges are untouched; 0 or fewer credits (grants,
 * free reviews, `chargeCredits: false`) are never touched. The Go copy is `cron-go-trio/internal/billing/discount.go`
 * and both run the same test vectors.
 */
import { getDragonflyClient } from './databases/dragonfly.database.js';

export const BRAND_BANNER_DISCOUNT = 'brand_banner' as const;
/** 10% in basis points, as the Polar event's `discount_bps` reports it. */
export const BRAND_BANNER_DISCOUNT_BPS = 1000;

export const brandBannerVerifiedKey = (channelID: string) => `twitch:${channelID}:brand-banner:verified`;

/**
 * How a charge meets the discount:
 * - `apply`: the caller knows whether the channel was eligible when the work happened; billing discounts the
 *   credits it computes.
 * - `preapplied`: the credits passed in are already discounted (a voice line debited when it was spoken and sent
 *   later); `listCredits` is the price before the discount. Billing never discounts these credits again.
 */
export type BrandBannerDiscountInput =
    | { mode: 'apply'; eligible: boolean }
    | { mode: 'preapplied'; listCredits: number };

/** For charges that are never discounted: summaries, grants, activation credits. */
export const NO_BRAND_BANNER_DISCOUNT: BrandBannerDiscountInput = Object.freeze({ mode: 'apply', eligible: false });

export interface BrandBannerDiscountResult {
    /** What the streamer pays. */
    credits: number;
    /** The price before the discount; present only when the discount saved at least one credit. */
    listCredits?: number;
}

/** ceil(credits × 9 / 10) for a positive safe integer, in integer maths; anything else comes back unchanged. */
export function brandBannerDiscountedCredits(credits: number): number {
    if (!Number.isSafeInteger(credits) || credits <= 0 || credits > Number.MAX_SAFE_INTEGER / 9) return credits;
    const scaled = credits * 9;
    const remainder = scaled % 10;
    return (scaled - remainder) / 10 + (remainder > 0 ? 1 : 0);
}

/** Whether a charge of this many credits can save anything; below 10 credits the rounding gives it all back. */
export function brandBannerDiscountCanSave(credits: number): boolean {
    return brandBannerDiscountedCredits(credits) < credits;
}

/**
 * The credits a charge bills after the discount. `credits` is what billing computed (list price for `apply`, the
 * already discounted price for `preapplied`). A preapplied price is only labelled when it is exactly the discount of
 * `listCredits`; otherwise it is billed as it is, unlabelled, so a charge is never discounted twice.
 */
export function resolveBrandBannerDiscount(credits: number, discount: BrandBannerDiscountInput | undefined): BrandBannerDiscountResult {
    if (!discount || !Number.isSafeInteger(credits) || credits <= 0) return { credits };
    if (discount.mode === 'apply') {
        if (discount.eligible !== true) return { credits };
        const discounted = brandBannerDiscountedCredits(credits);
        return discounted < credits ? { credits: discounted, listCredits: credits } : { credits };
    }
    const list = discount.listCredits;
    if (Number.isSafeInteger(list) && list > credits && brandBannerDiscountedCredits(list) === credits) {
        return { credits, listCredits: list };
    }
    return { credits };
}

/** The Polar metadata of a discounted charge; empty when the discount saved nothing. */
export function brandBannerDiscountMetadata(result: BrandBannerDiscountResult): { discount?: typeof BRAND_BANNER_DISCOUNT; discount_bps?: number; credits_list?: number } {
    return result.listCredits !== undefined
        ? { discount: BRAND_BANNER_DISCOUNT, discount_bps: BRAND_BANNER_DISCOUNT_BPS, credits_list: result.listCredits }
        : {};
}

/**
 * The discount fields a usage receipt keeps, from a Polar event, a queued receipt or a stored one: both or neither.
 * Only a `brand_banner` discount whose list price is above the credits paid is real; anything else is dropped.
 */
export function receiptBrandBannerDiscount(discount: unknown, listCredits: unknown, credits: unknown):
    { discount: typeof BRAND_BANNER_DISCOUNT; listCredits: number } | { discount: null; listCredits: null } {
    return discount === BRAND_BANNER_DISCOUNT && typeof listCredits === 'number' && typeof credits === 'number'
        && Number.isFinite(listCredits) && Number.isFinite(credits) && credits >= 0 && listCredits > credits
        ? { discount: BRAND_BANNER_DISCOUNT, listCredits }
        : { discount: null, listCredits: null };
}

type EligibilityCache = { get(key: string): Promise<unknown> };

/**
 * Whether the channel shows a verified logo banner right now: one GET of the verifier's key. Fails closed: any
 * error, an empty value or a missing channel is "not eligible". Never throws.
 */
export async function readBrandBannerEligible(channelID: string | undefined | null, cache?: EligibilityCache): Promise<boolean> {
    if (!channelID || !/^[\w-]{1,64}$/.test(channelID)) return false;
    try {
        const client = cache ?? await getDragonflyClient('BrandBannerDiscount');
        const value = await client.get(brandBannerVerifiedKey(channelID));
        return typeof value === 'string' && value.length > 0;
    } catch {
        return false;
    }
}
