/** public/media-sources.js (players served by the API): URL rewrite, candidate choice, capability cache, step-down. */
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { runInNewContext } from 'node:vm';
import test from 'node:test';

const source = readFileSync(new URL('./public/media-sources.js', import.meta.url), 'utf8');
const ID = '0123456789abcdef01234567';
const MEDIA = `https://api.domdimabot.com/media/${ID}`;
const plain = <T>(value: T): T => JSON.parse(JSON.stringify(value));

interface Helper {
    parseMediaUrl(url: unknown): { sourcesUrl: string; fragment: string } | null;
    pickCandidates(payload: unknown, caps: { vp9: boolean; hevc: boolean } | null, plainUrl: string, fragment?: string): string[];
    resolveCandidates(url: string, mediaType?: string): Promise<string[]>;
    capabilities(): Promise<{ vp9: boolean; hevc: boolean }>;
    play(element: EventTarget & { src: string }, url: string, options: Record<string, unknown>): { cancel(): void };
}

function load(globals: Record<string, unknown> = {}): Helper {
    const sandbox: Record<string, unknown> = { URL, setTimeout, clearTimeout, AbortController, ...globals };
    runInNewContext(source, sandbox);
    return sandbox.DimaMediaSources as Helper;
}

const sourcesBody = (sources: unknown[], alpha = false) => ({ error: false, status: 200, data: { alpha, sources } });
const S = {
    vp9: { kind: 'vp9', url: 'https://s3.invalid/c/opt/a-vp9.webm', mimeType: 'video/webm' },
    hevc: { kind: 'hevc', url: 'https://s3.invalid/c/opt/b-hevc.mp4', mimeType: 'video/mp4' },
    h264: { kind: 'h264', url: 'https://s3.invalid/c/opt/c-h264.mp4', mimeType: 'video/mp4' },
    original: { kind: 'original', url: 'https://s3.invalid/c/clip.mov', mimeType: 'video/quicktime' }
};

test('parseMediaUrl: only exact <api origin>/media/<24 hex>; query kept, fragment set aside', () => {
    const helper = load();
    assert.deepEqual(plain(helper.parseMediaUrl(`${MEDIA}?k=abc_-12&x=1#t=2.5`)),
        { sourcesUrl: `https://api.domdimabot.com/media/${ID}/sources?k=abc_-12&x=1`, fragment: '#t=2.5' });
    assert.deepEqual(plain(helper.parseMediaUrl(`https://API.domdimabot.com:443/media/${ID.toUpperCase()}`)),
        { sourcesUrl: `https://api.domdimabot.com/media/${ID.toUpperCase()}/sources`, fragment: '' });
    for (const url of [
        `http://api.domdimabot.com/media/${ID}`, `https://api.domdimabot.com.evil.invalid/media/${ID}`, `https://evil.invalid/media/${ID}`,
        `https://user:pass@api.domdimabot.com/media/${ID}`, `https://api.domdimabot.com/media/${ID}/`, `https://api.domdimabot.com/media/${ID}/sources`,
        `https://api.domdimabot.com/media/${ID.slice(1)}`, `https://api.domdimabot.com/media/${ID}0`, `https://api.domdimabot.com/x/media/${ID}`,
        `/media/${ID}`, 'https://s3.invalid/c/clip.mov', 'not a url', '', null, 42
    ]) {
        assert.equal(helper.parseMediaUrl(url), null, String(url));
    }
});

test('parseMediaUrl: the origin the script was served from also counts as the API (local and test servers)', () => {
    const helper = load({ document: { currentScript: { src: 'http://127.0.0.1:4000/overlays/media-sources.js' } } });
    assert.equal(plain(helper.parseMediaUrl(`http://127.0.0.1:4000/media/${ID}?k=z`))?.sourcesUrl, `http://127.0.0.1:4000/media/${ID}/sources?k=z`);
    assert.notEqual(helper.parseMediaUrl(`${MEDIA}`), null);
    assert.equal(helper.parseMediaUrl(`http://127.0.0.1:4001/media/${ID}`), null);
});

test('pickCandidates: VP9/HEVC only when hardware-decoded, alpha keeps VP9, original last, each URL once', () => {
    const helper = load();
    const all = sourcesBody([S.vp9, S.hevc, S.h264, S.original]);
    assert.deepEqual(plain(helper.pickCandidates(all, { vp9: false, hevc: false }, MEDIA)), [S.h264.url, S.original.url]);
    assert.deepEqual(plain(helper.pickCandidates(all, { vp9: true, hevc: false }, MEDIA)), [S.vp9.url, S.h264.url, S.original.url]);
    assert.deepEqual(plain(helper.pickCandidates(all, { vp9: true, hevc: true }, MEDIA)), [S.vp9.url, S.hevc.url, S.h264.url, S.original.url]);
    assert.deepEqual(plain(helper.pickCandidates(all, null, MEDIA)), [S.h264.url, S.original.url], 'unknown capabilities = no hardware codecs');
    const alpha = sourcesBody([S.vp9, { ...S.original, url: 'https://s3.invalid/c/alpha.webm' }], true);
    assert.deepEqual(plain(helper.pickCandidates(alpha, { vp9: false, hevc: false }, MEDIA)), [S.vp9.url, 'https://s3.invalid/c/alpha.webm']);
});

test('pickCandidates: junk entries dropped, duplicates once, fragment carried, plain link when the original is missing', () => {
    const helper = load();
    const messy = sourcesBody([
        { kind: 'h264', url: 'javascript:alert(1)' }, { kind: 'mystery', url: 'https://s3.invalid/x' }, { kind: 'h264', url: 42 }, null,
        S.h264, { ...S.h264 }, { kind: 'original', url: S.h264.url }, S.original
    ]);
    assert.deepEqual(plain(helper.pickCandidates(messy, { vp9: false, hevc: false }, MEDIA, '#t=3')), [`${S.h264.url}#t=3`, `${S.original.url}#t=3`]);
    assert.deepEqual(plain(helper.pickCandidates(sourcesBody([S.h264]), { vp9: false, hevc: false }, MEDIA)), [S.h264.url, MEDIA]);
    assert.deepEqual(plain(helper.pickCandidates(sourcesBody([]), { vp9: false, hevc: false }, MEDIA)), [MEDIA]);
    assert.deepEqual(plain(helper.pickCandidates({ nope: true }, { vp9: true, hevc: true }, MEDIA)), [MEDIA]);
});

test('resolveCandidates: audio and other links are never looked up; /sources failures fall back to the plain link', async () => {
    const fetched: string[] = [];
    let respond: (url: string) => Promise<unknown> = async () => ({ ok: true, json: async () => sourcesBody([S.h264, S.original]) });
    const helper = load({ fetch: (url: string) => { fetched.push(url); return respond(url); } });
    assert.deepEqual(plain(await helper.resolveCandidates(`${MEDIA}?k=1`, 'audio/mpeg')), [`${MEDIA}?k=1`]);
    assert.deepEqual(plain(await helper.resolveCandidates('https://s3.invalid/c/clip.mov', 'video/mp4')), ['https://s3.invalid/c/clip.mov']);
    assert.equal(fetched.length, 0);

    assert.deepEqual(plain(await helper.resolveCandidates(`${MEDIA}?k=1`, 'video/mp4')), [S.h264.url, S.original.url]);
    assert.deepEqual(fetched, [`https://api.domdimabot.com/media/${ID}/sources?k=1`]);

    for (const failure of [
        async () => ({ ok: false, json: async () => ({}) }),
        async () => { throw new Error('offline'); },
        async () => ({ ok: true, json: async () => { throw new SyntaxError('bad json'); } }),
        async () => ({ ok: true, json: async () => ({ data: { sources: 'nope' } }) })
    ]) {
        respond = failure;
        assert.deepEqual(plain(await helper.resolveCandidates(`${MEDIA}?k=1`, 'video/mp4')), [`${MEDIA}?k=1`]);
    }
});

test('resolveCandidates: a /sources request slower than 1.5 s is abandoned for the plain link', async () => {
    let aborted = false;
    const helper = load({ fetch: (_url: string, init: { signal: AbortSignal }) => new Promise(() => { init.signal.addEventListener('abort', () => { aborted = true; }); }) });
    const started = Date.now();
    assert.deepEqual(plain(await helper.resolveCandidates(MEDIA, 'video/mp4')), [MEDIA]);
    const elapsed = Date.now() - started;
    assert(elapsed >= 1400 && elapsed < 3000, `took ${elapsed} ms`);
    assert.equal(aborted, true);
});

test('capabilities: checked once per page; supported && powerEfficient; slow or missing = none', async () => {
    const calls: string[] = [];
    let helper = load({ navigator: { mediaCapabilities: { decodingInfo: async (config: { video: { contentType: string } }) => {
        calls.push(config.video.contentType);
        return config.video.contentType.startsWith('video/webm') ? { supported: true, powerEfficient: true } : { supported: true, powerEfficient: false };
    } } } });
    assert.deepEqual(plain(await helper.capabilities()), { vp9: true, hevc: false });
    await helper.capabilities();
    assert.deepEqual(calls, ['video/webm; codecs="vp09.00.40.08"', 'video/mp4; codecs="hvc1.1.6.L120.90"']);

    helper = load({ navigator: { mediaCapabilities: { decodingInfo: () => new Promise(() => {}) } } });
    const started = Date.now();
    assert.deepEqual(plain(await helper.capabilities()), { vp9: false, hevc: false });
    assert(Date.now() - started < 1000);

    helper = load({ navigator: { mediaCapabilities: { decodingInfo: async () => { throw new TypeError('unsupported config'); } } } });
    assert.deepEqual(plain(await helper.capabilities()), { vp9: false, hevc: false });
    assert.deepEqual(plain(await load({ navigator: {} }).capabilities()), { vp9: false, hevc: false });
});

class FakeMedia extends EventTarget {
    srcs: string[] = [];
    set src(value: string) { this.srcs.push(value); }
    get src(): string { return this.srcs.at(-1) ?? ''; }
}
const tick = () => new Promise((resolve) => setTimeout(resolve, 0));

function stepDownHelper() {
    return load({
        navigator: { mediaCapabilities: { decodingInfo: async () => ({ supported: true, powerEfficient: true }) } },
        fetch: async () => ({ ok: true, json: async () => sourcesBody([S.vp9, S.hevc, S.h264, S.original]) })
    });
}

test('play: errors step down one candidate at a time; failure is reported once, after the last candidate', async () => {
    const helper = stepDownHelper();
    const media = new FakeMedia();
    let failed = 0, started = 0;
    helper.play(media, MEDIA, { mediaType: 'video/mp4', onFailed: () => { failed += 1; }, onStarted: () => { started += 1; } });
    await tick(); await tick();
    assert.deepEqual(media.srcs, [S.vp9.url]);
    for (let step = 0; step < 3; step += 1) {
        media.dispatchEvent(new Event('error'));
        assert.equal(failed, 0, 'intermediate errors are swallowed');
    }
    assert.deepEqual(media.srcs, [S.vp9.url, S.hevc.url, S.h264.url, S.original.url], 'each URL once, in order');
    media.dispatchEvent(new Event('error'));
    media.dispatchEvent(new Event('error'));
    assert.deepEqual([failed, started], [1, 0]);
    assert.equal(media.srcs.length, 4);
});

test('play: a candidate that loaded is never restarted; images report start on load (the 5 s timer starts there)', async () => {
    const helper = stepDownHelper();
    const video = new FakeMedia();
    const startedWith: string[] = [];
    let failed = 0;
    helper.play(video, MEDIA, { mediaType: 'video/mp4', onFailed: () => { failed += 1; }, onStarted: (url: string) => startedWith.push(url) });
    await tick(); await tick();
    video.dispatchEvent(new Event('error'));
    video.dispatchEvent(new Event('loadeddata'));
    video.dispatchEvent(new Event('loadeddata'));
    assert.deepEqual(startedWith, [S.hevc.url]);
    video.dispatchEvent(new Event('error'));
    assert.equal(failed, 1, 'an error after playback started is final');
    assert.equal(video.srcs.length, 2);

    const image = new FakeMedia();
    const imageStarts: string[] = [];
    const imageHelper = load({ fetch: async () => ({ ok: true, json: async () => sourcesBody([
        { kind: 'webp', url: 'https://s3.invalid/c/opt/g.webp', mimeType: 'image/webp' }, { kind: 'original', url: 'https://s3.invalid/c/g.gif', mimeType: 'image/gif' }]) }) });
    imageHelper.play(image, MEDIA, { mediaType: 'image/gif', onStarted: (url: string) => imageStarts.push(url), onFailed: () => {} });
    await tick(); await tick();
    image.dispatchEvent(new Event('loadeddata'));
    assert.deepEqual(imageStarts, [], 'images start on load, not loadeddata');
    image.dispatchEvent(new Event('error'));
    image.dispatchEvent(new Event('load'));
    assert.deepEqual(imageStarts, ['https://s3.invalid/c/g.gif']);
});

test('play: audio plays the plain link; cancel stops every later callback', async () => {
    const fetched: string[] = [];
    const helper = load({ fetch: async (url: string) => { fetched.push(url); return { ok: true, json: async () => sourcesBody([S.original]) }; } });
    const audio = new FakeMedia();
    let failed = 0;
    helper.play(audio, `${MEDIA}?k=1`, { mediaType: 'audio/mpeg', onFailed: () => { failed += 1; } });
    await tick();
    assert.deepEqual([audio.srcs, fetched], [[`${MEDIA}?k=1`], []]);
    audio.dispatchEvent(new Event('error'));
    assert.equal(failed, 1);

    const video = new FakeMedia();
    const controller = helper.play(video, MEDIA, { mediaType: 'video/mp4', onFailed: () => { failed += 1; } });
    controller.cancel();
    await tick(); await tick();
    video.dispatchEvent(new Event('error'));
    assert.deepEqual([video.srcs, failed], [[], 1]);
});
