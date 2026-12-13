import { randomUUID } from 'node:crypto';
import { createGrowthClient, growthConfigFromEnv, type GrowthClient } from './client.js';
import { SOURCES, type Module, type Platform, type Source } from './events.js';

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
        .select('_id accounts.type accounts.id accounts.account_role accounts.actived accounts.chat_enabled accounts.has_permissions')
        .limit(2).maxTimeMS(1500).lean();
    if (users.length !== 1 || !broadcaster(users[0], platform, id)) return null;
    return users[0];
}

let runtime: GrowthClient | undefined;
let product: GrowthClient | undefined;
let configured = false;

// Only the API has the preference, erasure and product capabilities. Other
// processes using this library do nothing unless explicitly configured.
export function startGrowth(service: 'api' | 'bot') {
    if (!process.env.GROWTH_URL && !process.env.GROWTH_HMAC_KEY && !process.env.GROWTH_INGEST_KEY) return;
    const config = growthConfigFromEnv(process.env);
    if (!config || config.url !== 'http://dima-growth:3212') throw new Error('incomplete private growth configuration');
    if (service === 'bot' && (config.eraseKey || process.env.GROWTH_PREFERENCES_KEY || process.env.GROWTH_PRODUCT_KEY)) {
        throw new Error('unexpected privileged growth key on bot');
    }
    if (service === 'api') {
        const { GROWTH_PREFERENCES_KEY: preference, GROWTH_PRODUCT_KEY: ingestKey } = process.env;
        if (!preference || !/^[\x21-\x7e]{32,512}$/.test(preference) || !ingestKey || !config.eraseKey ||
            new Set([config.ingestKey, preference, ingestKey, config.eraseKey, config.hmacKey]).size !== 5) throw new Error('incomplete growth API roles');
        product = createGrowthClient({ url: config.url, hmacKey: config.hmacKey, ingestKey, role: 'product', flushIntervalMs: 300 });
    }
    runtime = createGrowthClient({ ...config, flushIntervalMs: 300 });
    configured = true;
}

// Give already queued batches a bounded chance to finish on service shutdown.
export async function closeGrowth() {
    await Promise.all([runtime?.close(2500), product?.close(2500)]);
}

export function collectAcquisition(input: Acquisition) {
    if (!runtime) return false;
    const anon_ref = runtime.ids.anonRef(input.visitor);
    const common = { anon_ref, occurred_at: new Date(), event_id: runtime.ids.eventId({type: input.event, receipt: randomUUID()}) };
    return runtime.submit(input.event === 'visit' ? { ...common, type: 'visit', source: input.source }
        : { ...common, type: 'registration_started' });
}

export function recordLogin(ownerId: string, visitor: unknown, signup: boolean) {
    if (!runtime) return;
    const { ids } = runtime;
    const creator_ref = ids.creatorRef(ownerId);
    // Keep signup independent of a late/conflicting visitor link on a shared browser.
    const occurred_at = new Date();
    if (signup) runtime.submit({ type: 'signup', occurred_at, creator_ref, event_id: ids.eventId({ type: 'signup', receipt: ownerId }) });
    if (visitorId(visitor)) runtime.submit({ type: 'link', occurred_at, creator_ref, anon_ref: ids.anonRef(visitor),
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
    if (runtime.submit({ type: 'dashboard_return', creator_ref, occurred_at: now,
        event_id: runtime.ids.eventId({ type: 'dashboard_return', receipt: randomUUID() }) })) returned.set(creator_ref, +now + 60_000);
}

export function recordAuthorization(user: Creator, platform: Platform, id: string) {
    if (!runtime || !broadcaster(user, platform, id)) return;
    const { ids } = runtime;
    runtime.submit({ type: 'account_authorized', creator_ref: ids.creatorRef(String(user._id)), platform,
        channel_ref: ids.channelRef(platform, id), account_role: 'broadcaster', occurred_at: new Date(),
        event_id: ids.eventId({ type: 'account_authorized', platform, channelId: id, receipt: randomUUID() }) });
}

// Coalesce simultaneous lookups without caching a previous grant after revocation.
const lookingUp = new Map<string, ReturnType<typeof resolveBroadcaster>>();
let pending = 0;
type Milestone = { type: 'feature_configured'; module: Module; ownerAction: boolean } |
    { type: 'module_used'; module: 'commands' | 'tts'; receipt: string } | { type: 'dashboard_return' };
export function recordChannel(channel: string, milestone: Milestone) {
    if (!runtime || !channel || pending >= 64) return;
    const client = runtime;
    const occurred_at = new Date();
    pending++;
    const lookup = lookingUp.get(channel) ?? resolveBroadcaster('twitch', channel);
    lookingUp.set(channel, lookup);
    void lookup.then(user => {
        if (!user) return;
        const owner = String(user._id);
        if (milestone.type === 'dashboard_return') return recordReturn(owner);
        const account = broadcaster(user, 'twitch', channel)!;
        const creator_ref = client.ids.creatorRef(owner);
        const platform = 'twitch';
        const { type, module } = milestone;
        const event_id = client.ids.eventId({ type, platform, channelId: channel,
            receipt: type === 'feature_configured' ? randomUUID() : module + '/' + milestone.receipt });
        const base = { event_id, occurred_at, creator_ref, platform, channel_ref: client.ids.channelRef(platform, channel), module } as const;
        if (type === 'module_used') {
            if (!milestone.receipt) return;
            const scope = (account.actived && account.has_permissions) || account.chat_enabled ? 'authorized' : 'ecosystem';
            client.submit({ ...base, type, scope });
            return;
        }
        client.submit({ ...base, type });
        // Only independent, owner-initiated dashboard saves can be product actions.
        const action = module === 'commands' ? 'command_saved' : module === 'overlays' ? 'overlay_saved' : null;
        if (product && milestone.ownerAction && action) product.submit({ type: 'product_action', product_action: action,
            creator_ref, occurred_at, event_id: product.ids.eventId({ type: 'product_action', receipt: event_id }) });
    }).catch(() => { console.warn('[growth] channel attribution unavailable'); }).finally(() => {
        pending--;
        if (lookingUp.get(channel) === lookup) lookingUp.delete(channel);
    });
}

export async function eraseGrowth(ownerId: string) {
    if (!configured && !process.env.GROWTH_URL) return;
    if (!runtime || !product) throw new Error('growth erasure unavailable');
    const ref = runtime.ids.creatorRef(ownerId);
    returned.delete(ref);
    await runtime.eraseCreator(ref, 6500);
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
    if (body.product_analytics === false) returned.delete(ref);
    return { status: 200, body };
}
