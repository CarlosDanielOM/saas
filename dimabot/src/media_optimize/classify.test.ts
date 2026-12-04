import assert from 'node:assert/strict';
import { test } from 'node:test';
import { classifyMedia, type MediaOptimizePlan } from './classify.js';
import type { MediaProbe } from './types.js';

const video = { mediaType: 'video', mimeType: 'video/mp4' } as const;
const h264: MediaProbe = { formatName: 'mov,mp4,m4a,3gp,3g2,mj2', container: 'mp4', vcodec: 'h264', vprofile: 'High',
    pixFmt: 'yuv420p', width: 1920, height: 1080, fps: 30, bitrateKbps: 6000, durationSec: 10, moovAtEnd: false, probedAt: new Date() };
const cases: Array<[string, Partial<MediaProbe>, string[]]> = [
    ['H264 MP4 fast start within the limits', {}, []],
    ['H264 MOV or index at end', { container: 'mov' }, ['h264:remux']],
    ['H264 MP4 index at end', { moovAtEnd: true }, ['h264:remux']],
    ['H264 with unknown index layout', { moovAtEnd: undefined }, ['h264:remux']],
    ['H264 baseline and compliant AAC', { vprofile: 'Constrained Baseline', acodec: 'aac', aprofile: 'LC', achannels: 2 }, []],
    ['H264 with non-AAC audio', { acodec: 'dts' }, ['h264']],
    ['H264 with multichannel AAC', { acodec: 'aac', aprofile: 'LC', achannels: 6 }, ['h264']],
    ['H264 with AAC-HE', { acodec: 'aac', aprofile: 'HE-AAC', achannels: 2 }, ['h264']],
    ['H264 10-bit', { pixFmt: 'yuv420p10le' }, ['h264']],
    ['H264 4:2:2', { pixFmt: 'yuv422p' }, ['h264']],
    ['H264 HDR', { hdr: true }, ['h264']],
    ['H264 in Matroska', { container: 'matroska' }, ['h264']],
    ['HEVC faststart', { vcodec: 'hevc' }, ['h264']],
    ['HEVC index at end', { vcodec: 'hevc', moovAtEnd: true }, ['hevc:remux', 'h264']],
    ['HEVC in Matroska', { vcodec: 'hevc', container: 'matroska' }, ['hevc:remux', 'h264']],
    ['HEVC 10-bit', { vcodec: 'hevc', pixFmt: 'yuv420p10le' }, ['hevc', 'h264']],
    ['HEVC HLG', { vcodec: 'hevc', hdr: true }, ['hevc', 'h264']],
    ['HEVC Dolby Vision configuration', { vcodec: 'hevc', hasDolbyVision: true }, ['hevc', 'h264']],
    ['VP8 WebM', { vcodec: 'vp8', container: 'webm' }, []],
    ['VP9 WebM', { vcodec: 'vp9', container: 'webm' }, []],
    ['VP9 WebM 10-bit', { vcodec: 'vp9', container: 'webm', pixFmt: 'yuv420p10le' }, ['h264']],
    ['AV1 within limits', { vcodec: 'av1' }, ['h264']],
    ['Video too wide', { width: 1921 }, ['vp9', 'hevc', 'h264']],
    ['Square video exceeds the shorter side', { width: 1440, height: 1440 }, ['vp9', 'hevc', 'h264']],
    ['Portrait video is inside the orientation-aware bounds', { width: 1080, height: 1920 }, []],
    ['Video above the fps threshold', { fps: 30.51 }, ['vp9', 'hevc', 'h264']],
    ['Video inside the fps threshold', { fps: 30.5 }, []],
    ['Video exceeds the overall bitrate', { bitrateKbps: 6001 }, ['vp9', 'hevc', 'h264']],
    ['VP9 alpha above fps limit', { vcodec: 'vp9', container: 'webm', alpha: true, fps: 60 }, ['vp9']],
    ['VP8 alpha is within limits', { vcodec: 'vp8', container: 'webm', alpha: true }, []],
    ['VP9 alpha is within limits', { vcodec: 'vp9', container: 'webm', alpha: true }, []],
    ['ProRes alpha needs VP9', { vcodec: 'prores', container: 'mov', alpha: true }, ['vp9']],
];

function copies(plan: MediaOptimizePlan): string[] {
    assert.equal(plan.status, plan.copies.length ? 'pending' : 'skipped');
    return plan.copies.map(copy => copy.remux ? `${copy.kind}:remux` : copy.kind);
}

for (const [label, probe, expected] of cases) {
    test(label, () => assert.deepEqual(copies(classifyMedia({ ...h264, ...probe }, video)), expected));
}

for (const vcodec of ['gif', 'png', 'apng', 'mjpeg', 'bmp', 'tiff', 'webp']) {
    test(`${vcodec} image gets WebP`, () => {
        const animated = vcodec === 'gif' || vcodec === 'apng';
        assert.deepEqual(copies(classifyMedia({ ...h264, vcodec, container: 'image', animated,
            frameDurationsMs: animated ? [200, 300] : undefined }, { mediaType: 'image', mimeType: 'image/png' })), ['webp']);
    });
}

test('terminal classification of animated WebP, SVG, audio, image bombs and large video', () => {
    assert.deepEqual(copies(classifyMedia({ ...h264, vcodec: 'webp', container: 'image', animated: true }, video)), []);
    assert.deepEqual(classifyMedia(h264, { mediaType: 'image', mimeType: 'image/svg+xml' }).reasons, ['unsupported']);
    assert.deepEqual(classifyMedia(h264, { mediaType: 'audio', mimeType: 'audio/mpeg' }).reasons, ['audio']);
    assert.deepEqual(classifyMedia({ ...h264, vcodec: undefined, acodec: 'aac' }, video).reasons, ['audio']);
    for (const large of [{ width: 3841 }, { width: 3840, height: 2161 }, { codedWidth: 3841 }, { durationSec: 601 },
        { container: 'image', width: 8193 }, { container: 'image', frames: 1001 },
        { container: 'gif', animated: true, frames: 200 }] as Partial<MediaProbe>[]) {
        assert.deepEqual(classifyMedia({ ...h264, ...large }, video).reasons, ['too_large']);
    }
});
