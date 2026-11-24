// Use kokoro-fixtures/api-env.json with disposable Mongo/Redis through saas-ops.
import assert from 'node:assert/strict';
import fs from 'node:fs';
import { execFileSync } from 'node:child_process';
import { getMongoDBConnection } from '/app/dist/utils/databases/mongodb.database.js';
import { getDragonflyClient } from '/app/dist/utils/databases/dragonfly.database.js';
import Users from '/app/dist/schemas/users.schema.js';
import { upsertChannelTtsSettings } from '/app/dist/schemas/channel_tts_settings.schema.js';

assert.equal(process.env.SAAS_TARGET, 'api');
await getMongoDBConnection('PaidExhaustionCheck');
const redis = await getDragonflyClient('PaidExhaustionCheck');
const channel = '99119901';
const customer = '11111111-1111-4111-8111-111111111111';
await Users.create({ name: 'fixture', plan_tier: 'pro', polar_sh_customer_id: customer,
  accounts: [{ type: 'twitch', id: channel, name: 'fixture' }] });
// AI Voices by default; the Standard voice (the backup) is female, with bf_emma as the English other voice.
await upsertChannelTtsSettings(channel, { provider: 'fish', defaultLanguage: 'en', voices: { gender: 'female', override: 'bf_emma', cloneDefault: 'gojo' } });
await redis.hSet('token:paid-exhaustion-fixture', { id: channel, login: 'fixture', display_name: 'Fixture' });

const ws = new WebSocket('ws://127.0.0.1:3000/socket.io/?EIO=4&transport=websocket');
const messages = [];
ws.addEventListener('message', event => {
  const message = String(event.data);
  if (message === '2') ws.send('3');
  else if (message.startsWith('0')) ws.send(`40/speech/${channel},`);
  else messages.push(message);
});
async function wait(prefix) {
  const deadline = Date.now() + 15000;
  while (Date.now() < deadline) {
    const index = messages.findIndex(message => message.startsWith(prefix));
    if (index >= 0) return messages.splice(index, 1)[0];
    await new Promise(resolve => setTimeout(resolve, 10));
  }
  throw Error('Socket timeout: ' + prefix);
}
await wait(`40/speech/${channel},`);
ws.send(`42/speech/${channel},${JSON.stringify(['speech-overlay-ready'])}`);
await new Promise(resolve => setTimeout(resolve, 100));
const calls = () => fs.existsSync('/tmp/saas-fixtures/calls.jsonl')
  ? fs.readFileSync('/tmp/saas-fixtures/calls.jsonl', 'utf8').trim().split('\n').filter(Boolean).map(JSON.parse) : [];

try {
  // Exhausted credits on every plan: AI Voices fall back to the channel's Standard voice; Standard speaks below zero.
  // `busy` = our Kokoro server answers 503, so the same voice comes from OpenRouter (DeepInfra only).
  const scenarios = [
    { plan: 'free', provider: 'fish', voice: 'bf_emma' },
    { plan: 'premium', provider: 'fish', voice: 'bf_emma' },
    { plan: 'pro', provider: 'fish', voice: 'bf_emma' },
    { plan: 'free', provider: 'kokoro', voice: 'am_michael' },
    { plan: 'premium', provider: 'kokoro', voice: 'am_michael' },
    { plan: 'pro', provider: 'kokoro', voice: 'am_michael' },
    { plan: 'free', provider: 'piper', voice: 'bf_emma' },
    { plan: 'premium', provider: 'fish', voice: 'bf_emma', busy: true },
    { plan: 'free', provider: 'kokoro', voice: 'am_michael', busy: true },
    { plan: 'pro', provider: 'kokoro', voice: 'am_michael', available: true },
  ];
  for (const scenario of scenarios) {
    await redis.hSet(`accounts:twitch:${channel}:data`, {
      id: channel, name: 'fixture', plan_tier: scenario.plan, polar_sh_customer_id: customer,
    });
    await redis.del([`twitch:${channel}:ai:exhaust`, `${channel}:ai:exhaust`]);
    await redis.set(`twitch:${channel}:ai:credits`, JSON.stringify({ version: 3,
      used: scenario.available ? 0 : 10000, limit: 10000, balance: scenario.available ? 10000 : 0,
      available: true, status: scenario.available ? 'available' : 'exhausted' }), { EX: 300 });
    fs.writeFileSync('/tmp/saas-fixtures/state.json', JSON.stringify({ selfHosted: scenario.busy ? 'busy' : undefined }));
    const before = calls().length;
    const response = await fetch(`http://127.0.0.1:3000/speech/${channel}`, {
      method: 'POST', headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ provider: scenario.provider, mode: scenario.provider === 'fish' ? 'clone' : 'speak',
        ...(scenario.provider === 'fish' ? { cloneName: 'gojo' } : scenario.provider === 'kokoro' ? { voice: 'am_michael' } : {}),
        text: '[happy] 0123456789abcdef', language: 'en' }),
    });
    assert.equal(response.status, 200, await response.text());
    const prefix = `42/speech/${channel},`;
    const [, payload] = JSON.parse((await wait(prefix + '["speech",')).slice(prefix.length));
    assert.equal(payload.mode, 'speak');
    assert.equal(payload.text, '0123456789abcdef');
    assert.equal(payload.mimeType, 'audio/mpeg');
    // Fetch the actual served file from the isolated API, regardless of public URL settings.
    const served = await fetch('http://127.0.0.1:3000' + new URL(payload.audioUrl, 'http://127.0.0.1:3000').pathname);
    assert.equal(served.status, 200);
    assert.ok((await served.arrayBuffer()).byteLength > 44);
    const newCalls = calls().slice(before);
    const selfHosted = newCalls.filter(call => call.selfHosted);
    const openrouter = newCalls.filter(call => call.kokoro);
    assert.equal(selfHosted.length, 1, 'our Kokoro server is always asked first');
    assert.equal(selfHosted[0].selfHosted.voice, scenario.voice);
    assert.equal(openrouter.length, scenario.busy ? 1 : 0);
    if (scenario.busy) {
      assert.equal(openrouter[0].kokoro.voice, scenario.voice, 'the fallback speaks the same voice');
      assert.deepEqual(openrouter[0].kokoro.provider, { only: ['deepinfra'], order: ['deepinfra'], allow_fallbacks: false });
    }
    const balance = JSON.parse(await redis.get(`twitch:${channel}:ai:credits`)).balance;
    assert.equal(balance, (scenario.available ? 10000 : 0) - 2, 'one Standard charge (16 characters = 2 credits), also below zero');
    ws.send(`42/speech/${channel},${JSON.stringify(['speech-ended', { speechID: payload.speechID }])}`);
    for (let attempt = 0; attempt < 100; attempt++) {
      if (!await redis.exists(`twitch:${channel}:tts:processing`)) break;
      await new Promise(resolve => setTimeout(resolve, 10));
    }
    assert.equal(await redis.exists(`twitch:${channel}:tts:processing`), 0);
    console.log(`PASS ${scenario.plan}/${scenario.provider}/${scenario.busy ? 'self-hosted busy' : scenario.available ? 'available' : 'exhausted'} -> Standard ${scenario.voice}`);
  }
} finally { ws.close(); }

execFileSync(process.execPath, ['--experimental-test-module-mocks', '--test', '--test-force-exit',
  '/app/dist/handlers/tts_credit_fallback.test.js', '/app/dist/handlers/tts_queue_credits.test.js',
  '/app/dist/server/services/tts/kokoro_tts.test.js', '/app/dist/utils/tts_usage.test.js'],
{ stdio: 'inherit', timeout: 60000, env: { ...process.env, NODE_OPTIONS: '' } });
console.log('PASS: exhausted credits on every plan use the Standard voice (below zero), the backup voice choice, the OpenRouter fallback, overlay playback and one charge per line');
process.exit(0);
