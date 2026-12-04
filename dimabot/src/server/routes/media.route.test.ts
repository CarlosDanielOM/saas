import assert from 'node:assert/strict';
import type { AddressInfo } from 'node:net';
import test, { mock } from 'node:test';

process.env.SECRET_KEY ??= 'a'.repeat(32);
const PRIVATE = '1'.repeat(24), PUBLIC = '2'.repeat(24), SYSTEM = '3'.repeat(24), GONE = '4'.repeat(24), QUIET = '5'.repeat(24);
const VIDEO = '6'.repeat(24), ALPHA = '7'.repeat(24), IMAGE = '8'.repeat(24), PLAIN_VIDEO = '9'.repeat(24), NO_URL = 'a'.repeat(24);
const variant = (kind: string, s3Key: string, mimeType: string, extra: Record<string, unknown> = {}) =>
    ({ kind, remux: false, s3Key, mimeType, bytes: 1000, version: 1, createdAt: new Date(), ...extra });
const assets: Record<string, Record<string, unknown>> = {
    [PRIVATE]: { _id: PRIVATE, scope: 'private', storageUrl: 'https://files.invalid/private.mp3' },
    [QUIET]: { _id: QUIET, scope: 'private', storageUrl: 'https://files.invalid/quiet.mp3' },
    [PUBLIC]: { _id: PUBLIC, scope: 'public', s3Key: 'library/audio/public.mp3' },
    [SYSTEM]: { _id: SYSTEM, scope: 'system', storageUrl: 'https://files.invalid/system.png' },
    // Stored out of order on purpose: the route orders them.
    [VIDEO]: { _id: VIDEO, scope: 'private', mediaType: 'video', mimeType: 'video/quicktime', s3Key: 'chan/triggers/clip.mov',
        variants: [variant('h264', 'chan/triggers/opt/aa-h264.mp4', 'video/mp4'), variant('vp9', 'chan/triggers/opt/bb-vp9.webm', 'video/webm'),
            variant('hevc', 'chan/triggers/opt/cc-hevc.mp4', 'video/mp4'), variant('webp', 'chan/triggers/opt/dd-webp.webp', 'image/webp'),
            { kind: 'h264', s3Key: '' }, null] },
    [ALPHA]: { _id: ALPHA, scope: 'public', mediaType: 'video', mimeType: 'video/webm', s3Key: 'library/video/alpha.webm', probe: { alpha: true },
        variants: [variant('vp9', 'library/video/opt/ee-vp9.webm', 'video/webm', { alpha: true }), variant('h264', 'library/video/opt/ff-h264.mp4', 'video/mp4')] },
    [IMAGE]: { _id: IMAGE, scope: 'public', mediaType: 'gif', mimeType: 'image/gif', s3Key: 'library/gif/loop.gif',
        variants: [variant('webp', 'library/gif/opt/gg-webp.webp', 'image/webp'), variant('h264', 'library/gif/opt/hh-h264.mp4', 'video/mp4')] },
    [PLAIN_VIDEO]: { _id: PLAIN_VIDEO, scope: 'public', mediaType: 'video', mimeType: 'video/mp4', s3Key: 'library/video/plain.mp4',
        variants: [variant('vp9', 'library/video/opt/ii-vp9.webm', 'video/webm')] },
    [NO_URL]: { _id: NO_URL, scope: 'public', mediaType: 'video', mimeType: 'video/mp4' }
};
mock.module('../../schemas/media_asset.schema.js', { namedExports: { MediaAssetSchema: {
    findOne: (filter: { _id: string }) => ({ select: () => ({ lean: async () => assets[String(filter._id).toLowerCase()] ?? null }) })
} } });
mock.module('../../utils/s3.js', { namedExports: { getS3PublicObjectUrl: (key: string) => `https://s3.invalid/${key}` } });

const express = (await import('express')).default;
const { mediaRoute } = await import('./media.route.js');
const { mediaLinkSignature } = await import('../services/media_library.service.js');
const app = express();
app.use('/media', mediaRoute);
const server = app.listen(0, '127.0.0.1');
await new Promise(resolve => server.once('listening', resolve));
const base = `http://127.0.0.1:${(server.address() as AddressInfo).port}/media`;
test.after(() => { server.close(); });

const warnings: unknown[][] = [];
mock.method(console, 'warn', (...args: unknown[]) => { warnings.push(args); });
const get = async (path: string, headers: Record<string, string> = {}) => {
    const response = await fetch(base + path, { redirect: 'manual', headers });
    return { status: response.status, location: response.headers.get('location') };
};
const getFull = async (path: string) => {
    const response = await fetch(base + path, { redirect: 'manual' });
    const text = await response.text();
    return { status: response.status, cacheControl: response.headers.get('cache-control'), location: response.headers.get('location'), body: text && !response.headers.get('location') ? JSON.parse(text) : null };
};

test('private assets: valid k is served, wrong k is 404, missing k is still served (grace)', async () => {
    assert.deepEqual(await get(`/${PRIVATE}?k=${mediaLinkSignature(PRIVATE)}`), { status: 307, location: 'https://files.invalid/private.mp3' });
    assert.equal((await get(`/${PRIVATE}?k=${mediaLinkSignature(PUBLIC)}`)).status, 404, 'another asset signature');
    assert.equal((await get(`/${PRIVATE}?k=nope`)).status, 404);
    assert.equal((await get(`/${PRIVATE}?k=`)).status, 404, 'an empty k is a wrong k');
    assert.equal((await get(`/${PRIVATE}?k=a&k=b`)).status, 404, 'a repeated k is a wrong k');
    assert.equal((await get(`/${PRIVATE}`)).status, 307);
    assert.equal((await get(`/${PRIVATE.toUpperCase()}?k=${mediaLinkSignature(PRIVATE)}`)).status, 307, 'signed over the stored id');
});

test('public and system assets are served with or without k; unknown, deleted and malformed ids are 404', async () => {
    for (const id of [PUBLIC, SYSTEM]) for (const query of ['', '?k=wrong', `?k=${mediaLinkSignature(id)}`]) assert.equal((await get(`/${id}${query}`)).status, 307, id + query);
    assert.equal((await get(`/${PUBLIC}`)).location, 'https://s3.invalid/library/audio/public.mp3');
    for (const id of [GONE, 'not-an-id', 'zz' + '1'.repeat(22)]) assert.equal((await get(`/${id}`)).status, 404, id);
});

test('unsigned private link warning: one line per asset per 10 minutes, no IPs or full URLs', async () => {
    warnings.length = 0;
    await get(`/${QUIET}`, { 'user-agent': 'Mozilla/5.0 (Windows NT 10.0) OBS/30.1.0 Chrome/103', referer: 'https://dashboard.example.invalid/some/path?secret=1' });
    await get(`/${QUIET}`, { 'user-agent': 'curl/8.0' });
    await get(`/${QUIET}?k=${mediaLinkSignature(QUIET)}`);
    assert.equal(warnings.length, 1);
    assert.deepEqual(warnings[0], ['media: unsigned private link', QUIET, 'obs', 'dashboard.example.invalid']);
    assert(!JSON.stringify(warnings).includes('127.0.0.1') && !JSON.stringify(warnings).includes('secret'));
});

test('/sources lists ready copies best first and the original once, last; malformed and wrong-kind entries are ignored', async () => {
    const res = await getFull(`/${VIDEO}/sources?k=${mediaLinkSignature(VIDEO)}`);
    assert.equal(res.status, 200);
    assert.equal(res.cacheControl, 'private, no-store');
    assert.deepEqual(res.body, { error: false, status: 200, data: { alpha: false, sources: [
        { kind: 'vp9', url: 'https://s3.invalid/chan/triggers/opt/bb-vp9.webm', mimeType: 'video/webm' },
        { kind: 'hevc', url: 'https://s3.invalid/chan/triggers/opt/cc-hevc.mp4', mimeType: 'video/mp4' },
        { kind: 'h264', url: 'https://s3.invalid/chan/triggers/opt/aa-h264.mp4', mimeType: 'video/mp4' },
        { kind: 'original', url: 'https://s3.invalid/chan/triggers/clip.mov', mimeType: 'video/quicktime' }
    ] } });
    assert(!JSON.stringify(res.body).includes('s3Key'), 'no storage keys, only URLs');
});

test('/sources: alpha video keeps only its VP9 copy; images get WebP; no copies = only the original', async () => {
    assert.deepEqual((await getFull(`/${ALPHA}/sources`)).body.data, { alpha: true, sources: [
        { kind: 'vp9', url: 'https://s3.invalid/library/video/opt/ee-vp9.webm', mimeType: 'video/webm' },
        { kind: 'original', url: 'https://s3.invalid/library/video/alpha.webm', mimeType: 'video/webm' }
    ] });
    assert.deepEqual((await getFull(`/${IMAGE}/sources`)).body.data.sources, [
        { kind: 'webp', url: 'https://s3.invalid/library/gif/opt/gg-webp.webp', mimeType: 'image/webp' },
        { kind: 'original', url: 'https://s3.invalid/library/gif/loop.gif', mimeType: 'image/gif' }
    ]);
    assert.deepEqual((await getFull(`/${PUBLIC}/sources`)).body.data, { alpha: false, sources: [
        { kind: 'original', url: 'https://s3.invalid/library/audio/public.mp3', mimeType: '' }
    ] });
});

test('/sources applies the same signature and grace rules as the plain link', async () => {
    assert.equal((await getFull(`/${PRIVATE}/sources?k=${mediaLinkSignature(PRIVATE)}`)).status, 200);
    assert.equal((await getFull(`/${PRIVATE}/sources?k=${mediaLinkSignature(PUBLIC)}`)).status, 404, 'another asset signature');
    assert.equal((await getFull(`/${PRIVATE}/sources?k=nope`)).status, 404);
    assert.equal((await getFull(`/${PRIVATE}/sources?k=a&k=b`)).status, 404);
    assert.equal((await getFull(`/${PRIVATE}/sources`)).status, 200, 'unsigned private link still served during the grace period');
    for (const id of [GONE, 'not-an-id']) {
        const res = await getFull(`/${id}/sources`);
        assert.deepEqual([res.status, res.cacheControl, res.body], [404, 'private, no-store', { error: true, message: 'Media not found', status: 404 }], id);
    }
    const noUrl = await getFull(`/${NO_URL}/sources`);
    assert.deepEqual([noUrl.status, noUrl.cacheControl, noUrl.body.message], [404, 'private, no-store', 'Media URL not found']);
});

test('plain link redirects to the H.264 / WebP copy, never VP9/HEVC, and is never cacheable (errors included)', async () => {
    let res = await getFull(`/${VIDEO}?k=${mediaLinkSignature(VIDEO)}`);
    assert.deepEqual([res.status, res.location, res.cacheControl], [307, 'https://s3.invalid/chan/triggers/opt/aa-h264.mp4', 'private, no-store']);
    res = await getFull(`/${IMAGE}`);
    assert.deepEqual([res.status, res.location], [307, 'https://s3.invalid/library/gif/opt/gg-webp.webp']);
    res = await getFull(`/${PLAIN_VIDEO}`);
    assert.equal(res.location, 'https://s3.invalid/library/video/plain.mp4', 'only a VP9 copy: the original');
    res = await getFull(`/${ALPHA}`);
    assert.equal(res.location, 'https://s3.invalid/library/video/alpha.webm', 'alpha video: never an H.264 copy');
    for (const path of [`/${GONE}`, `/${PRIVATE}?k=nope`, '/not-an-id', `/${NO_URL}`]) {
        res = await getFull(path);
        assert.deepEqual([res.status, res.cacheControl], [404, 'private, no-store'], path);
    }
});
