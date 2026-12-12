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
    // The page asks each format once at load (VP9, HEVC, H.264 for the reports); copy choice reuses those answers.
    assert.deepEqual([...calls].sort(), ['video/mp4; codecs="avc1.640028"', 'video/mp4; codecs="hvc1.1.6.L120.90"', 'video/webm; codecs="vp09.00.40.08"']);

    helper = load({ navigator: { mediaCapabilities: { decodingInfo: () => new Promise(() => {}) } } });
    const started = Date.now();
    assert.deepEqual(plain(await helper.capabilities()), { vp9: false, hevc: false });
    assert(Date.now() - started < 1000);

    helper = load({ navigator: { mediaCapabilities: { decodingInfo: async () => { throw new TypeError('unsupported config'); } } } });
    assert.deepEqual(plain(await helper.capabilities()), { vp9: false, hevc: false });
    assert.deepEqual(plain(await load({ navigator: {} }).capabilities()), { vp9: false, hevc: false });
});

/** A <video>/<audio> stand-in: `srcs` lists every src set, `ops` every src/stop step in order. */
class FakeMedia extends EventTarget {
    srcs: string[] = [];
    ops: string[] = [];
    autoplay = true;
    current = '';
    set src(value: string) { this.srcs.push(value); this.current = value; this.ops.push(`src ${value}`); }
    get src(): string { return this.current; }
    pause() { this.ops.push('pause'); }
    load() { this.ops.push('load'); }
    removeAttribute(name: string) {
        this.ops.push(`remove ${name}`);
        if (name === 'src') this.current = '';
        if (name === 'autoplay') this.autoplay = false;
    }
}
/** An <img> stand-in: no pause()/load(). */
class FakeImage extends EventTarget {
    ops: string[] = [];
    current = '';
    set src(value: string) { this.current = value; this.ops.push(`src ${value}`); }
    get src(): string { return this.current; }
    removeAttribute(name: string) { this.ops.push(`remove ${name}`); if (name === 'src') this.current = ''; }
}
/** The steps that stop an element for good, and the ones between candidates (autoplay kept for the next one). */
const STOP = ['pause', 'remove autoplay', 'remove src', 'load'];
const STEP = ['pause', 'remove src', 'load'];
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

test('play: a candidate that started playing is never restarted; video starts on playing (not loadeddata), images on load', async () => {
    const helper = stepDownHelper();
    const video = new FakeMedia();
    const startedWith: string[] = [];
    let failed = 0;
    helper.play(video, MEDIA, { mediaType: 'video/mp4', onFailed: () => { failed += 1; }, onStarted: (url: string) => startedWith.push(url) });
    await tick(); await tick();
    video.dispatchEvent(new Event('error'));
    video.dispatchEvent(new Event('loadeddata'));
    assert.deepEqual(startedWith, [], 'decoded data alone is not a start');
    video.dispatchEvent(new Event('playing'));
    video.dispatchEvent(new Event('playing'));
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
    image.dispatchEvent(new Event('playing'));
    assert.deepEqual(imageStarts, [], 'images start on load only');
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

/**
 * Deterministic timers and monotonic clock for the helper's sandbox (the test's own awaits use the real ones).
 * `advance` runs due timers; `jump` moves the clock without running any (a slow lookup or a throttled page).
 */
function fakeClock() {
    let now = 0, nextID = 1;
    const timers = new Map<number, { at: number; ms: number; fn: () => void; budget: boolean }>();
    return {
        now: () => now,
        setTimeout: (fn: () => void, ms = 0) => {
            const id = nextID++;
            // The 300 ms capability budget and the 1.5 s /sources timeout are not start deadlines.
            timers.set(id, { at: now + ms, ms, fn, budget: ms !== 300 && ms !== 1500 });
            return id;
        },
        clearTimeout: (id: number) => { timers.delete(id); },
        advance(ms: number) {
            const end = now + ms;
            for (;;) {
                let due: [number, { at: number; fn: () => void }] | undefined;
                for (const entry of timers) if (entry[1].at <= end && (!due || entry[1].at < due[1].at)) due = entry;
                if (!due) break;
                timers.delete(due[0]);
                now = due[1].at;
                due[1].fn();
            }
            now = end;
        },
        jump(ms: number) { now += ms; },
        /** Pending start deadlines: [delay, due at]. */
        deadlines: () => [...timers.values()].filter((timer) => timer.budget).map((timer) => [timer.ms, timer.at])
    };
}

function timedHelper(sources: unknown[], hardware = true, sourcesOk = true) {
    const clock = fakeClock();
    const inits: Array<Record<string, unknown>> = [];
    const helper = load({
        setTimeout: clock.setTimeout,
        clearTimeout: clock.clearTimeout,
        performance: { now: clock.now },
        navigator: { mediaCapabilities: { decodingInfo: async () => ({ supported: hardware, powerEfficient: hardware }) } },
        fetch: async (_url: string, init: Record<string, unknown>) => { inits.push(init); return { ok: sourcesOk, json: async () => sourcesBody(sources) }; }
    });
    return { helper, clock, inits };
}

/** Starts a timed playback and records what happens. */
async function timedPlay(sources: unknown[], options: { hardware?: boolean; mediaType?: string; url?: string; sourcesOk?: boolean;
    beforeLookup?: (clock: ReturnType<typeof fakeClock>) => void } = {}) {
    const { helper, clock } = timedHelper(sources, options.hardware ?? true, options.sourcesOk ?? true);
    const media = new FakeMedia();
    const log = { started: [] as string[], failedAt: [] as number[], loads: [] as Array<[number, string]> };
    const original = Object.getOwnPropertyDescriptor(FakeMedia.prototype, 'src')!;
    Object.defineProperty(media, 'src', {
        set(value: string) { log.loads.push([clock.now(), value]); original.set!.call(media, value); },
        get() { return original.get!.call(media); }
    });
    const controller = helper.play(media, options.url ?? MEDIA, { mediaType: options.mediaType ?? 'video/mp4',
        onFailed: () => { log.failedAt.push(clock.now()); media.ops.push('failed'); }, onStarted: (url: string) => log.started.push(url) });
    options.beforeLookup?.(clock);
    await tick(); await tick();
    return { helper, clock, media, log, controller };
}

test('play: the start budget constants match src/media_optimize/player_budget.ts', async () => {
    const shared = await import('../../media_optimize/player_budget.js');
    const helper = load();
    const exported = helper as unknown as Record<string, unknown>;
    assert.deepEqual(
        { START_BUDGET_MS: exported.START_BUDGET_MS, ORIGINAL_RESERVE_MS: exported.ORIGINAL_RESERVE_MS, STALL_MS: exported.STALL_MS, MIN_CANDIDATE_MS: exported.MIN_CANDIDATE_MS },
        { START_BUDGET_MS: 8000, ORIGINAL_RESERVE_MS: 2500, STALL_MS: 3500, MIN_CANDIDATE_MS: 750 });
    assert.deepEqual(
        { START_BUDGET_MS: shared.START_BUDGET_MS, ORIGINAL_RESERVE_MS: shared.ORIGINAL_RESERVE_MS, STALL_MS: shared.STALL_MS, MIN_CANDIDATE_MS: shared.MIN_CANDIDATE_MS },
        { START_BUDGET_MS: 8000, ORIGINAL_RESERVE_MS: 2500, STALL_MS: 3500, MIN_CANDIDATE_MS: 750 });
});

test('play: the /sources lookup sends no referrer and no credentials', async () => {
    const { helper, inits } = timedHelper([S.original]);
    helper.play(new FakeMedia(), MEDIA, { mediaType: 'video/mp4' });
    await tick(); await tick();
    assert.equal(inits.length, 1);
    assert.deepEqual({ cache: inits[0].cache, credentials: inits[0].credentials, referrerPolicy: inits[0].referrerPolicy },
        { cache: 'no-store', credentials: 'omit', referrerPolicy: 'no-referrer' });
});

test('play: two silent stalls still reach the original, which gets the rest of the budget', async () => {
    const { clock, media, log } = await timedPlay([S.hevc, S.h264, S.original]);
    // Two candidates before the original share 5500 ms: min(3500, 5500 / 2) each.
    assert.deepEqual(log.loads, [[0, S.hevc.url]]);
    assert.deepEqual(clock.deadlines(), [[2750, 2750]]);
    clock.advance(2750);
    assert.deepEqual(log.loads.at(-1), [2750, S.h264.url]);
    clock.advance(2750);
    assert.deepEqual(log.loads.at(-1), [5500, S.original.url]);
    assert.deepEqual(clock.deadlines(), [[2500, 8000]], 'max(2500, 8000 - elapsed)');
    clock.advance(1500);
    media.dispatchEvent(new Event('playing'));
    assert.deepEqual([log.started, log.failedAt, clock.deadlines()], [[S.original.url], [], []]);
});

test('play: progress events never extend a candidate deadline; only the original missing its deadline fails', async () => {
    const { clock, media, log } = await timedPlay([S.h264, S.original], { hardware: false });
    assert.deepEqual(clock.deadlines(), [[3500, 3500]], 'min(3500, 5500 / 1)');
    for (const at of [1000, 1000, 1000]) {
        clock.advance(at);
        for (const type of ['loadstart', 'progress', 'loadedmetadata', 'loadeddata', 'canplay']) media.dispatchEvent(new Event(type));
    }
    clock.advance(500);
    assert.deepEqual(log.loads.map(([at, url]) => [at, url]), [[0, S.h264.url], [3500, S.original.url]]);
    assert.deepEqual(clock.deadlines(), [[4500, 8000]]);
    media.dispatchEvent(new Event('progress'));
    clock.advance(4499);
    assert.deepEqual(log.failedAt, []);
    clock.advance(1);
    assert.deepEqual([log.failedAt, log.started], [[8000], []]);
    media.dispatchEvent(new Event('error'));
    media.dispatchEvent(new Event('playing'));
    clock.advance(20_000);
    assert.deepEqual([log.failedAt, log.started, log.loads.length], [[8000], [], 2]);
});

test('play: a short remaining budget skips the remaining copies unloaded and goes straight to the original', async () => {
    // The lookup took 5 s (slow network / throttled page): 500 ms left before the reserve, under 750 ms for any copy.
    const { clock, media, log } = await timedPlay([S.vp9, S.hevc, S.h264, S.original], { beforeLookup: (fake) => fake.jump(5000) });
    assert.deepEqual(log.loads, [[5000, S.original.url]]);
    assert.deepEqual(clock.deadlines(), [[3000, 8000]]);
    media.dispatchEvent(new Event('playing'));
    assert.deepEqual(log.started, [S.original.url]);
});

test('startDeadline: the same formula as dimasite (copies share 5500 ms minus elapsed, never below 0; the original max(2500, rest))', () => {
    const { startDeadline } = load() as unknown as { startDeadline: (index: number, count: number, elapsed: number) => number };
    assert.deepEqual([startDeadline(0, 3, 0), startDeadline(1, 3, 2750), startDeadline(2, 3, 5500)], [2750, 2750, 2500]);
    assert.deepEqual([startDeadline(0, 2, 0), startDeadline(0, 1, 0)], [3500, 8000]);
    assert.deepEqual([startDeadline(0, 3, 4900), startDeadline(1, 3, 4900), startDeadline(2, 3, 4900)], [300, 600, 3100]);
    assert.deepEqual([startDeadline(0, 3, 6000), startDeadline(2, 3, 9000)], [0, 2500]);
});

test('play: a skipped copy hands its share on; each skip recomputes at the same elapsed time with one copy fewer', async () => {
    // 4.9 s with [vp9, h264, original]: VP9 would get 300 ms, H.264 600 ms; both skipped, the original gets 3.1 s.
    const late = await timedPlay([S.vp9, S.h264, S.original], { beforeLookup: (fake) => fake.jump(4900) });
    assert.deepEqual(late.log.loads, [[4900, S.original.url]]);
    assert.deepEqual(late.clock.deadlines(), [[3100, 8000]]);

    // 3.7 s with [vp9, hevc, h264, original]: VP9 would get 600 ms (skipped); HEVC then gets 1800 / 2 = 900 ms.
    const { clock, log } = await timedPlay([S.vp9, S.hevc, S.h264, S.original], { beforeLookup: (fake) => fake.jump(3700) });
    assert.deepEqual(log.loads, [[3700, S.hevc.url]]);
    assert.deepEqual(clock.deadlines(), [[900, 4600]]);
    clock.advance(900);
    assert.deepEqual(log.loads.at(-1), [4600, S.h264.url], 'H.264: min(3500, 900 / 1) = 900 ms');
    assert.deepEqual(clock.deadlines(), [[900, 5500]]);
    clock.advance(900);
    assert.deepEqual(log.loads.at(-1), [5500, S.original.url]);
    assert.deepEqual(clock.deadlines(), [[2500, 8000]]);
});

test('play: an error moves on at once; each copy gets one deadline from its share of the remaining budget', async () => {
    const { clock, media, log } = await timedPlay([S.vp9, S.hevc, S.h264, S.original]);
    assert.deepEqual(clock.deadlines(), [[5500 / 3, 5500 / 3]]);
    clock.advance(1000);
    media.dispatchEvent(new Event('error'));
    assert.deepEqual(log.loads.at(-1), [1000, S.hevc.url]);
    assert.deepEqual(clock.deadlines(), [[2250, 3250]], 'min(3500, (5500 - 1000) / 2)');
    // Late in the window the last copy still gets a clamped deadline (stall watching stays on).
    clock.jump(2000);
    media.dispatchEvent(new Event('error'));
    assert.deepEqual(log.loads.at(-1), [3000, S.h264.url]);
    assert.deepEqual(clock.deadlines(), [[2500, 5500]]);
    clock.jump(1500);
    media.dispatchEvent(new Event('error'));
    assert.deepEqual(log.loads.at(-1), [4500, S.original.url]);
    assert.deepEqual(clock.deadlines(), [[3500, 8000]]);
    media.dispatchEvent(new Event('playing'));
    assert.deepEqual(log.started, [S.original.url]);
});

test('play: images use the same deadlines and start on load', async () => {
    const webp = { kind: 'webp', url: 'https://s3.invalid/c/opt/g.webp', mimeType: 'image/webp' };
    const gif = { kind: 'original', url: 'https://s3.invalid/c/g.gif', mimeType: 'image/gif' };
    const { clock, media, log } = await timedPlay([webp, gif], { mediaType: 'image/gif' });
    clock.advance(3500);
    assert.deepEqual(log.loads, [[0, webp.url], [3500, gif.url]]);
    media.dispatchEvent(new Event('load'));
    assert.deepEqual([log.started, clock.deadlines()], [[gif.url], []]);
});

test('play: only a playback that asked /sources has a start budget; other links and audio have no deadline', async () => {
    for (const [url, mediaType] of [['https://s3.invalid/c/clip.mov', 'video/mp4'], ['https://clips-media.invalid/x.mp4', 'video/mp4'],
        [`${MEDIA}?k=1`, 'audio/mpeg'], ['https://api.domdimabot.com/speech/audio/42/abc', 'audio/mpeg'], ['https://s3.invalid/c/g.gif', 'image/gif']]) {
        const { clock, media, log } = await timedPlay([S.h264, S.original], { url, mediaType, hardware: false });
        assert.deepEqual([log.loads.map(([, loaded]) => loaded), clock.deadlines()], [[url], []], `${url} plays as given, no deadline`);
        clock.advance(60_000);
        assert.deepEqual(log.failedAt, [], 'a slow start never fails');
        media.dispatchEvent(new Event('error'));
        assert.deepEqual(log.failedAt, [60_000], 'its error still fails');
        assert.deepEqual(media.ops.slice(-5), [...STOP, 'failed'], 'and stops the element first');
    }
});

test('play: a /media link whose lookup failed stays under the budget (the plain link is the original)', async () => {
    const { clock, log } = await timedPlay([S.h264, S.original], { sourcesOk: false });
    assert.deepEqual([log.loads, clock.deadlines()], [[[0, MEDIA]], [[8000, 8000]]]);
    clock.advance(8000);
    assert.deepEqual(log.failedAt, [8000]);
});

test('usesSources (player) and goesThroughSources (DimaFX queue) agree on every link and type', async () => {
    const { goesThroughSources } = await import('../../media_optimize/player_budget.js');
    const { usesSources } = load() as unknown as { usesSources: (url: unknown, mediaType: unknown) => boolean };
    const cases: Array<[unknown, unknown, boolean]> = [
        [MEDIA, 'video/mp4', true], [`${MEDIA}?k=abc#t=1`, 'image/gif', true], [`https://API.domdimabot.com:443/media/${ID.toUpperCase()}`, 'video/webm', true],
        [MEDIA, undefined, true], [MEDIA, 'audio/mpeg', false], [MEDIA, 'AUDIO/ogg', false],
        [`http://api.domdimabot.com/media/${ID}`, 'video/mp4', false], [`https://evil.invalid/media/${ID}`, 'video/mp4', false],
        [`https://user:pass@api.domdimabot.com/media/${ID}`, 'video/mp4', false], [`${MEDIA}/sources`, 'video/mp4', false],
        [`https://api.domdimabot.com/media/${ID.slice(1)}`, 'video/mp4', false], ['https://api.domdimabot.com/speech/audio/42/abc', 'audio/mpeg', false],
        ['https://s3.invalid/c/clip.mov', 'video/quicktime', false], [`/media/${ID}`, 'video/mp4', false], ['', 'video/mp4', false], [null, 'video/mp4', false]
    ];
    for (const [url, mediaType, expected] of cases) {
        assert.equal(usesSources(url, mediaType), expected, `player: ${String(url)} ${String(mediaType)}`);
        assert.equal(goesThroughSources(url, mediaType), expected, `queue: ${String(url)} ${String(mediaType)}`);
    }
});

test('play: every give-up stops the element first; the original missing its deadline is stopped for good before onFailed', async () => {
    const { clock, media, log } = await timedPlay([S.h264, S.original], { hardware: false });
    clock.advance(3500);
    assert.deepEqual(media.ops, [`src ${S.h264.url}`, ...STEP, `src ${S.original.url}`], 'stopped, then the next candidate (autoplay kept)');
    assert.equal(media.autoplay, true);
    clock.advance(4500);
    assert.deepEqual(media.ops.slice(-5), [...STOP, 'failed'], 'pause, no autoplay, src removed, load(), then onFailed');
    assert.deepEqual([media.autoplay, media.src], [false, '']);
    // The slow original finishing late: nothing starts, nothing is loaded again.
    media.dispatchEvent(new Event('playing'));
    media.dispatchEvent(new Event('error'));
    assert.deepEqual([log.started, log.failedAt, media.srcs.length], [[], [8000], 2]);
});

test('play: an error step-down also stops the old candidate before the next one loads', async () => {
    const { media } = await timedPlay([S.h264, S.original], { hardware: false });
    media.dispatchEvent(new Event('error'));
    assert.deepEqual(media.ops, [`src ${S.h264.url}`, ...STEP, `src ${S.original.url}`]);
});

test('play: cancel stops the element for good (also a started one), once', async () => {
    const { media, controller } = await timedPlay([S.original], { hardware: false });
    media.dispatchEvent(new Event('playing'));
    controller.cancel();
    controller.cancel();
    assert.deepEqual(media.ops, [`src ${S.original.url}`, ...STOP]);
    assert.equal(media.autoplay, false);
});

test('play: a picture that misses its deadline only loses its src (no pause/load on <img>)', async () => {
    const { helper, clock } = timedHelper([{ kind: 'original', url: 'https://s3.invalid/c/g.gif', mimeType: 'image/gif' }]);
    const image = new FakeImage();
    const events: string[] = [];
    helper.play(image as unknown as EventTarget & { src: string }, MEDIA, { mediaType: 'image/gif', onFailed: () => events.push(...image.ops, 'failed') });
    await tick(); await tick();
    clock.advance(8000);
    assert.deepEqual(events, ['src https://s3.invalid/c/g.gif', 'remove src', 'failed']);
});

test('play: cancel clears the deadline', async () => {
    const { clock, media, log, controller } = await timedPlay([S.h264, S.original], { hardware: false });
    assert.equal(clock.deadlines().length, 1);
    controller.cancel();
    assert.deepEqual(clock.deadlines(), []);
    clock.advance(20_000);
    assert.deepEqual([log.failedAt, media.srcs.length], [[], 1]);
    assert.deepEqual(media.ops.slice(-4), STOP, 'and stops the element');
});

// Copy reports (MEDIA_OPTIMIZE.md → Copy reports): the start callback knows which copy played.
type Copy = { assetId: string | null; kind: string | null };
interface ReportingHelper {
    pickSources(payload: unknown, caps: { vp9: boolean; hevc: boolean } | null, plainUrl: string, fragment?: string): Array<{ url: string; kind: string | null }>;
    assetIdOf(url: unknown): string | null;
    play(element: EventTarget & { src: string }, url: string, options: Record<string, unknown>): { cancel(): void };
}
const reporting = (globals: Record<string, unknown> = {}) => load(globals) as unknown as ReportingHelper;

test('pickSources: same order and filtering as pickCandidates, with the kind of each; the closing plain link has none', () => {
    const helper = reporting();
    const all = sourcesBody([S.vp9, S.hevc, S.h264, S.original]);
    for (const caps of [{ vp9: false, hevc: false }, { vp9: true, hevc: true }, null]) {
        assert.deepEqual(plain(helper.pickSources(all, caps, MEDIA)).map(item => item.url), plain((helper as unknown as Helper).pickCandidates(all, caps, MEDIA)));
    }
    assert.deepEqual(plain(helper.pickSources(all, { vp9: true, hevc: false }, MEDIA)), [
        { url: S.vp9.url, kind: 'vp9' }, { url: S.h264.url, kind: 'h264' }, { url: S.original.url, kind: 'original' }]);
    assert.deepEqual(plain(helper.pickSources(sourcesBody([S.h264]), null, MEDIA)), [{ url: S.h264.url, kind: 'h264' }, { url: MEDIA, kind: null }]);
    assert.deepEqual(plain(helper.pickSources({ nope: true }, null, MEDIA)), [{ url: MEDIA, kind: null }]);
});

test('assetIdOf: the lower-case id of an exact API /media link only', () => {
    const helper = reporting();
    assert.equal(helper.assetIdOf(`${MEDIA}?k=1#t=2`), ID);
    assert.equal(helper.assetIdOf(`https://api.domdimabot.com/media/${ID.toUpperCase()}`), ID);
    for (const url of ['https://s3.invalid/c/clip.mov', `https://evil.invalid/media/${ID}`, `${MEDIA}/sources`, '', null]) assert.equal(helper.assetIdOf(url), null);
});

test('play: onStarted gets the copy that started (VP9 first try, H.264 after a step-down, the original)', async () => {
    const helper = stepDownHelper() as unknown as ReportingHelper;
    const starts: Copy[] = [];
    const video = new FakeMedia();
    helper.play(video, `${MEDIA}?k=sig`, { mediaType: 'video/mp4', onFailed: () => {}, onStarted: (_url: string, copy: Copy) => starts.push(copy) });
    await tick(); await tick();
    video.dispatchEvent(new Event('playing'));
    assert.deepEqual(plain(starts), [{ assetId: ID, kind: 'vp9' }]);

    const stepped = new FakeMedia();
    const steppedStarts: Array<[string, Copy]> = [];
    helper.play(stepped, MEDIA, { mediaType: 'video/mp4', onFailed: () => {}, onStarted: (url: string, copy: Copy) => steppedStarts.push([url, copy]) });
    await tick(); await tick();
    stepped.dispatchEvent(new Event('error'));
    stepped.dispatchEvent(new Event('error'));
    stepped.dispatchEvent(new Event('playing'));
    stepped.dispatchEvent(new Event('playing'));
    assert.deepEqual(plain(steppedStarts), [[S.h264.url, { assetId: ID, kind: 'h264' }]], 'once, the copy that actually started');

    const last = new FakeMedia();
    const lastStarts: Copy[] = [];
    helper.play(last, MEDIA, { mediaType: 'video/mp4', onFailed: () => {}, onStarted: (_url: string, copy: Copy) => lastStarts.push(copy) });
    await tick(); await tick();
    for (let i = 0; i < 3; i += 1) last.dispatchEvent(new Event('error'));
    last.dispatchEvent(new Event('playing'));
    assert.deepEqual(plain(lastStarts), [{ assetId: ID, kind: 'original' }]);
});

test('play: no /sources answer or a non-media link starts with an unknown copy', async () => {
    const failing = reporting({ fetch: async () => ({ ok: false, json: async () => ({}) }) });
    const starts: Copy[] = [];
    const video = new FakeMedia();
    failing.play(video, MEDIA, { mediaType: 'video/mp4', onFailed: () => {}, onStarted: (_url: string, copy: Copy) => starts.push(copy) });
    await tick(); await tick();
    video.dispatchEvent(new Event('playing'));
    const other = new FakeMedia();
    failing.play(other, 'https://s3.invalid/c/clip.mov', { mediaType: 'video/mp4', onFailed: () => {}, onStarted: (_url: string, copy: Copy) => starts.push(copy) });
    await tick(); await tick();
    other.dispatchEvent(new Event('playing'));
    assert.deepEqual(plain(starts), [{ assetId: ID, kind: null }, { assetId: null, kind: null }]);

    const partial = reporting({ fetch: async () => ({ ok: true, json: async () => sourcesBody([S.h264]) }) });
    const closing = new FakeMedia();
    const closingStarts: Copy[] = [];
    partial.play(closing, MEDIA, { mediaType: 'video/mp4', onFailed: () => {}, onStarted: (_url: string, copy: Copy) => closingStarts.push(copy) });
    await tick(); await tick();
    closing.dispatchEvent(new Event('error'));
    closing.dispatchEvent(new Event('playing'));
    assert.deepEqual(plain(closingStarts), [{ assetId: ID, kind: null }], 'the plain link closing a list without the original is not named');
});

type Summary = Record<string, unknown>;
interface MeterHelper {
    createMeter(now: () => number): { ask(): void; ready(): void; stepDown(): void; started(kind: string | null): void; waiting(): void; playing(): void; hardware(value: unknown): void; finish(failed: boolean, quality: unknown): Summary | null };
    playbackQuality(element: unknown): { dropped: number; frames: number } | null;
    hardwareDecode(kind: string | null): Promise<boolean | null>;
    knownHardwareDecode(kind: string): boolean | null | undefined;
    flushReports(): void;
    copyReport(summary: unknown, ids?: unknown): Record<string, unknown> | null;
    play(element: EventTarget & { src: string }, url: string, options: Record<string, unknown>): { cancel(): void };
}
const meterHelper = (globals: Record<string, unknown> = {}) => load(globals) as unknown as MeterHelper;

test('createMeter: start time, step-downs, stalls (one per waiting run) with their time, frames, duration', () => {
    let now = 1000;
    const meter = meterHelper().createMeter(() => now);
    meter.stepDown();
    meter.waiting();
    now = 1400; meter.started('h264'); meter.started('original');
    meter.hardware(true);
    now = 2000; meter.waiting(); now = 2100; meter.waiting(); now = 2500; meter.playing();
    now = 3000; meter.waiting(); now = 3200; meter.playing(); meter.playing();
    now = 6400;
    assert.deepEqual(plain(meter.finish(false, { dropped: 30, frames: 150 })),
        { kind: 'h264', stepDowns: 1, failed: false, loadMs: 400, startMs: 400, stalls: 2, stallMs: 700, dropped: 30, frames: 150, hw: true, durationMs: 5000 });
    assert.equal(meter.finish(true, null), null, 'once');
});

test('createMeter: an open stall counts to the end, dropped ≤ frames, nothing started = no kind, start or duration', () => {
    let now = 0;
    const helper = meterHelper();
    const meter = helper.createMeter(() => now);
    now = 100; meter.started('vp9'); now = 500; meter.waiting(); now = 1500;
    assert.deepEqual(plain(meter.finish(false, { dropped: 900, frames: 100 })),
        { kind: 'vp9', stepDowns: 0, failed: false, loadMs: 100, startMs: 100, stalls: 1, stallMs: 1000, dropped: 100, frames: 100, hw: null, durationMs: 1400 });
    const never = helper.createMeter(() => now);
    never.hardware(false); never.stepDown(); now = 9000;
    assert.deepEqual(plain(never.finish(true, null)),
        { kind: null, stepDowns: 1, failed: true, loadMs: null, startMs: null, stalls: 0, stallMs: 0, dropped: null, frames: null, hw: null, durationMs: null });
});

test('createMeter: loadMs runs from the play() call to the first frame; startMs from the (later) play request', () => {
    let now = 0;
    const meter = meterHelper().createMeter(() => now);
    now = 700; meter.ready(); now = 900; meter.ready();
    now = 1000; meter.ask(); now = 1250; meter.started('h264');
    now = 3000;
    const summary = plain(meter.finish(false, null))!;
    assert.deepEqual([summary.loadMs, summary.startMs], [700, 250]);
});

test('playbackQuality: video frame counts only; hardwareDecode: video copies only, cached, null without the API or when slow', async () => {
    const helper = meterHelper();
    assert.deepEqual(plain(helper.playbackQuality({ getVideoPlaybackQuality: () => ({ droppedVideoFrames: 3, totalVideoFrames: 90 }) })), { dropped: 3, frames: 90 });
    assert.equal(helper.playbackQuality({ tagName: 'AUDIO', getVideoPlaybackQuality: () => ({ droppedVideoFrames: 0, totalVideoFrames: 0 }) }), null);
    assert.equal(helper.playbackQuality({ getVideoPlaybackQuality: () => { throw new Error('x'); } }), null);
    assert.equal(helper.playbackQuality({}), null);
    assert.equal(await helper.hardwareDecode('h264'), null, 'no navigator');

    const asked: string[] = [];
    const answers: Record<string, unknown> = {
        'video/mp4; codecs="avc1.640028"': { supported: true, powerEfficient: true },
        'video/webm; codecs="vp09.00.40.08"': { supported: true, powerEfficient: false }
    };
    const withApi = meterHelper({ navigator: { mediaCapabilities: { decodingInfo: async ({ video }: { video: { contentType: string } }) => {
        asked.push(video.contentType);
        if (video.contentType.includes('hvc1')) return new Promise(() => {});
        return answers[video.contentType];
    } } } });
    assert.equal(await withApi.hardwareDecode('h264'), true);
    assert.equal(await withApi.hardwareDecode('h264'), true);
    assert.equal(await withApi.hardwareDecode('vp9'), false, 'software decode');
    assert.equal(await withApi.hardwareDecode('hevc'), null, 'slower than 300 ms');
    assert.equal(await withApi.hardwareDecode('webp'), null);
    assert.equal(await withApi.hardwareDecode('original'), null);
    assert.equal(asked.filter(type => type.includes('avc1')).length, 1, 'checked once per kind');
});

test('play: onEnd once per showing — the copy that played, after a step-down, with frames read before the element stops', async () => {
    const helper = load({
        navigator: { mediaCapabilities: { decodingInfo: async () => ({ supported: true, powerEfficient: true }) } },
        fetch: async () => ({ ok: true, json: async () => sourcesBody([S.vp9, S.hevc, S.h264, S.original]) })
    }) as unknown as MeterHelper;
    const video = Object.assign(new FakeMedia(), { getVideoPlaybackQuality() { return { droppedVideoFrames: video.current ? 4 : 0, totalVideoFrames: video.current ? 200 : 0 }; } });
    const ends: Summary[] = [];
    let failed = 0;
    const controller = helper.play(video, `${MEDIA}?k=sig`, { mediaType: 'video/mp4', onEnd: (summary: Summary) => ends.push(summary), onFailed: () => { failed += 1; } });
    await tick(); await tick();
    video.dispatchEvent(new Event('error'));
    video.dispatchEvent(new Event('playing'));
    await tick(); await tick();
    video.dispatchEvent(new Event('waiting'));
    video.dispatchEvent(new Event('playing'));
    controller.cancel();
    controller.cancel();
    assert.equal(ends.length, 1);
    const [end] = plain(ends);
    assert.deepEqual({ ...end, loadMs: typeof end.loadMs, startMs: typeof end.startMs, stallMs: typeof end.stallMs, durationMs: typeof end.durationMs },
        { assetId: ID, kind: 'hevc', stepDowns: 1, failed: false, loadMs: 'number', startMs: 'number', stalls: 1, stallMs: 'number', dropped: 4, frames: 200, hw: true, durationMs: 'number' });
    assert.equal(failed, 0);
});

test('play: a final failure reports failed before onFailed; a showing removed before any start reports no kind', async () => {
    const helper = stepDownHelper() as unknown as MeterHelper;
    const order: string[] = [];
    const ends: Summary[] = [];
    const video = new FakeMedia();
    helper.play(video, MEDIA, { mediaType: 'video/mp4', onEnd: (summary: Summary) => { order.push('end'); ends.push(summary); }, onFailed: () => order.push('failed') });
    await tick(); await tick();
    for (let i = 0; i < 4; i += 1) video.dispatchEvent(new Event('error'));
    assert.deepEqual(order, ['end', 'failed']);
    assert.deepEqual(plain(ends[0]), { assetId: ID, kind: null, stepDowns: 3, failed: true, loadMs: null, startMs: null, stalls: 0, stallMs: 0, dropped: null, frames: null, hw: null, durationMs: null });

    const removed: Summary[] = [];
    const early = helper.play(new FakeMedia(), MEDIA, { mediaType: 'video/mp4', onEnd: (summary: Summary) => removed.push(summary) });
    early.cancel();
    assert.deepEqual(plain(removed).map(item => [item.kind, item.startMs, item.failed]), [[null, null, false]]);

    const playedThenFailed: Summary[] = [];
    const later = new FakeMedia();
    helper.play(later, MEDIA, { mediaType: 'video/mp4', onEnd: (summary: Summary) => playedThenFailed.push(summary), onFailed: () => {} });
    await tick(); await tick();
    later.dispatchEvent(new Event('playing'));
    later.dispatchEvent(new Event('error'));
    assert.deepEqual(plain(playedThenFailed).map(item => [item.kind, item.failed]), [['vp9', true]]);
});

test('play: loadMs is the first frame (`loadeddata`) after the play() call; a known hardware answer is set at the start, without waiting', async () => {
    const helper = load({
        navigator: { mediaCapabilities: { decodingInfo: async () => ({ supported: true, powerEfficient: false }) } },
        fetch: async () => ({ ok: true, json: async () => sourcesBody([S.h264, S.original]) })
    }) as unknown as MeterHelper;
    await tick(); await tick();
    assert.equal(helper.knownHardwareDecode('h264'), false, 'answered at page load');
    assert.equal(helper.knownHardwareDecode('webp'), undefined);
    const ends: Summary[] = [];
    const video = new FakeMedia();
    const controller = helper.play(video, MEDIA, { mediaType: 'video/mp4', onEnd: (summary: Summary) => ends.push(summary) });
    await tick(); await tick();
    video.dispatchEvent(new Event('loadeddata'));
    video.dispatchEvent(new Event('playing'));
    controller.cancel();
    const [end] = plain(ends);
    assert.equal(typeof end.loadMs, 'number');
    assert.equal(end.hw, false, 'set synchronously at the start');
});

test('play: the plain link (no /sources answer) reports an unnamed copy; non-media links give copyReport nothing', async () => {
    const helper = meterHelper({ fetch: async () => ({ ok: false, json: async () => ({}) }) });
    const ends: Summary[] = [];
    const video = new FakeMedia();
    const controller = helper.play(video, MEDIA, { mediaType: 'video/mp4', onEnd: (summary: Summary) => ends.push(summary) });
    await tick(); await tick();
    video.dispatchEvent(new Event('playing'));
    controller.cancel();
    const other = helper.play(new FakeMedia(), 'https://s3.invalid/c/clip.mov', { mediaType: 'video/mp4', onEnd: (summary: Summary) => ends.push(summary) });
    other.cancel();
    assert.deepEqual(plain(ends).map(item => [item.assetId, item.kind, typeof item.startMs]), [[ID, null, 'number'], [null, null, 'object']]);
    assert.notEqual(helper.copyReport(ends[0]), null);
    assert.equal(helper.copyReport(ends[1]), null);
});

test('play: flushReports sends running showings once (page unload); they do not report again at teardown', async () => {
    const helper = stepDownHelper() as unknown as MeterHelper;
    const ends: Summary[] = [];
    const video = new FakeMedia();
    const controller = helper.play(video, MEDIA, { mediaType: 'video/mp4', onEnd: (summary: Summary) => ends.push(summary) });
    await tick(); await tick();
    video.dispatchEvent(new Event('playing'));
    helper.flushReports();
    helper.flushReports();
    controller.cancel();
    assert.equal(ends.length, 1);
    assert.equal(ends[0].kind, 'vp9');
});

test('copyReport: the numbers, flags, kind and a play id; short trigger/event ids kept; junk dropped; never a URL', () => {
    const helper = meterHelper({ crypto: { randomUUID: () => 'play-1' } });
    const summary = { assetId: ID, kind: 'hevc', stepDowns: 1, failed: false, loadMs: 820.4, startMs: 412.6, stalls: 2, stallMs: 1300, dropped: 6, frames: 200, hw: false, durationMs: 9000 };
    assert.deepEqual(plain(helper.copyReport(summary, { triggerID: 'job_1' })),
        { assetId: ID, kind: 'hevc', playId: 'play-1', failed: false, hw: false, stepDowns: 1, loadMs: 820, startMs: 413, stalls: 2, stallMs: 1300, dropped: 6, frames: 200, durationMs: 9000, triggerID: 'job_1' });
    assert.deepEqual(plain(helper.copyReport({ assetId: ID, kind: 'av1', failed: 'yes', hw: 'no', startMs: -5, stalls: Infinity }, { eventId: 'alert-65f0', url: MEDIA })),
        { assetId: ID, kind: null, playId: 'play-1', failed: false, hw: null, stepDowns: null, loadMs: null, startMs: null, stalls: null, stallMs: null, dropped: null, frames: null, durationMs: null, eventId: 'alert-65f0' });
    assert.equal(plain(helper.copyReport(summary, { triggerID: MEDIA }))!.triggerID, undefined);
    for (const bad of [null, {}, { assetId: ID.toUpperCase() }, { assetId: MEDIA }]) assert.equal(helper.copyReport(bad, {}), null, JSON.stringify(bad));
    assert.match(String(meterHelper().copyReport(summary)!.playId), /^[a-z0-9-]+$/);
});

/** A video stand-in with a playhead, buffered ranges and frame counters (per copy loaded). */
class PlayheadMedia extends FakeMedia {
    paused = false;
    readyState = 2;
    currentTime = 0;
    ahead = 0;
    get buffered() { const end = this.currentTime + this.ahead; return { length: 1, start: () => 0, end: () => end }; }
    getVideoPlaybackQuality() { return { droppedVideoFrames: this.current ? 2 : 0, totalVideoFrames: this.current ? 100 : 0 }; }
}

/** A timed playback on PlayheadMedia with a fake document (`hidden`, visibilitychange) and the showing's summaries. */
async function stuckPlay(sources: unknown[], options: { alpha?: boolean; hardware?: boolean } = {}) {
    const clock = fakeClock();
    const doc = Object.assign(new EventTarget(), { hidden: false });
    const helper = load({
        setTimeout: clock.setTimeout, clearTimeout: clock.clearTimeout, performance: { now: clock.now }, document: doc,
        navigator: { mediaCapabilities: { decodingInfo: async () => ({ supported: options.hardware ?? true, powerEfficient: options.hardware ?? true }) } },
        fetch: async () => ({ ok: true, json: async () => sourcesBody(sources, options.alpha) })
    }) as unknown as MeterHelper;
    const media = new PlayheadMedia();
    const log = { started: [] as string[], failed: 0, ends: [] as Summary[] };
    const controller = helper.play(media, `${MEDIA}#t=1,30`, { mediaType: 'video/mp4', onStarted: (url: string) => log.started.push(url),
        onFailed: () => { log.failed += 1; }, onEnd: (summary: Summary) => log.ends.push(summary) });
    await tick(); await tick();
    const send = (...types: string[]) => { for (const type of types) media.dispatchEvent(new Event(type)); };
    return { clock, doc, media, log, controller, send };
}

test('play: a copy whose download stopped while playing hands over to the next copy at its position; one showing, frames summed', async () => {
    const { clock, media, log, controller, send } = await stuckPlay([S.h264, S.original], { hardware: false });
    assert.equal(media.current, `${S.h264.url}#t=1,30`);
    send('playing');
    clock.advance(5000); media.currentTime = 7.25;
    send('waiting');
    clock.advance(3499);
    assert.equal(media.srcs.length, 1, 'not before STALL_MS without bytes');
    clock.advance(1);
    assert.deepEqual(media.srcs, [`${S.h264.url}#t=1,30`, `${S.original.url}#t=7.25,30`], 'resumes where it was, keeping the end time');
    assert.deepEqual(clock.deadlines(), [], 'the last copy may take its time');
    clock.advance(60_000);
    assert.equal(log.failed, 0);
    send('playing');
    assert.deepEqual(log.started, [`${S.h264.url}#t=1,30`], 'the page hears about the first start only');
    clock.advance(2000);
    controller.cancel();
    assert.deepEqual(plain(log.ends).map(end => ({ ...end, loadMs: typeof end.loadMs, startMs: typeof end.startMs })), [{
        assetId: ID, kind: 'original', stepDowns: 1, failed: false, loadMs: 'number', startMs: 'number', stalls: 1, stallMs: 3500,
        dropped: 4, frames: 200, hw: null, durationMs: 70_500
    }]);
});

test('play: a slow download that still moves, a seek, a pause or a hidden page never gives a copy up, nor counts as a stall', async () => {
    const { clock, doc, media, log, controller, send } = await stuckPlay([S.h264, S.original], { hardware: false });
    send('playing');
    send('seeking', 'waiting', 'seeked', 'playing'); // a seek's own `waiting`
    clock.advance(10_000);
    send('waiting');
    for (let i = 0; i < 10; i += 1) { clock.advance(3000); send('progress'); } // trickling bytes: one long stall
    send('playing');
    send('waiting'); clock.advance(1000); send('pause'); // paused on purpose: the stall ends there
    media.paused = true; send('waiting'); clock.advance(10_000);
    media.paused = false; send('playing');
    doc.hidden = true; send('waiting'); clock.advance(10_000); // hidden (OBS source out of view): no stall, no step-down
    doc.hidden = false; send('playing', 'waiting'); clock.advance(500);
    doc.hidden = true; doc.dispatchEvent(new Event('visibilitychange')); clock.advance(10_000); // hid during a stall
    assert.equal(media.srcs.length, 1);
    controller.cancel();
    assert.deepEqual([log.failed, plain(log.ends)[0].stalls, plain(log.ends)[0].stallMs], [0, 3, 30_000 + 1000 + 500]);
});

test('play: recovery restarts on returning to a still-buffering copy, excluding hidden time', async () => {
    const { clock, doc, media, controller, send } = await stuckPlay([S.h264, S.original]);
    send('playing', 'waiting');
    doc.hidden = true; doc.dispatchEvent(new Event('visibilitychange'));
    clock.advance(10_000);
    doc.hidden = false; doc.dispatchEvent(new Event('visibilitychange'));
    clock.advance(3499);
    assert.equal(media.srcs.length, 1);
    clock.advance(1);
    assert.equal(media.srcs.length, 2);
    controller.cancel();
});

test('play: the last copy and a transparent file are never given up for a stall; a buffered playhead waits; a replacement gets STALL_MS', async () => {
    const three = await stuckPlay([S.hevc, S.h264, S.original]);
    three.send('playing'); three.media.currentTime = 2; three.send('waiting');
    three.media.ahead = 0.8; three.clock.advance(3500);
    assert.equal(three.media.srcs.length, 1, 'data ahead of the playhead: the decoder, not the download');
    three.send('playing', 'waiting'); three.media.ahead = 0.1; three.clock.advance(3500);
    assert.deepEqual(three.media.srcs.at(-1), `${S.h264.url}#t=2,30`);
    assert.deepEqual(three.clock.deadlines().map(([ms]) => ms), [3500], 'the copy before the original has STALL_MS to play');
    three.clock.advance(3500);
    assert.deepEqual(three.media.srcs.at(-1), `${S.original.url}#t=2,30`, 'it missed it: the original, from the same position');
    three.send('playing', 'waiting'); three.clock.advance(60_000);
    assert.equal(three.media.srcs.length, 3, 'the original plays on');
    three.send('error');
    assert.equal(three.log.failed, 1, 'an error after a start stays final');

    const alphaOriginal = { ...S.original, url: 'https://s3.invalid/c/alpha.webm', mimeType: 'video/webm' };
    const alpha = await stuckPlay([S.vp9, alphaOriginal], { alpha: true });
    await tick();
    alpha.send('playing', 'waiting'); alpha.clock.advance(60_000);
    assert.equal(alpha.media.srcs.length, 1);
    alpha.controller.cancel();
    assert.deepEqual([plain(alpha.log.ends)[0].kind, plain(alpha.log.ends)[0].hw], ['vp9', false], 'transparent VP9 decodes in software');
});

test('createMeter: a step-down from a playing copy closes its stall; the replacement switches kind and hw; frames of each copy add up', () => {
    let now = 0;
    const meter = meterHelper().createMeter(() => now) as unknown as { started(kind: string | null): number; waiting(): void; stop(): void; stepDown(): void;
        hardware(value: unknown, copy?: number): void; quality(sample: unknown): void; finish(failed: boolean, quality: unknown): Summary | null };
    now = 100; const first = meter.started('vp9');
    meter.hardware(true, first);
    now = 1000; meter.waiting(); now = 1500; meter.stop();
    now = 2000; meter.waiting();
    now = 5500; meter.quality({ dropped: 5, frames: 160 }); meter.stepDown();
    meter.waiting(); // switching: not a stall
    now = 6000; const second = meter.started('h264');
    assert.equal(second, first + 1);
    meter.hardware(true, first); // a late answer for the first copy
    assert.equal(meter.started('original'), 0);
    now = 9000;
    assert.deepEqual(plain(meter.finish(false, { dropped: 900, frames: 40 })), {
        kind: 'h264', stepDowns: 1, failed: false, loadMs: 100, startMs: 100, stalls: 2, stallMs: 4000, dropped: 45, frames: 200, hw: null, durationMs: 8900 });
});
