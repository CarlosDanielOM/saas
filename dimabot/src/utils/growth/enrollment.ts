import { randomUUID } from 'node:crypto';
import { createGrowthClient, growthConfigFromEnv, type GrowthClient } from './client.js';
import { saveEvent, deliveryWarning, wakeProduct, syncGate, scrubQueues, waitForWrites } from './delivery.js';
import { healthCounters } from './health_counters.js';
import { createGrowthIds, type GrowthIds, type ModuleUsedEvent, type Metric, SOURCES, type Module, type Platform, type Source,
    type StreamObservedEvent, BOT_STATES, PLATFORMS, STREAM_OBSERVED_MAX_AGE_MS, STREAM_OBSERVED_MAX_SKEW_MS, STREAM_OBSERVED_REPEAT_MS } from './events.js';

export const visitorId = (v: unknown): v is string => typeof v === 'string' && /^[a-f0-9]{32}$/.test(v);

type Acquisition = { event: 'visit'; visitor: string; source: Source } | { event: 'registration_started'; visitor: string };
export function acquisition(value: unknown): Acquisition | null {
    if (!value || typeof value !== 'object' || Array.isArray(value)) return null;
    const { event, visitor, source } = value as Record<string, unknown>;
    if (!visitorId(visitor)) return null;
    const size = Object.keys(value).length;
    if (event === 'visit' && size === 3 && SOURCES.includes(source as Source)) return { event, visitor, source: source as Source };
    if (event === 'registration_started' && size === 2) return { event, visitor };
    return null;
}

type Account = { type: string; id: string; account_role?: string; actived?: boolean; has_permissions?: boolean; chat_enabled?: boolean };
type Creator = { _id: unknown; accounts: readonly Account[] };
export function broadcaster(user: Creator, platform: Platform, id: string) {
    return user.accounts.find(a => a.type === platform && a.id === id && (a.account_role == null || a.account_role === 'broadcaster'));
}
export const broadcasterQuery = (platform: Platform, id: string) => ({
    accounts: { $elemMatch: { type: platform, id, account_role: { $ne: 'bot' } } },
});

// Resolve only the authenticated platform ID, never a request-supplied creator or an administered channel.
export async function resolveBroadcaster(platform: Platform, id: string) {
    if (!id) return null;
    const { default: Users } = await import('../../schemas/users.schema.js');
    const users = await Users.find(broadcasterQuery(platform, id))
        .select('_id plan_tier accounts.type accounts.id accounts.account_role accounts.actived accounts.chat_enabled accounts.has_permissions')
        .limit(2).maxTimeMS(1500).lean();
    if (users.length !== 1 || !broadcaster(users[0], platform, id)) return null;
    return users[0];
}

let runtime: GrowthClient | undefined;
let product = false;
let workerIds: GrowthIds | undefined;
let configured = false;

// Only the API has the preference, erasure and product capabilities. Other
// processes using this library do nothing unless explicitly configured.
export function startGrowth(service: 'api' | 'bot') {
    if (!process.env.GROWTH_URL && !process.env.GROWTH_HMAC_KEY && !process.env.GROWTH_INGEST_KEY) return;
    const config = growthConfigFromEnv(process.env);
    if (!config || config.url !== 'http://dima-growth:3212') throw new Error('incomplete private growth configuration');
    if (['READ', 'BUSINESS', 'SIGNALS'].some(role => process.env['GROWTH_' + role + '_KEY'])) throw new Error('unexpected growth privilege');
    if (service === 'bot' && (process.env.GROWTH_ADMIN_READ_KEY || config.eraseKey || process.env.GROWTH_PREFERENCES_KEY || process.env.GROWTH_PRODUCT_KEY)) {
        throw new Error('unexpected privileged growth key on bot');
    }
    if (service === 'api') {
        const { GROWTH_PREFERENCES_KEY: preference, GROWTH_PRODUCT_KEY: ingestKey } = process.env;
        if (!preference || !/^[\x21-\x7e]{32,512}$/.test(preference) || !ingestKey || !/^[\x21-\x7e]{32,512}$/.test(ingestKey) || !config.eraseKey ||
            new Set([config.ingestKey, preference, ingestKey, config.eraseKey, config.hmacKey]).size !== 5) throw new Error('incomplete growth API roles');
        const read = process.env.GROWTH_ADMIN_READ_KEY;
        if (read && (!/^[\x21-\x7e]{32,512}$/.test(read) ||
            [config.ingestKey, preference, ingestKey, config.eraseKey, config.hmacKey].includes(read))) {
            throw new Error('invalid growth reporting credentials');
        }
        product = true;
        wakeProduct();
    }
    runtime = createGrowthClient(config);
    configured = true;
    // Producer heartbeat and counters: one write per minute, never per event.
    const counters = healthCounters();
    counters.identify(service);
    void counters.start();
}

// Give already queued batches a bounded chance to finish on service shutdown.
export async function closeGrowth() {
    await Promise.race([
        Promise.all([runtime?.close(2500), Promise.all([...pending]).then(waitForWrites).then(() => healthCounters().stop())]),
        new Promise(resolve => setTimeout(resolve, 3000).unref()),
    ]);
}

export function collectAcquisition(input: Acquisition) {
    if (!runtime) return false;
    const anon_ref = runtime.ids.anonRef(input.visitor);
    const common = { anon_ref, occurred_at: new Date(), event_id: runtime.ids.eventId({type: input.event, receipt: randomUUID()}) };
    return saveEvent(input.event === 'visit' ? { ...common, type: 'visit', source: input.source }
        : { ...common, type: 'registration_started' });
}

export function recordLogin(ownerId: string, visitor: unknown, signup: boolean) {
    if (!runtime) return;
    const { ids } = runtime;
    const creator_ref = ids.creatorRef(ownerId);
    // Keep signup independent of a late/conflicting visitor link on a shared browser.
    const occurred_at = new Date();
    if (signup) saveEvent({ type: 'signup', occurred_at, creator_ref, event_id: ids.eventId({ type: 'signup', receipt: ownerId }) });
    if (visitorId(visitor)) saveEvent({ type: 'link', occurred_at, creator_ref, anon_ref: ids.anonRef(visitor),
        event_id: ids.eventId({ type: 'link', receipt: randomUUID() }) });
    if (!signup) recordReturn(ownerId);
}

const returned = new Map<string, number>();
export function recordReturn(ownerId: string) {
    if (!runtime) return;
    const creator_ref = runtime.ids.creatorRef(ownerId);
    const now = new Date();
    // Bound repeated dashboard refreshes without rounding the event across a cohort boundary.
    if ((returned.get(creator_ref) ?? 0) > +now) return;
    if (returned.size >= 10000) returned.clear();
    returned.set(creator_ref, +now + 60_000);
    void saveEvent({ type: 'dashboard_return', creator_ref, occurred_at: now,
        event_id: runtime.ids.eventId({ type: 'dashboard_return', receipt: randomUUID() }) }).then(saved => {
        if (!saved) returned.delete(creator_ref);
    });
}

export function recordAuthorization(user: Creator, platform: Platform, id: string) {
    if (!runtime || !broadcaster(user, platform, id)) return;
    const { ids } = runtime;
    saveEvent({ type: 'account_authorized', creator_ref: ids.creatorRef(String(user._id)), platform,
        channel_ref: ids.channelRef(platform, id), account_role: 'broadcaster', occurred_at: new Date(),
        event_id: ids.eventId({ type: 'account_authorized', platform, channelId: id, receipt: randomUUID() }) });
}

// Coalesce simultaneous lookups without caching a previous grant after revocation.
const lookingUp = new Map<string, ReturnType<typeof resolveBroadcaster>>();
const pending = new Set<Promise<void>>();
type Details = Omit<ModuleUsedEvent, 'event_id' | 'occurred_at' | 'creator_ref' | 'scope' | 'platform' | 'channel_ref' | 'stream_ref' | 'plan_at_use'>;
type Milestone = { type: 'feature_configured'; module: Module; ownerAction: boolean } | { type: 'dashboard_return' } |
    ({ occurredAt?: Date; streamId?: string; receipt: string } & (Details |
    { type: 'module_metric'; module: Module; metric: Metric; value: number })) |
    { type: 'stream_ended'; streamId: string; occurredAt: Date; stream_seconds: number } |
    /** A verified sighting of `streamId` live at `occurredAt`; `receipt` names the source sighting (stable across retries). */
    { type: 'stream_observed'; streamId: string; occurredAt: Date; receipt: string };

// ---------------------------------------------------------------------------
// stream_observed (Step 4.6): a creator is active while their stream is live with the bot configured on it, even when
// no module is used and nobody opens the dashboard. Only fresh, verified sightings count; repeats are throttled.

/** Tick jitter: a tick a few seconds early still counts as the next interval. */
const STREAM_OBSERVED_JITTER_MS = 30_000;
const STREAM_OBSERVED_MAX_TRACKED = 20_000;
const MAX_OBSERVED_RECEIPT_LENGTH = 400;

type BotState = (typeof BOT_STATES)[number];
type BotAccount = Pick<Account, 'actived' | 'has_permissions' | 'chat_enabled'>;

/**
 * Whether the bot is configured to operate on this broadcaster account: (actived && has_permissions) || chat_enabled.
 * `disabled` only when the stored flags prove it; missing or malformed flags that leave it open are `unknown`.
 * It promises no connected socket and no uptime.
 */
export function botState(account: BotAccount | null | undefined): BotState {
    if (!account) return 'unknown';
    const { actived, has_permissions, chat_enabled } = account;
    if ((actived === true && has_permissions === true) || chat_enabled === true) return 'enabled';
    if (chat_enabled === false && (actived === false || has_permissions === false)) return 'disabled';
    return 'unknown';
}

const PLANS = new Set(['free', 'premium', 'pro']);
const planOf = (plan: unknown) => typeof plan === 'string' && PLANS.has(plan) ? plan as 'free' | 'premium' | 'pro' : undefined;

/**
 * The stream_observed event for one sighting, or null when it is stale, from the future or malformed. Its ID is a
 * function of everything it carries (sighting receipt, exact time, bot state, plan, owner), so a retry of the same
 * sighting deduplicates and a sighting whose state changed between attempts becomes its own event, never a conflict.
 */
export function streamObservedEvent(ids: GrowthIds, input: {
    platform: Platform; channel: string; streamId: string; owner: string; plan?: unknown; account: BotAccount | null | undefined;
    receipt: string; observedAt: Date; now?: number;
}): StreamObservedEvent | null {
    const at = input.observedAt instanceof Date ? input.observedAt.getTime() : NaN;
    const now = input.now ?? Date.now();
    if (!Number.isFinite(at) || now - at > STREAM_OBSERVED_MAX_AGE_MS || at - now > STREAM_OBSERVED_MAX_SKEW_MS) return null;
    if (!PLATFORMS.includes(input.platform) || !input.channel || !input.streamId || !input.owner) return null;
    if (typeof input.receipt !== 'string' || !input.receipt || input.receipt.length > MAX_OBSERVED_RECEIPT_LENGTH) return null;
    const bot_state = botState(input.account);
    const plan = planOf(input.plan);
    const { platform, channel, streamId } = input;
    return {
        type: 'stream_observed', occurred_at: new Date(at), platform,
        creator_ref: ids.creatorRef(input.owner), channel_ref: ids.channelRef(platform, channel),
        stream_ref: ids.streamRef(platform, channel, streamId), bot_state, ...(plan ? { plan_at_use: plan } : {}),
        event_id: ids.eventId({ type: 'stream_observed', platform, channelId: channel, streamId,
            receipt: `observed/${input.receipt}/${at}/${bot_state}/${plan ?? '-'}/${input.owner}` }),
    };
}

/**
 * Per-process repeat limit: a stream is reported again after STREAM_OBSERVED_REPEAT_MS, or at once when its bot state
 * or plan changed. Bounded; a restart forgets it, so the first sighting after a restart is always reported.
 */
export function createObservationThrottle(repeatMs = STREAM_OBSERVED_REPEAT_MS, maxTracked = STREAM_OBSERVED_MAX_TRACKED) {
    const last = new Map<string, { at: number; state: string }>();
    return {
        /** Claims the slot for this sighting; false when it repeats one already reported. */
        claim(key: string, at: number, state: string): boolean {
            const prev = last.get(key);
            if (prev && prev.state === state && (at < prev.at || at - prev.at < repeatMs - STREAM_OBSERVED_JITTER_MS)) return false;
            if (!prev && last.size >= maxTracked) {
                for (const [k, v] of last) if (at - v.at > 2 * repeatMs) last.delete(k);
                while (last.size >= maxTracked) last.delete(last.keys().next().value!);
            }
            last.delete(key);
            last.set(key, { at, state });
            return true;
        },
        /** The sighting was not stored: let the next one try again (only if no newer one claimed the slot). */
        release(key: string, at: number) {
            if (last.get(key)?.at === at) last.delete(key);
        },
        size: () => last.size,
    };
}
const observations = createObservationThrottle();

/** A live session with no Helix sighting for this long is stale: the snapshot worker would have closed it after two misses. */
export const LIVE_ATTRIBUTION_STALE_MS = 20 * 60_000;

/**
 * Whether an action at `at` belongs to this session (already bounded by started_at/ended_at). A live session counts
 * only while recently seen live; a session closed by the snapshot fallback only up to its last verified sighting,
 * because its ended_at is when the misses were noticed, minutes after the real end. EventSub and superseded closures
 * carry exact bounds. Unknown sightings (older rows) keep the stored bounds.
 */
export function sessionCovers(session: { status?: unknown; closure_source?: unknown; ended_at?: unknown; last_seen_live_at?: unknown }, at: Date): boolean {
    const t = at.getTime();
    const seen = session.last_seen_live_at ? new Date(session.last_seen_live_at as string | Date).getTime() : NaN;
    if (!Number.isFinite(t)) return false;
    if (!Number.isFinite(seen)) return true;
    if (session.status === 'live' && session.ended_at == null) return t - seen <= LIVE_ATTRIBUTION_STALE_MS;
    if (session.status === 'orphaned' && session.closure_source === 'snapshot') return t <= seen;
    return true;
}

const streamLookups = new Map<string, Promise<string | undefined>>();
async function activeStream(channelID: string, at: Date) {
    const { StreamSessionSchema } = await import('../../schemas/stream_session.schema.js');
    const session = await StreamSessionSchema.findOne({ channelID, status: { $in: ['live', 'offline', 'orphaned'] },
        started_at: { $lte: at }, $or: [{ ended_at: null }, { ended_at: { $gt: at } }] })
        .sort({started_at: -1}).select('stream_id status closure_source ended_at last_seen_live_at').maxTimeMS(1000).lean();
    // A temporary fallback ID can be replaced by Helix. Counting it would
    // manufacture two streams when the real provider ID arrives.
    return session && !session.stream_id.startsWith('stream-') && sessionCovers(session, at) ? session.stream_id : undefined;
}

function streamAt(channel: string, at: Date) {
    const key = channel + '/' + at.getTime();
    const lookup = streamLookups.get(key) ?? activeStream(channel, at).catch(() => {
        deliveryWarning();
        return undefined;
    }).finally(() => streamLookups.delete(key));
    streamLookups.set(key, lookup);
    return lookup;
}

/**
 * Records a milestone for the broadcaster account `channel` on `platform` (Twitch unless named). Kick is accepted with
 * platform-qualified refs and IDs, but nothing infers a Kick stream: Twitch stream sessions are never looked up for it,
 * so a Kick stream ref exists only when the caller passes the stream ID.
 */
export function recordChannel(channel: string, milestone: Milestone, platform: Platform = 'twitch'): Promise<void> {
    // Supervised producers only need a pseudonym key. The dedicated delivery
    // worker holds the runtime bearer and never needs raw creator IDs.
    if (!runtime && !workerIds && process.env.CRON_SUPERVISOR === 'true' && process.env.GROWTH_HMAC_KEY) {
        try { workerIds = createGrowthIds(process.env.GROWTH_HMAC_KEY); }
        catch { deliveryWarning(); }
    }
    const ids = runtime?.ids ?? workerIds;
    if (!ids || !channel || !PLATFORMS.includes(platform)) return Promise.resolve();
    if (pending.size >= 512) { healthCounters().dropped(); deliveryWarning(); return Promise.resolve(); }
    // saveEvent never rejects and counts its own losses; this catches failures before it.
    const task = attribute(ids, platform, channel, milestone).catch(() => { healthCounters().dropped(); deliveryWarning(); });
    pending.add(task);
    void task.then(() => pending.delete(task));
    return task;
}

async function attribute(ids: GrowthIds, platform: Platform, channel: string, milestone: Milestone) {
    const occurred_at = ('occurredAt' in milestone && milestone.occurredAt) || new Date();
    // A stale sighting needs no account lookup.
    if (milestone.type === 'stream_observed' && Date.now() - occurred_at.getTime() > STREAM_OBSERVED_MAX_AGE_MS) return;
    const lookupKey = platform + ':' + channel;
    const lookup = lookingUp.get(lookupKey) ?? resolveBroadcaster(platform, channel).finally(() => lookingUp.delete(lookupKey));
    lookingUp.set(lookupKey, lookup);
    const user = await lookup;
    if (!user) return;
    const owner = String(user._id);
    if (milestone.type === 'dashboard_return') return recordReturn(owner);
    const account = broadcaster(user, platform, channel)!;
    const creator_ref = ids.creatorRef(owner);
    const base = { occurred_at, creator_ref, platform, channel_ref: ids.channelRef(platform, channel) } as const;
    if (milestone.type === 'feature_configured') {
        const { type, module } = milestone;
        const event_id = ids.eventId({type, platform, channelId: channel, receipt: randomUUID()});
        await saveEvent({ ...base, event_id, type, module });
        const action = module === 'commands' ? 'command_saved' : module === 'overlays' ? 'overlay_saved' : null;
        if (product && milestone.ownerAction && action) await saveEvent({ type: 'product_action', product_action: action,
            creator_ref, occurred_at, event_id: ids.eventId({ type: 'product_action', receipt: event_id }) });
        return;
    }
    if (milestone.type === 'stream_observed') {
        const event = streamObservedEvent(ids, { platform, channel, streamId: milestone.streamId, owner, plan: user.plan_tier,
            account, receipt: milestone.receipt, observedAt: milestone.occurredAt });
        if (!event) return;
        const key = platform + ':' + channel + '/' + milestone.streamId, at = milestone.occurredAt.getTime();
        if (!observations.claim(key, at, event.bot_state + '/' + (event.plan_at_use ?? '-') + '/' + owner)) return;
        if (!await saveEvent(event)) observations.release(key, at);
        return;
    }
    const scope = (account.actived && account.has_permissions) || account.chat_enabled ? 'authorized' : 'ecosystem';
    if (milestone.type === 'stream_ended') {
        const { type, streamId, stream_seconds } = milestone;
        await saveEvent({...base, scope, type, stream_seconds, stream_ref: ids.streamRef(platform, channel, streamId),
            event_id: ids.streamEndedEventId(platform, channel, streamId)});
        return;
    }
    const {receipt, streamId, occurredAt, ...details} = milestone;
    if (!receipt) return;
    // Stream sessions are Twitch-only (keyed by Twitch channel ID): another platform gets a stream only from its caller.
    const stream = streamId ?? (platform === 'twitch' ? await streamAt(channel, occurred_at) : undefined);
    const prefix = details.type === 'module_metric' ? details.module + '/' + details.metric : details.module;
    const event_id = ids.eventId({type: details.type, platform, channelId: channel, receipt: prefix + '/' + receipt});
    // Free creators can use commands for months without any billing receipt.
    // Keep an absent plan unknown. Only the server-resolved account supplies it.
    const plan = user.plan_tier;
    const planField = details.type === 'module_used' && (plan === 'free' || plan === 'premium' || plan === 'pro')
        ? {plan_at_use: plan} : {};
    await saveEvent({...base, ...details, ...planField, scope, event_id, stream_ref: stream ? ids.streamRef(platform, channel, stream) : undefined});
}

export async function eraseGrowth(ownerId: string) {
    if (!configured && !process.env.GROWTH_URL) return;
    if (!runtime || !product) throw new Error('growth erasure unavailable');
    const ref = runtime.ids.creatorRef(ownerId);
    returned.delete(ref);
    await scrubQueues(ref);
    await runtime.eraseCreator(ref, 6500);
    await syncGate(ref, Number.MAX_SAFE_INTEGER, true, true);
}

export async function preferencesFor(ownerId: string, snapshot?: unknown) {
    if (!runtime || !process.env.GROWTH_PREFERENCES_KEY) throw new Error('growth preferences unavailable');
    const ref = runtime.ids.creatorRef(ownerId);
    const response = await fetch('http://dima-growth:3212/v1/preferences', {
        headers: { authorization: 'Bearer ' + process.env.GROWTH_PREFERENCES_KEY, 'X-Creator-Ref': ref, 'Content-Type': 'application/json' },
        method: snapshot === undefined ? 'GET' : 'PUT', body: snapshot === undefined ? undefined : JSON.stringify(snapshot),
        signal: AbortSignal.timeout(3500), redirect: 'error',
    });
    if (!response.ok) {
        await response.body?.cancel();
        return { status: [400, 409].includes(response.status) ? response.status : 503, body: { error: true } };
    }
    const body = await response.json() as Record<string, unknown>;
    if (!Number.isSafeInteger(body.version) || typeof body.product_analytics !== 'boolean') throw new Error('invalid growth preferences');
    await syncGate(ref, Number(body.version), !body.product_analytics);
    if (body.product_analytics === false) returned.delete(ref);
    return { status: 200, body };
}
