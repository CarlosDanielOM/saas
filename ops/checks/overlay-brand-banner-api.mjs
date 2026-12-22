// The logo banner's verification on the actual API (overlays/live/brand_banner.live.ts, LOGO_BANNER_DISCOUNT.md 1, 2 and 4).
// saas-ops only (api target), disposable databases; about a minute (the check itself runs every 15 s):
//   scripts/saas-ops verify api-<run> --dependency mongo --dependency redis \
//     --test-env ops/checks/overlay-fixtures/test-env.json --fixtures ops/checks/overlay-fixtures \
//     --check ops/checks/overlay-brand-banner-api.mjs
// Covers: saving cleans the layer and keeps it last (a second one is refused); the Studio status names the first thing to
// fix for an unpublished overlay, no source, an old page, no report, a browser tab, a source of another size, a hidden
// banner and an offline stream; the Valkey key billing reads appears only when all of it passes, holds no overlay link,
// expires within 45 s and goes when OBS leaves the scene or the stream ends; sessions open and
// close in Mongo without the link; sessions a dead process left open are closed and their keys deleted at startup.
import assert from 'node:assert/strict';
const { getMongoDBConnection } = await import('/app/dist/utils/databases/mongodb.database.js');
const { getDragonflyClient } = await import('/app/dist/utils/databases/dragonfly.database.js');
const mongo = await getMongoDBConnection('brand-banner-check'); const redis = await getDragonflyClient('brand-banner-check');
const { default: Users } = await import('/app/dist/schemas/users.schema.js');
const { BrandBannerSessions, bannerKey, createBrandBannerVerifier, liveBannerStore } = await import('/app/dist/overlays/live/brand_banner.live.js');
const { OVERLAY_PROTOCOL } = await import('/app/dist/overlays/protocol.js');
const base = 'http://127.0.0.1:3000', channel = '700000301', LIVE = 'site:analytics:live:channels', key = bannerKey(channel);
await Users.collection.insertMany([{ accounts: [{ type: 'twitch', id: channel, name: 'banner_fixture' }], plan_tier: 'free', language: 'en' }, { accounts: [{ type: 'twitch', id: '700000302' }], plan_tier: 'free' }]);
await redis.hSet('token:banner-owner', { id: channel, login: 'banner_fixture', display_name: 'Banner' });
await redis.hSet('token:banner-other', { id: '700000302', login: 'other', display_name: 'Other' });
async function call(path, { method = 'GET', body, token = 'banner-owner', status = 200 } = {}) {
  const res = await fetch(`${base}/overlay-studio/${path}`, { method, headers: { 'Content-Type': 'application/json', Authorization: `Bearer ${token}` }, ...(body === undefined ? {} : { body: JSON.stringify(body) }) });
  const data = await res.json(); assert.equal(res.status, status, `${method} ${path}: ${JSON.stringify(data)}`); return data.data;
}
const until = async (fn, label, seconds = 20) => { let last; for (let i = 0; i < seconds * 10; i++) { last = await fn(); if (last) return last; await new Promise(r => setTimeout(r, 100)); } throw new Error('Timeout: ' + label); };
const status = () => call(`${channel}/brand-banner?scene=${scene().id}`);
const reasonIs = (reason, label = reason) => until(async () => (await status()).reason === reason, `reason ${label}`, 3);
// The API under test polls Twitch itself, finds nobody (no network) and rewrites this list, so the loops below set it again.
const live = on => redis.set(LIVE, JSON.stringify(on ? [{ channelID: channel, channel: 'banner_fixture', streamId: '1', title: 'Fixture', gameName: 'Chess', viewers: 1, startedAt: new Date().toISOString(), fetchedAt: new Date(Date.now() + 600_000).toISOString(), botPlatforms: ['twitch'], planTier: 'free' }] : []));

// Saving: one banner per overlay, no style, visible, its own shape and at least its minimum, always last.
let studio = await call(channel); const scene = () => studio.scenes[0];
await call(`${channel}/brand-banner`, { token: 'banner-other', status: 403 });
assert.equal((await status()).reason, 'no-banner');
const layer = { id: 'logo', kind: 'brand-banner', configVersion: 1, config: { design: '03' }, x: 1900, y: -50, width: 20, height: 900, visible: false, locked: false, opacity: 0.01, color: '#000000', name: 'x' };
const shape = { id: 'over', kind: 'shape', configVersion: 1, x: 0, y: 0, width: 1920, height: 1080, visible: true, locked: false, color: '#335577' };
scene().width = 1920; scene().height = 1080;
scene().widgets = [layer, { ...layer, id: 'logo2' }, shape]; await call(channel, { method: 'PUT', body: studio, status: 400 });
scene().widgets = [layer, shape]; studio = await call(channel, { method: 'PUT', body: studio });
let saved = scene().widgets.at(-1);
assert.deepEqual([saved.id, saved.width, saved.height, saved.visible, saved.opacity, saved.color, saved.name], ['logo', 375, 102, true, undefined, undefined, undefined]);
// The place is the streamer's: a banner that sticks out is saved as sent and only earns nothing.
assert.deepEqual([saved.x, saved.y], [1900, -50]); assert.equal((await status()).reason, 'off-canvas');
Object.assign(scene().widgets.at(-1), { x: 1505, y: 40 }); studio = await call(channel, { method: 'PUT', body: studio }); saved = scene().widgets.at(-1);
assert.equal((await status()).reason, 'not-published');
studio = await call(`${channel}/scenes/${scene().id}/publish`, { method: 'POST', body: { revision: studio.revision } });
const publicId = scene().publicId, ns = `/overlay-studio/${publicId}`;
assert.equal((await status()).reason, 'no-source');
console.log('PASS saving cleans the banner layer, keeps it last and refuses a second one.');

/** An OBS page: reports what `sends` says each time. */
async function page(auth) {
  const ws = new WebSocket(base.replace('http:', 'ws:') + '/socket.io/?EIO=4&transport=websocket'), states = [];
  ws.addEventListener('message', event => { const m = String(event.data); if (m.startsWith('0')) ws.send(`40${ns},${JSON.stringify({ clientId: crypto.randomUUID(), ...auth })}`); else if (m === '2') ws.send('3'); else if (m.startsWith(`42${ns},["overlay-state"`)) states.push(JSON.parse(m.slice(m.indexOf(',') + 1))[1]); });
  const state = await until(() => states.at(-1), 'overlay-state');
  assert(!JSON.stringify(state).includes('sceneId'), 'the page never gets the internal scene id');
  return { state, close: () => ws.close(), report: bannerState => ws.send(`42${ns},${JSON.stringify(['overlay-health', { revision: state.revision, issue: null, bannerState }])}`) };
}
const good = { layerId: 'logo', obs: true, active: true, shown: true, visible: true, viewport: { width: 1920, height: 1080 }, box: { x: saved.x, y: saved.y, width: saved.width, height: saved.height }, loaded: true, hiddenBy: null };
await live(true);
const old = await page({ protocol: 2, build: 'main-OLD' }); old.report(good); await reasonIs('old-source'); old.close();
const obs = await page({ protocol: OVERLAY_PROTOCOL, build: 'main-CHECK1234' });
await until(async () => (await status()).reason === 'no-report', 'no-report', 20);
for (const [change, reason] of [[{ obs: false }, 'not-obs'], [{ active: false }, 'source-hidden'], [{ viewport: { width: 960, height: 540 } }, 'source-size'], [{ viewport: { width: 1920, height: 1200 } }, 'source-size'],
  [{ hiddenBy: 'opacity' }, 'banner-hidden'], [{ loaded: false }, 'updating'], [{ box: { ...good.box, height: 1 } }, 'banner-hidden'], [{ box: null }, 'banner-hidden'], [{ layerId: 'other' }, 'updating'], [{ box: { x: 'NaN' } }, 'no-report']]) { obs.report({ ...good, ...change }); await reasonIs(reason, JSON.stringify(change)); }
assert.equal(await redis.exists(key), 0, 'nothing so far earned the discount');
await live(false); obs.report(good); await reasonIs('stream-offline');
console.log('PASS every failing check is named in the Studio and none writes the discount key.');

// All good: the next check writes the key billing reads.
await until(async () => { await live(true); obs.report(good); return redis.exists(key); }, 'the key');
const value = JSON.parse(await redis.get(key)), ttl = await redis.ttl(key);
assert.deepEqual(Object.keys(value).sort(), ['design', 'sceneId', 'since']); assert.equal(value.design, '03'); assert.equal(value.sceneId, scene().id);
assert(Math.abs(Date.now() - value.since) < 20_000); assert(ttl > 25 && ttl <= 45, `ttl ${ttl}`);
const on = await status(); assert.deepEqual([on.verified, on.reason, on.since], [true, null, value.since]); assert(!JSON.stringify(on).includes(publicId));
const session = await until(() => BrandBannerSessions.findOne({ channelId: channel, endedAt: null }).lean(), 'the session', 3);
assert(!JSON.stringify(session).includes(publicId), 'no overlay link in the session');
// The owner's admin panel: the same status, the open session, no overlay link; owner only.
await redis.hSet('token:banner-admin', { id: '533538623', login: 'cdom201', display_name: 'CDOM201' });
const admin = async (token, id = channel) => { const res = await fetch(`${base}/admin-site/users/${id}/brand-banner`, { headers: token ? { Authorization: `Bearer ${token}` } : {} }); return { status: res.status, text: await res.text() }; };
assert.deepEqual([(await admin()).status, (await admin('banner-owner')).status, (await admin('banner-admin', 'x')).status], [401, 403, 400]);
let panel = await admin('banner-admin'); assert.equal(panel.status, 200, panel.text); assert(!panel.text.includes(publicId), 'no overlay link in the admin');
panel = JSON.parse(panel.text).data;
assert.deepEqual([panel.verified, panel.reason, panel.live, panel.design, panel.since, panel.sessions.length, panel.sessions[0].design, panel.sessions[0].endedAt], [true, null, true, '03', value.since, 1, '03', null]);
panel = JSON.parse((await admin('banner-admin', '700000302')).text).data; assert.deepEqual([panel.verified, panel.reason, panel.sessions], [false, 'no-banner', []]);
assert.equal(await mongo.connection.db.collection('overlay_studios').countDocuments({ _id: '700000302' }), 0, 'reading the panel creates no Studio');
// The owner's list of every channel showing it now.
const list = async token => { const res = await fetch(`${base}/admin-site/brand-banners`, { headers: token ? { Authorization: `Bearer ${token}` } : {} }); return { status: res.status, text: await res.text() }; };
assert.deepEqual([(await list()).status, (await list('banner-owner')).status], [401, 403]);
await live(true); const showing = await list('banner-admin'); assert.equal(showing.status, 200, showing.text); assert(!showing.text.includes(publicId), 'no overlay link in the list');
assert.deepEqual(JSON.parse(showing.text).data, { channels: [{ channelID: channel, login: 'banner_fixture', design: '03', since: value.since, viewers: 1 }] });
// Without Twitch data the row stays, named from the account.
await live(false); assert.deepEqual(JSON.parse((await list('banner-admin')).text).data.channels.map(row => [row.login, row.viewers]), [['banner_fixture', null]]); await live(true);
// OBS leaves the scene: gone at the next check, and the session says why.
await until(async () => { await live(true); obs.report({ ...good, active: false }); return !(await redis.exists(key)); }, 'the key goes');
const ended = await until(() => BrandBannerSessions.findOne({ _id: session._id, endedAt: { $ne: null } }).lean(), 'the session ends', 3); assert.equal(ended.endReason, 'source-hidden');
assert.deepEqual(JSON.parse((await list('banner-admin')).text).data, { channels: [] }, 'and it leaves the list');
panel = JSON.parse((await admin('banner-admin')).text).data; assert.deepEqual([panel.verified, panel.reason, panel.sessions[0].endReason], [false, 'source-hidden', 'source-hidden']);
// Back on, then the stream ends.
await until(async () => { await live(true); obs.report(good); return redis.exists(key); }, 'back on');
await until(async () => { await live(false); obs.report(good); return !(await redis.exists(key)); }, 'offline');
assert.equal((await BrandBannerSessions.findOne({ channelId: channel }).sort({ startedAt: -1 }).lean()).endReason, 'stream-offline');
console.log('PASS the discount key appears only while everything passes, holds no link, and goes with the scene or the stream.');

// A process that died: its open session and its key end when the next one starts.
await BrandBannerSessions.create({ channelId: '700000399', sceneId: 's', design: '01', startedAt: new Date(), endedAt: null });
await redis.set(bannerKey('700000399'), '{}');
await createBrandBannerVerifier(liveBannerStore).restore();
assert.equal(await redis.exists(bannerKey('700000399')), 0); assert.equal((await BrandBannerSessions.findOne({ channelId: '700000399' }).lean()).endReason, 'restart');
await BrandBannerSessions.init(); const indexes = await BrandBannerSessions.collection.indexes();
assert(indexes.some(index => index.expireAfterSeconds === 400 * 86_400), 'sessions expire after 400 days'); assert(indexes.some(index => index.partialFilterExpression), 'open sessions are indexed');
obs.close();
console.log('PASS sessions left open are closed at startup; Mongo indexes exist.');
process.exit(0);
