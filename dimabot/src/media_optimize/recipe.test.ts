import assert from 'node:assert/strict';
import { test } from 'node:test';
import { encodeTimeoutMs } from './ffmpeg.js';
import { averageFps, displaySize, targetFps, targetSize } from './geometry.js';
import { ENCODE_MARKER, encodeArgs } from './recipe.js';
import type { MediaProbe, MediaVariantKind } from './types.js';

const probe: MediaProbe = { formatName: 'mov,mp4,m4a,3gp,3g2,mj2', container: 'mov', width: 853, height: 480, fps: 50,
    vcodec: 'h264', acodec: 'aac', aprofile: 'LC', achannels: 2, probedAt: new Date() };
const argsFor = (kind: MediaVariantKind, facts: Partial<MediaProbe> = {}, remux = false) =>
    encodeArgs('/job/input', '/job/output', { ...probe, ...facts }, { kind, remux });
const value = (args: string[], flag: string) => args.includes(flag) ? args[args.indexOf(flag) + 1] : undefined;

test('display geometry applies SAR before rotation', () => {
    assert.deepEqual(displaySize(720, 576, '16:15', 0), { width: 768, height: 576 });
    assert.deepEqual(displaySize(720, 576, '16:15', 90), { width: 576, height: 768 });
    assert.deepEqual(displaySize(320, 240, '0:1', 270), { width: 240, height: 320 });
    assert.deepEqual(displaySize(320, 240, '1:1', 180), { width: 320, height: 240 });
});

test('target geometry fits orientation and ratio, rounds video sides down and never upscales', () => {
    for (const [width, height, expectedWidth, expectedHeight] of [[1440, 1440, 1080, 1080], [1600, 1200, 1440, 1080],
        [2160, 3840, 1080, 1920], [3840, 2160, 1920, 1080], [853, 479, 852, 478], [100, 90, 100, 90]]) {
        assert.deepEqual(targetSize(width, height), { width: expectedWidth, height: expectedHeight });
    }
    assert.deepEqual(targetSize(1080, 1920, true), { width: 607, height: 1080 });
    assert.deepEqual(targetSize(853, 479, true), { width: 853, height: 479 });
});

test('limit uses sane average fps, including phone clips, and only downsamples over the threshold', () => {
    assert.equal(averageFps('30000/1001', '600/1'), 30000 / 1001);
    assert.equal(averageFps('0/0', '600/1'), undefined);
    assert.equal(averageFps('0/0', '120/1'), 120);
    assert.equal(averageFps('0/1', '30/1'), undefined);
    for (const fps of [49, 50, 51]) assert.equal(targetFps(fps), 25);
    for (const fps of [30.51, 48, 52, 60]) assert.equal(targetFps(fps), 30);
    for (const fps of [undefined, 25, 30, 30.5]) assert.equal(targetFps(fps), undefined);
});

test('MP4 recipes map real video plus optional audio, bound threads, and preserve the display matrix on remux', () => {
    const h264 = argsFor('h264');
    assert.equal(value(h264, '-protocol_whitelist'), 'file,pipe');
    assert.equal(value(h264, '-enable_drefs'), '0');
    assert.equal(value(h264, '-threads'), '4');
    assert(h264.indexOf('-threads') < h264.indexOf('-i'));
    assert.equal(value(h264, '-threads:v'), '6');
    assert.equal(value(h264, '-map'), '0:V:0');
    assert(h264.includes('0:a:0?') && h264.includes('-sn') && h264.includes('-dn'));
    assert.equal(value(h264, '-c:v'), 'libx264');
    assert.equal(value(h264, '-crf'), '20');
    assert.equal(value(h264, '-maxrate'), '5600k');
    assert.equal(value(h264, '-c:a'), 'copy');
    assert.equal(value(h264, '-movflags'), '+faststart');
    assert.equal(value(h264, '-vf'), 'scale=852:480,setsar=1,fps=25');
    assert.equal(value(h264, '-fps_mode'), 'cfr');
    assert.equal(value(h264, '-metadata'), ENCODE_MARKER);
    const hevc = argsFor('hevc', { fps: 22, aprofile: 'HE-AAC' });
    assert.deepEqual(hevc.filter(arg => arg === '-x265-params'), ['-x265-params']);
    assert.equal(value(hevc, '-x265-params'), 'vbv-maxrate=3800:vbv-bufsize=7600:pools=6:frame-threads=2');
    assert.equal(value(hevc, '-tag:v'), 'hvc1');
    assert.equal(value(hevc, '-c:a'), 'aac');
    assert.equal(value(hevc, '-ac'), '2');
    assert.equal(value(hevc, '-fps_mode'), 'passthrough');
    const remux = argsFor('hevc', {}, true);
    assert.equal(value(remux, '-c:v'), 'copy');
    assert.equal(value(remux, '-vf'), undefined);
    assert.equal(value(remux, '-tag:v'), 'hvc1');
    assert.equal(value(argsFor('h264', { acodec: undefined }), '-c:a'), undefined);
});

test('VP9 chooses the alpha-preserving input decoder and Opus', () => {
    for (const [vcodec, decoder] of [['vp8', 'libvpx'], ['vp9', 'libvpx-vp9']]) {
        const args = argsFor('vp9', { vcodec, alpha: true });
        assert.equal(value(args.slice(0, args.indexOf('-i')), '-c:v'), decoder);
        assert.equal(value(args, '-pix_fmt'), 'yuva420p');
        assert.equal(value(args, '-auto-alt-ref'), '0');
        assert.equal(value(args, '-cues_to_front'), '1');
        assert.equal(value(args, '-c:a'), 'libopus');
    }
});

test('HDR filters supply missing input metadata, remove HDR side data and tag BT.709', () => {
    const args = argsFor('hevc', { hdr: true, colorTransfer: 'arib-std-b67' });
    const filter = value(args, '-vf')!;
    assert(filter.includes('zscale=t=linear:npl=100:pin=bt2020:min=bt2020nc:tin=arib-std-b67'));
    assert(filter.includes('tonemap=hable:desat=0'));
    assert(filter.includes('sidedata=mode=delete:type=DOVI_METADATA'));
    assert.equal(value(args, '-color_primaries'), 'bt709');
    assert.equal(value(args, '-color_trc'), 'bt709');
    assert.equal(value(args, '-colorspace'), 'bt709');
});

test('WebP recipes preserve animation timing from source and set quality 80', () => {
    const animated = argsFor('webp', { animated: true, container: 'gif' });
    assert.equal(value(animated, '-c:v'), 'libwebp_anim');
    assert.equal(value(animated, '-fps_mode'), 'passthrough');
    assert.equal(value(animated, '-loop'), '0');
    assert.equal(value(animated, '-quality'), '80');
    assert.equal(value(animated, '-frames:v'), undefined);
    const still = argsFor('webp');
    assert.equal(value(still, '-c:v'), 'libwebp');
    assert.equal(value(still, '-frames:v'), '1');
});

test('encode timeout is 8 times runtime bounded by 2 and 20 minutes', () => {
    assert.equal(encodeTimeoutMs(), 120_000);
    assert.equal(encodeTimeoutMs(40), 320_000);
    assert.equal(encodeTimeoutMs(600), 1_200_000);
});
