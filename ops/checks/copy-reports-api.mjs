// Copy reports against the real candidate API (MEDIA_OPTIMIZE.md → Copy reports): OBS pages send `media-played` on
// their own socket and the API records one `system` / `media_copy` activity row per real showing, never a URL.
// Disposable Mongo/Redis and local Socket.IO clients only. Run with the overlay fixtures:
//   ops/checks/overlay-api-suite.sh api-<run-id> copy-reports-api
import assert from 'node:assert/strict';
const { getMongoDBConnection } = await import('/app/dist/utils/databases/mongodb.database.js');
const { getDragonflyClient } = await import('/app/dist/utils/databases/dragonfly.database.js');
const { default: Users } = await import('/app/dist/schemas/users.schema.js');
const { MediaAssetSchema } = await import('/app/dist/schemas/media_asset.schema.js');
const { UserMediaLibraryItemSchema } = await import('/app/dist/schemas/user_media_library_item.schema.js');
const { Studio } = await import('/app/dist/overlays/store.js');
const mongo = await getMongoDBConnection('copy-reports-check'), redis = await getDragonflyClient('copy-reports-check');
const channel = '990701', foreign = '990702', token = 'copy-report-owner-fixture';
await Studio.init();
const owner = await Users.collection.insertOne({ accounts: [{ type: 'twitch', id: channel, name: 'copyfixture' }], plan_tier: 'pro' });
await Users.collection.insertOne({ accounts: [{ type: 'twitch', id: foreign, name: 'copyforeign' }], plan_tier: 'pro' });
await redis.hSet(`token:${token}`, { id: channel, login: 'copyfixture', display_name: 'Copy Fixture' });

const now = new Date();
const assetDoc = (name, mediaType, mimeType, extra = {}) => ({ ownerUserID: String(owner.insertedId), ownerChannelID: channel, ownerChannelName: 'copyfixture',
  uploadedByUserID: String(owner.insertedId), originalName: name, displayName: name, fileName: name, extension: name.split('.').pop(), mimeType, mediaType, bytes: 100,
  bucket: 'fixture', s3Key: `fixture/copy-reports/${name}`, storageUrl: `https://fixture-bucket.invalid/copy-reports/${name}`, proxyPath: null, scope: 'private',
  marketplaceStatus: 'not_listed', libraryCount: 1, triggerReferenceCount: 0, alertReferenceCount: 0, extensionReferenceCount: 0, deletedAt: null, createdAt: now, updatedAt: now, ...extra });
const docs = { video: assetDoc('Moon_meme.mp4', 'video', 'video/mp4'), audio: assetDoc('boom.mp3', 'audio', 'audio/mpeg'),
  foreign: assetDoc('theirs.mp4', 'video', 'video/mp4', { ownerChannelID: foreign, ownerChannelName: 'copyforeign' }) };
const ids = Object.fromEntries(Object.entries((await MediaAssetSchema.collection.insertMany(Object.values(docs))).insertedIds).map(([i, id]) => [Object.keys(docs)[i], String(id)]));
await UserMediaLibraryItemSchema.collection.insertOne({ channelID: channel, channelName: 'copyfixture', addedByUserID: String(owner.insertedId), assetID: docs.video._id,
  relationType: 'owner_upload', localAlias: 'Moon meme', quotaBytesCharged: 0, assetScope: 'private', mediaType: 'video', isActive: true, deletedAt: null, createdAt: now, updatedAt: now });

const base = 'http://127.0.0.1:3000';
async function call(method, path, body, expected = 200) {
  const response = await fetch(base + path, { method, headers: { ...(body === undefined ? {} : { 'Content-Type': 'application/json' }), Authorization: `Bearer ${token}` },
    ...(body === undefined ? {} : { body: JSON.stringify(body) }) });
  const text = await response.text();
  assert.equal(response.status, expected, `${method} ${path}: ${text.slice(0, 400)}`);
  try { return JSON.parse(text); } catch { return text; }
}
const sleep = ms => new Promise(r => setTimeout(r, ms));
async function until(predicate, message) { for (let i = 0; i < 200; i++) { const value = await predicate(); if (value) return value; await sleep(30); } throw new Error(message); }
function socket(ns, auth) {
  const messages = [], ws = new WebSocket(base.replace('http:', 'ws:') + '/socket.io/?EIO=4&transport=websocket');
  ws.addEventListener('message', event => {
    const raw = String(event.data);
    if (raw.startsWith('0')) ws.send(`40${ns},${JSON.stringify(auth)}`);
    else if (raw === '2') ws.send('3');
    else if (raw.startsWith(`42${ns},`)) messages.push(JSON.parse(raw.slice(raw.indexOf(',') + 1)));
    else if (raw.startsWith(`40${ns},`)) messages.push(['__connected']);
  });
  const emit = (event, payload) => ws.send(`42${ns},${JSON.stringify([event, payload])}`);
  return { ws, messages, ns, emit };
}
const rows = () => mongo.connection.db.collection('activity_logs').find({ channelID: channel, kind: 'system', name: 'media_copy' }).toArray();
// Row ids are the dedupe keys (no insertion order): pick rows by what they say.
const pick = (list, test, what) => { const hit = list.filter(test); assert.equal(hit.length, 1, `${what}: ${JSON.stringify(list.map(r => r.data))}`); return hit[0]; };
// Rows are buffered and written in batches: a refused report is proven by a later accepted one landing without it.
const report = (extra = {}) => ({ assetId: ids.video, kind: 'vp9', failed: false, hw: true, stepDowns: 0, loadMs: 900, startMs: 420, stalls: 2, stallMs: 1300,
  dropped: 30, frames: 1000, durationMs: 6000, playId: `play-${Math.random().toString(36).slice(2, 10)}`, ...extra });
const link = id => `https://api.domdimabot.com/media/${id}?k=fixturesignature0000ab`;

// 1. Old trigger page: reports count only for files the API really sent to the channel.
const page = socket(`/overlays/triggers/${channel}`, {});
await until(() => page.messages.some(m => m[0] === 'connected' || m[0] === '__connected'), 'trigger page connected');
await sleep(200);
page.emit('media-played', report({ playId: 'never-sent' }));                         // no delivery yet
await call('POST', `/triggers/${channel}/send`, { url: link(ids.video), mediaType: 'video/mp4', volume: 80, name: 'Moon_meme' });
await until(() => page.messages.some(m => m[0] === 'trigger'), 'trigger delivered');
page.emit('media-played', { ...report(), kind: 'mp4' });                             // unknown kind
page.emit('media-played', { ...report(), assetId: 'https://fixture-bucket.invalid/x' }); // URL-shaped id
page.emit('media-played', { ...report(), triggerID: 'https://x/y' });                // URL-shaped trigger id
page.emit('media-played', { ...report(), channelID: foreign, playId: 'first' });     // accepted: channel from the socket
page.emit('media-played', report({ playId: 'second' }));                             // one page got it once: no allowance left
await call('POST', `/triggers/${channel}/send`, { url: link(ids.foreign), mediaType: 'video/mp4', volume: 80 });
page.emit('media-played', report({ assetId: ids.foreign, playId: 'foreign' }));      // delivered, but another channel's private file
await call('POST', `/triggers/${channel}/send`, { url: link(ids.audio), mediaType: 'audio/mpeg', volume: 80 });
page.emit('media-played', report({ assetId: ids.audio, kind: 'original', playId: 'audio' })); // audio never reports
await call('POST', `/triggers/${channel}/send`, { url: link(ids.video), mediaType: 'video/mp4', volume: 80 });
page.emit('media-played', report({ kind: 'h264', stepDowns: 2, startMs: 5200, stalls: 0, stallMs: 0, dropped: 0, playId: 'third' }));
await until(async () => (await rows()).length >= 2, 'two trigger-page rows');
await sleep(1500);
let found = await rows();
assert.equal(found.length, 2, JSON.stringify(found.map(r => r.data)));
const first = pick(found, r => r.data.kind === 'vp9', 'the first delivery'), third = pick(found, r => r.data.kind === 'h264', 'the third delivery');
assert.equal(first.ref, ids.video); assert.equal(first.outcome, 'ok');
assert.deepEqual({ kind: first.data.kind, page: first.data.page, file: first.data.file, startMs: first.data.startMs, loadMs: first.data.loadMs,
  stalls: first.data.stalls, stallMs: first.data.stallMs, dropped: first.data.dropped, frames: first.data.frames, hw: first.data.hw },
  { kind: 'vp9', page: 'trigger', file: 'Moon meme', startMs: 420, loadMs: 900, stalls: 2, stallMs: 1300, dropped: 30, frames: 1000, hw: true });
assert.deepEqual([third.data.kind, third.data.stepDowns, third.data.startMs], ['h264', 2, 5200]);
console.log('PASS trigger page: one row per delivered showing (copy, load/start, stalls, frames, hw); undelivered, repeated, foreign, audio and malformed reports dropped');

// A second socket on the same (tokenless) namespace gets its own allowance only: it cannot use up the real page's.
const stranger = socket(`/overlays/triggers/${channel}`, {});
await until(() => stranger.messages.some(m => m[0] === 'connected' || m[0] === '__connected'), 'second trigger socket connected');
await sleep(200);
await call('POST', `/triggers/${channel}/send`, { url: link(ids.video), mediaType: 'video/mp4', volume: 80 });
await until(() => stranger.messages.some(m => m[0] === 'trigger'), 'second socket got the trigger');
for (const playId of ['x1', 'x2', 'x3']) stranger.emit('media-played', report({ kind: 'original', playId }));
await sleep(300);
page.emit('media-played', report({ kind: 'webp', playId: 'real-page' }));
await until(async () => (await rows()).length >= 4, 'stranger + real page rows');
await sleep(1500);
found = await rows();
assert.equal(found.filter(r => r.data.kind === 'original').length, 1, 'the second socket reported once (its own allowance)');
assert.equal(found.filter(r => r.data.kind === 'webp').length, 1, 'the real page still reported');
stranger.ws.close();
console.log('PASS a second socket on the namespace cannot use the real page\'s allowance');

// 2. Overlay Studio OBS source (Moon's setup): channel from the overlay, no delivery needed, failed start = failed row.
const studio = '/overlay-studio/' + channel;
let state = (await call('GET', studio)).data;
state = (await call('POST', `${studio}/scenes/${state.scenes[0].id}/publish`, { revision: state.revision })).data;
const peer = socket('/overlay-studio/' + state.scenes[0].publicId, { clientId: crypto.randomUUID() });
await until(() => peer.messages.some(m => m[0] === 'overlay-state'), 'Studio peer ready');
peer.emit('media-played', report({ eventId: 'evt-1', kind: 'hevc', playId: 'studio-1' }));
peer.emit('media-played', report({ eventId: 'evt-1', kind: 'hevc', playId: 'studio-1' })); // the same showing twice
peer.emit('media-played', report({ eventId: 'evt-2', kind: null, failed: true, startMs: null, stepDowns: 3, dropped: null, frames: null, hw: null, playId: 'studio-2' }));
peer.emit('media-played', report({ assetId: ids.foreign, eventId: 'evt-3', playId: 'studio-3' }));
await until(async () => (await rows()).length >= 6, 'two Studio rows');
await sleep(1500);
found = await rows();
assert.equal(found.length, 6, JSON.stringify(found.map(r => r.data)));
const studioRows = found.filter(r => r.data.page === 'studio');
assert.equal(studioRows.length, 2);
const played = pick(studioRows, r => r.outcome === 'ok', 'Studio played'), failed = pick(studioRows, r => r.outcome === 'failed', 'Studio failed');
assert.deepEqual([played.data.page, played.data.kind, played.data.eventId, played.outcome], ['studio', 'hevc', 'evt-1', 'ok']);
assert.deepEqual([failed.data.kind, failed.outcome, failed.reason, failed.data.stepDowns], [null, 'failed', 'no_start', 3]);
console.log('PASS Overlay Studio: copy row per showing, repeat deduped, a file that never started is a failed row, foreign private file dropped');

// 3. No URL, bucket or storage key anywhere in what was stored.
for (const row of found) {
  const text = JSON.stringify(row);
  assert(!/https?:|fixture-bucket|s3Key|copy-reports\/|\?k=/.test(text), `no URL or storage key in the row: ${text}`);
  assert(Object.keys(row.data).length <= 12, 'twelve flat data keys at most');
}
console.log('PASS rows hold no URL, signed link, bucket or storage key');

page.ws.close(); peer.ws.close();
await mongo.connection.close(); redis.destroy();
process.exit(0);
