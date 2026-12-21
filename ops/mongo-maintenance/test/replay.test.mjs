import test from 'node:test';
import assert from 'node:assert/strict';
import crypto from 'node:crypto';
import fs from 'node:fs/promises';
import path from 'node:path';
import { Spool } from '../src/spool.mjs';
import { parseMasterKey } from '../src/crypto-box.mjs';
import { replaySpool, createFakeConsumer, reverify, decodeEnvelope } from '../src/replay.mjs';
import { receiverFixture, request, twitchRequest, polarRequest, bitsBody, dimafxHeaders, TWITCH_SECRET, POLAR_SECRET } from './helpers.mjs';

const verify = { twitchSecret: TWITCH_SECRET, polarSecret: POLAR_SECRET };

async function filled(t, count = 3) {
    const fx = await receiverFixture(t);
    const receiver = await fx.start();
    t.after(() => receiver.close());
    const port = receiver.address.port;
    const sent = [];
    for (let i = 0; i < count; i += 1) {
        const kind = i % 3;
        const req = kind === 0 ? twitchRequest({ type: 'channel.subscribe', event: { broadcaster_user_id: '1', user_id: String(i) } })
            : kind === 1 ? polarRequest()
                : { method: 'POST', path: '/extensions/dimafx/internal/channels/533538623/items/item1/purchase', headers: dimafxHeaders(), body: bitsBody(), };
        await request(port, req);
        sent.push(req);
    }
    const replayer = await Spool.open({ dir: fx.spoolDir, masterKey: parseMasterKey(fx.key), role: 'replayer' });
    t.after(() => replayer.close());
    return { fx, receiver, port, replayer, sent };
}

test('replays in arrival order to an in-process consumer, re-verifying signatures; a second run is a no-op', async (t) => {
    const { replayer, fx } = await filled(t, 6);
    const consumer = createFakeConsumer();
    const first = await replaySpool({ spool: replayer, consumer, verify: { twitchSecret: TWITCH_SECRET, polarSecret: POLAR_SECRET } });
    assert.deepEqual({ applied: first.applied, remaining: first.remaining, stopped: first.stopped }, { applied: 6, remaining: 0, stopped: null });
    assert.deepEqual(consumer.calls, [...consumer.calls].sort((a, b) => a - b));
    assert.deepEqual([...consumer.rows.values()].map((r) => r.via), Array(6).fill('replay'));
    const cursor = JSON.parse(await fs.readFile(path.join(fx.spoolDir, 'replay-cursor.json'), 'utf8'));
    assert.equal(cursor.lastSeq, first.lastSeq);
    const second = await replaySpool({ spool: replayer, consumer, verify });
    assert.equal(second.applied + second.duplicates, 0);
    assert.equal(consumer.rows.size, 6);
});

test('stops at the first failure and resumes later from the same place', async (t) => {
    const { replayer } = await filled(t, 5);
    const seqs = (await replayer.list()).map((e) => e.seq);
    const consumer = createFakeConsumer({ failOn: new Set([seqs[2]]) });
    const run = await replaySpool({ spool: replayer, consumer, verify });
    assert.equal(run.applied, 2);
    assert.equal(run.stopped.reason, 'consumer');
    assert.equal(run.remaining, 3);
    consumer.calls.length = 0;
    const healthy = { apply: async (env) => { const key = `${env.source}:${env.providerId}`; if (consumer.rows.has(key)) return 'duplicate'; consumer.rows.set(key, { via: 'replay' }); return 'applied'; } };
    const resumed = await replaySpool({ spool: replayer, consumer: healthy, verify });
    assert.equal(resumed.applied, 3);
    assert.equal(resumed.remaining, 0);
    assert.equal(consumer.rows.size, 5);
});

test('a crash between apply and mark re-applies as a duplicate; nothing is applied twice', async (t) => {
    const { replayer } = await filled(t, 3);
    const seqs = (await replayer.list()).map((e) => e.seq);
    const consumer = createFakeConsumer({ crashAfterApply: new Set([seqs[1]]) });
    const first = await replaySpool({ spool: replayer, consumer, verify });
    assert.equal(first.applied, 1);
    assert.equal(first.stopped.reason, 'consumer');
    const second = await replaySpool({ spool: replayer, consumer, verify });
    assert.equal(second.duplicates, 1, 'the crashed entry is a duplicate now');
    assert.equal(second.applied, 1);
    assert.equal(consumer.rows.size, 3);
});

test('concurrent arrivals: a late redelivery is not re-spooled, and the live path plus replay stay single', async (t) => {
    const { replayer, port, fx, sent } = await filled(t, 3);
    const consumer = createFakeConsumer();
    // The live (post-cutover) path already wrote the Polar event.
    const polarEnv = (await replayer.list()).map(decodeEnvelope).find((e) => e.source === 'polar');
    assert.equal(consumer.liveInsert('polar', polarEnv.providerId), 'applied');
    await replaySpool({ spool: replayer, consumer, verify });
    assert.equal(consumer.rows.size, 3);
    assert.equal(consumer.rows.get(`polar:${polarEnv.providerId}`).via, 'live');
    // Twitch redelivers the subscription after it was replayed: acknowledged as a duplicate, not stored again.
    const resend = twitchRequest({ messageId: sent[0].messageId, type: 'channel.subscribe', event: { broadcaster_user_id: '1', user_id: '0' } });
    assert.equal((await request(port, resend)).status, 204);
    assert.equal((await fs.readdir(path.join(fx.spoolDir, 'pending'))).length, 0);
});

test('a tampered entry or a failed signature re-check stops the replay before the consumer runs', async (t) => {
    const { replayer, fx } = await filled(t, 2);
    const consumer = createFakeConsumer();
    const absent = await replaySpool({ spool: replayer, consumer });
    assert.equal(absent.stopped.reason, 'signature');
    const wrongSecret = await replaySpool({ spool: replayer, consumer, verify: { twitchSecret: 'wrong', polarSecret: POLAR_SECRET } });
    assert.equal(wrongSecret.stopped.reason, 'signature');
    assert.equal(consumer.calls.length, 0);
    const [name] = await fs.readdir(path.join(fx.spoolDir, 'pending'));
    const file = path.join(fx.spoolDir, 'pending', name);
    const bytes = await fs.readFile(file); bytes[40] ^= 1; await fs.writeFile(file, bytes);
    const tampered = await replaySpool({ spool: replayer, consumer, verify });
    assert.equal(tampered.stopped.reason, 'integrity');
    assert.equal(consumer.calls.length, 0);
});

test('replay never reposts over HTTP', async () => {
    const source = await fs.readFile(new URL('../src/replay.mjs', import.meta.url), 'utf8');
    assert.ok(!/node:https?|fetch\(|http\.request|undici/.test(source));
    assert.equal(reverify({ source: 'dimafx' }), true);
    assert.equal(reverify({ source: 'other' }), false);
});
