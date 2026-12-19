// Loaded only by saas-ops --test-env NODE_OPTIONS, inside the isolated API candidate.
import fs from 'node:fs';
import { execFileSync } from 'node:child_process';
if (!fs.existsSync('/tmp/saas-fixtures/sample.mp3')) execFileSync('ffmpeg', ['-f', 'lavfi', '-i', 'sine=frequency=440:duration=0.2', '-codec:a', 'libmp3lame', '-y', '/tmp/saas-fixtures/sample.mp3', '-loglevel', 'error']);
if (!fs.existsSync('/tmp/saas-fixtures/sample.wav')) execFileSync('ffmpeg', ['-f', 'lavfi', '-i', 'sine=frequency=440:duration=0.2', '-y', '/tmp/saas-fixtures/sample.wav', '-loglevel', 'error']);
import { createRequire } from 'node:module';
const require = createRequire('/app/package.json');
const { decode } = require('@msgpack/msgpack');
const originalFetch = globalThis.fetch;
let generations = 0;
const generationId = () => `gen-tts-fixture-${process.pid}-${++generations}`;
const logPath = '/tmp/saas-fixtures/provider-calls.jsonl';
const statePath = '/tmp/saas-fixtures/state.json';
const json = (data, status = 200) => new Response(JSON.stringify(data), { status, headers: { 'Content-Type': 'application/json' } });
const voice = (id, title, licensed = false, tags = ['female'], languages = ['en']) => ({
  _id: id, title, licensed, tags, languages, type: 'tts', visibility: 'public', state: 'trained'
});
globalThis.fetch = async (input, options = {}) => {
  const url = new URL(typeof input === 'string' || input instanceof URL ? input : input.url);
  const state = fs.existsSync(statePath) ? JSON.parse(fs.readFileSync(statePath, 'utf8')) : {};
  if (url.hostname === '127.0.0.1' && url.port === '3000') return originalFetch(input, options);
  if (url.hostname === 'qdrant.test') {
    return json(url.pathname === '/' ? { version: '1.18.0' } : { status: 'ok', time: 0, result: url.pathname.endsWith('/exists') ? { exists: true } : { collections: [] } });
  }
  if (url.hostname === 'api.fish.audio') {
    fs.appendFileSync(logPath, JSON.stringify({ url: url.toString(), method: options.method || 'GET' }) + '\n');
    if (url.pathname === '/model') {
      if (url.searchParams.get('title') === 'outage') return json({}, 503);
      return json({ total: 40, has_more: url.searchParams.get('page_number') !== '2', items: [
        { ...voice('a'.repeat(32), 'Alice', true, ['female', 'Calm', 'english', 'narration', 'calm', 'bad tag!']),
          description: '  A calm narrator.  ', cover_image: 'coverimage/' + 'a'.repeat(32), task_count: 2133484,
          samples: [{ audio: 'https://evil.test/x.mp3', text: 'Bad' }, { audio: `https://platform.r2.fish.audio/tasks/2026-08-30/${'1'.repeat(32)}.mp3`, text: ' Hello chat. ' }] },
        { ...voice('b'.repeat(32), 'Bea', false), cover_image: 'https://evil.test/cover.png', task_count: -1,
          samples: [{ audio: 'http://platform.r2.fish.audio/task/' + '2'.repeat(32) + '.mp3', text: 'Insecure' }] },
        voice('c'.repeat(32), 'Carlos', false, ['male'], ['es']),
        { ...voice('d'.repeat(32), 'Removed'), dmca_taken_down: true },
        { ...voice('e'.repeat(32), 'Private'), visibility: 'private' },
        { ...voice('f'.repeat(32), 'Unknown license'), licensed: undefined }
      ] });
    }
    if (url.pathname.startsWith('/model/')) {
      const id = url.pathname.split('/').at(-1);
      return id === '0'.repeat(32) ? json({}, 404) : json(voice(id, 'Test voice'));
    }
    if (url.pathname === '/v1/tts') {
      const payload = decode(options.body);
      const headers = options.headers || {};
      const model = typeof headers.get === 'function' ? headers.get('model') : (headers.model ?? headers.Model);
      if (model !== 's2.1-pro') throw new Error(`Unexpected direct Fish backend: ${model}`);
      fs.appendFileSync(logPath, JSON.stringify({ synthesis: payload, model, route: 'fish' }) + '\n');
      if (state.slow) await new Promise(resolve => setTimeout(resolve, 300));
      if (state.fail || state.failModel === model) return json({ message: 'Unavailable voice' }, 422);
      return new Response(fs.readFileSync('/tmp/saas-fixtures/sample.mp3'), { headers: { 'Content-Type': 'audio/mpeg' } });
    }
  }
  if (url.hostname === 'openrouter.ai' && url.pathname === '/api/v1/audio/speech') {
    const payload = JSON.parse(options.body);
    const headers = new Headers(options.headers);
    if (headers.get('HTTP-Referer') !== 'https://domdimabot.com' || headers.get('X-OpenRouter-Title') !== 'DomDimaBot'
      || headers.get('X-OpenRouter-Description') !== 'DomDimaBot is a Twitch chat bot that helps make streams more engaging and fun.'
      || headers.get('X-OpenRouter-Categories') !== 'general-chat, roleplay' || payload.user !== '999991') {
      throw new Error('Missing or incorrect OpenRouter speech app/user attribution');
    }
    if (payload.model === 'fish-audio/drama-3') {
      if (payload.response_format !== 'mp3' || !/^[a-f\d]{32}$/i.test(payload.voice)) throw new Error('Invalid OpenRouter Fish request');
      fs.appendFileSync(logPath, JSON.stringify({ synthesis: { text: payload.input, reference_id: payload.voice, format: 'mp3' },
        model: payload.model, route: 'openrouter', request: payload }) + '\n');
      if (state.slow) await new Promise(resolve => setTimeout(resolve, 300));
      if (state.fail || state.failModel === payload.model) return json({ error: 'Provider unavailable' }, 503);
      // Like production: the cost is not in the response, only the generation id to look it up later.
      return new Response(fs.readFileSync('/tmp/saas-fixtures/sample.mp3'), { headers: { 'Content-Type': 'audio/mpeg', 'X-Generation-Id': generationId() } });
    }
    fs.appendFileSync(logPath, JSON.stringify({ kokoro: JSON.parse(options.body) }) + '\n');
    if (state.slow) await new Promise(resolve => setTimeout(resolve, 300));
    if (state.fail) return json({ error: 'Provider unavailable' }, 503);
    return new Response(fs.readFileSync('/tmp/saas-fixtures/sample.mp3'), { headers: { 'Content-Type': 'audio/mpeg', 'X-Generation-Id': generationId() } });
  }
  // Our own Kokoro server (the Standard voice). `selfHosted` in state.json: 'busy' | 'timeout' | 'down' | 'unauthorized'.
  if (url.hostname === 'kokoro.test' && url.pathname === '/v1/audio/speech') {
    const headers = new Headers(options.headers);
    const body = JSON.parse(options.body);
    fs.appendFileSync(logPath, JSON.stringify({ selfHosted: body, auth: headers.get('authorization') === 'Bearer test-only-kokoro-token',
      deadline: headers.get('x-deadline-ms') }) + '\n');
    if (state.selfHosted === 'down') throw new TypeError('fetch failed: connect ECONNREFUSED');
    if (state.selfHosted === 'busy') return json({ error: 'busy' }, 503);
    if (state.selfHosted === 'unauthorized' || headers.get('authorization') !== 'Bearer test-only-kokoro-token') return json({ error: 'unauthorized' }, 401);
    if (state.selfHosted === 'timeout') await new Promise((resolve, reject) => {
      const timer = setTimeout(resolve, 60_000);
      options.signal?.addEventListener('abort', () => { clearTimeout(timer); reject(new DOMException('aborted', 'AbortError')); }, { once: true });
    });
    if (/^[jz]/.test(body.voice)) return json({ error: 'unknown voice' }, 400);
    return new Response(fs.readFileSync('/tmp/saas-fixtures/sample.mp3'), { headers: { 'Content-Type': 'audio/mpeg', 'X-Audio-Seconds': '0.2', 'X-Queue-Ms': '0', 'X-Synth-Ms': '5' } });
  }
  // MiniMax Speech 2.8 Turbo (Quality tier). `minimax` in state.json: 'down' | 'error' | 'api_error'.
  if (url.hostname === 'minimax.test' && url.pathname === '/v1/t2a_v2') {
    const headers = new Headers(options.headers);
    const body = JSON.parse(options.body);
    fs.appendFileSync(logPath, JSON.stringify({ minimax: body, auth: headers.get('authorization') === 'Bearer test-only-minimax-token' }) + '\n');
    if (state.minimax === 'down') throw new TypeError('fetch failed: connect ECONNREFUSED');
    if (state.minimax === 'error' || headers.get('authorization') !== 'Bearer test-only-minimax-token') return json({ error: 'unauthorized' }, 503);
    if (state.minimax === 'api_error') return json({ base_resp: { status_code: 1004, status_msg: 'rate limit' } }, 200);
    const audioHex = fs.readFileSync('/tmp/saas-fixtures/sample.mp3').toString('hex');
    return json({ data: { audio: audioHex, status: 2 }, base_resp: { status_code: 0, status_msg: 'success' } }, 200);
  }
  if (url.hostname === 'api.polar.sh') {
    const body = options.body ? JSON.parse(String(options.body)) : input instanceof Request ? await input.clone().json() : undefined;
    fs.appendFileSync(logPath, JSON.stringify({ billing: url.pathname, body }) + '\n');
    return json({ events: [], inserted: 1, duplicates: 0 });
  }
  throw new Error(`Unmocked external request blocked: ${url.origin}${url.pathname}`);
};
const { fishTtsService } = await import('/app/dist/server/services/tts/fish_tts.service.js');
const synthesize = fishTtsService.synthesize.bind(fishTtsService);
fishTtsService.synthesize = async request => {
  const result = await synthesize(request);
  if (result.error) console.log('Fixture synthesis error:', result.message);
  return result;
};
