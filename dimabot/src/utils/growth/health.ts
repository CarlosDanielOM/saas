// Owner-only growth pipeline health (GET /admin-site/growth/health, Envelope.data).
// Read only and bounded: eight reads in parallel, each with a server time
// limit and counts capped. Nothing runs on import. Output holds only counts,
// timestamps and fixed names: never refs, IDs, bodies, keys or error messages.
//
// Sources:
//   producers   growth_health producer:<api|bot|cron> (health_counters.ts): heartbeat
//               (last_seen_at, every 60 s), newest event that reached an outbox, and
//               counts queued/dropped since the counters were installed.
//   queues      live outbox state (growth_outbox, growth_product_outbox) plus
//               growth_health queue:<name> counts: engine ACKs (accepted/deduplicated)
//               and dead events (rejected/exhausted) since instrumentation.
//   commercial  growth_commercial_state per source (commercial_store.ts): cutoff,
//               totals, delivery status and the newest successful scan mark.
import { DEAD_AT_MS } from './outbox.js';
import { GROWTH_HEALTH_COLLECTION, PRODUCERS, QUEUES, QUEUE_COLLECTIONS, type ProducerName, type QueueName } from './health_counters.js';

export interface GrowthHealth {
    as_of: string;
    producers: { name: string; last_seen_at: string | null; last_event_at: string | null; queued: number; dropped: number }[];
    queues: {
        name: string; pending: number; dead: number; oldest_due_seconds: number | null;
        accepted: number; deduplicated: number; rejected: number; exhausted: number;
    }[];
    commercial: {
        source: string; cutoff_at: string; last_scan_at: string | null; accepted: number; deduplicated: number;
        rejected: number; failures: number; halted: boolean; lag_seconds: number | null;
    }[];
}

type Doc = Record<string, unknown>;
interface ReadCollection {
    find(filter: Doc, options: { projection: Doc; maxTimeMS: number }): { toArray(): Promise<Doc[]> };
    findOne(filter: Doc, options: { sort: Doc; projection: Doc; maxTimeMS: number }): Promise<Doc | null>;
    countDocuments(filter: Doc, options: { limit: number; maxTimeMS: number }): Promise<number>;
}
export interface HealthDb { collection(name: string): ReadCollection }
export interface GrowthHealthOptions {
    db?: HealthDb;
    now?: () => number;
}

/** Counts stop here (a lower bound); far above any healthy backlog. */
export const HEALTH_COUNT_CAP = 1_000_000;
const READ_MS = 1_500;
/** Dead rows carry next_at = this (outbox.ts NEVER), so dead/pending reads use the next_at index. */
const NEVER = new Date(DEAD_AT_MS);
const COMMERCIAL_SOURCES = ['polar', 'usage'] as const;
/** commercial_store.ts COMMERCIAL_STATE_COLLECTION; not imported, to keep billing modules out of this reader. */
export const COMMERCIAL_STATE = 'growth_commercial_state';

const count = (v: unknown): number => {
    const n = typeof v === 'number' ? v : typeof v === 'bigint' ? Number(v) : Number((v as { valueOf?: () => unknown })?.valueOf?.());
    return Number.isFinite(n) && n > 0 ? Math.min(Number.MAX_SAFE_INTEGER, Math.floor(n)) : 0;
};
const date = (v: unknown): Date | null => (v instanceof Date && Number.isFinite(+v) && +v < +NEVER ? v : null);
const iso = (v: unknown): string | null => date(v)?.toISOString() ?? null;
const seconds = (ms: number) => Math.max(0, Math.floor(ms / 1000));

async function mongoDb(): Promise<HealthDb> {
    const { default: mongoose } = await import('mongoose');
    const db = mongoose.connection.db;
    if (!db) throw new Error('growth database unavailable');
    return db as unknown as HealthDb;
}

/** Rejects (without details) when the database is unavailable or a read exceeds its time limit. */
export async function growthHealth(options: GrowthHealthOptions = {}): Promise<GrowthHealth> {
    const db = options.db ?? await mongoDb();
    const at = (options.now ?? Date.now)();
    const now = new Date(at);
    const health = db.collection(GROWTH_HEALTH_COLLECTION);
    const ids = [...PRODUCERS.map(p => `producer:${p}`), ...QUEUES.map(q => `queue:${q}`)];

    const live = (name: QueueName) => {
        const outbox = db.collection(QUEUE_COLLECTIONS[name]);
        const due = { next_at: { $lte: now }, expires_at: { $gt: now } };
        return Promise.all([
            // Undelivered and not dead: due, leased or waiting for a retry, not past expiry.
            outbox.countDocuments({ next_at: { $lt: NEVER }, expires_at: { $gt: now } }, { limit: HEALTH_COUNT_CAP, maxTimeMS: READ_MS }),
            outbox.countDocuments({ next_at: NEVER }, { limit: HEALTH_COUNT_CAP, maxTimeMS: READ_MS }),
            outbox.findOne(due, { sort: { next_at: 1 }, projection: { _id: 0, next_at: 1 }, maxTimeMS: READ_MS }),
        ]);
    };

    const [docs, commercialDocs, ...queueStates] = await Promise.all([
        health.find({ _id: { $in: ids } }, {
            projection: { _id: 1, queued: 1, dropped: 1, last_seen_at: 1, last_event_at: 1, accepted: 1, deduplicated: 1, rejected: 1, exhausted: 1 },
            maxTimeMS: READ_MS,
        }).toArray(),
        db.collection(COMMERCIAL_STATE).find({ _id: { $in: [...COMMERCIAL_SOURCES] } }, {
            projection: { _id: 1, cutoff_at: 1, totals: 1, failures: 1, halted: 1, last_scan_at: 1, scanned_through: 1 },
            maxTimeMS: READ_MS,
        }).toArray(),
        ...QUEUES.map(live),
    ]);
    const byId = new Map(docs.map(d => [String(d._id), d]));

    const producers = PRODUCERS.map((name: ProducerName) => {
        const d = byId.get(`producer:${name}`);
        return { name, last_seen_at: iso(d?.last_seen_at), last_event_at: iso(d?.last_event_at), queued: count(d?.queued), dropped: count(d?.dropped) };
    });

    const queues = QUEUES.map((name, i) => {
        const [pending, dead, oldest] = queueStates[i];
        const d = byId.get(`queue:${name}`);
        const due = date(oldest?.next_at);
        return {
            name, pending: count(pending), dead: count(dead), oldest_due_seconds: due ? seconds(at - +due) : null,
            accepted: count(d?.accepted), deduplicated: count(d?.deduplicated), rejected: count(d?.rejected), exhausted: count(d?.exhausted),
        };
    });

    // Only sources the worker has opened: before its first start there is no cutoff to report.
    const commercial = COMMERCIAL_SOURCES.flatMap(source => {
        const d = commercialDocs.find(doc => doc._id === source);
        const cutoff = date(d?.cutoff_at);
        if (!d || !cutoff) return [];
        const totals = (d.totals && typeof d.totals === 'object' ? d.totals : {}) as Doc;
        const scan = date(d.last_scan_at), through = date(d.scanned_through);
        return [{
            source, cutoff_at: cutoff.toISOString(), last_scan_at: scan?.toISOString() ?? null,
            accepted: count(totals.accepted), deduplicated: count(totals.deduplicated), rejected: count(totals.rejected),
            failures: count(d.failures), halted: d.halted === true,
            lag_seconds: scan && through ? seconds(at - +through) : null,
        }];
    });

    return { as_of: now.toISOString(), producers, queues, commercial };
}
