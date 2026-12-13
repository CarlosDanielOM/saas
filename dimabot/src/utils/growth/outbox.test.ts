// Outbox checks. By default they run against a small in-memory stand-in for the
// few collection calls the outbox makes. To run the same checks against a real,
// disposable MongoDB as well, use the saas-ops growth fixture with --dependency mongo.
// Each check creates its own isolated collection.
import assert from 'node:assert/strict';
import { randomBytes } from 'node:crypto';
import { after, test } from 'node:test';
import { createGrowthIds, GrowthValidationError, serializeEvent, type GrowthEvent } from './events.js';
import {
    createFetchDelivery, deliverGrowthOutbox, enqueueGrowthEvent, ensureGrowthOutboxIndexes, scrubGrowthOutboxCreator,
    type DeliveryOutcome, type GrowthOutbox, type GrowthOutboxDoc, type PassOptions,
} from './outbox.js';

const ids = createGrowthIds('h'.repeat(32));
const REF = (n: number) => n.toString(16).padStart(64, '0');
const AT = '2026-12-13T10:00:00Z';
let seq = 0;
const eid = () => ids.eventId({ type: 'module_used', receipt: `r${++seq}` });

const used = (over: Record<string, unknown> = {}) => ({
    type: 'module_used', event_id: eid(), occurred_at: AT, platform: 'twitch', channel_ref: REF(1),
    scope: 'authorized', module: 'commands', ...over,
}) as GrowthEvent;
const visit = (anon: string) => ({ type: 'visit', event_id: eid(), occurred_at: AT, anon_ref: anon, source: 'direct' }) as GrowthEvent;
const signup = (creator: string, anon: string) => ({ type: 'signup', event_id: eid(), occurred_at: AT, creator_ref: creator, anon_ref: anon }) as GrowthEvent;

// --- in-memory stand-in: only the filters and updates the outbox uses -------

type Doc = Record<string, unknown>;
const same = (a: unknown, b: unknown) => (a instanceof Date || b instanceof Date ? +(a as Date) === +(b as Date) : (a ?? null) === (b ?? null));
function matches(doc: Doc, filter: Doc): boolean {
    return Object.entries(filter).every(([k, cond]) => {
        if (k === '$or') return (cond as Doc[]).some((f) => matches(doc, f));
        const v = doc[k];
        if (cond && typeof cond === 'object' && !(cond instanceof Date)) {
            return Object.entries(cond).every(([op, arg]) => {
                if (op === '$exists') return (v !== undefined) === arg;
                if (op === '$lte') return v !== undefined && +(v as Date) <= +(arg as Date);
                if (op === '$gt') return v !== undefined && +(v as Date) > +(arg as Date);
                if (op === '$in') return (arg as unknown[]).some((a) => same(a, v));
                throw new Error(`fake: unsupported ${op}`);
            });
        }
        return same(v, cond);
    });
}
function apply(doc: Doc, update: Doc) {
    for (const [op, fields] of Object.entries(update)) {
        for (const [k, v] of Object.entries(fields as Doc)) {
            if (op === '$set') doc[k] = v;
            else if (op === '$inc') doc[k] = ((doc[k] as number) ?? 0) + (v as number);
            else if (op !== '$setOnInsert') throw new Error(`fake: unsupported ${op}`);
        }
    }
}
function fakeOutbox(): GrowthOutbox {
    const rows = new Map<string, Doc>();
    const all = (f: Doc) => [...rows.values()].filter((d) => matches(d, f));
    const project = (d: Doc, p?: Doc) => (p ? Object.fromEntries(Object.entries(d).filter(([k]) => k === '_id' || p[k])) : structuredClone(d));
    return {
        async createIndexes() { return []; },
        async updateOne(filter: Doc, update: Doc, opts?: { upsert?: boolean }) {
            const hit = all(filter)[0];
            if (hit) { apply(hit, update); return { upsertedCount: 0, matchedCount: 1 }; }
            if (!opts?.upsert) return { upsertedCount: 0, matchedCount: 0 };
            if (rows.has(filter._id as string)) throw Object.assign(new Error('E11000'), { code: 11000 });
            rows.set(filter._id as string, structuredClone({ ...filter, ...(update.$setOnInsert as Doc) }));
            return { upsertedCount: 1, matchedCount: 0 };
        },
        async updateMany(filter: Doc, update: Doc) {
            const hits = all(filter);
            hits.forEach((d) => apply(d, update));
            return { matchedCount: hits.length, modifiedCount: hits.length };
        },
        async deleteMany(filter: Doc) {
            const hits = all(filter);
            hits.forEach((d) => rows.delete(d._id as string));
            return { deletedCount: hits.length };
        },
        async findOne(filter: Doc, opts?: { projection?: Doc }) {
            const hit = all(filter)[0];
            return hit ? project(hit, opts?.projection) : null;
        },
        find(filter: Doc, opts: { sort?: Doc; limit?: number; projection?: Doc } = {}) {
            let list = all(filter);
            if (opts.sort?.next_at) list = list.sort((a, b) => +(a.next_at as Date) - +(b.next_at as Date));
            if (opts.limit) list = list.slice(0, opts.limit);
            return { toArray: async () => list.map((d) => project(d, opts.projection)) };
        },
    } as unknown as GrowthOutbox;
}

// --- backends -----------------------------------------------------------

const backends: Array<{ name: string; make: () => Promise<{ outbox: GrowthOutbox; drop: () => Promise<void> }> }> = [
    { name: 'fake', make: async () => ({ outbox: fakeOutbox(), drop: async () => {} }) },
];
const MONGO_URI = process.env.GROWTH_OUTBOX_TEST_MONGO_URI;
if (MONGO_URI) {
    const { MongoClient } = await import('mongodb');
    const client = new MongoClient(MONGO_URI, { serverSelectionTimeoutMS: 5_000 });
    const db = client.db();
    if (MONGO_URI !== 'mongodb://mongo:27017/growth_outbox_test' || process.env.SAAS_TARGET !== 'growth') throw new Error('GROWTH_OUTBOX_TEST_MONGO_URI requires disposable growth verification');
    after(() => client.close());
    backends.push({
        name: 'mongo',
        make: async () => {
            const outbox = db.collection<GrowthOutboxDoc>(`growth_outbox_${randomBytes(6).toString('hex')}`);
            await ensureGrowthOutboxIndexes(outbox);
            return { outbox, drop: async () => { await outbox.drop().catch(() => {}); } };
        },
    });
}

/** Clock and pass helpers shared by every check. */
function harness(outbox: GrowthOutbox) {
    const t = { now: Date.now() };
    const now = () => t.now;
    const sent: string[][] = [];
    const rows = async () => (await outbox.find({}).toArray()) as GrowthOutboxDoc[];
    const enqueue = (e: GrowthEvent) => enqueueGrowthEvent(outbox, e, { now });
    const pass = (deliver: (bodies: readonly string[]) => DeliveryOutcome | Promise<DeliveryOutcome>, o: PassOptions = {}) =>
        deliverGrowthOutbox(outbox, async (b) => { sent.push([...b]); return deliver(b); },
            { backoffBaseMs: 1_000, now, ...o });
    return { t, now, sent, rows, enqueue, pass };
}
const idsIn = (bodies: readonly string[]) => bodies.map((b) => JSON.parse(b).event_id as string);

for (const backend of backends) {
    const check = (name: string, fn: (outbox: GrowthOutbox) => Promise<void>) => test(`${backend.name}: ${name}`, async () => {
        const { outbox, drop } = await backend.make();
        try { await fn(outbox); } finally { await drop(); }
    });

    check('enqueue snapshots the serialized event only and is idempotent per event_id', async (outbox) => {
        const h = harness(outbox);
        const event = used({ creator_ref: REF(9), count: 3 }) as GrowthEvent & { count: number };
        const expected = JSON.stringify(serializeEvent(event));
        const pending = h.enqueue(event);
        event.count = 999; // a change after the call must not reach the outbox
        assert.equal(await pending, 'queued');
        const [row] = await h.rows();
        assert.equal(row.body, expected);
        assert.equal(row._id, event.event_id);
        assert.equal(row.creator_ref, REF(9));
        assert.equal(row.attempts, 0);
        assert.equal(row.lease, null);
        assert.deepEqual(Object.keys(row).sort(), ['_id', 'attempts', 'body', 'creator_ref', 'expires_at', 'lease', 'next_at']);

        assert.equal(await h.enqueue({ ...event, count: 3 } as GrowthEvent), 'duplicate');
        assert.equal(await h.enqueue({ ...event, count: 4 } as GrowthEvent), 'conflict');
        assert.equal((await h.rows())[0].body, expected, 'the queued content stands');

        await assert.rejects(h.enqueue({ type: 'product_action', creator_ref: REF(9), event_id: event.event_id,
            occurred_at: event.occurred_at, product_action: 'command_saved' }), GrowthValidationError);
        await assert.rejects(h.enqueue(used({ count: 0 })), GrowthValidationError);
        await assert.rejects(h.enqueue({ ...used(), note: 'free text' } as unknown as GrowthEvent), GrowthValidationError);
        assert.equal((await h.rows()).length, 1);
    });

    check('a positive ACK removes the batch; nothing is removed before it', async (outbox) => {
        const h = harness(outbox);
        for (let i = 0; i < 5; i++) await h.enqueue(used());
        let seenDuring = 0;
        const r = await h.pass(async () => { seenDuring = (await h.rows()).length; return 'ok' as const; }, { batchSize: 2 });
        assert.equal(seenDuring, 1, 'the last batch is still stored while it is being sent');
        assert.deepEqual([r.claimed, r.sent, r.requests], [5, 5, 3]);
        assert.deepEqual(h.sent.map((b) => b.length), [2, 2, 1]);
        assert.equal((await h.rows()).length, 0);
    });

    check('a refused event is isolated and parked without blocking its siblings', async (outbox) => {
        const h = harness(outbox);
        const bad = used();
        for (const e of [used(), used(), bad, used(), used()]) await h.enqueue(e);
        const r = await h.pass((b) => (idsIn(b).includes(bad.event_id) ? 'rejected' : 'ok'));
        assert.deepEqual([r.sent, r.rejected], [4, 1]);
        const left = await h.rows();
        assert.deepEqual(left.map((d) => [d._id, d.dead]), [[bad.event_id, 'rejected']]);
        h.t.now += 86_400_000;
        assert.equal((await h.pass(() => 'ok')).claimed, 0, 'dead rows are never claimed again');
    });

    check('transient failures back off, survive a new adapter and end after maxAttempts', async (outbox) => {
        const h = harness(outbox);
        await h.enqueue(used());
        let r = await h.pass(() => 'retry');
        assert.deepEqual([r.retried, r.requests], [1, 1]);
        let [row] = await h.rows();
        assert.equal(row.attempts, 1);
        assert.equal(+row.next_at, h.t.now + 1_000);
        assert.equal((await h.pass(() => 'ok')).claimed, 0, 'not due yet');
        h.t.now += 1_000;
        // A fresh harness stands for a restarted process: all state is in the collection.
        const restarted = harness(outbox);
        restarted.t.now = h.t.now;
        assert.equal((await restarted.pass(() => 'ok')).sent, 1);
        assert.equal((await h.rows()).length, 0);

        await h.enqueue(used());
        for (let i = 0; i < 3; i++) { r = await h.pass(() => { throw new Error('boom'); }, { maxAttempts: 3 }); h.t.now += 60_000; }
        assert.equal(r.exhausted, 1);
        [row] = await h.rows();
        assert.deepEqual([row.dead, row.attempts, row.lease], ['attempts', 3, null]);
    });

    check('one event that keeps failing transiently does not hold back its batch', async (outbox) => {
        const h = harness(outbox);
        const bad = used();
        const good = [used(), used(), used()];
        for (const e of [good[0], bad, good[1], good[2]]) await h.enqueue(e);
        const deliver = (b: readonly string[]): DeliveryOutcome => (idsIn(b).includes(bad.event_id) ? 'retry' : 'ok');
        let r = await h.pass(deliver);
        assert.deepEqual([r.sent, r.retried], [0, 4], 'first failure: the whole batch backs off together');
        h.t.now += 1_000;
        r = await h.pass(deliver);
        assert.equal(r.sent, 3, 'second failure: the batch is split and the healthy events go through');
        assert.deepEqual((await h.rows()).map((d) => d._id), [bad.event_id]);
    });

    check('an engine outage stops the pass instead of hammering it', async (outbox) => {
        const h = harness(outbox);
        for (let i = 0; i < 6; i++) await h.enqueue(used());
        const r = await h.pass(() => 'retry', { batchSize: 2 });
        assert.deepEqual([r.requests, r.claimed, r.retried], [1, 2, 2], 'no further batch after the first failure');
        const rows = await h.rows();
        assert.deepEqual(rows.map((d) => d.attempts).sort(), [0, 0, 0, 0, 1, 1]);
        assert.ok(rows.every((d) => d.lease === null));
    });

    check('a sustained outage costs at most two probes per retry pass', async (outbox) => {
        const h = harness(outbox);
        for (let i = 0; i < 100; i++) await h.enqueue(used());
        for (let pass = 0; pass < 4; pass++) {
            const r = await h.pass(() => 'retry');
            assert.equal(r.retried, 100);
            assert.equal(r.requests, pass === 0 ? 1 : 2);
            h.t.now += 60_000;
        }
        const halted = await h.pass(() => h.sent.length % 2 ? 'halt' : 'retry');
        assert.equal(halted.halted, true);
        assert.equal(halted.deferred, 100);
        assert.ok((await h.rows()).every((d) => d.attempts === 4));
    });

    check('halt keeps every event, gives back the attempt and waits haltDelayMs', async (outbox) => {
        const h = harness(outbox);
        for (let i = 0; i < 3; i++) await h.enqueue(used());
        const r = await h.pass(() => 'halt', { haltDelayMs: 10_000 });
        assert.equal(r.halted, true);
        const rows = await h.rows();
        assert.equal(rows.length, 3);
        for (const d of rows) assert.deepEqual([d.attempts, d.lease, +d.next_at, d.dead], [0, null, h.t.now + 10_000, undefined]);
    });

    check('budget, request cap and batch cap bound a pass', async (outbox) => {
        const h = harness(outbox);
        for (let i = 0; i < 7; i++) await h.enqueue(used());
        assert.deepEqual((await h.pass(() => 'ok', { batchSize: 2, maxBatches: 2 })).sent, 4);
        const r = await h.pass(() => { h.t.now += 5_000; return 'ok'; }, { batchSize: 1, budgetMs: 4_000 });
        assert.deepEqual([r.requests, r.sent], [1, 1]);
        assert.equal((await h.pass(() => 'ok', { batchSize: 1, maxRequests: 1 })).sent, 1);
        assert.equal((await h.rows()).length, 1);
    });

    check('rows of a crashed worker are reclaimed after the lease', async (outbox) => {
        const h = harness(outbox);
        await h.enqueue(used());
        const crashing = new Proxy(outbox, {
            get: (o, k) => (k === 'deleteMany' ? async () => { throw new Error('crash'); } : Reflect.get(o, k).bind?.(o) ?? Reflect.get(o, k)),
        });
        await assert.rejects(deliverGrowthOutbox(crashing, async () => 'ok', { now: h.now, leaseMs: 60_000 }));
        assert.equal((await h.pass(() => 'ok')).claimed, 0, 'still leased');
        h.t.now += 60_000;
        const r = await h.pass(() => 'ok');
        assert.equal(r.sent, 1);
        assert.equal((await h.rows()).length, 0);
    });

    check('a worker that lost its lease cannot change rows another worker owns', async (outbox) => {
        const h = harness(outbox);
        const e = used();
        await h.enqueue(e);
        let inner = { sent: 0 };
        // Worker A stalls past its lease; worker B reclaims, sends and removes; A then reports a failure.
        await h.pass(async () => {
            h.t.now += 200_000;
            inner = await harness(outbox).pass(() => 'ok', { now: h.now });
            await h.enqueue(e); // a producer re-enqueues the same event meanwhile
            return 'retry' as const;
        }, { leaseMs: 120_000 });
        assert.equal(inner.sent, 1);
        const rows = await h.rows();
        assert.deepEqual(rows.map((d) => [d._id, d.attempts, d.lease, d.dead]), [[e.event_id, 0, null, undefined]]);
    });

    check('expired rows are never delivered', async (outbox) => {
        const h = harness(outbox);
        await enqueueGrowthEvent(outbox, used(), { now: h.now, ttlMs: 60_000 });
        h.t.now += 60_000;
        assert.equal((await h.pass(() => 'ok')).claimed, 0);
    });

    check('scrub removes a creator and the visitors its queued rows link', async (outbox) => {
        const h = harness(outbox);
        const [creator, other, visitor, stranger] = [REF(10), REF(11), REF(20), REF(21)];
        for (const e of [signup(creator, visitor), visit(visitor), visit(visitor), used({ creator_ref: creator }),
            visit(stranger), used({ creator_ref: other })]) await h.enqueue(e);
        assert.equal(await scrubGrowthOutboxCreator(outbox, creator), 4);
        const left = await h.rows();
        assert.deepEqual(left.map((d) => d.anon_ref ?? d.creator_ref).sort(), [other, stranger].sort());
        assert.equal(await scrubGrowthOutboxCreator(outbox, creator), 0);
        await assert.rejects(scrubGrowthOutboxCreator(outbox, 'ABC'), TypeError);
    });
}

// --- HTTP delivery ------------------------------------------------------------

const KEY = 'i'.repeat(32);
function fakeFetch(answer: (n: number) => Response | Error) {
    const calls: Array<{ url: string; init: RequestInit }> = [];
    const fetch = (async (url: string, init: RequestInit) => {
        calls.push({ url, init });
        const a = answer(calls.length);
        if (a instanceof Error) throw a;
        return a;
    }) as unknown as typeof globalThis.fetch;
    return { fetch, calls };
}
const json = (v: unknown, status = 200) => new Response(JSON.stringify(v), { status, headers: { 'content-type': 'application/json' } });

test('fetch delivery: private URL and key are required', () => {
    for (const url of ['http://[fc::1]', 'https://growth.example.com', 'http://8.8.8.8:3212', 'http://u:p@dima-growth', 'http://dima-growth/?a=1', 'ftp://dima-growth', 'nope']) {
        assert.throws(() => createFetchDelivery({ url, ingestKey: KEY }), TypeError, url);
    }
    for (const url of ['http://[fd00::1]', 'http://dima-growth:3212', 'http://10.10.0.5:3212/base/', 'http://localhost:1', 'http://[::1]:1', 'http://172.20.0.2', 'http://growth.internal']) {
        assert.doesNotThrow(() => createFetchDelivery({ url, ingestKey: KEY }), url);
    }
    assert.throws(() => createFetchDelivery({ url: 'http://dima-growth', ingestKey: 'short' }), TypeError);
});

test('fetch delivery: request shape and positive ACK', async () => {
    const f = fakeFetch(() => json({ accepted: 1, deduplicated: 1 }));
    const deliver = createFetchDelivery({ url: 'http://10.10.0.5:3212/base/', ingestKey: KEY, fetch: f.fetch });
    const bodies = [JSON.stringify(serializeEvent(used())), JSON.stringify(serializeEvent(used()))];
    assert.equal(await deliver(bodies), 'ok');
    const { url, init } = f.calls[0];
    assert.equal(url, 'http://10.10.0.5:3212/base/v1/events');
    assert.equal(init.method, 'POST');
    assert.equal(init.redirect, 'manual');
    assert.ok(init.signal instanceof AbortSignal);
    assert.deepEqual(init.headers, { authorization: `Bearer ${KEY}`, 'content-type': 'application/json' });
    assert.deepEqual(JSON.parse(String(init.body)), { events: bodies.map((b) => JSON.parse(b)) });
    assert.equal(await deliver([]), 'ok');
    assert.equal(f.calls.length, 1, 'an empty batch sends nothing');
});

test('fetch delivery: outcomes by response', async () => {
    const cases: Array<[Response | Error, DeliveryOutcome]> = [
        [json({ accepted: 1, deduplicated: 0 }), 'ok'],
        [json({ accepted: 0, deduplicated: 1 }), 'ok'],
        [json({ accepted: 0, deduplicated: 0 }), 'retry'],
        [json({ status: 'ok' }), 'retry'],
        [new Response('not json', { status: 200 }), 'retry'],
        [json({ error: 'invalid_request' }, 400), 'rejected'],
        [json({ error: 'conflict' }, 409), 'rejected'],
        [new Response(null, { status: 413 }), 'rejected'],
        [new Response(null, { status: 401 }), 'halt'],
        [new Response(null, { status: 403 }), 'halt'],
        [new Response(null, { status: 404 }), 'halt'],
        [new Response(null, { status: 302, headers: { location: 'https://elsewhere.example' } }), 'halt'],
        [new Response(null, { status: 408 }), 'retry'],
        [new Response(null, { status: 429 }), 'retry'],
        [new Response(null, { status: 503 }), 'retry'],
        [new TypeError('fetch failed'), 'retry'],
        [Object.assign(new Error('timed out'), { name: 'TimeoutError' }), 'retry'],
    ];
    for (const [answer, expected] of cases) {
        const deliver = createFetchDelivery({ url: 'http://dima-growth:3212', ingestKey: KEY, fetch: fakeFetch(() => answer).fetch });
        const label = answer instanceof Error ? answer.name : String(answer.status);
        assert.equal(await deliver(['{}']), expected, label);
    }
});

test('fetch delivery: onAck reports the engine counts of positive ACKs only and cannot affect delivery', async () => {
    const acks: Array<[number, number]> = [];
    const answers = [json({ accepted: 1, deduplicated: 1 }), json({ accepted: 1, deduplicated: 0 }), json({}, 409), new TypeError('down')];
    const f = fakeFetch((n) => answers[n - 1]);
    const deliver = createFetchDelivery({ url: 'http://dima-growth:3212', ingestKey: KEY, fetch: f.fetch, onAck: (a, d) => acks.push([a, d]) });
    const two = [JSON.stringify(serializeEvent(used())), JSON.stringify(serializeEvent(used()))];
    assert.equal(await deliver(two), 'ok');
    assert.equal(await deliver(two), 'retry', 'a short ACK is unproven');
    assert.equal(await deliver(two), 'rejected');
    assert.equal(await deliver(two), 'retry');
    assert.deepEqual(acks, [[1, 1]]);

    const throwing = createFetchDelivery({ url: 'http://dima-growth:3212', ingestKey: KEY,
        fetch: fakeFetch(() => json({ accepted: 0, deduplicated: 2 })).fetch, onAck: () => { throw new Error('counter bug'); } });
    assert.equal(await throwing(two), 'ok');
});
