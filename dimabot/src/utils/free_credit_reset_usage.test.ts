import assert from 'node:assert/strict';
import test from 'node:test';
import { AI_CREDITS_METER_ID } from './billing.js';
import { PRODUCT_IDS } from './referral.js';
import { readFreeResetUsage } from './free_credit_reset_usage.js';

const customerId = 'customer';
const start = new Date('2026-02-28T10:30:00.015Z');
const end = new Date('2026-03-31T10:30:00.015Z');
const input = { customerId, userId: 'owner', start, end };
const event = (id: string, credits: number, at = start, kind = 'usage') => ({
    id, timestamp: at.toISOString(), customer_id: customerId, name: 'ai_usage', source: 'user',
    metadata: { entry_kind: kind, credits }
});
const state = (consumed_units: number) => ({
    id: customerId, active_subscriptions: [],
    active_meters: [{ meter_id: AI_CREDITS_METER_ID, consumed_units, credited_units: 40000, balance: 40000 - consumed_units }]
});

function read(used: number, rows: ReturnType<typeof event>[]) {
    return readFreeResetUsage(input, async path => {
        if (path === '/v1/customers/customer/state') return state(used);
        const q = new URL(path, 'https://example.invalid').searchParams;
        assert.equal(q.get('customer_id'), customerId);
        assert.equal(q.get('name'), 'ai_usage');
        assert.equal(q.get('source'), 'user');
        const page = Number(q.get('page'));
        const size = Number(q.get('limit'));
        return { items: rows.slice((page - 1) * size, page * size),
            pagination: { total_count: rows.length, max_page: Math.ceil(rows.length / size) } };
    });
}

test('spending a pack once cannot refill it again in quiet or light months', async () => {
    let used = 0;
    for (const [spent, refill] of [[26312, 25000], [0, 0], [5000, 5000], [0, 0]]) {
        used += spent;
        const grant = await read(used, spent ? [event('charge', spent)] : []);
        assert.equal(grant, refill);
        used -= grant;
        assert.equal(65000 - used, 63688);
    }
    assert.equal(await read(40000, []), 0);
});

test('counts a closed anniversary window to the millisecond, excluding adjustments and the new month', async () => {
    const rows = [event('new', 207, end), event('last', 200, new Date(+end - 1)),
        event('grant', -25000, start, 'adjustment'), event('debit', 2000, start, 'adjustment'),
        event('first', 1300), event('old', 8000, new Date(+start - 1))];
    assert.equal(await read(5000, rows), 1500);
    assert.equal(await read(1000, rows), 793);
    assert.equal(await read(207, rows), 0);
    assert.equal(await read(-500, rows), 0);
});

test('reads beyond the first page and never counts a duplicate page twice', async () => {
    const first = Array.from({ length: 100 }, (_, i) => event(String(i), 1));
    assert.equal(await read(8000, [...first, event('last', 333)]), 433);
    await assert.rejects(read(8000, [...first, ...first]));
});

test('provider-funded plans and empty meters get no second refill', async () => {
    for (const product_id of Object.values(PRODUCT_IDS)) {
        assert.equal(await readFreeResetUsage(input, async () => ({
            ...state(5000), active_subscriptions: [{ product_id, status: 'active' }]
        })), 0);
    }
    assert.equal(await readFreeResetUsage(input, async () => ({ ...state(0), active_meters: [] })), 0);
});

test('unavailable, incomplete or misattributed data must defer the reset', async () => {
    for (const bad of [null, {}, { ...state(5), id: 'wrong' }, { ...state(5), external_id: 'wrong' },
        { ...state(5), deleted_at: end.toISOString() }, { ...state(5), active_subscriptions: undefined }, state(NaN)]) {
        await assert.rejects(readFreeResetUsage(input, async () => bad));
    }
    for (const bad of [{}, { items: [], pagination: { total_count: 2, max_page: 1 } },
        { items: [{ ...event('x', 1), customer_id: 'wrong' }], pagination: { total_count: 1, max_page: 1 } }]) {
        await assert.rejects(readFreeResetUsage(input, async path => path.includes('/customers/') ? state(10) : bad));
    }
    await assert.rejects(read(100, [event('bad', NaN)]));
});

test('stops at the cap and uses one fixed provider time window even for busy months', async () => {
    const modified_at = '2026-03-31T10:31:00.002945Z';
    let pages = 0;
    const grant = await readFreeResetUsage(input, async path => {
        if (path.includes('/customers/')) {
            const snapshot = state(80000);
            return { ...snapshot, active_meters: [{ ...snapshot.active_meters[0], modified_at }] };
        }
        const query = new URL(path, 'https://example.invalid').searchParams;
        assert.equal(query.get('sorting'), '-timestamp');
        assert.equal(query.get('start_timestamp'), '2026-02-28T10:30:00.014Z');
        assert.equal(query.get('end_timestamp'), '2026-03-31T10:31:00.003Z');
        pages++;
        return { items: Array.from({ length: 100 }, (_, i) => event(String(i), 300)),
            pagination: { max_page: 140, total_count: 14000 } };
    });
    assert.equal(grant, 25000);
    assert.equal(pages, 1);
});

test('excludes the new period even when the previous month had only old pack debt', async () => {
    assert.equal(await read(4207, [event('new', 207, end)]), 0);
    assert.equal(await read(30081, [event('light', 81)]), 81);
    assert.equal(await read(38306, [event('active', 18306)]), 18306);
});

test('past overage cannot permanently shrink Free, even after the whole pack was spent', async () => {
    for (const packs of [0, 40000]) {
        const grant = (used: number, spent: number) => readFreeResetUsage(input, async path => path.includes('/customers/')
            ? { ...state(used), active_meters: [{ meter_id: AI_CREDITS_METER_ID, consumed_units: used, credited_units: packs }] }
            : { items: spent ? [event('usage', spent)] : [], pagination: { has_next_page: false } });
        assert.equal(await grant(packs + 30000, 30000), 25000);
        assert.equal(await grant(packs + 5000, 0), 5000);
        assert.equal(await grant(packs + 25000, 20000), 25000);
        assert.equal(await grant(packs + 25000, 0), 25000);
        assert.equal(await grant(packs, 0), 0);
    }
});

test('new charges offset by an adjustment do not reduce the prior refill twice', async () => {
    assert.equal(await read(5000, [event('charge', 200, end), event('refund', -200, end, 'adjustment'), event('prior', 5000)]), 5000);
});

test('a never-modified older meter restores only the shortfall below Free without reading new activity', async () => {
    for (const [used, expected] of [[1312, 0], [45000, 5000]]) {
        const snapshot = state(used);
        const refill = await readFreeResetUsage(input, async path => {
            assert.equal(path, '/v1/customers/customer/state');
            return { ...snapshot, active_meters: [{
                ...snapshot.active_meters[0], modified_at: null, created_at: new Date(+start - 1000).toISOString()
            }] };
        });
        assert.equal(refill, expected);
    }
});
