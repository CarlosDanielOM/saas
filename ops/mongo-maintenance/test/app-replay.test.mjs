// Replay adapter against the real compiled dimabot producers and the real Polar SDK schemas when the local
// build exists (skipped otherwise), with an in-memory journal: no database, network or real secrets.
import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs/promises';
import http from 'node:http';
import path from 'node:path';
import { createRequire } from 'node:module';
import { pathToFileURL } from 'node:url';
import { Spool } from '../src/spool.mjs';
import { parseMasterKey } from '../src/crypto-box.mjs';
import { replaySpool } from '../src/replay.mjs';
import {
    POLAR_EVENT_TYPES, polarSchemaRef, createPolarParser, createAppConsumer, classifyPurchaseResponse, createRouteDispatcher,
    checkUriForAuthority, claimReplayAuthority, connectChosenDatabase, checkJournalIndexes
} from '../src/app-replay.mjs';
import { handoffStatus, openItems, readLedger, resolveItem, safeErrorText, OperatorError } from '../src/reconciliation.mjs';
import { receiverFixture, request, twitchRequest, polarRequest, bitsBody, dimafxHeaders, TWITCH_SECRET, POLAR_SECRET, DIMAFX_TOKEN, tempDir } from './helpers.mjs';

const verify = { twitchSecret: TWITCH_SECRET, polarSecret: POLAR_SECRET };
const dimabot = new URL('../../../dimabot/', import.meta.url);
const exists = (p) => fs.access(p).then(() => true, () => false);
const distReady = await exists(new URL('dist/domain_events/domain_event_producers.js', dimabot));
const sdkReady = await exists(new URL('node_modules/@polar-sh/sdk/package.json', dimabot));
const real = distReady ? {
    ...(await import(new URL('dist/domain_events/domain_event_producers.js', dimabot).href)),
    ...(await import(new URL('dist/domain_events/twitch_eventsub_events.js', dimabot).href)),
    ...(await import(new URL('dist/utils/eventsub.test-data.js', dimabot).href))
} : null;
const sdkRoot = sdkReady ? path.dirname(createRequire(new URL('package.json', dimabot)).resolve('@polar-sh/sdk/package.json')) : null;
const importSchema = async (file, exportName) => (await import(pathToFileURL(path.join(sdkRoot, 'dist/esm/models/components', `${file}.js`)).href))[exportName];

const cheerPayload = () => { const p = real.generateTestPayload('channel.cheer', '533538623'); p.event.bits = 100; return p; };

/** The real ingestDomainEvent with an in-memory journal unique by provider + source event ID. */
function memoryJournal() {
    const rows = new Map();
    const journal = async (event) => {
        const key = `${event.subject?.provider}:${event.sourceEventId}`;
        if (rows.has(key)) return { inserted: false, event: rows.get(key) };
        rows.set(key, event);
        return { inserted: true, event };
    };
    const ingest = (producer) => (input) => real.ingestDomainEvent(real.DOMAIN_EVENT_PRODUCERS[producer], input, { journal, resolveOwner: async () => undefined });
    return { rows, ingest };
}

async function spoolWith(t, requests) {
    const fx = await receiverFixture(t);
    const receiver = await fx.start();
    t.after(() => receiver.close());
    for (const req of requests) {
        const res = await request(receiver.address.port, req);
        assert.ok(res.status < 300 || res.status === 503, `fixture request answered ${res.status}`);
    }
    const spool = await Spool.open({ dir: fx.spoolDir, masterKey: parseMasterKey(fx.key), role: 'replayer' });
    t.after(() => spool.close());
    return { fx, spool, port: receiver.address.port };
}

test('Twitch: anonymous null chatters journal through the real producer; revocation held; unjournaled and invalid stay unresolved', { skip: !distReady && 'dimabot/dist not built' }, async (t) => {
    const gift = real.generateTestPayload('channel.chat.notification', '533538623');
    Object.assign(gift.event, { notice_type: 'sub_gift', chatter_is_anonymous: true, chatter_user_id: null, chatter_user_login: null, chatter_user_name: null,
        resub: null, watch_streak: null, sub: null, shared_chat_sub: null, source_badges: null, is_source_only: null,
        sub_gift: { duration_months: 1, cumulative_total: null, recipient_user_id: '2', recipient_user_name: 'b', recipient_user_login: 'b', sub_tier: '1000', community_gift_id: null } });
    const cheer = cheerPayload();
    const live = cheerPayload();
    const req = {
        gift: twitchRequest({ type: 'channel.chat.notification', payload: gift }),
        revocation: twitchRequest({ messageType: 'revocation', payload: { subscription: { id: 'sub-9', type: 'channel.chat.message', version: '1', status: 'authorization_revoked', condition: { broadcaster_user_id: '533538623' } } } }),
        paidChat: twitchRequest({ type: 'channel.chat.message', event: { broadcaster_user_id: '533538623', chatter_user_id: '5', message: { text: 'Cheer1' }, cheer: { bits: 1 } } }),
        broken: twitchRequest({ type: 'channel.subscribe', event: { user_id: '7' } }),
        cheer: twitchRequest({ type: 'channel.cheer', payload: cheer }),
        live: twitchRequest({ type: 'channel.cheer', payload: live })
    };
    const { spool } = await spoolWith(t, Object.values(req));
    const journal = memoryJournal();
    await journal.ingest('twitch')({ messageId: req.live.messageId, messageTimestamp: new Date().toISOString(), subscription: live.subscription, event: live.event }); // live path after cutover
    const revocations = [];
    const consumer = createAppConsumer({ twitch: { ingest: journal.ingest('twitch'), isDurableType: real.isDurableTwitchEventsubType,
        revocationHandler: async (subscription) => { revocations.push(subscription.id); return { error: false }; } } });

    const run = await replaySpool({ spool, consumer, verify });
    assert.deepEqual({ applied: run.applied, duplicates: run.duplicates, reviews: run.reviews, unresolved: run.unresolved, remaining: run.remaining, stopped: run.stopped },
        { applied: 2, duplicates: 1, reviews: 0, unresolved: 3, remaining: 3, stopped: null });
    const stored = journal.rows.get(`twitch:${req.gift.messageId}`);
    assert.deepEqual([stored.payload.event.chatter_user_id, stored.payload.event.chatter_user_login, stored.payload.event.chatter_user_name], ['', '', '']);
    assert.equal(stored.metadata.staleRetry, true);
    assert.deepEqual(revocations, []);
    const reasons = openItems(await readLedger(spool.dir)).map((i) => i.reason).sort();
    assert.deepEqual(reasons, ['contract-error', 'no-journal-producer', 'revocation']);

    // Without the null rule the real contract refuses the same anonymous gift.
    await assert.rejects(journal.ingest('twitch')({ messageId: 'raw', messageTimestamp: new Date().toISOString(), subscription: gift.subscription, event: gift.event }), (e) => e.permanent === true);

    // A database error stops the replay and keeps the entry.
    const failing = createAppConsumer({ twitch: { ingest: async () => { throw new Error('mongodb://user:secret@host down'); }, isDurableType: () => true, revocationHandler: async () => ({ error: false }) } });
    const stopped = await replaySpool({ spool, consumer: failing, verify });
    assert.equal(stopped.stopped.reason, 'consumer');
    assert.equal(stopped.remaining, 3);

    // Operator decisions: a pending item needs --settle; then handoff no longer lists them.
    const items = openItems(await readLedger(spool.dir));
    const pendingItem = items.find((i) => i.reason === 'no-journal-producer');
    await assert.rejects(resolveItem({ spool, name: pendingItem.name, note: 'reviewed the paid chat' }), OperatorError);
    for (const item of items) await resolveItem({ spool, name: item.name, note: `operator reviewed ${item.reason}`, settle: item.state === 'unresolved' });
    assert.equal((await spool.list('pending')).length, 0);
    const window = { from: new Date(Date.now() - 3600_000).toISOString(), to: new Date().toISOString() };
    assert.deepEqual((await handoffStatus({ spool, window })).blockers.map((b) => b.reason), ['extension-reconciliation-missing']);
});

test('Polar SDK parse list matches @polar-sh/sdk parseEvent exactly', { skip: !sdkReady && 'Polar SDK not installed' }, async () => {
    const source = await fs.readFile(path.join(sdkRoot, 'dist/esm/webhooks.js'), 'utf8');
    const cases = [...source.matchAll(/case "([a-z_.]+)":\s*return (\w+\$inboundSchema)\.parse/g)].map((m) => [m[1], m[2]]);
    assert.deepEqual(cases.map(([type]) => type).sort(), [...POLAR_EVENT_TYPES].sort());
    for (const [type, exportName] of cases) {
        assert.equal(polarSchemaRef(type).exportName, exportName);
        assert.equal(typeof (await importSchema(polarSchemaRef(type).file, exportName))?.parse, 'function', type);
    }
});

test('Polar: verified bytes go through the real SDK schema and producer; a schema failure holds later Polar events only', { skip: (!sdkReady || !distReady) && 'dimabot build or SDK missing' }, async (t) => {
    const at = new Date().toISOString();
    const good = { type: 'customer.deleted', timestamp: at, data: { id: 'cus_synthetic', created_at: at, modified_at: null, metadata: {}, external_id: null,
        email: 'viewer@example.test', email_verified: false, name: null, billing_address: null, tax_id: null, organization_id: 'org_synthetic', deleted_at: at, avatar_url: 'https://example.test/a.png' } };
    const bad = polarRequest({ event: { type: 'order.paid', timestamp: at, data: { id: 'ord_1' } } });
    const later = polarRequest({ event: good });
    const twitch = twitchRequest({ type: 'channel.cheer', payload: cheerPayload() });
    const { spool } = await spoolWith(t, [bad, later, twitch]);
    const journal = memoryJournal();
    const parse = createPolarParser({ importSchema });
    const parsed = [];
    const consumer = createAppConsumer({
        twitch: { ingest: journal.ingest('twitch'), isDurableType: real.isDurableTwitchEventsubType, revocationHandler: async () => ({ error: false }) },
        polar: { parse: async (p) => { const e = await parse(p); parsed.push(e); return e; }, ingest: journal.ingest('polar') }
    });
    const first = await replaySpool({ spool, consumer, verify });
    assert.deepEqual({ applied: first.applied, unresolved: first.unresolved, held: first.held, remaining: first.remaining }, { applied: 1, unresolved: 1, held: 1, remaining: 2 });
    assert.equal(parsed.length, 0, 'the held event was not parsed yet');
    const item = openItems(await readLedger(spool.dir)).find((i) => i.reason === 'sdk-parse');
    await resolveItem({ spool, name: item.name, note: 'refetched order from Polar and settled it', settle: true });
    const second = await replaySpool({ spool, consumer, verify });
    assert.deepEqual({ applied: second.applied, remaining: second.remaining }, { applied: 1, remaining: 0 });
    assert.ok(parsed[0].timestamp instanceof Date && parsed[0].data.createdAt instanceof Date, 'SDK inbound schema output');
    const row = journal.rows.get(`polar:${later.id}`);
    assert.ok(row, 'journaled by webhook-id');
});

test('DimaFX: receipts reach the purchase route on a private socket with strict outcomes', async (t) => {
    const claims = new Map([['tx-other', { channelID: '533538623', userID: '99' }]]);
    const seen = [];
    const handler = (req, res) => {
        const chunks = [];
        req.on('data', (c) => chunks.push(c));
        req.on('end', () => {
            const body = JSON.parse(Buffer.concat(chunks).toString('utf8'));
            seen.push({ path: req.url, token: req.headers['x-dimafx-service-token'] });
            const bits = body.bitsTransaction;
            const send = (status, payload) => { res.writeHead(status, { 'content-type': 'application/json' }); res.end(JSON.stringify(payload)); };
            if (bits.sku === 'boom') return send(500, { error: true, status: 500, message: 'Purchase recovery pending; retry your receipt' });
            const claim = claims.get(bits.transactionID);
            if (claim && (claim.userID !== bits.userID)) return send(503, { error: true, status: 503, message: 'Transaction claimed by another purchase; retain this receipt until its outcome is recorded' });
            if (claim) return send(200, { error: false, status: 200, data: { duplicate: true } });
            claims.set(bits.transactionID, { channelID: '533538623', userID: bits.userID });
            return send(200, { error: false, status: 200, data: { queued: true } });
        });
    };
    const dir = await tempDir(t);
    const dispatcher = await createRouteDispatcher({ handler, serviceToken: DIMAFX_TOKEN, socketDir: dir });
    t.after(() => dispatcher.close());
    assert.equal((await fs.stat(dispatcher.socketPath)).mode & 0o077, 0);
    const purchase = (tx, userID = '42', sku = 'bits100') => ({ method: 'POST', path: '/extensions/dimafx/internal/channels/533538623/items/item1/purchase', headers: dimafxHeaders(), body: bitsBody({ transactionID: tx, userID, sku }) });
    const { spool } = await spoolWith(t, [purchase('tx-1'), purchase('tx-1'), purchase('tx-other'), purchase('tx-1', '77'), purchase('tx-boom', '42', 'boom')]);
    const consumer = createAppConsumer({ dimafx: { postPurchase: dispatcher.postPurchase } });
    const run = await replaySpool({ spool, consumer, verify });
    assert.deepEqual({ applied: run.applied, unresolved: run.unresolved, remaining: run.remaining }, { applied: 1, unresolved: 1, remaining: 2 });
    assert.deepEqual(run.stopped, { reason: 'consumer', seq: run.stopped.seq, detail: 'route-500' });
    assert.ok(seen.every((s) => s.token === DIMAFX_TOKEN && s.path === '/extensions/dimafx/internal/channels/533538623/items/item1/purchase'));
    const reasons = openItems(await readLedger(spool.dir)).map((i) => i.reason).sort();
    assert.deepEqual(reasons, ['receipt-conflict', 'receipt-conflict'], 'route conflict + receiver conflict file');
    // A second run: tx-1 is not re-sent (moved), the route conflict stays unresolved, the 500 still stops.
    const again = await replaySpool({ spool, consumer, verify });
    assert.equal(again.applied + again.duplicates, 0);
    assert.equal(again.stopped.detail, 'route-500');
});

test('purchase answers are read strictly; receipt envelopes that disagree are never posted', async () => {
    assert.equal(classifyPurchaseResponse({ status: 200, body: { error: false, data: { madeGood: { credits: 5 } } } }).outcome, 'applied');
    assert.equal(classifyPurchaseResponse({ status: 200, body: { error: false, data: { duplicate: true } } }).outcome, 'duplicate');
    assert.equal(classifyPurchaseResponse({ status: 409, body: {} }).reason, 'receipt-conflict');
    assert.equal(classifyPurchaseResponse({ status: 404, body: {} }).reason, 'route-404');
    for (const status of [200, 401, 403, 429, 500, 503]) {
        if (status === 200) { assert.throws(() => classifyPurchaseResponse({ status, body: { error: true } })); continue; }
        assert.throws(() => classifyPurchaseResponse({ status, body: { message: 'DimaFX purchase is being recovered; retry this receipt' } }), (e) => /^route/.test(e.replayReason));
    }
    let posted = 0;
    const consumer = createAppConsumer({ dimafx: { postPurchase: async () => { posted += 1; return { status: 200, body: { error: false, data: {} } }; } } });
    const body = Buffer.from(bitsBody({ transactionID: 'tx-a', userID: '42' }));
    const base = { source: 'dimafx', kind: 'bits-purchase', providerId: 'tx-a', binding: { channelID: '533538623', userID: '42' }, meta: { channelID: '533538623', itemID: 'item1', transactionID: 'tx-a' }, rawBody: body };
    assert.equal(await consumer.apply(base), 'applied');
    for (const changed of [{ providerId: 'tx-b' }, { binding: { channelID: '533538623', userID: '43' } }, { meta: { ...base.meta, channelID: '1' } }, { kind: 'other' }]) {
        assert.equal((await consumer.apply({ ...base, ...changed })).reason, 'receipt-mismatch');
    }
    assert.equal(posted, 1);
});

const primary = { isWritablePrimary: true, setName: 'rs0', primary: '10.10.0.21:27017', me: '10.10.0.21:27017', hosts: ['10.10.0.21:27017'] };

test('authority: URI, hello and the pinned replay target must all agree', async (t) => {
    const remote = 'mongodb://app:pw@10.10.0.21:27017/domdimabot?replicaSet=rs0&tls=true&authSource=admin';
    assert.deepEqual(checkUriForAuthority({ uri: remote, authority: 'remote', expectHost: '10.10.0.21:27017' }), { host: '10.10.0.21:27017', db: 'domdimabot' });
    const bad = [
        [remote + '&tlsCAFile=/ca.pem?x=1&tlsInsecure=true', 'remote'], [remote + '#fragment', 'remote'],
        [remote + '&TLSINSECURE=true', 'remote'], [remote + '&ssl=false', 'remote'], [remote + '&tls=false', 'remote'],
        [remote, 'local'], [remote, 'other'], [remote.replace('tls=true', 'tls=false'), 'remote'], [remote.replace('replicaSet=rs0&', ''), 'remote'],
        [remote + '&tlsAllowInvalidCertificates=true', 'remote'], [remote.replace('/domdimabot', '/openclaw'), 'remote'],
        [remote.replace('10.10.0.21', '10.10.0.22'), 'remote'], ['mongodb+srv://h/domdimabot', 'remote'], [remote + '&directConnection=true', 'remote']
    ];
    for (const [uri, authority] of bad) assert.throws(() => checkUriForAuthority({ uri, authority, expectHost: '10.10.0.21:27017' }), OperatorError, `${authority} ${uri.replace(/pw/, '*')}`);
    assert.doesNotThrow(() => checkUriForAuthority({ uri: 'mongodb://mongodb:27017/domdimabot', authority: 'local', expectHost: 'mongodb:27017' }));

    const fakeMongoose = (hello, databaseName = 'domdimabot') => {
        const calls = { set: {}, connect: null, disconnected: false };
        return { calls, set: (k, v) => { calls.set[k] = v; }, connect: async (_uri, options) => { calls.connect = options; },
            connection: { db: { databaseName, admin: () => ({ command: async () => hello }) } }, disconnect: async () => { calls.disconnected = true; } };
    };
    const ok = fakeMongoose(primary);
    assert.equal((await connectChosenDatabase({ mongoose: ok, uri: remote, authority: 'remote', expectHost: '10.10.0.21:27017' })).setName, 'rs0');
    assert.deepEqual([ok.calls.set.autoIndex, ok.calls.set.autoCreate, ok.calls.connect.autoIndex, ok.calls.connect.autoCreate], [false, false, false, false]);
    for (const [hello, authority, uri, host] of [[{ ...primary, me: 'other' }, 'remote', remote, '10.10.0.21:27017'], [{ isWritablePrimary: true }, 'remote', remote, '10.10.0.21:27017'], [{ isWritablePrimary: false, setName: 'rs0' }, 'remote', remote, '10.10.0.21:27017'],
        [{ isWritablePrimary: true, setName: 'rs0' }, 'local', 'mongodb://mongodb:27017/domdimabot', 'mongodb:27017']]) {
        const m = fakeMongoose(hello);
        await assert.rejects(connectChosenDatabase({ mongoose: m, uri, authority, expectHost: host }), OperatorError);
        assert.equal(m.calls.disconnected, true);
    }
    const dir = await tempDir(t);
    await claimReplayAuthority({ dir, authority: 'remote', host: '10.10.0.21:27017', db: 'domdimabot' });
    await claimReplayAuthority({ dir, authority: 'remote', host: '10.10.0.21:27017', db: 'domdimabot' });
    await assert.rejects(claimReplayAuthority({ dir, authority: 'local', host: 'mongodb:27017', db: 'domdimabot' }), OperatorError);
    assert.match(safeErrorText(new Error('mongodb://app:pw@host failed')), /^Error \(details withheld/);
    assert.equal(safeErrorText(new OperatorError('fine')), 'fine');
});

test('private network: explicit, remote rs0 domdimabot only, no TLS options, pinned per spool', async (t) => {
    const priv = 'mongodb://app:pw@10.10.0.21:27017/domdimabot?authSource=admin&replicaSet=rs0';
    const tlsUri = priv + '&tls=true';
    const host = '10.10.0.21:27017';
    assert.deepEqual(checkUriForAuthority({ uri: priv, authority: 'remote', expectHost: host, privateNetwork: true }), { host, db: 'domdimabot' });
    // TLS stays the default: the private URI without the explicit choice is refused, and vice versa.
    assert.throws(() => checkUriForAuthority({ uri: priv, authority: 'remote', expectHost: host }), /tls=true/);
    assert.throws(() => checkUriForAuthority({ uri: tlsUri, authority: 'remote', expectHost: host, privateNetwork: true }), /Transport mismatch/);
    assert.doesNotThrow(() => checkUriForAuthority({ uri: tlsUri, authority: 'remote', expectHost: host }));
    const bad = [
        [priv + '&tls=false'], [priv + '&ssl=false'], [priv + '&tlsCAFile=/ca.pem'], [priv + '&tlsInsecure=true'], [priv + '&directConnection=true'],
        [priv.replace('&replicaSet=rs0', '')], [priv.replace('rs0', 'rs1')], [priv.replace('/domdimabot', '/openclaw')],
        [priv.replace('authSource=admin&', '')], [priv.replace('authSource=admin', 'authSource=domdimabot')], [priv.replace('authSource=admin', 'authSource=')],
        [priv + '&authSource=admin'], [priv.replace('authSource', 'authsource')], [priv + '&authsource=admin'],
        [priv.replace('10.10.0.21', '10.10.0.22'), '10.10.0.22:27017'], [priv.replace('10.10.0.21:27017', '10.10.0.21:27018'), '10.10.0.21:27018'],
        ['mongodb://mongodb:27017/domdimabot', 'mongodb:27017', 'local'], [priv, host, 'local']
    ];
    for (const [uri, expectHost = host, authority = 'remote'] of bad) {
        assert.throws(() => checkUriForAuthority({ uri, authority, expectHost, privateNetwork: true }), OperatorError, `${authority} ${uri.replace(/pw/, '*')}`);
    }
    assert.throws(() => checkUriForAuthority({ uri: priv.replace('/domdimabot', '/other'), authority: 'remote', expectHost: host, dbName: 'other', privateNetwork: true }), /domdimabot/);
    assert.throws(() => checkUriForAuthority({ uri: priv, authority: 'remote', expectHost: host, privateNetwork: 'true' }), OperatorError);

    // hello guards are unchanged for the private transport.
    const fake = (hello) => ({ set() {}, connect: async () => {}, disconnect: async () => {}, connection: { db: { databaseName: 'domdimabot', admin: () => ({ command: async () => hello }) } } });
    assert.equal((await connectChosenDatabase({ mongoose: fake(primary), uri: priv, authority: 'remote', expectHost: host, privateNetwork: true })).setName, 'rs0');
    for (const hello of [{ ...primary, me: 'other:27017' }, { ...primary, setName: 'rs1' }, { ...primary, isWritablePrimary: false }, { ...primary, hosts: [host, '10.10.0.22:27017'] }]) {
        await assert.rejects(connectChosenDatabase({ mongoose: fake(hello), uri: priv, authority: 'remote', expectHost: host, privateNetwork: true }), OperatorError);
    }
    await assert.rejects(connectChosenDatabase({ mongoose: fake(primary), uri: priv, authority: 'remote', expectHost: host }), OperatorError);

    // The spool pins the transport with the database; a record from before the option means TLS.
    const dir = await tempDir(t);
    await claimReplayAuthority({ dir, authority: 'remote', host, db: 'domdimabot', privateNetwork: true });
    await claimReplayAuthority({ dir, authority: 'remote', host, db: 'domdimabot', privateNetwork: true });
    await assert.rejects(claimReplayAuthority({ dir, authority: 'remote', host, db: 'domdimabot' }), /Transport mismatch/);
    const legacy = await tempDir(t);
    await fs.writeFile(path.join(legacy, 'replay-authority.json'), JSON.stringify({ authority: 'remote', host, db: 'domdimabot', at: new Date().toISOString() }));
    await claimReplayAuthority({ dir: legacy, authority: 'remote', host, db: 'domdimabot' });
    await assert.rejects(claimReplayAuthority({ dir: legacy, authority: 'remote', host, db: 'domdimabot', privateNetwork: true }), /Transport mismatch/);
    const tlsDir = await tempDir(t);
    await claimReplayAuthority({ dir: tlsDir, authority: 'remote', host, db: 'domdimabot' });
    assert.equal(JSON.parse(await fs.readFile(path.join(tlsDir, 'replay-authority.json'), 'utf8')).privateNetwork, false);
    await assert.rejects(claimReplayAuthority({ dir: tlsDir, authority: 'remote', host, db: 'domdimabot', privateNetwork: true }), /Transport mismatch/);
});

test('replay CLI: --private-network is a flag for replay and reconcile-extension only, never repeated', async () => {
    const { spawnSync } = await import('node:child_process');
    const bin = new URL('../bin/replay.mjs', import.meta.url).pathname;
    const run = (...args) => spawnSync(process.execPath, [bin, ...args], { encoding: 'utf8', env: { PATH: process.env.PATH } });
    for (const args of [['open-items', '--private-network'], ['handoff', '--private-network'], ['replay', '--private-network', '--private-network']]) {
        const r = run(...args);
        assert.equal(r.status, 1, args.join(' '));
        assert.match(r.stderr, /Unknown or repeated option/);
    }
    const dry = run('reconcile-extension', '--private-network', '--spool', '/nonexistent');
    assert.equal(dry.status, 1);
    assert.match(dry.stderr, /--private-network needs --apply-credits/);
});

test('journal unique indexes are required exactly (read-only check before any replay write)', async () => {
    const good = [{ key: { _id: 1 } }, { key: { eventKey: 1 }, unique: true }, { key: { source: 1, sourceEventId: 1, type: 1 }, unique: true }];
    assert.deepEqual(checkJournalIndexes(good), []);
    const variants = {
        missing: [good[0], good[2]],
        notUnique: [good[0], { key: { eventKey: 1 } }, good[2]],
        partial: [good[0], { ...good[1], partialFilterExpression: { eventKey: { $exists: true } } }, good[2]],
        reordered: [good[0], good[1], { key: { sourceEventId: 1, source: 1, type: 1 }, unique: true }],
        collation: [good[0], good[1], { ...good[2], collation: { locale: 'en', strength: 2 } }],
        hidden: [good[0], { ...good[1], hidden: true }, good[2]],
        descending: [good[0], { key: { eventKey: -1 }, unique: true }, good[2]]
    };
    for (const [name, indexes] of Object.entries(variants)) assert.equal(checkJournalIndexes(indexes).length, 1, name);
    const hello = primary;
    let disconnected = false;
    const mongoose = { set() {}, connect: async () => {}, disconnect: async () => { disconnected = true; },
        connection: { db: { databaseName: 'domdimabot', admin: () => ({ command: async () => hello }) } } };
    const uri = 'mongodb://10.10.0.21:27017/domdimabot?replicaSet=rs0&tls=true';
    await assert.rejects(connectChosenDatabase({ mongoose, uri, authority: 'remote', expectHost: '10.10.0.21:27017', journalCollection: { indexes: async () => variants.missing } }), /eventKey/);
    assert.equal(disconnected, true);
    await assert.rejects(connectChosenDatabase({ mongoose, uri, authority: 'remote', expectHost: '10.10.0.21:27017', journalCollection: { indexes: async () => { throw new Error('ns not found'); } } }), OperatorError);
    assert.equal((await connectChosenDatabase({ mongoose, uri, authority: 'remote', expectHost: '10.10.0.21:27017', journalCollection: { indexes: async () => good } })).setName, 'rs0');
});
