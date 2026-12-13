// Durable outbox for growth events in a caller-supplied MongoDB
// collection. Nothing runs on import: callers pass the
// collection, the delivery function and the clock. A row holds only the
// serialized pseudonymous event (serializeEvent's whitelist) plus bookkeeping,
// never secrets, raw IDs or caller metadata. Only the engine's positive ACK
// (stored or deduplicated) removes a row.
//
// Lifecycle: enqueue -> due (next_at <= now) -> claimed under a random lease
// token (next_at = lease end, attempts + 1) -> one of
//   ok        removed;
//   rejected  the engine refused that single event (400/409/413 after splitting
//             the batch): parked as dead, removed by the TTL at expires_at;
//   retry     transient: next_at = now + backoff; dead after maxAttempts;
//   halt      configuration problem (auth, redirect, 404): released unchanged
//             after haltDelayMs, the attempt is not counted;
//   deferred  not sent (budget, request cap, stalled pass): released, not counted.
// A worker that dies keeps its rows leased until the lease ends; any worker
// then reclaims them. Every write after delivery is filtered by the lease
// token, so a worker that lost its lease changes nothing; the engine
// deduplicates the resulting second delivery.
import { randomBytes } from 'node:crypto';
import type { Filter, UpdateFilter, IndexDescription } from 'mongodb';
import { GrowthValidationError, serializeEvent, type GrowthEvent } from './events.js';

export const OUTBOX_MAX_BATCH_EVENTS = 100;
export const OUTBOX_MAX_BATCH_BYTES = 64 * 1024;
const MAX_EVENT_BYTES = 2048;
const ENVELOPE_BYTES = '{"events":[]}'.length;
export const DEAD_AT_MS = 8.64e15;
const NEVER = new Date(DEAD_AT_MS);
const REF = /^[0-9a-f]{64}$/;
const TOKEN = /^[\x21-\x7e]{32,512}$/;

export interface GrowthOutboxDoc {
    /** event_id: one row per event, stable across retries and restarts. */
    _id: string;
    /** JSON of the serialized event, frozen at enqueue. */
    body: string;
    /** Copies of the body's refs, for erasure scrubs. */
    creator_ref?: string;
    anon_ref?: string;
    /** Claims so far (deferred and halted claims are given back). */
    attempts: number;
    /** Due time; while leased, the lease end. */
    next_at: Date;
    /** Never delivered after this; a TTL index removes the row. */
    expires_at: Date;
    lease: string | null;
    dead?: 'rejected' | 'attempts';
}
// Mongoose and the standalone test driver may carry different MongoClient
// types. Share only the operations this queue needs, never a client/session.
type Query = Filter<GrowthOutboxDoc>;
type Projection = { projection?: Record<string, number>; sort?: Record<string, 1 | -1>; limit?: number };
export interface GrowthOutbox {
    createIndexes(indexes: IndexDescription[]): Promise<string[]>;
    updateOne(filter: Query, update: UpdateFilter<GrowthOutboxDoc>, options: {upsert: true; timeoutMS: number}): Promise<{upsertedCount: number}>;
    updateMany(filter: Query, update: UpdateFilter<GrowthOutboxDoc>): Promise<unknown>;
    deleteMany(filter: Query): Promise<{deletedCount: number}>;
    findOne(filter: Query, options: Projection): Promise<GrowthOutboxDoc | null>;
    find(filter: Query, options?: Projection): { toArray(): Promise<GrowthOutboxDoc[]> };
}

/** Indexes for claims, scrubs and expiry. Idempotent. */
export async function ensureGrowthOutboxIndexes(outbox: GrowthOutbox): Promise<void> {
    await outbox.createIndexes([
        { key: { next_at: 1 }, name: 'next_at' },
        { key: { next_at: 1, expires_at: 1 }, name: 'next_at_expiry' },
        { key: { lease: 1 }, name: 'lease' },
        { key: { creator_ref: 1 }, name: 'creator_ref', sparse: true },
        { key: { anon_ref: 1 }, name: 'anon_ref', sparse: true },
        { key: { expires_at: 1 }, name: 'expires_at_ttl', expireAfterSeconds: 0 },
    ]);
}

export interface EnqueueOptions {
    role?: 'runtime' | 'product';
    /** How long an undelivered event is kept, default 7 days. */
    ttlMs?: number;
    now?: () => number;
}
/** 'conflict': the same event_id is already queued with different content; the queued one stands. */
export type EnqueueResult = 'queued' | 'duplicate' | 'conflict';

/**
 * Validates and snapshots the event synchronously (before the first await, so
 * later changes to `event` have no effect), then inserts it once. Throws
 * GrowthValidationError for an invalid event and passes database errors on.
 */
export async function enqueueGrowthEvent(outbox: GrowthOutbox, event: GrowthEvent, opts: EnqueueOptions = {}): Promise<EnqueueResult> {
    const serialized = serializeEvent(event);
    if ((serialized.type === 'product_action') !== (opts.role === 'product') || serialized.product_action === 'credit_pack_purchased') {
        throw new GrowthValidationError('type', 'wrong outbox role');
    }
    const body = JSON.stringify(serialized);
    if (Buffer.byteLength(body, 'utf8') > MAX_EVENT_BYTES) throw new GrowthValidationError('event', 'too large');
    const at = (opts.now ?? Date.now)();
    const ttlMs = num(opts.ttlMs, 60_000, 365 * 86_400_000, 7 * 86_400_000);
    const id = serialized.event_id as string;
    const row: Omit<GrowthOutboxDoc, '_id'> = { body, attempts: 0, next_at: new Date(at), expires_at: new Date(at + ttlMs), lease: null };
    if (typeof serialized.creator_ref === 'string') row.creator_ref = serialized.creator_ref;
    if (typeof serialized.anon_ref === 'string') row.anon_ref = serialized.anon_ref;
    // A row acknowledged and removed between the two steps is inserted again;
    // the engine deduplicates it (or refuses changed content with 409).
    for (let tries = 0; tries < 3; tries++) {
        try {
            const res = await outbox.updateOne({ _id: id }, { $setOnInsert: row }, { upsert: true, timeoutMS: 3000 });
            if (res.upsertedCount === 1) return 'queued';
        } catch (err) {
            if ((err as { code?: unknown })?.code !== 11000) throw err;
        }
        const existing = await outbox.findOne({ _id: id }, { projection: { body: 1 } });
        if (existing) return existing.body === body ? 'duplicate' : 'conflict';
    }
    return 'duplicate';
}

/**
 * Sends a batch: each string is one serialized event (JSON). Must resolve
 * within the pass's lease margin (leaseMs - budgetMs); a throw counts as retry.
 * 'ok' only after the engine confirmed every event as stored or deduplicated.
 */
export type DeliveryOutcome = 'ok' | 'rejected' | 'retry' | 'halt';
export type GrowthDelivery = (bodies: readonly string[]) => Promise<DeliveryOutcome>;

export interface PassOptions {
    batchSize?: number;     // claimed per batch, 1-100, default 100
    maxBatches?: number;    // default 10
    maxRequests?: number;   // delivery calls per pass, splits included, default 50
    budgetMs?: number;      // no delivery call starts after this, default 30 s
    leaseMs?: number;       // > budgetMs, default max(2 min, 2 x budget)
    maxAttempts?: number;   // transient failures before an event is dead, default 8
    backoffBaseMs?: number; // default 5 s, doubled per attempt
    backoffMaxMs?: number;  // default 1 h
    haltDelayMs?: number;   // default 5 min
    now?: () => number;
}

export interface PassReport {
    claimed: number;
    sent: number;
    rejected: number;
    retried: number;
    /** Dead after maxAttempts. */
    exhausted: number;
    /** Released unsent: budget, request cap, stall or halt. */
    deferred: number;
    requests: number;
    halted: boolean;
}

type Verdict = 'ok' | 'rejected' | 'retry';

/**
 * One bounded delivery pass. Several workers may run passes at once.
 * Resolves with counts; rejects only on database errors (leases then expire
 * and the rows are retried).
 */
export async function deliverGrowthOutbox(outbox: GrowthOutbox, deliver: GrowthDelivery, opts: PassOptions = {}): Promise<PassReport> {
    const now = opts.now ?? Date.now;
    const batchSize = num(opts.batchSize, 1, OUTBOX_MAX_BATCH_EVENTS, OUTBOX_MAX_BATCH_EVENTS);
    const maxBatches = num(opts.maxBatches, 1, 1_000, 10);
    const maxRequests = num(opts.maxRequests, 1, 10_000, 50);
    const budgetMs = num(opts.budgetMs, 1, 600_000, 30_000);
    const leaseMs = num(opts.leaseMs, budgetMs + 1, 3_600_000, Math.max(120_000, 2 * budgetMs));
    const maxAttempts = num(opts.maxAttempts, 1, 100, 8);
    const backoffBaseMs = num(opts.backoffBaseMs, 0, 3_600_000, 5_000);
    const backoffMaxMs = num(opts.backoffMaxMs, 0, 7 * 86_400_000, 3_600_000);
    const haltDelayMs = num(opts.haltDelayMs, 0, 86_400_000, 300_000);

    const r: PassReport = { claimed: 0, sent: 0, rejected: 0, retried: 0, exhausted: 0, deferred: 0, requests: 0, halted: false };
    const deadline = now() + budgetMs;
    let delivered = false; // the engine answered ok at least once in this pass
    let stalled = false;   // transient failure with no sign the engine is up: no new top-level sends

    const canSend = (top: boolean) => !r.halted && !(top && stalled) && r.requests < maxRequests && now() < deadline;

    /** Rows left without a verdict are released unsent (deferred). */
    async function send(docs: GrowthOutboxDoc[], verdicts: Map<string, Verdict>, top: boolean): Promise<void> {
        if (!canSend(top)) return;
        r.requests++;
        let outcome: DeliveryOutcome;
        try { outcome = await deliver(docs.map((d) => d.body)); } catch { outcome = 'retry'; }
        if (outcome === 'ok') {
            delivered = true;
            docs.forEach((d) => verdicts.set(d._id, 'ok'));
            return;
        }
        if (outcome === 'halt') {
            r.halted = true;
            docs.forEach((d) => verdicts.delete(d._id));
            return;
        }
        if (outcome === 'retry') {
            // The whole batch failed; halves that succeed below overwrite this.
            docs.forEach((d) => verdicts.set(d._id, 'retry'));
            if (!delivered) {
                stalled = true;
                return; // No ACK yet. Never recurse on an outage.
            }
        } else if (docs.length === 1) {
            verdicts.set(docs[0]._id, 'rejected');
            return;
        }
        // Batches are atomic: split to find a refused event. A batch with an
        // event that failed before is split too, so one event that keeps
        // failing transiently cannot hold its siblings back. Splits stay within
        // maxRequests and the budget.
        if (docs.length > 1 && (outcome === 'rejected' || docs.some((d) => d.attempts > 1))) {
            const mid = Math.ceil(docs.length / 2);
            await send(docs.slice(0, mid), verdicts, false);
            await send(docs.slice(mid), verdicts, false);
        }
    }

    for (let b = 0; b < maxBatches && canSend(true); b++) {
        const token = randomBytes(16).toString('hex');
        const docs = await claim(outbox, token, batchSize, now(), leaseMs);
        if (!docs.length) break;
        r.claimed += docs.length;
        const verdicts = new Map<string, Verdict>();
        for (const chunk of byBytes(docs)) {
            if (!canSend(true)) break;
            if (chunk.length > 1 && chunk.some((d) => d.attempts > 1)) {
                // A failed batch gets two independent probes on its next pass.
                // Only an ACK justifies splitting a transient failure further.
                const mid = Math.ceil(chunk.length / 2);
                const left = chunk.slice(0, mid);
                await send(left, verdicts, false);
                const revisit = !delivered && left.length > 1 && left.every((d) => verdicts.get(d._id) === 'retry');
                await send(chunk.slice(mid), verdicts, false);
                if (revisit && delivered) await send(left, verdicts, false);
            } else {
                await send(chunk, verdicts, true);
            }
        }
        // An authorization failure is a configuration problem. Preserve
        // unresolved rows without charging the transient retry budget.
        if (r.halted) for (const [id, result] of verdicts) if (result === 'retry') verdicts.delete(id);
        await settle(token, docs, verdicts);
        if (docs.length < batchSize) break;
    }
    return r;

    async function settle(token: string, docs: GrowthOutboxDoc[], verdicts: Map<string, Verdict>) {
        const at = now();
        const mine = (list: GrowthOutboxDoc[]): Filter<GrowthOutboxDoc> => ({ _id: { $in: list.map((d) => d._id) }, lease: token });
        const of = (v: Verdict | undefined) => docs.filter((d) => verdicts.get(d._id) === v);
        const ok = of('ok'), rejected = of('rejected'), retry = of('retry'), unsent = of(undefined);
        const exhausted = retry.filter((d) => d.attempts >= maxAttempts);
        r.sent += ok.length; r.rejected += rejected.length; r.exhausted += exhausted.length;
        r.retried += retry.length - exhausted.length; r.deferred += unsent.length;

        if (ok.length) await outbox.deleteMany(mine(ok));
        for (const [dead, list] of [['rejected', rejected], ['attempts', exhausted]] as const) {
            if (list.length) await outbox.updateMany(mine(list), { $set: { lease: null, next_at: NEVER, dead } });
        }
        const waits = new Map<number, GrowthOutboxDoc[]>();
        for (const d of retry) {
            if (d.attempts >= maxAttempts) continue;
            const wait = Math.min(backoffMaxMs, backoffBaseMs * 2 ** (d.attempts - 1));
            waits.set(wait, [...(waits.get(wait) ?? []), d]);
        }
        for (const [wait, list] of waits) {
            await outbox.updateMany(mine(list), { $set: { lease: null, next_at: new Date(at + wait) } });
        }
        if (unsent.length) {
            await outbox.updateMany(mine(unsent), {
                $set: { lease: null, next_at: new Date(at + (r.halted ? haltDelayMs : 0)) }, $inc: { attempts: -1 },
            });
        }
    }
}

async function claim(outbox: GrowthOutbox, token: string, limit: number, at: number, leaseMs: number): Promise<GrowthOutboxDoc[]> {
    const due: Filter<GrowthOutboxDoc> = { next_at: { $lte: new Date(at) }, expires_at: { $gt: new Date(at) } };
    const candidates = await outbox.find(due, { sort: { next_at: 1 }, limit, projection: { _id: 1 } }).toArray();
    if (!candidates.length) return [];
    // Each row is claimed atomically: a row another worker took meanwhile no longer matches `due`.
    await outbox.updateMany(
        { ...due, _id: { $in: candidates.map((d) => d._id) } },
        { $set: { lease: token, next_at: new Date(at + leaseMs) }, $inc: { attempts: 1 } },
    );
    return outbox.find({ lease: token }).toArray();
}

function byBytes(docs: GrowthOutboxDoc[]): GrowthOutboxDoc[][] {
    const out: GrowthOutboxDoc[][] = [];
    let cur: GrowthOutboxDoc[] = [], bytes = ENVELOPE_BYTES;
    for (const d of docs) {
        const size = Buffer.byteLength(d.body, 'utf8');
        if (cur.length && bytes + 1 + size > OUTBOX_MAX_BATCH_BYTES) { out.push(cur); cur = []; bytes = ENVELOPE_BYTES; }
        bytes += size + (cur.length ? 1 : 0); // comma between events
        cur.push(d);
    }
    if (cur.length) out.push(cur);
    return out;
}

/**
 * Removes this outbox's queued and dead rows for a creator, plus every row of
 * the visitors (anon refs) that a queued row links to that creator.
 *
 * Deletion boundaries with several producers:
 * - It covers only this collection. Each in-memory GrowthClient drops its own
 *   queue in eraseCreator; any other outbox collection needs its own scrub.
 * - Order: scrub, then the engine's DELETE /v1/creator, then scrub again. A
 *   delivery already in flight lands either before the engine erase (and is
 *   erased) or after it (and is refused with 409 by the engine's tombstone, so
 *   it is parked dead and expires). Calling the engine first would let a
 *   queued event recreate data, because only the tombstone blocks it.
 * - The engine tombstones the creator and the anon refs it already knows are
 *   linked. A visitor linked only by a still-queued signup/link is known only
 *   here: the scrub removes that visitor's queued rows, but visits that
 *   producer sends later stay unlinked pseudonymous visits.
 * - Events for the creator enqueued after the second scrub are refused by the
 *   engine (dead, then expired); rows are never sent to a third party.
 */
export async function scrubGrowthOutboxCreator(outbox: GrowthOutbox, creatorRef: string): Promise<number> {
    if (typeof creatorRef !== 'string' || !REF.test(creatorRef)) throw new TypeError('creatorRef must be 64 lowercase hex characters');
    const linked = await outbox.find({ creator_ref: creatorRef, anon_ref: { $exists: true } }, { projection: { anon_ref: 1 } }).toArray();
    const visitors = [...new Set(linked.flatMap((d) => (typeof d.anon_ref === 'string' ? [d.anon_ref] : [])))];
    const filter: Filter<GrowthOutboxDoc> = visitors.length
        ? { $or: [{ creator_ref: creatorRef }, { anon_ref: { $in: visitors } }] }
        : { creator_ref: creatorRef };
    return (await outbox.deleteMany(filter)).deletedCount;
}

// ---------------------------------------------------------------------------
// Delivery over HTTP to the private engine (POST /v1/events).

export interface FetchDeliveryConfig {
    role?: 'runtime' | 'product';
    /** Private base URL of the engine, e.g. http://dima-growth:3212. Public hosts are refused. */
    url: string;
    /** Bearer for POST /v1/events (GROWTH_INGEST_KEY). */
    ingestKey: string;
    /** Per request, default 5 s; keep it below the pass's leaseMs - budgetMs. */
    timeoutMs?: number;
    fetch?: typeof fetch;
    /** Called with the engine's counts after each positive ACK (health counters). Must not throw; errors are ignored. */
    onAck?: (accepted: number, deduplicated: number) => void;
}

export function createFetchDelivery(config: FetchDeliveryConfig): GrowthDelivery {
    const endpoint = privateEventsUrl(config?.url);
    const url = config.role === 'product' ? endpoint.replace(/events$/, 'product-events') : endpoint;
    if (typeof config.ingestKey !== 'string' || !TOKEN.test(config.ingestKey)) throw new TypeError('growth ingest key is invalid');
    const authorization = `Bearer ${config.ingestKey}`;
    const timeoutMs = num(config.timeoutMs, 1, 60_000, 5_000);
    const doFetch = config.fetch ?? globalThis.fetch;
    return async (bodies) => {
        if (!bodies.length) return 'ok';
        let res: Response;
        try {
            res = await doFetch(url, {
                method: 'POST',
                headers: { authorization, 'content-type': 'application/json' },
                body: `{"events":[${bodies.join(',')}]}`,
                redirect: 'manual',
                signal: AbortSignal.timeout(timeoutMs),
            });
        } catch {
            return 'retry'; // network or timeout
        }
        if (res.status === 200) {
            const ack = await res.json().catch(() => null) as { accepted?: unknown; deduplicated?: unknown } | null;
            const count = (v: unknown) => (Number.isSafeInteger(v) && (v as number) >= 0 ? (v as number) : NaN);
            const accepted = count(ack?.accepted), deduplicated = count(ack?.deduplicated);
            // Positive ACK only: every event stored or deduplicated. Anything else is unproven.
            if (accepted + deduplicated !== bodies.length) return 'retry';
            try { config.onAck?.(accepted, deduplicated); } catch { /* counters never affect delivery */ }
            return 'ok';
        }
        await res.body?.cancel().catch(() => {});
        if (res.status === 400 || res.status === 409 || res.status === 413) return 'rejected';
        if (res.status === 408 || res.status === 429 || res.status >= 500) return 'retry';
        return 'halt'; // 3xx, 401, 403, 404, 415, other 4xx
    };
}

function privateEventsUrl(raw: unknown): string {
    let u: URL;
    try { u = new URL(String(raw)); } catch { throw new TypeError('growth url is invalid'); }
    if ((u.protocol !== 'http:' && u.protocol !== 'https:') || u.username || u.password || u.search || u.hash) {
        throw new TypeError('growth url must be a plain http(s) URL');
    }
    if (!isPrivateHost(u.hostname)) throw new TypeError('growth url must name a private host');
    return `${u.origin}${u.pathname.replace(/\/+$/, '')}/v1/events`;
}

/** Docker service names (one label), localhost, *.internal, RFC 1918, loopback and IPv6 ULA. */
function isPrivateHost(host: string): boolean {
    if (host === 'localhost' || host.endsWith('.internal') || /^[a-z0-9]([a-z0-9_-]*[a-z0-9])?$/i.test(host)) return true;
    const v4 = /^(\d+)\.(\d+)\.\d+\.\d+$/.exec(host);
    if (v4) {
        const [a, b] = [Number(v4[1]), Number(v4[2])];
        return a === 10 || a === 127 || (a === 172 && b >= 16 && b <= 31) || (a === 192 && b === 168);
    }
    const v6 = host.startsWith('[') ? host.slice(1, -1).toLowerCase() : '';
    return v6 === '::1' || /^f[cd][0-9a-f]{2}:/.test(v6);
}

function num(v: number | undefined, min: number, max: number, fallback: number): number {
    return typeof v === 'number' && Number.isSafeInteger(v) && v >= min && v <= max ? v : fallback;
}
