import assert from 'node:assert/strict';
import { execFile, spawn } from 'node:child_process';
import { once } from 'node:events';
import { access, link, mkdtemp, rm, stat, writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import { test } from 'node:test';
import { promisify } from 'node:util';
import { mediaChildEnvironment } from './child_env.js';
import { classifyMedia } from './classify.js';
import { encodeVariant } from './encode.js';
import { runFfmpeg } from './ffmpeg.js';
import { prepareWorkDirectory, stopOrphanMediaProcesses } from './host.js';
import { MediaProbeError, probeMediaFile, probeWorkerFile } from './probe.js';
import { ENCODE_MARKER, VARIANT_FILE } from './recipe.js';
import type { MediaVariantKind } from './types.js';

const exec = promisify(execFile);

async function frameTimes(file: string): Promise<string[]> {
    const { stdout } = await exec('ffprobe', ['-v', 'error', '-protocol_whitelist', 'file,pipe', '-enable_drefs', '0', '-threads', '4',
        '-select_streams', 'V:0', '-show_frames', '-show_entries', 'frame=best_effort_timestamp_time', '-of', 'json', '-i', file]);
    return (JSON.parse(stdout).frames as Array<{ best_effort_timestamp_time: string }>).map(frame => frame.best_effort_timestamp_time);
}

const fixtures = process.env.MEDIA_OPTIMIZE_FIXTURES;
const both = ['vp9', 'hevc', 'h264'];
const cases: Array<[string, string[]]> = [
    ['4k60.mp4', both], ['50fps.mp4', both], ['vfr.mp4', ['h264']], ['front.mp4', []],
    ['rotated.mov', ['h264:remux']], ['rotated-50fps.mov', both], ['hlg.mp4', ['hevc', 'h264']],
    ['anamorphic.mp4', ['h264']], ['odd.mp4', ['h264']], ['index-end.mp4', ['h264:remux']],
    ['non-aac.mkv', ['h264']], ['one-second-audio.mkv', both], ['silent.mp4', ['h264']], ['cover.mp4', []],
    ['hevc.mp4', ['hevc:remux', 'h264']], ['hevc-front.mp4', ['h264']],
    ['alpha-vp8.webm', []], ['alpha-vp9.webm', []], ['alpha-vp8-over.webm', ['vp9']], ['alpha-vp9-over.webm', ['vp9']],
    ['alpha-prores.mov', ['vp9']], ['alpha-hlg.mov', ['vp9']], ['animated.gif', ['webp']], ['animated.png', ['webp']], ['alpha.png', ['webp']],
    ['animated-compact.png', ['webp']], ['animated.webp', []], ['oversized.png', []], ['opaque-rgba.png', ['webp']],
];

for (const [file, expected] of cases) {
    test(`real probe and encode: ${file}`, { skip: !fixtures }, async t => {
        const source = join(fixtures!, file);
        if ((file === 'alpha-prores.mov' || file === 'alpha-hlg.mov') && !await access(source).then(() => true, () => false)) return t.skip('prores_ks unavailable');
        const directory = await mkdtemp(join(fixtures!, 'encode-'));
        t.after(() => rm(directory, { recursive: true }));
        const input = join(directory, 'original');
        await link(source, input);
        const signal = new AbortController().signal;
        const original = await probeWorkerFile(input, { timeoutMs: 20_000, fileName: file }, signal);
        const bytes = (await stat(input)).size;
        const image = /\.(webp|gif|png)$/.test(file);
        const plan = classifyMedia(original, { mimeType: image ? 'image/png' : 'video/mp4', mediaType: image ? 'image' : 'video' });
        assert.deepEqual(plan.copies.map(copy => copy.remux ? `${copy.kind}:remux` : copy.kind), expected);
        if (file.startsWith('rotated')) assert.equal(original.rotation, 90);
        if (file === 'non-aac.mkv') assert.equal(original.acodec, 'dts');
        if (file === 'one-second-audio.mkv') assert.deepEqual([original.durationSec, original.acodec], [1, 'pcm_s16le']);
        if (file === 'opaque-rgba.png') assert.deepEqual([original.pixFmt, original.alpha], ['rgba', true]);
        if (file === 'cover.mp4') assert.equal(original.vcodec, 'h264');
        if (file === 'hlg.mp4' || file === 'alpha-hlg.mov') assert.equal(original.hdr, true);
        if (file === '4k60.mp4') assert(original.bitrateKbps! > 6000);
        if (file === 'oversized.png') assert.deepEqual(plan.reasons, ['too_large']);
        const outputs = [];
        for (const copy of plan.copies) {
            const out = join(directory, `${copy.kind}.${VARIANT_FILE[copy.kind].ext}`);
            const startedAt = performance.now();
            const encoded = await encodeVariant(input, out, original, copy, signal);
            const encodeMs = Math.round(performance.now() - startedAt);
            if (file === 'animated-compact.png') {
                assert.equal(encoded, null);
                assert((await stat(out)).size >= bytes);
                continue;
            }
            assert(encoded, `${copy.kind} was discarded`);
            const final = await probeWorkerFile(out, { timeoutMs: 20_000 }, signal);
            if (file === '4k60.mp4') assert.deepEqual([final.width, final.height, final.fps], [1920, 1080, 30]);
            if (file.includes('50fps')) assert.equal(final.fps, 25);
            if (file === 'vfr.mp4') assert.deepEqual(await frameTimes(out), await frameTimes(input));
            if (file === 'rotated.mov') assert.deepEqual([final.rotation, final.width, final.height], [90, 480, 640]);
            if (file === 'rotated-50fps.mov') assert.deepEqual([final.rotation, final.width, final.height], [0, 540, 960]);
            if (file === 'anamorphic.mp4') assert.deepEqual([final.width, final.height], [768, 576]);
            if (file === 'odd.mp4') assert.deepEqual([final.width, final.height], [852, 478]);
            if (file === 'non-aac.mkv') assert.deepEqual([final.acodec, final.aprofile, final.achannels], ['aac', 'LC', 2]);
            if (file === 'one-second-audio.mkv') {
                assert.equal(final.acodec, copy.kind === 'vp9' ? 'opus' : 'aac');
                assert(Math.abs(final.durationSec! - 1) <= 0.15);
            }
            if (file === 'silent.mp4') assert.equal(final.acodec, undefined);
            if (file === 'hlg.mp4' || file === 'alpha-hlg.mov') assert.deepEqual([final.colorPrimaries, final.colorTransfer, final.colorSpace], ['bt709', 'bt709', 'bt709']);
            if (original.alpha) assert.equal(final.alpha, file !== 'opaque-rgba.png');
            if (file === 'opaque-rgba.png') assert.equal(encoded.alpha, false);
            if (original.animated) assert.deepEqual(final.frameDurationsMs, original.frameDurationsMs!.map(ms => Math.round(ms)));
            outputs.push({ copy: copy.remux ? `${copy.kind}:remux` : copy.kind, bytes: encoded.bytes, width: final.width, height: final.height,
                fps: image ? undefined : final.fps, seconds: final.durationSec, frames: final.frames, encodeMs });
        }
        t.diagnostic(JSON.stringify({ file, bytes, width: original.width, height: original.height, fps: image ? undefined : original.fps,
            seconds: original.durationSec, frames: original.frames, outputs }));
    });
}

test('HLS disguised as MP4 is refused by both callers in an offline container', { skip: !fixtures }, async () => {
    const path = join(fixtures!, 'disguised.mp4');
    const expected = (error: unknown) => error instanceof MediaProbeError && error.code === 'unsupported';
    await assert.rejects(probeMediaFile(path, { timeoutMs: 10_000, fileName: 'disguised.mp4' }), expected);
    await assert.rejects(probeWorkerFile(path, { timeoutMs: 20_000 }, new AbortController().signal), expected);
});

test('a video whose decoded alpha plane is entirely opaque is rejected', { skip: !fixtures }, async t => {
    const dir = await mkdtemp(join(fixtures!, 'opaque-'));
    t.after(() => rm(dir, { recursive: true }));
    const input = join(fixtures!, 'opaque-alpha.webm');
    const output = join(dir, 'output.webm');
    const signal = new AbortController().signal;
    const original = await probeWorkerFile(input, { timeoutMs: 20_000 }, signal);
    assert.equal(original.alpha, true);
    await assert.rejects(encodeVariant(input, output, original, { kind: 'vp9', remux: false }, signal), /lost transparency/);
});

test('probe enforces a hard deadline', { skip: !fixtures }, async () => {
    await assert.rejects(probeMediaFile(join(fixtures!, 'index-end.mp4'), { timeoutMs: 1 }),
        error => error instanceof MediaProbeError && error.code === 'timeout');
});

test('real ffmpeg is killed on timeout, abort or output size limit', { skip: !fixtures }, async t => {
    const dir = await mkdtemp(join(fixtures!, 'limits-'));
    t.after(() => rm(dir, { recursive: true }));
    const args = ['-threads', '4', '-re', '-f', 'lavfi', '-i', 'testsrc2=size=128x72:rate=25',
        '-threads:v', '1', '-metadata', ENCODE_MARKER];
    await assert.rejects(runFfmpeg([...args, '-f', 'null', '-'], {
        timeoutMs: 250, signal: new AbortController().signal,
    }), /timed out/);
    const abort = new AbortController();
    const abortTimer = setTimeout(() => abort.abort(new Error('integration shutdown')), 250);
    try {
        await assert.rejects(runFfmpeg([...args, '-f', 'null', '-'], { timeoutMs: 10_000, signal: abort.signal }), /integration shutdown/);
    } finally { clearTimeout(abortTimer); }
    const out = join(dir, 'capped.yuv');
    await assert.rejects(runFfmpeg([...args, '-f', 'rawvideo', out], {
        output: out, maxOutputBytes: 1024, timeoutMs: 5000, signal: new AbortController().signal,
    }), /byte limit/);
});

test('startup kills a leftover marked ffmpeg and removes job scratch', { skip: !fixtures }, async t => {
    const dir = await mkdtemp(join(fixtures!, 'startup-'));
    t.after(() => rm(dir, { recursive: true }));
    const old = await mkdtemp(join(dir, 'job-'));
    await writeFile(join(old, 'original'), 'old input');
    const child = spawn('ffmpeg', ['-nostdin', '-v', 'error', '-re', '-f', 'lavfi', '-i',
        'testsrc2=size=64x64:rate=25', '-threads:v', '1', '-metadata', ENCODE_MARKER, '-f', 'null', '-'], { stdio: 'ignore' });
    t.after(() => child.kill('SIGKILL'));
    const done = once(child, 'close');
    await once(child, 'spawn');
    await stopOrphanMediaProcesses();
    assert.deepEqual(await done, [null, 'SIGKILL']);
    await prepareWorkDirectory(dir);
    await assert.rejects(stat(old), { code: 'ENOENT' });
});

test('startup kills a worker-marked ffprobe and leaves the unmarked probe running', { skip: !fixtures, timeout: 5000 }, async () => {
    const args = ['-v', 'error', '-protocol_whitelist', 'pipe', '-f', 'matroska', '-i', 'pipe:0'];
    // Both probes block waiting for the first byte on stdin, as a left-behind probe can block on I/O.
    const worker = spawn('ffprobe', args, { env: mediaChildEnvironment(), stdio: ['pipe', 'ignore', 'ignore'] });
    const api = spawn('ffprobe', args, { stdio: ['pipe', 'ignore', 'ignore'] });
    const workerDone = once(worker, 'close', { signal: AbortSignal.timeout(4000) });
    const apiDone = once(api, 'close');
    try {
        await Promise.all([once(worker, 'spawn'), once(api, 'spawn')]);
        await stopOrphanMediaProcesses();
        assert.deepEqual(await workerDone, [null, 'SIGKILL']);
        assert.equal(api.signalCode, null);
        assert.equal(api.exitCode, null);
        assert.doesNotThrow(() => process.kill(api.pid!, 0));
    } finally {
        worker.kill('SIGKILL');
        api.kill('SIGKILL');
        await Promise.allSettled([workerDone, apiDone]);
    }
});
