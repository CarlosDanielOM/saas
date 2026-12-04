import assert from 'node:assert/strict';
import test, { mock } from 'node:test';

mock.module('../utils/s3.js', { namedExports: { getS3PublicObjectUrl: (key: string) => `https://s3.invalid/${key}` } });
const { hasAlpha, legacyTarget, optimizeSummary, orderedSources } = await import('./select.js');

const variant = (kind: string, s3Key: string, bytes: number, extra: Record<string, unknown> = {}) => ({
    kind, remux: false, s3Key, mimeType: kind === 'webp' ? 'image/webp' : kind === 'vp9' ? 'video/webm' : 'video/mp4',
    bytes, version: 1, createdAt: new Date(), ...extra
});

const video = {
    mediaType: 'video', mimeType: 'video/mp4', bytes: 29_000_000, s3Key: 'chan/triggers/moon.mp4', storageUrl: 'https://old.invalid/moon.mp4',
    optimize: { status: 'done' as const, reasons: ['resolution' as const, 'bitrate' as const], lastError: 'ffmpeg stderr…', pendingKeys: ['chan/triggers/opt/x-vp9.webm'] },
    probe: { alpha: false, width: 1080, height: 1080 },
    variants: [variant('h264', 'chan/triggers/opt/a-h264.mp4', 11_800_000), variant('hevc', 'chan/triggers/opt/b-hevc.mp4', 6_900_000),
        variant('vp9', 'chan/triggers/opt/c-vp9.webm', 4_200_000)]
};

test('orderedSources: vp9, hevc, h264, original; the stored s3Key wins over storageUrl; no variants = only the original', () => {
    assert.deepEqual(orderedSources(video).map(source => [source.kind, source.url]), [
        ['vp9', 'https://s3.invalid/chan/triggers/opt/c-vp9.webm'],
        ['hevc', 'https://s3.invalid/chan/triggers/opt/b-hevc.mp4'],
        ['h264', 'https://s3.invalid/chan/triggers/opt/a-h264.mp4'],
        ['original', 'https://s3.invalid/chan/triggers/moon.mp4']
    ]);
    assert.deepEqual(orderedSources({ mediaType: 'video', mimeType: 'video/mp4', storageUrl: 'https://old.invalid/a.mp4' }),
        [{ kind: 'original', url: 'https://old.invalid/a.mp4', mimeType: 'video/mp4' }]);
    assert.deepEqual(orderedSources({ mediaType: 'video' }), [], 'no original URL at all');
});

test('orderedSources: first copy of each kind only; audio never gets copies; pending keys are never listed', () => {
    const doubled = { ...video, variants: [variant('h264', 'chan/triggers/opt/first.mp4', 1), variant('h264', 'chan/triggers/opt/second.mp4', 1)] };
    assert.deepEqual(orderedSources(doubled).map(source => source.url), ['https://s3.invalid/chan/triggers/opt/first.mp4', 'https://s3.invalid/chan/triggers/moon.mp4']);
    const audio = { mediaType: 'audio', mimeType: 'audio/mpeg', s3Key: 'chan/triggers/a.mp3', variants: [variant('h264', 'x.mp4', 1)] };
    assert.deepEqual(orderedSources(audio).map(source => source.kind), ['original']);
    assert(!JSON.stringify(orderedSources(video)).includes('x-vp9'), 'pendingKeys are not copies');
});

test('legacyTarget: h264 for video, webp for images, else the original; never vp9/hevc', () => {
    assert.equal(legacyTarget(video), 'https://s3.invalid/chan/triggers/opt/a-h264.mp4');
    assert.equal(legacyTarget({ ...video, variants: [variant('vp9', 'v.webm', 1), variant('hevc', 'h.mp4', 1)] }), 'https://s3.invalid/chan/triggers/moon.mp4');
    assert.equal(legacyTarget({ mediaType: 'image', s3Key: 'p.png', variants: [variant('webp', 'p.webp', 1)] }), 'https://s3.invalid/p.webp');
    assert.equal(legacyTarget({ mediaType: 'image', s3Key: 'p.png', variants: [variant('h264', 'p.mp4', 1)] }), 'https://s3.invalid/p.png');
    assert.equal(legacyTarget({ mediaType: 'video', storageUrl: 'https://old.invalid/a.mp4' }), 'https://old.invalid/a.mp4');
    assert.equal(legacyTarget({ mediaType: 'video' }), null);
});

test('hasAlpha: from the probe or an alpha copy', () => {
    assert.equal(hasAlpha(video), false);
    assert.equal(hasAlpha({ probe: { alpha: true } }), true);
    assert.equal(hasAlpha({ variants: [variant('vp9', 'a.webm', 1, { alpha: true })] }), true);
});

test('optimizeSummary: status, reasons and sizes only; optimizedBytes = h264 (vp9 for alpha, webp for images) when smaller', () => {
    assert.deepEqual(optimizeSummary(video), { status: 'done', reasons: ['resolution', 'bitrate'], originalBytes: 29_000_000, optimizedBytes: 11_800_000 });
    const summary = JSON.stringify(optimizeSummary(video));
    for (const secret of ['stderr', 'opt/', 's3', 'pendingKeys', 'lastError', 'width']) assert(!summary.includes(secret), secret);

    const alpha = { ...video, probe: { alpha: true }, variants: [variant('vp9', 'a.webm', 3_000_000, { alpha: true })] };
    assert.equal(optimizeSummary(alpha).optimizedBytes, 3_000_000);
    const image = { mediaType: 'gif', bytes: 3_800_000, optimize: { status: 'done' as const, reasons: ['image' as const] }, variants: [variant('webp', 'g.webp', 800_000)] };
    assert.equal(optimizeSummary(image).optimizedBytes, 800_000);
    // Not smaller, or only a copy most players don't get: no saving shown.
    assert.equal(optimizeSummary({ ...video, variants: [variant('h264', 'big.mp4', 30_000_000)] }).optimizedBytes, undefined);
    assert.equal(optimizeSummary({ ...video, variants: [variant('vp9', 'v.webm', 1_000)] }).optimizedBytes, undefined);
});

test('optimizeSummary: not looked at yet = unknown; pending upload keeps its reasons', () => {
    assert.deepEqual(optimizeSummary({ mediaType: 'video', bytes: 10 }), { status: 'unknown', reasons: [], originalBytes: 10 });
    assert.deepEqual(optimizeSummary({ mediaType: 'video', bytes: 10, optimize: { status: 'pending', reasons: ['fps'] } }),
        { status: 'pending', reasons: ['fps'], originalBytes: 10 });
    assert.equal(optimizeSummary({ optimize: { status: 'weird' as never } }).status, 'unknown');
});
