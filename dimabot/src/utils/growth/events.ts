// Growth event shapes, pseudonymous refs and strict whitelist serialization for
// the private dima-growth engine (see dima-growth/README.md). Pure: no I/O and
// no side effects on import. Only node:crypto is used.
import { createHmac } from 'node:crypto';

export const PLATFORMS = ['twitch', 'kick'] as const;
export const SCOPES = ['authorized', 'ecosystem'] as const;
export const SOURCES = ['direct', 'referral', 'search', 'social', 'email', 'paid', 'twitch', 'kick', 'docs', 'partner', 'other'] as const;
export const MODULES = ['commands', 'timers', 'overlays', 'triggers', 'tts', 'moderation', 'alerts', 'ai',
    'rewards', 'sounds', 'widgets', 'analytics', 'goals', 'roulettes', 'pets', 'clips', 'games'] as const;
export const EVENT_TYPES = ['visit', 'signup', 'link', 'module_used', 'module_metric', 'stream_ended', 'stream_observed', 'product_action', 'registration_started', 'account_authorized', 'feature_configured', 'dashboard_return'] as const;
export const PRODUCT_ACTIONS = ['command_saved', 'overlay_saved', 'voice_selected', 'editor_limit_reached', 'credit_pack_purchased'] as const;
export const INPUT_ORIGINS = ['twitch', 'kick', 'creator_template', 'dashboard', 'unknown'] as const;
export const MEASUREMENT_SOURCES = ['provider', 'cdom'] as const;
export const COMMAND_KINDS = ['custom', 'built_in'] as const;
export const VOICE_TIERS = ['standard', 'quality', 'ai'] as const;
export const MODERATION_ACTIONS = ['ban', 'timeout', 'message_deleted', 'attack_mitigated'] as const;
export const MODERATION_REASONS = ['follow_bot', 'spam', 'ads', 'self_promotion', 'profanity', 'insults', 'scam', 'raid', 'rule', 'other'] as const;
export const MODERATION_INITIATORS = ['automatic', 'manual'] as const;
/** stream_observed: whether the bot is configured to operate on the broadcaster account at the observation. */
export const BOT_STATES = ['enabled', 'disabled', 'unknown'] as const;
export const CREATOR_PLANS = ['free', 'premium', 'pro'] as const;
/** Only applied actions are reported; already-banned, failed or unknown results are never sent. */
export const MODERATION_OUTCOMES = ['applied'] as const;

export type Platform = (typeof PLATFORMS)[number];
export type Scope = (typeof SCOPES)[number];
export type Source = (typeof SOURCES)[number];
export type Module = (typeof MODULES)[number];
export type EventType = (typeof EVENT_TYPES)[number];

export const MAX_COUNT = 1_000_000;
export const MAX_TTS_CHARACTERS = 1_000_000;
export const MAX_OVERLAY_SECONDS = 86_400;
export const MAX_STREAM_SECONDS = 604_800;
/** stream_observed: a sighting older than this when it reaches growth is history (late retry, replay), never a new observation. */
export const STREAM_OBSERVED_MAX_AGE_MS = 10 * 60_000;
/** stream_observed: clock skew tolerated for a sighting stamped slightly ahead of this host. */
export const STREAM_OBSERVED_MAX_SKEW_MS = 2 * 60_000;
/** stream_observed: one observation per stream per this interval while nothing changes (snapshot ticks are 5 min apart). */
export const STREAM_OBSERVED_REPEAT_MS = 10 * 60_000;
const MAX_RAW_ID_LENGTH = 512;

interface Common {
    /** 32 lowercase hex characters, from `GrowthIds.eventId`. */
    event_id: string;
    occurred_at: Date | string;
}
export interface VisitEvent extends Common { type: 'visit'; anon_ref: string; source: Source; campaign?: string }
export interface SignupEvent extends Common { type: 'signup'; creator_ref: string; anon_ref?: string }
export interface LinkEvent extends Common { type: 'link'; anon_ref: string; creator_ref: string }
export interface ModuleUsedEvent extends Common {
    type: 'module_used';
    platform: Platform;
    channel_ref: string;
    scope: Scope;
    module: Module;
    creator_ref?: string;
    stream_ref?: string;
    count?: number;
    plan_at_use?: 'free' | 'premium' | 'pro';
    /** module 'commands' only. */
    command_kind?: (typeof COMMAND_KINDS)[number];
    /** module 'tts' only; Unicode code points (see `countCodePoints`). */
    tts_characters?: number;
    input_origin?: (typeof INPUT_ORIGINS)[number];
    measured_by?: (typeof MEASUREMENT_SOURCES)[number];
    credits_spent?: number;
    voice_tier?: (typeof VOICE_TIERS)[number];
    /** module 'overlays' only. */
    overlay_seconds?: number;
    /** module 'moderation' only: all four or none; count must then be 1. */
    action?: (typeof MODERATION_ACTIONS)[number];
    reason?: (typeof MODERATION_REASONS)[number];
    initiator?: (typeof MODERATION_INITIATORS)[number];
    outcome?: (typeof MODERATION_OUTCOMES)[number];
}
export const MODULE_METRICS = {
    commands: ['created', 'enabled'], timers: ['active'], overlays: ['connected', 'component', 'active_seconds'],
    triggers: ['activated', 'actions'], tts: ['credits', 'characters'], ai: ['requests', 'credits', 'tokens'],
    pets: ['sessions', 'interactions', 'active_seconds'], alerts: ['delivered'],
} as const satisfies Partial<Record<Module, readonly string[]>>;
export type Metric = (typeof MODULE_METRICS)[keyof typeof MODULE_METRICS][number];
export interface ModuleMetricEvent extends Common {
    type: 'module_metric';
    platform: Platform;
    channel_ref: string;
    scope: Scope;
    module: Module;
    metric: Metric;
    value: number;
    creator_ref?: string;
    stream_ref?: string;
}
export interface StreamEndedEvent extends Common {
    type: 'stream_ended';
    platform: Platform;
    channel_ref: string;
    stream_ref: string;
    scope: Scope;
    creator_ref?: string;
    stream_seconds: number;
}
/**
 * A verified, fresh sighting of a live stream (EventSub online or a Helix confirmation), at the time it was seen.
 * No scope, count, module or duration: duration stays with stream_ended.
 */
export interface StreamObservedEvent extends Common {
    type: 'stream_observed';
    platform: Platform;
    creator_ref: string;
    channel_ref: string;
    stream_ref: string;
    bot_state: (typeof BOT_STATES)[number];
    plan_at_use?: (typeof CREATOR_PLANS)[number];
}
export interface ProductActionEvent extends Common {
    type: 'product_action';
    creator_ref: string;
    product_action: (typeof PRODUCT_ACTIONS)[number];
}
export type EnrollmentEvent = Common & (
    | { type: 'registration_started'; anon_ref: string }
    | { type: 'dashboard_return'; creator_ref: string }
    | { type: 'account_authorized'; creator_ref: string; platform: Platform; channel_ref: string; account_role: 'broadcaster' | 'bot' }
    | { type: 'feature_configured'; creator_ref: string; platform: Platform; channel_ref: string; module: Module }
);
export type GrowthEvent = EnrollmentEvent | ProductActionEvent | VisitEvent | SignupEvent | LinkEvent | ModuleUsedEvent | ModuleMetricEvent | StreamEndedEvent | StreamObservedEvent;

/** Wire form: whitelisted fields only, frozen. */
export type SerializedEvent = Readonly<Record<string, string | number>>;

export class GrowthValidationError extends Error {
    constructor(readonly field: string, message: string) {
        super(`${field}: ${message}`); // never echoes the submitted value
        this.name = 'GrowthValidationError';
    }
}

const fail = (field: string, msg: string): never => { throw new GrowthValidationError(field, msg); };
const has = <T extends string>(list: readonly T[], v: unknown): v is T => typeof v === 'string' && (list as readonly string[]).includes(v);
const isHex = (v: unknown, n: number): v is string => typeof v === 'string' && v.length === n && /^[0-9a-f]+$/.test(v);
const RFC3339 = /^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{1,9})?(Z|[+-][0-9]{2}:[0-9]{2})$/;

function intIn(field: string, v: unknown, min: number, max: number): number {
    if (typeof v !== 'number' || !Number.isSafeInteger(v) || v < min || v > max) fail(field, `must be an integer from ${min} to ${max}`);
    return v as number;
}

/** Counts Unicode code points; throws on lone surrogates. */
export function countCodePoints(text: string): number {
    if (typeof text !== 'string' || !text.isWellFormed()) fail('text', 'must be a well-formed string');
    let n = 0;
    for (const _ of text) n++;
    return n;
}

/** Mirrors validCampaign in dima-growth/event.go. */
export function isValidCampaign(s: unknown): s is string {
    if (typeof s !== 'string' || s === '' || !s.isWellFormed() || Buffer.byteLength(s, 'utf8') > 192) return false;
    let runes = 0, marks = 0, prevSep = false, prevBase = false;
    for (const ch of s) {
        if (++runes > 64) return false;
        const cp = ch.codePointAt(0)!;
        if (ch === '-' || ch === '_') {
            if (runes === 1 || prevSep) return false;
            prevSep = true; prevBase = false; marks = 0;
        } else if ((/\p{L}/u.test(ch) && !/[\p{Lu}\p{Lt}]/u.test(ch)) || /\p{Nd}/u.test(ch)) {
            prevSep = false; prevBase = true; marks = 0;
        } else if (/[\p{Mn}\p{Mc}]/u.test(ch) && !isIgnorableMark(cp)) {
            if (!prevBase || ++marks > 3) return false;
        } else {
            return false;
        }
    }
    return !prevSep;
}
const isIgnorableMark = (r: number) => r === 0x034f || (r >= 0xfe00 && r <= 0xfe0f) || (r >= 0xe0100 && r <= 0xe01ef) || (r >= 0x180b && r <= 0x180f);

function occurredAt(v: unknown): string {
    if (v instanceof Date) {
        if (Number.isNaN(v.getTime())) fail('occurred_at', 'invalid date');
        return v.toISOString();
    }
    if (typeof v !== 'string' || !RFC3339.test(v) || Number.isNaN(Date.parse(v))) fail('occurred_at', 'must be an RFC 3339 timestamp');
    return v as string;
}

const ALLOWED: Record<EventType, { required: string[]; optional: string[] }> = {
    visit: { required: ['anon_ref', 'source'], optional: ['campaign'] },
    signup: { required: ['creator_ref'], optional: ['anon_ref'] },
    link: { required: ['anon_ref', 'creator_ref'], optional: [] },
    registration_started: { required: ['anon_ref'], optional: [] },
    dashboard_return: { required: ['creator_ref'], optional: [] },
    account_authorized: { required: ['creator_ref', 'platform', 'channel_ref', 'account_role'], optional: [] },
    feature_configured: { required: ['creator_ref', 'platform', 'channel_ref', 'module'], optional: [] },
    product_action: { required: ['creator_ref', 'product_action'], optional: [] },
    module_used: {
        required: ['platform', 'channel_ref', 'scope', 'module'],
        optional: ['creator_ref', 'stream_ref', 'count', 'plan_at_use', 'command_kind', 'tts_characters', 'voice_tier', 'input_origin', 'measured_by', 'credits_spent', 'overlay_seconds', 'action', 'reason', 'initiator', 'outcome'],
    },
    module_metric: { required: ['platform', 'channel_ref', 'scope', 'module', 'metric', 'value'], optional: ['creator_ref', 'stream_ref'] },
    stream_ended: { required: ['platform', 'channel_ref', 'stream_ref', 'scope', 'stream_seconds'], optional: ['creator_ref'] },
    stream_observed: { required: ['platform', 'creator_ref', 'channel_ref', 'stream_ref', 'bot_state'], optional: ['plan_at_use'] },
};
const KNOWN_FIELDS = new Set(Object.values(ALLOWED).flatMap(({ required, optional }) => [...required, ...optional]));
const MODULE_FIELDS: Record<string, Module> = {
    command_kind: 'commands', tts_characters: 'tts', voice_tier: 'tts', input_origin: 'tts', measured_by: 'tts', credits_spent: 'tts', overlay_seconds: 'overlays',
    action: 'moderation', reason: 'moderation', initiator: 'moderation', outcome: 'moderation',
};
const MODERATION_TUPLE = ['action', 'reason', 'initiator', 'outcome'] as const;

/**
 * Strictly validates one event and returns a new frozen object holding only
 * the whitelisted wire fields, in a fixed order. Throws GrowthValidationError.
 */
export function serializeEvent(input: GrowthEvent): SerializedEvent {
    if (input === null || typeof input !== 'object') fail('event', 'must be an object');
    const e = input as unknown as Record<string, unknown>;
    if (!has(EVENT_TYPES, e.type)) fail('type', 'unknown event type');
    const type = e.type as EventType;
    if (!isHex(e.event_id, 32)) fail('event_id', 'must be 32 lowercase hex characters');
    const spec = ALLOWED[type];
    const allowed = new Set(['type', 'event_id', 'occurred_at', ...spec.required, ...spec.optional]);
    for (const key of Object.keys(e)) {
        if (!allowed.has(key)) fail(KNOWN_FIELDS.has(key) ? key : 'event', `not allowed for type ${type}`);
    }
    const present = (k: string) => e[k] !== undefined;
    for (const k of spec.required) if (!present(k)) fail(k, `required for type ${type}`);

    const out: Record<string, string | number> = { event_id: e.event_id as string, occurred_at: occurredAt(e.occurred_at), type };
    for (const k of [...spec.required, ...spec.optional]) {
        if (!present(k)) continue;
        const v = e[k];
        const owner = MODULE_FIELDS[k];
        if (owner && type === 'module_used' && e.module !== owner) fail(k, `only allowed for module ${owner}`);
        switch (k) {
            case 'anon_ref': case 'creator_ref': case 'channel_ref': case 'stream_ref':
                if (!isHex(v, 64)) fail(k, 'must be 64 lowercase hex characters'); break;
            case 'account_role': if (v !== 'broadcaster' && v !== 'bot') fail(k, 'unknown account role'); break;
            case 'bot_state': if (!has(BOT_STATES, v)) fail(k, 'must be enabled, disabled or unknown'); break;
            case 'platform': if (!has(PLATFORMS, v)) fail(k, 'must be twitch or kick'); break;
            case 'scope': if (!has(SCOPES, v)) fail(k, 'must be authorized or ecosystem'); break;
            case 'module': if (!has(MODULES, v)) fail(k, 'unknown module'); break;
            case 'source': if (!has(SOURCES, v)) fail(k, 'unknown source'); break;
            case 'campaign': if (!isValidCampaign(v)) fail(k, 'must be a lowercase slug of at most 64 characters'); break;
            case 'metric':
                if (!has(MODULE_METRICS[e.module as keyof typeof MODULE_METRICS] ?? [], v)) fail(k, 'metric does not belong to module');
                break;
            case 'value': intIn(k, v, 1, 1_000_000_000); break;
            case 'plan_at_use':
                if (!present('creator_ref') || !has(CREATOR_PLANS, v)) fail(k, 'expected a known creator plan');
                break;
            case 'count': intIn(k, v, 1, MAX_COUNT); break;
            case 'command_kind': if (!has(COMMAND_KINDS, v)) fail(k, 'must be custom or built_in'); break;
            case 'tts_characters': intIn(k, v, 1, MAX_TTS_CHARACTERS); break;
            case 'product_action': if (!has(PRODUCT_ACTIONS, v)) fail(k, 'unknown product action'); break;
            case 'input_origin':
                if (!has(INPUT_ORIGINS, v) || (has(PLATFORMS, v) && v !== e.platform)) fail(k, 'invalid input origin');
                break;
            case 'measured_by':
                if (!has(MEASUREMENT_SOURCES, v) || !present('tts_characters')) fail(k, 'requires a known source and character count');
                break;
            case 'credits_spent': intIn(k, v, 1, 9_999_999); break;
            case 'voice_tier': if (!has(VOICE_TIERS, v)) fail(k, 'must be standard, quality or ai'); break;
            case 'overlay_seconds': intIn(k, v, 1, MAX_OVERLAY_SECONDS); break;
            case 'stream_seconds': intIn(k, v, 1, MAX_STREAM_SECONDS); break;
            case 'action': if (!has(MODERATION_ACTIONS, v)) fail(k, 'unknown action'); break;
            case 'reason': if (!has(MODERATION_REASONS, v)) fail(k, 'unknown reason'); break;
            case 'initiator': if (!has(MODERATION_INITIATORS, v)) fail(k, 'must be automatic or manual'); break;
            case 'outcome': if (!has(MODERATION_OUTCOMES, v)) fail(k, 'only applied outcomes are reported'); break;
        }
        out[k] = v as string | number;
    }
    if (type === 'module_used') {
        const set = MODERATION_TUPLE.filter(present).length;
        if (set !== 0 && set !== MODERATION_TUPLE.length) fail('action', 'moderation needs action, reason, initiator and outcome together');
        if (set && present('count') && e.count !== 1) fail('count', 'must be 1 for a moderation action');
    }
    return Object.freeze(out);
}

// ---------------------------------------------------------------------------
// Pseudonymous refs and event IDs: HMAC-SHA256 with a per-kind domain and
// length-prefixed framing, so no two different inputs share a message.

export const MIN_HMAC_KEY_BYTES = 32;

export interface EventIdInput {
    type: EventType;
    /** Logical source receipt, e.g. an EventSub message ID or our own row ID. */
    receipt: string;
    platform?: Platform;
    channelId?: string;
    streamId?: string;
}

export interface GrowthIds {
    anonRef(anonId: string): string;
    /** Owner's internal user ID: one creator across every platform. */
    creatorRef(ownerId: string): string;
    channelRef(platform: Platform, channelId: string): string;
    streamRef(platform: Platform, channelId: string, streamId: string): string;
    eventId(input: EventIdInput): string;
    /** Exactly one stream_ended per stream. */
    streamEndedEventId(platform: Platform, channelId: string, streamId: string): string;
}

function rawId(field: string, v: unknown): string {
    if (typeof v !== 'string' || v.length === 0 || v.length > MAX_RAW_ID_LENGTH || !v.isWellFormed() || /[\p{Cc}]/u.test(v) || v.trim() !== v) {
        fail(field, `must be a well-formed string of 1 to ${MAX_RAW_ID_LENGTH} characters without control characters or outer spaces`);
    }
    return v as string;
}
function platformOf(field: string, v: unknown): Platform {
    if (!has(PLATFORMS, v)) fail(field, 'must be twitch or kick');
    return v as Platform;
}

/** Frames parts as [present:1][byteLength:u32be][utf8 bytes]; absent parts as [0]. */
function frame(parts: Array<string | undefined>): Buffer {
    const chunks: Buffer[] = [];
    for (const p of parts) {
        if (p === undefined) { chunks.push(Buffer.of(0)); continue; }
        const bytes = Buffer.from(p, 'utf8');
        const head = Buffer.alloc(5);
        head[0] = 1;
        head.writeUInt32BE(bytes.length, 1);
        chunks.push(head, bytes);
    }
    return Buffer.concat(chunks);
}

export function createGrowthIds(hmacKey: string): GrowthIds {
    if (typeof hmacKey !== 'string' || Buffer.byteLength(hmacKey, 'utf8') < MIN_HMAC_KEY_BYTES) {
        fail('hmacKey', `must be at least ${MIN_HMAC_KEY_BYTES} bytes`);
    }
    const key = Buffer.from(hmacKey, 'utf8');
    const mac = (domain: string, parts: Array<string | undefined>) =>
        createHmac('sha256', key).update(frame([`dima-growth/v1/${domain}`, ...parts])).digest('hex');

    const ids: GrowthIds = {
        anonRef: (anonId) => mac('anon', [rawId('anonId', anonId)]),
        creatorRef: (ownerId) => mac('creator', [rawId('ownerId', ownerId)]),
        channelRef: (platform, channelId) => mac('channel', [platformOf('platform', platform), rawId('channelId', channelId)]),
        streamRef: (platform, channelId, streamId) =>
            mac('stream', [platformOf('platform', platform), rawId('channelId', channelId), rawId('streamId', streamId)]),
        eventId(input) {
            if (input === null || typeof input !== 'object') fail('event', 'must be an object');
            if (!has(EVENT_TYPES, input.type)) fail('type', 'unknown event type');
            if (input.streamId !== undefined && input.channelId === undefined) fail('channelId', 'required with streamId');
            if (input.channelId !== undefined && input.platform === undefined) fail('platform', 'required with channelId');
            return mac('event', [
                input.type,
                input.platform === undefined ? undefined : platformOf('platform', input.platform),
                input.channelId === undefined ? undefined : rawId('channelId', input.channelId),
                input.streamId === undefined ? undefined : rawId('streamId', input.streamId),
                rawId('receipt', input.receipt),
            ]).slice(0, 32);
        },
        streamEndedEventId: (platform, channelId, streamId) =>
            ids.eventId({ type: 'stream_ended', platform, channelId, streamId, receipt: 'stream_ended' }),
    };
    return Object.freeze(ids);
}
