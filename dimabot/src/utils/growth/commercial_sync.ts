// Bounded, durable projection of local billing records to the growth engine's
// POST /v1/commercial/events. Nothing runs on import; callers pass sources,
// owner directory, state store, delivery and clock (see commercial_store.ts).
//
// Cursors: each source is read in `_id` order. The main lane reads rows whose
// `_id` time is older than `lagMs` (writes in flight and receipt enrichment
// settle first) and keeps its cursor at the last row it resolved. The trailing
// lane re-reads the same range once more after `overlapMs` and sends only rows
// this process never resolved: late commits, or everything after a restart.
// Event IDs are stable per source row, so the engine deduplicates resends.
//
// A cursor moves only after the engine positively acknowledged every event of
// the rows before it (accepted + deduplicated = sent). A 400/409/413 batch is
// split until the refused event is found; that one is dropped and counted.
// Transient failures stop the pass without moving; configuration failures halt.
// There is no local payload outbox: events are rebuilt from the source rows.
import {
    COMMERCIAL_MAX_BATCH_BYTES, COMMERCIAL_MAX_BATCH_EVENTS, CommercialValidationError,
    type CommercialIds, type SerializedCommercialEvent,
} from './commercial_events.js';
import { finalizeEvent, ownerKeyId, type Owner, type OwnerKey, type Projection, type SkipReason } from './commercial_projection.js';

export type SourceName = 'polar' | 'usage';
export type Lane = 'cursor' | 'trail';

export interface CommercialSource<R extends { id: string } = { id: string }> {
    readonly name: SourceName;
    /** Rows with after < id < before, ascending, at most `limit`. Ids are 24 lowercase hex characters. */
    read(after: string, before: string, limit: number): Promise<R[]>;
    /** Only the ids, same bounds and order. */
    ids(after: string, before: string, limit: number): Promise<string[]>;
    byIds(ids: readonly string[]): Promise<R[]>;
    /** Rows in the range, counting stops at `cap`. */
    count(after: string, before: string, cap: number): Promise<number>;
    project(row: R, cutoffAt: Date): Projection;
}

export interface OwnerDirectory {
    /** Verified unique owners by `ownerKeyId`; null when missing or ambiguous. */
    resolve(keys: readonly OwnerKey[]): Promise<Map<string, Owner | null>>;
    /** Creator refs whose growth delivery is vetoed (growth_delivery_preferences). */
    vetoed(creatorRefs: readonly string[]): Promise<Set<string>>;
}

export interface LaneState { cursor: string; trail: string; cutoffAt: Date }
export type Totals = Record<string, number>;
export interface DeliveryStatus { failures: number; lastError: string | null; halted: boolean }

export interface CommercialStateStore {
    /** Creates the source's state once (first-run cutoff) and returns what is stored. */
    open(source: SourceName, cutoff: { id: string; at: Date }): Promise<LaneState>;
    /** Compare-and-set of one lane plus counters; false when another writer moved it. */
    advance(source: SourceName, lane: Lane, from: string, to: string, totals: Totals): Promise<boolean>;
    /** Counters and delivery status without moving a cursor. */
    note(source: SourceName, totals: Totals, status?: DeliveryStatus): Promise<void>;
    /**
     * Optional health mark after a scan that completed both lanes: `at` is the
     * scan time, `through` the time up to which every main-lane row was resolved.
     * Written at most once per `scanMarkMs` per source.
     */
    scanned?(source: SourceName, at: Date, through: Date): Promise<void>;
}

export type DeliveryOutcome =
    | { kind: 'ok'; accepted: number; deduplicated: number }
    | { kind: 'rejected'; status: number }
    | { kind: 'retry'; code: string }
    | { kind: 'halt'; code: string };
export type CommercialDelivery = (bodies: readonly string[]) => Promise<DeliveryOutcome>;

export interface SyncOptions {
    stopping?: AbortSignal;
    /** First start of the worker: nothing that happened or was stored earlier is sent. */
    startedAt: number;
    lagMs?: number;       // default 60 s
    overlapMs?: number;   // default 5 min
    readLimit?: number;   // rows per read, default 200
    maxRequests?: number; // delivery calls per pass, splits included, default 30
    budgetMs?: number;    // no read or call starts after this, default 20 s
    maxSeen?: number;     // remembered resolved rows, default 200k
    scanMarkMs?: number;  // minimum interval between scan marks per source, default 30 s
    now?: () => number;
    warn?: (message: string, fields?: Record<string, string | number>) => void;
}

export interface SyncReport {
    sent: number;
    deduplicated: number;
    rejected: number;
    skipped: number;
    requests: number;
    /** More rows are ready: start the next pass at once. */
    more: boolean;
    /** Transient delivery failure or lost cursor race: nothing past it moved. */
    failed: boolean;
    halted: boolean;
    error: string | null;
}

// ---------------------------------------------------------------------------
// ObjectId-shaped bounds without a BSON dependency: 4-byte big-endian seconds,
// then 8 zero bytes. Lowercase hex compares like ObjectIds.

const HEX_ID = /^[0-9a-f]{24}$/;
export const isHexId = (v: unknown): v is string => typeof v === 'string' && HEX_ID.test(v);
export function idAtSeconds(seconds: number): string {
    const s = Math.max(0, Math.min(0xffffffff, Math.floor(seconds)));
    return s.toString(16).padStart(8, '0') + '0'.repeat(16);
}
export const idAt = (ms: number) => idAtSeconds(ms / 1000);
export const idTime = (id: string) => parseInt(id.slice(0, 8), 16) * 1000;
const minId = (a: string, b: string) => (a < b ? a : b);

/** First-run cutoff: the next whole second after start, so nothing stored before it qualifies. */
export const cutoffFor = (startedAt: number) => ({ id: idAtSeconds(Math.ceil(startedAt / 1000)), at: new Date(startedAt) });

// ---------------------------------------------------------------------------
// Delivery over HTTP.

export interface CommercialDeliveryConfig {
    /** Private engine base URL (GROWTH_URL). */
    url: string;
    /** Bearer for POST /v1/commercial/events (GROWTH_BUSINESS_KEY). */
    businessKey: string;
    timeoutMs?: number; // default 5 s
    fetch?: typeof fetch;
}

const TOKEN = /^[\x21-\x7e]{32,512}$/;

export function createCommercialDelivery(config: CommercialDeliveryConfig): CommercialDelivery {
    let base: URL;
    try { base = new URL(config.url); } catch { throw new TypeError('growth url is invalid'); }
    if ((base.protocol !== 'http:' && base.protocol !== 'https:') || base.username || base.password || base.search || base.hash) {
        throw new TypeError('growth url must be a plain http(s) URL');
    }
    if (typeof config.businessKey !== 'string' || !TOKEN.test(config.businessKey)) throw new TypeError('growth business key is invalid');
    const url = `${base.origin}${base.pathname.replace(/\/+$/, '')}/v1/commercial/events`;
    const authorization = `Bearer ${config.businessKey}`;
    const timeoutMs = Number.isSafeInteger(config.timeoutMs) && config.timeoutMs! > 0 ? config.timeoutMs! : 5_000;
    const doFetch = config.fetch ?? globalThis.fetch;
    return async (bodies) => {
        if (!bodies.length) return { kind: 'ok', accepted: 0, deduplicated: 0 };
        let res: Response;
        try {
            res = await doFetch(url, {
                method: 'POST',
                headers: { authorization, 'content-type': 'application/json' },
                body: `{"events":[${bodies.join(',')}]}`,
                redirect: 'manual',
                signal: AbortSignal.timeout(timeoutMs),
            });
        } catch (err) {
            return { kind: 'retry', code: (err as Error)?.name === 'TimeoutError' ? 'timeout' : 'network' };
        }
        if (res.status === 200) {
            const ack = await res.json().catch(() => null) as { accepted?: unknown; deduplicated?: unknown } | null;
            const n = (v: unknown) => (Number.isSafeInteger(v) && (v as number) >= 0 ? (v as number) : NaN);
            const accepted = n(ack?.accepted), deduplicated = n(ack?.deduplicated);
            // Positive ACK only: every event stored or already stored. Anything else is unproven.
            return accepted + deduplicated === bodies.length ? { kind: 'ok', accepted, deduplicated } : { kind: 'retry', code: 'bad_ack' };
        }
        await res.body?.cancel().catch(() => {});
        if (res.status === 400 || res.status === 409 || res.status === 413) return { kind: 'rejected', status: res.status };
        if (res.status === 408 || res.status === 429 || res.status >= 500) return { kind: 'retry', code: `http_${res.status}` };
        return { kind: 'halt', code: res.status === 401 || res.status === 403 ? 'unauthorized' : `http_${res.status}` };
    };
}

// ---------------------------------------------------------------------------
// The pass.

export interface CommercialSyncDeps {
    sources: readonly CommercialSource<any>[];
    directory: OwnerDirectory;
    store: CommercialStateStore;
    deliver: CommercialDelivery;
    ids: CommercialIds;
}

interface Item { id: string; events: SerializedCommercialEvent[]; skip?: SkipReason }
type Verdict = 'ok' | 'rejected';
type Stop = { kind: 'retry' | 'halt' | 'budget' | 'race'; code: string };

const num = (v: number | undefined, min: number, max: number, fallback: number) =>
    typeof v === 'number' && Number.isSafeInteger(v) && v >= min && v <= max ? v : fallback;

export function createCommercialSync(deps: CommercialSyncDeps, opts: SyncOptions) {
    const now = opts.now ?? Date.now;
    const lagMs = num(opts.lagMs, 0, 86_400_000, 60_000);
    const overlapMs = num(opts.overlapMs, 0, 86_400_000, 300_000);
    const readLimit = num(opts.readLimit, 1, 1_000, 200);
    const maxRequests = num(opts.maxRequests, 1, 1_000, 30);
    const budgetMs = num(opts.budgetMs, 1, 600_000, 20_000);
    const maxSeen = num(opts.maxSeen, 1, 10_000_000, 200_000);
    const scanMarkMs = num(opts.scanMarkMs, 0, 3_600_000, 30_000);
    const markedAt = new Map<SourceName, number>();
    const warn = opts.warn ?? (() => {});
    const cutoff = cutoffFor(opts.startedAt);
    const states = new Map<SourceName, LaneState>();
    // Rows the main lane resolved, per source, in ascending id order.
    const seen = new Map<SourceName, Set<string>>();
    let failures = 0;
    let statusClean = false;

    async function state(source: CommercialSource<any>): Promise<LaneState> {
        let s = states.get(source.name);
        if (!s) {
            s = await deps.store.open(source.name, cutoff);
            if (!isHexId(s.cursor) || !isHexId(s.trail) || s.trail > s.cursor || !(s.cutoffAt instanceof Date)) {
                throw new Error(`invalid commercial cursor state for ${source.name}`);
            }
            states.set(source.name, s);
        }
        return s;
    }

    function remember(source: SourceName, ids: string[]) {
        let set = seen.get(source);
        if (!set) seen.set(source, set = new Set());
        for (const id of ids) set.add(id);
        for (const id of set) { if (set.size <= maxSeen) break; set.delete(id); }
    }
    function forget(source: SourceName, upTo: string) {
        const set = seen.get(source);
        if (!set) return;
        for (const id of set) { if (id > upTo) break; set.delete(id); }
    }

    async function pass(): Promise<SyncReport> {
        const report: SyncReport = { sent: 0, deduplicated: 0, rejected: 0, skipped: 0, requests: 0, more: false, failed: false, halted: false, error: null };
        const deadline = now() + budgetMs;
        // A holder, not a `let`: closures set it, and TypeScript would keep a local narrowed to null.
        const run: { stop: Stop | null } = { stop: null };
        const canSend = () => !opts.stopping?.aborted && !run.stop && report.requests < maxRequests && now() < deadline;

        /** Sends in row order; marks verdicts; sets `stop` on anything that is not an answer for every event. */
        async function send(chunk: { key: string; body: string; type: string }[], verdicts: Map<string, Verdict>, totals: Totals): Promise<void> {
            if (!canSend()) { run.stop ??= { kind: 'budget', code: 'budget' }; return; }
            report.requests++;
            let outcome: DeliveryOutcome;
            try { outcome = await deps.deliver(chunk.map(c => c.body)); } catch { outcome = { kind: 'retry', code: 'internal' }; }
            switch (outcome.kind) {
                case 'ok':
                    for (const c of chunk) verdicts.set(c.key, 'ok');
                    report.sent += outcome.accepted; report.deduplicated += outcome.deduplicated;
                    totals.accepted = (totals.accepted ?? 0) + outcome.accepted;
                    totals.deduplicated = (totals.deduplicated ?? 0) + outcome.deduplicated;
                    return;
                case 'rejected':
                    if (chunk.length === 1) {
                        verdicts.set(chunk[0].key, 'rejected');
                        report.rejected++;
                        totals.rejected = (totals.rejected ?? 0) + 1;
                        warn('growth commercial event refused', { type: chunk[0].type, status: outcome.status });
                        return;
                    }
                    {
                        // Atomic batches: split to isolate the refused event.
                        const mid = Math.ceil(chunk.length / 2);
                        await send(chunk.slice(0, mid), verdicts, totals);
                        if (!run.stop) await send(chunk.slice(mid), verdicts, totals);
                    }
                    return;
                case 'retry': run.stop = { kind: 'retry', code: outcome.code }; return;
                case 'halt': run.stop = { kind: 'halt', code: outcome.code }; return;
            }
        }

        async function project(source: CommercialSource<any>, rows: { id: string }[], s: LaneState): Promise<Item[]> {
            const projected = rows.map(row => {
                try { return { id: row.id, p: source.project(row, s.cutoffAt) }; }
                catch { return { id: row.id, p: { skip: 'invalid' } as Projection }; }
            });
            const keys = new Map<string, OwnerKey>();
            for (const { p } of projected) if ('draft' in p) keys.set(ownerKeyId(p.owner), p.owner);
            const owners = keys.size ? await deps.directory.resolve([...keys.values()]) : new Map<string, Owner | null>();
            const refs = new Set<string>();
            for (const owner of owners.values()) if (owner) refs.add(deps.ids.creatorRef(owner.id));
            const vetoed = refs.size ? await deps.directory.vetoed([...refs]) : new Set<string>();
            return projected.map(({ id, p }): Item => {
                let skip: SkipReason | undefined;
                let event: SerializedCommercialEvent | undefined;
                if ('skip' in p) skip = p.skip;
                else {
                    const owner = owners.get(ownerKeyId(p.owner)) ?? null;
                    if (!owner) skip = 'unowned';
                    else if (vetoed.has(deps.ids.creatorRef(owner.id))) skip = 'vetoed';
                    else {
                        try { event = finalizeEvent(p, owner, deps.ids); }
                        catch (err) {
                            if (!(err instanceof CommercialValidationError)) throw err;
                            skip = 'invalid';
                            warn('growth commercial event invalid', { type: p.draft.type, field: err.field });
                        }
                    }
                }
                return { id, events: event ? [event] : [], ...(skip ? { skip } : {}) };
            });
        }

        /** Delivers the items' events and returns how many leading items are fully resolved. */
        async function deliverItems(items: Item[], totals: Totals): Promise<number> {
            const flat = items.flatMap((item, i) => item.events.map((e, j) => ({
                key: `${i}/${j}`, body: JSON.stringify(e), type: String(e.type),
            })));
            const verdicts = new Map<string, Verdict>();
            let chunk: typeof flat = [];
            let bytes = '{"events":[]}'.length;
            const flush = async () => { if (chunk.length && !run.stop) await send(chunk, verdicts, totals); chunk = []; bytes = '{"events":[]}'.length; };
            for (const entry of flat) {
                const size = Buffer.byteLength(entry.body, 'utf8') + (chunk.length ? 1 : 0);
                if (chunk.length >= COMMERCIAL_MAX_BATCH_EVENTS || (chunk.length && bytes + size > COMMERCIAL_MAX_BATCH_BYTES)) await flush();
                if (run.stop) break;
                chunk.push(entry);
                bytes += Buffer.byteLength(entry.body, 'utf8') + (chunk.length > 1 ? 1 : 0);
            }
            await flush();
            let resolved = 0;
            for (const [i, item] of items.entries()) {
                if (!item.events.every((_, j) => verdicts.has(`${i}/${j}`))) break;
                if (item.skip) {
                    report.skipped++;
                    const key = 'skip_' + item.skip;
                    totals[key] = (totals[key] ?? 0) + 1;
                }
                resolved++;
            }
            return resolved;
        }

        async function persist(source: SourceName, lane: Lane, from: string, to: string, totals: Totals): Promise<boolean> {
            if (to > from) {
                if (!await deps.store.advance(source, lane, from, to, totals)) {
                    states.delete(source);
                    run.stop = { kind: 'race', code: 'cursor_race' };
                    return false;
                }
                const s = states.get(source);
                if (s) s[lane] = to;
            } else if (Object.keys(totals).length) {
                await deps.store.note(source, totals);
            }
            return true;
        }

        /** Main lane: everything older than the lag, after the cursor. Returns whether more rows are ready. */
        async function main(source: CommercialSource<any>, s: LaneState): Promise<boolean> {
            const before = idAt(now() - lagMs);
            const from = s.cursor;
            if (from >= before) { through.set(source.name, idTime(before)); return false; }
            if (!canSend()) return false;
            const rows = (await source.read(from, before, readLimit)).filter(r => isHexId(r.id) && r.id > from && r.id < before);
            if (!rows.length) { through.set(source.name, idTime(before)); return false; }
            const totals: Totals = {};
            const items = await project(source, rows, s);
            const resolved = await deliverItems(items, totals);
            const done = items.slice(0, resolved).map(i => i.id);
            remember(source.name, done);
            const to = done.at(-1) ?? from;
            if (!await persist(source.name, 'cursor', from, to, totals)) return false;
            const caughtUp = resolved === items.length && rows.length < readLimit;
            through.set(source.name, caughtUp ? idTime(before) : idTime(to));
            return resolved === items.length && rows.length >= readLimit;
        }

        /** Trailing lane: the same range once more after the overlap, only rows never resolved here. */
        async function trail(source: CommercialSource<any>, s: LaneState): Promise<boolean> {
            const before = minId(s.cursor, idAt(now() - lagMs - overlapMs));
            const from = s.trail;
            if (from >= before || !canSend()) return false;
            const ids = (await source.ids(from, before, readLimit)).filter(id => isHexId(id) && id > from && id < before);
            const known = seen.get(source.name) ?? new Set<string>();
            const unseen = ids.filter(id => !known.has(id));
            const rows = unseen.length
                ? (await source.byIds(unseen)).filter(r => isHexId(r.id) && unseen.includes(r.id)).sort((a, b) => (a.id < b.id ? -1 : 1))
                : [];
            const totals: Totals = {};
            const items = rows.length ? await project(source, rows, s) : [];
            const resolved = items.length ? await deliverItems(items, totals) : 0;
            const unresolved = new Set(items.slice(resolved).map(i => i.id));
            // A row that vanished (TTL) between the two reads has nothing left to send.
            let to = from;
            for (const id of ids) { if (unresolved.has(id)) break; to = id; }
            // The whole range was listed and resolved: nothing older can still be waited for.
            if (!unresolved.size && ids.length < readLimit) to = before;
            if (!await persist(source.name, 'trail', from, to, totals)) return false;
            forget(source.name, to);
            return !unresolved.size && ids.length >= readLimit;
        }

        // Health: per source, how far the main lane has resolved everything in a scan that finished both lanes.
        const through = new Map<SourceName, number>();
        const scanned = new Map<SourceName, number>();
        // trail() may change the stop reason after the main-lane check.
        const scanSucceeded = () => !run.stop || run.stop.kind === 'budget';
        for (const source of deps.sources) {
            if (run.stop || opts.stopping?.aborted) break;
            const s = await state(source);
            const moreMain = await main(source, s);
            if (run.stop) break;
            const moreTrail = await trail(source, states.get(source.name) ?? s);
            report.more ||= moreMain || moreTrail;
            const mark = through.get(source.name);
            if (mark !== undefined && scanSucceeded()) scanned.set(source.name, mark);
        }
        if (run.stop?.kind === 'budget') { report.more = true; run.stop = null; }
        if (deps.store.scanned) {
            const at = now();
            for (const [name, mark] of scanned) {
                if (at - (markedAt.get(name) ?? -Infinity) < scanMarkMs) continue;
                markedAt.set(name, at); // Diagnostic failures must not slow every backlog pass.
                try {
                    await deps.store.scanned(name, new Date(at), new Date(mark));
                } catch { warn('growth commercial scan mark failed', { source: name }); }
            }
        }
        if (!run.stop && (report.requests >= maxRequests || now() >= deadline)) report.more = true;

        if (run.stop) {
            const { kind, code } = run.stop;
            report.error = code;
            report.halted = kind === 'halt';
            report.failed = true;
            if (kind !== 'race') failures++;
            statusClean = false;
            for (const source of deps.sources) {
                await deps.store.note(source.name, {}, { failures, lastError: code, halted: report.halted }).catch(() => {});
            }
            warn('growth commercial pass stopped', { reason: kind, code, requests: report.requests });
        } else if (report.requests > 0 && (failures || !statusClean)) {
            // The engine answered every call: clear a recorded outage or halt, also one left by an earlier process.
            for (const source of deps.sources) await deps.store.note(source.name, {}, { failures: 0, lastError: null, halted: false });
            failures = 0;
            statusClean = true;
        }
        return report;
    }

    /** Ready rows per source past the main cursor (bounded count), for the health card. */
    async function backlog(cap = 10_000): Promise<Partial<Record<SourceName, number>>> {
        const out: Partial<Record<SourceName, number>> = {};
        for (const source of deps.sources) {
            const s = states.get(source.name);
            if (!s) continue;
            const before = idAt(now() - lagMs);
            out[source.name] = s.cursor < before ? await source.count(s.cursor, before, cap) : 0;
        }
        return out;
    }

    return {
        pass,
        backlog,
        consecutiveFailures: () => failures,
        seenSize: () => [...seen.values()].reduce((n, set) => n + set.size, 0),
    };
}

export type CommercialSync = ReturnType<typeof createCommercialSync>;
