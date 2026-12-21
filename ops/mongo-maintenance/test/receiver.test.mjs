import test from 'node:test';
import assert from 'node:assert/strict';
import crypto from 'node:crypto';
import fs from 'node:fs/promises';
import path from 'node:path';
import { Spool } from '../src/spool.mjs';
import { parseMasterKey } from '../src/crypto-box.mjs';
import { maintenancePage } from '../src/page.mjs';
import { receiverFixture, request, twitchRequest, polarRequest, bitsBody, dimafxHeaders, DIMAFX_TOKEN } from './helpers.mjs';

async function started(t, options) {
    const fx = await receiverFixture(t, options);
    const receiver = await fx.start();
    t.after(() => receiver.close());
    return { fx, receiver, port: receiver.address.port };
}
const send = (port, req) => request(port, req);
const pendingCount = async (dir) => (await fs.readdir(path.join(dir, 'pending'))).length;

test('Twitch: verification returns the exact raw challenge; bad signature, timestamp and body are refused', async (t) => {
    const { port, receiver } = await started(t);
    const ok = await send(port, twitchRequest({ messageType: 'webhook_callback_verification' }));
    assert.equal(ok.status, 200);
    assert.equal(ok.body, 'pogchamp-kappa-360noscope-vohiyo');
    assert.match(ok.headers['content-type'], /text\/plain/);
    assert.equal((await send(port, twitchRequest({ signature: 'sha256=' + '0'.repeat(64) }))).status, 403);
    assert.equal((await send(port, twitchRequest({ secret: 'other-secret' }))).status, 403);
    const noSig = twitchRequest(); delete noSig.headers['twitch-eventsub-message-signature'];
    assert.equal((await send(port, noSig)).status, 403);
    assert.equal((await send(port, twitchRequest({ timestamp: new Date(Date.now() - 11 * 60_000).toISOString() }))).status, 403);
    assert.equal((await send(port, twitchRequest({ timestamp: new Date(Date.now() + 11 * 60_000).toISOString() }))).status, 403);
    assert.equal((await send(port, twitchRequest({ contentType: 'text/plain' }))).status, 400);
    const malformed = twitchRequest(); malformed.body = Buffer.from('{not json');
    malformed.headers['twitch-eventsub-message-signature'] = (await import('../src/twitch.mjs')).twitchSignature('synthetic-twitch-secret-0123456789', malformed.messageId, malformed.headers['twitch-eventsub-message-timestamp'], malformed.body);
    assert.equal((await send(port, malformed)).status, 400);
    const big = twitchRequest(); big.body = Buffer.alloc(1024 * 1024 + 10, 0x20);
    assert.equal((await send(port, big)).status, 413);
    assert.deepEqual(receiver.counters.snapshot().twitch.rejected, { signature: 3, timestamp: 2, malformed: 2 });
});

test('Twitch: ordinary notifications get 200 and are dropped and counted once per message ID', async (t) => {
    const { port, fx, receiver } = await started(t);
    const chat = twitchRequest({ type: 'channel.chat.message' });
    assert.equal((await send(port, chat)).status, 200);
    assert.equal((await send(port, chat)).status, 200);
    assert.equal((await send(port, twitchRequest({ type: 'channel.follow', event: { broadcaster_user_id: '1', user_id: '2' } }))).status, 200);
    assert.equal(await pendingCount(fx.spoolDir), 0);
    const counts = receiver.counters.snapshot().twitch;
    assert.deepEqual(counts.dropped, { 'channel.chat.message': 1, 'channel.follow': 1 });
    assert.equal(counts.duplicates, 1);
    await receiver.counters.flush();
    const persisted = await fs.readFile(path.join(fx.spoolDir, 'counters.json'), 'utf8');
    assert.ok(!persisted.includes(chat.messageId) && !persisted.includes('"hi"'), 'counters hold no IDs or bodies');
});

test('Twitch: paid, unknown and revocation messages are stored before 204; replays are not stored twice', async (t) => {
    const { port, fx, receiver } = await started(t);
    const cases = [
        twitchRequest({ type: 'channel.cheer', event: { broadcaster_user_id: '1', bits: 100 } }),
        twitchRequest({ type: 'channel.chat.notification', event: { broadcaster_user_id: '1', notice_type: 'sub', chatter_is_anonymous: true, chatter_user_id: null } }),
        twitchRequest({ type: 'channel.chat.message', event: { broadcaster_user_id: '1', cheer: { bits: 5 }, message: { text: 'Cheer5' } } }),
        twitchRequest({ type: 'channel.chat.message', event: { broadcaster_user_id: '1', message_type: 'power_ups_gigantified_emote' } }),
        twitchRequest({ type: 'channel.hype_train.progress', event: { broadcaster_user_id: '1' } }),
        twitchRequest({ type: 'channel.goal.progress', event: { broadcaster_user_id: '1' } }),
        twitchRequest({ type: 'channel.brand_new.type', event: { broadcaster_user_id: '1' } }),
        twitchRequest({ messageType: 'revocation', type: 'channel.follow', payload: { subscription: { id: 's', type: 'channel.follow', status: 'authorization_revoked' } } })
    ];
    for (const req of cases) assert.equal((await send(port, req)).status, 204, req.headers['twitch-eventsub-message-type']);
    assert.equal((await send(port, cases[0])).status, 204, 'replayed delivery');
    assert.equal(await pendingCount(fx.spoolDir), cases.length);
    assert.equal(receiver.counters.snapshot().twitch.duplicates, 1);
    const spool = await Spool.open({ dir: fx.spoolDir, masterKey: parseMasterKey(fx.key), role: 'inspect' });
    const stored = await spool.list();
    assert.equal(stored[1].envelope.meta.type, 'channel.chat.notification');
    assert.equal(Buffer.from(stored[1].envelope.body, 'base64').toString(), cases[1].body.toString(), 'exact raw bytes kept');
});

test('Twitch: a retried message older than 10 minutes is accepted only for durable bot types (24 h)', async (t) => {
    const { port, fx } = await started(t);
    const old = new Date(Date.now() - 2 * 60 * 60_000).toISOString();
    assert.equal((await send(port, twitchRequest({ type: 'channel.cheer', event: { broadcaster_user_id: '1' }, timestamp: old, retry: 2 }))).status, 204);
    assert.equal((await send(port, twitchRequest({ type: 'channel.follow', event: { broadcaster_user_id: '1' }, timestamp: old, retry: 1 }))).status, 200, 'durable even though ordinary');
    assert.equal((await send(port, twitchRequest({ type: 'extension.bits_transaction.create', event: {}, timestamp: old, retry: 1 }))).status, 403, 'protected but not durable');
    assert.equal((await send(port, twitchRequest({ type: 'channel.cheer', event: {}, timestamp: old }))).status, 403, 'no retry header');
    assert.equal((await send(port, twitchRequest({ type: 'channel.cheer', event: {}, timestamp: new Date(Date.now() - 25 * 3600_000).toISOString(), retry: 3 }))).status, 403);
    assert.equal(await pendingCount(fx.spoolDir), 1);
});

test('storage failure: 503 and a latched abort that survives a restart until an operator clears it', async (t) => {
    const fx = await receiverFixture(t, { limits: { maxEntries: 1, minFreeBytes: 0 } });
    let receiver = await fx.start();
    let port = receiver.address.port;
    assert.equal((await send(port, twitchRequest({ type: 'channel.cheer', event: {} }))).status, 204);
    assert.equal((await send(port, twitchRequest({ type: 'channel.cheer', event: {} }))).status, 503);
    assert.equal((await send(port, polarRequest())).status, 503);
    assert.equal((await send(port, { method: 'POST', path: '/extensions/dimafx/internal/channels/533538623/items/abc/purchase', headers: dimafxHeaders(), body: bitsBody() })).status, 503);
    assert.equal(receiver.latch.latched, true);
    assert.equal((await send(port, { path: '/__maintenance/health' })).status, 503);
    await receiver.close();
    receiver = await fx.start();
    t.after(() => receiver.close());
    port = receiver.address.port;
    assert.equal(receiver.latch.latched, true, 'still latched after restart');
    const health = JSON.parse((await send(port, { path: '/__maintenance/health' })).body);
    assert.deepEqual(health, { ok: false, abort: true });
});

test('restart with the wrong spool key refuses to listen', async (t) => {
    const fx = await receiverFixture(t);
    const receiver = await fx.start();
    await send(receiver.address.port, polarRequest());
    await receiver.close();
    await fs.writeFile(fx.config.spoolKeyFile, crypto.randomBytes(32).toString('hex'), { mode: 0o600 });
    await assert.rejects(fx.start(), /key does not match/);
});

test('refuses a RAM-backed spool, a readable secret file and a missing secret', async (t) => {
    const fx = await receiverFixture(t);
    const { startReceiver } = await import('../src/receiver.mjs');
    await assert.rejects(startReceiver({ ...fx.config, spoolDir: '/tmp/synthetic-only', allowRamSpool: false }), /RAM-backed/);
    await fs.chmod(fx.config.polarSecretFile, 0o644);
    await assert.rejects(startReceiver(fx.config), /group or others/);
    await assert.rejects(startReceiver({ ...fx.config, polarSecretFile: undefined }), /not configured/);
});

test('Polar: valid deliveries stored by webhook-id before 202; replay, bad signature and clock skew refused', async (t) => {
    const { port, fx, receiver } = await started(t);
    const delivery = polarRequest();
    assert.equal((await send(port, delivery)).status, 202);
    assert.equal((await send(port, delivery)).status, 202, 'redelivery is acknowledged, not stored twice');
    assert.equal(await pendingCount(fx.spoolDir), 1);
    const multi = polarRequest(); multi.headers['webhook-signature'] = `v1,AAAA ${multi.headers['webhook-signature']}`;
    assert.equal((await send(port, multi)).status, 202, 'any matching v1 signature');
    assert.equal((await send(port, polarRequest({ secret: 'wrong' }))).status, 403);
    assert.equal((await send(port, polarRequest({ seconds: Math.floor(Date.now() / 1000) - 400 }))).status, 403);
    assert.equal((await send(port, polarRequest({ seconds: Math.floor(Date.now() / 1000) + 400 }))).status, 403);
    const tampered = polarRequest(); tampered.body = Buffer.from(tampered.body.toString().replace('ord_1', 'ord_2'));
    assert.equal((await send(port, tampered)).status, 403);
    const missing = polarRequest(); delete missing.headers['webhook-id'];
    assert.equal((await send(port, missing)).status, 403);
    assert.equal(receiver.counters.snapshot().polar.stored, 2);
});

test('DimaFX: token required; overlay-status offline on GET and POST; Bits receipts kept by transaction ID with retryable 503', async (t) => {
    const { port, fx, receiver } = await started(t);
    const base = '/extensions/dimafx/internal/channels/533538623';
    assert.equal((await send(port, { path: `${base}/overlay-status`, headers: {} })).status, 401);
    assert.equal((await send(port, { path: `${base}/overlay-status`, headers: dimafxHeaders('x'.repeat(DIMAFX_TOKEN.length)) })).status, 401);
    for (const method of ['GET', 'POST']) {
        const res = await send(port, { method, path: `${base}/overlay-status`, headers: dimafxHeaders(), body: method === 'POST' ? '{"userID":"42","opaqueUserID":"U42"}' : undefined });
        assert.equal(res.status, 200);
        assert.equal(JSON.parse(res.body).data.connected, false);
        assert.equal(res.headers['cache-control'], 'no-store');
    }
    const bearer = await send(port, { path: `${base}/overlay-status`, headers: { authorization: `Bearer ${DIMAFX_TOKEN}` } });
    assert.equal(bearer.status, 200);

    const tx = crypto.randomUUID();
    const purchase = { method: 'POST', path: `${base}/items/65a1b2c3d4e5f6a7b8c9d0e1/purchase`, headers: dimafxHeaders(), body: bitsBody({ transactionID: tx }) };
    let res = await send(port, purchase);
    assert.equal(res.status, 503);
    assert.equal(res.headers['retry-after'], '120');
    assert.equal(JSON.parse(res.body).code, 'MAINTENANCE_RECEIPT_KEPT');
    // The EBS retries, or falls back to the public address that routes here too: same answer, one entry.
    res = await send(port, purchase);
    assert.equal(res.status, 503);
    assert.equal(await pendingCount(fx.spoolDir), 1);
    // Same transaction from another buyer: conflict kept separately, original untouched.
    res = await send(port, { ...purchase, body: bitsBody({ transactionID: tx, userID: '99' }) });
    assert.equal(res.status, 503);
    assert.match(JSON.parse(res.body).message, /retain this receipt/);
    assert.equal(await pendingCount(fx.spoolDir), 1);
    assert.equal((await fs.readdir(path.join(fx.spoolDir, 'conflicts'))).length, 1);
    // Malformed verified transactions are refused like the API refuses them.
    for (const bad of [bitsBody({ channelID: 'other' }), bitsBody({ amount: -1 }), bitsBody({ amount: 0 }), bitsBody({ inDevelopment: true }), '{"bitsTransaction":{"transactionID":""}}']) {
        assert.equal((await send(port, { ...purchase, body: bad })).status, 400, bad);
    }
    // Free plays and every other internal call: retryable 503, nothing stored.
    assert.equal((await send(port, { ...purchase, body: '{"sku":"free"}' })).status, 503);
    assert.equal((await send(port, { method: 'POST', path: `${base}/viewers/42/init`, headers: dimafxHeaders(), body: '{}' })).status, 503);
    assert.equal(await pendingCount(fx.spoolDir), 1);
    const c = receiver.counters.snapshot().dimafx;
    assert.equal(c.receiptsStored, 1); assert.equal(c.receiptDuplicates, 1); assert.equal(c.receiptConflicts, 1);
});

test('everything else: page for browsers, retryable JSON for APIs and MCP, no WebSockets, bounded bodies', async (t) => {
    const { port } = await started(t);
    const page = await send(port, { path: '/dashboard', headers: { host: 'domdimabot.com', accept: 'text/html,application/xhtml+xml' } });
    assert.equal(page.status, 503);
    assert.match(page.headers['content-type'], /text\/html/);
    assert.equal(page.headers['retry-after'], '120');
    assert.equal(page.headers['cache-control'], 'no-store');
    assert.match(page.headers['content-security-policy'], /default-src 'none'/);
    const api = await send(port, { method: 'POST', path: '/billing/checkout', headers: { host: 'api.domdimabot.com', 'content-type': 'application/json', origin: 'https://site.example.test' }, body: '{}' });
    assert.equal(api.status, 503);
    assert.equal(JSON.parse(api.body).code, 'MAINTENANCE');
    assert.equal(api.headers['access-control-allow-origin'], 'https://site.example.test');
    const other = await send(port, { path: '/users/me', headers: { origin: 'https://evil.example' } });
    assert.equal(other.headers['access-control-allow-origin'], undefined);
    const mcp = await send(port, { method: 'POST', path: '/mcp', headers: { host: 'mcp.example.test', 'content-type': 'application/json' }, body: '{"jsonrpc":"2.0","id":1,"method":"tools/list"}' });
    assert.equal(mcp.status, 503);
    assert.equal(JSON.parse(mcp.body).error.code, -32000);
    const ws = await send(port, { path: '/socket', headers: { connection: 'Upgrade', upgrade: 'websocket', 'sec-websocket-version': '13', 'sec-websocket-key': 'dGhlIHNhbXBsZSBub25jZQ==' } });
    assert.equal(ws.status, 503);
    assert.equal((await send(port, { method: 'POST', path: '/commands', headers: { 'content-type': 'application/json' }, body: 'x'.repeat(20_000) })).status, 413);
    assert.equal((await send(port, { method: 'HEAD', path: '/', headers: { accept: 'text/html' } })).status, 503);
});

test('maintenance page is self-contained, bilingual and makes no promises', () => {
    const html = maintenancePage();
    assert.ok(!/<script/i.test(html));
    assert.ok(!/(src|href)=["']?(https?:)?\/\//i.test(html), 'no external resources');
    assert.match(html, /<html lang="en">/);
    assert.match(html, /lang="es-MX"/);
    assert.equal((html.match(/<main>/g) || []).length, 1);
    assert.match(html, /<h1 /);
    assert.match(html, /name="viewport"/);
    assert.match(html, /prefers-color-scheme: light/);
    assert.match(html, /:focus-visible/);
    assert.ok(!/minute|minuto|guarant|garantiz|processed|procesan/i.test(html), 'no return time or payment promise');
});

test('incomplete requests and malformed paths do not latch a storage abort', async (t) => {
    const { port, receiver } = await started(t);
    const { createConnection } = await import('node:net');
    const socket = createConnection(port, '127.0.0.1');
    socket.on('error', () => {});
    socket.resume();
    await new Promise(resolve => {
        socket.on('close', resolve);
        socket.end('POST /eventsub HTTP/1.1\r\nHost: localhost\r\nContent-Length: 42\r\n\r\n{');
    });
    const result = await send(port, { method: 'POST', path: '/extensions/dimafx/internal/channels/533538623/items/%ZZ/purchase',
        headers: dimafxHeaders(), body: bitsBody() });
    assert.equal(result.status, 400);
    assert.equal(receiver.latch.latched, false);
});

test('a large valid signed event fits after base64 encoding', async (t) => {
    const { port } = await started(t);
    assert.equal((await send(port, polarRequest({ event: { type: 'order.paid', data: { value: 'a'.repeat(1000000) } } }))).status, 202);
});

test('an abort may only be cleared offline', async (t) => {
    const { AbortLatch } = await import('../src/state.mjs');
    const fx = await receiverFixture(t);
    const receiver = await fx.start();
    try {
        await receiver.latch.latch('test abort');
        await assert.rejects(AbortLatch.clear(fx.spoolDir, 'fixture cleared'), /Stop the receiver/);
    } finally { await receiver.close(); }
    await AbortLatch.clear(fx.spoolDir, 'fixture cleared');
    assert.equal((await AbortLatch.open(fx.spoolDir)).latched, false);
});
