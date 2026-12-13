// Measured growth health counters. Nothing runs on import: the timer starts
// only after start() (API/bot startGrowth) or the first counted event in a
// supervised cron process.
//
// Counting is in memory; one upsert per heartbeat (producers, every 60 s) or per
// delivery pass with results (queues) persists it with $inc, so there is never an
// extra database write per event. A failed write puts the counts back for the
// next attempt. Documents hold only counts and timestamps: no refs, IDs, bodies
// or error messages. Collection: growth_health, documents
//   producer:<api|bot|cron> {queued, dropped, last_seen_at, last_event_at, since}
//   queue:<runtime|product> {accepted, deduplicated, rejected, exhausted, updated_at, since}

export const GROWTH_HEALTH_COLLECTION = 'growth_health';
export const GROWTH_HEARTBEAT_MS = 60_000;
export const PRODUCERS = ['api', 'bot', 'cron'] as const;
export const QUEUES = ['runtime', 'product'] as const;
export type ProducerName = (typeof PRODUCERS)[number];
export type QueueName = (typeof QUEUES)[number];
/** Outbox collection per queue (delivery.ts). */
export const QUEUE_COLLECTIONS: Record<QueueName, string> = { runtime: 'growth_outbox', product: 'growth_product_outbox' };

const WRITE_MS = 3_000;

export interface HealthWriter {
    updateOne(filter: { _id: string }, update: Record<string, unknown>, options: { upsert: true; timeoutMS: number }): Promise<unknown>;
}

export interface HealthCounterDeps {
    collection?: () => Promise<HealthWriter>;
    now?: () => number;
    env?: Record<string, string | undefined>;
    intervalMs?: number;
}

type QueueTotals = { accepted: number; deduplicated: number; rejected: number; exhausted: number };
const zero = (): QueueTotals => ({ accepted: 0, deduplicated: 0, rejected: 0, exhausted: 0 });
const add = (n: unknown) => (typeof n === 'number' && Number.isSafeInteger(n) && n > 0 ? n : 0);

async function mongoCollection(): Promise<HealthWriter> {
    const { default: mongoose } = await import('mongoose');
    const db = mongoose.connection.db;
    if (!db) throw new Error('growth database unavailable');
    return db.collection(GROWTH_HEALTH_COLLECTION) as unknown as HealthWriter;
}

export function createHealthCounters(deps: HealthCounterDeps = {}) {
    const collection = deps.collection ?? mongoCollection;
    const now = deps.now ?? Date.now;
    const env = deps.env ?? process.env;
    const intervalMs = deps.intervalMs ?? GROWTH_HEARTBEAT_MS;

    let name: ProducerName | undefined;
    let timer: NodeJS.Timeout | undefined;
    let stopped: Promise<void> | undefined;
    let inflight: Promise<void> | undefined;
    let lastBeat = -Infinity;
    let started = false;
    const pending = { queued: 0, dropped: 0, lastEventAt: 0 };
    const queues: Record<QueueName, QueueTotals> = { runtime: zero(), product: zero() };

    /** API and bot name themselves; supervised cron children are 'cron'; anything else is not counted. */
    function producer(): ProducerName | undefined {
        if (!name && env.CRON_SUPERVISOR === 'true') name = 'cron';
        return name;
    }

    function arm() {
        if (timer || stopped) return;
        timer = setInterval(() => { void flush(); }, intervalMs);
        timer.unref?.();
    }

    function flush(): Promise<void> {
        const who = producer();
        if (!who) return Promise.resolve();
        if (inflight) return inflight;
        const queued = pending.queued, dropped = pending.dropped, last = pending.lastEventAt;
        pending.queued = 0; pending.dropped = 0; pending.lastEventAt = 0;
        const at = new Date(now());
        const update = {
            $inc: { queued, dropped },
            $max: { last_seen_at: at, ...(last ? { last_event_at: new Date(last) } : {}) },
            $setOnInsert: { since: at },
        };
        lastBeat = +at; // Throttle diagnostic writes even while the database is unavailable.
        inflight = (async () => {
            try {
                const c = await collection();
                await c.updateOne({ _id: `producer:${who}` }, update, { upsert: true, timeoutMS: WRITE_MS });
            } catch {
                pending.queued += queued; pending.dropped += dropped;
                pending.lastEventAt = Math.max(pending.lastEventAt, last);
            } finally {
                inflight = undefined;
            }
        })();
        return inflight;
    }

    return {
        /** First name wins; idempotent. */
        identify(service: ProducerName) {
            if (!name && PRODUCERS.includes(service)) name = service;
        },
        producer,
        /** Starts the heartbeat (one immediate beat, then every interval). Idempotent; never throws. */
        start(): Promise<void> {
            if (!producer() || stopped || started) return Promise.resolve();
            started = true;
            arm();
            return flush();
        },
        /** A new event reached the durable outbox. */
        queued(at = now()) {
            if (!producer()) return;
            pending.queued++;
            pending.lastEventAt = Math.max(pending.lastEventAt, at);
            arm();
        },
        /** An event this process produced was lost before reaching the outbox. */
        dropped(n = 1) {
            if (!producer()) return;
            pending.dropped += add(n);
            arm();
        },
        /**
         * Heartbeat for a long-running process with its own loop (cron workers):
         * writes at most once per interval. Never throws.
         */
        beat(): Promise<void> {
            if (!producer() || stopped || now() - lastBeat < intervalMs) return Promise.resolve();
            return flush();
        },
        /** Stops the timer and makes one final bounded flush. Idempotent. */
        stop(): Promise<void> {
            if (stopped) return stopped;
            if (timer) clearInterval(timer);
            timer = undefined;
            stopped = (async () => { await inflight; await Promise.all([flush(), this.settled('runtime'), this.settled('product')]); })();
            return stopped;
        },
        /** Engine ACK counts of one request (stored + already stored). */
        ack(queue: QueueName, accepted: number, deduplicated: number) {
            const q = queues[queue];
            if (!q) return;
            q.accepted += add(accepted); q.deduplicated += add(deduplicated);
        },
        /** Pass results: refused single events and events dead after the attempt limit. Persists with the pending ACKs. */
        async settled(queue: QueueName, result: { rejected?: number; exhausted?: number } = {}): Promise<void> {
            const q = queues[queue];
            if (!q) return;
            q.rejected += add(result.rejected); q.exhausted += add(result.exhausted);
            if (!q.accepted && !q.deduplicated && !q.rejected && !q.exhausted) return;
            const snap = { ...q };
            queues[queue] = zero();
            const at = new Date(now());
            try {
                const c = await collection();
                await c.updateOne({ _id: `queue:${queue}` }, { $inc: snap, $max: { updated_at: at }, $setOnInsert: { since: at } },
                    { upsert: true, timeoutMS: WRITE_MS });
            } catch {
                const cur = queues[queue];
                for (const k of Object.keys(snap) as (keyof QueueTotals)[]) cur[k] += snap[k];
            }
        },
        /** For tests and diagnostics: unsaved counts. */
        unsaved: () => ({ ...pending, queues: { runtime: { ...queues.runtime }, product: { ...queues.product } } }),
    };
}

export type HealthCounters = ReturnType<typeof createHealthCounters>;

let shared: HealthCounters | undefined;
/** The process-wide counters, created on first use (no timer until start or a counted event). */
export function healthCounters(): HealthCounters {
    return shared ??= createHealthCounters();
}
