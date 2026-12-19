// The Standard voice (2026-11-24): self-hosted Kokoro first, OpenRouter → DeepInfra as the fallback, against
// the exact API candidate with disposable Mongo/Redis and the Fish fixtures' provider stubs (no real account,
// key, credit, message or Polar event; `kokoro.test` answers as our Kokoro server):
//   scripts/saas-ops verify api-<run> --dependency mongo --dependency redis \
//     --fixtures ops/checks/fish-fixtures --test-env ops/checks/fish-fixtures/test-env.json \
//     --check ops/checks/standard-tts.mjs
// Covers: self-hosted success (token, deadline header, MP3, no provider cost), fallback on 503/401/timeout/down,
// Japanese/Chinese voices straight to OpenRouter, Female/Male + other voice per language, credits at
// exhaustion on every plan (Standard speaks below zero, AI Voices fall back), legacy `piper` everywhere input
// arrives (settings, speech, old queue items, pet settings), the four AST functions and the legacy names,
// activity rows with the backend, and the migration script (dry run, backup, apply, idempotence, rollback,
// downgrade).
import assert from 'node:assert/strict';
import fs from 'node:fs';
import { execFileSync } from 'node:child_process';
import { createRequire } from 'node:module';

// 1. The candidate's own unit tests for Standard and Quality voices.
for (const file of ['server/services/tts/kokoro_tts', 'server/services/tts/minimax_tts', 'handlers/tts_credit_fallback', 'handlers/tts_queue_credits', 'utils/ast_parser/tts_settings',
  'server/services/tts_settings.route', 'utils/tts_usage', 'site_agent/tools/write/settings/tts_follow_defense', 'site_agent/tools/settings_read']) {
  execFileSync(process.execPath, ['--experimental-test-module-mocks', '--test-force-exit', '--test', `/app/dist/${file}.test.js`],
    { stdio: 'inherit', timeout: 120_000, env: { ...process.env, NODE_OPTIONS: '' } });
}
console.log('PASS: candidate unit tests');

const requireApp = createRequire('/app/package.json');
const { createClient } = requireApp('redis');
const { MongoClient } = requireApp('mongodb');
const redis = createClient({ url: 'redis://redis:6379' });
await redis.connect();
const mongo = new MongoClient(process.env.MONGO_URI);
await mongo.connect();
const db = mongo.db();
const channel = '999991'; // the OpenRouter stub only accepts this channel's attribution
const token = 'saas-ops-standard-tts';
const root = 'http://127.0.0.1:3000';
const headers = { Authorization: `Bearer ${token}`, 'Content-Type': 'application/json' };
const statePath = '/tmp/saas-fixtures/state.json';
const setState = state => fs.writeFileSync(statePath, JSON.stringify(state));
const logPath = '/tmp/saas-fixtures/provider-calls.jsonl';
const calls = () => fs.existsSync(logPath) ? fs.readFileSync(logPath, 'utf8').trim().split('\n').filter(Boolean).map(JSON.parse) : [];
const voiceCalls = () => calls().filter(call => call.selfHosted || call.kokoro || call.synthesis || call.minimax);
const kind = call => call.selfHosted ? 'self-hosted' : call.kokoro ? 'openrouter' : call.minimax ? 'minimax' : 'fish';
const wait = async (condition, message, ms = 30_000) => {
  const deadline = Date.now() + ms;
  while (!await condition()) { assert.ok(Date.now() < deadline, message); await new Promise(resolve => setTimeout(resolve, 25)); }
};
const request = async (path, method = 'GET', body) => {
  const response = await fetch(root + path, { method, headers, ...(body ? { body: JSON.stringify(body) } : {}) });
  return { status: response.status, body: await response.json() };
};
const setPlan = plan => redis.hSet(`accounts:twitch:${channel}:data`, { id: channel, name: 'test', polar_sh_customer_id: '11111111-1111-4111-8111-111111111111', plan_tier: plan });
const setCredits = async (balance, available = true) => {
  await redis.del([`twitch:${channel}:ai:exhaust`, `${channel}:ai:exhaust`]);
  if (balance <= 0) await redis.set(`twitch:${channel}:ai:exhaust`, '1', { EX: 600 });
  await redis.set(`twitch:${channel}:ai:credits`, JSON.stringify({ version: 3, used: 0, limit: 10000, balance, available,
    status: !available ? 'unavailable' : balance > 0 ? 'available' : 'exhausted' }));
};
const balance = async () => JSON.parse(await redis.get(`twitch:${channel}:ai:credits`)).balance;
await redis.hSet(`token:${token}`, { id: channel, login: 'test', display_name: 'Test' });
// Activity rows are kept only for channels with an account.
await db.collection('users').updateOne({ 'accounts.id': channel }, { $setOnInsert: { name: 'test', email: 'test@example.invalid',
  accounts: [{ type: 'twitch', id: channel, name: 'test' }] } }, { upsert: true });
await setPlan('free');
await setCredits(10000);
setState({});

// 2. Settings: a new channel is Standard + male; legacy `piper` is read as Standard; old pages keep the choice.
const settingsUrl = '/speech/settings/' + channel;
let response = await request(settingsUrl);
assert.equal(response.status, 200);
let settings = response.body.data.settings;
assert.deepEqual([settings.provider, settings.voices.gender, settings.voices.override, settings.voices.en, settings.voices.es], ['kokoro', 'male', null, 'am_michael', 'em_alex']);
assert.deepEqual(response.body.data.featuredVoices, { en: { female: 'af_heart', male: 'am_michael' }, es: { female: 'ef_dora', male: 'em_alex' } });
assert.equal(response.body.data.kokoroVoices.length, 54);
assert.equal(response.body.data.qualityBrand, 'MiniMax');
assert.ok(Array.isArray(response.body.data.qualityVoices) && response.body.data.qualityVoices.length >= 20);
assert.deepEqual(response.body.data.featuredQualityVoices, {
  en: { female: 'English_SereneWoman', male: 'English_Trustworth_Man' },
  es: { female: 'Spanish_SereneWoman', male: 'Spanish_ThoughtfulMan' }
});
assert.equal((await request(settingsUrl, 'PUT', { ...settings, voices: { ...settings.voices, qualityOverride: 'not_a_real_voice' } })).status, 400);
response = await request(settingsUrl, 'PUT', { ...settings, provider: 'piper' });
assert.equal(response.status, 200);
assert.equal(response.body.data.settings.provider, 'kokoro', 'legacy piper is saved as the Standard voice');
assert.equal((await db.collection('channel_tts_settings').findOne({ channelID: channel })).provider, 'kokoro');
response = await request(settingsUrl, 'PUT', { ...settings, voices: { ...settings.voices, gender: 'female', override: 'em_santa' } });
assert.equal(response.status, 200);
assert.deepEqual([response.body.data.settings.voices.en, response.body.data.settings.voices.es], ['af_heart', 'em_santa']);
// A dashboard tab from before the release: Piper ids, kokoroDefault, no gender. Unrelated saves keep the choice...
const oldPage = { ...settings, provider: 'piper', voices: { en: 'en_US-ryan-medium', es: 'es_MX-ald-medium', cloneDefault: 'gojo', kokoroDefault: 'ef_dora' } };
response = await request(settingsUrl, 'PUT', { ...oldPage, filters: { ...settings.filters, maxLength: 300 } });
assert.equal(response.status, 200, JSON.stringify(response.body));
assert.deepEqual([response.body.data.settings.voices.gender, response.body.data.settings.voices.override, response.body.data.settings.filters.maxLength], ['female', 'em_santa', 300]);
// ...and a change made with that tab's retired voice picker asks for a reload instead of saving something else.
response = await request(settingsUrl, 'PUT', { ...oldPage, voices: { ...oldPage.voices, kokoroDefault: 'af_bella' } });
assert.deepEqual([response.status, response.body.code], [409, 'page_outdated']);
assert.equal((await request(settingsUrl, 'PUT', { ...settings, voices: { ...settings.voices, gender: 'robot' } })).status, 400);
console.log('PASS: settings defaults, legacy provider, Female/Male + other voice, old dashboard tabs');

// 3. A speech page so the queue plays.
const namespace = `/speech/${channel}`;
const page = { events: [] };
page.ws = new WebSocket('ws://127.0.0.1:3000/socket.io/?EIO=4&transport=websocket');
page.ws.addEventListener('message', event => {
  const data = String(event.data);
  if (data === '2') return page.ws.send('3');
  if (data.startsWith('0')) return page.ws.send(`40${namespace},${JSON.stringify({ v: 2, pageId: 'standard-check' })}`);
  if (data.startsWith(`40${namespace},`)) {
    page.ws.send(`42${namespace},${JSON.stringify(['speech-state', { v: 2, pageId: 'standard-check', visible: true, obs: true, played: true, probe: 'ok' }])}`);
    return;
  }
  const match = data.match(/^42([^,]*),(\d*)(\[[\s\S]*\])$/);
  if (match && match[1] === namespace) page.events.push(JSON.parse(match[3]));
});
await wait(async () => await redis.exists(`twitch:${channel}:tts:connected`), 'speech page connects');
/** Plays one request to the end; returns the voice calls it made, in order. */
async function speak(body, { expectSpoken = true } = {}) {
  const before = voiceCalls().length, seen = page.events.length;
  const queued = await request('/speech/' + channel, 'POST', body);
  assert.equal(queued.status, 200, JSON.stringify(queued.body));
  if (expectSpoken) {
    await wait(async () => page.events.slice(seen).some(([type]) => type === 'speech'), `speech for ${JSON.stringify(body)}`);
    const [, payload] = page.events.slice(seen).find(([type]) => type === 'speech');
    assert.equal(payload.mimeType, 'audio/mpeg');
    page.ws.send(`42${namespace},${JSON.stringify(['speech-ended', { speechID: payload.speechID }])}`);
  }
  await wait(async () => !await redis.exists(`twitch:${channel}:tts:processing`), 'queue settles');
  return voiceCalls().slice(before);
}
// Back to male, no other voice.
await request(settingsUrl, 'PUT', { ...settings, voices: { ...settings.voices, gender: 'male', override: null } });

// 4. Our own server first: token, 15 s deadline, MP3; a Spanish message uses the male Spanish voice.
let spoken = await speak({ mode: 'speak', text: 'Hello chat', language: 'en' });
assert.deepEqual(spoken.map(kind), ['self-hosted']);
assert.deepEqual([spoken[0].selfHosted.voice, spoken[0].selfHosted.response_format, spoken[0].auth, spoken[0].deadline], ['am_michael', 'mp3', true, '15000']);
spoken = await speak({ mode: 'speak', text: 'Hola chat', language: 'es' });
assert.equal(spoken[0].selfHosted.voice, 'em_alex');
// Female + a Spanish other voice: Spanish messages use it, English messages the female English voice.
await request(settingsUrl, 'PUT', { ...settings, voices: { ...settings.voices, gender: 'female', override: 'em_santa' } });
assert.equal((await speak({ mode: 'speak', text: 'Hola otra vez', language: 'es' }))[0].selfHosted.voice, 'em_santa');
assert.equal((await speak({ mode: 'speak', text: 'Hello again', language: 'en' }))[0].selfHosted.voice, 'af_heart');
await request(settingsUrl, 'PUT', { ...settings, voices: { ...settings.voices, gender: 'male', override: null } });
// The legacy provider name in a request is the Standard voice too.
assert.deepEqual((await speak({ mode: 'speak', provider: 'piper', text: 'Legacy provider', language: 'en' })).map(kind), ['self-hosted']);
console.log('PASS: self-hosted Standard voice per language and gender');

// 5. Any failure on our server → OpenRouter (DeepInfra only) with the same voice; activity rows say why.
for (const failure of ['busy', 'unauthorized', 'down', 'timeout']) {
  setState({ selfHosted: failure });
  const started = Date.now();
  spoken = await speak({ mode: 'speak', text: `Fallback ${failure}`, language: 'en' });
  assert.deepEqual(spoken.map(kind), ['self-hosted', 'openrouter'], failure);
  assert.equal(spoken[1].kokoro.voice, 'am_michael');
  assert.deepEqual(spoken[1].kokoro.provider, { only: ['deepinfra'], order: ['deepinfra'], allow_fallbacks: false });
  if (failure === 'timeout') assert.ok(Date.now() - started >= 15_000 && Date.now() - started < 40_000, 'the fallback starts right after the 15 s deadline');
}
setState({});
// Japanese and Chinese voices are not on our server: straight to OpenRouter.
spoken = await speak({ mode: 'speak', provider: 'kokoro', voice: 'jf_alpha', text: 'Konnichiwa', language: 'en' });
assert.deepEqual(spoken.map(kind), ['openrouter']);
assert.equal(spoken[0].kokoro.voice, 'jf_alpha');
// An invalid explicit voice is refused, never synthesized.
assert.equal((await request('/speech/' + channel, 'POST', { mode: 'speak', provider: 'kokoro', voice: 'gojo', text: 'x' })).status, 400);
const collectionNamed = async prefix => db.collection((await db.listCollections().toArray()).map(item => item.name).find(name => name.startsWith(prefix)) ?? prefix);
const activity = await collectionNamed('activity_log');
await wait(async () => (await activity.countDocuments({ kind: 'voice', name: 'playback', channelID: channel, 'data.backend': 'openrouter' })) >= 5,
  'playback rows record the fallback', 15_000);
const rows = await activity.find({ kind: 'voice', name: 'playback', channelID: channel }).toArray();
assert.ok(rows.some(row => row.data?.backend === 'self-hosted'), 'self-hosted rows');
for (const reason of ['busy', 'http_401', 'connection', 'timeout', 'voice_not_installed']) {
  assert.ok(rows.some(row => row.data?.backend === 'openrouter' && row.data?.fallbackReason === reason), `fallback row ${reason}`);
}
console.log('PASS: fallbacks (busy, 401, down, timeout, j/z voices) with backend + reason in activity');

// 6. Billing: a self-hosted line costs nothing and parks no lookup; an OpenRouter line keeps its generation id.
const events = () => calls().flatMap(call => call.body?.events || []).filter(event => event.metadata?.reason === 'tts_kokoro');
// The five self-hosted lines are sent at once with no provider cost; the five OpenRouter lines wait for their charge.
await wait(async () => events().length >= 5, 'Standard usage events reach the Polar stub');
assert.equal(events().length, 5);
assert.ok(events().every(event => event.metadata.cost === 0 && Number(event.metadata._cost?.amount ?? 0) === 0), 'self-hosted events have no provider cost');
const pending = await (await collectionNamed('tts_usage_pending')).countDocuments({ provider: 'kokoro' });
assert.equal(pending, 5, 'only the five OpenRouter lines wait for their real charge');
assert.equal(new Set((await (await collectionNamed('tts_usage_pending')).find({ provider: 'kokoro' }).toArray()).map(row => row.generationId)).size, 5, 'each with its own generation id');
console.log('PASS: Standard billing (self-hosted 0 cost, fallback generation-id path)');

// 7. Credits at exhaustion on every plan: Standard speaks below zero; AI Voices fall back to Standard.
for (const plan of ['free', 'premium', 'pro']) {
  await setPlan(plan); await setCredits(0);
  spoken = await speak({ mode: 'speak', text: `Standard at zero on ${plan}`, language: 'es' });
  assert.deepEqual(spoken.map(kind), ['self-hosted'], plan);
  assert.ok(await balance() < 0, `${plan}: the balance goes below zero`);
  await setCredits(0);
  spoken = await speak({ mode: 'clone', text: '[happy] AI voice at zero', language: 'es' });
  assert.deepEqual(spoken.map(kind), ['self-hosted'], `${plan}: AI Voices fall back to the Standard voice`);
  assert.equal(spoken[0].selfHosted.input, 'AI voice at zero', 'tags removed');
  await setCredits(10000, false);
  assert.deepEqual((await speak({ mode: 'clone', text: 'Unverified', language: 'en' })).map(kind), ['self-hosted'], `${plan}: unverifiable credits use Standard`);
}
await setPlan('premium'); await setCredits(10000);
// AI Voices failing on both of their backends → the Standard voice says it (our server is up).
setState({ fail: true });
spoken = await speak({ mode: 'clone', text: 'Fish fails', language: 'en' });
assert.equal(spoken.map(kind).at(-1), 'self-hosted', JSON.stringify(spoken.map(kind)));
assert.ok(spoken.length >= 2 && spoken.slice(0, -1).every(call => kind(call) === 'fish'), 'AI Voices were tried first');
assert.equal(spoken.at(-1).selfHosted.voice, 'am_michael');
setState({});
console.log('PASS: credits at exhaustion per plan');

// 8. A queue item stored before the release (provider piper, Ald) speaks with em_alex, without a credit check.
const { enqueueTtsSession } = await import('/app/dist/utils/tts/tts_session.util.js');
await setCredits(0);
await enqueueTtsSession(redis, channel, 'legacy-piper-item', Date.now() - 60_000, JSON.stringify({ channelID: channel, speechID: 'legacy-piper-item',
  source: 'chat-command', mode: 'speak', provider: 'piper', text: 'Elemento viejo', language: 'es', voice: 'es_MX-ald-medium',
  piperFallbackVoice: 'es_MX-ald-medium', kokoroFallbackVoice: 'ef_dora', timestamp: Date.now() - 60_000 }));
const beforeLegacy = voiceCalls().length, seenLegacy = page.events.length;
assert.equal((await request('/speech/' + channel, 'POST', { mode: 'speak', text: 'Después', language: 'es' })).status, 200);
await wait(async () => voiceCalls().slice(beforeLegacy).filter(call => call.selfHosted).length >= 1, 'legacy item synthesized');
assert.equal(voiceCalls().slice(beforeLegacy).find(call => call.selfHosted).selfHosted.voice, 'em_alex');
for (let index = 0; index < 2; index++) {
  await wait(async () => page.events.slice(seenLegacy).filter(([type]) => type === 'speech').length > index, 'legacy queue plays');
  const [, payload] = page.events.slice(seenLegacy).filter(([type]) => type === 'speech')[index];
  page.ws.send(`42${namespace},${JSON.stringify(['speech-ended', { speechID: payload.speechID }])}`);
}
await wait(async () => !await redis.exists(`twitch:${channel}:tts:processing`) && !await redis.zCard(`twitch:${channel}:tts:queue`), 'legacy queue drains');
await setCredits(10000);
console.log('PASS: old Redis queue items');

// 9. AST functions through the real speech route (the bot's path): tts, tts.standard, tts.quality, tts.ai + legacy names.
const { getMongoDBConnection } = await import('/app/dist/utils/databases/mongodb.database.js');
await getMongoDBConnection('standard-tts check');
const { registerTtsFunctions } = await import('/app/dist/utils/ast_parser/functions/tts.functions.js');
const { getFunctionHandler, createExecutionContext } = await import('/app/dist/utils/ast_parser/evaluator.js');
registerTtsFunctions();
const run = async (name, args) => getFunctionHandler(name)(args, createExecutionContext({ broadcasterId: channel, userId: channel, userLogin: 'test' }));
async function ast(name, args, expected) {
  const before = voiceCalls().length, seen = page.events.length;
  assert.equal(await run(name, args), '', name);
  await wait(async () => page.events.slice(seen).some(([type]) => type === 'speech'), `${name} plays`);
  const [, payload] = page.events.slice(seen).find(([type]) => type === 'speech');
  page.ws.send(`42${namespace},${JSON.stringify(['speech-ended', { speechID: payload.speechID }])}`);
  await wait(async () => !await redis.exists(`twitch:${channel}:tts:processing`), 'queue settles');
  const made = voiceCalls().slice(before);
  assert.deepEqual(made.map(kind), [expected.kind], `${name}: ${JSON.stringify(made)}`);
  if (expected.voice) assert.equal(made[0].selfHosted?.voice ?? made[0].kokoro?.voice ?? made[0].minimax?.voice_setting?.voice_id ?? made[0].synthesis?.reference_id, expected.voice, name);
}
await request(settingsUrl, 'PUT', { ...settings, provider: 'fish', defaultLanguage: 'en', voices: { ...settings.voices, gender: 'male', override: null, cloneDefault: 'gojo' } });
await ast('tts', ['Default', 'tier'], { kind: 'fish', voice: '7b5626abdaa044babfc3829ec15acf31' });
await ast('tts.standard', ['Standard', 'voice'], { kind: 'self-hosted', voice: 'am_michael' });
await ast('tts.standard', ['bf_emma', 'British', 'voice'], { kind: 'self-hosted', voice: 'bf_emma' });
await ast('tts.ai', ['gojo', 'is', 'a', 'word'], { kind: 'fish', voice: '7b5626abdaa044babfc3829ec15acf31' });
await ast('tts.ai', ['voice:rias_gremory', 'Welcome'], { kind: 'fish', voice: 'a5711996953b4cfda57cb516e26fe1e0' });
for (const name of ['tts.speak', 'tts.piper']) await ast(name, ['Legacy', 'name'], { kind: 'self-hosted', voice: 'am_michael' });
await ast('tts.kokoro', ['ef_dora', 'Hola'], { kind: 'self-hosted', voice: 'ef_dora' });
for (const name of ['tts.clone', 'tts.fish']) await ast(name, ['toji_fushiguro', 'Hello'], { kind: 'fish', voice: '51504afe0e93445c9c507451d6ace486' });
// Quality (MiniMax Speech 2.8 Turbo): 1 credit per 5 chars, cost = $60/1M chars, _cost = 0 on Token Plan, falls back to Standard on exhaustion or provider error.
await request(settingsUrl, 'PUT', { ...settings, provider: 'minimax', defaultLanguage: 'en', voices: { ...settings.voices, gender: 'male', override: null, qualityGender: 'female', qualityOverride: null } });
const billingBeforeQuality = calls().filter(c => c.billing === '/v1/events/ingest').length;
const creditsBeforeQuality = await balance();
await ast('tts.quality', ['Hello', 'MiniMax!'], { kind: 'minimax', voice: 'English_SereneWoman' });
await ast('tts.quality', ['Spanish_SereneWoman', 'Hola!'], { kind: 'minimax', voice: 'Spanish_SereneWoman' });
const qualityBilling = calls().filter(c => c.billing === '/v1/events/ingest').slice(billingBeforeQuality).flatMap(c => c.body?.events ?? []);
const minimaxEvent = qualityBilling.find(e => e.metadata?.reason === 'tts_minimax');
assert.ok(minimaxEvent, 'Quality sends tts_minimax Polar event');
assert.equal(minimaxEvent.metadata.credits, Math.ceil('Hello MiniMax!'.length / 5));
assert.equal(minimaxEvent.metadata.cost, Math.round('Hello MiniMax!'.length * 60 / 1_000_000 * 1e10) / 1e10);
assert.equal(minimaxEvent.metadata._cost?.amount, 0);
assert.ok((await balance()) < creditsBeforeQuality, 'Quality debits local credits');
// MiniMax failure falls back to Standard voice.
setState({ minimax: 'api_error' });
const failedQuality = await speak({ mode: 'speak', provider: 'minimax', text: 'Fallback on error', language: 'en' });
assert.deepEqual(failedQuality.map(kind), ['minimax', 'self-hosted']);
assert.equal(failedQuality[1].selfHosted.voice, 'am_michael');
setState({});
// Exhausted credits fall back to Standard without calling MiniMax.
await setCredits(0);
const exhaustedQuality = await speak({ mode: 'speak', provider: 'minimax', text: 'No credits left', language: 'en' });
assert.deepEqual(exhaustedQuality.map(kind), ['self-hosted']);
await setCredits(10000);
// An explicit Spanish message on an English channel uses the Spanish voice.
await request(settingsUrl, 'PUT', { ...settings, provider: 'kokoro', defaultLanguage: 'en', voices: { ...settings.voices, gender: 'male', override: null } });
assert.equal((await speak({ mode: 'speak', text: 'Hola desde inglés', language: 'es' }))[0].selfHosted.voice, 'em_alex');
console.log('PASS: AST tts / tts.standard / tts.quality / tts.ai and every legacy name');

// 10. Pet settings: a stored or sent Piper voice is the Standard voice that replaced it.
const { validatePetSettings, normalizePetTts, defaultPetSettings } = await import('/app/dist/server/services/pet_settings.service.js');
const pet = defaultPetSettings();
assert.deepEqual(pet.tts, { enabled: true, provider: 'kokoro', language: 'es', voice: 'em_alex' });
assert.deepEqual(validatePetSettings({ ...pet, tts: { enabled: true, provider: 'piper', language: 'es', voice: 'es_MX-ald-medium' } }).tts,
  { enabled: true, provider: 'kokoro', language: 'es', voice: 'em_alex' });
assert.deepEqual(normalizePetTts({ enabled: true, provider: 'piper', language: 'en', voice: 'en_US-ryan-medium' }).voice, 'am_michael');
assert.throws(() => validatePetSettings({ ...pet, tts: { enabled: true, provider: 'kokoro', language: 'es', voice: 'af_heart' } }), /invalid_voice/);
assert.deepEqual(validatePetSettings({ ...pet, tts: { enabled: true, provider: 'minimax', language: 'es', voice: 'Spanish_SereneWoman' } }).tts,
  { enabled: true, provider: 'minimax', language: 'es', voice: 'Spanish_SereneWoman' });
assert.throws(() => validatePetSettings({ ...pet, tts: { enabled: true, provider: 'minimax', language: 'es', voice: 'English_SereneWoman' } }), /invalid_voice/);
console.log('PASS: pet settings aliasing and Quality validation');

// 11. The migration script on disposable documents.
const settingsCollection = db.collection('channel_tts_settings'), pets = db.collection('pet_settings');
const legacy = [
  { channelID: 'mig-piper', provider: 'piper', defaultLanguage: 'es', voices: { en: 'en_US-ryan-medium', es: 'es_MX-ald-medium', cloneDefault: 'gojo', kokoroDefault: 'ef_dora' } },
  { channelID: 'mig-alex', provider: 'kokoro', defaultLanguage: 'es', voices: { en: 'en_US-ryan-medium', es: 'es_MX-ald-medium', cloneDefault: 'gojo', kokoroDefault: 'em_alex' } },
  { channelID: 'mig-santa', provider: 'kokoro', defaultLanguage: 'es', voices: { en: 'en_US-ryan-medium', es: 'es_MX-ald-medium', cloneDefault: 'gojo', kokoroDefault: 'em_santa' } },
  { channelID: 'mig-fish', provider: 'fish', defaultLanguage: 'es', voices: { en: 'en_US-ryan-medium', es: 'es_MX-ald-medium', cloneDefault: 'gojo', kokoroDefault: 'af_alloy' } },
];
await settingsCollection.insertMany(legacy.map(doc => ({ ...doc, channel: doc.channelID, enabled: true })));
const { ObjectId } = requireApp('mongodb');
const petUser = new ObjectId(), fishPetUser = new ObjectId();
await pets.insertMany([
  { userId: petUser, revision: 4, updatedAt: new Date(), settings: { ...pet, tts: { enabled: true, provider: 'piper', language: 'es', voice: 'es_MX-ald-medium' } } },
  { userId: fishPetUser, revision: 2, updatedAt: new Date(), settings: { ...pet, tts: { enabled: true, provider: 'fish', language: 'es', voice: 'b'.repeat(32) } } },
]);
const script = args => JSON.parse(execFileSync(process.execPath, ['/app/dist/scripts/migrate_standard_tts.script.js', ...args],
  { encoding: 'utf8', timeout: 60_000, env: { ...process.env, NODE_OPTIONS: '' } }).trim().split('\n').filter(line => line.startsWith('{')).at(-1));
let result = script(['--plan']);
assert.equal(result.dryRun, true);
assert.equal(result.channelSettings, 4, JSON.stringify(result));
assert.equal(result.petSettings.length, 1);
assert.equal((await settingsCollection.findOne({ channelID: 'mig-piper' })).voices.gender, undefined, 'the dry run writes nothing');
const planFile = '/tmp/saas-fixtures/standard-tts-plan.json';
result = script(['--prepare', planFile]);
assert.equal((fs.statSync(planFile).mode & 0o777).toString(8), '600', 'the plan (backup) is private');
const plan = JSON.parse(fs.readFileSync(planFile, 'utf8'));
assert.equal(plan.records.length, 5);
assert.ok(plan.records.every(record => record.original && record.original._id), 'each touched document is backed up in full');
result = script(['--apply', planFile]);
assert.deepEqual([result.changed, result.conflicts], [5, 0]);
const after = Object.fromEntries((await settingsCollection.find({ channelID: /^mig-/ }).toArray()).map(doc => [doc.channelID, doc]));
assert.deepEqual([after['mig-piper'].voices.gender, after['mig-piper'].voices.override, after['mig-piper'].provider, after['mig-piper'].voices.es], ['male', null, 'piper', 'es_MX-ald-medium'],
  'additive: provider and the old voices stay for a rollback');
assert.deepEqual([after['mig-alex'].voices.gender, after['mig-alex'].voices.override], ['male', null]);
assert.deepEqual([after['mig-santa'].voices.gender, after['mig-santa'].voices.override, after['mig-santa'].voices.kokoroDefault], ['male', 'em_santa', 'em_santa']);
assert.deepEqual([after['mig-fish'].voices.gender, after['mig-fish'].voices.override], ['male', null]);
const migratedPet = await pets.findOne({ userId: petUser });
assert.deepEqual([migratedPet.settings.tts.provider, migratedPet.settings.tts.voice, migratedPet.revision], ['kokoro', 'em_alex', 4]);
assert.equal((await pets.findOne({ userId: fishPetUser })).settings.tts.voice, 'b'.repeat(32), 'AI voice pets are untouched');
// The API reads the migrated documents the same as before.
const { getChannelTtsSettings } = await import('/app/dist/schemas/channel_tts_settings.schema.js');
assert.deepEqual([(await getChannelTtsSettings('mig-santa')).voices.es, (await getChannelTtsSettings('mig-santa')).voices.en], ['em_santa', 'am_michael']);
assert.equal((await getChannelTtsSettings('mig-piper')).provider, 'kokoro');
assert.equal(script(['--plan']).channelSettings, 0, 'a second run selects nothing');
assert.equal(script(['--apply', planFile]).unchanged, 5, 'applying again changes nothing');
// Rollback puts back exactly what was there (absent fields removed again), then apply works again.
result = script(['--rollback', planFile]);
assert.deepEqual([result.changed, result.conflicts], [5, 0]);
assert.equal('gender' in (await settingsCollection.findOne({ channelID: 'mig-santa' })).voices, false);
assert.deepEqual((await pets.findOne({ userId: petUser })).settings.tts, { enabled: true, provider: 'piper', language: 'es', voice: 'es_MX-ald-medium' });
assert.equal(script(['--apply', planFile]).changed, 5);
// A user edit between prepare and apply wins (compare-and-set).
await settingsCollection.insertOne({ channelID: 'mig-late', channel: 'mig-late', enabled: true, provider: 'piper', defaultLanguage: 'en', voices: { en: 'en_US-ryan-medium', es: 'es_MX-ald-medium' } });
const latePlan = '/tmp/saas-fixtures/standard-tts-late.json';
script(['--prepare', latePlan]);
await settingsCollection.updateOne({ channelID: 'mig-late' }, { $set: { 'voices.gender': 'female', 'voices.override': null } });
assert.throws(() => script(['--apply', latePlan]), 'a conflict exits non-zero');
assert.equal((await settingsCollection.findOne({ channelID: 'mig-late' })).voices.gender, 'female');
// Downgrade (for a code rollback): Piper voices back, kokoroDefault = the voice a Kokoro channel speaks.
const downgrade = '/tmp/saas-fixtures/standard-tts-downgrade.json';
script(['--downgrade', downgrade]);
const down = JSON.parse(fs.readFileSync(downgrade, 'utf8'));
assert.equal(down.kind, 'downgrade');
const ourChannel = down.records.find(record => record.key === channel);
assert.deepEqual(ourChannel.next['voices.en'], 'en_US-ryan-medium');
assert.equal(down.records.some(record => record.key === 'mig-santa'), false, 'an untouched old document needs no downgrade');
console.log('PASS: migration dry run, private backup, apply, idempotence, rollback, compare-and-set and downgrade plan');

page.ws.close();
await redis.quit();
await mongo.close();
console.log('PASS standard TTS: self-hosted first, every fallback, Female/Male voices, credits per plan, legacy names, AST functions and the migration.');
process.exit(0);
