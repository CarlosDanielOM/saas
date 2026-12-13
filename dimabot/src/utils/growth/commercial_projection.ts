// Pure projection from local billing records to commercial event drafts. No I/O.
//
// Sources, read only:
//  - the domain event journal, topic `domain`, source `polar-webhook`: paid
//    orders and subscription lifecycle;
//  - `ai_usage_receipts`: fresh credit usage, grants and debits.
// Nothing here changes billing state, calls a provider or reads CreditTransaction
// (token_balance rewards are not AI credits). Raw IDs only feed HMAC refs.
import { PRODUCT_IDS } from '../referral.js';
import { CREDIT_PACK_DEFINITIONS } from '../credit_packs.js';
import { GIFT_PACK_PAIRS } from '../credit_gift_provider.js';
import {
    CommercialValidationError, MAX_AMOUNT_CENTS, MAX_COST_NANOS, MAX_CREDITS, serializeCommercialEvent,
    type Cadence, type CommercialEvent, type CommercialIds, type CommercialPlan, type GrantKind, type PaidPlan,
    type SerializedCommercialEvent, type SubscriptionStatus, type UsageFeature,
} from './commercial_events.js';

/** The bot's own Twitch account (`TWITCH_BOT_ACCOUNT_ID` in utils/header.ts, not imported: it loads Twitch helpers). */
export const BOT_CHANNEL_ID = '698614112';
/** `KOKORO_SELF_HOSTED_BACKEND`: our own Standard voice server costs us nothing per line. */
export const SELF_HOSTED_TTS_MODEL = 'kokoro-82m/self-hosted';

export const SKIP_REASONS = ['ignored', 'pre_cutoff', 'zero_amount', 'unpriced', 'invalid', 'unowned', 'vetoed', 'bot'] as const;
export type SkipReason = (typeof SKIP_REASONS)[number];

export interface PolarJournalRow {
    /** Journal `_id` as 24 lowercase hex characters. */
    id: string;
    type: string;
    eventKey?: string;
    occurredAt?: Date | string;
    ownerUserId?: string | null;
    subject?: { provider?: unknown; kind?: unknown; id?: unknown } | null;
    payload?: Record<string, unknown> | null;
}

export interface UsageReceiptRow {
    /** Receipt `_id` as 24 lowercase hex characters. */
    id: string;
    channelID: string;
    customerId: string;
    entryId: string;
    occurredAt: Date | string;
    entryKind: string;
    category: string;
    operation?: string | null;
    source?: string | null;
    adjustmentType?: string | null;
    provider?: string | null;
    model?: string | null;
    credits: number;
    costUsd?: number | null;
}

/** Who must own the event; resolved and verified against `users` before anything is sent. */
export type OwnerKey =
    | { kind: 'customer'; customerId: string; ownerUserId?: string }
    | { kind: 'channel'; channelID: string; customerId: string };
export const ownerKeyId = (key: OwnerKey) => key.kind === 'customer'
    ? `customer\u0000${key.customerId}\u0000${key.ownerUserId ?? ''}` : `channel\u0000${key.channelID}\u0000${key.customerId}`;

export type Draft =
    | { type: 'subscription_paid'; plan: PaidPlan; subscriptionId: string; cadence: Cadence; amount_cents?: number; period_end?: string }
    | { type: 'subscription_state'; plan: PaidPlan; subscriptionId: string; status: SubscriptionStatus; cadence: Cadence; amount_cents?: number; period_end?: string }
    | { type: 'pack_paid'; amount_cents?: number }
    | { type: 'usage'; feature: UsageFeature; credits: number; cost_nanos?: number }
    | { type: 'grant'; credits: number; kind: GrantKind }
    | { type: 'debit'; credits: number };

export type Projection =
    | { skip: SkipReason }
    | { owner: OwnerKey; occurredAt: Date; draft: Draft; source: 'polar' | 'usage'; receipt: string[] };

// ---------------------------------------------------------------------------
// Products

export type ProductClass =
    | { kind: 'plan'; plan: PaidPlan }
    | { kind: 'free_plan' }
    | { kind: 'pack' }
    | { kind: 'gift_purchase' }
    | { kind: 'gift_fulfillment' };

/** Classifies by our fixed Polar product IDs only; unknown products are never guessed. */
export function classifyProduct(productId: unknown): ProductClass | null {
    if (typeof productId !== 'string' || !productId) return null;
    if (productId === PRODUCT_IDS.PREMIUM) return { kind: 'plan', plan: 'premium' };
    if (productId === PRODUCT_IDS.PRO) return { kind: 'plan', plan: 'pro' };
    if (productId === PRODUCT_IDS.FREE) return { kind: 'free_plan' };
    if (CREDIT_PACK_DEFINITIONS.some(pack => pack.id === productId)) return { kind: 'pack' };
    if (GIFT_PACK_PAIRS.some(pair => pair.productId === productId)) return { kind: 'gift_purchase' };
    if (GIFT_PACK_PAIRS.some(pair => pair.fulfillmentProductId === productId)) return { kind: 'gift_fulfillment' };
    return null;
}

// ---------------------------------------------------------------------------
// Helpers

const isRecord = (v: unknown): v is Record<string, unknown> => v !== null && typeof v === 'object' && !Array.isArray(v) && !(v instanceof Date);
const text = (v: unknown): string | undefined => typeof v === 'string' && v.trim() ? v : undefined;
const cents = (v: unknown): number | undefined => typeof v === 'number' && Number.isSafeInteger(v) && v >= 0 ? v : undefined;

function date(v: unknown): Date | null {
    const d = v instanceof Date ? v : typeof v === 'string' ? new Date(v) : null;
    return d && Number.isFinite(d.getTime()) ? d : null;
}
const iso = (v: unknown): string | undefined => date(v)?.toISOString();

/** USD cents for a positive amount; undefined when the currency is not USD, unknown, or the amount is out of range. */
function usdCents(amount: number, currency: unknown): number | undefined {
    return amount > 0 && amount <= MAX_AMOUNT_CENTS && typeof currency === 'string' && currency.toLowerCase() === 'usd' ? amount : undefined;
}

function cadenceOf(v: unknown): Cadence | undefined {
    if (v === 'monthly' || v === 'month') return 'monthly';
    if (v === 'yearly' || v === 'year') return 'yearly';
    return undefined;
}

/** Ended once the provider says it ended, at or before the event (a minute of clock tolerance). */
const ENDED_TOLERANCE_MS = 60_000;

/**
 * Maps a Polar subscription status to the contract's lifecycle. Canceling means
 * access continues until the period end; ended means access is gone.
 * `incomplete`, `incomplete_expired` and unknown statuses never started a
 * subscription and give null.
 */
export function lifecycleStatus(input: {
    status: unknown; cancelAtPeriodEnd?: unknown; endedAt?: unknown; periodEnd?: unknown; occurredAt: Date;
}): SubscriptionStatus | null {
    const cancel = input.cancelAtPeriodEnd === true;
    const endedAt = date(input.endedAt);
    const ended = endedAt !== null && endedAt.getTime() <= input.occurredAt.getTime() + ENDED_TOLERANCE_MS;
    switch (input.status) {
        case 'trialing': return ended ? 'ended' : 'trialing';
        case 'active': return ended ? 'ended' : cancel ? 'canceling' : 'active';
        case 'past_due': return ended ? 'ended' : 'past_due';
        case 'unpaid': return ended ? 'ended' : 'past_due';
        case 'canceled': {
            if (ended) return 'ended';
            const until = date(input.periodEnd);
            if (endedAt) return 'canceling'; // ends later than this event
            return until && until.getTime() > input.occurredAt.getTime() ? 'canceling' : 'ended';
        }
        default: return null;
    }
}

export function usageFeature(row: Pick<UsageReceiptRow, 'category' | 'source' | 'operation'>): UsageFeature {
    if (row.source === 'moderation' || row.operation === 'contextual_moderation') return 'moderation';
    switch (row.category) {
        case 'tts': return 'tts';
        case 'ai_chat': case 'ai_agent': case 'memory': return 'ai';
        case 'clip_recommendation': return 'clips';
        default: return 'other';
    }
}

/** Real recorded provider cost in USD x 1e9; our own self-hosted voice is a known zero; otherwise unknown. */
export function costNanos(row: Pick<UsageReceiptRow, 'costUsd' | 'model'>): number | undefined {
    const usd = row.costUsd;
    if (typeof usd === 'number' && Number.isFinite(usd) && usd >= 0) {
        const nanos = Math.round(usd * 1e9);
        return nanos <= MAX_COST_NANOS ? nanos : undefined;
    }
    return row.model === SELF_HOSTED_TTS_MODEL ? 0 : undefined;
}

export function grantKind(adjustmentType: unknown): GrantKind {
    switch (adjustmentType) {
        case 'purchased_pack': return 'pack';
        case 'subscription_credits': case 'monthly_reset': case 'activation': return 'plan';
        default: return 'other'; // manual, gifted, unclassified native, refund, correction
    }
}

// ---------------------------------------------------------------------------
// Polar journal

/** Subscription lifecycle webhooks kept as unmapped `provider.polar.*` rows. */
export const POLAR_SUBSCRIPTION_LIFECYCLE_TYPES = ['created', 'active', 'canceled', 'uncanceled', 'past_due', 'revoked']
    .map(t => `provider.polar.subscription.${t}`);
export const POLAR_COMMERCIAL_TYPES = ['billing.order.paid', 'billing.subscription.updated', ...POLAR_SUBSCRIPTION_LIFECYCLE_TYPES];

export function projectPolarRow(row: PolarJournalRow, cutoffAt: Date): Projection {
    if (!POLAR_COMMERCIAL_TYPES.includes(row.type)) return { skip: 'ignored' };
    const occurredAt = date(row.occurredAt);
    const eventKey = text(row.eventKey);
    const subject = row.subject;
    const payload = row.payload;
    if (!occurredAt || !eventKey || !isRecord(payload) || !isRecord(subject)
        || subject.provider !== 'polar' || subject.kind !== 'customer' || !text(subject.id)) return { skip: 'invalid' };
    if (occurredAt < cutoffAt) return { skip: 'pre_cutoff' };
    const customerId = subject.id as string;
    const ownerUserId = typeof row.ownerUserId === 'string' && /^[a-f\d]{24}$/i.test(row.ownerUserId) ? row.ownerUserId.toLowerCase() : undefined;
    const owner: OwnerKey = { kind: 'customer', customerId, ...(ownerUserId ? { ownerUserId } : {}) };
    // Different webhook deliveries can refer to the same payment. State
    // transitions, in contrast, each have their own journal identity.
    const orderId = text(payload.orderId);
    const done = (draft: Draft): Projection => ({ owner, occurredAt, draft, source: 'polar',
        receipt: row.type === 'billing.order.paid' && orderId ? ['order', orderId] : ['journal', eventKey] });

    if (row.type === 'billing.order.paid') {
        if (!orderId || payload.customerId !== customerId || payload.paid !== true) return { skip: 'invalid' };
        const product = classifyProduct(payload.productId);
        if (!product || product.kind === 'free_plan' || product.kind === 'gift_fulfillment') return { skip: 'ignored' };
        if (payload.totalAmount === undefined) return { skip: 'unpriced' };
        const total = cents(payload.totalAmount);
        if (total === undefined) return { skip: 'invalid' };
        // Trials, 100% discounts and gift fulfillments: a zero order is never a payment.
        if (total === 0) return { skip: 'zero_amount' };
        const amount_cents = usdCents(total, payload.currency);
        if (product.kind === 'plan') {
            const subscriptionId = text(payload.subscriptionId);
            const cadence = cadenceOf(payload.cadence);
            if (!subscriptionId || !cadence) return { skip: 'invalid' };
            const period_end = iso(payload.periodEnd);
            return done({ type: 'subscription_paid', plan: product.plan, subscriptionId, cadence,
                ...(amount_cents ? { amount_cents } : {}), ...(period_end ? { period_end } : {}) });
        }
        // Packs, and gift purchases (the buyer paid; the recipient's credits arrive as a gifted grant).
        return done({ type: 'pack_paid', ...(amount_cents ? { amount_cents } : {}) });
    }

    let sub: { id: unknown; productId: unknown; status: unknown; interval: unknown; intervalCount?: unknown; amount: unknown;
        currency: unknown; cancelAtPeriodEnd: unknown; endedAt: unknown; periodEnd: unknown };
    if (row.type === 'billing.subscription.updated') {
        if (payload.customerId !== customerId) return { skip: 'invalid' };
        sub = { id: payload.subscriptionId, productId: payload.productId, status: payload.status, interval: payload.cadence,
            amount: payload.amount, currency: payload.currency, cancelAtPeriodEnd: payload.cancelAtPeriodEnd,
            endedAt: payload.endedAt, periodEnd: payload.periodEnd };
    } else {
        // Unmapped lifecycle rows keep the SDK object as JSON (camelCase, ISO dates).
        const d = payload.providerData;
        if (!isRecord(d)) return { skip: 'invalid' };
        const embedded = isRecord(d.customer) ? d.customer.id : undefined;
        if ((d.customerId ?? embedded) !== customerId) return { skip: 'invalid' };
        sub = { id: d.id, productId: d.productId, status: d.status, interval: d.recurringInterval, intervalCount: d.recurringIntervalCount,
            amount: d.amount, currency: d.currency, cancelAtPeriodEnd: d.cancelAtPeriodEnd, endedAt: d.endedAt,
            periodEnd: d.status === 'canceled' ? d.endsAt ?? d.endedAt ?? d.currentPeriodEnd : d.currentPeriodEnd ?? (d.cancelAtPeriodEnd === true ? d.endsAt : undefined) };
    }
    const product = classifyProduct(sub.productId);
    if (!product || product.kind !== 'plan') return { skip: 'ignored' };
    const subscriptionId = text(sub.id);
    const cadence = cadenceOf(sub.interval);
    if (!subscriptionId || !cadence) return { skip: 'invalid' };
    // Only one-month and one-year periods are monthly/yearly.
    if (sub.intervalCount !== undefined && sub.intervalCount !== null && sub.intervalCount !== 1) return { skip: 'ignored' };
    const status = lifecycleStatus({ status: sub.status, cancelAtPeriodEnd: sub.cancelAtPeriodEnd, endedAt: sub.endedAt,
        periodEnd: sub.periodEnd, occurredAt });
    if (!status) return { skip: 'ignored' };
    const recurring = cents(sub.amount);
    const amount_cents = recurring === undefined ? undefined : usdCents(recurring, sub.currency);
    const period_end = iso(sub.periodEnd);
    return done({ type: 'subscription_state', plan: product.plan, subscriptionId, status, cadence,
        ...(amount_cents ? { amount_cents } : {}), ...(period_end ? { period_end } : {}) });
}

// ---------------------------------------------------------------------------
// AI credit receipts

export function projectUsageReceipt(row: UsageReceiptRow, cutoffAt: Date): Projection {
    const occurredAt = date(row.occurredAt);
    const channelID = text(row.channelID), customerId = text(row.customerId), entryId = text(row.entryId);
    if (!occurredAt || !channelID || !customerId || !entryId || typeof row.credits !== 'number' || !Number.isFinite(row.credits)) {
        return { skip: 'invalid' };
    }
    // Backfilled history and anything before the first start stay out.
    if (occurredAt < cutoffAt) return { skip: 'pre_cutoff' };
    if (channelID === BOT_CHANNEL_ID) return { skip: 'bot' };
    const owner: OwnerKey = { kind: 'channel', channelID, customerId };
    const done = (draft: Draft): Projection => ({ owner, occurredAt, draft, source: 'usage', receipt: ['receipt', channelID, customerId, entryId] });
    const credits = Math.round(row.credits);
    if (Math.abs(credits) > MAX_CREDITS) return { skip: 'invalid' };
    // Same rule as the receipt pipeline: a negative amount is always an adjustment.
    if (row.entryKind === 'usage' && credits >= 0) {
        const nanos = costNanos(row);
        return done({ type: 'usage', feature: usageFeature(row), credits, ...(nanos === undefined ? {} : { cost_nanos: nanos }) });
    }
    if (row.entryKind !== 'adjustment' && row.entryKind !== 'usage') return { skip: 'invalid' };
    if (credits < 0) return done({ type: 'grant', credits: -credits, kind: grantKind(row.adjustmentType) });
    if (credits > 0) return done({ type: 'debit', credits });
    return { skip: 'ignored' };
}

// ---------------------------------------------------------------------------

export interface Owner {
    /** users._id as hex. */
    id: string;
    plan: CommercialPlan;
}

/** Builds and strictly serializes the wire event. Throws CommercialValidationError. */
export function finalizeEvent(projection: Extract<Projection, { draft: Draft }>, owner: Owner, ids: CommercialIds): SerializedCommercialEvent {
    const { draft, occurredAt } = projection;
    const common = {
        event_id: ids.eventId(draft.type, projection.source, projection.receipt),
        occurred_at: occurredAt.toISOString(),
        creator_ref: ids.creatorRef(owner.id),
    };
    let event: CommercialEvent;
    switch (draft.type) {
        case 'subscription_paid':
            event = { ...common, type: draft.type, plan: draft.plan, subscription_ref: ids.subscriptionRef(draft.subscriptionId),
                cadence: draft.cadence, amount_cents: draft.amount_cents, period_end: draft.period_end };
            break;
        case 'subscription_state':
            event = { ...common, type: draft.type, plan: draft.plan, subscription_ref: ids.subscriptionRef(draft.subscriptionId),
                status: draft.status, cadence: draft.cadence, amount_cents: draft.amount_cents, period_end: draft.period_end };
            break;
        case 'pack_paid':
            event = { ...common, type: draft.type, plan: owner.plan, amount_cents: draft.amount_cents };
            break;
        case 'usage':
            event = { ...common, type: draft.type, plan: owner.plan, feature: draft.feature, credits: draft.credits, cost_nanos: draft.cost_nanos };
            break;
        case 'grant':
            event = { ...common, type: draft.type, plan: owner.plan, credits: draft.credits, kind: draft.kind };
            break;
        case 'debit':
            event = { ...common, type: draft.type, plan: owner.plan, credits: draft.credits };
            break;
        default:
            throw new CommercialValidationError('type', 'unknown commercial draft');
    }
    return serializeCommercialEvent(event);
}
