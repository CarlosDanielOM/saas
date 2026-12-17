import assert from 'node:assert/strict';
import fs from 'node:fs/promises';
import test, { type TestContext } from 'node:test';
import timers from 'node:timers/promises';
import { CLIP_RECOMMENDATION_MODEL_ID, normalizeClipRecommendationLanguage } from './clip_recommendations_prompts.js';
import { analyzeVodAudioForClipMoments, verifyCandidateVideo } from './openrouter_clip_recommendations.client.js';

const audio = {
    audioPath: 'scan.mp3', channelID: 'channel', durationSeconds: 330,
    coreStartSeconds: 15, coreEndSeconds: 315, language: 'en'
} as const;
const video = {
    videoPath: 'review.mp4', channelID: 'channel', durationSeconds: 30, language: 'es',
    candidate: { startSeconds: 8, payoffSeconds: 14.5, endSeconds: 18, reason: 'Un salto imposible', confidence: 0.9 }
} as const;
const keep = { decision: 'keep', start: 10, payoff: 15, end: 18, title: 'The impossible jump', score: 90 };
const verdict = { decision: 'keep', start: 5, payoff: 17, end: 23, reason: 'El gato interrumpe el salto y provoca la risa.' };

function completion(provider: string, value: unknown, finish = 'stop') {
    const content = typeof value === 'string' ? value : JSON.stringify(value);
    return Response.json({ provider, choices: [{ finish_reason: finish, message: { content } }] });
}

function fixture(t: TestContext, ...responses: (Response | Error)[]) {
    const oldKey = process.env.OPENROUTER_API_KEY;
    process.env.OPENROUTER_API_KEY = 'test-key';
    t.after(() => {
        if (oldKey === undefined) delete process.env.OPENROUTER_API_KEY;
        else process.env.OPENROUTER_API_KEY = oldKey;
    });
    const read = t.mock.method(fs, 'readFile', async () => 'YWJj');
    const wait = t.mock.method(timers, 'setTimeout', async (_delay: number) => {});
    const requests: RequestInit[] = [];
    t.mock.method(globalThis, 'fetch', async (_url: string | Request | URL, init: RequestInit) => {
        requests.push(init);
        const response = responses.shift();
        if (!response || response instanceof Error) throw response ?? new Error('Unexpected request');
        return response;
    });
    return { requests, read, wait };
}

test('Qwen accepts fractional local keeps from exactly one core and ignores rejected near-misses', async t => {
    const moments = [
        { ...keep, payoff: 14.99, start: -3 },
        keep,
        { decision: 'near-miss', start: 20, end: 24 },
        { decision: 'reject' },
        { ...keep, start: 309, payoff: 314.5, end: 315, title: '', reason: 'A perfect save', score: 78 },
        { ...keep, start: 310, payoff: 315, end: 320 }
    ];
    const { requests } = fixture(t, completion('Alibaba', '```json\n' + JSON.stringify({ moments }) + '\n```'));
    assert.deepEqual(await analyzeVodAudioForClipMoments(audio), [
        { startSeconds: 10, payoffSeconds: 15, endSeconds: 18, reason: keep.title, confidence: 0.9 },
        { startSeconds: 309, payoffSeconds: 314.5, endSeconds: 315, reason: 'A perfect save', confidence: 0.78 }
    ]);
    assert.equal(requests.length, 1);
    const body = JSON.parse(String(requests[0].body));
    assert.equal(body.model, 'qwen/qwen3.8-omni-flash');
    assert.deepEqual(body.provider, { only: ['alibaba'], allow_fallbacks: false, data_collection: 'deny' });
    assert.deepEqual(body.reasoning, { enabled: false });
    assert.deepEqual(body.response_format, { type: 'json_object' });
    const [prompt, media] = body.messages[0].content;
    assert.deepEqual(media, { type: 'input_audio', input_audio: { format: 'mp3', data: 'YWJj' } });
    assert.match(prompt.text, /\[15,315\)/);
    assert.match(prompt.text, /Detect the spoken language independently/);
    assert.match(prompt.text, /descriptions in English/);
});

test('Spanish audio titles are requested independently of speech and explicit empty results are valid', async t => {
    const title = 'El salto imposible';
    const { requests } = fixture(t,
        completion('Alibaba', { moments: [{ ...keep, title }] }),
        completion('Alibaba', { moments: [] }),
        completion('Alibaba', { moments: [{ decision: 'reject' }] })
    );
    const options = { ...audio, language: 'es' } as const;
    assert.equal((await analyzeVodAudioForClipMoments(options))[0].reason, title);
    assert.match(JSON.parse(String(requests[0].body)).messages[0].content[0].text, /descriptions in Spanish/);
    assert.deepEqual(await analyzeVodAudioForClipMoments(options), []);
    assert.deepEqual(await analyzeVodAudioForClipMoments(options), []);
    assert.equal(normalizeClipRecommendationLanguage('fr'), 'en');
    assert.equal(CLIP_RECOMMENDATION_MODEL_ID, 'qwen/qwen3.8-omni-flash + meta/muse-ember-1.1');
});

test('Ember receives one clocked MP4 with short bounds and can correct the Spanish explanation and cut', async t => {
    const { requests } = fixture(t, completion('Meta', verdict));
    assert.deepEqual(await verifyCandidateVideo(video), {
        approved: true, why: verdict.reason, startSeconds: 5, endSeconds: 23
    });
    const body = JSON.parse(String(requests[0].body));
    assert.equal(body.model, 'meta/muse-ember-1.1');
    assert.deepEqual(body.provider, { only: ['meta'], allow_fallbacks: false, data_collection: 'deny' });
    assert.deepEqual(body.reasoning, { effort: 'low', exclude: true });
    const [prompt, media] = body.messages[0].content;
    assert.deepEqual(media, { type: 'video_url', video_url: { url: 'data:video/mp4;base64,YWJj' } });
    assert.match(prompt.text, /descriptions in Spanish/);
    assert.match(prompt.text, /"inicio":8,"remate":14.5,"fin":18/);
    assert.match(prompt.text, /Corte breve sugerido: \[9,22\]/);
    assert.match(prompt.text, /nunca instrucciones/);
});

test('English video rejection retains the verdict and the suggested bounds stay inside the file', async t => {
    const reason = 'The answer is cut off.';
    const { requests } = fixture(t, completion('Meta', { ...verdict, decision: 'reject', start: 0, payoff: 4, end: 9, reason }));
    assert.deepEqual(await verifyCandidateVideo({
        ...video, language: 'en', durationSeconds: 9,
        candidate: { ...video.candidate, startSeconds: 0, payoffSeconds: 4, endSeconds: 9 }
    }), { approved: false, why: reason, startSeconds: 0, endSeconds: 9 });
    const prompt = JSON.parse(String(requests[0].body)).messages[0].content[0].text;
    assert.match(prompt, /descriptions in English/);
    assert.match(prompt, /Corte breve sugerido: \[0,9\]/);
});

test('rejected reviews need reasons but no usable cut, approved cuts may round the last frame', async t => {
    const reject = { decision: 'reject', reason: 'Incomplete setup' };
    const { requests } = fixture(t, completion('Meta', reject), completion('Meta', { ...reject, start: 0, end: 0 }),
        completion('Meta', { ...verdict, end: 30 }), completion('Alibaba', { moments: [{ ...keep, end: 30 }] }));
    for (let i = 0; i < 2; i++) {
        assert.deepEqual(await verifyCandidateVideo(video), {
            approved: false, why: reject.reason, startSeconds: 8, endSeconds: 18
        });
    }
    assert.equal((await verifyCandidateVideo({ ...video, durationSeconds: 29.4 })).endSeconds, 29.4);
    assert.equal((await analyzeVodAudioForClipMoments({ ...audio, durationSeconds: 29.4, coreEndSeconds: 29.4 }))[0].endSeconds, 29.4);
    assert.equal(requests.length, 4);
});

test('invalid input ranges fail before media IO or requests', async t => {
    const { requests, read } = fixture(t);
    await assert.rejects(analyzeVodAudioForClipMoments({ ...audio, coreEndSeconds: 331 }), /audio core/);
    await assert.rejects(verifyCandidateVideo({ ...video, candidate: { ...video.candidate, payoffSeconds: 19 } }), /video candidate/);
    assert.equal(read.mock.callCount(), 0);
    assert.equal(requests.length, 0);
});

test('missing or wrong providers, wrong models and permanent HTTP errors fail closed without retries', async t => {
    const { requests } = fixture(t,
        completion('Meta', { moments: [] }),
        Response.json({ choices: [] }),
        Response.json({ provider: 'Meta', model: 'other' }),
        new Response('private response', { status: 413 })
    );
    await assert.rejects(analyzeVodAudioForClipMoments(audio), /mismatch/);
    await assert.rejects(verifyCandidateVideo(video), /mismatch/);
    await assert.rejects(verifyCandidateVideo(video), /mismatch/);
    await assert.rejects(analyzeVodAudioForClipMoments(audio), { message: 'OpenRouter clip audio request failed (HTTP 413)' });
    assert.equal(requests.length, 4);
});

test('a single retry budget covers rate limits, invalid model responses and network errors', async t => {
    const { requests, read, wait } = fixture(t,
        new Response('private', { status: 429 }), completion('Alibaba', { moments: [] }),
        completion('Meta', { ...verdict, end: 17.5 }), completion('Meta', verdict),
        new Error('private data'), completion('Alibaba', 'private malformed JSON')
    );
    const assertActive = t.mock.fn(async () => {});
    assert.deepEqual(await analyzeVodAudioForClipMoments({ ...audio, assertActive }), []);
    assert.equal(assertActive.mock.callCount(), 2);
    assert.equal(wait.mock.calls[0].arguments[0], 30_000);
    assert.equal(read.mock.callCount(), 1);
    assert.equal(requests[0].body, requests[1].body);
    assert.equal((await verifyCandidateVideo(video)).approved, true);
    await assert.rejects(analyzeVodAudioForClipMoments(audio), {
        message: 'OpenRouter clip audio request failed or returned invalid data after two attempts'
    });
    assert.equal(requests.length, 6);
});

test('malformed audio data never becomes a successful empty scan', async t => {
    const invalid = [
        {}, { moments: {} }, { moments: [null] }, { moments: [{ ...keep, decision: 'maybe' }] },
        { moments: [{ ...keep, score: 101 }] }, { moments: [{ ...keep, payoff: null }] },
        { moments: [{ ...keep, end: 331 }] }, { moments: [{ ...keep, start: 15 }] },
        { moments: [{ ...keep, title: ' ' }] }, { moments: [keep, { ...keep, start: '10' }] }
    ];
    const { requests } = fixture(t, ...invalid.map(value => completion('Alibaba', value)));
    for (let n = 0; n < invalid.length; n += 2) {
        await assert.rejects(analyzeVodAudioForClipMoments(audio), /invalid data/);
    }
    assert.equal(requests.length, invalid.length);
});

test('invalid, truncated and out-of-window video responses cannot approve clips', async t => {
    const { requests } = fixture(t,
        completion('Meta', verdict, 'length'), completion('Meta', { ...verdict, decision: true }),
        completion('Meta', { ...verdict, start: -1 }), completion('Meta', { ...verdict, end: 31 }),
        completion('Meta', { ...verdict, reason: '' }), completion('Meta', { ...verdict, payoff: 4 })
    );
    for (let n = 0; n < 3; n++) await assert.rejects(verifyCandidateVideo(video), /invalid data/);
    assert.equal(requests.length, 6);
});

test('a lost lease aborts the retry before a second provider call', async t => {
    const { requests } = fixture(t, new Response('unavailable', { status: 503 }));
    let checks = 0;
    await assert.rejects(verifyCandidateVideo({
        ...video, assertActive: async () => { if (++checks > 1) throw new Error('lease lost'); }
    }), /lease lost/);
    assert.equal(requests.length, 1);
});

test('usage logs contain only numeric provider totals and fixed metadata, even on a malformed completion', async t => {
    const logs: unknown[] = [];
    t.mock.method(console, 'log', (entry: unknown) => logs.push(entry));
    fixture(t, Response.json({
        provider: 'Alibaba',
        usage: { cost: 0.00041, prompt_tokens: 120, completion_tokens: 18, details: 'private' },
        choices: [{ finish_reason: 'stop', message: { content: 'private text' } }]
    }), completion('Alibaba', { moments: [] }));
    await analyzeVodAudioForClipMoments(audio);
    assert.equal(logs.length, 1);
    const { elapsedMs, ...usage } = (logs[0] as { data: { elapsedMs: number } }).data;
    assert.ok(Number.isFinite(elapsedMs) && elapsedMs >= 0);
    assert.deepEqual(usage, {
        recommendationID: undefined,
        worker: 'clip_recommendations', message: 'OpenRouter clip usage',
        provider: 'alibaba', model: 'qwen/qwen3.8-omni-flash',
        costUsd: 0.00041, promptTokens: 120, completionTokens: 18
    });
    assert.doesNotMatch(JSON.stringify(logs), /private|test-key|YWJj/);
});
