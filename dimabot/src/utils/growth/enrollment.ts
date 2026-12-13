import { randomUUID } from 'node:crypto';
import { createGrowthClient, growthConfigFromEnv, type GrowthClient } from './client.js';
import { saveEvent, deliveryWarning, wakeProduct, syncGate, scrubQueues, waitForWrites } from './delivery.js';
import { healthCounters } from './health_counters.js';
import { createGrowthIds, type GrowthIds, type ModuleUsedEvent, type Metric, SOURCES, type Module, type Platform, type Source } from './events.js';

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
    { type: 'stream_ended'; streamId: string; occurredAt: Date; stream_seconds: number };

const streamLookups = new Map<string, Promise<string | undefined>>();
async function activeStream(channelID: string, at: Date) {
    const { StreamSessionSchema } = await import('../../schemas/stream_session.schema.js');
    const session = await StreamSessionSchema.findOne({ channelID, status: { $in: ['live', 'offline', 'orphaned'] },
        started_at: { $lte: at }, $or: [{ ended_at: null }, { ended_at: { $gt: at } }] })
        .sort({started_at: -1}).select('stream_id').maxTimeMS(1000).lean();
    return session?.stream_id;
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

export function recordChannel(channel: string, milestone: Milestone): Promise<void> {
    // Supervised producers only need a pseudonym key. The dedicated delivery
    // worker holds the runtime bearer and never needs raw creator IDs.
    if (!runtime && !workerIds && process.env.CRON_SUPERVISOR === 'true' && process.env.GROWTH_HMAC_KEY) {
        try { workerIds = createGrowthIds(process.env.GROWTH_HMAC_KEY); }
        catch { deliveryWarning(); }
    }
    const ids = runtime?.ids ?? workerIds;
    if (!ids || !channel) return Promise.resolve();
    if (pending.size >= 512) { healthCounters().dropped(); deliveryWarning(); return Promise.resolve(); }
    // saveEvent never rejects and counts its own losses; this catches failures before it.
    const task = attribute(ids, channel, milestone).catch(() => { healthCounters().dropped(); deliveryWarning(); });
    pending.add(task);
    void task.then(() => pending.delete(task));
    return task;
}

async function attribute(ids: GrowthIds, channel: string, milestone: Milestone) {
    const occurred_at = ('occurredAt' in milestone && milestone.occurredAt) || new Date();
    const platform = 'twitch';
    const lookup = lookingUp.get(channel) ?? resolveBroadcaster(platform, channel).finally(() => lookingUp.delete(channel));
    lookingUp.set(channel, lookup);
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
    const scope = (account.actived && account.has_permissions) || account.chat_enabled ? 'authorized' : 'ecosystem';
    if (milestone.type === 'stream_ended') {
        const { type, streamId, stream_seconds } = milestone;
        await saveEvent({...base, scope, type, stream_seconds, stream_ref: ids.streamRef(platform, channel, streamId),
            event_id: ids.streamEndedEventId(platform, channel, streamId)});
        return;
    }
    const {receipt, streamId, occurredAt, ...details} = milestone;
    if (!receipt) return;
    const stream = streamId ?? await streamAt(channel, occurred_at);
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
