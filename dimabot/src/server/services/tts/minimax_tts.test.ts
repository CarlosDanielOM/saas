import assert from 'node:assert/strict';
import fs from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';
import { afterEach, test } from 'node:test';

import { MINIMAX_TTS_BACKEND, MINIMAX_TTS_MODEL, minimaxTtsService } from './minimax_tts.service.js';
import { FEATURED_QUALITY_VOICES, qualityVoiceFor, resolveQualityVoice } from '../../../utils/tts/minimax_voices.util.js';

const originalFetch = globalThis.fetch;
const originalKey = process.env.MINI_TOKEN_PLAN_API_KEY;
const originalUrl = process.env.MINIMAX_TTS_URL;
const tempDirs: string[] = [];

afterEach(async () => {
    globalThis.fetch = originalFetch;
    if (originalKey === undefined) delete process.env.MINI_TOKEN_PLAN_API_KEY;
    else process.env.MINI_TOKEN_PLAN_API_KEY = originalKey;
    if (originalUrl === undefined) delete process.env.MINIMAX_TTS_URL;
    else process.env.MINIMAX_TTS_URL = originalUrl;
    await Promise.all(tempDirs.splice(0).map(dir => fs.rm(dir, { recursive: true, force: true })));
});

async function tempOutput(name = 'speech.mp3'): Promise<string> {
    const dir = await fs.mkdtemp(path.join(os.tmpdir(), 'minimax-tts-test-'));
    tempDirs.push(dir);
    return path.join(dir, name);
}

test('quality voice helpers resolve curated voices and apply language-scoped overrides', () => {
    assert.equal(resolveQualityVoice('english_trustworth_man'), 'English_Trustworth_Man');
    assert.equal(resolveQualityVoice('unknown_voice'), null);
    assert.equal(qualityVoiceFor('en', 'female', null, 'es'), FEATURED_QUALITY_VOICES.en.female);
    assert.equal(qualityVoiceFor('es', 'male', null, 'es'), FEATURED_QUALITY_VOICES.es.male);
    // An English override applies to English only; Spanish keeps its Female/Male voice.
    assert.equal(qualityVoiceFor('en', 'male', 'English_Aussie_Bloke', 'es'), 'English_Aussie_Bloke');
    assert.equal(qualityVoiceFor('es', 'male', 'English_Aussie_Bloke', 'es'), FEATURED_QUALITY_VOICES.es.male);
    // A voice outside English/Spanish applies to the channel's default language only.
    assert.equal(qualityVoiceFor('es', 'male', 'Japanese_LoyalKnight', 'es'), 'Japanese_LoyalKnight');
    assert.equal(qualityVoiceFor('en', 'male', 'Japanese_LoyalKnight', 'es'), FEATURED_QUALITY_VOICES.en.male);
});

test('MiniMax TTS synthesizes speech-2.8-turbo audio and returns zero-cost backend metadata', async () => {
    process.env.MINI_TOKEN_PLAN_API_KEY = 'test-minimax-token';
    process.env.MINIMAX_TTS_URL = 'http://minimax.test';
    const mp3Bytes = Buffer.from('ID3minimax-audio');
    const calls: Array<{ url: string; init?: RequestInit }> = [];
    globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
        calls.push({ url: String(input), init });
        return new Response(JSON.stringify({
            data: { audio: mp3Bytes.toString('hex'), status: 2 },
            base_resp: { status_code: 0, status_msg: 'success' }
        }), { status: 200, headers: { 'Content-Type': 'application/json' } });
    }) as typeof fetch;

    const outputPath = await tempOutput();
    const result = await minimaxTtsService.synthesize({
        channelID: '42',
        speechID: 'sp-1',
        mode: 'speak',
        provider: 'minimax',
        text: 'Hello chat!',
        language: 'en',
        voice: 'English_Trustworth_Man',
        outputPath,
        privateOutput: true
    });

    assert.equal(result.error, false);
    assert.equal(result.mimeType, 'audio/mpeg');
    assert.equal(result.outputPath, outputPath);
    assert.deepEqual(result.providerCost, { backend: MINIMAX_TTS_BACKEND, bytes: Buffer.byteLength('Hello chat!', 'utf8') });
    assert.deepEqual(await fs.readFile(outputPath), mp3Bytes);
    assert.equal(calls.length, 1);
    assert.equal(calls[0].url, 'http://minimax.test/v1/t2a_v2');
    assert.equal((calls[0].init?.headers as Record<string, string>).Authorization, 'Bearer test-minimax-token');
    const body = JSON.parse(String(calls[0].init?.body));
    assert.equal(body.model, MINIMAX_TTS_MODEL);
    assert.equal(body.voice_setting.voice_id, 'English_Trustworth_Man');
    assert.equal(body.audio_setting.format, 'mp3');
});

test('MiniMax TTS rejects invalid voices, missing keys, API errors, bad hex, and oversized audio', async () => {
    const outputPath = await tempOutput();
    const base = { channelID: '42', speechID: 'sp-2', mode: 'speak' as const, provider: 'minimax' as const, text: 'Hello', language: 'en' as const, voice: 'English_Trustworth_Man', outputPath, privateOutput: true };

    delete process.env.MINI_TOKEN_PLAN_API_KEY;
    assert.equal((await minimaxTtsService.synthesize(base)).error, true);

    process.env.MINI_TOKEN_PLAN_API_KEY = 'test-key';
    assert.equal((await minimaxTtsService.synthesize({ ...base, voice: 'not_a_voice' })).error, true);
    assert.equal((await minimaxTtsService.synthesize({ ...base, text: '   ' })).error, true);

    globalThis.fetch = (async () => new Response('down', { status: 503 })) as typeof fetch;
    assert.equal((await minimaxTtsService.synthesize(base)).error, true);

    globalThis.fetch = (async () => new Response(JSON.stringify({ base_resp: { status_code: 1004, status_msg: 'rate limit' } }), { status: 200 })) as typeof fetch;
    const apiErr = await minimaxTtsService.synthesize(base);
    assert.equal(apiErr.error, true);
    assert.match(apiErr.message, /rate limit/);

    globalThis.fetch = (async () => new Response(JSON.stringify({ data: { audio: 'not-hex!' }, base_resp: { status_code: 0 } }), { status: 200 })) as typeof fetch;
    assert.equal((await minimaxTtsService.synthesize(base)).error, true);

    globalThis.fetch = (async () => new Response(JSON.stringify({ data: { audio: Buffer.alloc(32).toString('hex') }, base_resp: { status_code: 0 } }), { status: 200 })) as typeof fetch;
    assert.equal((await minimaxTtsService.synthesize({ ...base, maxAudioBytes: 16 })).error, true);
});
