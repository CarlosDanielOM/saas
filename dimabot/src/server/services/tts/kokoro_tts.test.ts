import assert from 'node:assert/strict';
import { after, beforeEach, mock, test } from 'node:test';
import fs from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';
const outputDir = await fs.mkdtemp(path.join(os.tmpdir(), 'kokoro-test-'));
mock.module('./speech_output.js', { namedExports: {
    PUBLIC_SPEECH_DIR: outputDir, buildPublicPath: () => '/speech/audio/test/line', ensureSpeechOutputDir: async () => outputDir
} });
const { kokoroTtsService, KOKORO_SELF_HOSTED_BACKEND, SELF_HOSTED_DEADLINE_MS } = await import('./kokoro_tts.service.js');
const originalFetch = globalThis.fetch;
const saved = { key: process.env.OPENROUTER_API_KEY, url: process.env.KOKORO_TTS_URL, token: process.env.KOKORO_TTS_TOKEN };
const restore = (name: string, value: string | undefined) => { if (value === undefined) delete process.env[name]; else process.env[name] = value; };
after(async () => {
    globalThis.fetch = originalFetch;
    restore('OPENROUTER_API_KEY', saved.key); restore('KOKORO_TTS_URL', saved.url); restore('KOKORO_TTS_TOKEN', saved.token);
    await fs.rm(outputDir, { recursive: true, force: true });
});
beforeEach(() => {
    process.env.OPENROUTER_API_KEY = 'test-only';
    process.env.KOKORO_TTS_URL = 'http://kokoro.test:8880/';
    process.env.KOKORO_TTS_TOKEN = 'self-hosted-token';
});
const request = { channelID: 'test', speechID: 'line', mode: 'speak', provider: 'kokoro',
    text: 'Hello chat!', language: 'en', voice: 'af_heart', outputPath: '' } as const;
const mp3 = (bytes = 'ID3test-audio', headers: Record<string, string> = {}) =>
    new Response(Buffer.from(bytes), { headers: { 'content-type': 'audio/mpeg', ...headers } });
type Call = { url: string; headers: Record<string, string>; body: Record<string, unknown> };
/** `selfHosted` answers our server; OpenRouter always answers with its own audio and a generation id. */
function route(selfHosted: (init: RequestInit) => Promise<Response> | Response) {
    const calls: Call[] = [];
    globalThis.fetch = async (input, init) => {
        const url = String(input);
        calls.push({ url, headers: init?.headers as Record<string, string>, body: JSON.parse(String(init?.body)) });
        if (url.startsWith('http://kokoro.test:8880/')) return selfHosted(init!);
        assert.equal(url, 'https://openrouter.ai/api/v1/audio/speech');
        return mp3('ID3openrouter', { 'x-generation-id': 'gen-123' });
    };
    return calls;
}

test('our own server speaks first: token, deadline header, mp3, no provider cost and no generation id', async () => {
    const calls = route(() => mp3('ID3self-hosted'));
    const result = await kokoroTtsService.synthesize(request);
    assert.equal(result.error, false);
    assert.equal(calls.length, 1);
    assert.equal(calls[0].url, 'http://kokoro.test:8880/v1/audio/speech');
    assert.deepEqual(calls[0].headers, { Authorization: 'Bearer self-hosted-token', 'Content-Type': 'application/json', 'X-Deadline-Ms': String(SELF_HOSTED_DEADLINE_MS) });
    assert.deepEqual(calls[0].body, { input: request.text, voice: 'af_heart', response_format: 'mp3' });
    assert.equal(result.backend, 'self-hosted');
    assert.equal(result.fallbackReason, undefined);
    assert.equal(result.mimeType, 'audio/mpeg');
    assert.deepEqual(result.providerCost, { backend: KOKORO_SELF_HOSTED_BACKEND, bytes: Buffer.byteLength(request.text) });
    assert.equal((await fs.readFile(result.outputPath!)).toString(), 'ID3self-hosted');
    assert.equal(result.outputPath, path.join(outputDir, 'test', 'line.mp3'));
});

test('any self-hosted failure falls back to OpenRouter DeepInfra with the same voice and keeps the generation id', async () => {
    const failures: Array<[string, () => Promise<Response> | Response]> = [
        ['busy', () => new Response('{"error":"busy"}', { status: 503 })],
        ['http_504', () => new Response('{}', { status: 504 })],
        ['http_401', () => new Response('{}', { status: 401 })],
        ['http_400', () => new Response('{"error":"unknown voice"}', { status: 400 })],
        ['http_500', () => new Response('{}', { status: 500 })],
        ['connection', () => { throw new TypeError('fetch failed'); }],
        ['bad_audio', () => new Response('{}', { headers: { 'content-type': 'application/json' } })],
        ['bad_audio', () => new Response(new Uint8Array(), { headers: { 'content-type': 'audio/mpeg' } })],
    ];
    for (const [reason, answer] of failures) {
        const calls = route(answer);
        const result = await kokoroTtsService.synthesize({ ...request, voice: 'em_santa' });
        assert.equal(result.error, false, reason);
        assert.equal(result.backend, 'openrouter', reason);
        assert.equal(result.fallbackReason, reason);
        assert.equal(calls.length, 2, reason);
        assert.deepEqual(calls[1].body, {
            model: 'hexgrad/kokoro-82m', input: request.text, voice: 'em_santa', response_format: 'mp3', user: request.channelID,
            provider: { only: ['deepinfra'], order: ['deepinfra'], allow_fallbacks: false }
        });
        assert.equal(calls[1].headers.Authorization, 'Bearer test-only');
        assert.deepEqual(result.providerCost, { backend: 'hexgrad/kokoro-82m', bytes: Buffer.byteLength(request.text), generationId: 'gen-123' });
        assert.equal((await fs.readFile(result.outputPath!)).toString(), 'ID3openrouter');
    }
});

test('a self-hosted request that hangs past its deadline falls back in time', async (t) => {
    t.mock.timers.enable({ apis: ['setTimeout'] });
    const calls = route(init => new Promise((_resolve, reject) => init.signal!.addEventListener('abort', () => reject(new Error('aborted')))));
    const pending = kokoroTtsService.synthesize(request);
    await new Promise(resolve => setImmediate(resolve));
    t.mock.timers.tick(SELF_HOSTED_DEADLINE_MS + 1_600);
    const result = await pending;
    assert.equal(result.backend, 'openrouter');
    assert.equal(result.fallbackReason, 'timeout');
    assert.equal(calls.length, 2);
});

test('Japanese and Chinese voices, missing settings and over-long text go straight to OpenRouter', async () => {
    for (const voice of ['jf_alpha', 'zm_yunxi']) {
        const calls = route(() => { throw new Error('our server must not be asked'); });
        const result = await kokoroTtsService.synthesize({ ...request, voice });
        assert.deepEqual([result.backend, result.fallbackReason, calls.length, calls[0].body.voice], ['openrouter', 'voice_not_installed', 1, voice]);
    }
    delete process.env.KOKORO_TTS_TOKEN;
    let calls = route(() => { throw new Error('our server must not be asked'); });
    assert.equal((await kokoroTtsService.synthesize(request)).fallbackReason, 'not_configured');
    assert.equal(calls.length, 1);
    process.env.KOKORO_TTS_TOKEN = 'self-hosted-token';
    calls = route(() => { throw new Error('our server must not be asked'); });
    assert.equal((await kokoroTtsService.synthesize({ ...request, text: 'a'.repeat(1001) })).fallbackReason, 'text_too_long');
    assert.equal(calls.length, 1);
});

test('a caller that cancels is never retried on OpenRouter', async () => {
    const controller = new AbortController();
    const calls = route(init => new Promise((_resolve, reject) => {
        init.signal!.addEventListener('abort', () => reject(new DOMException('aborted', 'AbortError')));
        controller.abort();
    }));
    const result = await kokoroTtsService.synthesize({ ...request, signal: controller.signal });
    assert.equal(result.error, true);
    assert.equal(calls.length, 1);
});

test('unsupported voice, empty input and missing credentials never call a paid endpoint', async () => {
    globalThis.fetch = async () => { throw new Error('Must not call provider'); };
    assert.equal((await kokoroTtsService.synthesize({ ...request, voice: 'gojo' })).error, true);
    assert.equal((await kokoroTtsService.synthesize({ ...request, text: ' ' })).error, true);
    delete process.env.KOKORO_TTS_URL;
    delete process.env.OPENROUTER_API_KEY;
    assert.equal((await kokoroTtsService.synthesize(request)).error, true);
});

test('when both servers fail the request fails (no further fallback)', async () => {
    globalThis.fetch = async (input) => String(input).startsWith('http://kokoro.test') ? new Response('{}', { status: 503 })
        : new Response('{}', { status: 502 });
    const result = await kokoroTtsService.synthesize(request);
    assert.equal(result.error, true);
    assert.match(result.message, /HTTP 502/);
});

test('private callers keep their own output path', async () => {
    route(() => mp3('ID3private'));
    const outputPath = path.join(outputDir, 'private', 'speech.mp3');
    const result = await kokoroTtsService.synthesize({ ...request, privateOutput: true, outputPath });
    assert.equal(result.outputPath, outputPath);
    assert.equal(result.publicPath, undefined);
});
