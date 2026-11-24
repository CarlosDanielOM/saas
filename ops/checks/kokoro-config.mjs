// Read-only check for the API's Standard voice configuration (config-apply/verify in the running container):
// the Kokoro server is configured, reachable over the private network and accepts the token with one short line.
//   scripts/saas-ops config-apply api-<run> --check ops/checks/kokoro-config.mjs
// Never prints the token; makes one synthesis request (a few characters) and no other change.
import assert from 'node:assert/strict';

const url = process.env.KOKORO_TTS_URL?.replace(/\/+$/, '');
const token = process.env.KOKORO_TTS_TOKEN?.trim();
assert.equal(url, 'http://10.10.0.30:8880', 'KOKORO_TTS_URL points at the Kokoro server');
assert.ok(token && token.length >= 16, 'KOKORO_TTS_TOKEN is set');
const health = await fetch(`${url}/healthz`, { signal: AbortSignal.timeout(5000) });
assert.equal(health.status, 200, 'healthz answers');
const status = await health.json();
assert.equal(status.ok, true);
const started = Date.now();
const response = await fetch(`${url}/v1/audio/speech`, {
  method: 'POST',
  headers: { Authorization: `Bearer ${token}`, 'Content-Type': 'application/json', 'X-Deadline-Ms': '15000' },
  body: JSON.stringify({ input: 'Hola.', voice: 'em_alex', response_format: 'mp3' }),
  signal: AbortSignal.timeout(16_500),
});
assert.equal(response.status, 200, `synthesis answers 200 (got ${response.status})`);
assert.match(response.headers.get('content-type') || '', /^audio\/mpeg/);
const audio = Buffer.from(await response.arrayBuffer());
assert.ok(audio.length > 500, 'MP3 audio returned');
console.log(JSON.stringify({ check: 'kokoro-config', url, token: 'present', voices: status.voices, queue: status.queue,
  bytes: audio.length, ms: Date.now() - started, synthMs: response.headers.get('x-synth-ms'), queueMs: response.headers.get('x-queue-ms') }));
