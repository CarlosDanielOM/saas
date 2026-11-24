import assert from 'node:assert/strict';
import fs from 'node:fs';
import { execFileSync } from 'node:child_process';
import { createRequire } from 'node:module';
execFileSync(process.execPath, ['--experimental-test-module-mocks', '--test', '/app/dist/server/services/tts/fish_tts_backend.test.js',
  '/app/dist/server/services/tts/kokoro_tts.test.js', '/app/dist/handlers/tts_credit_fallback.test.js'], {
  env: { ...process.env, NODE_OPTIONS: '' }, stdio: 'inherit',
});
const require = createRequire('/app/package.json');
const { createClient } = require('redis');
const redis = createClient({ url: 'redis://redis:6379' });
await redis.connect();
const channel = '999991';
const token = 'saas-ops-fish-test';
const root = 'http://127.0.0.1:3000';
const headers = { Authorization: `Bearer ${token}`, 'Content-Type': 'application/json' };
await redis.hSet(`token:${token}`, { id: channel, login: 'test', display_name: 'Test' });
await redis.hSet(`token:${token}-other`, { id: '999992', login: 'other', display_name: 'Other' });
await redis.hSet(`accounts:twitch:${channel}:data`, { id: channel, name: 'test', polar_sh_customer_id: '11111111-1111-4111-8111-111111111111', plan_tier: 'premium' });
const setCredits = async balance => redis.set(`twitch:${channel}:ai:credits`, JSON.stringify({ version: 3, used: 0, limit: balance, balance, available: true, status: balance > 0 ? 'available' : 'exhausted' }));
await setCredits(10000);
const request = async (path, method = 'GET', body, auth = headers) => {
  const response = await fetch(root + path, { method, headers: auth, ...(body ? { body: JSON.stringify(body) } : {}) });
  return { status: response.status, body: await response.json() };
};
const catalog = '/speech/voices/' + channel;
assert.equal((await request(catalog, 'GET', null, {})).status, 401);
assert.equal((await request(catalog, 'GET', null, { Authorization: `Bearer ${token}-other` })).status, 403);
assert.equal((await request(catalog + '?page=0')).status, 400);
assert.equal((await request(catalog + '?gender=invalid')).status, 400);
let result = await request(catalog + '?name=Alice&gender=female&language=en&license=licensed');
assert.equal(result.status, 200); assert.deepEqual(result.body.data.items.map(v => v.id), ['a'.repeat(32)]);
assert.deepEqual(result.body.data.items[0], { id: 'a'.repeat(32), name: 'Alice', languages: ['en'], gender: 'female', licensed: true,
  description: 'A calm narrator.', tags: ['calm', 'narration'], uses: 2133484,
  coverUrl: `https://public-platform.r2.fish.audio/cdn-cgi/image/width=128/coverimage/${'a'.repeat(32)}`,
  sample: { url: `https://platform.r2.fish.audio/tasks/2026-08-30/${'1'.repeat(32)}.mp3`, text: 'Hello chat.' } }, 'free sample and cover come only from Fish CDN');
result = await request(catalog + '?gender=female&language=en&license=unlicensed');
assert.deepEqual(result.body.data.items.map(v => v.id), ['b'.repeat(32)]);
assert.equal(result.body.data.items[0].coverUrl, null); assert.equal(result.body.data.items[0].sample, null);
assert.equal(result.body.data.items[0].uses, null); assert.deepEqual(result.body.data.items[0].tags, []);
result = await request(catalog + '?gender=male&language=es');
assert.deepEqual(result.body.data.items.map(v => v.id), ['c'.repeat(32)]);
result = await request(catalog + '?page=2'); assert.equal(result.body.data.hasMore, false);
assert.equal((await request(catalog + '?name=outage')).status, 503);
const calls = () => fs.readFileSync('/tmp/saas-fixtures/provider-calls.jsonl', 'utf8').trim().split('\n').map(JSON.parse);
const searchCall = calls().find(c => c.url?.includes('title=Alice'));
assert.ok(searchCall.url.includes('tag=female')); assert.ok(searchCall.url.includes('licensed=true')); assert.ok(searchCall.url.includes('language=en'));
const settingsUrl = '/speech/settings/' + channel;
const settings = (await request(settingsUrl)).body.data.settings;
settings.provider = 'fish'; settings.voices.cloneDefault = 'b'.repeat(32);
assert.equal((await request(settingsUrl, 'PUT', settings)).status, 200);
assert.equal((await request(settingsUrl)).body.data.settings.voices.cloneDefault, 'b'.repeat(32));
settings.voices.cloneDefault = '0'.repeat(32); assert.equal((await request(settingsUrl, 'PUT', settings)).status, 404);
settings.voices.cloneDefault = 'constructor'; assert.equal((await request(settingsUrl, 'PUT', settings)).status, 400);
assert.equal((await request('/speech/preview-session/' + channel, 'POST', {}, { Authorization: `Bearer ${token}-other` })).status, 403);
const ticket = async () => (await request('/speech/preview-session/' + channel, 'POST', {})).body.data.ticket;
const sockets = [];
async function connect(ticket, id = channel, kind = 'speech-preview') {
  const namespace = '/' + kind + '/' + id;
  const ws = new WebSocket('ws://127.0.0.1:3000/socket.io/?EIO=4&transport=websocket');
  sockets.push(ws);
  const messages = [];
  ws.addEventListener('message', event => {
    const m = String(event.data);
    if (m === '2') ws.send('3');
    else if (m.startsWith('0')) ws.send(`40${namespace},${JSON.stringify({ ticket })}`);
    else messages.push(m);
  });
  const wait = async prefix => {
    const deadline = Date.now() + 15000;
    while (Date.now() < deadline) {
      const index = messages.findIndex(m => m.startsWith(prefix));
      if (index >= 0) return messages.splice(index, 1)[0];
      if (messages.some(m => m.startsWith('44'))) throw new Error('unauthorized');
      await new Promise(resolve => setTimeout(resolve, 10));
    }
    throw new Error('socket timeout ' + prefix);
  };
  await wait(`40${namespace},`);
  let sequence = 0;
  return { ws, wait, send: async body => {
    const id = ++sequence;
    ws.send(`42${namespace},${id}${JSON.stringify(['preview', body])}`);
    const prefix = `43${namespace},${id}`;
    const response = await wait(prefix);
    return JSON.parse(response.slice(prefix.length))[0];
  } };
}
await assert.rejects(connect('f'.repeat(64)), /unauthorized/);
const oneUse = await ticket(); const socket = await connect(oneUse);
await assert.rejects(connect(oneUse), /unauthorized/);
await assert.rejects(connect(await ticket(), '999992'), /unauthorized/);
assert.equal(await redis.exists(`twitch:${channel}:tts:connected`), 0, 'preview must not register as a live overlay');
assert.equal((await socket.send({ voiceId: 'invalid', language: 'en' })).code, 'invalid_voice');
const cooldown = async () => {
  const deadline = Date.now() + 5000;
  while (await redis.exists(`tts:preview:lock:${channel}`)) {
    assert.ok(Date.now() < deadline, 'Preview lock not released');
    await new Promise(r => setTimeout(r, 10));
  }
  await redis.del(`tts:preview:cooldown:${channel}`);
};
await cooldown(); await setCredits(1);
const synthCount = () => calls().filter(c => c.synthesis).length;
const count = synthCount();
assert.equal((await socket.send({ voiceId: 'b'.repeat(32), language: 'en' })).code, 'insufficient_credits');
assert.equal(synthCount(), count);
await cooldown(); await setCredits(10000);
fs.writeFileSync('/tmp/saas-fixtures/state.json', JSON.stringify({ slow: true }));
const pending = socket.send({ voiceId: 'b'.repeat(32), language: 'es', text: 'user text must be ignored'.repeat(100) });
const other = await connect(await ticket());
assert.equal((await other.send({ voiceId: 'b'.repeat(32), language: 'en' })).code, 'preview_busy');
result = await pending;
assert.equal(result.error, false, JSON.stringify(result)); assert.ok(result.data.credits > 0 && result.data.credits <= 150);
assert.equal(result.data.credits, Math.ceil(result.data.text.length * 1.5)); assert.ok(Buffer.from(result.data.audio, 'base64').length > 100);
assert.equal(result.data.text.includes('user text'), false);
assert.equal(synthCount(), count + 1);
assert.equal(calls().filter(c => c.synthesis).at(-1).model, 'fish-audio/drama-3', 'default backend must be OpenRouter Drama 3');
assert.equal(calls().filter(c => c.synthesis).at(-1).route, 'openrouter');
assert.equal(await redis.hGet(`${channel}:tts:usage`, 'fish_credits'), String(result.data.credits));
assert.equal(JSON.parse(await redis.get(`twitch:${channel}:ai:credits`)).balance, 10000 - result.data.credits);
assert.equal(await redis.exists(`twitch:${channel}:tts:processing`), 0);
assert.equal(await redis.exists(`twitch:${channel}:tts:queue`), 0);
assert.equal((await socket.send({ voiceId: 'b'.repeat(32), language: 'en' })).code, 'preview_busy');
await cooldown(); fs.writeFileSync('/tmp/saas-fixtures/state.json', JSON.stringify({ fail: true }));
const spent = await redis.hGet(`${channel}:tts:usage`, 'fish_credits');
const failCount = synthCount();
assert.equal((await socket.send({ voiceId: 'b'.repeat(32), language: 'en' })).code, 'synthesis_failed');
assert.deepEqual(calls().filter(c => c.synthesis).slice(failCount).map(c => c.model), ['fish-audio/drama-3', 's2.1-pro'], 'failure must try both backends in order');
assert.equal(await redis.hGet(`${channel}:tts:usage`, 'fish_credits'), spent);
await cooldown();
fs.writeFileSync('/tmp/saas-fixtures/state.json', JSON.stringify({ failModel: 'fish-audio/drama-3' }));
const fallbackCount = synthCount();
const fallbackBalance = JSON.parse(await redis.get(`twitch:${channel}:ai:credits`)).balance;
result = await socket.send({ voiceId: 'b'.repeat(32), language: 'en' });
assert.equal(result.error, false, JSON.stringify(result));
assert.ok(Buffer.from(result.data.audio, 'base64').length > 100);
assert.deepEqual(calls().filter(c => c.synthesis).slice(fallbackCount).map(c => c.model), ['fish-audio/drama-3', 's2.1-pro']);
assert.equal(await redis.hGet(`${channel}:tts:usage`, 'fish_credits'), String(Number(spent) + result.data.credits));
assert.equal(JSON.parse(await redis.get(`twitch:${channel}:ai:credits`)).balance, fallbackBalance - result.data.credits, 'fallback success charges once');
await cooldown();
assert.equal((await socket.send({ voiceId: '0'.repeat(32), language: 'en' })).code, 'voice_unavailable');
// The saved default and explicit tts.fish arguments are separate paths.
fs.writeFileSync('/tmp/saas-fixtures/state.json', '{}');
const overlay = await connect(undefined, channel, 'speech');
while (!await redis.exists(`twitch:${channel}:tts:connected`)) await new Promise(r => setTimeout(r, 10));
const finishSpeech = async (expected, backend = 'fish-audio/drama-3') => {
  const event = await overlay.wait(`42/speech/${channel},["speech",`);
  const [, payload] = JSON.parse(event.slice(`42/speech/${channel},`.length));
  const lastSynthesis = calls().filter(c => c.synthesis).at(-1);
  assert.equal(lastSynthesis.synthesis.reference_id, expected);
  assert.equal(lastSynthesis.model, backend, 'queued speech must use the selected Fish backend');
  assert.equal(lastSynthesis.route, backend === 's2.1-pro' ? 'fish' : 'openrouter');
  overlay.ws.send(`42/speech/${channel},${JSON.stringify(['speech-ended', { speechID: payload.speechID }])}`);
  const deadline = Date.now() + 5000;
  while (await redis.exists(`twitch:${channel}:tts:processing`)) {
    assert.ok(Date.now() < deadline, 'Speech completion timed out');
    await new Promise(r => setTimeout(r, 10));
  }
};
// Mixed sentence and word-level cues survive the HTTP filter and OpenRouter boundary.
const taggedSpeech = await request('/speech/' + channel, 'POST', {
  mode: 'clone', text: '[happy] Hello <whisper>secret<whisper> and <emphasis>this</emphasis>.', language: 'en',
});
assert.equal(taggedSpeech.status, 200);
await finishSpeech('b'.repeat(32));
assert.equal(calls().filter(c => c.synthesis).at(-1).synthesis.text,
  '[happy] Hello <whisper>secret<whisper> and <emphasis>this</emphasis>.');
// "Allow any tag" (filters.freeformTags): off by default, so unlisted cues are removed.
const lastSpokenText = () => calls().filter(c => c.synthesis).at(-1).synthesis.text;
const freeText = '[happy] [sad in a nervous voice] Hola [laugh   softly] chat <made up>x</made up>';
assert.equal((await request(settingsUrl)).body.data.settings.filters.freeformTags, false, 'free tags are off by default');
assert.equal((await request('/speech/' + channel, 'POST', { mode: 'clone', text: freeText, language: 'en' })).status, 200);
await finishSpeech('b'.repeat(32));
assert.equal(lastSpokenText(), '[happy] Hola chat x');
// On: unlisted square cues reach Drama 3 as written; listed tags still follow their own switch.
const freeSettings = (await request(settingsUrl)).body.data.settings;
freeSettings.filters.freeformTags = true; freeSettings.filters.expressiveTags.happy = false;
let saved = await request(settingsUrl, 'PUT', freeSettings);
assert.equal(saved.status, 200); assert.equal(saved.body.data.settings.filters.freeformTags, true);
// A page loaded before the setting existed sends no freeformTags: the stored value stays.
const { freeformTags: _omitted, ...oldPageFilters } = freeSettings.filters;
saved = await request(settingsUrl, 'PUT', { ...freeSettings, filters: oldPageFilters });
assert.equal(saved.status, 200); assert.equal(saved.body.data.settings.filters.freeformTags, true, 'old page body keeps free tags');
assert.equal((await request('/speech/' + channel, 'POST', { mode: 'clone', text: freeText, language: 'en' })).status, 200);
await finishSpeech('b'.repeat(32));
assert.equal(lastSpokenText(), '[sad in a nervous voice] Hola [laugh softly] chat x');
// The Standard voice never receives free cues, even with the option on (the legacy `piper` provider is the Standard voice).
const standardBefore = calls().filter(c => c.selfHosted).length;
assert.equal((await request('/speech/' + channel, 'POST', { mode: 'speak', provider: 'piper', text: freeText, language: 'en' })).status, 200);
const finishAny = async () => {
  const event = await overlay.wait(`42/speech/${channel},["speech",`);
  const [, payload] = JSON.parse(event.slice(`42/speech/${channel},`.length));
  overlay.ws.send(`42/speech/${channel},${JSON.stringify(['speech-ended', { speechID: payload.speechID }])}`);
  const deadline = Date.now() + 5000;
  while (await redis.exists(`twitch:${channel}:tts:processing`)) {
    assert.ok(Date.now() < deadline, 'Speech completion timed out');
    await new Promise(r => setTimeout(r, 10));
  }
};
await finishAny();
const standardCalls = calls().filter(c => c.selfHosted).slice(standardBefore);
assert.equal(standardCalls.length, 1, 'one Standard synthesis on our own server');
assert.ok(!JSON.stringify(standardCalls[0].selfHosted).includes('nervous') && standardCalls[0].selfHosted.input.includes('Hola chat x'), 'the Standard voice reads the words without free cues');
assert.equal(standardCalls[0].selfHosted.voice, 'am_michael', 'an English message on a new channel uses the male English voice');
assert.equal(standardCalls[0].auth, true); assert.equal(standardCalls[0].deadline, '15000');
// Turn it back off for the rest of the check.
freeSettings.filters.freeformTags = false; freeSettings.filters.expressiveTags.happy = true;
saved = await request(settingsUrl, 'PUT', freeSettings);
assert.equal(saved.status, 200); assert.equal(saved.body.data.settings.filters.freeformTags, false);
fs.writeFileSync('/tmp/saas-fixtures/state.json', JSON.stringify({ failModel: 'fish-audio/drama-3' }));
const fallbackStart = synthCount();
assert.equal((await request('/speech/' + channel, 'POST', {
  mode: 'clone', text: '[happy] Hello <whisper>secret<whisper>.', language: 'en',
})).status, 200);
await finishSpeech('b'.repeat(32), 's2.1-pro');
assert.deepEqual(calls().filter(c => c.synthesis).slice(fallbackStart).map(c => ({ model: c.model, route: c.route, text: c.synthesis.text })), [
  { model: 'fish-audio/drama-3', route: 'openrouter', text: '[happy] Hello <whisper>secret<whisper>.' },
  { model: 's2.1-pro', route: 'fish', text: '[happy] [happy] Hello <whisper>secret<whisper>.' },
]);
fs.writeFileSync('/tmp/saas-fixtures/state.json', '{}');
for (const mode of ['speak', 'clone']) {
  const queued = await request('/speech/' + channel, 'POST', { mode, text: 'Normal speech', language: 'en' });
  assert.equal(queued.status, 200);
  await finishSpeech('b'.repeat(32));
}
const { getMongoDBConnection } = await import('/app/dist/utils/databases/mongodb.database.js');
await getMongoDBConnection('isolated Fish regression');
const { registerTtsFunctions } = await import('/app/dist/utils/ast_parser/functions/tts.functions.js');
const { getFunctionHandler, createExecutionContext } = await import('/app/dist/utils/ast_parser/evaluator.js');
registerTtsFunctions();
const fishHandler = getFunctionHandler('tts.fish');
const favoritesUrl = '/speech/favorites/' + channel;
assert.equal((await request(favoritesUrl, 'GET', null, {})).status, 401);
assert.equal((await request(favoritesUrl, 'POST', { id: 'a'.repeat(32) }, { Authorization: `Bearer ${token}-other`, 'Content-Type': 'application/json' })).status, 403);
assert.equal((await request(favoritesUrl, 'POST', { id: 'invalid' })).status, 400);
assert.deepEqual((await request(favoritesUrl)).body.data, []);
const savedAlice = await request(favoritesUrl, 'POST', { id: 'a'.repeat(32), name: 'Untrusted name' });
assert.equal(savedAlice.status, 200);
assert.deepEqual(savedAlice.body.data, { id: 'a'.repeat(32), name: 'Test voice', alias: 'test_voice' });
assert.equal((await request(favoritesUrl, 'POST', { id: 'a'.repeat(32) })).body.data.alias, 'test_voice');
assert.equal((await request(favoritesUrl)).body.data.length, 1);
const { makeFavoriteAlias } = await import('/app/dist/schemas/channel_fish_voice_favorites.schema.js');
assert.equal(makeFavoriteAlias('Gojó', []), 'gojo_2');
assert.equal(makeFavoriteAlias('Fav Voice', ['fav_voice']), 'fav_voice_2');
for (const [argument, expected] of [['rias_gremory', 'a5711996953b4cfda57cb516e26fe1e0'], ['c'.repeat(32), 'c'.repeat(32)]]) {
  const result = await fishHandler([argument, 'Explicit voice test'], createExecutionContext({ broadcasterId: channel, userId: channel, userLogin: 'test' }));
  assert.equal(result, '');
  await finishSpeech(expected);
}
assert.equal(await fishHandler(['test_voice', 'Favorite voice test'], createExecutionContext({ broadcasterId: channel, userId: channel, userLogin: 'test' })), '');
await finishSpeech('a'.repeat(32));
assert.equal((await request(favoritesUrl + '/' + 'a'.repeat(32), 'DELETE')).status, 200);
assert.deepEqual((await request(favoritesUrl)).body.data, []);
assert.equal((await request('/speech/' + channel, 'POST', { mode: 'clone', text: 'Removed alias', cloneName: 'test_voice' })).status, 400);
const { PREVIEW_PHRASES, choosePreviewPhrase } = await import('/app/dist/server/services/tts/voice_preview.service.js');
for (const language of ['en', 'es']) {
  assert.equal(PREVIEW_PHRASES[language].length, 5);
  for (const text of PREVIEW_PHRASES[language]) assert.ok(Math.ceil(text.length * 1.5) <= 150);
  for (let n = 0; n < 25; n++) assert.ok(PREVIEW_PHRASES[language].includes(choosePreviewPhrase(language).text));
}
const { resolveFishVoice } = await import('/app/dist/server/services/tts/fish_voice_catalog.service.js');
assert.equal(resolveFishVoice('gojo'), '7b5626abdaa044babfc3829ec15acf31');
assert.equal(resolveFishVoice('b'.repeat(32)), 'b'.repeat(32));
assert.equal(resolveFishVoice('constructor'), null);
// The same private session supports all providers, while old Fish clients omit provider.
const previewCredits = async (balance, available = true) => {
  await redis.del([`twitch:${channel}:ai:exhaust`, `${channel}:ai:exhaust`]);
  await redis.set(`twitch:${channel}:ai:credits`, JSON.stringify({
    version: 3, used: 0, limit: 10000, balance, available,
    status: available ? balance > 0 ? 'available' : 'exhausted' : 'unavailable'
  }));
};
const previewCalls = () => calls().filter(call => call.kokoro || call.selfHosted);
const currentBalance = async () => JSON.parse(await redis.get(`twitch:${channel}:ai:credits`)).balance;
for (const body of [
  { provider: 'kokoro', voiceId: 'gojo', language: 'en' },
  { provider: 'piper', voiceId: '../private', language: 'en' },
  { provider: 'other', voiceId: 'af_heart', language: 'en' },
  { provider: 'kokoro', language: 'en' },
  { provider: 'kokoro', voiceId: 'af_heart', language: ['en'] }
]) {
  await cooldown();
  const before = previewCalls().length;
  assert.equal((await socket.send(body)).code, 'invalid_voice');
  assert.equal(previewCalls().length, before, 'invalid requests never reach providers');
}
// Standard previews (like Standard speech) work at any balance, also when it can't be verified, and charge 1/15.
for (const [provider, voiceId, language, expectedVoice, balance, available] of [
  ['kokoro', 'af_heart', 'en', 'af_heart', 10000, true], ['kokoro', 'ef_dora', 'es', 'ef_dora', 0, true],
  ['kokoro', 'em_santa', 'es', 'em_santa', -10, true], ['kokoro', 'bf_emma', 'en', 'bf_emma', 1, true],
  // A dashboard tab from before 2026-11-24 previews Ryan/Ald: the Standard voices that replaced them.
  ['piper', 'en_US-ryan-medium', 'en', 'am_michael', 10000, false], ['piper', 'es_MX-ald-medium', 'es', 'em_alex', 0, true]
]) {
  await cooldown(); await previewCredits(balance, available);
  fs.writeFileSync('/tmp/saas-fixtures/state.json', '{}');
  const before = previewCalls().length;
  result = await socket.send({ provider, voiceId, language, text: 'This user text must be ignored.' });
  assert.equal(result.error, false, JSON.stringify(result));
  assert.equal(result.data.provider, 'kokoro');
  assert.equal(result.data.voiceId, voiceId);
  assert.ok(PREVIEW_PHRASES[language].includes(result.data.text));
  assert.equal(result.data.credits, Math.ceil(Array.from(result.data.text).length / 15));
  assert.equal(result.data.mimeType, 'audio/mpeg');
  assert.ok(Buffer.from(result.data.audio, 'base64').length > 100);
  assert.equal(previewCalls().length, before + 1, 'one successful generation per click, on our own server');
  const last = previewCalls().at(-1);
  assert.equal(last.selfHosted?.voice, expectedVoice, JSON.stringify(last));
  assert.equal(last.selfHosted.response_format, 'mp3');
  // An unverifiable balance is not debited locally (the usage event still carries the credits), as before.
  assert.equal(await currentBalance(), available ? balance - result.data.credits : balance, `${voiceId} charges below zero too`);
  await cooldown();
  const directory = '/app/dist/server/routes/public/speech/' + channel;
  assert.equal(fs.readdirSync(directory).some(name => name.startsWith('preview-')), false, 'preview files are deleted');
}
// The durable Polar event of a self-hosted line: Standard credits, no provider cost, no pending OpenRouter lookup.
const standardEvents = calls().flatMap(call => call.body?.events || []).filter(event => event.metadata?.reason === 'tts_kokoro');
assert.ok(standardEvents.length >= 4, JSON.stringify(calls().filter(call=>call.billing)));
const lastStandardEvent = standardEvents.at(-1);
assert.equal(lastStandardEvent.metadata.credits, result.data.credits);
assert.equal(lastStandardEvent.metadata.category, 'tts');
assert.equal(lastStandardEvent.metadata.provider, 'kokoro');
assert.equal(lastStandardEvent.metadata.cost, 0, 'our own server costs nothing');
assert.equal(lastStandardEvent.metadata._cost?.amount ?? 0, 0);
assert.equal(lastStandardEvent.metadata.quantity, Array.from(result.data.text).length);
assert.equal(lastStandardEvent.metadata.usage_source, 'voice_preview');
const { default: TtsUsagePending } = await import('/app/dist/schemas/tts_usage_pending.schema.js');
assert.equal(await TtsUsagePending.countDocuments({ provider: 'kokoro' }), 0, 'self-hosted previews never wait for an OpenRouter charge');
// Our server busy: the same voice through OpenRouter (DeepInfra only), with its generation id parked for the real charge.
await cooldown(); await previewCredits(10000);
fs.writeFileSync('/tmp/saas-fixtures/state.json', JSON.stringify({ selfHosted: 'busy' }));
let before = previewCalls().length;
result = await socket.send({ provider: 'kokoro', voiceId: 'em_santa', language: 'es' });
assert.equal(result.error, false, JSON.stringify(result));
assert.deepEqual(previewCalls().slice(before).map(call => call.selfHosted ? 'self-hosted' : 'openrouter'), ['self-hosted', 'openrouter']);
assert.deepEqual(previewCalls().at(-1).kokoro.provider, { only: ['deepinfra'], order: ['deepinfra'], allow_fallbacks: false });
assert.equal(previewCalls().at(-1).kokoro.voice, 'em_santa');
assert.equal(await currentBalance(), 10000 - result.data.credits, 'the fallback charges the same Standard credits once');
assert.equal(await TtsUsagePending.countDocuments({ provider: 'kokoro' }), 1, 'an OpenRouter fallback keeps the generation-id cost path');
// A Standard failure on both servers never charges.
await cooldown(); await previewCredits(10000);
fs.writeFileSync('/tmp/saas-fixtures/state.json', JSON.stringify({ selfHosted: 'busy', fail: true }));
before = previewCalls().length;
assert.equal((await socket.send({ provider: 'kokoro', voiceId: 'af_heart', language: 'en' })).code, 'synthesis_failed');
assert.equal(previewCalls().length, before + 2, 'our server, then OpenRouter, nothing else');
assert.equal(await currentBalance(), 10000);
// The female choice changes both languages' stored voices.
const savedSettings = (await request(settingsUrl)).body.data.settings;
assert.deepEqual([savedSettings.voices.gender, savedSettings.voices.en, savedSettings.voices.es], ['male', 'am_michael', 'em_alex']);
assert.equal((await request(settingsUrl, 'PUT', { ...savedSettings, voices: { ...savedSettings.voices, gender: 'female' } })).status, 200);
const femaleSettings = (await request(settingsUrl)).body.data.settings;
assert.deepEqual([femaleSettings.voices.gender, femaleSettings.voices.en, femaleSettings.voices.es], ['female', 'af_heart', 'ef_dora']);
assert.equal(femaleSettings.provider, 'fish', 'the backup voice choice keeps the AI Voices tier');
await cooldown(); await previewCredits(10000);
fs.writeFileSync('/tmp/saas-fixtures/state.json', JSON.stringify({ selfHosted: 'busy', slow: true }));
const kokoroPending = socket.send({ provider: 'kokoro', voiceId: 'af_heart', language: 'en' });
await new Promise(resolve => setTimeout(resolve, 50));
assert.equal((await other.send({ provider: 'piper', voiceId: 'en_US-ryan-medium', language: 'en' })).code, 'preview_busy', 'lock applies across providers');
assert.equal((await kokoroPending).error, false);
await cooldown();
assert.equal((await request(settingsUrl)).body.data.settings.provider, 'fish', 'previews never change saved provider');
assert.equal(await redis.exists(`twitch:${channel}:tts:processing`), 0);
assert.equal(await redis.exists(`twitch:${channel}:tts:queue`), 0);
for (const ws of sockets) ws.close();
assert.ok(calls().filter(call => call.synthesis).every(call => ['fish-audio/drama-3', 's2.1-pro'].includes(call.model)),
  'Fish synthesis must use only OpenRouter Drama 3 and direct Fish s2.1-pro');
await redis.quit();
console.log('PASS TTS previews: AI Voices compatibility/catalog/AST, Standard voice on our own server at any balance (1/15 credits, zero cost, no pending lookup), OpenRouter fallback with its cost path, legacy Piper previews, authentication, validation, shared concurrency, failures, Female/Male saves and file cleanup.');
process.exit(0);
