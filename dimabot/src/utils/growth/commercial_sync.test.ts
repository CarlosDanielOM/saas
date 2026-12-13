// Sync checks against small in-memory stand-ins for the journal/receipt sources,
// the state collection, the owner directory and the growth engine.
import assert from 'node:assert/strict';
import { test } from 'node:test';
import { PRODUCT_IDS } from '../referral.js';
import { createCommercialIds } from './commercial_events.js';
import {
    ownerKeyId, projectPolarRow, projectUsageReceipt, type Owner, type OwnerKey, type PolarJournalRow, type UsageReceiptRow,
} from './commercial_projection.js';
import {
    createCommercialDelivery, createCommercialSync, cutoffFor, idAt, type CommercialSource, type CommercialStateStore,
    type DeliveryOutcome, type DeliveryStatus, type LaneState, type OwnerDirectory, type SourceName, type Totals,
} from './commercial_sync.js';

const ids = createCommercialIds('k'.repeat(32));
const T0 = Date.parse('2026-12-13T12:00:00Z');
const S0 = T0 / 1000;
const CUSTOMER = 'cus_1';
const OWNER = '64b7f0c2a1b2c3d4e5f60718';
const CHANNEL = '533538623';
const oid = (seconds: number, n: number) => Math.floor(seconds).toString(16).padStart(8, '0') + n.toString(16).padStart(16, '0');

// --- stand-ins -------------------------------------------------------------

function memorySource<R extends { id: string }>(name: SourceName, project: (row: R, cutoff: Date) => ReturnType<typeof projectUsageReceipt>) {
    const rows: R[] = [];
    const inRange = (after: string, before: string) => rows.filter(r => r.id > after && r.id < before).sort((a, b) => (a.id < b.id ? -1 : 1));
    const source: CommercialSource<R> = {
        name,
        read: async (after, before, limit) => inRange(after, before).slice(0, limit),
        ids: async (after, before, limit) => inRange(after, before).slice(0, limit).map(r => r.id),
        byIds: async (list) => rows.filter(r => list.includes(r.id)),
        count: async (after, before, cap) => Math.min(cap, inRange(after, before).length),
        project,
    };
    return { source, rows };
}

function memoryStore() {
    const docs = new Map<SourceName, LaneState & { totals: Totals; status?: DeliveryStatus }>();
    const races = { next: 0 };
    const store: CommercialStateStore = {
        async open(source, cutoff) {
            if (!docs.has(source)) docs.set(source, { cursor: cutoff.id, trail: cutoff.id, cutoffAt: cutoff.at, totals: {} });
            const d = docs.get(source)!;
            return { cursor: d.cursor, trail: d.trail, cutoffAt: d.cutoffAt };
        },
        async advance(source, lane, from, to, totals) {
            const d = docs.get(source)!;
            if (races.next > 0) { races.next--; return false; }
            if (d[lane] !== from) return false;
            d[lane] = to;
            for (const [k, v] of Object.entries(totals)) d.totals[k] = (d.totals[k] ?? 0) + v;
            return true;
        },
        async note(source, totals, status) {
            const d = docs.get(source);
            if (!d) return;
            for (const [k, v] of Object.entries(totals)) d.totals[k] = (d.totals[k] ?? 0) + v;
            if (status) d.status = status;
        },
    };
    return { store, docs, races };
}

function memoryDirectory(owners: Record<string, Owner | null>, vetoedOwners: string[] = []): OwnerDirectory {
    return {
        async resolve(keys: readonly OwnerKey[]) {
            return new Map(keys.map((k): [string, Owner | null] => [ownerKeyId(k), owners[k.kind === 'channel' ? k.channelID : k.customerId] ?? null]));
        },
        async vetoed(refs) {
            const blocked = new Set(vetoedOwners.map(o => ids.creatorRef(o)));
            return new Set(refs.filter(r => blocked.has(r)));
        },
    };
}

/** The engine: atomic batches, deduplication by event_id, 409 on changed content or a poisoned event. */
function memoryEngine() {
    const stored = new Map<string, string>();
    const calls: Array<Record<string, unknown>[]> = [];
    const script: DeliveryOutcome[] = [];
    let poison: (e: Record<string, unknown>) => boolean = () => false;
    const deliver = async (bodies: readonly string[]): Promise<DeliveryOutcome> => {
        const events = bodies.map(b => JSON.parse(b) as Record<string, unknown>);
        calls.push(events);
        const scripted = script.shift();
        if (scripted) return scripted;
        if (events.some(e => poison(e) || (stored.has(String(e.event_id)) && stored.get(String(e.event_id)) !== JSON.stringify(e)))) {
            return { kind: 'rejected', status: 409 };
        }
        let accepted = 0, deduplicated = 0;
        for (const e of events) {
            if (stored.has(String(e.event_id))) deduplicated++;
            else { stored.set(String(e.event_id), JSON.stringify(e)); accepted++; }
        }
        return { kind: 'ok', accepted, deduplicated };
    };
    return { deliver, stored, calls, script, setPoison: (p: typeof poison) => { poison = p; } };
}

const receipt = (id: string, over: Partial<UsageReceiptRow> = {}): UsageReceiptRow => ({
    id, channelID: CHANNEL, customerId: CUSTOMER, entryId: `aiu_${id}`, occurredAt: new Date(parseInt(id.slice(0, 8), 16) * 1000),
    entryKind: 'usage', category: 'tts', operation: 'synthesize', source: 'tts_queue', adjustmentType: null, provider: 'fish',
    model: null, credits: 100, costUsd: 0.002, ...over,
});

function setup(options: { owners?: Record<string, Owner | null>; vetoed?: string[]; readLimit?: number } = {}) {
    const clock = { now: T0 };
    const usage = memorySource<UsageReceiptRow>('usage', projectUsageReceipt);
    const polar = memorySource<PolarJournalRow>('polar', projectPolarRow);
    const state = memoryStore();
    const engine = memoryEngine();
    const directory = memoryDirectory(options.owners ?? { [CHANNEL]: { id: OWNER, plan: 'premium' }, [CUSTOMER]: { id: OWNER, plan: 'premium' } },
        options.vetoed);
    const warnings: string[] = [];
    const make = (startedAt = T0) => createCommercialSync(
        { sources: [polar.source, usage.source], directory, store: state.store, deliver: engine.deliver, ids },
        { startedAt, now: () => clock.now, readLimit: options.readLimit, warn: m => warnings.push(m) },
    );
    return { clock, usage, polar, state, engine, warnings, sync: make(), make };
}

// --- checks ----------------------------------------------------------------

test('first start sets a durable cutoff; nothing stored or happening before it is sent', async () => {
    const t = setup();
    t.usage.rows.push(
        receipt(oid(S0 - 30, 1)),                                                    // stored before the start
        receipt(oid(S0 + 5, 1), { occurredAt: new Date(T0 - 86_400_000) }),          // backfilled history, stored after
        receipt(oid(S0 + 5, 2)),
    );
    await t.sync.pass();
    assert.equal(t.engine.calls.length, 0, 'inside the settlement lag nothing is read');
    t.clock.now = T0 + 70_000;
    const r = await t.sync.pass();
    assert.equal(r.sent, 1);
    assert.equal(t.engine.calls.length, 1);
    const [event] = t.engine.calls[0];
    assert.equal(event.type, 'usage');
    assert.equal(event.feature, 'tts');
    assert.equal(event.credits, 100);
    assert.equal(event.cost_nanos, 2_000_000);
    assert.equal(event.plan, 'premium');
    assert.equal(event.creator_ref, ids.creatorRef(OWNER));
    const doc = t.state.docs.get('usage')!;
    assert.equal(doc.cursor, oid(S0 + 5, 2));
    assert.equal(doc.cutoffAt.getTime(), T0);
    assert.equal(doc.totals.skip_pre_cutoff, 1);
    assert.equal(doc.totals.accepted, 1);
    // A later process keeps the first cutoff.
    t.clock.now = T0 + 1_000_000;
    await t.make(T0 + 900_000).pass();
    assert.equal(t.state.docs.get('usage')!.cutoffAt.getTime(), T0);
    assert.equal(t.engine.calls.length, 1);
});

test('the cursor moves only after a positive ACK; outages and halts keep it', async () => {
    const t = setup();
    t.usage.rows.push(receipt(oid(S0 + 1, 1)), receipt(oid(S0 + 2, 1)));
    t.clock.now = T0 + 70_000;
    t.engine.script.push({ kind: 'retry', code: 'http_503' });
    let r = await t.sync.pass();
    assert.equal(r.failed, true);
    assert.equal(r.error, 'http_503');
    assert.equal(t.state.docs.get('usage')!.cursor, cutoffFor(T0).id);
    assert.equal(t.state.docs.get('usage')!.status?.failures, 1);
    assert.equal(t.sync.consecutiveFailures(), 1);

    t.engine.script.push({ kind: 'halt', code: 'unauthorized' });
    r = await t.sync.pass();
    assert.equal(r.halted, true);
    assert.equal(t.state.docs.get('usage')!.cursor, cutoffFor(T0).id);
    assert.equal(t.state.docs.get('usage')!.status?.halted, true);

    r = await t.sync.pass();
    assert.equal(r.failed, false);
    assert.equal(r.sent, 2);
    assert.equal(t.state.docs.get('usage')!.cursor, oid(S0 + 2, 1));
    assert.deepEqual(t.state.docs.get('usage')!.status, { failures: 0, lastError: null, halted: false });
    assert.equal(t.sync.consecutiveFailures(), 0);
});

test('a refused event is isolated; its batch neighbours are delivered and the cursor passes it', async () => {
    const t = setup();
    for (let n = 1; n <= 7; n++) t.usage.rows.push(receipt(oid(S0 + 1, n), { credits: n === 4 ? 13 : 100 }));
    t.engine.setPoison(e => e.credits === 13);
    t.clock.now = T0 + 70_000;
    const r = await t.sync.pass();
    assert.equal(r.sent, 6);
    assert.equal(r.rejected, 1);
    assert.equal(r.failed, false);
    assert.ok(r.requests <= 7, `requests ${r.requests}`);
    assert.equal(t.state.docs.get('usage')!.cursor, oid(S0 + 1, 7));
    assert.equal(t.state.docs.get('usage')!.totals.rejected, 1);
    assert.deepEqual(t.warnings, ['growth commercial event refused']);
});

test('vetoed and unowned creators are skipped without blocking the cursor', async () => {
    const t = setup({ owners: { [CHANNEL]: { id: OWNER, plan: 'free' }, '111': null, '222': { id: '64b7f0c2a1b2c3d4e5f60799', plan: 'pro' } },
        vetoed: ['64b7f0c2a1b2c3d4e5f60799'] });
    t.usage.rows.push(receipt(oid(S0 + 1, 1), { channelID: '111' }), receipt(oid(S0 + 1, 2), { channelID: '222' }), receipt(oid(S0 + 1, 3)));
    t.clock.now = T0 + 70_000;
    const r = await t.sync.pass();
    assert.equal(r.sent, 1);
    assert.equal(r.skipped, 2);
    const doc = t.state.docs.get('usage')!;
    assert.equal(doc.cursor, oid(S0 + 1, 3));
    assert.equal(doc.totals.skip_unowned, 1);
    assert.equal(doc.totals.skip_vetoed, 1);
    assert.equal(t.engine.calls.flat().length, 1);
});

test('the trailing lane catches a late commit once; a restart resends only the overlap, deduplicated', async () => {
    const t = setup();
    t.usage.rows.push(receipt(oid(S0 + 10, 1)), receipt(oid(S0 + 20, 1)), receipt(oid(S0 + 30, 1)));
    t.clock.now = T0 + 100_000;
    await t.sync.pass();
    assert.equal(t.engine.stored.size, 3);
    // Committed late with an id behind the cursor: the main lane never sees it.
    t.usage.rows.push(receipt(oid(S0 + 15, 9)));
    t.clock.now = T0 + 110_000;
    await t.sync.pass();
    assert.equal(t.engine.stored.size, 3);

    // A restart forgets which rows were resolved: the overlap is sent again and deduplicated.
    const restarted = t.make();
    t.clock.now = T0 + 30_000 + 60_000 + 300_000 + 5_000;
    const r = await restarted.pass();
    assert.equal(t.engine.stored.size, 4, 'the late row arrives exactly once');
    assert.equal(r.sent, 1);
    assert.equal(r.deduplicated, 2, 'rows between the trail and the cursor, not the cursor row itself');
    const doc = t.state.docs.get('usage')!;
    assert.equal(doc.trail, doc.cursor);
    // Nothing is sent twice by the same process once the trail passed it.
    const before = t.engine.calls.length;
    t.clock.now += 600_000;
    await restarted.pass();
    assert.equal(t.engine.calls.length, before);
});

test('in one process, rows already resolved are not resent by the trailing lane', async () => {
    const t = setup();
    t.usage.rows.push(receipt(oid(S0 + 10, 1)), receipt(oid(S0 + 20, 1)));
    t.clock.now = T0 + 100_000;
    await t.sync.pass();
    t.usage.rows.push(receipt(oid(S0 + 15, 2)));
    t.clock.now = T0 + 20_000 + 60_000 + 300_000 + 1_000;
    const r = await t.sync.pass();
    assert.equal(r.sent, 1);
    assert.equal(r.deduplicated, 0);
    assert.equal(t.engine.calls.length, 2);
    assert.equal(t.sync.seenSize(), 0, 'resolved rows are forgotten once the trail passes them');
});

test('a lost cursor race fails the pass and reloads state; batches respect the size limit', async () => {
    const t = setup({ readLimit: 300 });
    for (let n = 1; n <= 250; n++) t.usage.rows.push(receipt(oid(S0 + 1, n)));
    t.clock.now = T0 + 70_000;
    t.state.races.next = 1;
    let r = await t.sync.pass();
    assert.equal(r.failed, true);
    assert.equal(r.error, 'cursor_race');
    assert.equal(t.sync.consecutiveFailures(), 0, 'a race is not an outage');
    assert.deepEqual(t.engine.calls.map(c => c.length), [100, 100, 50]);
    r = await t.sync.pass();
    assert.equal(r.deduplicated, 250, 'stable event IDs: the resend is deduplicated');
    assert.equal(t.state.docs.get('usage')!.cursor, oid(S0 + 1, 250));
});

test('a full read asks for another pass at once', async () => {
    const t = setup({ readLimit: 2 });
    for (let n = 1; n <= 3; n++) t.usage.rows.push(receipt(oid(S0 + 1, n)));
    t.clock.now = T0 + 70_000;
    assert.equal((await t.sync.pass()).more, true);
    assert.equal((await t.sync.pass()).more, false);
    assert.equal(t.engine.stored.size, 3);
    assert.deepEqual(await t.sync.backlog(), { polar: 0, usage: 0 });
});

test('Polar journal rows reach the engine with the product plan and owner checks', async () => {
    const t = setup();
    const row = (n: number, payload: Record<string, unknown>): PolarJournalRow => ({
        id: oid(S0 + 2, n), type: 'billing.order.paid', eventKey: `polar-webhook:wh_${n}:billing.order.paid`, occurredAt: new Date(T0 + 2_000),
        ownerUserId: OWNER, subject: { provider: 'polar', kind: 'customer', id: CUSTOMER },
        payload: { customerId: CUSTOMER, orderId: `ord_${n}`, status: 'paid', paid: true, productId: PRODUCT_IDS.PRO,
            subscriptionId: 'sub_1', cadence: 'monthly', currency: 'usd', ...payload },
    });
    t.polar.rows.push(row(1, { totalAmount: 0 }), row(2, { totalAmount: 1_900 }), { id: oid(S0 + 2, 3), type: 'billing.customer.state.changed' });
    t.clock.now = T0 + 70_000;
    const r = await t.sync.pass();
    assert.equal(r.sent, 1);
    const [event] = t.engine.calls[0];
    assert.equal(event.type, 'subscription_paid');
    assert.equal(event.plan, 'pro');
    assert.equal(event.amount_cents, 1_900);
    assert.equal(event.subscription_ref, ids.subscriptionRef('sub_1'));
    assert.equal(t.state.docs.get('polar')!.cursor, oid(S0 + 2, 3));
    assert.equal(t.state.docs.get('polar')!.totals.skip_zero_amount, 1);
    assert.equal(t.state.docs.get('polar')!.totals.skip_ignored, 1);
});

test('HTTP delivery: endpoint, auth, positive ACK and status classes', async () => {
    const seen: Array<{ url: string; init: RequestInit }> = [];
    let respond: () => Response = () => new Response(JSON.stringify({ accepted: 1, deduplicated: 1 }), { status: 200 });
    const deliver = createCommercialDelivery({
        url: 'http://dima-growth:3212', businessKey: 'b'.repeat(40),
        fetch: (async (url: string | URL | Request, init?: RequestInit) => { seen.push({ url: String(url), init: init ?? {} }); return respond(); }) as typeof fetch,
    });
    assert.deepEqual(await deliver(['{"a":1}', '{"b":2}']), { kind: 'ok', accepted: 1, deduplicated: 1 });
    assert.equal(seen[0].url, 'http://dima-growth:3212/v1/commercial/events');
    assert.equal((seen[0].init.headers as Record<string, string>).authorization, `Bearer ${'b'.repeat(40)}`);
    assert.equal(seen[0].init.redirect, 'manual');
    assert.equal(seen[0].init.body, '{"events":[{"a":1},{"b":2}]}');

    const outcome = async (status: number, body = '') => { respond = () => new Response(body || null, { status }); return deliver(['{}']); };
    assert.deepEqual(await outcome(200, '{"accepted":0,"deduplicated":0}'), { kind: 'retry', code: 'bad_ack' });
    assert.deepEqual(await outcome(200, 'not json'), { kind: 'retry', code: 'bad_ack' });
    for (const status of [400, 409, 413]) assert.deepEqual(await outcome(status), { kind: 'rejected', status });
    for (const status of [408, 429, 500, 503]) assert.deepEqual(await outcome(status), { kind: 'retry', code: `http_${status}` });
    assert.deepEqual(await outcome(401), { kind: 'halt', code: 'unauthorized' });
    assert.deepEqual(await outcome(404), { kind: 'halt', code: 'http_404' });
    assert.deepEqual(await outcome(302), { kind: 'halt', code: 'http_302' });
    respond = () => { throw new TypeError('fetch failed'); };
    assert.deepEqual(await deliver(['{}']), { kind: 'retry', code: 'network' });
    assert.deepEqual(await deliver([]), { kind: 'ok', accepted: 0, deduplicated: 0 });

    assert.throws(() => createCommercialDelivery({ url: 'http://dima-growth:3212', businessKey: 'short' }), TypeError);
    assert.throws(() => createCommercialDelivery({ url: 'http://user:pw@dima-growth:3212', businessKey: 'b'.repeat(40) }), TypeError);
    assert.equal(idAt(T0), oid(S0, 0));
});

test('health scan marks: newest complete scan and resolved-through time, throttled, never for a failed source', async () => {
    const t = setup();
    const marks: Array<{ source: SourceName; at: number; through: number }> = [];
    t.state.store.scanned = async (source, at, through) => { marks.push({ source, at: +at, through: +through }); };
    await t.sync.pass();
    // Nothing older than the settlement lag exists yet: resolved through now - lag.
    assert.deepEqual(marks.map(m => [m.source, m.at - m.through]), [['polar', 60_000], ['usage', 60_000]]);

    t.usage.rows.push(receipt(oid(S0 + 1, 1)), receipt(oid(S0 + 2, 1)));
    t.clock.now = T0 + 70_000;
    marks.length = 0;
    assert.equal((await t.sync.pass()).failed, false);
    assert.deepEqual(marks.map(m => [m.source, m.at, m.through]), [['polar', T0 + 70_000, T0 + 10_000], ['usage', T0 + 70_000, T0 + 10_000]]);

    t.clock.now = T0 + 80_000;
    marks.length = 0;
    await t.sync.pass();
    assert.equal(marks.length, 0, 'at most one mark per source every 30 s');

    t.usage.rows.push(receipt(oid(S0 + 30, 1)));
    t.clock.now = T0 + 120_000;
    t.engine.script.push({ kind: 'retry', code: 'http_503' });
    const r = await t.sync.pass();
    assert.equal(r.failed, true);
    assert.deepEqual(marks.map(m => m.source), ['polar'], 'the source that completed is marked, the failed one is not');

    // A mark that cannot be written never fails the pass.
    t.clock.now = T0 + 200_000;
    t.state.store.scanned = async () => { throw new Error('down'); };
    assert.equal((await t.sync.pass()).failed, false);
    assert.ok(t.warnings.includes('growth commercial scan mark failed'));
});
