// Batching client for the private dima-growth engine. Nothing runs on import:
// the queue, timer and requests exist only after createGrowthClient().
// Never logs; failures are visible through stats().
import { createGrowthIds, serializeEvent, type GrowthEvent, type GrowthIds, type SerializedEvent } from './events.js';

export const MAX_BATCH_EVENTS = 100;
export const MAX_BATCH_BYTES = 64 * 1024;

export interface GrowthClientConfig {
    /** Private base URL, e.g. http://dima-growth:3212 (GROWTH_URL). */
    url: string;
    /** Instantiate one client per credential. The default is runtime only. */
    role?: 'runtime' | 'product' | 'business';
    /** Supply only the matching role's key. */
    ingestKey: string;
    /** Secret for refs and event IDs, at least 32 bytes (GROWTH_HMAC_KEY). */
    hmacKey: string;
    /** Bearer for DELETE /v1/creator (GROWTH_ERASE_KEY); without it eraseCreator throws. */
    eraseKey?: string;
    maxQueue?: number;          // default 10_000
    flushIntervalMs?: number;   // default 5_000
    flushTimeoutMs?: number;    // timer-driven flushes, default 15_000
    requestTimeoutMs?: number;  // default 5_000
    maxRetries?: number;        // transient retries inside one flush, default 2
    maxAttempts?: number;       // transient failures per event across flushes before dropping, default 6
    retryBaseMs?: number;       // backoff base, default 250
}

export interface GrowthClientDeps {
    fetch?: typeof fetch;
    now?: () => number;
}

export interface GrowthStats {
    queued: number;
    submitted: number;
    sent: number;
    /** Refused by submit(): invalid event or client closed. */
    rejectedInvalid: number;
    /** Single events the engine refused (400/409/413) after batch splitting. */
    rejectedByServer: number;
    droppedQueueFull: number;
    droppedRetries: number;
    droppedErased: number;
    /** Dropped after a permanent non-poison failure (redirect, 404, other 4xx). */
    failed: number;
    requests: number;
    retries: number;
    /** Last failure code: http_<status>, network, timeout, unauthorized. Never a message or value. */
    lastError: string | null;
}

export interface FlushReport extends GrowthStats { timedOut: boolean }

export interface GrowthClient {
    readonly ids: GrowthIds;
    /** Synchronous and never throws. Returns false when the event was refused or dropped. */
    submit(event: GrowthEvent): boolean;
    /** Serialized with every other flush; resolves (never rejects) by about timeoutMs. */
    flush(timeoutMs?: number): Promise<FlushReport>;
    /** Stops the timer, refuses new events and makes a final flush. */
    close(timeoutMs?: number): Promise<FlushReport>;
    /**
     * DELETE /v1/creator. Drops pending events for the creator first, then
     * resolves on 200 and throws otherwise (fail closed). Idempotent.
     */
    eraseCreator(creatorRef: string, timeoutMs?: number): Promise<void>;
    stats(): GrowthStats;
}

export class GrowthEraseError extends Error {
    constructor(readonly code: string) {
        super(`growth erase failed: ${code}`);
        this.name = 'GrowthEraseError';
    }
}

/** Reads the client config from an env-like object; returns null when growth is not configured. */
export function growthConfigFromEnv(env: Record<string, string | undefined>): GrowthClientConfig | null {
    const { GROWTH_URL: url, GROWTH_INGEST_KEY: ingestKey, GROWTH_HMAC_KEY: hmacKey, GROWTH_ERASE_KEY: eraseKey } = env;
    if (!url || !ingestKey || !hmacKey) return null;
    return { url, ingestKey, hmacKey, eraseKey: eraseKey || undefined };
}

interface Entry { readonly event: SerializedEvent; readonly body: string; attempts: number }
type PostResult = 'ok' | 'split' | 'auth' | 'transient' | 'permanent';

const TOKEN = /^[\x21-\x7e]{32,512}$/;
const MAX_ERASED_REMEMBERED = 10_000;

function validateConfig(c: GrowthClientConfig): URL {
    if (!c || typeof c !== 'object') throw new TypeError('growth config is required');
    let base: URL;
    try { base = new URL(c.url); } catch { throw new TypeError('growth url is invalid'); }
    if ((base.protocol !== 'http:' && base.protocol !== 'https:') || base.username || base.password || base.search || base.hash) {
        throw new TypeError('growth url must be a plain http(s) URL');
    }
    if (typeof c.ingestKey !== 'string' || !TOKEN.test(c.ingestKey)) throw new TypeError('growth ingest key is invalid');
    if (c.eraseKey !== undefined && (typeof c.eraseKey !== 'string' || !TOKEN.test(c.eraseKey))) throw new TypeError('growth erase key is invalid');
    const keys = [c.ingestKey, c.hmacKey, c.eraseKey].filter((k) => k !== undefined);
    if (new Set(keys).size !== keys.length) throw new TypeError('growth keys must be distinct');
    return base;
}

const positive = (v: number | undefined, d: number) => (typeof v === 'number' && Number.isSafeInteger(v) && v >= 0 ? v : d);

export function createGrowthClient(config: GrowthClientConfig, deps: GrowthClientDeps = {}): GrowthClient {
    const base = validateConfig(config);
    const ids = createGrowthIds(config.hmacKey);
    const root = base.pathname.replace(/\/+$/, '');
    const role = config.role ?? 'runtime';
    if (!['runtime', 'product', 'business'].includes(role)) throw new TypeError('invalid growth role');
    const eventsUrl = `${base.origin}${root}/v1/${role === 'runtime' ? '' : role + '-'}events`;
    const creatorUrl = `${base.origin}${root}/v1/creator`;
    const ingestAuth = `Bearer ${config.ingestKey}`;
    const eraseAuth = config.eraseKey && `Bearer ${config.eraseKey}`;
    const doFetch = deps.fetch ?? globalThis.fetch;
    const now = deps.now ?? Date.now;
    const maxQueue = Math.max(1, positive(config.maxQueue, 10_000));
    const flushIntervalMs = positive(config.flushIntervalMs, 5_000);
    const flushTimeoutMs = positive(config.flushTimeoutMs, 15_000);
    const requestTimeoutMs = Math.max(1, positive(config.requestTimeoutMs, 5_000));
    const maxRetries = positive(config.maxRetries, 2);
    const maxAttempts = Math.max(1, positive(config.maxAttempts, 6));
    const retryBaseMs = positive(config.retryBaseMs, 250);

    const s: GrowthStats = {
        queued: 0, submitted: 0, sent: 0, rejectedInvalid: 0, rejectedByServer: 0, droppedQueueFull: 0,
        droppedRetries: 0, droppedErased: 0, failed: 0, requests: 0, retries: 0, lastError: null,
    };
    let queue: Entry[] = [];
    const erased = new Set<string>();
    const erasedVisitors = new Set<string>();
    function remember(set: Set<string>, ref: string) {
        if (!set.has(ref) && set.size >= MAX_ERASED_REMEMBERED) set.delete(set.values().next().value!);
        set.add(ref);
    }
    let timer: NodeJS.Timeout | null = null;
    let tail: Promise<unknown> = Promise.resolve();
    let scheduledFlush = false;
    let closed = false;
    let unauthorized = false;

    const stats = (): GrowthStats => ({ ...s, queued: queue.length });
    const isErased = (e: Entry) => (typeof e.event.creator_ref === 'string' && erased.has(e.event.creator_ref))
        || (typeof e.event.anon_ref === 'string' && erasedVisitors.has(e.event.anon_ref));

    function schedule(delay: number) {
        if (closed || scheduledFlush) return;
        if (timer && delay === 0) { clearTimeout(timer); timer = null; }
        if (timer) return;
        timer = setTimeout(async () => {
            timer = null;
            scheduledFlush = true;
            await flush(flushTimeoutMs);
            scheduledFlush = false;
            if (queue.length) schedule(flushIntervalMs);
        }, delay);
        timer.unref?.();
    }

    function submit(event: GrowthEvent): boolean {
        if (closed) { s.rejectedInvalid++; return false; }
        if (unauthorized) { s.failed++; return false; }
        let entry: Entry;
        try {
            const serialized = serializeEvent(event);
            const required = serialized.type !== 'product_action' ? 'runtime'
                : serialized.product_action === 'credit_pack_purchased' ? 'business' : 'product';
            if (role !== required) { s.rejectedInvalid++; return false; }
            entry = { event: serialized, body: JSON.stringify(serialized), attempts: 0 };
        } catch {
            s.rejectedInvalid++;
            return false;
        }
        if (isErased(entry)) { s.droppedErased++; return false; }
        if (queue.length >= maxQueue) { s.droppedQueueFull++; return false; }
        queue.push(entry);
        s.submitted++;
        if (queue.length === 1 || queue.length === MAX_BATCH_EVENTS) schedule(queue.length === 1 ? flushIntervalMs : 0);
        return true;
    }

    function takeBatch(): Entry[] {
        const batch: Entry[] = [];
        let bytes = '{"events":[]}'.length;
        while (queue.length && batch.length < MAX_BATCH_EVENTS) {
            const size = Buffer.byteLength(queue[0].body, 'utf8') + (batch.length ? 1 : 0);
            if (bytes + size > MAX_BATCH_BYTES) break;
            bytes += size;
            batch.push(queue.shift()!);
        }
        if (!batch.length) batch.push(queue.shift()!); // oversized single event: the engine answers 413
        return batch;
    }

    async function post(batch: Entry[], budget: number): Promise<PostResult> {
        s.requests++;
        let res: Response;
        try {
            res = await doFetch(eventsUrl, {
                method: 'POST',
                headers: { authorization: ingestAuth, 'content-type': 'application/json' },
                body: `{"events":[${batch.map((e) => e.body).join(',')}]}`,
                redirect: 'manual',
                signal: AbortSignal.timeout(budget),
            });
        } catch (err) {
            s.lastError = (err as Error)?.name === 'TimeoutError' ? 'timeout' : 'network';
            return 'transient';
        }
        await res.body?.cancel().catch(() => {});
        if (res.status === 200) return 'ok';
        s.lastError = res.status === 401 || res.status === 403 ? 'unauthorized' : `http_${res.status}`;
        if (res.status === 400 || res.status === 409 || res.status === 413) return 'split';
        if (res.status === 401 || res.status === 403) return 'auth';
        if (res.status === 408 || res.status === 429 || res.status >= 500) return 'transient';
        return 'permanent';
    }

    /** Delivers a batch; returns entries to requeue (draining then stops). */
    async function deliver(batch: Entry[], deadline: number): Promise<Entry[]> {
        for (let retry = 0; ; retry++) {
            if (unauthorized) { s.failed += batch.length; return []; }
            const budget = Math.min(requestTimeoutMs, deadline - now());
            if (budget <= 0) return batch;
            const result = await post(batch, budget);
            switch (result) {
                case 'ok': s.sent += batch.length; return [];
                case 'permanent': s.failed += batch.length; return [];
                case 'auth':
                    // Credentials are fixed for the lifetime of this instance.
                    unauthorized = true;
                    s.failed += batch.length + queue.length;
                    queue = [];
                    return [];
                case 'split': {
                    if (batch.length === 1) { s.rejectedByServer++; return []; }
                    const mid = Math.ceil(batch.length / 2);
                    const left = await deliver(batch.slice(0, mid), deadline);
                    return left.length ? [...left, ...batch.slice(mid)] : deliver(batch.slice(mid), deadline);
                }
                case 'transient': {
                    // Splitting an atomic rejection does not consume a healthy event's retries.
                    batch.forEach((e) => e.attempts++);
                    const delay = retryBaseMs * 2 ** retry;
                    const keep = batch.filter((e) => e.attempts < maxAttempts);
                    s.droppedRetries += batch.length - keep.length;
                    if (!keep.length || retry >= maxRetries || now() + delay >= deadline) return keep;
                    batch = keep;
                    s.retries++;
                    if (delay > 0) await new Promise((r) => setTimeout(r, delay)); // bounded by the deadline
                }
            }
        }
    }

    async function drain(deadline: number): Promise<void> {
        while (queue.length && now() < deadline) {
            const batch = takeBatch();
            const requeue = (await deliver(batch, deadline)).filter((e) => {
                if (!isErased(e)) return true;
                s.droppedErased++;
                return false;
            });
            if (requeue.length) {
                queue = [...requeue, ...queue];
                s.droppedQueueFull += Math.max(0, queue.length - maxQueue);
                queue.length = Math.min(queue.length, maxQueue);
                break;
            }
        }
    }

    function flush(timeoutMs = flushTimeoutMs): Promise<FlushReport> {
        const budget = Math.min(60_000, Math.floor(positive(timeoutMs, flushTimeoutMs)));
        const deadline = now() + budget;
        const run = tail.then(() => drain(deadline)).catch(() => { s.lastError = 'internal'; });
        tail = run;
        // An earlier drain can outlive a short shutdown timeout. Bound the caller's
        // wait independently without starting concurrent deliveries.
        return new Promise((resolve) => {
            const timeout = setTimeout(() => resolve({ ...stats(), timedOut: true }), budget);
            void run.then(() => {
                clearTimeout(timeout);
                if (queue.length && !closed) schedule(flushIntervalMs);
                resolve({ ...stats(), timedOut: queue.length > 0 && now() >= deadline });
            });
        });
    }

    async function close(timeoutMs = flushTimeoutMs): Promise<FlushReport> {
        closed = true;
        if (timer) { clearTimeout(timer); timer = null; }
        return flush(timeoutMs);
    }

    async function eraseCreator(creatorRef: string, timeoutMs = requestTimeoutMs): Promise<void> {
        if (typeof creatorRef !== 'string' || !/^[0-9a-f]{64}$/.test(creatorRef)) throw new GrowthEraseError('invalid_creator_ref');
        if (!eraseAuth) throw new GrowthEraseError('erase_key_missing');
        // A pending signup/link may be the only association with an anonymous visit.
        const visitors = new Set<string>();
        function discardPending() {
            for (const { event } of queue) {
                if (event.creator_ref === creatorRef && typeof event.anon_ref === 'string') visitors.add(event.anon_ref);
            }
            const before = queue.length;
            queue = queue.filter(({ event }) => event.creator_ref !== creatorRef
                && !(typeof event.anon_ref === 'string' && visitors.has(event.anon_ref)));
            s.droppedErased += before - queue.length;
        }
        discardPending();
        const deadline = now() + Math.min(60_000, Math.floor(positive(timeoutMs, requestTimeoutMs)));
        for (let attempt = 0; ; attempt++) {
            const budget = Math.min(requestTimeoutMs, deadline - now());
            if (budget <= 0) throw new GrowthEraseError('timeout');
            let error = 'network';
            try {
                const res = await doFetch(creatorUrl, {
                    method: 'DELETE',
                    headers: { authorization: eraseAuth, 'x-creator-ref': creatorRef },
                    redirect: 'manual', signal: AbortSignal.timeout(budget),
                });
                if (res.status === 200) {
                    const ack = await res.json().catch(() => null) as { erased?: boolean } | null;
                    if (ack?.erased !== true) throw new GrowthEraseError('invalid_response');
                    discardPending();
                    remember(erased, creatorRef);
                    for (const visitor of visitors) remember(erasedVisitors, visitor);
                    return;
                }
                await res.body?.cancel().catch(() => {});
                error = `http_${res.status}`;
                if (res.status < 500 && res.status !== 408 && res.status !== 429) throw new GrowthEraseError(error);
            } catch (err) {
                if (err instanceof GrowthEraseError) throw err;
                if ((err as Error)?.name === 'TimeoutError') error = 'timeout';
            }
            const delay = retryBaseMs * 2 ** attempt;
            if (attempt >= maxRetries || now() + delay >= deadline) throw new GrowthEraseError(error);
            if (delay > 0) await new Promise((resolve) => setTimeout(resolve, delay));
        }
    }

    return Object.freeze({ ids, submit, flush, close, eraseCreator, stats });
}
