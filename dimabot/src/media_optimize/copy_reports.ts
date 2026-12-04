/**
 * Copy reports (MEDIA_OPTIMIZE.md → Copy reports): when an OBS page finishes showing a trigger file it tells the API
 * which copy played and how it went (`media-played` on the page's own socket: start time, stalls, dropped frames,
 * hardware decode), and the API records one `system` / `media_copy` row on the channel's activity log, so the owner can
 * tell a slow download or a bad copy (us) from a busy streaming PC (dropped frames, no hardware decode).
 *
 * The payload carries only the asset id, the kind, numbers and short ids, never a URL. The channel always comes from
 * the socket's own namespace (its authenticated overlay or the trigger page's channel), never from the payload.
 * Anything malformed is ignored silently; numbers are clamped to sane caps; each socket, each channel page and the
 * whole process are capped per minute. The trigger page namespace has no token, so a trigger-page report must match a
 * real delivery to that channel (the delivery ledger below; DimaFX deliveries are bound the same way), and every report
 * must name a file the channel may use: no row for an unknown, deleted, system or audio asset, or another channel's
 * private file.
 */
import type { ActivityInput } from '../utils/activity_log.js';

export const MEDIA_PLAYED_EVENT = 'media-played';
export const COPY_KINDS = ['vp9', 'hevc', 'h264', 'webp', 'original'] as const;
export type CopyKind = typeof COPY_KINDS[number];
/** Which page played it: the OBS trigger page, the DimaFX overlay, or an Overlay Studio OBS source. */
export type CopyPage = 'trigger' | 'dimafx' | 'studio';

/** Reports per socket per minute. */
export const SOCKET_REPORTS_PER_MINUTE = 30;
/** Reports per channel and page per minute, across all its sockets. */
export const CHANNEL_REPORTS_PER_MINUTE = 120;
/** The trigger page namespace has no token: its channels get a tighter cap. */
export const TRIGGER_CHANNEL_REPORTS_PER_MINUTE = 20;
/** Reports per minute for the whole process, every channel and page together. */
export const GLOBAL_REPORTS_PER_MINUTE = 600;
/** Channel windows kept at most (least recently used dropped first; see takeSlots). */
const CHANNEL_WINDOWS_MAX = 1000;
const MINUTE_MS = 60_000;
const ASSET_ID = /^[0-9a-f]{24}$/;
/** Trigger, event and play ids: short, no `/` or `?`, so no URL fits. */
const SHORT_ID = /^[A-Za-z0-9_:.-]{1,100}$/;
const NAME_TTL_MS = 10 * 60_000;
const NAME_CACHE_MAX = 1000;
/** Unusable assets (missing, deleted, system, audio) are remembered briefly and apart from the names. */
const UNUSABLE_TTL_MS = 60_000;
const UNUSABLE_CACHE_MAX = 500;
const SEEN_MAX = 200;

/** Caps for the measured numbers: a larger value is clamped to the cap. */
export const REPORT_CAPS = {
    stepDowns: 10, loadMs: 120_000, startMs: 120_000, stalls: 1000, stallMs: 3_600_000, dropped: 1_000_000, frames: 1_000_000, durationMs: 3_600_000
} as const;
type ReportNumber = keyof typeof REPORT_CAPS;
/** Over these the row's numbers count as a laggy play (the admin line shows them as a warning). */
export const LAG = { startMs: 3000, droppedShare: 0.05 } as const;

export interface CopyReport {
    assetId: string;
    /** The copy that played; null when none started, or the page couldn't name it (the plain link). */
    kind: CopyKind | null;
    /** The last copy failed for good (before or after it started). */
    failed: boolean;
    /** Hardware decode of the played copy's format, as the browser reported it; null = not known. */
    hw: boolean | null;
    stepDowns: number;
    stalls: number;
    stallMs: number;
    /** From the play request (or the reveal of a held alert) to the start; null when it never started. */
    startMs: number | null;
    /** From the showing's first lookup (or mount) to its first frame or picture ready: download and `/sources`. */
    loadMs: number | null;
    dropped: number | null;
    frames: number | null;
    durationMs: number | null;
    /** Random per showing, chosen by the page (dedupes a repeated report of the same showing). */
    playId: string | null;
    /** `triggerID` (trigger page, DimaFX) or `eventId` (Overlay Studio), when the page sent one. */
    triggerID: string | null;
    eventId: string | null;
}

const optionalId = (value: unknown): string | null | undefined => {
    if (value === undefined || value === null) return null;
    return typeof value === 'string' && SHORT_ID.test(value) ? value : undefined;
};

/** A measured number: absent/null → null; a finite number ≥ 0 → rounded and clamped to its cap; anything else → invalid. */
const measured = (value: unknown, key: ReportNumber): number | null | undefined => {
    if (value === undefined || value === null) return null;
    if (typeof value !== 'number' || !Number.isFinite(value) || value < 0) return undefined;
    return Math.min(REPORT_CAPS[key], Math.round(value));
};

/**
 * A valid report, or null (ignored): bad asset id, unknown kind, a flag that is not strictly a boolean, a number that
 * is negative or not a number, or an id that is not a short plain string. Numbers over their cap are clamped; dropped
 * frames never exceed the frame count.
 */
export function readCopyReport(raw: unknown, page: CopyPage): CopyReport | null {
    if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return null;
    const body = raw as Record<string, unknown>;
    if (typeof body.assetId !== 'string' || !ASSET_ID.test(body.assetId)) return null;
    if (body.kind !== null && body.kind !== undefined && (typeof body.kind !== 'string' || !(COPY_KINDS as readonly string[]).includes(body.kind))) return null;
    if (typeof body.failed !== 'boolean') return null;
    if (body.hw !== undefined && body.hw !== null && typeof body.hw !== 'boolean') return null;
    const numbers = {} as Record<ReportNumber, number | null>;
    for (const key of Object.keys(REPORT_CAPS) as ReportNumber[]) {
        const value = measured(body[key], key);
        if (value === undefined) return null;
        numbers[key] = value;
    }
    const playId = optionalId(body.playId);
    // Each page names its showing its own way; the other name is not read.
    const triggerID = page === 'studio' ? null : optionalId(body.triggerID);
    const eventId = page === 'studio' ? optionalId(body.eventId) : null;
    if (playId === undefined || triggerID === undefined || eventId === undefined) return null;
    const kind = (body.kind ?? null) as CopyKind | null;
    const frames = numbers.frames;
    const dropped = frames === null ? null : numbers.dropped === null ? null : Math.min(numbers.dropped, frames);
    return {
        assetId: body.assetId, kind, failed: body.failed, hw: kind === null ? null : (body.hw as boolean | null | undefined) ?? null,
        stepDowns: numbers.stepDowns ?? 0, stalls: numbers.stalls ?? 0, stallMs: numbers.stallMs ?? 0,
        startMs: numbers.startMs, loadMs: numbers.loadMs, dropped, frames, durationMs: numbers.durationMs,
        playId, triggerID, eventId
    };
}

/** Whether a report's numbers say the play was laggy: stalls, slow start or more than 5 % frames dropped. */
export function isLaggy(report: Pick<CopyReport, 'stalls' | 'startMs' | 'dropped' | 'frames'>): boolean {
    return report.stalls > 0 || (report.startMs ?? 0) > LAG.startMs
        || !!report.frames && (report.dropped ?? 0) / report.frames > LAG.droppedShare;
}

/**
 * The row's outcome: failed for good → failed (`no_start` when no copy started, `media_error` when it failed while
 * playing); removed before any copy started → skipped (`not_started`); otherwise ok. There is no warning outcome:
 * the admin line marks laggy plays from the numbers (isLaggy), so they still stand out.
 */
export function copyOutcome(report: CopyReport): { outcome: 'ok' | 'skipped' | 'failed'; reason: string | null } {
    if (report.failed) return { outcome: 'failed', reason: report.startMs === null ? 'no_start' : 'media_error' };
    if (report.startMs === null) return { outcome: 'skipped', reason: 'not_started' };
    return { outcome: 'ok', reason: null };
}

/**
 * What a channel may know of an asset, or null when it is unusable for a report (missing, deleted, a system asset, or
 * audio). `owned`: the channel uploaded it; `inLibrary`: an active library item of the channel points at it.
 */
export interface AssetFacts { owned: boolean; inLibrary: boolean; scope: 'public' | 'private'; name: string | null }
export type AssetLookup = (channelID: string, assetId: string) => Promise<AssetFacts | null>;

/**
 * Whether a report about this asset may become a row: never for another channel's private file; the trigger page (no
 * token) only for the channel's own files or its active library; DimaFX and Studio also for public files.
 */
export function assetAllowed(facts: AssetFacts | null, page: CopyPage): boolean {
    if (!facts) return false;
    if (facts.owned) return true;
    if (facts.scope === 'private') return false;
    return facts.inLibrary || (page !== 'trigger' && facts.scope === 'public');
}

const lookupInMongo: AssetLookup = async (channelID, assetId) => {
    const [{ MediaAssetSchema }, { UserMediaLibraryItemSchema }] = await Promise.all([
        import('../schemas/media_asset.schema.js'), import('../schemas/user_media_library_item.schema.js')
    ]);
    const asset = await MediaAssetSchema.findOne({ _id: assetId, deletedAt: null })
        .select('displayName ownerChannelID scope mediaType').maxTimeMS(2000).lean();
    if (!asset || asset.scope === 'system' || asset.mediaType === 'audio') return null;
    // Another channel's private file is never reported: no second query, and its name is not kept.
    if (asset.scope !== 'public' && asset.ownerChannelID !== channelID) return null;
    const item = await UserMediaLibraryItemSchema.findOne({ channelID, assetID: assetId, isActive: true, deletedAt: null })
        .select('localAlias').maxTimeMS(2000).lean();
    return {
        owned: asset.ownerChannelID === channelID, inLibrary: !!item, scope: asset.scope === 'public' ? 'public' : 'private',
        name: item?.localAlias?.trim() || asset.displayName || null
    };
};

async function recordInLog(input: ActivityInput): Promise<void> {
    const { recordActivity } = await import('../utils/activity_log.js');
    recordActivity(input);
}

export interface CopyReporterDeps {
    lookup: AssetLookup;
    record: (input: ActivityInput) => void | Promise<void>;
    now: () => number;
}
const DEFAULT_DEPS: CopyReporterDeps = { lookup: lookupInMongo, record: recordInLog, now: () => Date.now() };

// ── Delivery ledger ──────────────────────────────────────────────────────────────────────────────────────────────────
// A trigger-page (or DimaFX) report counts only when the API really sent that file to that very socket: each delivery
// leaves an allowance of one report for each socket that received it, for DELIVERY_TTL_MS, so another socket on the
// same namespace can never use a real page's allowance. In memory: the pages' sockets live in this same API process,
// and an API restart only loses reports of showings in flight.

/** Pages whose reports must match a delivery. */
export type DeliveredPage = 'trigger' | 'dimafx';
export const DELIVERY_TTL_MS = 15 * 60_000;
export const DELIVERIES_PER_CHANNEL = 100;
export const DELIVERIES_MAX = 5000;
/** Sockets one delivery can cover (a channel never has this many OBS copies open). */
export const DELIVERY_SOCKETS_MAX = 50;
/** Reports one socket may still owe for one file (the same file sent again before it played). */
const SOCKET_ALLOWANCE_MAX = 10;
const DELIVERY_ID = /^[A-Za-z0-9_:.-]{1,80}$/;
const SOCKET_ID = /^[A-Za-z0-9_-]{1,64}$/;
const MEDIA_LINK_PATH = /^\/media\/([0-9a-fA-F]{24})$/;

/** `left`: reports each socket may still send; `reached`: sockets a DimaFX item was ever delivered to. */
interface Delivery { left: Map<string, number>; reached: Set<string>; expires: number }
/** `page:channel` → `assetId:triggerID` → allowance; both maps least recently granted first. */
const deliveries = new Map<string, Map<string, Delivery>>();
let deliveryEntries = 0;

/** The asset id of a `/media/<id>` link the API sent, else null. */
export function deliveredAssetId(url: unknown): string | null {
    if (typeof url !== 'string') return null;
    try { return MEDIA_LINK_PATH.exec(new URL(url).pathname)?.[1]?.toLowerCase() ?? null; } catch { return null; }
}

const deliveryRef = (triggerID: unknown): string => typeof triggerID === 'string' && DELIVERY_ID.test(triggerID) ? triggerID : '';

function dropDelivery(channelKey: string, list: Map<string, Delivery>, key: string): void {
    if (list.delete(key)) deliveryEntries -= 1;
    if (!list.size) deliveries.delete(channelKey);
}

function pruneDeliveries(channelKey: string, list: Map<string, Delivery>, now: number): void {
    for (const [key, entry] of list) if (entry.expires <= now) dropDelivery(channelKey, list, key);
}

/**
 * Records that `url` was sent to the sockets `recipients` (their ids) of the channel's page. The trigger page adds one
 * report per socket per send (the same file sent twice plays twice); DimaFX redelivers the same item every few seconds
 * until it ends, so only a socket the item reaches for the first time gets one (a page that reloaded mid-item has a new
 * socket and gets its own). No recipients, or a link that isn't `/media/<id>`, grants nothing.
 */
export function grantCopyReports(page: DeliveredPage, channelID: string, url: unknown, triggerID: unknown, recipients: readonly string[], now = Date.now()): void {
    const assetId = deliveredAssetId(url);
    const sockets = [...new Set(recipients.filter(id => typeof id === 'string' && SOCKET_ID.test(id)))].slice(0, DELIVERY_SOCKETS_MAX);
    if (!assetId || !channelID || !sockets.length) return;
    const channelKey = `${page}:${channelID}`;
    const key = `${assetId}:${deliveryRef(triggerID)}`;
    let list = deliveries.get(channelKey);
    if (list) pruneDeliveries(channelKey, list, now);
    list = deliveries.get(channelKey);
    let entry = list?.get(key);
    if (list && entry) list.delete(key);
    else {
        if (!list) list = new Map();
        else if (list.size >= DELIVERIES_PER_CHANNEL) { list.delete(list.keys().next().value!); deliveryEntries -= 1; }
        // Over the global bound: the least recently granted other channel loses its expired entries, then its oldest
        // one; with no other channel left, this channel's own oldest entry goes. (This channel is re-added below.)
        deliveries.delete(channelKey);
        while (deliveryEntries >= DELIVERIES_MAX) {
            const oldest = deliveries.entries().next().value;
            if (!oldest) { list.delete(list.keys().next().value!); deliveryEntries -= 1; continue; }
            const [oldKey, oldList] = oldest;
            const before = deliveryEntries;
            pruneDeliveries(oldKey, oldList, now);
            if (deliveryEntries === before) dropDelivery(oldKey, oldList, oldList.keys().next().value!);
        }
        entry = { left: new Map(), reached: new Set(), expires: 0 };
        deliveryEntries += 1;
    }
    for (const socket of sockets) {
        if (page === 'trigger') {
            const owed = entry.left.get(socket) ?? 0;
            // At most DELIVERY_SOCKETS_MAX sockets per entry across sends: a new one pushes out the longest-waiting one.
            if (!owed && entry.left.size >= DELIVERY_SOCKETS_MAX) entry.left.delete(entry.left.keys().next().value!);
            entry.left.delete(socket);
            entry.left.set(socket, Math.min(SOCKET_ALLOWANCE_MAX, owed + 1));
        }
        else if (!entry.reached.has(socket) && entry.reached.size < DELIVERY_SOCKETS_MAX) { entry.reached.add(socket); entry.left.set(socket, 1); }
    }
    entry.expires = now + DELIVERY_TTL_MS;
    list.set(key, entry);
    // The channel moves to the back: the global bound evicts the channel granted to longest ago.
    deliveries.delete(channelKey);
    deliveries.set(channelKey, list);
}

/** Uses this socket's allowance for this report; false when no live delivery reached the socket. */
function takeDelivery(page: DeliveredPage, channelID: string, assetId: string, triggerID: string | null, socket: string, now: number): boolean {
    const channelKey = `${page}:${channelID}`;
    const list = deliveries.get(channelKey);
    const key = `${assetId}:${triggerID ?? ''}`;
    const entry = list?.get(key);
    if (!list || !entry) return false;
    if (entry.expires <= now) { dropDelivery(channelKey, list, key); return false; }
    const left = entry.left.get(socket) ?? 0;
    if (left <= 0) return false;
    if (left === 1) entry.left.delete(socket); else entry.left.set(socket, left - 1);
    return true;
}

/** Allowances left for a delivery, for one socket or all (tests). */
export function deliveriesLeft(page: DeliveredPage, channelID: string, assetId: string, triggerID: string | null = null, socket?: string): number {
    const entry = deliveries.get(`${page}:${channelID}`)?.get(`${assetId}:${triggerID ?? ''}`);
    if (!entry) return 0;
    if (socket !== undefined) return entry.left.get(socket) ?? 0;
    let total = 0; for (const value of entry.left.values()) total += value;
    return total;
}
/** Allowance entries held in total (tests). */
export function deliveryCount(): number { return deliveryEntries; }

// ── Caps and the name cache ──────────────────────────────────────────────────────────────────────────────────────────

/**
 * Recent report times per channel page, shared by every socket of this process. Least recently used first: each take
 * moves its key to the end, so the first key is the one used longest ago. The global cap allows at most
 * GLOBAL_REPORTS_PER_MINUTE takes a minute, fewer than CHANNEL_WINDOWS_MAX, so the evicted window is always idle for
 * over a minute and dropping it frees no extra slot.
 */
const channelWindows = new Map<string, number[]>();
const globalWindow: number[] = [];
/** Names of usable assets, per channel and asset. */
const names = new Map<string, { at: number; value: AssetFacts }>();
/** Unusable assets (lookup said null), kept apart so they never push names out. */
const unusable = new Map<string, number>();
/** Lookups in flight, so concurrent reports of one file share one query. */
const inflight = new Map<string, Promise<AssetFacts | null>>();

/** Channel page windows held (tests). */
export function channelWindowCount(): number { return channelWindows.size; }

/** Clears the caps, the ledger and the caches (tests). */
export function resetCopyReports(): void {
    channelWindows.clear(); globalWindow.length = 0; names.clear(); unusable.clear(); inflight.clear();
    deliveries.clear(); deliveryEntries = 0;
}

function room(window: number[], now: number, max: number): boolean {
    while (window.length && now - window[0] >= MINUTE_MS) window.shift();
    return window.length < max;
}

/**
 * Checks the socket, channel page and global windows and takes a slot in each only when all three have room, so a
 * report one cap refuses doesn't use the others' slots.
 */
function takeSlots(socketWindow: number[], channelKey: string, channelMax: number, now: number): boolean {
    const channel = channelWindows.get(channelKey) ?? [];
    if (!room(socketWindow, now, SOCKET_REPORTS_PER_MINUTE) || !room(channel, now, channelMax) || !room(globalWindow, now, GLOBAL_REPORTS_PER_MINUTE)) return false;
    socketWindow.push(now); channel.push(now); globalWindow.push(now);
    channelWindows.delete(channelKey);
    if (channelWindows.size >= CHANNEL_WINDOWS_MAX) channelWindows.delete(channelWindows.keys().next().value!);
    channelWindows.set(channelKey, channel);
    return true;
}

/** The asset's facts for the channel: cached, coalesced; a lookup error throws (the caller records nothing). */
async function assetFacts(lookup: AssetLookup, channelID: string, assetId: string, now: number): Promise<AssetFacts | null> {
    const key = `${channelID}:${assetId}`;
    const hit = names.get(key);
    if (hit && now - hit.at < NAME_TTL_MS) return hit.value;
    const miss = unusable.get(key);
    if (miss !== undefined && now - miss < UNUSABLE_TTL_MS) return null;
    const pending = inflight.get(key);
    if (pending) return pending;
    const query = (async () => {
        try {
            const value = await lookup(channelID, assetId);
            if (value) {
                names.delete(key);
                if (names.size >= NAME_CACHE_MAX) names.delete(names.keys().next().value!);
                names.set(key, { at: now, value });
                unusable.delete(key);
            } else {
                unusable.delete(key);
                if (unusable.size >= UNUSABLE_CACHE_MAX) unusable.delete(unusable.keys().next().value!);
                unusable.set(key, now);
            }
            return value;
        } finally { inflight.delete(key); }
    })();
    inflight.set(key, query);
    return query;
}

export interface CopyReporterOptions {
    page: CopyPage;
    /** The socket's own channel (its namespace), never the payload's. */
    channelID: string;
    /** Distinguishes reports of this socket that carry no play id. */
    socketKey: string;
    deps?: Partial<CopyReporterDeps>;
}

/**
 * The `media-played` handler for one socket. Never throws and never waits the caller; returns the recording promise
 * (tests). Order: valid → not a repeat → room under every cap → (trigger page, DimaFX) a matching delivery → the
 * asset is one the channel may use → one row. A failed lookup records nothing (fails closed).
 */
export function createCopyReporter(options: CopyReporterOptions): (raw: unknown) => Promise<void> {
    const deps = { ...DEFAULT_DEPS, ...options.deps };
    const { page, channelID } = options;
    const window: number[] = [];
    const seen = new Set<string>();
    const channelMax = page === 'trigger' ? TRIGGER_CHANNEL_REPORTS_PER_MINUTE : CHANNEL_REPORTS_PER_MINUTE;
    let unnamed = 0;
    return async (raw: unknown) => {
        try {
            const report = readCopyReport(raw, page);
            if (!report || !channelID) return;
            const ref = report.triggerID ?? report.eventId ?? '';
            const showing = report.playId ?? `${options.socketKey}#${unnamed + 1}`;
            const dedupeKey = ['media_copy', page, showing, ref, report.assetId].join(':');
            if (seen.has(dedupeKey)) return;
            const now = deps.now();
            const channelKey = `${channelID}:${page}`;
            const channel = channelWindows.get(channelKey) ?? [];
            if (!room(window, now, SOCKET_REPORTS_PER_MINUTE) || !room(channel, now, channelMax) || !room(globalWindow, now, GLOBAL_REPORTS_PER_MINUTE)) return;
            if (page !== 'studio' && !takeDelivery(page, channelID, report.assetId, report.triggerID, options.socketKey, now)) return;
            if (!takeSlots(window, channelKey, channelMax, now)) return;
            if (!report.playId) unnamed += 1;
            seen.add(dedupeKey);
            if (seen.size > SEEN_MAX) seen.delete(seen.values().next().value!);
            let facts: AssetFacts | null;
            try { facts = await assetFacts(deps.lookup, channelID, report.assetId, now); }
            catch { return; }
            if (!assetAllowed(facts, page)) return;
            const { outcome, reason } = copyOutcome(report);
            // 12 flat keys at most (activity_log.ts): `failed` is the outcome and the duration is the row's own field.
            await deps.record({
                kind: 'system',
                name: 'media_copy',
                channelID,
                outcome,
                reason,
                ref: report.assetId,
                durationMs: report.durationMs,
                data: {
                    kind: report.kind,
                    page,
                    file: facts!.name,
                    ...(report.triggerID ? { triggerID: report.triggerID } : {}),
                    ...(report.eventId ? { eventId: report.eventId } : {}),
                    stepDowns: report.stepDowns,
                    loadMs: report.loadMs,
                    startMs: report.startMs,
                    stalls: report.stalls,
                    stallMs: report.stallMs,
                    dropped: report.dropped,
                    frames: report.frames,
                    hw: report.hw
                },
                dedupeKey
            });
        } catch { /* a debug row must never break the socket */ }
    };
}
