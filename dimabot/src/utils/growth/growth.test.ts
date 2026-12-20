import assert from 'node:assert/strict';
import { createHmac } from 'node:crypto';
import { test } from 'node:test';
import {
    countCodePoints, createGrowthClient, createGrowthIds, GrowthEraseError, GrowthValidationError,
    growthConfigFromEnv, serializeEvent, type GrowthClientConfig, type GrowthEvent,
} from './index.js';

const HMAC = 'h'.repeat(32);
const CONFIG: GrowthClientConfig = {
    url: 'http://dima-growth:3212', ingestKey: 'i'.repeat(32), hmacKey: HMAC, eraseKey: 'e'.repeat(32),
    flushIntervalMs: 60_000, retryBaseMs: 0,
};
const ids = createGrowthIds(HMAC);
const REF = (n: number) => n.toString(16).padStart(64, '0');
const AT = '2026-12-13T10:00:00Z';
let seq = 0;

function moduleUsed(over: Record<string, unknown> = {}): GrowthEvent {
    return {
        type: 'module_used', event_id: ids.eventId({ type: 'module_used', receipt: `r${++seq}` }),
        occurred_at: AT, platform: 'twitch', channel_ref: REF(1), scope: 'authorized', module: 'commands', ...over,
    } as GrowthEvent;
}

interface Call { url: string; init: RequestInit; events: Record<string, unknown>[] }
function mockFetch(statusFor: (call: Call, n: number) => number | Error) {
    const calls: Call[] = [];
    const fetch = (async (url: string, init: RequestInit) => {
        const call: Call = { url, init, events: init.body ? JSON.parse(String(init.body)).events : [] };
        calls.push(call);
        const s = statusFor(call, calls.length);
        if (s instanceof Error) throw s;
        return new Response(s === 200 && init.method === 'DELETE' ? '{"erased":true}' : null, { status: s });
    }) as unknown as typeof globalThis.fetch;
    return { fetch, calls };
}

// --- refs and event IDs --------------------------------------------------

test('refs use domain-separated, length-framed HMAC-SHA256', () => {
    const frame = (parts: string[]) => Buffer.concat(parts.flatMap((p) => {
        const b = Buffer.from(p, 'utf8'); const h = Buffer.alloc(5); h[0] = 1; h.writeUInt32BE(b.length, 1); return [h, b];
    }));
    const expected = createHmac('sha256', HMAC).update(frame(['dima-growth/v1/channel', 'twitch', '533538623'])).digest('hex');
    assert.equal(ids.channelRef('twitch', '533538623'), expected);
    assert.match(ids.creatorRef('user-1'), /^[0-9a-f]{64}$/);
    assert.notEqual(ids.channelRef('twitch', '1'), ids.channelRef('kick', '1'));
    assert.notEqual(ids.creatorRef('1'), ids.anonRef('1'));
    // framing: ("ab","c") and ("a","bc") never collide
    assert.notEqual(ids.streamRef('twitch', 'ab', 'c'), ids.streamRef('twitch', 'a', 'bc'));
    assert.notEqual(createGrowthIds('k'.repeat(32)).creatorRef('1'), ids.creatorRef('1'));
});

test('event IDs are stable 32-hex values bound to type, channel, stream and receipt', () => {
    const base = { type: 'module_used', platform: 'twitch', channelId: '1', streamId: '9', receipt: 'msg-1' } as const;
    const id = ids.eventId(base);
    assert.match(id, /^[0-9a-f]{32}$/);
    assert.equal(ids.eventId({ ...base }), id);
    for (const change of [{ type: 'signup' }, { platform: 'kick' }, { channelId: '2' }, { streamId: '8' }, { receipt: 'msg-2' }] as const) {
        assert.notEqual(ids.eventId({ ...base, ...change }), id);
    }
    assert.notEqual(ids.eventId({ type: 'visit', receipt: 'x' }), ids.eventId({ type: 'visit', platform: 'twitch', channelId: 'x', receipt: 'x' }));
    assert.equal(ids.streamEndedEventId('twitch', '1', '9'), ids.streamEndedEventId('twitch', '1', '9'));
    assert.notEqual(ids.streamEndedEventId('twitch', '1', '9'), ids.streamEndedEventId('twitch', '1', '10'));
});

test('invalid raw inputs and keys are rejected', () => {
    assert.throws(() => createGrowthIds('short'), GrowthValidationError);
    for (const bad of ['', ' 1', '1\n', 'a\uD800', 'x'.repeat(513), 5 as unknown as string]) {
        assert.throws(() => ids.creatorRef(bad), GrowthValidationError);
    }
    assert.throws(() => ids.channelRef('youtube' as 'twitch', '1'), GrowthValidationError);
    assert.throws(() => ids.eventId({ type: 'visit', streamId: '1', receipt: 'r' }), GrowthValidationError);
    assert.throws(() => ids.eventId({ type: 'nope' as 'visit', receipt: 'r' }), GrowthValidationError);
});

// --- serialization -------------------------------------------------------

test('serializes the existing Go shapes with a whitelist', () => {
    const visit = serializeEvent({ type: 'visit', event_id: 'a'.repeat(32), occurred_at: new Date(AT), anon_ref: REF(2), source: 'docs', campaign: 'navidad-2026' });
    assert.deepEqual(visit, { event_id: 'a'.repeat(32), occurred_at: '2026-12-13T10:00:00.000Z', type: 'visit', anon_ref: REF(2), source: 'docs', campaign: 'navidad-2026' });
    assert.ok(Object.isFrozen(visit));
    assert.deepEqual(Object.keys(serializeEvent({ type: 'link', event_id: 'b'.repeat(32), occurred_at: AT, anon_ref: REF(2), creator_ref: REF(3) })),
        ['event_id', 'occurred_at', 'type', 'anon_ref', 'creator_ref']);
    serializeEvent({ type: 'signup', event_id: 'c'.repeat(32), occurred_at: AT, creator_ref: REF(3) });
    assert.equal(serializeEvent(moduleUsed({ count: 3, stream_ref: REF(4) })).count, 3);
});

test('rejects unknown fields, bad values, lone surrogates and cross-type fields', () => {
    const bad: Array<Record<string, unknown>> = [
        { metadata: { x: 1 } },
        { username: 'someone' },
        { count: 0 }, { count: 1.5 }, { count: '2' }, { count: 1_000_001 },
        { channel_ref: REF(10).toUpperCase() },
        { platform: 'youtube' }, { scope: 'x' }, { module: 'nope' },
        { event_id: 'A'.repeat(32) }, { occurred_at: '13/12/2026' }, { occurred_at: new Date(NaN) },
        { stream_seconds: 10 },
    ];
    for (const over of bad) assert.throws(() => serializeEvent(moduleUsed(over)), GrowthValidationError, JSON.stringify(over));
    for (const campaign of ['Navidad', 'a b', 'x\uDC00', 'https-x.com/', '-a', 'a--b', 'a'.repeat(65)]) {
        assert.throws(() => serializeEvent({ type: 'visit', event_id: 'a'.repeat(32), occurred_at: AT, anon_ref: REF(2), source: 'docs', campaign }), GrowthValidationError);
    }
    assert.throws(() => serializeEvent({ type: 'signup', event_id: 'a'.repeat(32), occurred_at: AT } as GrowthEvent), /creator_ref: required/);
});

test('module-specific fields are strict and tied to their module', () => {
    assert.equal(serializeEvent(moduleUsed({ command_kind: 'built_in' })).command_kind, 'built_in');
    assert.throws(() => serializeEvent(moduleUsed({ command_kind: 'other' })));
    assert.throws(() => serializeEvent(moduleUsed({ tts_characters: 5 })), /only allowed for module tts/);

    const tts = serializeEvent(moduleUsed({ module: 'tts', tts_characters: countCodePoints('héllo 👋'), voice_tier: 'ai' }));
    assert.equal(tts.tts_characters, 7);
    assert.throws(() => countCodePoints('a\uD83D'), GrowthValidationError);
    for (const n of [0, 1_000_001, 2.5]) assert.throws(() => serializeEvent(moduleUsed({ module: 'tts', tts_characters: n })));
    assert.equal(serializeEvent(moduleUsed({ module: 'tts', voice_tier: 'quality' })).voice_tier, 'quality');
    assert.throws(() => serializeEvent(moduleUsed({ module: 'tts', voice_tier: 'minimax' })), GrowthValidationError);
    assert.throws(() => serializeEvent(moduleUsed({ voice_tier: 'quality' })), /only allowed for module tts/);

    assert.equal(serializeEvent(moduleUsed({ module: 'overlays', overlay_seconds: 86_400 })).overlay_seconds, 86_400);
    assert.throws(() => serializeEvent(moduleUsed({ module: 'overlays', overlay_seconds: 86_401 })));
});

test('moderation: generic legacy event or a complete applied tuple with count 1', () => {
    serializeEvent(moduleUsed({ module: 'moderation', count: 4 }));
    const tuple = { module: 'moderation', action: 'timeout', reason: 'spam', initiator: 'automatic', outcome: 'applied' };
    assert.equal(serializeEvent(moduleUsed(tuple)).reason, 'spam');
    serializeEvent(moduleUsed({ ...tuple, count: 1 }));
    assert.throws(() => serializeEvent(moduleUsed({ ...tuple, count: 2 })), /count: must be 1/);
    assert.throws(() => serializeEvent(moduleUsed({ ...tuple, outcome: undefined })), /together/);
    for (const outcome of ['already_banned', 'failed', 'unknown']) assert.throws(() => serializeEvent(moduleUsed({ ...tuple, outcome })));
    assert.throws(() => serializeEvent(moduleUsed({ ...tuple, reason: 'mean' })));
    assert.throws(() => serializeEvent(moduleUsed({ ...tuple, module: 'commands' })), /only allowed for module moderation/);
});

test('stream_ended has its own strict shape', () => {
    const ev = {
        type: 'stream_ended', event_id: ids.streamEndedEventId('kick', '7', 's1'), occurred_at: AT,
        platform: 'kick', channel_ref: ids.channelRef('kick', '7'), stream_ref: ids.streamRef('kick', '7', 's1'),
        scope: 'ecosystem', creator_ref: REF(3), stream_seconds: 3600,
    } as const;
    assert.equal(serializeEvent(ev).stream_seconds, 3600);
    assert.throws(() => serializeEvent({ ...ev, stream_seconds: 604_801 }));
    assert.throws(() => serializeEvent({ ...ev, count: 1 } as GrowthEvent), /count: not allowed/);
    assert.throws(() => serializeEvent({ ...ev, module: 'tts' } as GrowthEvent), /module: not allowed/);
    assert.throws(() => serializeEvent({ ...ev, stream_ref: undefined } as unknown as GrowthEvent), /stream_ref: required/);
});

// --- client --------------------------------------------------------------

test('config is validated and keys must be distinct', () => {
    assert.throws(() => createGrowthClient({ ...CONFIG, url: 'ftp://x' }));
    assert.throws(() => createGrowthClient({ ...CONFIG, url: 'http://u:p@x' }));
    assert.throws(() => createGrowthClient({ ...CONFIG, ingestKey: 'short' }));
    assert.throws(() => createGrowthClient({ ...CONFIG, eraseKey: CONFIG.ingestKey }), /distinct/);
    assert.throws(() => createGrowthClient({ ...CONFIG, hmacKey: CONFIG.ingestKey }), /distinct/);
    assert.equal(growthConfigFromEnv({ GROWTH_URL: 'http://x' }), null);
    assert.deepEqual(growthConfigFromEnv({ GROWTH_URL: 'http://x', GROWTH_INGEST_KEY: 'a', GROWTH_HMAC_KEY: 'b', GROWTH_ERASE_KEY: '' }),
        { url: 'http://x', ingestKey: 'a', hmacKey: 'b', eraseKey: undefined });
});

test('submit is synchronous, never throws and snapshots the event', async () => {
    const { fetch, calls } = mockFetch(() => 200);
    const client = createGrowthClient(CONFIG, { fetch });
    const ev = moduleUsed({ count: 2 });
    assert.ok(ev.type === "module_used");
    assert.equal(client.submit(ev), true);
    ev.count = 999; // later mutation must not leak into the queued event
    assert.equal(client.submit({ nonsense: true } as unknown as GrowthEvent), false);
    assert.equal(client.submit(null as unknown as GrowthEvent), false);
    const report = await client.flush(1000);
    assert.equal(report.sent, 1);
    assert.equal(report.rejectedInvalid, 2);
    assert.equal(calls[0].url, 'http://dima-growth:3212/v1/events');
    assert.equal((calls[0].init.headers as Record<string, string>).authorization, `Bearer ${CONFIG.ingestKey}`);
    assert.equal(calls[0].init.redirect, 'manual');
    assert.equal(calls[0].events[0].count, 2);
    await client.close(100);
    assert.equal(client.submit(moduleUsed()), false);
});

test('batches hold at most 100 events and 64 KiB', async () => {
    const { fetch, calls } = mockFetch(() => 200);
    const client = createGrowthClient(CONFIG, { fetch });
    for (let i = 0; i < 250; i++) client.submit(moduleUsed());
    const report = await client.flush(1000);
    assert.deepEqual(calls.map((c) => c.events.length), [100, 100, 50]);
    for (const c of calls) assert.ok(Buffer.byteLength(String(c.init.body)) <= 64 * 1024);
    assert.equal(report.sent, 250);
    assert.equal(report.queued, 0);
    await client.close(10);
});

test('400/409/413 split the batch to isolate the poison event', async () => {
    const { fetch, calls } = mockFetch((call) => (call.events.some((e) => e.count === 13) ? 409 : 200));
    const client = createGrowthClient(CONFIG, { fetch });
    for (let i = 1; i <= 8; i++) client.submit(moduleUsed({ count: i + 10 }));
    const report = await client.flush(1000);
    assert.equal(report.sent, 7);
    assert.equal(report.rejectedByServer, 1);
    assert.deepEqual(calls.map((c) => c.events.length), [8, 4, 2, 2, 1, 1, 4]);
    await client.close(10);
});

test('transient failures retry with a cap, then requeue, then drop after maxAttempts', async () => {
    const { fetch, calls } = mockFetch((_c, n) => (n <= 2 ? 503 : 200));
    const client = createGrowthClient({ ...CONFIG, maxRetries: 2 }, { fetch });
    client.submit(moduleUsed());
    const r1 = await client.flush(1000);
    assert.equal(r1.sent, 1);
    assert.equal(r1.retries, 2);
    assert.equal(calls.length, 3);
    await client.close(10);

    const down = mockFetch(() => new TypeError('connect ECONNREFUSED'));
    const c2 = createGrowthClient({ ...CONFIG, maxRetries: 1, maxAttempts: 3 }, { fetch: down.fetch });
    c2.submit(moduleUsed());
    const a = await c2.flush(1000);
    assert.equal(a.queued, 1);
    assert.equal(a.lastError, 'network');
    const b = await c2.flush(1000);
    assert.equal(b.queued, 0);
    assert.equal(b.droppedRetries, 1);
    assert.equal(down.calls.length, 3);
    await c2.close(10);
});

test('auth failures stop delivery; redirects and other 4xx drop them as failed', async () => {
    const auth = mockFetch(() => 401);
    const c1 = createGrowthClient(CONFIG, { fetch: auth.fetch });
    c1.submit(moduleUsed());
    const r = await c1.flush(1000);
    assert.equal(r.queued, 0);
    assert.equal(r.failed, 1);
    assert.equal(c1.submit(moduleUsed()), false);
    assert.equal(r.lastError, 'unauthorized');
    assert.equal(auth.calls.length, 1);
    await c1.close(10);

    const redirect = mockFetch(() => 307);
    const c2 = createGrowthClient(CONFIG, { fetch: redirect.fetch });
    c2.submit(moduleUsed());
    const r2 = await c2.flush(1000);
    assert.equal(r2.failed, 1);
    assert.equal(r2.lastError, 'http_307');
    await c2.close(10);
});

test('bounded queue drops overflow and flushes are serialized', async () => {
    let active = 0, peak = 0;
    const fetch = (async () => {
        active++; peak = Math.max(peak, active);
        await new Promise((r) => setTimeout(r, 5));
        active--;
        return new Response(null, { status: 200 });
    }) as unknown as typeof globalThis.fetch;
    const client = createGrowthClient({ ...CONFIG, maxQueue: 3 }, { fetch });
    for (let i = 0; i < 5; i++) client.submit(moduleUsed());
    assert.equal(client.stats().droppedQueueFull, 2);
    const [a, b] = await Promise.all([client.flush(1000), client.flush(1000)]);
    assert.equal(peak, 1);
    assert.equal(b.sent, 3);
    assert.equal(a.sent, 3);
    await client.close(10);
});

test('eraseCreator drops pending events, sends a DELETE and fails closed', async () => {
    const creator = ids.creatorRef('user-1');
    const { fetch, calls } = mockFetch(() => 200);
    const client = createGrowthClient(CONFIG, { fetch });
    client.submit(moduleUsed({ creator_ref: creator }));
    client.submit(moduleUsed({ creator_ref: REF(9) }));
    await client.eraseCreator(creator);
    const del = calls[0];
    assert.equal(del.url, 'http://dima-growth:3212/v1/creator');
    assert.equal(del.init.method, 'DELETE');
    assert.deepEqual(del.init.headers, { authorization: `Bearer ${CONFIG.eraseKey}`, 'x-creator-ref': creator });
    assert.equal(client.stats().droppedErased, 1);
    assert.equal(client.submit(moduleUsed({ creator_ref: creator })), false);
    const report = await client.flush(1000);
    assert.equal(report.sent, 1);
    assert.equal(calls[1].events[0].creator_ref, REF(9));
    await client.eraseCreator(creator); // idempotent
    await client.close(10);

    const failing = createGrowthClient(CONFIG, { fetch: mockFetch(() => 500).fetch });
    await assert.rejects(failing.eraseCreator(creator), (e: unknown) => e instanceof GrowthEraseError && e.code === 'http_500');
    await assert.rejects(failing.eraseCreator('nope'), GrowthEraseError);
    const noKey = createGrowthClient({ ...CONFIG, eraseKey: undefined }, { fetch });
    await assert.rejects(noKey.eraseCreator(creator), /erase_key_missing/);
    await failing.close(10);
    await noKey.close(10);
});

test('nothing in the stats or errors carries secrets or values', async () => {
    const client = createGrowthClient(CONFIG, { fetch: mockFetch(() => 401).fetch });
    client.submit(moduleUsed());
    const text = JSON.stringify(await client.close(100));
    for (const secret of [CONFIG.ingestKey, CONFIG.hmacKey, CONFIG.eraseKey!]) assert.ok(!text.includes(secret));
    try { serializeEvent(moduleUsed({ channel_ref: 'secret-raw-id' })); } catch (e) { assert.ok(!(e as Error).message.includes('secret-raw-id')); }
});

test('erasure requires an acknowledgment and retries only transient failures', async () => {
    const transport = mockFetch((_, n) => n === 1 ? 503 : 200);
    const client = createGrowthClient(CONFIG, transport);
    await client.eraseCreator(REF(7));
    assert.equal(transport.calls.length, 2);
    const bad = createGrowthClient(CONFIG, { fetch: async () => new Response('{}') });
    await assert.rejects(bad.eraseCreator(REF(8)), /invalid_response/);
});

test('a short close does not wait indefinitely behind a prior delivery', async () => {
    const pending = Promise.withResolvers<Response>();
    const client = createGrowthClient(CONFIG, { fetch: () => pending.promise });
    client.submit(moduleUsed());
    const first = client.flush();
    const report = await client.close(15);
    assert.ok(report.timedOut);
    pending.resolve(new Response(null, { status: 200 }));
    assert.equal((await first).sent, 1);
});

test('erasing a queued signup also drops its linked visitor and ignores later replays', async () => {
    const transport = mockFetch(() => 200);
    const client = createGrowthClient(CONFIG, transport);
    const anon_ref = REF(13), creator_ref = REF(14);
    const visit = { type: 'visit', event_id: 'a'.repeat(32), occurred_at: AT, anon_ref, source: 'direct' } as const;
    assert.ok(client.submit(visit));
    assert.ok(client.submit({ type: 'signup', event_id: 'b'.repeat(32), occurred_at: AT, anon_ref, creator_ref }));
    await client.eraseCreator(creator_ref);
    assert.equal(client.submit(visit), false);
    assert.equal((await client.close()).droppedErased, 3);
    assert.deepEqual(transport.calls.map(c => c.init.method), ['DELETE']);
});

test('splitting a 100-event conflict preserves healthy siblings through a transient failure', async () => {
    let transient = true;
    const transport = mockFetch(({ events }) => {
        if (events.some(e => e.count === 1)) return 409;
        if (transient && events.length === 1 && events[0].count === 2) {
            transient = false;
            return 503;
        }
        return 200;
    });
    const client = createGrowthClient(CONFIG, transport);
    for (let count = 1; count <= 100; count++) client.submit(moduleUsed({ count }));
    const result = await client.close(2000);
    assert.equal(transient, false);
    assert.equal(result.droppedRetries, 0);
    assert.equal(result.sent, 99);
    assert.equal(result.rejectedByServer, 1);
});

test('failed erasure allows future activity for the creator and linked visitor', async () => {
    const client = createGrowthClient(CONFIG, mockFetch(({ init }) => init.method === 'DELETE' ? 401 : 200));
    const anon_ref = REF(12), creator_ref = REF(13);
    const visit = { type: 'visit', event_id: 'a'.repeat(32), occurred_at: AT, anon_ref, source: 'direct' } as const;
    client.submit({ type: 'signup', event_id: 'b'.repeat(32), occurred_at: AT, creator_ref, anon_ref });
    await assert.rejects(client.eraseCreator(creator_ref), /http_401/);
    assert.ok(client.submit(moduleUsed({ creator_ref })));
    assert.ok(client.submit(visit));
    assert.equal((await client.close()).sent, 2);
});

test('TTS measurements keep input and meter separate and cannot claim offer eligibility', () => {
    const details = { module: 'tts', input_origin: 'twitch', credits_spent: 5, measured_by: 'provider', tts_characters: 3 };
    assert.equal(serializeEvent(moduleUsed(details)).measured_by, 'provider');
    for (const bad of [{ input_origin: 'kick' }, { tts_characters: undefined }, { measured_by: 'platform' },
        { module: 'commands' }, { credits_spent: 0.1 }, { purpose: 'same_product_offers' }]) {
        assert.throws(() => serializeEvent(moduleUsed({ ...details, ...bad })), GrowthValidationError);
    }
});

test('one client accepts only the actions assigned to its credential', async () => {
    const action = { type: 'product_action', creator_ref: REF(2), product_action: 'command_saved', occurred_at: AT,
        event_id: ids.eventId({ type: 'product_action', receipt: 'save' }) } as const;
    assert.throws(() => serializeEvent({ ...action, channel_ref: REF(1) } as GrowthEvent), GrowthValidationError);
    for (const role of ['runtime', 'product', 'business'] as const) {
        const { fetch, calls } = mockFetch(() => 200);
        const client = createGrowthClient({ ...CONFIG, role }, { fetch });
        assert.equal(client.submit(moduleUsed()), role === 'runtime');
        assert.equal(client.submit(action), role === 'product');
        assert.equal(client.submit({ ...action, product_action: 'credit_pack_purchased' }), role === 'business');
        assert.equal((await client.close()).sent, 1);
        assert.equal(calls[0].url.endsWith('/v1/' + (role === 'runtime' ? '' : role + '-') + 'events'), true);
    }
});
