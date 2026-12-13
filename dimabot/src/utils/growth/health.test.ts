// Health counters and the owner health report, against small in-memory stand-ins.
import assert from 'node:assert/strict';
import { test } from 'node:test';
import { COMMERCIAL_STATE_COLLECTION } from './commercial_store.js';
import { COMMERCIAL_STATE, growthHealth, HEALTH_COUNT_CAP, type GrowthHealth, type HealthDb } from './health.js';
import { createHealthCounters, GROWTH_HEALTH_COLLECTION, QUEUE_COLLECTIONS, type HealthWriter } from './health_counters.js';

const T0 = Date.parse('2026-12-13T12:00:00Z');
const NEVER = new Date(8.64e15);

type Write = { id: string; update: Record<string, any> };
function writer(fail = { next: 0 }) {
    const writes: Write[] = [];
    const docs = new Map<string, Record<string, any>>();
    const c: HealthWriter = {
        async updateOne(filter, update, options) {
            assert.equal(options.upsert, true);
            if (fail.next > 0) { fail.next--; throw new Error('down'); }
            writes.push({ id: filter._id, update: structuredClone(update) });
            const d = docs.get(filter._id) ?? {};
            if (!docs.has(filter._id)) Object.assign(d, (update as any).$setOnInsert ?? {});
            for (const [k, v] of Object.entries((update as any).$inc ?? {})) d[k] = (d[k] ?? 0) + (v as number);
            for (const [k, v] of Object.entries((update as any).$max ?? {})) if (!d[k] || +d[k] < +(v as Date)) d[k] = v;
            docs.set(filter._id, d);
        },
    };
    return { collection: async () => c, writes, docs, fail };
}

test('producer counters: in memory per event, one upsert per heartbeat, counts kept on failure', async () => {
    const clock = { now: T0 };
    const w = writer();
    const counters = createHealthCounters({ collection: w.collection, now: () => clock.now, env: {}, intervalMs: 60_000 });

    counters.queued(); counters.dropped();
    assert.equal(w.writes.length, 0);
    assert.deepEqual(counters.unsaved().queued, 0, 'a process with no producer identity counts nothing');

    counters.identify('api');
    counters.identify('bot');
    assert.equal(counters.producer(), 'api', 'the first identity wins');
    await counters.start();
    await counters.start();
    assert.equal(w.writes.length, 1, 'start is idempotent and beats once');
    assert.deepEqual(w.writes[0], { id: 'producer:api', update: {
        $inc: { queued: 0, dropped: 0 }, $max: { last_seen_at: new Date(T0) }, $setOnInsert: { since: new Date(T0) },
    } });

    for (let i = 0; i < 500; i++) counters.queued(T0 + i);
    counters.dropped(2);
    counters.dropped(-5);
    assert.equal(w.writes.length, 1, 'no write per event');

    clock.now = T0 + 30_000;
    await counters.beat();
    assert.equal(w.writes.length, 1, 'beat writes at most once per interval');

    clock.now = T0 + 60_000;
    w.fail.next = 1;
    await counters.beat();
    assert.equal(w.writes.length, 1);
    assert.equal(counters.unsaved().queued, 500, 'a failed write keeps the counts');

    await counters.beat();
    assert.equal(w.writes.length, 1, 'failing writes also respect the heartbeat interval');
    counters.queued(T0 + 61_000);
    clock.now += 60_000;
    await counters.beat();
    assert.deepEqual(w.writes[1].update.$inc, { queued: 501, dropped: 2 });
    assert.equal(+w.writes[1].update.$max.last_event_at, T0 + 61_000);
    assert.equal(w.docs.get('producer:api')!.queued, 501);
    assert.equal(+w.docs.get('producer:api')!.since, T0);

    counters.queued();
    clock.now = T0 + 130_000;
    await Promise.all([counters.stop(), counters.stop()]);
    assert.equal(w.writes.length, 3, 'stop flushes once');
    assert.equal(w.docs.get('producer:api')!.queued, 502);
    await counters.start();
    assert.equal(w.writes.length, 3, 'no restart after stop');
});

test('producer counters: supervised cron children identify themselves and arm a lazy heartbeat', async () => {
    const w = writer();
    const counters = createHealthCounters({ collection: w.collection, now: () => T0, env: { CRON_SUPERVISOR: 'true' }, intervalMs: 60_000 });
    counters.dropped();
    assert.equal(counters.producer(), 'cron');
    await counters.stop();
    assert.deepEqual(w.writes.map(x => [x.id, x.update.$inc]), [['producer:cron', { queued: 0, dropped: 1 }]]);
});

test('queue counters: engine ACKs and dead events persisted once per pass with results', async () => {
    const w = writer();
    const counters = createHealthCounters({ collection: w.collection, now: () => T0, env: {} });
    await counters.settled('runtime', { rejected: 0, exhausted: 0 });
    assert.equal(w.writes.length, 0, 'an idle pass writes nothing');

    counters.ack('runtime', 98, 2);
    counters.ack('runtime', 1, -1);
    counters.ack('product', 3, 0);
    await counters.settled('runtime', { rejected: 1, exhausted: 2 });
    assert.deepEqual(w.writes[0].update.$inc, { accepted: 99, deduplicated: 2, rejected: 1, exhausted: 2 });
    assert.equal(w.writes[0].id, 'queue:runtime');

    w.fail.next = 1;
    await counters.settled('product');
    assert.deepEqual(counters.unsaved().queues.product, { accepted: 3, deduplicated: 0, rejected: 0, exhausted: 0 });
    await counters.settled('product', { exhausted: 1 });
    assert.deepEqual(w.writes[1], { id: 'queue:product', update: {
        $inc: { accepted: 3, deduplicated: 0, rejected: 0, exhausted: 1 }, $max: { updated_at: new Date(T0) }, $setOnInsert: { since: new Date(T0) },
    } });
});

test('shutdown retries unsaved ACKs even when there is no more product traffic', async () => {
    const w = writer();
    const counters = createHealthCounters({collection: w.collection, now: () => T0, env: {}});
    counters.ack('product', 2, 1);
    w.fail.next = 1;
    await counters.settled('product');
    await counters.stop();
    assert.equal(w.docs.get('queue:product')!.accepted, 2);
    assert.equal(w.docs.get('queue:product')!.deduplicated, 1);
});

// --- report ----------------------------------------------------------------

type Doc = Record<string, any>;
function matches(doc: Doc, filter: Doc): boolean {
    return Object.entries(filter).every(([k, cond]) => {
        const v = doc[k];
        if (cond && typeof cond === 'object' && !(cond instanceof Date)) {
            return Object.entries(cond).every(([op, arg]) => {
                if (op === '$in') return (arg as unknown[]).includes(v);
                if (op === '$exists') return (v !== undefined) === arg;
                if (op === '$lt') return v !== undefined && +v < +(arg as Date);
                if (op === '$lte') return v !== undefined && +v <= +(arg as Date);
                if (op === '$gt') return v !== undefined && +v > +(arg as Date);
                throw new Error(`fake: unsupported ${op}`);
            });
        }
        return cond instanceof Date ? +v === +cond : v === cond;
    });
}
function fakeDb(data: Record<string, Doc[]>) {
    const reads: Array<{ name: string; maxTimeMS: number; limit?: number }> = [];
    const db: HealthDb = {
        collection(name) {
            const rows = () => data[name] ?? [];
            const pick = (d: Doc, projection: Doc) => Object.fromEntries(Object.entries(d).filter(([k]) => projection[k] === 1 || (k === '_id' && projection._id !== 0)));
            return {
                find(filter, options) {
                    reads.push({ name, maxTimeMS: options.maxTimeMS });
                    return { toArray: async () => rows().filter(d => matches(d, filter)).map(d => pick(d, options.projection)) };
                },
                async findOne(filter, options) {
                    reads.push({ name, maxTimeMS: options.maxTimeMS });
                    const [k] = Object.keys(options.sort);
                    const found = rows().filter(d => matches(d, filter)).sort((a, b) => +a[k] - +b[k])[0];
                    return found ? pick(found, options.projection) : null;
                },
                async countDocuments(filter, options) {
                    reads.push({ name, maxTimeMS: options.maxTimeMS, limit: options.limit });
                    return Math.min(options.limit, rows().filter(d => matches(d, filter)).length);
                },
            };
        },
    };
    return { db, reads };
}

const SHAPE_KEYS = {
    producer: ['name', 'last_seen_at', 'last_event_at', 'queued', 'dropped'],
    queue: ['name', 'pending', 'dead', 'oldest_due_seconds', 'accepted', 'deduplicated', 'rejected', 'exhausted'],
    commercial: ['source', 'cutoff_at', 'last_scan_at', 'accepted', 'deduplicated', 'rejected', 'failures', 'halted', 'lag_seconds'],
};

test('health report: every field present and honest when nothing was ever recorded', async () => {
    const { db, reads } = fakeDb({});
    const h = await growthHealth({ db, now: () => T0 });
    assert.deepEqual(h, {
        as_of: '2026-12-13T12:00:00.000Z',
        producers: ['api', 'bot', 'cron'].map(name => ({ name, last_seen_at: null, last_event_at: null, queued: 0, dropped: 0 })),
        queues: ['runtime', 'product'].map(name => ({ name, pending: 0, dead: 0, oldest_due_seconds: null, accepted: 0, deduplicated: 0, rejected: 0, exhausted: 0 })),
        commercial: [],
    } satisfies GrowthHealth);
    assert.equal(reads.length, 8, 'bounded number of reads');
    assert.ok(reads.every(r => r.maxTimeMS > 0 && r.maxTimeMS <= 2_000));
    assert.ok(reads.filter(r => r.limit !== undefined).every(r => r.limit === HEALTH_COUNT_CAP));
});

test('health report: measured counters, live queue state, commercial lag; no refs or IDs', async () => {
    const ref = 'f'.repeat(64);
    const row = (over: Doc) => ({ _id: Math.random().toString(16).slice(2), body: `{"creator_ref":"${ref}"}`, creator_ref: ref, attempts: 1,
        lease: null, expires_at: new Date(T0 + 86_400_000), ...over });
    const { db } = fakeDb({
        [GROWTH_HEALTH_COLLECTION]: [
            { _id: 'producer:api', queued: 12, dropped: 1, last_seen_at: new Date(T0 - 30_000), last_event_at: new Date(T0 - 45_000), since: new Date(T0 - 1e9) },
            { _id: 'producer:cron', queued: 3, dropped: 0, last_seen_at: new Date(T0 - 400_000) },
            { _id: 'queue:runtime', accepted: 40, deduplicated: 2, rejected: 1, exhausted: 0 },
            { _id: 'unrelated', queued: 999 },
        ],
        [QUEUE_COLLECTIONS.runtime]: [
            row({ next_at: new Date(T0 - 125_500) }),                         // due for 125 s
            row({ next_at: new Date(T0 - 10_000) }),
            row({ next_at: new Date(T0 + 60_000), lease: 'x'.repeat(32) }),   // leased
            row({ next_at: new Date(T0 + 600_000) }),                         // backoff
            row({ next_at: new Date(T0 - 999_000), expires_at: new Date(T0 - 1) }), // expired, awaiting TTL
            row({ next_at: NEVER, dead: 'rejected' }),
            row({ next_at: NEVER, dead: 'attempts' }),
        ],
        [COMMERCIAL_STATE]: [
            { _id: 'polar', cutoff_at: new Date(T0 - 86_400_000), cursor: 'a'.repeat(24), trail: 'a'.repeat(24),
                totals: { accepted: 5, deduplicated: 1, rejected: 0, skip_unowned: 4 }, failures: 0, halted: false,
                last_scan_at: new Date(T0 - 5_000), scanned_through: new Date(T0 - 65_000), last_error: 'http_503' },
            { _id: 'usage', cutoff_at: new Date(T0 - 86_400_000), totals: {}, failures: 3, halted: true },
        ],
    });
    const h = await growthHealth({ db, now: () => T0 });
    assert.deepEqual(h.producers[0], { name: 'api', last_seen_at: new Date(T0 - 30_000).toISOString(), last_event_at: new Date(T0 - 45_000).toISOString(), queued: 12, dropped: 1 });
    assert.deepEqual(h.producers[1], { name: 'bot', last_seen_at: null, last_event_at: null, queued: 0, dropped: 0 });
    assert.equal(h.producers[2].last_seen_at, new Date(T0 - 400_000).toISOString());
    assert.deepEqual(h.queues[0], { name: 'runtime', pending: 4, dead: 2, oldest_due_seconds: 125, accepted: 40, deduplicated: 2, rejected: 1, exhausted: 0 });
    assert.deepEqual(h.commercial, [
        { source: 'polar', cutoff_at: new Date(T0 - 86_400_000).toISOString(), last_scan_at: new Date(T0 - 5_000).toISOString(),
            accepted: 5, deduplicated: 1, rejected: 0, failures: 0, halted: false, lag_seconds: 65 },
        { source: 'usage', cutoff_at: new Date(T0 - 86_400_000).toISOString(), last_scan_at: null,
            accepted: 0, deduplicated: 0, rejected: 0, failures: 3, halted: true, lag_seconds: null },
    ]);
    for (const p of h.producers) assert.deepEqual(Object.keys(p), SHAPE_KEYS.producer);
    for (const q of h.queues) assert.deepEqual(Object.keys(q), SHAPE_KEYS.queue);
    for (const c of h.commercial) assert.deepEqual(Object.keys(c), SHAPE_KEYS.commercial);
    const text = JSON.stringify(h);
    for (const secret of [ref, 'x'.repeat(32), 'a'.repeat(24), 'http_503', 'unrelated', 'skip_unowned']) assert.ok(!text.includes(secret), secret);
});

test('health report: database failures reject; the commercial collection name matches the store', async () => {
    const db: HealthDb = { collection: () => ({
        find: () => ({ toArray: async () => { throw new Error('operation exceeded time limit'); } }),
        findOne: async () => null,
        countDocuments: async () => 0,
    }) };
    await assert.rejects(growthHealth({ db, now: () => T0 }));
    assert.equal(COMMERCIAL_STATE, COMMERCIAL_STATE_COLLECTION);
});
