// Stream-activity wake hints from the real capture helper, against disposable Mongo and Valkey only.
// A new journaled outbox row publishes exactly one fixed hint; replayed, concurrent duplicate, skipped
// and rejected captures publish none. Then the target's own ingress (API test route, bot signed
// EventSub) wakes the projector after its row exists.
// verify: scripts/saas-ops verify api-<run> --dependency mongo --dependency redis --test-env ops/checks/stream-activity-wakeup-fixtures/test-env.json --fixtures ops/checks/timeline-fixtures --check ops/checks/stream-activity-wakeups.mjs
// verify: scripts/saas-ops verify bot-<run> --dependency mongo --dependency redis --test-env ops/checks/stream-activity-wakeup-fixtures/test-env.json --fixtures ops/checks/timeline-fixtures --check ops/checks/stream-activity-wakeups.mjs
import assert from 'node:assert/strict';
import { createHash, createHmac, randomUUID } from 'node:crypto';
import { createClient } from '/app/node_modules/redis/dist/index.js';
import { getMongoDBConnection } from '/app/dist/utils/databases/mongodb.database.js';
import { getDragonflyClient } from '/app/dist/utils/databases/dragonfly.database.js';
import { cacheConnectionOptions } from '/app/dist/utils/databases/redis_connection.js';
import { StreamSessionSchema as Sessions } from '/app/dist/schemas/stream_session.schema.js';
import { StreamActivitySchema as Activity } from '/app/dist/schemas/stream_activity.schema.js';
import { captureStreamActivity } from '/app/dist/utils/stream_activity.js';
import { STREAM_ACTIVITY_WAKE } from '/app/dist/utils/stream_activity_wakeups.js';

assert.equal(process.env.DOMAIN_EVENTS_WAKEUPS_ENABLED, undefined, 'hints must be on for this check');
assert.match(process.env.MONGO_URI, /^mongodb:\/\/mongo:27017\/saas_ops_/, 'disposable Mongo only');
const mongo = await getMongoDBConnection('stream-wake-check'), redis = await getDragonflyClient('stream-wake-check');
await Promise.all([Sessions.init(), Activity.init()]);
const sleep = ms => new Promise(resolve => setTimeout(resolve, ms));
const until = async (test, ms = 8000) => { for (const end = Date.now() + ms; Date.now() < end; await sleep(25)) if (await test()) return true; return false; };
const id = (channel, kind, eventID) => createHash('sha256').update(JSON.stringify([channel, kind, eventID])).digest('hex');

// Each hint records whether the row it announces was already stored when it arrived.
const hints = [];
let probe = async () => true;
const listener = createClient(cacheConnectionOptions());
await listener.connect();
// Mongoose queries are lazy: Promise.resolve runs the probe as the hint arrives, not when asserted.
await listener.subscribe(STREAM_ACTIVITY_WAKE, message => hints.push({ message, stored: Promise.resolve(probe()) }));
const quiet = async count => { await sleep(700); assert.equal(hints.length, count, `expected ${count} hints, got ${hints.length}`); };

const channel = '533538623', start = new Date(Date.now() - 3600000);
const session = await Sessions.create({ channelID: channel, stream_id: 'wake-fixture', started_at: start, status: 'live' });
const capture = (eventID, extra = {}) => captureStreamActivity({ channelID: channel, eventID, kind: 'follow', actor: 'wake-viewer',
    session: { _id: session._id, started_at: start }, ...extra });

probe = () => Activity.exists({ _id: id(channel, 'follow', 'wake-new') });
await capture('wake-new');
assert.ok(await until(async () => hints.length === 1), 'no hint for a new row');
assert.equal(hints[0].message, '1');
assert.ok(await hints[0].stored, 'hint before the row was stored');
await capture('wake-new');
await quiet(1);
await capture('');
await capture('wake-old', { occurredAt: new Date(Date.now() - 91 * 86400000) });
await capture('wake-early', { session: { _id: session._id, started_at: new Date(Date.now() + 30000) } });
await captureStreamActivity({ channelID: channel, eventID: 'wake-no-session', kind: 'follow', occurredAt: new Date(+start - 60000) });
await quiet(1);
await mongo.connection.db.command({ collMod: 'stream_activities', validator: { kind: 'message' } });
try { await assert.rejects(capture('wake-rejected')); } finally { await mongo.connection.db.command({ collMod: 'stream_activities', validator: {} }); }
await quiet(1);
probe = () => Activity.exists({ _id: id(channel, 'follow', 'wake-race') });
await Promise.all([capture('wake-race'), capture('wake-race'), capture('wake-race')]);
await quiet(2);
assert.ok(await hints[1].stored);
assert.equal(await Activity.countDocuments({ channelID: channel }), 2);
console.log('PASS: one fixed hint per new journaled row; none for replayed, concurrent duplicate, skipped, sessionless or rejected captures');

await redis.hSet(`accounts:twitch:${channel}:data`, { id: channel, name: 'fixture', chat_enabled: 'false' });
await mongo.connection.db.collection('users').insertOne({ accounts: [{ type: 'twitch', id: channel, name: 'fixture' }], plan_tier: 'free' });
if (process.env.SAAS_TARGET === 'api') {
    await redis.hSet('token:wake-owner', { id: channel, login: 'fixture', display_name: 'Fixture' });
    const event = { id: 'wake-api-redemption', broadcaster_user_id: channel, broadcaster_user_login: 'fixture', broadcaster_user_name: 'Fixture',
        user_id: '444', user_login: 'viewer', user_name: 'Viewer', user_input: '', status: 'fulfilled',
        reward: { id: 'wake-reward', title: 'Hydrate', cost: 1, prompt: '' }, redeemed_at: new Date().toISOString() };
    probe = () => Activity.exists({ _id: id(channel, 'redemption', event.id) });
    const response = await fetch(`http://127.0.0.1:3000/eventsubs/${channel}/test`, { method: 'POST',
        headers: { Authorization: 'Bearer wake-owner', 'Content-Type': 'application/json' },
        body: JSON.stringify({ subscription: { type: 'channel.channel_points_custom_reward_redemption.add', version: '1', condition: { broadcaster_user_id: channel } }, event }) });
    assert.equal(response.status, 202);
    assert.ok(await until(async () => hints.length >= 3), 'API capture sent no hint');
    assert.ok(await hints[2].stored, 'API hint before its row was stored');
    console.log('PASS API runtime: a test redemption records its activity row, then wakes the projector');
}
if (process.env.SAAS_TARGET === 'bot') {
    const payload = JSON.stringify({ subscription: { type: 'channel.chat.message', version: '1' }, event: { broadcaster_user_id: channel, broadcaster_user_login: 'fixture',
        broadcaster_user_name: 'Fixture', chatter_user_id: 'wake-chat-user', chatter_user_login: 'viewer', chatter_user_name: 'Viewer', message_id: randomUUID(),
        message: { text: 'Kappa', fragments: [{ type: 'emote', text: 'Kappa', cheermote: null, emote: { id: '25', emote_set_id: '0', owner_id: '0', format: ['static'] }, mention: null }] },
        message_type: 'text', badges: [], color: '', cheer: null } });
    probe = () => Activity.exists({ actor: 'wake-chat-user' });
    const messageID = randomUUID(), at = new Date().toISOString();
    const signature = 'sha256=' + createHmac('sha256', process.env.TWITCH_EVENTSUB_SECRET).update(messageID + at + payload).digest('hex');
    const response = await fetch('http://127.0.0.1:3333/eventsub', { method: 'POST', headers: { 'Content-Type': 'application/json',
        'Twitch-Eventsub-Message-Id': messageID, 'Twitch-Eventsub-Message-Timestamp': at, 'Twitch-Eventsub-Message-Signature': signature,
        'Twitch-Eventsub-Message-Type': 'notification' }, body: payload });
    assert.equal(response.status, 204);
    assert.ok(await until(async () => hints.length >= 3), 'bot capture sent no hint');
    assert.ok(await hints[2].stored, 'bot hint before its row was stored');
    console.log('PASS BOT runtime: signed chat ingress records its activity row, then wakes the projector');
}
await listener.quit();
process.exit(0);
