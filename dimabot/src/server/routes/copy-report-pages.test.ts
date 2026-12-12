/**
 * The OBS trigger page (public/trigger.html) and the DimaFX player (public/dimafx-player.js) report how each showing of
 * a trigger file went when it ends (`media-played`, MEDIA_OPTIMIZE.md → Copy reports): run with media-sources.js in a
 * sandbox, a fake socket and fake elements.
 */
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { runInNewContext } from 'node:vm';
import test from 'node:test';

const read = (name: string) => readFileSync(new URL(`./public/${name}`, import.meta.url), 'utf8');
const helperSource = read('media-sources.js');
const dimafxSource = read('dimafx-player.js');
const triggerHtml = read('trigger.html');
const triggerSource = [...triggerHtml.matchAll(/<script>([\s\S]*?)<\/script>/g)].map(match => match[1]).join('\n');
const ID = '0123456789abcdef01234567';
const MEDIA = `https://api.domdimabot.com/media/${ID}?k=sig`;
const H264 = 'https://s3.invalid/c/opt/c-h264.mp4';
const ORIGINAL = 'https://s3.invalid/c/clip.mov';
const tick = () => new Promise(resolve => setTimeout(resolve, 0));
const plain = <T>(value: T): T => JSON.parse(JSON.stringify(value));

class FakeElement extends EventTarget {
    tag: string; current = ''; autoplay = false; volume = 1; style: Record<string, string> = {}; attributes: Record<string, string> = {};
    constructor(tag: string) { super(); this.tag = tag; }
    set src(value: string) { this.current = value; }
    get src() { return this.current; }
    setAttribute(name: string, value: string) { this.attributes[name] = value; }
    removeAttribute(name: string) { if (name === 'src') this.current = ''; delete this.attributes[name]; }
    pause() { /* fake */ }
    load() { /* fake */ }
    removed = false;
    remove() { this.removed = true; }
    getVideoPlaybackQuality() { return { droppedVideoFrames: this.current ? 3 : 0, totalVideoFrames: this.current ? 120 : 0 }; }
    appendChild(child: FakeElement) { return child; }
}

class FakeSocket {
    connected = true; emitted: Array<[string, unknown]> = []; handlers = new Map<string, (data: unknown) => void>();
    io = { on: () => {} };
    on(event: string, handler: (data: unknown) => void) { this.handlers.set(event, handler); }
    emit(event: string, data?: unknown) { this.emitted.push([event, data]); }
    disconnect() { /* fake */ }
    reports() { return plain(this.emitted.filter(([event]) => event === 'media-played').map(([, data]) => data)) as Array<Record<string, unknown>>; }
}

function sandbox(options: { path: string; search?: string; sources?: unknown[] | null }) {
    const socket = new FakeSocket();
    const unload: Array<() => void> = [];
    const created: FakeElement[] = [];
    const logs: unknown[][] = [];
    const container = new FakeElement('div');
    const context: Record<string, unknown> = {
        URL, URLSearchParams, setTimeout, clearTimeout, AbortController, console: { log: (...args: unknown[]) => { logs.push(args); } },
        crypto: { randomUUID: () => 'play-1' },
        location: { pathname: options.path, search: options.search ?? '' },
        localStorage: { getItem: () => null, setItem() {} },
        fetch: async () => options.sources === null
            ? { ok: false, json: async () => ({}) }
            : { ok: true, json: async () => ({ data: { alpha: false, sources: options.sources } }) },
        io: () => socket,
        addEventListener: (type: string, listener: () => void) => { if (type === 'beforeunload') unload.push(listener); },
        setInterval: () => 0, clearInterval() {},
        document: {
            body: container,
            createElement: (tag: string) => { const element = new FakeElement(tag); created.push(element); return element; },
            getElementById: () => container
        }
    };
    context.window = context;
    runInNewContext(helperSource, context);
    return { context, socket, created, unload, logs };
}

const SOURCES = [{ kind: 'h264', url: H264, mimeType: 'video/mp4' }, { kind: 'original', url: ORIGINAL, mimeType: 'video/quicktime' }];
const shape = (report: Record<string, unknown>) => ({ ...report, loadMs: typeof report.loadMs, startMs: typeof report.startMs, durationMs: typeof report.durationMs, stallMs: typeof report.stallMs });

test('trigger page: a video reports once when it ends — the copy that played, step-downs, stalls, frames; no URL', async () => {
    const { context, socket, created } = sandbox({ path: '/overlays/triggers/111', sources: SOURCES });
    runInNewContext(triggerSource, context);
    socket.handlers.get('trigger')!({ mediaType: 'video/mp4', url: MEDIA, volume: 50, triggerID: 'job_1' });
    await tick(); await tick();
    const video = created.find(element => element.tag === 'video')!;
    assert.equal(video.src, H264);
    video.dispatchEvent(new Event('error'));
    video.dispatchEvent(new Event('playing'));
    video.dispatchEvent(new Event('waiting'));
    video.dispatchEvent(new Event('playing'));
    assert.deepEqual(socket.reports(), [], 'nothing before the showing ends');
    video.dispatchEvent(new Event('ended'));
    video.dispatchEvent(new Event('ended'));
    assert.deepEqual(socket.reports().map(shape), [{
        assetId: ID, kind: 'original', playId: 'play-1', failed: false, hw: null, stepDowns: 1, loadMs: 'number', startMs: 'number', stalls: 1, stallMs: 'number',
        dropped: 3, frames: 120, durationMs: 'number', triggerID: 'job_1'
    }]);
    assert.doesNotMatch(JSON.stringify(socket.reports()), /https?:/);
    assert.equal(video.removed, true);
});

test('trigger page: a picture reports after its 5 s display', async () => {
    const { context, socket, created } = sandbox({ path: '/overlays/triggers/111', sources: [{ kind: 'webp', url: 'https://s3.invalid/c/opt/g.webp', mimeType: 'image/webp' }] });
    // The page's 5 s display timer runs when the test says so; every other timer is real.
    const display: Array<() => void> = [];
    context.setTimeout = (run: () => void, ms: number) => ms === 5000 ? (display.push(run), 0) : setTimeout(run, ms);
    runInNewContext(triggerSource, context);
    socket.handlers.get('trigger')!({ mediaType: 'image/gif', url: MEDIA });
    await tick(); await tick();
    created.find(element => element.tag === 'img')!.dispatchEvent(new Event('load'));
    assert.deepEqual(socket.reports(), []);
    for (const run of display) run();
    assert.deepEqual(socket.reports().map(report => [report.kind, report.failed, report.frames, report.dropped]), [['webp', false, null, null]]);
});

test('trigger page: the last copy failing reports failed; the plain link without /sources reports an unnamed copy', async () => {
    const { context, socket, created, logs } = sandbox({ path: '/overlays/triggers/111', sources: SOURCES });
    runInNewContext(triggerSource, context);
    socket.handlers.get('trigger')!({ mediaType: 'video/mp4', url: MEDIA });
    await tick(); await tick();
    const video = created.find(element => element.tag === 'video')!;
    video.dispatchEvent(new Event('error'));
    video.dispatchEvent(new Event('error'));
    assert.deepEqual(socket.reports().map(report => [report.kind, report.failed, report.stepDowns, report.startMs]), [[null, true, 1, null]]);
    // The failure log names the asset and the media category (video, never the caller's raw type), never the signed link.
    const failureLog = logs.find(args => args[0] === 'Error playing trigger video');
    assert.deepEqual(plain(failureLog?.[1]), { assetId: ID, mediaType: 'video' });
    assert.doesNotMatch(JSON.stringify(logs), /k=sig|https?:/);

    const failed = sandbox({ path: '/overlays/triggers/111', sources: null });
    runInNewContext(triggerSource, failed.context);
    failed.socket.handlers.get('trigger')!({ mediaType: 'video/mp4', url: MEDIA });
    await tick(); await tick();
    const plainVideo = failed.created.find(element => element.tag === 'video')!;
    plainVideo.dispatchEvent(new Event('playing'));
    plainVideo.dispatchEvent(new Event('ended'));
    assert.deepEqual(failed.socket.reports().map(report => [report.kind, typeof report.startMs]), [[null, 'number']]);
});

test('trigger page: closing the page reports running showings before the socket goes; a disconnected socket drops it', async () => {
    const { context, socket, created, unload } = sandbox({ path: '/overlays/triggers/111', sources: SOURCES });
    runInNewContext(triggerSource, context);
    socket.handlers.get('trigger')!({ mediaType: 'video/mp4', url: MEDIA });
    await tick(); await tick();
    created.find(element => element.tag === 'video')!.dispatchEvent(new Event('playing'));
    const disconnect = socket.disconnect.bind(socket);
    socket.disconnect = () => { socket.connected = false; disconnect(); };
    for (const listener of unload) listener();
    assert.deepEqual(socket.reports().map(report => report.kind), ['h264']);

    const offline = sandbox({ path: '/overlays/triggers/111', sources: SOURCES });
    runInNewContext(triggerSource, offline.context);
    offline.socket.handlers.get('trigger')!({ mediaType: 'video/mp4', url: MEDIA });
    await tick(); await tick();
    const video = offline.created.find(element => element.tag === 'video')!;
    video.dispatchEvent(new Event('playing'));
    offline.socket.connected = false;
    video.dispatchEvent(new Event('ended'));
    assert.deepEqual(offline.socket.reports(), []);
});

test('trigger page preview (no socket) never reports', async () => {
    const { context, socket } = sandbox({ path: '/overlays/triggers/111', search: '?preview=1', sources: SOURCES });
    runInNewContext(triggerSource, context);
    assert.equal(socket.handlers.size, 0);
});

test('DimaFX player: reports when the item ends, with the trigger id', async () => {
    const { context, socket, created } = sandbox({ path: '/overlays/dimafx/111', search: '?token=x', sources: SOURCES });
    runInNewContext(dimafxSource, context);
    socket.handlers.get('dimafx-play')!({ triggerID: 'fx_9', url: MEDIA, mediaType: 'video/mp4', volume: 80 });
    await tick(); await tick();
    const video = created.find(element => element.tag === 'video')!;
    assert.equal(video.src, H264);
    video.dispatchEvent(new Event('playing'));
    video.dispatchEvent(new Event('ended'));
    assert.deepEqual(socket.reports().map(report => [report.kind, report.triggerID, report.failed, report.dropped, report.frames]), [['h264', 'fx_9', false, 3, 120]]);
    assert.ok(socket.emitted.some(([event, data]) => event === 'dimafx-ended' && (data as { triggerID: string }).triggerID === 'fx_9'));
});

test('trigger page: a copy stuck mid-play hands over to the original at its position; the video ends once with one report of both copies', async () => {
    const { context, socket, created } = sandbox({ path: '/overlays/triggers/111', sources: SOURCES });
    // The 3.5 s timers (start deadline, stuck stall) run when the test says so; every other timer is real.
    const held = new Map<number, () => void>();
    let heldId = 1_000_000;
    context.setTimeout = (run: () => void, ms: number) => { if (ms !== 3500) return setTimeout(run, ms); held.set(++heldId, run); return heldId; };
    context.clearTimeout = (id: unknown) => { if (!held.delete(id as number)) clearTimeout(id as NodeJS.Timeout); };
    const runHeld = () => { const runs = [...held.values()]; held.clear(); for (const run of runs) run(); };
    runInNewContext(triggerSource, context);
    socket.handlers.get('trigger')!({ mediaType: 'video/mp4', url: MEDIA, triggerID: 'job_2' });
    await tick(); await tick();
    const video = created.find(element => element.tag === 'video')! as FakeElement & { currentTime?: number };
    video.dispatchEvent(new Event('playing'));
    video.currentTime = 4;
    video.dispatchEvent(new Event('waiting'));
    runHeld();
    assert.equal(video.src, `${ORIGINAL}#t=4`);
    assert.equal(held.size, 0, 'the original (last) has no deadline');
    video.dispatchEvent(new Event('playing'));
    video.dispatchEvent(new Event('ended'));
    video.dispatchEvent(new Event('ended'));
    assert.deepEqual(socket.reports().map(report => [report.kind, report.stepDowns, report.stalls, report.failed, report.dropped, report.frames, report.triggerID]),
        [['original', 1, 1, false, 6, 240, 'job_2']]);
    assert.equal(video.removed, true);
});
