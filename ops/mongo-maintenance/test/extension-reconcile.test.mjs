// Buyer-exit gap: Helix extension transactions through the purchase route. Helix is mocked (fetchImpl);
// nothing leaves the process and no real credentials exist.
import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs/promises';
import path from 'node:path';
import { Spool } from '../src/spool.mjs';
import { parseMasterKey } from '../src/crypto-box.mjs';
import { replaySpool, createFakeConsumer } from '../src/replay.mjs';
import { AbortLatch } from '../src/state.mjs';
import { createHelixTransactionsProvider, reconcileExtensionTransactions, readHelixTransaction, RECONCILE_ITEM_ID, DRY_RUN_REPORT_FILE, isTrustedProvider } from '../src/extension-reconcile.mjs';
import { handoffStatus, EXTENSION_REPORT_FILE, OperatorError } from '../src/reconciliation.mjs';
import { receiverFixture, request, bitsBody, dimafxHeaders, TWITCH_SECRET, POLAR_SECRET } from './helpers.mjs';

const now = Date.now();
const iso = (ms) => new Date(ms).toISOString();
const window = { from: iso(now - 2 * 3600_000), to: iso(now - 30 * 60_000) };
const tx = (id, over = {}, product = {}) => ({ id, timestamp: iso(now - 3600_000), broadcaster_id: '533538623', broadcaster_login: 'c', broadcaster_name: 'C', user_id: '42', user_login: 'v', user_name: 'V',
    product_type: 'BITS_IN_EXTENSION', product_data: { sku: 'bits100', domain: 'twitch.ext.x', cost: { amount: 100, type: 'bits' }, inDevelopment: false, displayName: 'x', expiration: '', broadcast: false, ...product }, ...over });

function helix(pages, { failFirst401 = true } = {}) {
    const calls = [];
    const tokens = [];
    let unauthorized = failFirst401;
    const fetchImpl = async (url, init) => {
        const u = new URL(url);
        assert.equal(u.origin + u.pathname, 'https://api.twitch.tv/helix/extensions/transactions');
        assert.equal(u.searchParams.get('extension_id'), 'synthetic-client');
        assert.equal(init.headers['Client-Id'], 'synthetic-client');
        assert.equal(init.redirect, 'error');
        calls.push(u.searchParams.get('after'));
        if (unauthorized) { unauthorized = false; return { ok: false, status: 401, json: async () => ({}) }; }
        const page = pages[u.searchParams.get('after') || 'first'];
        return { ok: true, status: 200, json: async () => page };
    };
    const getToken = async ({ refresh }) => { tokens.push(refresh); return refresh ? 'fresh-token' : 'old-token'; };
    return { listPage: createHelixTransactionsProvider({ clientId: 'synthetic-client', getToken, fetchImpl }), calls, tokens };
}

function route({ credits = (amount) => amount } = {}) {
    const claims = new Map([['tx-live', '42']]);
    const posts = [];
    const postPurchase = async ({ channelID, itemID, body }) => {
        const parsed = JSON.parse(body.toString('utf8'));
        posts.push({ channelID, itemID, parsed });
        const bits = parsed.bitsTransaction;
        if (claims.has(bits.transactionID)) return { status: 200, body: { error: false, data: { duplicate: true } } };
        claims.set(bits.transactionID, bits.userID);
        return { status: 200, body: { error: false, data: { madeGood: { credits: credits(bits.amount) } } } };
    };
    return { postPurchase, posts };
}

async function spooled(t) {
    const fx = await receiverFixture(t);
    const receiver = await fx.start();
    t.after(() => receiver.close());
    const send = (id) => request(receiver.address.port, { method: 'POST', path: '/extensions/dimafx/internal/channels/533538623/items/item1/purchase', headers: dimafxHeaders(), body: bitsBody({ transactionID: id }) });
    await send('tx-spooled');
    const spool = await Spool.open({ dir: fx.spoolDir, masterKey: parseMasterKey(fx.key), role: 'replayer' });
    t.after(() => spool.close());
    return { fx, spool, send };
}

const replayAll = (spool) => replaySpool({ spool, consumer: createFakeConsumer(), verify: { twitchSecret: TWITCH_SECRET, polarSecret: POLAR_SECRET } });

test('Helix transactions the spool never saw become exact credits through the route; dry run first, handoff only when clean and current', async (t) => {
    const { spool, send } = await spooled(t);
    const pages = {
        first: { data: [tx('tx-gap'), tx('tx-spooled'), tx('tx-dev', {}, { inDevelopment: true, cost: { amount: 0, type: 'bits' } }), { id: 'legacy', timestamp: iso(now - 5 * 3600_000) }, tx('tx-bad', { product_type: 'OTHER' })], pagination: { cursor: 'c1' } },
        c1: { data: [tx('tx-live'), tx('tx-gap')], pagination: {} }
    };
    // Spool receipts must be replayed before Helix reconciliation.
    await assert.rejects(reconcileExtensionTransactions({ spool, listPage: helix(pages).listPage, from: window.from, to: window.to }), /pending DimaFX/);
    await replayAll(spool);

    const dry = await reconcileExtensionTransactions({ spool, listPage: helix(pages).listPage, from: window.from, to: window.to });
    assert.equal(dry.counts.wouldPost, 2);
    assert.equal(dry.clean, false);
    assert.ok(await fs.stat(path.join(spool.dir, DRY_RUN_REPORT_FILE)));
    await assert.rejects(fs.stat(path.join(spool.dir, EXTENSION_REPORT_FILE)));

    const untrusted = async () => pages.first;
    assert.equal(isTrustedProvider(untrusted), false);
    await assert.rejects(reconcileExtensionTransactions({ spool, listPage: untrusted, postPurchase: route().postPurchase, from: window.from, to: window.to, mode: 'apply' }), /trusted/);

    const h = helix(pages);
    const r = route();
    const report = await reconcileExtensionTransactions({ spool, listPage: h.listPage, postPurchase: r.postPurchase, from: window.from, to: window.to, mode: 'apply' });
    assert.deepEqual(h.tokens, [false, true, false], '401 refreshes the token once');
    assert.deepEqual(report.counts, { seen: 6, outOfWindow: 1, spooled: 1, development: 1, invalid: 1, wouldPost: 0, applied: 1, duplicate: 1, unresolved: 0 });
    assert.equal(report.complete, true);
    assert.equal(report.clean, false, 'an invalid Helix record blocks');
    assert.deepEqual(r.posts.map((p) => [p.parsed.bitsTransaction.transactionID, p.itemID]), [['tx-gap', RECONCILE_ITEM_ID], ['tx-live', RECONCILE_ITEM_ID]]);
    assert.deepEqual(r.posts[0].parsed, { userID: '42', identityShared: false, action: 'use_now',
        bitsTransaction: { verifiedChannelID: '533538623', transactionID: 'tx-gap', userID: '42', sku: 'bits100', amount: 100, time: iso(now - 3600_000), inDevelopment: false } });
    assert.ok(!JSON.stringify(report).includes('tx-gap') && !JSON.stringify(report).includes('"42"'), 'report holds hashed IDs only');
    assert.ok((await handoffStatus({ spool, window })).blockers.some((b) => b.reason === 'extension-reconciliation-not-clean'));

    // Once Helix is clean, a rerun is idempotent (duplicates) and the handoff passes.
    pages.first.data = pages.first.data.filter((x) => x.id !== 'tx-bad');
    const clean = await reconcileExtensionTransactions({ spool, listPage: helix(pages, { failFirst401: false }).listPage, postPurchase: r.postPurchase, from: window.from, to: window.to, mode: 'apply' });
    assert.equal(clean.clean, true);
    assert.equal(clean.counts.duplicate, 2);
    assert.deepEqual(await handoffStatus({ spool, window }), { clean: true, blockers: [] });

    // Malformed dates, an uncovered window, a later receipt and an abort latch all block.
    await assert.rejects(handoffStatus({ spool, window: { from: 'yesterday', to: window.to } }), OperatorError);
    assert.ok((await handoffStatus({ spool, window: { from: iso(now - 3 * 3600_000), to: window.to } })).blockers.some((b) => b.reason === 'extension-reconciliation-window'));
    await send('tx-late');
    await replayAll(spool);
    assert.ok((await handoffStatus({ spool, window })).blockers.some((b) => b.reason === 'extension-report-stale'));
    const latch = await AbortLatch.open(spool.dir);
    await latch.latch('synthetic storage failure');
    assert.ok((await handoffStatus({ spool, window })).blockers.some((b) => b.reason === 'abort-latched'));
});

test('a wrong report, missing pages, a route failure or a credit mismatch never count as clean', async (t) => {
    const { spool } = await spooled(t);
    await replayAll(spool);
    const endless = { first: { data: [tx('tx-a')], pagination: { cursor: 'c1' } }, c1: { data: [tx('tx-b')], pagination: { cursor: 'c2' } } };
    const partial = await reconcileExtensionTransactions({ spool, listPage: helix(endless, { failFirst401: false }).listPage, postPurchase: route().postPurchase, from: window.from, to: window.to, mode: 'apply', maxPages: 1 });
    assert.deepEqual([partial.complete, partial.clean, partial.pages], [false, false, 1]);

    const once = { first: { data: [tx('tx-c')], pagination: {} } };
    const mismatch = await reconcileExtensionTransactions({ spool, listPage: helix(once, { failFirst401: false }).listPage, postPurchase: route({ credits: () => 1 }).postPurchase, from: window.from, to: window.to, mode: 'apply' });
    assert.equal(mismatch.counts.unresolved, 1);
    assert.equal(mismatch.items[0].reason, 'credit-mismatch');

    const down = await reconcileExtensionTransactions({ spool, listPage: helix({ first: { data: [tx('tx-d')], pagination: {} } }, { failFirst401: false }).listPage,
        postPurchase: async () => ({ status: 500, body: { error: true } }), from: window.from, to: window.to, mode: 'apply' });
    assert.deepEqual([down.complete, down.stopped.reason], [false, 'route-500']);

    const helixDown = createHelixTransactionsProvider({ clientId: 'synthetic-client', getToken: async () => 't', fetchImpl: async () => ({ ok: false, status: 503, json: async () => ({}) }) });
    const unavailable = await reconcileExtensionTransactions({ spool, listPage: helixDown, postPurchase: route().postPurchase, from: window.from, to: window.to, mode: 'apply' });
    assert.deepEqual([unavailable.complete, unavailable.stopped.reason], [false, 'http-503']);

    // A clean report copied from another spool does not satisfy this one.
    const ok = await reconcileExtensionTransactions({ spool, listPage: helix(once, { failFirst401: false }).listPage, postPurchase: route().postPurchase, from: window.from, to: window.to, mode: 'apply' });
    assert.equal(ok.clean, true);
    const file = path.join(spool.dir, EXTENSION_REPORT_FILE);
    await fs.writeFile(file, JSON.stringify({ ...ok, spool: '0000000000000000' }));
    assert.ok((await handoffStatus({ spool, window })).blockers.some((b) => b.reason === 'extension-report-other-spool'));
    await fs.writeFile(file, '{"v":1}');
    assert.ok((await handoffStatus({ spool, window })).blockers.some((b) => b.reason === 'extension-report-malformed'));
});

test('window, age and page bounds are enforced; Helix records are read like the EBS reads them', async (t) => {
    const { spool } = await spooled(t);
    await replayAll(spool);
    const listPage = helix({ first: { data: [], pagination: {} } }, { failFirst401: false }).listPage;
    const base = { spool, listPage, postPurchase: route().postPurchase, mode: 'apply' };
    await assert.rejects(reconcileExtensionTransactions({ ...base, from: window.from, to: iso(now - 60_000) }), /minutes ago/);
    await assert.rejects(reconcileExtensionTransactions({ ...base, from: window.to, to: window.from }), OperatorError);
    await assert.rejects(reconcileExtensionTransactions({ ...base, from: iso(now - 9 * 86400_000), to: window.to }), /7 days/);
    await assert.rejects(reconcileExtensionTransactions({ ...base, from: '2026-12-01', to: window.to }), OperatorError);
    for (const maxPages of [0, 201, 1.5]) await assert.rejects(reconcileExtensionTransactions({ ...base, ...window, maxPages }), /max-pages/);
    for (const minAgeMs of [0, 60_000, 25 * 3600_000]) await assert.rejects(reconcileExtensionTransactions({ ...base, ...window, minAgeMs }), /min-age/);
    await assert.rejects(reconcileExtensionTransactions({ ...base, ...window, mode: 'credit' }), OperatorError);

    assert.equal(readHelixTransaction(tx('a')).bitsTransaction.amount, 100);
    assert.equal(readHelixTransaction(tx('a', {}, { inDevelopment: true })).development, true);
    for (const bad of [tx('a', { product_type: 'X' }), tx('a', {}, { cost: { amount: 100, type: 'money' } }), tx('a', {}, { cost: { amount: 0, type: 'bits' } }),
        tx('a', {}, { cost: { amount: 1.5, type: 'bits' } }), tx('a', {}, { inDevelopment: undefined }), tx('a', { user_id: '' }), tx('a', { timestamp: 'never' }), tx('a', {}, { sku: '' })]) {
        assert.ok(readHelixTransaction(bad).invalid, JSON.stringify(bad).slice(0, 60));
    }
});
