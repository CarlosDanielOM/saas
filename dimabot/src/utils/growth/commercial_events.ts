// Commercial events for the private dima-growth engine (POST /v1/commercial/events,
// GROWTH_BUSINESS_KEY). Closed variants with a strict whitelist serializer, like
// serializeEvent in events.ts. Pure: no I/O and no side effects on import.
//
// Only pseudonymous HMAC refs leave the process: creator_ref is the same
// creatorRef(users._id) the runtime events use, so both streams join on one
// creator. Subscription refs and event IDs use their own HMAC domains with the
// same length-prefixed framing, so they never collide with runtime refs.
import { createHmac } from 'node:crypto';
import { createGrowthIds, MIN_HMAC_KEY_BYTES } from './events.js';

export const COMMERCIAL_TYPES = ['subscription_paid', 'subscription_state', 'pack_paid', 'usage', 'grant', 'debit'] as const;
export const COMMERCIAL_PLANS = ['free', 'premium', 'pro', 'unknown'] as const;
export const PAID_PLANS = ['premium', 'pro'] as const;
export const CADENCES = ['monthly', 'yearly'] as const;
export const SUBSCRIPTION_STATUSES = ['trialing', 'active', 'past_due', 'canceling', 'ended'] as const;
export const USAGE_FEATURES = ['tts', 'ai', 'moderation', 'clips', 'other'] as const;
export const GRANT_KINDS = ['pack', 'plan', 'other'] as const;

export type CommercialType = (typeof COMMERCIAL_TYPES)[number];
export type CommercialPlan = (typeof COMMERCIAL_PLANS)[number];
export type PaidPlan = (typeof PAID_PLANS)[number];
export type Cadence = (typeof CADENCES)[number];
export type SubscriptionStatus = (typeof SUBSCRIPTION_STATUSES)[number];
export type UsageFeature = (typeof USAGE_FEATURES)[number];
export type GrantKind = (typeof GRANT_KINDS)[number];

export const MAX_AMOUNT_CENTS = 1_000_000_000;
export const MAX_CREDITS = 1_000_000_000_000;
/** USD x 1e9. */
export const MAX_COST_NANOS = 100_000_000_000_000;
export const COMMERCIAL_MAX_BATCH_EVENTS = 100;
export const COMMERCIAL_MAX_BATCH_BYTES = 64 * 1024;

interface Common {
    /** 32 lowercase hex characters, from `CommercialIds.eventId`. */
    event_id: string;
    occurred_at: Date | string;
    /** 64 lowercase hex characters, `CommercialIds.creatorRef(users._id)`. */
    creator_ref: string;
}
export type CommercialEvent = Common & (
    | { type: 'subscription_paid'; plan: PaidPlan; subscription_ref: string; cadence: Cadence;
        /** Positive USD cents; omitted when the currency is not USD or the amount is unknown. */
        amount_cents?: number; period_end?: Date | string }
    | { type: 'subscription_state'; plan: PaidPlan; subscription_ref: string; status: SubscriptionStatus; cadence: Cadence;
        period_end?: Date | string;
        /** Recurring positive USD cents for one period of `cadence`. */
        amount_cents?: number }
    | { type: 'pack_paid'; plan: CommercialPlan; amount_cents?: number; credits?: number }
    | { type: 'usage'; plan: CommercialPlan; feature: UsageFeature; credits: number;
        /** Real recorded provider cost only, USD x 1e9; omitted when unknown. */
        cost_nanos?: number }
    | { type: 'grant'; plan: CommercialPlan; credits: number; kind: GrantKind }
    | { type: 'debit'; plan: CommercialPlan; credits: number }
);

export type SerializedCommercialEvent = Readonly<Record<string, string | number>>;

export class CommercialValidationError extends Error {
    constructor(readonly field: string, message: string) {
        super(`${field}: ${message}`); // never echoes the submitted value
        this.name = 'CommercialValidationError';
    }
}

const fail = (field: string, msg: string): never => { throw new CommercialValidationError(field, msg); };
const has = <T extends string>(list: readonly T[], v: unknown): v is T => typeof v === 'string' && (list as readonly string[]).includes(v);
const isHex = (v: unknown, n: number): v is string => typeof v === 'string' && v.length === n && /^[0-9a-f]+$/.test(v);
const RFC3339 = /^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{1,9})?(Z|[+-][0-9]{2}:[0-9]{2})$/;

function intIn(field: string, v: unknown, min: number, max: number): number {
    if (typeof v !== 'number' || !Number.isSafeInteger(v) || v < min || v > max) fail(field, `must be an integer from ${min} to ${max}`);
    return v as number;
}

function timestamp(field: string, v: unknown): string {
    if (v instanceof Date) {
        if (Number.isNaN(v.getTime())) fail(field, 'invalid date');
        return v.toISOString();
    }
    if (typeof v !== 'string' || !RFC3339.test(v) || Number.isNaN(Date.parse(v))) fail(field, 'must be an RFC 3339 timestamp');
    return v as string;
}

const SPEC: Record<CommercialType, { required: string[]; optional: string[] }> = {
    subscription_paid: { required: ['subscription_ref', 'cadence'], optional: ['amount_cents', 'period_end'] },
    subscription_state: { required: ['subscription_ref', 'status', 'cadence'], optional: ['period_end', 'amount_cents'] },
    pack_paid: { required: [], optional: ['amount_cents', 'credits'] },
    usage: { required: ['feature', 'credits'], optional: ['cost_nanos'] },
    grant: { required: ['credits', 'kind'], optional: [] },
    debit: { required: ['credits'], optional: [] },
};
const KNOWN = new Set(Object.values(SPEC).flatMap(({ required, optional }) => [...required, ...optional]));

/**
 * Strictly validates one commercial event and returns a new frozen object with
 * only the whitelisted wire fields, in a fixed order. Throws CommercialValidationError.
 */
export function serializeCommercialEvent(input: CommercialEvent): SerializedCommercialEvent {
    if (input === null || typeof input !== 'object') fail('event', 'must be an object');
    const e = input as unknown as Record<string, unknown>;
    if (!has(COMMERCIAL_TYPES, e.type)) fail('type', 'unknown commercial event type');
    const type = e.type as CommercialType;
    if (!isHex(e.event_id, 32)) fail('event_id', 'must be 32 lowercase hex characters');
    if (!isHex(e.creator_ref, 64)) fail('creator_ref', 'must be 64 lowercase hex characters');
    const spec = SPEC[type];
    const allowed = new Set(['type', 'event_id', 'occurred_at', 'creator_ref', 'plan', ...spec.required, ...spec.optional]);
    for (const key of Object.keys(e)) {
        if (e[key] !== undefined && !allowed.has(key)) fail(KNOWN.has(key) ? key : 'event', `not allowed for type ${type}`);
    }
    const subscription = type === 'subscription_paid' || type === 'subscription_state';
    if (!(subscription ? has(PAID_PLANS, e.plan) : has(COMMERCIAL_PLANS, e.plan))) fail('plan', 'invalid plan for this type');
    for (const k of spec.required) if (e[k] === undefined) fail(k, `required for type ${type}`);

    const out: Record<string, string | number> = {
        event_id: e.event_id as string, occurred_at: timestamp('occurred_at', e.occurred_at), type,
        creator_ref: e.creator_ref as string, plan: e.plan as string,
    };
    for (const k of [...spec.required, ...spec.optional]) {
        const v = e[k];
        if (v === undefined) continue;
        switch (k) {
            case 'subscription_ref': if (!isHex(v, 64)) fail(k, 'must be 64 lowercase hex characters'); break;
            case 'cadence': if (!has(CADENCES, v)) fail(k, 'must be monthly or yearly'); break;
            case 'status': if (!has(SUBSCRIPTION_STATUSES, v)) fail(k, 'unknown subscription status'); break;
            case 'feature': if (!has(USAGE_FEATURES, v)) fail(k, 'unknown feature'); break;
            case 'kind': if (!has(GRANT_KINDS, v)) fail(k, 'must be pack, plan or other'); break;
            case 'amount_cents': intIn(k, v, 1, MAX_AMOUNT_CENTS); break;
            case 'period_end': out[k] = timestamp(k, v); continue;
            case 'credits': intIn(k, v, type === 'usage' ? 0 : 1, MAX_CREDITS); break;
            case 'cost_nanos': intIn(k, v, 0, MAX_COST_NANOS); break;
        }
        out[k] = v as string | number;
    }
    return Object.freeze(out);
}

// ---------------------------------------------------------------------------
// Pseudonymous refs and event IDs.

export interface CommercialIds {
    /** Same value as `createGrowthIds(key).creatorRef(users._id)`. */
    creatorRef(ownerId: string): string;
    /** One Polar subscription, stable across its renewals and state changes. */
    subscriptionRef(subscriptionId: string): string;
    /**
     * Stable per logical receipt: the same source row and commercial type always
     * give the same ID, so the engine deduplicates resends after restarts.
     */
    eventId(type: CommercialType, source: 'polar' | 'usage', parts: readonly string[]): string;
}

const MAX_PART_LENGTH = 1024;
function part(field: string, v: unknown): string {
    if (typeof v !== 'string' || v.length === 0 || v.length > MAX_PART_LENGTH || !v.isWellFormed()) {
        fail(field, `must be a well-formed string of 1 to ${MAX_PART_LENGTH} characters`);
    }
    return v as string;
}

/** Same framing as events.ts: [present:1][byteLength:u32be][utf8 bytes] per part. */
function frame(parts: string[]): Buffer {
    const chunks: Buffer[] = [];
    for (const p of parts) {
        const bytes = Buffer.from(p, 'utf8');
        const head = Buffer.alloc(5);
        head[0] = 1;
        head.writeUInt32BE(bytes.length, 1);
        chunks.push(head, bytes);
    }
    return Buffer.concat(chunks);
}

export function createCommercialIds(hmacKey: string): CommercialIds {
    if (typeof hmacKey !== 'string' || Buffer.byteLength(hmacKey, 'utf8') < MIN_HMAC_KEY_BYTES) {
        fail('hmacKey', `must be at least ${MIN_HMAC_KEY_BYTES} bytes`);
    }
    const growth = createGrowthIds(hmacKey);
    const key = Buffer.from(hmacKey, 'utf8');
    const mac = (domain: string, parts: string[]) =>
        createHmac('sha256', key).update(frame([`dima-growth/v1/commercial/${domain}`, ...parts])).digest('hex');
    return Object.freeze({
        creatorRef: (ownerId: string) => growth.creatorRef(ownerId),
        subscriptionRef: (subscriptionId: string) => mac('subscription', ['polar', part('subscriptionId', subscriptionId)]),
        eventId(type: CommercialType, source: 'polar' | 'usage', parts: readonly string[]) {
            if (!has(COMMERCIAL_TYPES, type)) fail('type', 'unknown commercial event type');
            if (source !== 'polar' && source !== 'usage') fail('source', 'unknown source');
            if (!Array.isArray(parts) || parts.length === 0) fail('receipt', 'required');
            return mac('event', [type, source, ...parts.map((p, i) => part(`receipt[${i}]`, p))]).slice(0, 32);
        },
    });
}
