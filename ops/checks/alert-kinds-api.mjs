// Watch streak and mod anniversary alerts (2026-11-24): Twitch chat notices become Studio alerts on OBS pages that know
// them (protocol 2+), with count looks, default looks for designs and layers saved before them, and old editor tabs.
// Run only with saas-ops disposable databases:
//   scripts/saas-ops verify api-<run> --check ops/checks/alert-kinds-api.mjs --dependency mongo --dependency redis \
//     --test-env ops/checks/overlay-fixtures/test-env.json --fixtures ops/checks/overlay-fixtures
import assert from 'node:assert/strict';
const { getMongoDBConnection } = await import('/app/dist/utils/databases/mongodb.database.js');
const { getDragonflyClient } = await import('/app/dist/utils/databases/dragonfly.database.js');
await getMongoDBConnection('alert-kinds-check');
const redis = await getDragonflyClient('alert-kinds-check');
const { default: Users } = await import('/app/dist/schemas/users.schema.js');
const { DomainEventSchema } = await import('/app/dist/schemas/domain_event.schema.js');
const { Studio, token: publicToken } = await import('/app/dist/overlays/store.js');
const { makeDesign, makeScene } = await import('/app/dist/overlays/model.js');
const { legacyStarterDesign } = await import('/app/dist/overlays/default-alerts-migration.js');

const en = '990611', es = '990612';
for (const [id, language] of [[en, 'en'], [es, 'es']]) {
  await Users.collection.insertOne({ accounts: [{ type: 'twitch', id }], plan_tier: 'pro', language });
  await redis.hSet('token:kinds-' + id, { id, login: 'fixture', display_name: 'Fixture' });
}
// A studio saved before watch streaks: the old starter (four events), a taller design without them, a general alert layer
// (follows) and a Bits-only layer, published as they were.
const four = design => { const { sub, bits, follow, raid } = design.events; return { ...design, events: { sub, bits, follow, raid } }; };
const tall = { ...four(makeDesign('tall', 'Tall')), width: 560, height: 400 };
const scene = makeScene('main', 'My overlay', 'starter'); scene.publicId = publicToken();
const general = scene.widgets.find(w => w.kind === 'alert'); general.events = ['sub', 'bits', 'follow', 'raid']; delete general.eventsVersion;
scene.widgets.push({ id: 'bits-only', kind: 'alert', x: 0, y: 0, width: 640, height: 192, visible: true, locked: false, designId: 'tall', events: ['bits'] });
scene.published = { width: scene.width, height: scene.height, widgets: structuredClone(scene.widgets), waitFor: scene.waitFor, designs: [legacyStarterDesign(), tall] }; scene.revision = 1;
await Studio.create({ _id: en, schemaVersion: 1, revision: 0, scenes: [scene], designs: [legacyStarterDesign(), tall] });

const base = 'http://127.0.0.1:3000';
async function req(method, path, body, status = 200, id = en) {
  const r = await fetch(base + path, { method, headers: { Authorization: 'Bearer kinds-' + id, ...(body ? { 'Content-Type': 'application/json' } : {}) }, ...(body ? { body: JSON.stringify(body) } : {}) });
  const text = await r.text(); assert.equal(r.status, status, `${method} ${path}: ${text.slice(0, 300)}`);
  return JSON.parse(text);
}
const data = async (...args) => (await req(...args)).data;
const texts = layout => Object.fromEntries(layout.widgets.filter(w => w.kind === 'text').map(w => [w.id, w.text]));
const layer = (state, id) => state.scenes[0].widgets.find(w => w.id === id);

// 1. Loading: the general layer plays the new events, the Bits-only layer does not; designs get the default looks; the
//    overlay still counts as published (draft and OBS copy are read the same way) and nothing was written.
let state = await data('GET', '/overlay-studio/' + en);
assert.deepEqual(layer(state, general.id).events, ['sub', 'bits', 'follow', 'raid', 'streak', 'modiversary']);
assert.equal(layer(state, general.id).eventsVersion, 1);
assert.deepEqual(layer(state, 'bits-only').events, ['bits']);
const starter = state.designs.find(d => d.id === 'starter');
assert.equal(starter.events.streak.widgets.find(w => w.id === 'badge').library, 'dima-streak-badge');
assert.deepEqual(texts(starter.events.streak), { kicker: 'Watch streak', name: '$(user)', amount: '$(twitch.streak)', unit: 'streams' });
assert.deepEqual(texts(starter.events.modiversary), { kicker: 'Mod anniversary', name: '$(user)', amount: '$(twitch.modiversary)', unit: 'months' });
const card = state.designs.find(d => d.id === 'tall').events.streak.widgets.find(w => w.id === 'card');
assert.deepEqual([card.x, card.y, card.width], [77, 150.3, 462], 'the default look fits a 560×400 design (scaled 0.7, centred)');
assert.equal(state.live?.main, true, 'loading the new events does not make the overlay look unpublished');
const published = (await data('GET', `/overlay-studio/public/${scene.publicId}`)).snapshot;
assert.deepEqual(published.widgets.find(w => w.id === general.id).events, ['sub', 'bits', 'follow', 'raid', 'streak', 'modiversary'], 'OBS reads the published layer the same way');
assert.deepEqual(published.widgets.find(w => w.id === 'bits-only').events, ['bits']);
assert.equal(published.designs.find(d => d.id === 'starter').events.streak.widgets.find(w => w.id === 'badge').mediaUrl, '/overlay-library/v1/badge-streak.webp');
const raw = await Studio.findById(en).lean();
assert.equal(raw.designs[0].events.streak, undefined, 'nothing is written on load');
assert.equal(raw.scenes[0].widgets.find(w => w.id === general.id).eventsVersion, undefined);

// 2. New studios: every event, in the owner's language.
const esState = await data('GET', '/overlay-studio/' + es, undefined, 200, es);
assert.deepEqual(texts(esState.designs[0].events.streak), { kicker: 'Racha de visualización', name: '$(user)', amount: '$(twitch.streak)', unit: 'streams' });
assert.equal(texts(esState.designs[0].events.modiversary).kicker, 'Aniversario de moderación');
assert.deepEqual(esState.scenes[0].widgets.find(w => w.kind === 'alert').events, ['sub', 'bits', 'follow', 'raid', 'streak', 'modiversary']);

// 3. The current editor's choice sticks; an editor tab from before can't undo it.
layer(state, general.id).events = ['sub', 'bits', 'follow', 'raid', 'streak'];
state = await data('PUT', '/overlay-studio/' + en, { ...state, writer: 3 });
assert.deepEqual(layer(state, general.id).events, ['sub', 'bits', 'follow', 'raid', 'streak']);
assert.equal((await Studio.findById(en).lean()).scenes[0].widgets.find(w => w.id === general.id).eventsVersion, 1);
const old = structuredClone(state); layer(old, general.id).events = ['sub', 'follow', 'raid', 'bits']; delete layer(old, general.id).eventsVersion;
for (const design of old.designs) { delete design.events.streak; delete design.events.modiversary; }
state = await data('PUT', '/overlay-studio/' + en, { ...old, writer: 2 });
assert.deepEqual(layer(state, general.id).events, ['sub', 'follow', 'raid', 'bits', 'streak'], 'old tab: streak stays on, mod anniversary stays off');
assert.ok(state.designs.find(d => d.id === 'starter').events.streak, 'old tab: the saved layouts stay');
state = await data('GET', '/overlay-studio/' + en);
assert.deepEqual(layer(state, general.id).events, ['sub', 'follow', 'raid', 'bits', 'streak']);

// 4. Count looks: exactly 7, 10 or more, and one for a year of moderating; every event can wait for the others.
layer(state, general.id).events = ['sub', 'bits', 'follow', 'raid', 'streak', 'modiversary'];
const look = (id, name, text, rule) => ({ id, name, enabled: true, ...rule, layout: { duration: 4, widgets: [{ id: 't', kind: 'text', x: 0, y: 0, width: 400, height: 60, visible: true, locked: false, text }] } });
const design = state.designs.find(d => d.id === 'starter');
design.variants = { ...design.variants, streak: [look('seven', 'Seven', 'SEVEN $(user) $(twitch.streak)', { min: 7, max: 7 }), look('ten', 'Ten plus', 'TEN $(user) $(twitch.streak)', { min: 10 })],
  modiversary: [look('year', 'A year', 'YEAR $(user) $(twitch.modiversary)', { min: 12, max: 12 })] };
state.scenes[0].waitFor = ['tts', 'trigger', 'clip', 'sub', 'bits', 'follow', 'raid', 'streak', 'modiversary'];
state = await data('PUT', '/overlay-studio/' + en, { ...state, writer: 3 });
assert.equal(state.scenes[0].waitFor.length, 9);
assert.deepEqual(state.designs.find(d => d.id === 'starter').variants.streak.map(v => [v.min, v.max]), [[7, 7], [10, undefined]]);
const bad = structuredClone(state); bad.designs[0].variants = { follow: [look('f', 'F', 'x', { min: 1 })] };
assert.match((await req('PUT', '/overlay-studio/' + en, { ...bad, writer: 3 }, 400)).message, /Invalid variant event/);
state = await data('POST', `/overlay-studio/${en}/scenes/main/publish`, { revision: state.revision });

// 5. OBS pages: one on the new page (protocol 2), one on an older page (protocol 1).
function page(protocol) {
  const ws = new WebSocket(base.replace('http:', 'ws:') + '/socket.io/?EIO=4&transport=websocket'), ns = `/overlay-studio/${scene.publicId}`, messages = [];
  const auth = { clientId: crypto.randomUUID(), ...(protocol ? { protocol, build: 'main-abcdef' } : {}) };
  ws.addEventListener('message', event => { const m = String(event.data); if (m.startsWith('0')) ws.send(`40${ns},${JSON.stringify(auth)}`); else if (m === '2') ws.send('3'); else messages.push(m); });
  return { ws, ready: () => messages.some(m => m.includes('overlay-state')),
    events: () => messages.filter(m => m.startsWith(`42${ns},`)).map(m => JSON.parse(m.slice(m.indexOf(',') + 1))).filter(e => e[0] === 'overlay-event').map(e => e[1]) };
}
const until = async (fn, label) => { for (let i = 0; i < 200; i++) { if (await fn()) return; await new Promise(r => setTimeout(r, 50)); } throw new Error(label); };
const fresh = page(2), older = page(1);
await until(() => fresh.ready() && older.ready(), 'overlay state');
await new Promise(r => setTimeout(r, 1200));
let n = 0;
const journal = (event, type = 'channel.chat.notification') => DomainEventSchema.create({ eventKey: `kinds-${++n}`, source: 'twitch-eventsub', sourceEventId: `kinds-${n}`, type, topic: 'channel', channelID: en,
  schemaVersion: 1, occurredAt: new Date(), journaledAt: new Date(), expiresAt: new Date(Date.now() + 600000), payload: { event }, metadata: {} });
const notice = (type, extra) => ({ broadcaster_user_id: en, broadcaster_user_login: 'fixture', broadcaster_user_name: 'Fixture', chatter_user_id: 'ada1', chatter_user_login: 'ada', chatter_user_name: 'Ada',
  chatter_is_anonymous: false, color: '', badges: [], system_message: '', message_id: crypto.randomUUID(), message: { text: '', fragments: [] }, notice_type: type,
  source_broadcaster_user_id: null, watch_streak: null, modiversary: null, ...extra });
const streak12 = await journal(notice('watch_streak', { watch_streak: { streak_count: 12, channel_points_awarded: 450 } }));
const streak7 = await journal(notice('watch_streak', { watch_streak: { streak_count: 7, channel_points_awarded: 450 } }));
const streak5 = await journal(notice('watch_streak', { watch_streak: { streak_count: 5, channel_points_awarded: 450 } }));
const mod6 = await journal(notice('modiversary', { modiversary: { months: 6 } }));
const mod12 = await journal(notice('modiversary', { modiversary: { months: 12 } }));
await journal(notice('watch_streak', { source_broadcaster_user_id: '424242', watch_streak: { streak_count: 99, channel_points_awarded: 450 } }));
await journal(notice('announcement'));
const follow = await journal({ broadcaster_user_id: en, user_id: 'f1', user_login: 'follower', user_name: 'Follower' }, 'channel.follow.received');
await until(() => fresh.events().some(e => e.id === `alert-${follow._id}`) && older.events().some(e => e.id === `alert-${follow._id}`), 'follow reaches both pages');
assert.deepEqual(fresh.events().map(e => [e.id, e.kind]), [[`alert-${streak12._id}`, 'streak'], [`alert-${streak7._id}`, 'streak'], [`alert-${streak5._id}`, 'streak'],
  [`alert-${mod6._id}`, 'modiversary'], [`alert-${mod12._id}`, 'modiversary'], [`alert-${follow._id}`, 'follow']], 'shared-chat copies and other notices are not alerts');
assert.deepEqual(older.events().map(e => e.kind), ['follow'], 'an older OBS page never gets them');
const shown = async event => (await data('GET', `/overlay-studio/public/${scene.publicId}/events/alert-${event._id}`)).layouts;
assert.deepEqual(texts((await shown(streak12)).starter), { t: 'TEN Ada 12' });
assert.deepEqual(texts((await shown(streak7)).starter), { t: 'SEVEN Ada 7' });
assert.deepEqual(texts((await shown(streak5)).starter), { kicker: 'Watch streak', name: 'Ada', amount: '5', unit: 'streams' }, 'no look matches: the default');
assert.deepEqual(texts((await shown(mod6)).starter), { kicker: 'Mod anniversary', name: 'Ada', amount: '6', unit: 'months' });
assert.deepEqual(texts((await shown(mod12)).starter), { t: 'YEAR Ada 12' });

// 6. Studio tests: only pages that play them; an older page is told to refresh.
const sent = await data('POST', `/overlay-studio/${en}/test-alert`, { kind: 'streak', user: 'Luna', amount: 30 });
assert.equal(sent.clients, 1);
await until(() => fresh.events().filter(e => e.kind === 'streak').length === 4, 'test streak');
const test = fresh.events().at(-1);
assert.deepEqual(texts((await data('GET', `/overlay-studio/public/${scene.publicId}/events/${test.id}`)).layouts.starter), { t: 'TEN Luna 30' });
fresh.ws.close(); await new Promise(r => setTimeout(r, 500));
assert.match((await req('POST', `/overlay-studio/${en}/test-alert`, { kind: 'modiversary', amount: 3 }, 409)).message, /Refresh this browser source/);
assert.deepEqual(await data('POST', `/overlay-studio/${en}/preview`, { kind: 'modiversary', texts: ['$(user) · $(twitch.modiversary)', '$(twitch.streak)'], user: 'Ada', amount: 6 }), ['Ada · 6', '0']);
assert.deepEqual(await data('POST', `/overlay-studio/${en}/preview`, { kind: 'streak', texts: ['$(user) · $(twitch.streak)'], user: 'Ada', amount: 12 }), ['Ada · 12']);
older.ws.close();
console.log('PASS alert kinds: watch streaks + mod anniversaries from chat notices (shared-chat copies and other notices skipped), only on protocol-2 OBS pages, count looks (exactly/at least/default), default looks fitted for old designs in the owner language, general layers get them and Bits-only layers do not, old editor tabs keep the choice, published status unchanged, 9 wait categories, Studio test + refresh hint, preview text');
process.exit(0);
