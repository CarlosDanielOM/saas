/**
 * Copy reports (MEDIA_OPTIMIZE.md → Copy reports): when an OBS page finishes showing a trigger file it tells the API
 * which copy played and how it went (`media-played` on the page's own socket: start time, stalls, dropped frames,
 * hardware decode), and the API records one `system` / `media_copy` row on the channel's activity log, so the owner can
 * tell a slow download or a bad copy (us) from a busy streaming PC (dropped frames, no hardware decode).
 *
 * The payload carries only the asset id, the kind, numbers and short ids, never a URL. The channel always comes from
 * the socket's own namespace (its authenticated overlay or the trigger page's channel), never from the payload.
 * Anything malformed is ignored silently; numbers are clamped to sane caps; each socket is capped, and so is each
 * channel page across sockets.
 */
import type { ActivityInput } from '../utils/activity_log.js';

export const MEDIA_PLAYED_EVENT = 'media-played';
export const COPY_KINDS = ['vp9', 'hevc', 'h264', 'webp', 'original'] as const;
export type CopyKind = typeof COPY_KINDS[number];
/** Which page played it: the OBS trigger page, the DimaFX overlay, or an Overlay Studio OBS source. */
export type CopyPage = 'trigger' | 'dimafx' | 'studio';

/** Reports per socket per minute. */
export const SOCKET_REPORTS_PER_MINUTE = 30;
/** Reports per channel and page per minute, across all its sockets (the trigger page namespace has no token). */
export const CHANNEL_REPORTS_PER_MINUTE = 120;
const MINUTE_MS = 60_000;
const ASSET_ID = /^[0-9a-f]{24}$/;
/** Trigger, event and play ids: short, no `/` or `?`, so no URL fits. */
const SHORT_ID = /^[A-Za-z0-9_:.-]{1,100}$/;
const NAME_TTL_MS = 10 * 60_000;
const NAME_CACHE_MAX = 1000;
const SEEN_MAX = 200;

/** Caps for the measured numbers: a larger value is clamped to the cap. */
export const REPORT_CAPS = {
    stepDowns: 10, startMs: 120_000, stalls: 1000, stallMs: 3_600_000, dropped: 1_000_000, frames: 1_000_000, durationMs: 3_600_000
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
        startMs: numbers.startMs, dropped, frames, durationMs: numbers.durationMs,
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

/** What the channel may see of an asset: whether it exists (not deleted) and its name for this channel, if any. */
export interface AssetName { exists: boolean; name: string | null }
export type AssetNameLookup = (channelID: string, assetId: string) => Promise<AssetName>;

/**
 * The channel's own name for the file: its library alias or the asset's display name, when the channel has it in its
 * library, owns it, or it is public. Another channel's private file is recorded without a name.
 */
const lookupInMongo: AssetNameLookup = async (channelID, assetId) => {
    const [{ MediaAssetSchema }, { UserMediaLibraryItemSchema }] = await Promise.all([
        import('../schemas/media_asset.schema.js'), import('../schemas/user_media_library_item.schema.js')
    ]);
    const asset = await MediaAssetSchema.findOne({ _id: assetId, deletedAt: null })
        .select('displayName ownerChannelID scope').maxTimeMS(2000).lean();
    if (!asset) return { exists: false, name: null };
    const item = await UserMediaLibraryItemSchema.findOne({ channelID, assetID: assetId, isActive: true, deletedAt: null })
        .select('localAlias').maxTimeMS(2000).lean();
    const own = !!item || asset.ownerChannelID === channelID || asset.scope === 'public';
    return { exists: true, name: own ? item?.localAlias?.trim() || asset.displayName || null : null };
};

async function recordInLog(input: ActivityInput): Promise<void> {
    const { recordActivity } = await import('../utils/activity_log.js');
    recordActivity(input);
}

export interface CopyReporterDeps {
    lookup: AssetNameLookup;
    record: (input: ActivityInput) => void | Promise<void>;
    now: () => number;
}
const DEFAULT_DEPS: CopyReporterDeps = { lookup: lookupInMongo, record: recordInLog, now: () => Date.now() };

/** Recent report times per channel page (CHANNEL_REPORTS_PER_MINUTE), shared by every socket of this process. */
const channelWindows = new Map<string, number[]>();
/** Short-lived names, so a looping overlay doesn't query Mongo for every showing. */
const names = new Map<string, { at: number; value: AssetName }>();

/** Clears the shared caps and name cache (tests). */
export function resetCopyReports(): void { channelWindows.clear(); names.clear(); }

/** Takes one slot of `window` (times in ms) when under `max` in the last minute. */
function take(window: number[], now: number, max: number): boolean {
    while (window.length && now - window[0] >= MINUTE_MS) window.shift();
    if (window.length >= max) return false;
    window.push(now);
    return true;
}

function takeChannel(key: string, now: number): boolean {
    let window = channelWindows.get(key);
    if (!window) {
        if (channelWindows.size >= 5000) for (const [old, times] of channelWindows) if (!times.length || now - times[times.length - 1] >= MINUTE_MS) channelWindows.delete(old);
        window = [];
        channelWindows.set(key, window);
    }
    return take(window, now, CHANNEL_REPORTS_PER_MINUTE);
}

async function cachedName(lookup: AssetNameLookup, channelID: string, assetId: string, now: number): Promise<AssetName> {
    const key = `${channelID}:${assetId}`;
    const hit = names.get(key);
    if (hit && now - hit.at < NAME_TTL_MS) return hit.value;
    const value = await lookup(channelID, assetId);
    names.delete(key);
    if (names.size >= NAME_CACHE_MAX) names.delete(names.keys().next().value!);
    names.set(key, { at: now, value });
    return value;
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
 * (tests). A report for an asset that doesn't exist (or was deleted) is dropped; a failed name lookup still records
 * the row, without a name.
 */
export function createCopyReporter(options: CopyReporterOptions): (raw: unknown) => Promise<void> {
    const deps = { ...DEFAULT_DEPS, ...options.deps };
    const { page, channelID } = options;
    const window: number[] = [];
    const seen = new Set<string>();
    let unnamed = 0;
    return async (raw: unknown) => {
        try {
            const report = readCopyReport(raw, page);
            if (!report || !channelID) return;
            const ref = report.triggerID ?? report.eventId ?? '';
            const showing = report.playId ?? `${options.socketKey}#${++unnamed}`;
            const dedupeKey = ['media_copy', page, showing, ref, report.assetId].join(':');
            if (seen.has(dedupeKey)) return;
            const now = deps.now();
            if (!take(window, now, SOCKET_REPORTS_PER_MINUTE) || !takeChannel(`${channelID}:${page}`, now)) return;
            seen.add(dedupeKey);
            if (seen.size > SEEN_MAX) seen.delete(seen.values().next().value!);
            let asset: AssetName;
            try { asset = await cachedName(deps.lookup, channelID, report.assetId, now); }
            catch { asset = { exists: true, name: null }; }
            if (!asset.exists) return;
            const { outcome, reason } = copyOutcome(report);
            // 12 flat keys at most (activity_log.ts): `failed` is the outcome, so it is not repeated in data.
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
                    file: asset.name,
                    ...(report.triggerID ? { triggerID: report.triggerID } : {}),
                    ...(report.eventId ? { eventId: report.eventId } : {}),
                    stepDowns: report.stepDowns,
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
