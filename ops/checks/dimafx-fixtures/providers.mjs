// Loaded only by saas-ops --test-env NODE_OPTIONS, inside the isolated API candidate.
// Mocks every external dependency of the DimaFX queue: our Kokoro server (Standard voice), Qdrant,
// Polar billing, and Twitch. Loopback API traffic passes through untouched.
import fs from 'node:fs';
import { execFileSync } from 'node:child_process';
import { createRequire } from 'node:module';
const require = createRequire('/app/package.json');
const mongoose = require('mongoose');
const originalUpdateOne = mongoose.Model.updateOne;
mongoose.Model.updateOne = function (filter, update, ...args) {
  const fault = '/tmp/saas-fixtures/fail-finalization-once';
  if (this.modelName === 'ExtensionWalletTransaction' && update?.$set?.['metadata.fulfillment'] === 'fulfilled' && fs.existsSync(fault)) {
    fs.unlinkSync(fault);
    throw new Error('Fixture: process interrupted before ledger finalization');
  }
  return originalUpdateOne.call(this, filter, update, ...args);
};

if (!fs.existsSync('/tmp/saas-fixtures/sample.mp3')) {
  execFileSync('ffmpeg', ['-f', 'lavfi', '-i', 'sine=frequency=440:duration=0.3', '-codec:a', 'libmp3lame', '-y', '/tmp/saas-fixtures/sample.mp3', '-loglevel', 'error']);
}

const originalFetch = globalThis.fetch;
const logPath = '/tmp/saas-fixtures/provider-calls.jsonl';
const json = (data, status = 200) =>
  new Response(JSON.stringify(data), { status, headers: { 'Content-Type': 'application/json' } });

globalThis.fetch = async (input, options = {}) => {
  const url = new URL(typeof input === 'string' || input instanceof URL ? input : input.url);
  if (url.hostname === '127.0.0.1' && ['3000', '4001'].includes(url.port)) return originalFetch(input, options);

  // Our own Kokoro server (the Standard voice). Logged with the spoken text as `text`, like the old Piper stub.
  if (url.hostname === 'kokoro.test' && url.pathname === '/v1/audio/speech') {
    const payload = JSON.parse(options.body || '{}');
    fs.appendFileSync(logPath, JSON.stringify({ synthesis: { text: payload.input, voice: payload.voice, format: payload.response_format } }) + '\n');
    if (!payload.input || !String(payload.input).trim()) return json({ error: 'no text' }, 400);
    if (String(payload.input).includes('RESTART_PENDING')) await new Promise(resolve => setTimeout(resolve, 5000));
    return new Response(fs.readFileSync('/tmp/saas-fixtures/sample.mp3'), { headers: { 'Content-Type': 'audio/mpeg' } });
  }

  if (url.hostname === 'qdrant.test') {
    return json(url.pathname === '/'
      ? { version: '1.18.0' }
      : { status: 'ok', time: 0, result: url.pathname.endsWith('/exists') ? { exists: true } : { collections: [] } });
  }

  if (url.hostname === 'api.polar.sh') {
    fs.appendFileSync(logPath, JSON.stringify({ billing: url.pathname }) + '\n');
    return json({ events: [], inserted: 1, duplicates: 0 });
  }

  if (url.hostname === 'id.twitch.tv' || url.hostname === 'api.twitch.tv') {
    // Auth tokens are pre-seeded in Redis; a real Twitch call means the
    // fixture leaked. Fail loudly instead of hitting the network.
    fs.appendFileSync(logPath, JSON.stringify({ twitch: url.toString() }) + '\n');
    return json({}, 401);
  }

  throw new Error(`Unmocked external request blocked: ${url.origin}${url.pathname}`);
};
