// Stage overlay-fixtures/private-s3.mjs alongside pet-runtime-fixtures and oauth-providers.mjs.
import '/tmp/saas-fixtures/private-s3.mjs';
/** Exact-candidate API check. Only disposable Mongo/Redis plus staged pet-runtime-fixtures. */
import assert from 'node:assert/strict';
import { createHash, randomBytes, randomUUID } from 'node:crypto';
import { createRequire } from 'node:module';
import { once } from 'node:events';
import { spawn } from 'node:child_process';
const { WebSocket } = createRequire('/app/package.json')('ws');
const { GridFSBucket, ObjectId } = createRequire('/app/package.json')('mongodb');
assert.match(process.env.MONGO_URI, /saas_ops_oauth_beta_test$/, 'disposable database required');
assert.equal(process.env.KOKORO_TTS_URL, 'http://pet-kokoro.test');
const { getMongoDBConnection } = await import('/app/dist/utils/databases/mongodb.database.js');
const { getDragonflyClient } = await import('/app/dist/utils/databases/dragonfly.database.js');
const mongo = await getMongoDBConnection('pet-runtime-check');
const redis = await getDragonflyClient('pet-runtime-check');
// Custom widgets (`uses: pets`) hear the real playback start and terminal claim through Dragonfly `widget-feed`.
const petFeedSub = redis.duplicate(); await petFeedSub.connect(); const petFeed = [];
await petFeedSub.subscribe('widget-feed', message => { const item = JSON.parse(message); if (item.type === 'pet') petFeed.push(item.data); });
const { PetRequest, PetRuntime } = await import('/app/dist/schemas/pet_runtime.schema.js');
const { PetSettingsSchema } = await import('/app/dist/schemas/pet_settings.schema.js');
const { upsertChannelTtsSettings } = await import('/app/dist/schemas/channel_tts_settings.schema.js');
const { OAuthSession } = await import('/app/dist/schemas/oauth_session.schema.js');
const { ChannelAIPersonalitySchema } = await import('/app/dist/schemas/channel_ai_personality.schema.js');
const { PetReadiness } = await import('/app/dist/pets/readiness.schema.js');
const { admitPetAction } = await import('/app/dist/pets/admission.js');
const { defaultPetMoods } = await import('/app/dist/pets/moods.js');
const { invalidatePet, notifyPet, runtimeFor } = await import('/app/dist/pets/state.js');
const { AI_CREDITS_CACHE_SCHEMA_VERSION } = await import('/app/dist/utils/billing.js');
const owner = '99003101', other = '99003102', base = 'http://127.0.0.1:3000';
const failFirstMoods = process.env.DIMA046_MOOD_FAILURES === 'first';
const inserted = await mongo.connection.db.collection('users').insertMany([
  { name: 'Pet owner', plan_tier: 'premium', polar_sh_customer_id: 'pet-test-customer', accounts: [{ type: 'twitch', id: owner, name: 'pet_owner' }] },
  { name: 'Other owner', plan_tier: 'pro', accounts: [{ type: 'twitch', id: other, name: 'pet_other' }] }
]);
const ownerId = String(inserted.insertedIds[0]);
for (const [token, id] of [['pet-owner-token', owner], ['pet-other-token', other]]) await redis.hSet(`token:${token}`, { id, login: id, display_name: 'Pet fixture' });
async function credits(status = 'available') {
  await redis.del(`twitch:${owner}:ai:exhaust`, `${owner}:ai:exhaust`);
  await redis.set(`twitch:${owner}:ai:credits`, JSON.stringify({ version: AI_CREDITS_CACHE_SCHEMA_VERSION,
    used: status === 'exhausted' ? 100 : 0, limit: 100, balance: status === 'exhausted' ? 0 : 100,
    available: status !== 'unavailable', status, updatedAt: new Date().toISOString() }));
}
await credits();
const mongoOnlyRecovery = process.env.DOMAIN_EVENTS_WAKEUPS_ENABLED?.toLowerCase() === 'false';
const pause = ms => new Promise(resolve => setTimeout(resolve, ms));
async function until(fn, message, timeout = 10_000) {
  const end = Date.now() + timeout;
  while (Date.now() < end) { const value = await fn(); if (value) return value; await pause(30); }
  throw new Error(`Timed out: ${message}`);
}
async function call(path, { token, method = 'GET', body } = {}) {
  const response = await fetch(base + path, { method, redirect: 'manual', headers: { 'Content-Type': 'application/json',
    ...(token ? { Authorization: `Bearer ${token}` } : {}) }, ...(body === undefined ? {} : { body: JSON.stringify(body) }) });
  return { status: response.status, headers: response.headers, body: response.status === 302 ? null : await response.json() };
}
async function mint(browser = 'oauth-beta-browser-owner', scope = 'profile:read credits:read desktop:connect pet:read pet:receive pet:control pet:playback:select') {
  const verifier = randomBytes(32).toString('base64url');
  const start = await call('/oauth/authorize?' + new URLSearchParams({ client_id: 'dima-desktop', response_type: 'code', scope,
    redirect_uri: 'http://127.0.0.1:42781/oauth/callback', state: verifier,
    code_challenge: createHash('sha256').update(verifier).digest('base64url'), code_challenge_method: 'S256', device_name: 'Fixture PC' }));
  assert.equal(start.status, 302, JSON.stringify(start.body));
  const id = new URL(start.headers.get('location')).searchParams.get('request');
  const decision = await call(`/oauth/requests/${id}/decision`, { method: 'POST', token: browser, body: { approve: true } });
  assert.equal(decision.status, 200);
  const exchange = await call('/oauth/token', { method: 'POST', body: { client_id: 'dima-desktop', grant_type: 'authorization_code',
    code: new URL(decision.body.redirect_uri).searchParams.get('code'), code_verifier: verifier, redirect_uri: 'http://127.0.0.1:42781/oauth/callback' } });
  assert.equal(exchange.status, 200); return exchange.body;
}
const sockets = [], connectedClients = [];
const renewal = setInterval(() => { for (const client of connectedClients) {
  if (!client.lease || client.renewing || client.ws.readyState !== WebSocket.OPEN) continue;
  const lease = client.lease; client.renewing = true;
  void client.send('pet:lease', { v: 1, action: 'renew', leaseId: lease.leaseId, generation: lease.generation })
    .then(ack => { if (client.lease?.leaseId === lease.leaseId) client.lease = ack.ok ? ack.data : null; })
    .catch(() => { client.lease = null; }).finally(() => { client.renewing = false; });
} }, 5000); renewal.unref();
async function connect(namespace, auth, reject = false, needsSnapshot = true) {
  const ws = new WebSocket('ws://127.0.0.1:3000/socket.io/?EIO=4&transport=websocket');
  sockets.push(ws);
  const events = [], acks = new Map(); let sequence = 0, joined = false, joinedInfo, failure;
  ws.on('message', raw => {
    const message = raw.toString();
    if (message === '2') return ws.send('3');
    if (message.startsWith('0')) return ws.send(`40${namespace},${JSON.stringify(auth)}`);
    if (message.startsWith(`40${namespace},`)) { joined = true; joinedInfo = JSON.parse(message.slice(`40${namespace},`.length)); }
    if (message.startsWith(`44${namespace},`)) failure = JSON.parse(message.slice(`44${namespace},`.length));
    if (message.startsWith(`42${namespace},`)) {
      const packet = JSON.parse(message.slice(`42${namespace},`.length)), [event, data] = packet;
      if (namespace === '/desktop' || namespace === '/pet') {
        assert.equal(packet.length, 2, `${namespace} wire event must be exactly [event, object], without a recovery offset`);
        assert.equal(typeof event, 'string'); assert.ok(data && typeof data === 'object' && !Array.isArray(data));
      }
      events.push({ event, data, offset: packet.length > 2 ? packet.at(-1) : undefined, receivedAt: Date.now() }); if (events.length > 500) events.shift();
    }
    if (message.startsWith(`43${namespace},`)) {
      const rest = message.slice(`43${namespace},`.length), bracket = rest.indexOf('[');
      acks.get(Number(rest.slice(0, bracket)))?.(JSON.parse(rest.slice(bracket))[0]); acks.delete(Number(rest.slice(0, bracket)));
    }
  });
  await once(ws, 'open');
  await until(() => failure || joined, 'namespace authentication');
  if (reject) { assert.ok(failure, 'namespace must reject'); ws.close(); return failure; }
  assert.ok(!failure, JSON.stringify(failure));
  const result = { ws, events, get joinedInfo() { return joinedInfo; },
    send(event, data) { const id = ++sequence; return new Promise((resolve, rejectAck) => {
      const timer = setTimeout(() => { acks.delete(id); rejectAck(new Error(`Missing ack ${event}`)); }, 5000);
      acks.set(id, value => { clearTimeout(timer); resolve(value); }); ws.send(`42${namespace},${id}${JSON.stringify([event, data])}`);
    }); },
    event(event, predicate = () => true, timeout = 10_000) { return until(() => events.find(item => item.event === event && predicate(item.data))?.data, event, timeout); },
    mark() { return events.length; },
    latestSnapshot() { return events.filter(item => item.event === 'pet:snapshot').at(-1)?.data; }
  };
  if (needsSnapshot) await result.event('pet:snapshot'); connectedClients.push(result); return result;
}
const assetId = new ObjectId(), foreignAsset = new ObjectId();
const gif = Buffer.from('R0lGODlhAQABAIAAAAAAAP///yH5BAEAAAAALAAAAAABAAEAAAIBRAA7', 'base64');
const upload = new GridFSBucket(mongo.connection.db, { bucketName: 'private_assets' }).openUploadStreamWithId(assetId, 'pet.gif', { metadata: { owner, mime: 'image/gif' } });
const stored = once(upload, 'finish'); upload.end(gif); await stored;
await mongo.connection.db.collection('asset_libraries').insertMany([
  { _id: owner, usedBytes: gif.length, assets: [{ id: String(assetId), name: 'pet.gif', kind: 'image', mime: 'image/gif', bytes: gif.length, width: 1, height: 1, state: 'ready', createdAt: new Date().toISOString() }] },
  { _id: other, usedBytes: 1, assets: [{ id: String(foreignAsset), name: 'foreign.gif', kind: 'image', mime: 'image/gif', bytes: 1, width: 1, height: 1, state: 'ready', createdAt: new Date().toISOString() }] }
]);
const settingsPath = `/pets/${owner}/settings`;
let configuration = (await call(settingsPath, { token: 'pet-owner-token' })).body.data;
assert.equal(configuration.schemaVersion, 3);
assert.equal(await PetSettingsSchema.countDocuments(), 0);
const save = async change => {
  const result = await call(settingsPath, { method: 'PUT', token: 'pet-owner-token', body: { revision: configuration.revision, settings: change(configuration.settings) } });
  assert.equal(result.status, 200, JSON.stringify(result.body)); configuration = result.body.data; return configuration;
};
await save(settings => ({ ...settings, appearance: { kind: 'png', idleAssetId: String(assetId), talkingAssetId: String(assetId) }, enabled: true, behavior: { ...settings.behavior, cooldownSeconds: 0 } }));
// Decoration corruption cannot disable the configured pet or reject its parent save.
await PetSettingsSchema.updateOne({ userId: ownerId }, { $set: { 'settings.moods': { enabled: true, holdMs: -1, emotions: null } } });
configuration = (await call(settingsPath, { token: 'pet-owner-token' })).body.data;
assert.deepEqual(configuration.settings.moods, defaultPetMoods());
assert.equal(configuration.runtime.enabled, true, 'corrupt decoration does not disable the pet');
await save(settings => ({ ...settings, name: 'Resilient pet', moods: { enabled: true, holdMs: 'invalid' } }));
assert.equal(configuration.settings.name, 'Resilient pet');
assert.deepEqual(configuration.settings.moods, defaultPetMoods(), 'invalid submitted mood data defaults off while the parent saves');
await save(settings => ({ ...settings, moods: { ...defaultPetMoods(), enabled: true } }));
assert.equal(configuration.moods.enabled, true, 'the next valid settings save works normally');
await save(settings => ({ ...settings, name: 'Dima', moods: defaultPetMoods() }));
const desktopToken = await mint(), secondToken = await mint(), foreignToken = await mint('oauth-beta-browser-other');
const narrow = await mint('oauth-beta-browser-owner', 'desktop:connect pet:read');
assert.ok((await connect('/desktop', { v: 1, accessToken: narrow.access_token }, true)).message.includes('insufficient_scope'));
// Unrelated site namespaces retain actual Socket.IO recovery.
const site = await connect('/site/analytics/registered-channels', {}, false, false);
await site.event('registered-channels');
const sitePacket = site.events.find(item => item.event === 'registered-channels');
assert.ok(site.joinedInfo.pid && sitePacket.offset, 'global recovery remains configured');
site.ws.terminate(); await pause(100);
const restoredSite = await connect('/site/analytics/registered-channels', { pid: site.joinedInfo.pid, offset: sitePacket.offset }, false, false);
assert.equal(restoredSite.joinedInfo.sid, site.joinedInfo.sid, 'existing namespace restores its session');
const desktop = await connect('/desktop', { v: 1, accessToken: desktopToken.access_token });
assert.equal((await desktop.event('desktop:hello')).sessionId, desktopToken.session_id);
assert.ok((await desktop.event('desktop:hello')).features.includes('mouth-smile'), 'DIMA-052 hello advertises the additive capability');
await connect('/desktop', { v: 1, accessToken: desktopToken.access_token, pid: desktop.joinedInfo.pid, offset: 'stale' }, true);
const overlap = await connect('/desktop', { v: 1, accessToken: desktopToken.access_token });
await connect('/desktop', { v: 1, accessToken: desktopToken.access_token }, true);
const second = await connect('/desktop', { v: 1, accessToken: secondToken.access_token });
const foreign = await connect('/desktop', { v: 1, accessToken: foreignToken.access_token });
const ready = { v: 1, audioReady: true, renderReady: true, vtsReady: true };
assert.equal((await desktop.send('pet:ready', ready)).ok, true);
assert.equal((await second.send('pet:ready', ready)).ok, true);
let runtime = (await call(`/pets/${owner}/runtime`, { token: 'pet-owner-token' })).body.data;
assert.deepEqual(Object.keys(runtime).sort(), ['active', 'generation', 'sessions', 'v']);
assert.equal(runtime.sessions.length, 2, 'same OAuth session is one aggregate candidate');
assert.equal(runtime.sessions.find(session => session.sessionId === desktopToken.session_id).audioReady, true);
assert.ok(!runtime.sessions.some(session => session.sessionId === foreignToken.session_id));
let foreignSettings = structuredClone(configuration.settings);
foreignSettings.playback = { target: 'desktop', desktopSessionId: foreignToken.session_id, vtsSessionId: null };
const foreignSave = await call(settingsPath, { method: 'PUT', token: 'pet-owner-token', body: { revision: configuration.revision, settings: foreignSettings } });
assert.equal(foreignSave.status, 409, JSON.stringify({ body: foreignSave.body, sessionId: foreignToken.session_id, moods: foreignSettings.moods }));
const select = (token, roles, revision = configuration.revision) => call('/v1/me/pet/playback', { method: 'PUT', token,
  body: { commandId: randomUUID(), revision, roles } });
let result = await select(desktopToken.access_token, ['audio', 'vts']); assert.equal(result.status, 200); configuration = result.body;
const acquire = async client => { const ack = await client.send('pet:lease', { v: 1, action: 'acquire' }); assert.equal(ack.ok, true, JSON.stringify(ack)); client.lease = ack.data; return ack.data; };
await save(settings => ({ ...settings, appearance: { ...settings.appearance, kind: 'vts' } }));
let lease = await acquire(desktop);
assert.equal((await overlap.send('pet:lease', { v: 1, action: 'acquire' })).error.code, 'player_not_selected' /* unready overlap */);
await overlap.send('pet:ready', { ...ready, audioReady: false });
// Lease acquisition and the overlap's changed readiness each publish asynchronously.
// Drain those observed notifications before measuring an unchanged readiness call.
await until(() => {
  const last = desktop.events.filter(item => item.event === 'pet:snapshot').at(-1);
  return last?.data.settingsRevision === configuration.revision && last.data.lease?.leaseId === lease.leaseId && Date.now() - last.receivedAt >= 200;
}, 'previous readiness and lease snapshots settled');
const before = desktop.mark();
await desktop.send('pet:ready', ready); await pause(150);
const readinessSnapshots = desktop.events.slice(before).filter(item => item.event === 'pet:snapshot');
assert.ok(readinessSnapshots.length <= 1, `unchanged readiness does not republish snapshots: ${JSON.stringify(readinessSnapshots.map(item => ({ revision: item.data.settingsRevision, generation: item.data.generation, lease: item.data.lease?.leaseId })))}`);
const action = (text = 'Hello pet', operation = 'talk') => ({ channelId: owner, operation, text,
  origin: { kind: 'chat-command', id: randomUUID(), occurredAt: new Date().toISOString() }, actionKey: 'command:pet:0', actor: { userId: owner, displayName: 'Fixture' } });
async function separateProducer(input, env = {}) {
  const child = spawn(process.execPath, ['/tmp/saas-fixtures/producer.mjs'], { stdio: ['pipe', 'pipe', 'pipe'], env: { ...process.env, ...env } });
  let stdout = '', stderr = '';
  child.stdout.on('data', chunk => { stdout = (stdout + chunk).slice(-65536); });
  child.stderr.on('data', chunk => { stderr = (stderr + chunk).slice(-4096); });
  const timer = setTimeout(() => child.kill('SIGKILL'), 8000);
  child.stdin.end(JSON.stringify(input));
  const [code] = await once(child, 'close'); clearTimeout(timer);
  assert.equal(code, 0, stderr);
  const line = stdout.split('\n').find(line => line.startsWith('PET_RESULT:'));
  assert.ok(line, stdout); const result = JSON.parse(line.slice('PET_RESULT:'.length));
  assert.notEqual(result.pid, process.pid); assert.equal(result.peers, 0); return result;
}
const identityFor = (play, seq, phase = 'started') => ({ v: 1, requestId: play.requestId, leaseId: play.leaseId, generation: play.generation, seq, phase, positionMs: phase === 'ended' ? 500 : 0 });
const assertNoReplay = async client => { await pause(150); assert.equal(client.events.filter(item => item.event === 'pet:play').length, 0); };
if (mongoOnlyRecovery) {
  // Neither this API nor its separate producer may publish hints. Recovery must
  // discover durable acceptance without a healthy notifyPet shortcut.
  const started = Date.now();
  const produced = await separateProducer(action('Mongo-only durable recovery'));
  assert.ok(produced.result, JSON.stringify(produced));
  assert.equal(produced.result.status, 'queued', 'producers queue; only the API starts requests');
  assert.ok(produced.elapsedMs < 2000, 'disabled hints must not delay admission');
  const requestId = produced.result.requestId;
  const play = await desktop.event('pet:play', data => data.requestId === requestId, 25_000);
  assert.ok(Date.now() - started < 25_000, '15-second bounded recovery plus provider/scheduling allowance');
  const playIndex = desktop.events.findIndex(item => item.event === 'pet:play' && item.data.requestId === requestId);
  assert.equal(desktop.events[playIndex - 1]?.data.request.status, 'ready');
  assert.equal((await desktop.send('pet:playback', identityFor(play, 0))).ok, true);
  assert.equal((await desktop.send('pet:playback', identityFor(play, 1, 'ended'))).ok, true);
  await desktop.event('pet:request', data => data.request.requestId === requestId && data.request.status === 'completed', 25_000);
  await until(() => desktop.latestSnapshot()?.active === null && second.latestSnapshot()?.active === null, 'Mongo-only terminal recovery reaches all renderers', 25_000);
  assert.equal((await PetRequest.findById(requestId).lean()).status, 'completed');
  assert.equal(desktop.events.filter(item => item.event === 'pet:play' && item.data.requestId === requestId).length, 1);
  assert.equal((await redis.lRange('pet:test:provider-calls', 0, -1)).map(JSON.parse).filter(item => item.kind === 'tts').length, 1);
  clearInterval(renewal); for (const socket of sockets) socket.close();
  console.log('PASS pet Mongo-only recovery: separate producer, hints disabled, bounded play/terminal recovery, no replay');
  process.exit(0);
}
const projected = await PetReadiness.findById(ownerId).lean();
assert.ok(projected && projected.expiresAt <= projected.authorizationExpiresAt);
// Isolate malformed projections from the live API refresh loop so every fence case is deterministic.
const shadowId = new ObjectId(), shadowChannel = '99003109';
await mongo.connection.db.collection('users').insertOne({ _id: shadowId, plan_tier: 'premium', accounts: [{ type: 'twitch', id: shadowChannel }] });
await PetSettingsSchema.create({ userId: shadowId, revision: configuration.revision, settings: configuration.settings, updatedAt: new Date() });
await PetRuntime.create({ _id: String(shadowId), channelId: shadowChannel, generation: lease.generation,
  lease: { leaseId: 'shadow-lease', holderPeerId: 'unconnected-shadow', expiresAt: new Date(Date.now() + 60_000) } });
for (const change of [{ generation: lease.generation + 1 }, { settingsRevision: configuration.revision + 1 },
  { sessionId: secondToken.session_id }, { expiresAt: new Date(0) }, { authorizationExpiresAt: new Date(0) }]) {
  await PetReadiness.replaceOne({ _id: String(shadowId) }, { ...projected, _id: String(shadowId), ...change }, { upsert: true });
  assert.equal((await separateProducer({ ...action('Stale readiness fence'), channelId: shadowChannel })).error, 'vts_unavailable');
}
await Promise.all([PetReadiness.deleteOne({ _id: String(shadowId) }), PetSettingsSchema.deleteOne({ userId: shadowId }),
  PetRuntime.deleteOne({ _id: String(shadowId) }), mongo.connection.db.collection('users').deleteOne({ _id: shadowId })]);
const input = action();
await assert.rejects(admitPetAction({ ...input, origin: { ...input.origin, id: '' } }), /invalid_origin/);
assert.equal((await desktop.send('pet:lease', { v: 1, action: 'renew', leaseId: lease.leaseId, generation: lease.generation + 1 })).error.code, 'stale_lease');
assert.equal((await desktop.send('pet:lease', { v: 1, action: 'renew', leaseId: { $ne: null }, generation: lease.generation })).error.code, 'invalid_message');
await until(() => PetReadiness.findOne({ _id: ownerId, generation: lease.generation, settingsRevision: configuration.revision, sessionId: desktopToken.session_id }).lean(), 'API publishes generation-bound VTS readiness');
const produced = await separateProducer(input);
assert.ok(produced.result, JSON.stringify(produced));
const concurrent = await Promise.all([admitPetAction(input), admitPetAction(input)]);
assert.equal(produced.result.requestId, concurrent[0].requestId);
assert.equal(concurrent[0].requestId, concurrent[1].requestId);
const requestId = concurrent[0].requestId;
await assert.rejects(admitPetAction({ ...input, text: 'changed' }), /idempotency_conflict/);
const play = await desktop.event('pet:play', data => data.requestId === requestId);
assert.equal(Object.hasOwn(desktop.events.find(item => item.event === 'pet:request' && item.data.request.requestId === requestId && item.data.request.status === 'ready').data.request, 'mood'), false, 'default-off requests have no mood field');
const playIndex = desktop.events.findIndex(item => item.event === 'pet:play' && item.data.requestId === requestId);
assert.equal(desktop.events[playIndex - 1]?.event, 'pet:request', 'selected socket receives ready immediately before the sole play');
assert.equal(desktop.events[playIndex - 1]?.data.request.status, 'ready');
assert.equal(desktop.events[playIndex - 1]?.data.request.requestId, requestId);
assert.equal(play.audio.durationMs, 500);
assert.ok(Number.isSafeInteger(play.startBefore));
assert.ok(!play.audio.url.includes('/speech/audio/'));
const media = await fetch(base + new URL(play.audio.url).pathname + new URL(play.audio.url).search);
// The Standard voice stub's real MP3 (pet-runtime-fixtures/providers.mjs), delivered byte for byte.
assert.equal(media.status, 200); assert.equal((await media.arrayBuffer()).byteLength, (await import('node:fs')).statSync('/tmp/saas-fixtures/pet-standard.mp3').size);
assert.match(media.headers.get('content-type') || '', /audio\/mpeg/);
assert.match(media.headers.get('cache-control'), /no-store/);
assert.equal((await fetch(base + `/pets/playback/${requestId}/audio`)).status, 401);
// A busy pet queues new requests (TTS queue for pet.talk) instead of failing busy.
const waitingTalk = await admitPetAction(action('Busy'));
assert.equal(waitingTalk.status, 'queued');
assert.equal((await PetRequest.findById(waitingTalk.requestId).lean()).lane, 'tts');
assert.equal((await call(`/pets/${owner}/requests/${waitingTalk.requestId}/cancel`, { method: 'POST', token: 'pet-owner-token', body: { commandId: randomUUID() } })).status, 200);
assert.equal((await PetRequest.findById(waitingTalk.requestId).lean()).status, 'cancelled', 'a queued request can be cancelled before it starts');
assert.equal((await desktop.send('pet:playback', identityFor(play, 0))).ok, true);
await until(() => PetRequest.findOne({ _id: requestId, status: 'playing' }).lean(), 'persist actual playing');
const mouth = { ...identityFor(play, 0), value: 0.5 }; delete mouth.phase;
const burst = await Promise.all([desktop.send('pet:mouth', mouth), desktop.send('pet:playback', identityFor(play, 1, 'progress'))]);
assert.ok(burst.every(ack => ack.ok));
const injected = desktop.events.filter(item => item.event === 'pet:mouth').length + overlap.events.filter(item => item.event === 'pet:mouth').length;
assert.equal(injected, 1, 'one selected VTS peer, even during same-session overlap');
const mouthController = [desktop, overlap].find(client => client.events.some(item => item.event === 'pet:mouth'));
const assertMouthRelay = async (producer, controller, sample, expected) => {
  // The existing lossy telemetry limit is 40 ms; each assertion needs an admitted sample.
  await pause(45);
  const marks = new Map(connectedClients.map(client => [client, client.mark()]));
  assert.deepEqual(await producer.send('pet:mouth', sample), { ok: true, data: {} });
  const relayed = () => [...marks].flatMap(([client, mark]) => client.events.slice(mark)
    .filter(item => item.event === 'pet:mouth').map(item => ({ client, data: item.data })));
  await until(() => relayed().length, 'elected-controller mouth relay');
  assert.equal(relayed().length, 1, 'a mouth sample reaches only the elected VTS socket');
  assert.equal(relayed()[0].client, controller);
  assert.deepEqual(relayed()[0].data, expected, 'legacy frames retain exactly their prior keys');
};
assert.deepEqual(await mouthController.send('desktop:features', { v: 1, features: ['mouth-smile'] }), { ok: true, data: {} });
await assertMouthRelay(desktop, mouthController, { ...mouth, seq: 1, smile: .75 }, { ...mouth, seq: 1, smile: .75 });
assert.deepEqual(await mouthController.send('desktop:features', { v: 1, features: ['moods'] }), { ok: true, data: {} });
await assertMouthRelay(desktop, mouthController, { ...mouth, seq: 2, smile: .75 }, { ...mouth, seq: 2 });
assert.deepEqual(await mouthController.send('desktop:features', { v: 1, features: ['mouth-smile', 'future'] }), { ok: true, data: {} });
let mouthSequence = 3;
for (const smile of [null, '.5', -.01, 1.01]) {
  const sample = { ...mouth, seq: mouthSequence++ };
  await assertMouthRelay(desktop, mouthController, { ...sample, smile }, sample);
}
const cachedMouth = { ...mouth, seq: mouthSequence++ };
await assertMouthRelay(desktop, mouthController, cachedMouth, cachedMouth);
console.log('PASS DIMA-052 mouth: hello/subset negotiation, elected modern controller, exact legacy keys, invalid smile dropped and cached-client compatibility');
overlap.ws.close();
assert.equal((await desktop.send('pet:playback', identityFor(play, 2, 'ended'))).ok, true);
await until(() => desktop.latestSnapshot()?.active === null && second.latestSnapshot()?.active === null, 'terminal wake reaches every renderer');
await desktop.event('pet:request', data => data.request.requestId === requestId && data.request.status === 'completed');
assert.equal((await admitPetAction(input)).status, 'completed');
const widgetPet = () => petFeed.filter(item => item.id === requestId);
await until(() => widgetPet().length === 2, 'pet widget events');
assert.deepEqual(widgetPet().map(item => [item.kind, item.phase, item.result]), [['talk', 'speaking', null], ['talk', 'done', 'completed']], 'widgets: speaking at playback start, done once at the end');
assert.ok(widgetPet().every(item => item.text && !('prompt' in item) && !('ownerId' in item) && !('origin' in item)), 'only what the pet said');
assert.equal((await fetch(base + new URL(play.audio.url).pathname + new URL(play.audio.url).search)).status, 403);
assert.equal((await redis.lRange('pet:test:provider-calls', 0, -1)).map(JSON.parse).filter(item => item.kind === 'tts').length, 1);
const firstBilling = (await redis.lRange('pet:test:billing-events', 0, -1)).map(JSON.parse);
assert.equal(firstBilling.length, 1, 'completed replay performs no duplicate ingest');
assert.equal(firstBilling[0].external_id, `${requestId}:tts`);
assert.equal(firstBilling[0].metadata.request_id, `${requestId}:tts`);
assert.equal(firstBilling[0].metadata.usage_source, 'pet');
// Exact-image diagnostics: accepted delivery/fetch/start/terminal and rejected ACK/fetch are observable without payloads.
assert.equal((await desktop.send('pet:playback', identityFor(play, 99, 'started'))).ok, false);
const diagnosticRows = await until(async () => {
  const keys = await redis.keys(`logger:twitch:${owner}:info:*`);
  const rows = (await Promise.all(keys.map(key => redis.get(key)))).filter(Boolean).map(JSON.parse)
    .map(entry => entry.data).filter(data => data.component === 'pet_playback' && data.requestId === requestId);
  return ['ready', 'play_delivery', 'audio_fetch', 'playback_report', 'terminal', 'playback_rejected'].every(event => rows.some(row => row.event === event)) && rows.some(row => row.event === 'audio_fetch' && row.accepted === false) ? rows : null;
}, 'request-scoped diagnostic lifecycle');
await until(async () => {
  const keys = await redis.keys('logger:twitch:global:info:*');
  const rows = (await Promise.all(keys.map(key => redis.get(key)))).filter(Boolean).map(JSON.parse);
  return rows.some(entry => entry.data?.component === 'pet_playback' && entry.data.requestId === requestId && entry.data.event === 'audio_fetch' && entry.data.accepted === false && entry.data.reason === 'invalid_ticket');
}, 'missing ticket fetch produces safe global diagnostic');
const deliveryDiagnostic = diagnosticRows.find(row => row.event === 'play_delivery');
assert.equal(deliveryDiagnostic.delivered, true);
assert.equal(deliveryDiagnostic.peerKind, 'desktop');
assert(Number.isFinite(deliveryDiagnostic.emitDelayMs));
assert(Number.isFinite(deliveryDiagnostic.startRemainingMs));
assert(diagnosticRows.some(row => row.event === 'audio_fetch' && row.accepted === true));
assert(diagnosticRows.some(row => row.event === 'audio_fetch' && row.accepted === false));
assert(diagnosticRows.some(row => row.event === 'playback_report' && row.phase === 'started'));
assert(diagnosticRows.some(row => row.event === 'terminal' && row.playbackStarted === true));
for (const row of diagnosticRows) {
  for (const key of ['text', 'outputText', 'url', 'ticket', 'token', 'accessToken', 'audio']) assert.equal(Object.hasOwn(row, key), false);
}
console.log('PASS pet diagnostics: delivery timing, audio fetch outcomes, accepted start/terminal and rejected feedback correlated without private payloads');

// DIMA-046: raw cues survive independently of the provider's tag filter.
assert.equal(configuration.settings.moods.enabled, false);
assert.equal(configuration.settings.moods.holdMs, 2000);
await save(settings => ({ ...settings, moods: { ...defaultPetMoods(), enabled: true } }));
const legacySettings = structuredClone(configuration.settings); delete legacySettings.moods;
const legacySave = await call(settingsPath, { method: 'PUT', token: 'pet-owner-token', body: { revision: configuration.revision, settings: legacySettings } });
assert.equal(legacySave.status, 200, JSON.stringify(legacySave.body));
configuration = legacySave.body.data;
assert.equal(configuration.settings.moods.enabled, true, 'an older client omitting moods preserves the saved switch');
assert.deepEqual(configuration.settings.moods.images, {}, 'Mongo-minimized images normalize to an object on every read');
const desktopMoods = await call('/v1/me/pet', { token: desktopToken.access_token });
assert.equal(desktopMoods.status, 200);
assert.deepEqual(desktopMoods.body.moods, { available: true, enabled: true, holdMs: 2000, emotions: defaultPetMoods().emotions });
await PetRuntime.updateOne({ _id: ownerId }, { $set: { notBefore: new Date(0) } });
await acquire(desktop);

// Pet speech uses the channel filters even when ordinary channel TTS is disabled.
await redis.set('twitch:global:tts:emotes', JSON.stringify(['Kappa']));
await redis.set(`twitch:${owner}:emote-catalog:v1`, JSON.stringify({ emotes: [{ id: 'native1', name: 'Pog' }], checkedAt: new Date().toISOString(), retryAt: Date.now() + 3600000 }));
await upsertChannelTtsSettings(owner, { enabled: false, filters: { skipEmotes: true, stripLinks: true, normalizeWhitespace: true, maxLength: 30 } });
const filteredInput = action('Kappa Pog [happy] Hello example.com  world');
const filtered = await admitPetAction(filteredInput);
const filteredPlay = await desktop.event('pet:play', data => data.requestId === filtered.requestId);
const filteredRecord = await PetRequest.findById(filtered.requestId).lean();
assert.equal(filteredRecord.text, filteredInput.text, 'stored idempotency input remains raw');
assert.equal(filteredRecord.outputText, 'Hello [link] world');
const firstMood = failFirstMoods ? 'neutral' : 'happy';
assert.equal(filteredRecord.mood, firstMood);
assert.equal(desktop.events.find(item => item.event === 'pet:request' && item.data.request.requestId === filtered.requestId && item.data.request.status === 'ready').data.request.mood, firstMood);
assert.equal((await redis.lRange('pet:test:provider-calls', 0, -1)).map(JSON.parse).at(-1).body.text, filteredRecord.outputText);
const filteredBilling = (await redis.lRange('pet:test:billing-events', 0, -1)).map(JSON.parse).find(item => item.external_id === `${filtered.requestId}:tts`);
assert.equal(filteredBilling.metadata.characters, filteredRecord.outputText.length);
// This virtual player has actually finished. An error now requests a fenced
// stop and cannot stand in for confirmed silence on a legacy desktop.
const filteredAudioUrl = new URL(filteredPlay.audio.url);
assert.equal((await fetch(base + filteredAudioUrl.pathname + filteredAudioUrl.search)).status, 200, 'mood extraction failure cannot block private audio delivery');
assert.equal((await desktop.send('pet:playback', identityFor(filteredPlay, 0, 'started'))).ok, true);
assert.equal((await desktop.send('pet:playback', identityFor(filteredPlay, 1, 'ended'))).ok, true);
assert.equal((await PetRequest.findById(filtered.requestId).lean()).status, 'completed', 'speech completes even when optional extraction throws');
assert.equal((await PetRequest.findById(filtered.requestId).lean()).mood, firstMood, 'terminal transition never changes the chosen mood');
// Emotes from other channels are not in this channel's catalog; chat-tagged names still skip them, like $(tts).
const taggedInput = { ...action('hola pookyDerp evilto8PAM Pog'), emoteNames: ['pookyDerp', 'evilto8PAM', 7] };
const tagged = await admitPetAction(taggedInput);
const taggedPlay = await desktop.event('pet:play', data => data.requestId === tagged.requestId);
const taggedRecord = await PetRequest.findById(tagged.requestId).lean();
assert.deepEqual(taggedRecord.emoteNames, ['pookyDerp', 'evilto8PAM'], 'only valid tagged emote names persist');
assert.equal(taggedRecord.outputText, 'hola');
assert.equal(taggedRecord.mood, 'neutral', 'neutral is explicit with moods enabled and no cue');
assert.equal((await redis.lRange('pet:test:provider-calls', 0, -1)).map(JSON.parse).at(-1).body.text, 'hola');
await desktop.send('pet:playback', identityFor(taggedPlay, 0, 'ended'));
const emptyCounts = { providers: await redis.lLen('pet:test:provider-calls'), billing: await redis.lLen('pet:test:billing-events') };
const empty = await admitPetAction(action('Kappa [happy]'));
const emptyRecord = await until(() => PetRequest.findOne({ _id: empty.requestId, status: 'failed', errorCode: 'no_speakable_text' }).lean(), 'empty filtered speech fails');
assert.ok(!emptyRecord.privateDir);
assert.equal(await redis.lLen('pet:test:provider-calls'), emptyCounts.providers);
assert.equal(await redis.lLen('pet:test:billing-events'), emptyCounts.billing);
await upsertChannelTtsSettings(owner, { enabled: true, filters: { skipEmotes: false, stripLinks: false, normalizeWhitespace: false, maxLength: 30 } });
const unfiltered = await admitPetAction(action('Kappa example.com 12345678901234567890'));
const unfilteredPlay = await desktop.event('pet:play', data => data.requestId === unfiltered.requestId);
const unfilteredText = (await PetRequest.findById(unfiltered.requestId).lean()).outputText;
assert.equal(unfilteredText, 'Kappa example.com 123456789012');
assert.equal((await redis.lRange('pet:test:provider-calls', 0, -1)).map(JSON.parse).at(-1).body.text, unfilteredText);
await desktop.send('pet:playback', identityFor(unfilteredPlay, 0, 'ended'));
await upsertChannelTtsSettings(owner, {});
// Redis is advisory even in a real producer process: a refused connection cannot delay Mongo admission.
// pet.talk needs Redis for its TTS queue item; an independent pet.ask is Mongo-only.
const outage = await separateProducer(action('Durable admission while Redis hints are unavailable', 'ask'), { DRAGONFLY_PORT: '1' });
assert.ok(outage.result, JSON.stringify(outage));
assert.ok(outage.elapsedMs < 2000, 'Mongo acceptance must not wait for Redis connect/reconnect');
// Explicitly prompt the healthy API after proving producer acceptance (recovery also remains enabled).
await notifyPet(ownerId);
const outagePlay = await desktop.event('pet:play', data => data.requestId === outage.result.requestId);
const firstAskBody = (await redis.lRange('pet:test:provider-calls', 0, -1)).map(JSON.parse).filter(item => item.kind === 'llm').at(-1).body;
assert.equal(JSON.stringify(firstAskBody.messages).includes('Begin your reply with exactly one emotion tag'), !failFirstMoods,
  'an instruction exception omits decoration while the first AI request still reaches playback');
await desktop.send('pet:playback', identityFor(outagePlay, 0, 'ended'));
// The next request resets request-scoped sequence, under the same lease.
const next = await admitPetAction(action('Second speech'));
const nextPlay = await desktop.event('pet:play', data => data.requestId === next.requestId);
assert.equal((await desktop.send('pet:playback', identityFor(nextPlay, 0))).ok, true);
assert.equal((await desktop.send('pet:playback', identityFor(nextPlay, 1, 'ended'))).ok, true);
// Missing required appearance is rejected before providers even with a selected desktop.
let providerCount = await redis.lLen('pet:test:provider-calls');
await save(settings => ({ ...settings, appearance: { kind: 'png', idleAssetId: null, talkingAssetId: null } }));
await assert.rejects(admitPetAction(action('Invisible PNG')), /appearance_unavailable/);
assert.equal(await redis.lLen('pet:test:provider-calls'), providerCount);
await save(settings => ({ ...settings, appearance: { kind: 'vts', idleAssetId: null, talkingAssetId: null }, playback: { target: 'browser', desktopSessionId: null, vtsSessionId: null } }));
await assert.rejects(admitPetAction(action('Missing VTS')), /vts_unavailable/);
assert.equal(await redis.lLen('pet:test:provider-calls'), providerCount);
await save(settings => ({ ...settings, appearance: { kind: 'png', idleAssetId: String(assetId), talkingAssetId: String(assetId) }, playback: { target: 'desktop', desktopSessionId: desktopToken.session_id, vtsSessionId: desktopToken.session_id } }));
await PetRuntime.updateOne({ _id: ownerId }, { $set: { notBefore: new Date(0) } }); lease = await acquire(desktop);
// Cancellation aborts a provider and never falls back/retries an ambiguous result.
await redis.set('pet:test:provider-mode', 'hold');
const cancelled = await admitPetAction(action('Cancel during synthesis'));
await until(() => PetRequest.findOne({ _id: cancelled.requestId, status: 'synthesizing' }).lean(), 'provider phase persisted');
result = await call(`/v1/me/pet/requests/${cancelled.requestId}/cancel`, { method: 'POST', token: desktopToken.access_token, body: { commandId: randomUUID() } });
assert.equal(result.body.status, 'cancelled');
await redis.del('pet:test:provider-mode');
await until(() => PetRuntime.findOne({ _id: ownerId, activeRequestId: null }).lean(), 'cancel frees runtime');
await pause(100);
assert.equal((await desktop.send('pet:lease', { v: 1, action: 'acquire' })).error.code, 'lease_unavailable', 'handover waits previous conservative lease expiry');
// Replace lease timing only in disposable Mongo so this check need not wait 15 seconds per handover.
await PetRuntime.updateOne({ _id: ownerId }, { $set: { notBefore: new Date(0) } });
lease = await acquire(desktop);
await save(settings => ({ ...settings, behavior: { ...settings.behavior, respondToChat: false, respondToEvents: false } }));
await assert.rejects(admitPetAction(action('Disabled command')), /trigger_disabled/);
const disabledEvent = action('Disabled event'); disabledEvent.origin.kind = 'twitch-event';
await assert.rejects(admitPetAction(disabledEvent), /trigger_disabled/);
await save(settings => ({ ...settings, behavior: { ...settings.behavior, respondToChat: true, respondToEvents: true } }));
await PetRuntime.updateOne({ _id: ownerId }, { $set: { notBefore: new Date(0) } }); lease = await acquire(desktop);
const countBefore = await redis.lLen('pet:test:provider-calls');
await redis.set('pet:test:provider-mode', 'ambiguous');
const failed = await admitPetAction(action('Ambiguous provider'));
await until(() => PetRequest.findOne({ _id: failed.requestId, status: 'failed' }).lean(), 'ambiguous failure is terminal');
// Our own Kokoro server costs nothing, so a connection error there falls back once to OpenRouter (the owner's
// rule); neither provider is ever asked twice for the same line.
assert.equal(await redis.lLen('pet:test:provider-calls'), countBefore + 2, 'one self-hosted attempt, one fallback, no retry');
await redis.del('pet:test:provider-mode');
// No-tool LLM is raw spoken text; its AST-looking reply never executes.
// Legacy requests have no authenticated chat provenance, but still receive normal
// channel context. Passive retrieval must validate vector hits against Mongo policy.
const { ChannelAIMemorySchema } = await import('/app/dist/schemas/channel_ai_memory.schema.js');
const { default: ChatHistory } = await import('/app/dist/classes/chat_history.js');
await ChannelAIPersonalitySchema.findOneAndUpdate({ channelID: owner }, { $set: { channel: 'pet_owner',
  personality: 'NORMAL_BOT_PERSONA_ONLY', rules: ['Keep the community welcoming.'],
  knownUsers: [{ username: 'fixture_friend', description: 'KNOWN_USER_CONTEXT_MARKER', relationship: 'friend' }] } }, { upsert: true });
await redis.del(`twitch:${owner}:chatbot:personality`);
await ChatHistory.addMessage(owner, 'fixture_friend', 'RECENT_CHAT_CONTEXT_MARKER', [], 'twitch', 'context-message');
await redis.set('site:analytics:live:channels', JSON.stringify([{ channelID: owner, channel: 'pet_owner', streamId: 'fixture-stream',
  title: 'LIVE_STREAM_CONTEXT_MARKER', gameName: 'Hollow Knight', viewers: 42, startedAt: new Date(Date.now() - 60_000).toISOString(), fetchedAt: new Date().toISOString() }]));
const loreMemoryId = new ObjectId(), factMemoryId = new ObjectId(), foreignMemoryId = new ObjectId(), sensitiveMemoryId = new ObjectId(), pendingMemoryId = new ObjectId();
const memory = (id, channelID, summary, extra = {}) => ({ _id: id, channelID, type: 'channel_lore', status: 'confirmed', risk: 'low', confidence: 0.95,
  subject: { scope: 'channel', username: '', userID: '' }, content: summary, summary, fingerprint: String(id), createdAt: new Date(), updatedAt: new Date(), ...extra });
await ChannelAIMemorySchema.collection.insertMany([
  memory(loreMemoryId, owner, 'CONFIRMED_CHANNEL_MEMORY_MARKER'),
  memory(factMemoryId, owner, 'CURRENT_USER_FACT_MARKER', { type: 'known_user_fact', subject: { scope: 'user', username: 'fixture', userID: owner } }),
  memory(foreignMemoryId, other, 'FOREIGN_CHANNEL_MUST_NOT_APPEAR'),
  memory(sensitiveMemoryId, owner, 'SENSITIVE_MEMORY_MUST_NOT_APPEAR', { risk: 'high' }),
  memory(pendingMemoryId, owner, 'PENDING_MEMORY_MUST_NOT_APPEAR', { status: 'pending_review' })
]);
await redis.set('pet:test:memory-points', JSON.stringify([loreMemoryId, foreignMemoryId, sensitiveMemoryId, pendingMemoryId].map(id => ({ id: String(id), score: 0.99,
  payload: { channel_id: owner, memory_id: String(id), status: 'confirmed', content: 'candidate', summary: 'candidate' } }))));
await redis.set('pet:test:chat-points', JSON.stringify([{ id: 1, score: 0.99, payload: { channel_id: owner, username: 'fixture_friend',
  user_id: '99003103', message: 'SEMANTIC_CHAT_CONTEXT_MARKER', timestamp: Date.now() - 60_000 } },
  { id: 2, score: 0.99, payload: { channel_id: other, username: 'other', message: 'FOREIGN_CHAT_MUST_NOT_APPEAR', timestamp: Date.now() } }]));
await upsertChannelTtsSettings(owner, { filters: { skipEmotes: true, stripLinks: true, normalizeWhitespace: true, maxLength: 30 } });
const askInput = action('Kappa [happy] example.com', 'ask');
const ask = await admitPetAction(askInput);
const askPlay = await desktop.event('pet:play', data => data.requestId === ask.requestId);
const calls = (await redis.lRange('pet:test:provider-calls', 0, -1)).map(JSON.parse);
assert.deepEqual(calls.find(item => item.kind === 'llm').body.tools, []);
const askBody = calls.filter(item => item.kind === 'llm').at(-1).body;
const askMessages = JSON.stringify(askBody.messages);
assert.equal(JSON.parse(askBody.messages.at(-1).content).message, askInput.text);
for (const marker of ['KNOWN_USER_CONTEXT_MARKER', 'RECENT_CHAT_CONTEXT_MARKER', 'CONFIRMED_CHANNEL_MEMORY_MARKER', 'CURRENT_USER_FACT_MARKER', 'SEMANTIC_CHAT_CONTEXT_MARKER', 'LIVE_STREAM_CONTEXT_MARKER']) {
  assert.ok(askMessages.includes(marker), `normal chat context reaches pet model: ${marker}`);
}
for (const marker of ['NORMAL_BOT_PERSONA_ONLY', 'FOREIGN_CHANNEL_MUST_NOT_APPEAR', 'SENSITIVE_MEMORY_MUST_NOT_APPEAR', 'PENDING_MEMORY_MUST_NOT_APPEAR', 'FOREIGN_CHAT_MUST_NOT_APPEAR']) {
  assert.ok(!askMessages.includes(marker), `pet persona and context policy preserved: ${marker}`);
}
assert.ok(askMessages.includes('friendly, playful virtual companion'), 'pet custom persona remains selected');
assert.equal(askMessages.includes('Begin your reply with exactly one emotion tag'), true, 'the next valid AI mood instruction self-heals');
assert.equal((await PetRequest.findById(ask.requestId).lean()).mood, 'happy', 'generated raw reply selects mood before filtering');
assert.ok((await redis.lRange('pet:test:context-queries', 0, -1)).map(JSON.parse).every(query =>
  query.body.filter.must.some(filter => filter.key === 'channel_id' && filter.match.value === owner)), 'all vector retrieval is channel scoped');
assert.equal(calls.filter(item => item.kind === 'tts').at(-1).body.text, 'Kappa example.com $(counter must-not-evaluate)', 'mood prefix obeys Piper cue policy without enabling emote/link filters on ask');
assert.equal((await PetRequest.findById(ask.requestId).lean()).outputText, 'Kappa example.com $(counter must-not-evaluate)');
assert.equal((await desktop.send('pet:playback', identityFor(askPlay, 0))).ok, true);
assert.equal((await desktop.send('pet:playback', identityFor(askPlay, 1, 'ended'))).ok, true);
const queued = (await redis.lRange('pet:test:billing-events', 0, -1)).map(JSON.parse);
for (const phase of ['llm', 'tts']) {
  const usageId = `${ask.requestId}:${phase}${phase === 'llm' ? ':0' : ''}`;
  const billed = queued.filter(item => item.external_id === usageId);
  assert.equal(billed.length, 1, `exactly one ${phase} ingest`);
  assert.equal(billed[0].metadata.request_id, usageId);
  assert.equal(billed[0].metadata.usage_source, 'pet');
}
const beforeAskReplay = { providers: await redis.lLen('pet:test:provider-calls'), billing: queued.length };
assert.equal((await admitPetAction(askInput)).status, 'completed');
await pause(100);
assert.equal(await redis.lLen('pet:test:provider-calls'), beforeAskReplay.providers);
assert.equal(await redis.lLen('pet:test:billing-events'), beforeAskReplay.billing);
// Verified chat gets the existing bot thread, then its own completed spoken turns.
const { resolveUserThreadForMessage, appendAssistantTurnToThread } = await import('/app/dist/utils/ai/threading/thread_router.js');
const botThread = await resolveUserThreadForMessage({ channelID: owner, userID: owner, username: 'Fixture',
  message: 'NORMAL_THREAD_CONTEXT_MARKER', planTier: 'premium', sourceMessageId: 'normal-thread-fixture' });
await appendAssistantTurnToThread({ channelID: owner, threadID: botThread.threadID, message: 'NORMAL_THREAD_REPLY_MARKER', planTier: 'premium', delivered: true });
const verifiedAsk = text => ({ ...action(text, 'ask'), actor: { userId: owner, displayName: 'Fixture', chat: { login: 'fixture', message: `!petask ${text}`, badges: [] } } });
const heardInput = verifiedAsk('PET_HEARD_USER_TURN');
const heard = await admitPetAction(heardInput);
const heardPlay = await desktop.event('pet:play', data => data.requestId === heard.requestId);
let chatCall = (await redis.lRange('pet:test:provider-calls', 0, -1)).map(JSON.parse).filter(item => item.kind === 'llm').at(-1).body;
assert.ok(JSON.stringify(chatCall.messages).includes('NORMAL_THREAD_CONTEXT_MARKER'));
assert.ok(JSON.stringify(chatCall.messages).includes('NORMAL_THREAD_REPLY_MARKER'));
assert.ok(chatCall.tools.some(tool => tool.function.name === 'AST_PARSER'));
assert.ok(chatCall.tools.every(tool => tool.function.name !== 'code_execution'));
assert.equal((await desktop.send('pet:playback', identityFor(heardPlay, 0))).ok, true);
assert.equal((await desktop.send('pet:playback', identityFor(heardPlay, 1, 'ended'))).ok, true);
const heardRow = await PetRequest.findById(heard.requestId).lean();
assert.equal(heardRow.playbackStarted, true);
await PetRequest.collection.insertMany([
  { ...heardRow, _id: randomUUID(), origin: { ...heardRow.origin, id: randomUUID() }, status: 'failed', outputText: 'FAILED_PET_REPLY_MUST_NOT_APPEAR' },
  { ...heardRow, _id: randomUUID(), origin: { ...heardRow.origin, id: randomUUID() }, actor: { ...heardRow.actor, userId: other }, outputText: 'OTHER_VIEWER_PET_REPLY_MUST_NOT_APPEAR' }
]);
const followup = await admitPetAction(verifiedAsk('What did we just discuss?'));
const followupPlay = await desktop.event('pet:play', data => data.requestId === followup.requestId);
chatCall = (await redis.lRange('pet:test:provider-calls', 0, -1)).map(JSON.parse).filter(item => item.kind === 'llm').at(-1).body;
assert.ok(chatCall.messages.some(message => message.role === 'user' && message.content.includes('PET_HEARD_USER_TURN')));
assert.ok(chatCall.messages.some(message => message.role === 'assistant' && message.content === heardRow.outputText));
assert.ok(!JSON.stringify(chatCall.messages).includes('FAILED_PET_REPLY_MUST_NOT_APPEAR'));
assert.ok(!JSON.stringify(chatCall.messages).includes('OTHER_VIEWER_PET_REPLY_MUST_NOT_APPEAR'));
await desktop.send('pet:playback', identityFor(followupPlay, 0));
await desktop.send('pet:playback', identityFor(followupPlay, 1, 'ended'));
// A stale moderator badge and model-requested level 9 cannot elevate a viewer.
await redis.set('pet:test:provider-mode', 'moderation-denied');
const deniedInput = verifiedAsk('Ban protected_fixture_user');
deniedInput.actor = { userId: '99003103', displayName: 'Pet viewer', chat: { login: 'pet_viewer', message: '!petask Ban protected_fixture_user', badges: [{ set_id: 'moderator', id: '1', info: '' }] } };
const deniedAsk = await admitPetAction(deniedInput);
const deniedPlay = await desktop.event('pet:play', data => data.requestId === deniedAsk.requestId);
chatCall = (await redis.lRange('pet:test:provider-calls', 0, -1)).map(JSON.parse).filter(item => item.kind === 'llm').at(-1).body;
assert.ok(chatCall.messages.some(message => message.role === 'tool' && /permission denied/i.test(message.content)), 'moderation enforced against refreshed viewer identity');
await desktop.send('pet:playback', identityFor(deniedPlay, 0));
await desktop.send('pet:playback', identityFor(deniedPlay, 1, 'ended'));
await redis.del('pet:test:provider-mode');
await upsertChannelTtsSettings(owner, {});
// Exhausted/unverified credits use the existing provider fallback policy.
await credits('unavailable');
await save(settings => ({ ...settings, tts: { enabled: true, provider: 'fish', language: 'es', voice: '7b5626abdaa044babfc3829ec15acf31' } }));
await PetRuntime.updateOne({ _id: ownerId }, { $set: { notBefore: new Date(0) } });
lease = await acquire(desktop);
const fallback = await admitPetAction(action('[happy] Use example.com fallback'));
const fallbackPlay = await desktop.event('pet:play', data => data.requestId === fallback.requestId);
assert.equal(fallbackPlay.audio.mimeType, 'audio/mpeg');
assert.equal((await PetRequest.findById(fallback.requestId).lean()).outputText, 'Use [link] fallback');
assert.equal((await redis.lRange('pet:test:provider-calls', 0, -1)).map(JSON.parse).at(-1).body.text, 'Use [link] fallback');
await desktop.send('pet:playback', identityFor(fallbackPlay, 0, 'ended'));
// Keep unavailable-credit Piper fallback for the admission-only crash fixture;
// paid Fish in this provider fixture deliberately returns HTTP 503.
// A crash between request insert and runtime CAS is resolved by an identical duplicate.
const partialInput = action('Recover uncommitted admission');
const partialState = await runtimeFor(ownerId, owner), partialId = randomUUID();
await PetRequest.create({ _id: partialId, ...partialInput, ownerId,
  payloadHash: createHash('sha256').update(JSON.stringify({ operation: partialInput.operation, text: partialInput.text, actor: partialInput.actor, occurredAt: partialInput.origin.occurredAt })).digest('hex'),
  admitted: false, generation: partialState.generation, settingsRevision: configuration.revision, status: 'accepted', version: 1,
  phaseDeadline: new Date(Date.now() + 60_000), createdAt: new Date(), expiresAt: new Date(Date.now() + 86400_000) });
const partialDuplicate = await admitPetAction(partialInput);
assert.equal(partialDuplicate.requestId, partialId);
assert.equal((await PetRequest.findById(partialId).lean()).admitted, true);
const partialPlay = await desktop.event('pet:play', data => data.requestId === partialId);
await desktop.send('pet:playback', identityFor(partialPlay, 0, 'ended'));
await credits();
// Public capability and original asset ownership/deletion guards.
const badAssets = { ...configuration.settings, appearance: { kind: 'png', idleAssetId: String(foreignAsset), talkingAssetId: String(assetId) } };
assert.equal((await call(settingsPath, { method: 'PUT', token: 'pet-owner-token', body: { revision: configuration.revision, settings: badAssets } })).status, 404);
await save(settings => ({ ...settings, appearance: { kind: 'png', idleAssetId: String(assetId), talkingAssetId: String(assetId) } }));
assert.equal((await call(`/asset-library/${owner}/${assetId}`, { method: 'DELETE', token: 'pet-owner-token' })).status, 409);

let tokenState = (await call(`/pets/${owner}/overlay-token`, { method: 'POST', token: 'pet-owner-token', body: {} })).body.data;
assert.match(tokenState.token, /^[\w-]{43}$/);
assert.equal((await call(`/pets/${owner}/overlay-token`, { method: 'POST', token: 'pet-owner-token', body: {} })).body.data.token, tokenState.token);
const assetResponse = await fetch(`${base}/pets/public/${tokenState.token}/assets/${assetId}`);
assert.equal(assetResponse.status, 200); assert.deepEqual(Buffer.from(await assetResponse.arrayBuffer()), gif, 'original GIF bytes');
assert.equal((await fetch(`${base}/pets/public/${tokenState.token}/assets/${foreignAsset}`)).status, 404);
const publicBody = (await call(`/pets/public/${tokenState.token}`)).body.data;
assert.ok(!JSON.stringify(publicBody).includes('personality'));
assert.ok(!('sessions' in publicBody.runtime));

// Private mood uploads have their own bounded allowance, even when media is full.
const users = mongo.connection.db.collection('users'), libraries = mongo.connection.db.collection('asset_libraries');
await users.updateOne({ _id: inserted.insertedIds[0] }, { $set: { plan_tier: 'pro' } });
await libraries.updateOne({ _id: owner }, { $set: { usedBytes: 5_000_000_000 } });
async function uploadMood() {
  const form = new FormData(); form.append('file', new Blob([gif], { type: 'image/gif' }), 'mood.gif');
  const response = await fetch(base + `/asset-library/${owner}?purpose=pet-mood`, {
    method: 'POST', headers: { Authorization: 'Bearer pet-owner-token' }, body: form });
  return { status: response.status, body: await response.json() };
}
const moodAssets = [];
for (let i = 0; i < 16; i++) {
  const uploaded = await uploadMood(); assert.equal(uploaded.status, 200, JSON.stringify(uploaded.body)); moodAssets.push(uploaded.body.data.id);
}
assert.equal((await uploadMood()).status, 413, '17th Pro mood image rejected even when unconfigured');
assert.equal((await libraries.findOne({ _id: owner })).usedBytes, 5_000_000_000, 'mood bytes never charge the media quota');
assert.equal((await call(`/asset-library/${owner}`, { token: 'pet-owner-token' })).body.data.assets.some(asset => moodAssets.includes(asset.id)), false, 'exempt assets cannot enter ordinary media consumers');
const moodNames = Object.keys(defaultPetMoods().emotions);
const fullImages = Object.fromEntries(moodNames.map((name, i) => [name, { idleAssetId: moodAssets[i * 2], talkingAssetId: moodAssets[i * 2 + 1] }]));
await save(settings => ({ ...settings, moods: { ...settings.moods, images: fullImages } }));
const urls = async () => (await call(`/pets/public/${tokenState.token}`)).body.data.assets.moods;
assert.equal(Object.values(await urls()).flatMap(value => Object.values(value)).filter(Boolean).length, 16);
assert.equal((await fetch(`${base}/pets/public/${tokenState.token}/assets/${moodAssets[0]}`)).status, 200);
await users.updateOne({ _id: inserted.insertedIds[0] }, { $set: { plan_tier: 'premium' } });
const limitedUrls = await urls();
assert.equal(Object.values(limitedUrls).flatMap(value => Object.values(value)).filter(Boolean).length, 8);
assert.equal((await fetch(`${base}/pets/public/${tokenState.token}/assets/${moodAssets[8]}`)).status, 404, 'inactive ninth slot is private');
assert.equal((await uploadMood()).status, 413, 'downgraded users cannot upload past their retained allowance');
await save(settings => ({ ...settings, moods: { ...settings.moods, images: {
  ...settings.moods.images, happy: { ...settings.moods.images.happy, idleAssetId: moodAssets[14] },
  thinking: { ...settings.moods.images.thinking, idleAssetId: moodAssets[0] }
} } }));
assert.ok((await urls()).happy.idleUrl.endsWith(moodAssets[14]), 'moving a saved image to an active slot enables it');
await save(settings => ({ ...settings, moods: { ...settings.moods, enabled: false } }));
assert.equal(await urls(), undefined, 'disabled moods omit public image fields');
assert.equal((await fetch(`${base}/pets/public/${tokenState.token}/assets/${moodAssets[14]}`)).status, 404);
await save(settings => ({ ...settings, moods: { ...settings.moods, enabled: true } }));
const keptMoods = structuredClone(configuration.settings.moods);
const moodPreview = await call(`/asset-library/${owner}/${moodAssets[14]}/access`, { token: 'pet-owner-token' });
assert.equal(moodPreview.status, 200);
await users.updateOne({ _id: inserted.insertedIds[0] }, { $set: { plan_tier: 'free' } });
assert.equal((await call('/v1/me/pet', { token: desktopToken.access_token })).status, 403, 'existing whole-pet entitlement blocks free responses');
assert.equal((await call(`/pets/public/${tokenState.token}`)).status, 403, 'a free capability returns no mood data');
assert.equal((await call(`/asset-library/${owner}?purpose=pet-mood`, { token: 'pet-owner-token' })).status, 403, 'Free cannot read retained mood-image metadata');
assert.equal((await call(`/asset-library/${owner}/${moodAssets[14]}/access`, { token: 'pet-owner-token' })).status, 403, 'Free cannot mint a mood preview ticket');
assert.equal((await fetch(base + moodPreview.body.data.path)).status, 403, 'an older mood preview ticket rechecks plan availability');
assert.equal((await call(`/asset-library/${owner}`, { token: 'pet-owner-token' })).status, 200, 'ordinary media remains available');
assert.deepEqual((await PetSettingsSchema.findOne({ userId: ownerId }).lean()).settings.moods, keptMoods, 'downgrade retains settings and images');
await users.updateOne({ _id: inserted.insertedIds[0] }, { $set: { plan_tier: 'pro' } });
assert.equal(Object.values(await urls()).flatMap(value => Object.values(value)).filter(Boolean).length, 16, 're-upgrade restores all image slots');
assert.equal((await fetch(base + moodPreview.body.data.path)).status, 200, 're-upgrade restores the retained private preview');
await libraries.updateOne({ _id: owner }, { $set: { usedBytes: gif.length } });
console.log('PASS DIMA-046: raw talk/ask moods, immutable ready value, neutral/off wire, OAuth config, independent upload allowance, private active image slots, Premium downgrade editing and Pro restoration');
const browser = await connect('/pet', { v: 1, capability: tokenState.token });
await connect('/pet', { v: 1, capability: tokenState.token, pid: browser.joinedInfo.pid, offset: 'stale' }, true);
const duplicateBrowser = await connect('/pet', { v: 1, capability: tokenState.token });
await save(settings => ({ ...settings, tts: { enabled: true, provider: 'piper', language: 'es', voice: 'es_MX-ald-medium' }, playback: { ...settings.playback, target: 'browser' } }));
await PetRuntime.updateOne({ _id: ownerId }, { $set: { notBefore: new Date(0) } });
const readiness = browser.send('pet:ready', ready), acquisition = browser.send('pet:lease', { v: 1, action: 'acquire' });
assert.equal((await readiness).ok, true); const browserLeaseAck = await acquisition;
assert.equal(browserLeaseAck.ok, true, 'ready/acquire burst serializes'); browser.lease = browserLeaseAck.data;
await duplicateBrowser.send('pet:ready', ready);
assert.equal((await duplicateBrowser.send('pet:lease', { v: 1, action: 'acquire' })).error.code, 'lease_unavailable');
const browserRequest = await admitPetAction(action('Browser only'));
const browserPlay = await browser.event('pet:play', data => data.requestId === browserRequest.requestId);
await assertNoReplay(duplicateBrowser);
assert.equal((await browser.send('pet:playback', identityFor(browserPlay, 0))).ok, true);
await desktop.event('pet:request', data => data.request.requestId === browserRequest.requestId && data.request.status === 'playing');
await browser.send('pet:playback', identityFor(browserPlay, 1, 'ended'));
// Browser audio with a VTS appearance requires the selected controller throughout dispatch/playback.
await save(settings => ({ ...settings, appearance: { ...settings.appearance, kind: 'vts' }, playback: { ...settings.playback, vtsSessionId: desktopToken.session_id } }));
await PetRuntime.updateOne({ _id: ownerId }, { $set: { notBefore: new Date(0) } });
await acquire(browser);
assert.deepEqual(await desktop.send('desktop:features', { v: 1, features: ['mouth-smile'] }), { ok: true, data: {} });
const browserVtsRequest = await admitPetAction(action('Browser audio with two mouth values'));
const browserVtsPlay = await browser.event('pet:play', data => data.requestId === browserVtsRequest.requestId);
assert.equal((await browser.send('pet:playback', identityFor(browserVtsPlay, 0))).ok, true);
await desktop.event('pet:request', data => data.request.requestId === browserVtsRequest.requestId && data.request.status === 'playing');
const browserMouth = { ...identityFor(browserVtsPlay, 0), value: .6 }; delete browserMouth.phase;
await assertMouthRelay(browser, desktop, { ...browserMouth, smile: .3 }, { ...browserMouth, smile: .3 });
await assertMouthRelay(browser, desktop, { ...browserMouth, seq: 1, smile: null }, { ...browserMouth, seq: 1 });
await assertMouthRelay(browser, desktop, { ...browserMouth, seq: 2 }, { ...browserMouth, seq: 2 });
assert.deepEqual(await desktop.send('desktop:features', { v: 1, features: ['moods'] }), { ok: true, data: {} });
await assertMouthRelay(browser, desktop, { ...browserMouth, seq: 3, smile: .3 }, { ...browserMouth, seq: 3 });
assert.equal((await browser.send('pet:playback', identityFor(browserVtsPlay, 1, 'ended'))).ok, true);
await until(() => browser.latestSnapshot()?.active === null, 'browser VTS mouth fixture completes before loss regression');
await PetRuntime.updateOne({ _id: ownerId }, { $set: { notBefore: new Date(0) } });
await acquire(browser);
console.log('PASS DIMA-052 browser producer: two-value relay, invalid/missing smile tolerance and legacy controller stripping');
await redis.set('pet:test:provider-mode', 'hold');
const losingVts = await admitPetAction(action('Lose VTS during generation'));
await until(() => PetRequest.findOne({ _id: losingVts.requestId, status: 'synthesizing' }).lean(), 'VTS-dependent provider phase');
// The phase is persisted before dispatch. Wait for the mock's actual invocation
// so this exercises cancellation in flight rather than pre-provider rejection.
await until(async () => (await redis.lRange('pet:test:provider-calls', 0, -1)).map(JSON.parse)
  .some(item => item.kind === 'tts' && item.body.text === 'Lose VTS during generation'), 'VTS-dependent provider is in flight');
assert.equal((await desktop.send('pet:ready', { ...ready, vtsReady: false })).ok, true);
try {
  await until(() => PetRequest.findOne({ _id: losingVts.requestId, status: 'cancelled', errorCode: 'vts_unavailable' }).lean(), 'VTS loss invalidates browser audio');
} catch (error) {
  console.error('VTS-loss fixture durable state', JSON.stringify({
    request: await PetRequest.findById(losingVts.requestId).select('status errorCode generation version').lean(),
    runtime: await PetRuntime.findById(ownerId).select('activeRequestId generation lease').lean(),
    events: browser.events.slice(-8),
  }));
  throw error;
}
await redis.del('pet:test:provider-mode');
await assert.rejects(admitPetAction(action('Still no VTS')), /vts_unavailable/);
assert.equal((await separateProducer(action('Separate producer also sees lost VTS'))).error, 'vts_unavailable');
await desktop.send('pet:ready', ready);
const rotated = await call(`/pets/${owner}/overlay-token`, { method: 'POST', token: 'pet-owner-token', body: { rotate: true, version: tokenState.version } });
assert.equal(rotated.status, 200);
assert.equal((await call(`/pets/public/${tokenState.token}`)).status, 401);
assert.equal((await call(`/pets/${owner}/overlay-token`, { method: 'POST', token: 'pet-owner-token', body: { rotate: true, version: tokenState.version } })).status, 409);
await until(() => browser.ws.readyState !== WebSocket.OPEN, 'rotation disconnects old capability');
// Durable provider phase recovery terminates unknown outcomes without regeneration.
const fake = randomUUID();
const state = await runtimeFor(ownerId, owner);
await PetRequest.create({ _id: fake, ownerId, channelId: owner, operation: 'talk', text: 'Do not retry', origin: { kind: 'twitch-event', id: randomUUID(), occurredAt: new Date().toISOString() },
  actionKey: 'event:0', actor: { userId: owner, displayName: 'Fixture' }, payloadHash: 'test', admitted: true,
  generation: state.generation, settingsRevision: configuration.revision, status: 'synthesizing', version: 1,
  phaseDeadline: new Date(0), createdAt: new Date(), expiresAt: new Date(Date.now() + 86400_000) });
await PetRuntime.updateOne({ _id: ownerId }, { $set: { activeRequestId: fake } });
const recoveryCount = await redis.lLen('pet:test:provider-calls');
await notifyPet(ownerId);
await until(() => PetRequest.findOne({ _id: fake, status: 'expired', errorCode: 'provider_outcome_unknown' }).lean(), 'bounded recovery unknown outcome', 20_000);
assert.equal(await redis.lLen('pet:test:provider-calls'), recoveryCount);
// Revoked sessions disappear from the owner-only candidate set.
await OAuthSession.updateOne({ _id: secondToken.session_id }, { $set: { revoked_at: new Date() } });
assert.ok(!(await call(`/pets/${owner}/runtime`, { token: 'pet-owner-token' })).body.data.sessions.some(session => session.sessionId === secondToken.session_id));
clearInterval(renewal);
for (const ws of sockets) ws.close();
console.log('PASS pet runtime: shared chat/memory/facts/stream context, pet persona, per-viewer spoken continuity, refreshed moderation denial, legacy no-tools, exact Socket.IO contract, consent/owner isolation, readiness/telemetry bursts, sole lease, durable dedup/busy, private delivery/playback, stable usage, verified-credit fallback, token rotation, unknown-outcome recovery and revocation.');
process.exit(0);
