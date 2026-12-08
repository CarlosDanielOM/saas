import assert from 'node:assert/strict';
import crypto from 'node:crypto';
import type { AddressInfo } from 'node:net';
import test, { mock } from 'node:test';
import { Types } from 'mongoose';
import type { JournalDomainEventInput } from '../domain_events/domain_event.types.js';
import { flushActivityLog, setActivityLogSinkForTests } from '../utils/activity_log.js';
import type { IActivityLog } from '../schemas/activity_log.schema.js';

setActivityLogSinkForTests(async () => undefined);

const SECRET = 'eventsub-test-secret';
mock.module('../utils/databases/dragonfly.database.js', { namedExports: {
    getDragonflyClient: async () => ({ set: async () => 'OK' })
} });
// Raid configuration eligibility is a separate database-backed boundary. These
// transport/journal fixtures cover already-eligible incoming notifications.
let raidLookupFails = false;
mock.module('../utils/raid_subscriptions.js', { namedExports: {
    acceptsRaidNotification: async () => {
        if (raidLookupFails) throw new Error('raid lookup is down');
        return true;
    }
} });

function signedHeaders(body: string, options?: {
    messageId?: string;
    messageTimestamp?: string;
    messageType?: string;
    signature?: string;
}): Record<string, string> {
    const messageId = options?.messageId ?? 'message-1';
    const messageTimestamp = options?.messageTimestamp ?? new Date().toISOString();
    const signature = options?.signature ?? `sha256=${crypto.createHmac('sha256', SECRET)
        .update(messageId)
        .update(messageTimestamp)
        .update(body)
        .digest('hex')}`;
    return {
        'content-type': 'application/json',
        'twitch-eventsub-message-id': messageId,
        'twitch-eventsub-message-timestamp': messageTimestamp,
        'twitch-eventsub-message-signature': signature,
        'twitch-eventsub-message-type': options?.messageType ?? 'notification'
    };
}

test('EventSub webhook validates transport before notification processing', async (context) => {
    process.env.TWITCH_EVENTSUB_SECRET = SECRET;
    process.env.SECRET_KEY = 'eventsub-test-encryption-key';
    const { acceptEventsubMessageTimestamp, createTwitchEventsubApp } = await import('./eventsub.twitch.js');
    const configuredSecret = process.env.TWITCH_EVENTSUB_SECRET;
    delete process.env.TWITCH_EVENTSUB_SECRET;
    assert.throws(() => createTwitchEventsubApp(), /TWITCH_EVENTSUB_SECRET is not set/);
    process.env.TWITCH_EVENTSUB_SECRET = configuredSecret;
    const server = createTwitchEventsubApp().listen(0);
    await new Promise<void>((resolve) => server.once('listening', resolve));
    context.after(() => new Promise<void>((resolve, reject) => {
        server.close((error) => error ? reject(error) : resolve());
    }));
    const { port } = server.address() as AddressInfo;
    const endpoint = `http://127.0.0.1:${port}/eventsub`;

    await context.test('accepts only bounded stale retries for durable notifications', () => {
        const staleTimestamp = new Date(Date.now() - 20 * 60_000).toISOString();
        assert.deepEqual(acceptEventsubMessageTimestamp(staleTimestamp, '1', true), {
            accepted: true,
            staleRetry: true
        });
        assert.deepEqual(acceptEventsubMessageTimestamp(staleTimestamp, '1', false), {
            accepted: false,
            staleRetry: false
        });
        assert.deepEqual(acceptEventsubMessageTimestamp(staleTimestamp, '1invalid', true), {
            accepted: false,
            staleRetry: false
        });
        assert.deepEqual(acceptEventsubMessageTimestamp(
            new Date(Date.now() - 25 * 60 * 60_000).toISOString(),
            '1',
            true
        ), {
            accepted: false,
            staleRetry: false
        });
    });

    await context.test('answers verification challenges without an event payload', async () => {
        const body = JSON.stringify({
            challenge: 'challenge-token',
            subscription: { type: 'stream.online', version: '1' }
        });
        const response = await fetch(endpoint, {
            method: 'POST',
            headers: signedHeaders(body, { messageType: 'webhook_callback_verification' }),
            body
        });
        assert.equal(response.status, 200);
        assert.equal(await response.text(), 'challenge-token');
    });

    await context.test('rejects a validly signed malformed notification', async () => {
        const body = JSON.stringify({ subscription: { type: 'stream.online', version: '1' } });
        const response = await fetch(endpoint, {
            method: 'POST',
            headers: signedHeaders(body),
            body
        });
        assert.equal(response.status, 400);
    });

    await context.test('rejects malformed JSON after signature validation', async () => {
        const body = '{';
        const response = await fetch(endpoint, {
            method: 'POST',
            headers: signedHeaders(body),
            body
        });
        assert.equal(response.status, 400);
    });

    await context.test('rejects an invalid signature', async () => {
        const body = JSON.stringify({});
        const response = await fetch(endpoint, {
            method: 'POST',
            headers: signedHeaders(body, { signature: 'sha256=invalid' }),
            body
        });
        assert.equal(response.status, 403);
    });

    // Each of these used to make the handler throw; with no listener for the failed promise the
    // whole bot process ended (security report 2026-11, H2).
    await context.test('refuses requests that cannot be hashed or compared, and keeps answering', async () => {
        const noBody = await fetch(endpoint, { method: 'POST' });
        assert.equal(noBody.status, 400, 'no body');
        const text = await fetch(endpoint, { method: 'POST', headers: { 'content-type': 'text/plain' }, body: '{}' });
        assert.equal(text.status, 400, 'a body that is not JSON bytes');
        const form = await fetch(endpoint, { method: 'POST', headers: { 'content-type': 'application/x-www-form-urlencoded' }, body: 'a=1' });
        assert.equal(form.status, 400, 'a form body');

        // Same number of characters as a real signature, more bytes: é is two bytes in UTF-8.
        const body = JSON.stringify({});
        const real = signedHeaders(body)['twitch-eventsub-message-signature'];
        const sameLength = `sha256=${'é'.repeat(real.length - 'sha256='.length)}`;
        assert.equal(sameLength.length, real.length);
        assert.notEqual(Buffer.byteLength(sameLength), Buffer.byteLength(real));
        // fetch refuses non-Latin-1 header values, and é is Latin-1: Node delivers it as one character.
        const odd = await fetch(endpoint, { method: 'POST', headers: signedHeaders(body, { signature: sameLength }), body });
        assert.equal(odd.status, 403, 'a signature with non-ASCII characters is just a wrong signature');

        const after = await fetch(endpoint, { method: 'POST', headers: signedHeaders(body, { messageType: 'webhook_callback_verification' }),
            body: JSON.stringify({ challenge: 'still-here', subscription: { type: 'stream.online', version: '1' } }) });
        assert.equal(after.status, 403, 'the listener still answers (this body does not match its signature)');
    });

    await context.test('a failure after the signature check answers 500 and the listener keeps running', async (t) => {
        // Nothing inside the handler catches this lookup: before the handler's promise was caught,
        // the failure had no listener and ended the process. 500 makes Twitch send the message again.
        raidLookupFails = true;
        t.after(() => { raidLookupFails = false; });
        const body = JSON.stringify({
            subscription: { type: 'channel.raid', version: '1', condition: { to_broadcaster_user_id: 'channel' } },
            event: { from_broadcaster_user_id: 'raider', to_broadcaster_user_id: 'channel', viewers: 3 }
        });
        const failed = await fetch(endpoint, { method: 'POST', headers: signedHeaders(body, { messageId: 'raid-lookup-down' }), body });
        assert.equal(failed.status, 500);
        const after = await fetch(endpoint, { method: 'POST', headers: signedHeaders('{}', { signature: 'sha256=invalid' }), body: '{}' });
        assert.equal(after.status, 403, 'still answering');
    });

    await context.test('a trace signature with non-ASCII characters is ignored, not an error', async () => {
        // httpTelemetry compares this header with a 64-character hex value: same characters, more bytes.
        const body = JSON.stringify({});
        const response = await fetch(endpoint, { method: 'POST', body, headers: { ...signedHeaders(body, { signature: 'sha256=invalid' }),
            traceparent: `00-${'a'.repeat(32)}-${'b'.repeat(16)}-01`, 'x-observability-signature': 'é'.repeat(64) } });
        assert.equal(response.status, 403, 'the request is handled normally (it used to be a 500 from the telemetry middleware)');
    });

    await context.test('rejects a stale message timestamp', async () => {
        const body = JSON.stringify({});
        const messageTimestamp = new Date(Date.now() - 20 * 60_000).toISOString();
        const response = await fetch(endpoint, {
            method: 'POST',
            headers: signedHeaders(body, { messageTimestamp }),
            body
        });
        assert.equal(response.status, 403);
    });
});

test('production webhook persists durable chat ownership before suppressing immediate announcements', async (context) => {
    process.env.TWITCH_EVENTSUB_SECRET = SECRET;
    process.env.SECRET_KEY = 'eventsub-test-encryption-key';
    const { createTwitchEventsubApp } = await import('./eventsub.twitch.js');
    const journaled: JournalDomainEventInput[] = [];
    const handled: Array<{ durableChatHandled?: boolean }> = [];
    let journalFails = false;
    let inserted = true;
    const server = createTwitchEventsubApp({
        async resolveOwner() { return '000000000000000000000001'; },
        async journalEvent(input) {
            journaled.push(input);
            assert.equal(input.metadata?.durableChatHandled, true);
            if (journalFails) throw new Error('Simulated journal failure');
            return {
                inserted,
                event: {
                    ...input,
                    _id: new Types.ObjectId(),
                    eventKey: 'test-event',
                    schemaVersion: 1,
                    occurredAt: new Date(input.occurredAt!),
                    journaledAt: new Date(),
                    metadata: input.metadata || {},
                    expiresAt: new Date(Date.now() + 90 * 24 * 60 * 60_000)
                }
            };
        },
        async handleEvent(_subscription, _event, options = {}) {
            handled.push(options);
        }
    }).listen(0);
    await new Promise<void>((resolve) => server.once('listening', resolve));
    context.after(() => new Promise<void>((resolve, reject) => {
        server.close((error) => error ? reject(error) : resolve());
    }));
    const { port } = server.address() as AddressInfo;
    const body = JSON.stringify({
        subscription: { type: 'stream.online', version: '1' },
        event: { broadcaster_user_id: 'channel-1', id: 'stream-1', started_at: new Date().toISOString() }
    });
    const send = () => fetch(`http://127.0.0.1:${port}/eventsub`, {
        method: 'POST',
        headers: signedHeaders(body),
        body
    });

    await context.test('suppresses immediate chat only after successful journaling, even without a wakeup', async () => {
        assert.equal((await send()).status, 204);
        assert.equal(journaled.length, 1);
        assert.deepEqual(handled, [{ durableChatHandled: true, messageId: 'message-1' }]);
    });

    await context.test('duplicate notifications do not call the immediate handler again', async () => {
        inserted = false;
        assert.equal((await send()).status, 204);
        assert.equal(handled.length, 1);
    });

    await context.test('journal failure returns 503 without acknowledging or handling the event', async () => {
        journalFails = true;
        assert.equal((await send()).status, 503);
        assert.equal(handled.length, 1);
    });
});

for (const type of ['channel.follow', 'channel.raid']) {
    test(`${type} defense suppression follows journal acceptance; duplicates/failures never invoke inline effects`, async (context) => {
        process.env.TWITCH_EVENTSUB_SECRET = SECRET;
        process.env.SECRET_KEY = 'eventsub-test-encryption-key';
        const { createTwitchEventsubApp } = await import('./eventsub.twitch.js');
        let inserted = true;
        let fail = false;
        let accepted = false;
        const handled: unknown[] = [];
        const server = createTwitchEventsubApp({
            resolveOwner: async () => undefined,
            async journalEvent(input) {
                assert.equal(input.metadata?.durableDefenseHandled, true);
                assert.equal(input.source, 'twitch-eventsub');
                assert.equal(handled.length, accepted ? 1 : 0);
                if (fail) throw new Error('journal unavailable');
                accepted = true;
                return { inserted, event: {
                    ...input, _id: new Types.ObjectId(), eventKey: 'stable-event', schemaVersion: 1,
                    occurredAt: new Date(input.occurredAt!), journaledAt: new Date(),
                    metadata: input.metadata!, expiresAt: new Date(Date.now() + 3600_000)
                } };
            },
            async handleEvent(_subscription, _event, options) {
                assert.equal(accepted, true);
                handled.push(options);
            }
        }).listen(0);
        await new Promise<void>((resolve) => server.once('listening', resolve));
        context.after(() => new Promise<void>((resolve, reject) => server.close((err) => err ? reject(err) : resolve())));
        const endpoint = `http://127.0.0.1:${(server.address() as AddressInfo).port}/eventsub`;
        const body = JSON.stringify({ subscription: {
            type, version: type === 'channel.follow' ? '2' : '1',
            condition: type === 'channel.raid'
                ? { to_broadcaster_user_id: 'channel', from_broadcaster_user_id: '' }
                : { broadcaster_user_id: 'channel' }
        }, event: {
            broadcaster_user_id: type === 'channel.follow' ? 'channel' : undefined,
            to_broadcaster_user_id: 'channel', from_broadcaster_user_id: 'raider', user_id: 'follower',
            followed_at: new Date().toISOString(), viewers: 5
        } });
        const send = () => fetch(endpoint, { method: 'POST', headers: signedHeaders(body), body });
        fail = true;
        assert.equal((await send()).status, 503);
        assert.deepEqual(handled, []);
        fail = false;
        assert.equal((await send()).status, 204);
        assert.deepEqual(handled, [{ durableChatHandled: true, messageId: 'message-1', durableDefenseHandled: true }]);
        inserted = false;
        assert.equal((await send()).status, 204);
        assert.equal(handled.length, 1);
    });
}

test('unjournaled redemption/chat/ad/ban notifications keep immediate unflagged dispatch', async (context) => {
    process.env.TWITCH_EVENTSUB_SECRET = SECRET;
    process.env.SECRET_KEY = 'eventsub-test-encryption-key';
    const { createTwitchEventsubApp } = await import('./eventsub.twitch.js');
    const handled: unknown[] = [];
    const server = createTwitchEventsubApp({
        async journalEvent() { assert.fail('Out-of-scope notifications must not be journaled'); },
        async handleEvent(subscription, _event, options) { handled.push({ type: subscription.type, options }); }
    }).listen(0);
    await new Promise<void>((resolve) => server.once('listening', resolve));
    context.after(() => new Promise<void>((resolve, reject) => server.close((err) => err ? reject(err) : resolve())));
    for (const type of ['channel.channel_points_custom_reward_redemption.add', 'channel.chat.message', 'channel.ban']) {
        const body = JSON.stringify({ subscription: { type }, event: { broadcaster_user_id: 'channel' } });
        assert.equal((await fetch(`http://127.0.0.1:${(server.address() as AddressInfo).port}/eventsub`, {
            method: 'POST', headers: signedHeaders(body, { messageId: type }), body
        })).status, 204);
        assert.deepEqual(handled.at(-1), { type, options: { durableChatHandled: false, messageId: type } });
    }
    assert.equal(handled.length, 3);
});

test('hype trains (v2) and ad breaks are journaled for widget state; a late retry is flagged so their chat messages skip it', async (context) => {
    process.env.TWITCH_EVENTSUB_SECRET = SECRET;
    process.env.SECRET_KEY = 'eventsub-test-encryption-key';
    const { createTwitchEventsubApp } = await import('./eventsub.twitch.js');
    const journaled: JournalDomainEventInput[] = [], handled: { type: string; options: unknown }[] = [];
    const server = createTwitchEventsubApp({
        async resolveOwner() { return '000000000000000000000001'; },
        async journalEvent(input) {
            journaled.push(input);
            return { inserted: true, event: { ...input, _id: new Types.ObjectId(), eventKey: `key-${journaled.length}`, schemaVersion: 1, occurredAt: new Date(input.occurredAt!),
                journaledAt: new Date(), metadata: input.metadata || {}, expiresAt: new Date(Date.now() + 86_400_000) } } as never;
        },
        async handleEvent(subscription, _event, options) { handled.push({ type: subscription.type, options }); }
    }).listen(0);
    await new Promise<void>((resolve) => server.once('listening', resolve));
    context.after(() => new Promise<void>((resolve, reject) => server.close((err) => err ? reject(err) : resolve())));
    const now = new Date().toISOString();
    const hype = (extra: Record<string, unknown> = {}, version = '2') => ({ subscription: { id: 'sub-hype', type: 'channel.hype_train.begin', version, condition: { broadcaster_user_id: 'channel-1' } },
        event: { id: 'train-1', broadcaster_user_id: 'channel-1', broadcaster_user_login: 'chan', broadcaster_user_name: 'Chan', total: 137, progress: 137, goal: 500, level: 1,
            top_contributions: [{ user_id: '1', user_login: 'ame', user_name: 'Ame', type: 'bits', total: 137 }], all_time_high_level: 2, all_time_high_total: 900,
            shared_train_participants: null, started_at: now, expires_at: new Date(Date.now() + 300_000).toISOString(), type: 'regular', is_shared_train: false, ...extra } });
    const ad = { subscription: { id: 'sub-ad', type: 'channel.ad_break.begin', version: '1', condition: { broadcaster_user_id: 'channel-1' } },
        event: { broadcaster_user_id: 'channel-1', broadcaster_user_login: 'chan', broadcaster_user_name: 'Chan', requester_user_id: 'channel-1', requester_user_login: 'chan',
            requester_user_name: 'Chan', duration_seconds: 60, started_at: now, is_automatic: false } };
    const send = (payload: unknown, messageId: string, extra: Record<string, string> = {}, messageTimestamp?: string) => {
        const body = JSON.stringify(payload);
        return fetch(`http://127.0.0.1:${(server.address() as AddressInfo).port}/eventsub`, { method: 'POST', headers: { ...signedHeaders(body, { messageId, messageTimestamp }), ...extra }, body });
    };
    assert.equal((await send(hype(), 'hype-1')).status, 204);
    assert.equal((await send(ad, 'ad-1')).status, 204);
    assert.deepEqual(journaled.map(item => [item.type, item.retentionSeconds]), [['channel.hype_train.began', 86400], ['channel.ad_break.began', 86400]]);
    assert.deepEqual(handled.map(item => [item.type, (item.options as { staleRetry?: boolean }).staleRetry ?? false]), [['channel.hype_train.begin', false], ['channel.ad_break.begin', false]]);
    // Twitch retried for 20 minutes: state still updates (journal), the chat handlers are told it's late.
    const late = new Date(Date.now() - 20 * 60_000).toISOString();
    assert.equal((await send(hype({ started_at: late }), 'hype-late', { 'twitch-eventsub-message-retry': '1' }, late)).status, 204);
    assert.equal((handled.at(-1)!.options as { staleRetry?: boolean }).staleRetry, true);
    // Wrong subscription version or a payload without the train id never reaches the journal or the handlers.
    const before = [journaled.length, handled.length];
    assert.notEqual((await send(hype({}, '1'), 'hype-v1')).status, 204);
    assert.notEqual((await send(hype({ id: undefined }), 'hype-no-id')).status, 204);
    assert.deepEqual([journaled.length, handled.length], before);
});

test('only signed genuine chat ingress supplies opaque effects using Twitch message identity and timestamp', async (context) => {
    process.env.TWITCH_EVENTSUB_SECRET = SECRET;
    process.env.SECRET_KEY = 'eventsub-test-encryption-key';
    const { createTwitchEventsubApp } = await import('./eventsub.twitch.js');
    const { scopeAstEffectContext, nextPetAction } = await import('../utils/ast_parser/effects.js');
    const effects: unknown[] = [];
    const server = createTwitchEventsubApp({
        async journalEvent() { assert.fail('Chat is not journaled by this adapter'); },
        async handleEvent(_subscription, _event, options) {
            effects.push(nextPetAction(scopeAstEffectContext(options?.chatEffectContext, '12345', 'command:fixture'), '12345'));
        }
    }).listen(0);
    await new Promise<void>(resolve => server.once('listening', resolve));
    context.after(() => new Promise<void>((resolve, reject) => server.close(error => error ? reject(error) : resolve())));
    const body = JSON.stringify({ subscription: { type: 'channel.chat.message' }, event: {
        broadcaster_user_id: '12345', message_id: 'real-chat-message', chatter_user_id: '42', chatter_user_name: 'Viewer',
        // Spoofable fields do not choose the effect key or authority.
        origin: { id: 'injected' }, actionKey: 'injected', badges: [{ set_id: 'broadcaster' }]
    } });
    const url = `http://127.0.0.1:${(server.address() as AddressInfo).port}/eventsub`;
    const timestamp = new Date().toISOString();
    assert.equal((await fetch(url, { method: 'POST', headers: signedHeaders(body, {
        messageTimestamp: timestamp, messageId: 'delivery-id', signature: 'sha256=invalid'
    }), body })).status, 403);
    assert.equal(effects.length, 0);
    assert.equal((await fetch(url, { method: 'POST', headers: signedHeaders(body, {
        messageTimestamp: new Date(Date.now() - 20 * 60_000).toISOString(), messageId: 'stale-delivery'
    }), body })).status, 403);
    assert.equal(effects.length, 0, 'stale signed chat never reaches the handler/authority mint');
    assert.equal((await fetch(url, { method: 'POST', headers: signedHeaders(body, {
        messageTimestamp: timestamp, messageId: 'delivery-id'
    }), body })).status, 204);
    assert.equal(effects.length, 1);
    assert.deepEqual((effects[0] as { origin: unknown }).origin, {
        kind: 'chat-command', id: 'real-chat-message', occurredAt: timestamp
    });
    assert.deepEqual((effects[0] as { actor: unknown }).actor, { userId: '42', displayName: 'Viewer' });
    assert.notEqual((effects[0] as { actionKey: string }).actionKey, 'injected');
    // The mock claim admits a duplicate, exercising the identity when ingress dedupe loses a race.
    assert.equal((await fetch(url, { method: 'POST', headers: signedHeaders(body, {
        messageTimestamp: timestamp, messageId: 'delivery-id'
    }), body })).status, 204);
    assert.equal(effects.length, 2);
    assert.deepEqual(effects[1], effects[0], 'canonical timestamp and full identity are stable across signed retry');
});

test('unjournaled notifications and handler crashes leave activity rows; chat messages and replies do not change', async (context) => {
    process.env.TWITCH_EVENTSUB_SECRET = SECRET;
    process.env.SECRET_KEY = 'eventsub-test-encryption-key';
    const { createTwitchEventsubApp } = await import('./eventsub.twitch.js');
    const rows: IActivityLog[] = [];
    setActivityLogSinkForTests(async (batch) => { rows.push(...batch); });
        let crash = false;
    const server = createTwitchEventsubApp({
        async resolveOwner() { return '000000000000000000000001'; },
        async journalEvent(input) {
            return { inserted: true, event: { ...input, _id: new Types.ObjectId(), eventKey: 'journal-key', schemaVersion: 1,
                occurredAt: new Date(input.occurredAt!), journaledAt: new Date(), metadata: input.metadata || {},
                expiresAt: new Date(Date.now() + 86_400_000) } } as never;
        },
        async handleEvent() { if (crash) throw new Error('handler exploded'); }
    }).listen(0);
    await new Promise<void>((resolve) => server.once('listening', resolve));
    context.after(() => new Promise<void>((resolve, reject) => server.close((err) => err ? reject(err) : resolve())));
    const send = (payload: unknown, messageId: string) => {
        const body = JSON.stringify(payload);
        return fetch(`http://127.0.0.1:${(server.address() as AddressInfo).port}/eventsub`, {
            method: 'POST', headers: signedHeaders(body, { messageId }), body
        });
    };

    assert.equal((await send({ subscription: { type: 'channel.update' }, event: { broadcaster_user_id: 'c1', title: 'Speedrun', category_name: 'Celeste' } }, 'm-update')).status, 204);
    assert.equal((await send({ subscription: { type: 'channel.chat.message' }, event: { broadcaster_user_id: 'c1', message: { text: 'hi' } } }, 'm-chat')).status, 204);
    crash = true;
    assert.equal((await send({ subscription: { type: 'channel.ban' }, event: { broadcaster_user_id: 'c1', user_id: '9', user_login: 'troll' } }, 'm-ban')).status, 204);
    assert.equal((await send({ subscription: { type: 'stream.online', version: '1' },
        event: { broadcaster_user_id: 'c1', id: 'stream-1', started_at: new Date().toISOString() } }, 'm-online')).status, 204);
    await new Promise((resolve) => setImmediate(resolve));
    await flushActivityLog();

    const summary = rows.map(row => [row.kind, row.name, row.outcome, row.reason, row.ref]);
    assert.deepEqual(summary, [
        ['twitch_event', 'channel.update', 'ok', '', 'm-update'],
        ['twitch_event', 'channel.ban', 'ok', '', 'm-ban'],
        ['twitch_event', 'channel.ban', 'failed', 'handler_error', 'm-ban'],
        ['twitch_event', 'stream.online', 'failed', 'handler_error', 'journal-key']
    ]);
    assert.deepEqual(rows[0]!.data, { title: 'Speedrun', category: 'Celeste' });
    assert.equal(rows[2]!.data.error, 'handler exploded');
    assert.equal(rows[3]!.channelID, 'c1');
});
