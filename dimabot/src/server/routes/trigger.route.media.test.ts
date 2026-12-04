/**
 * Media optimization, API side (MEDIA_OPTIMIZE.md): upload probe + MOV, library/public responses, delete protocol.
 * Probe, classification and S3 are mocked; nothing runs ffprobe or touches storage.
 */
import assert from 'node:assert/strict';
import type { AddressInfo } from 'node:net';
import { Types } from 'mongoose';
import { after, beforeEach, mock, test } from 'node:test';
import { fakeAuthMiddleware, harnessState } from '../services/route_harness.test_util.js';

process.env.SECRET_KEY ??= 'a'.repeat(32);
const CHANNEL = '1001';

type ProbeBehaviour = (path: string, options: Record<string, unknown>) => Promise<Record<string, unknown>>;
const state: {
    probe: ProbeBehaviour;
    probeCalls: Array<{ path: string; options: Record<string, unknown> }>;
    classify: (probe: Record<string, unknown>, asset: Record<string, unknown>) => Record<string, unknown>;
    classifyCalls: Array<Record<string, unknown>>;
    uploads: Array<{ key: string; mimeType: string }>;
    deletedKeys: string[][];
    failingKeys: string[];
    createdAssets: Array<Record<string, unknown>>;
    thumbnailsScheduled: string[];
    /** Uploads whose S3 key contains this text fail (after reading the stream). */
    failUploadFor: string | null;
} = { probe: async () => ({}), probeCalls: [], classify: () => ({}), classifyCalls: [], uploads: [], deletedKeys: [], failingKeys: [], createdAssets: [],
    thumbnailsScheduled: [], failUploadFor: null };

class FakeMediaProbeError extends Error {
    constructor(public readonly code: 'timeout' | 'unsupported' | 'invalid', message: string) { super(message); }
}

mock.module('../../middleware/auth.middleware.js', { namedExports: { authMiddleware: fakeAuthMiddleware } });
mock.module('../../media_optimize/probe.js', { namedExports: {
    MediaProbeError: FakeMediaProbeError,
    probeMediaFile: (path: string, options: Record<string, unknown>) => { state.probeCalls.push({ path, options }); return state.probe(path, options); }
} });
mock.module('../../media_optimize/classify.js', { namedExports: {
    classifyMedia: (probe: Record<string, unknown>, asset: Record<string, unknown>) => { state.classifyCalls.push(asset); return state.classify(probe, asset); }
} });
mock.module('../../utils/s3.js', { namedExports: {
    s3Client: { send: async () => ({}) },
    BUCKET: 'bucket',
    getS3PublicObjectUrl: (key: string) => `https://s3.invalid/${key}`,
    uploadTriggerFileToS3: async (_channel: string, stream: AsyncIterable<unknown>, mimeType: string, key: string) => {
        for await (const _chunk of stream) { /* read the whole temp file, like the real upload */ }
        if (state.failUploadFor && key.includes(state.failUploadFor)) throw new Error('S3 unavailable');
        state.uploads.push({ key, mimeType });
        return `https://s3.invalid/${key}`;
    },
    deleteTriggerFileFromS3: async () => true,
    deleteS3Keys: async (keys: string[]) => { state.deletedKeys.push([...keys]); return keys.filter((key) => state.failingKeys.includes(key)); }
} });
mock.module('../../utils/thumbnail_generator.js', { namedExports: {
    scheduleThumbnailGeneration: (id: unknown) => { state.thumbnailsScheduled.push(String(id)); },
    generateAndStoreThumbnail: async () => {}
} });
const realLogger = await import('../../utils/logger.js');
mock.module('../../utils/logger.js', { namedExports: { ...realLogger, error: async () => ({ success: true }) } });

const { default: TwitchStreamers } = await import('../../classes/twitch_streamers.class.js');
const { default: UsersSchema } = await import('../../schemas/users.schema.js');
const { MediaAssetSchema } = await import('../../schemas/media_asset.schema.js');
const { UserMediaLibraryItemSchema } = await import('../../schemas/user_media_library_item.schema.js');
const { TriggerSchema } = await import('../../schemas/trigger.schema.js');
const { ChannelExtensionItemSchema } = await import('../../schemas/channel_extension_item.schema.js');
const { triggerRoute, probeUploadFile } = await import('./trigger.route.js');
const { mediaAssetStorageKeys } = await import('../../utils/media_cleanup.js');
const { withTriggerMediaLock } = await import('../../overlays/trigger_media_lock.js');

mock.method(TwitchStreamers, 'getTwitchAccountById', async (id: string) => ({ id, name: 'Chan', plan_tier: 'pro' }));
mock.method(UsersSchema, 'findOne', () => ({ select: () => ({ lean: async () => ({ _id: 'user-1' }) }) }));
mock.method(UserMediaLibraryItemSchema, 'aggregate', async () => []);
mock.method(MediaAssetSchema, 'create', async (doc: Record<string, unknown>) => {
    const row = { _id: new Types.ObjectId(), createdAt: new Date(), updatedAt: new Date(), ...doc };
    state.createdAssets.push(row);
    return { ...row, toObject: () => ({ ...row }) };
});
mock.method(UserMediaLibraryItemSchema, 'create', async (doc: Record<string, unknown>) => {
    const row = { _id: new Types.ObjectId(), createdAt: new Date(), updatedAt: new Date(), ...doc };
    return { ...row, toObject: () => ({ ...row }) };
});
const warnings: unknown[][] = [];
mock.method(console, 'warn', (...args: unknown[]) => { warnings.push(args); });
const errors: unknown[][] = [];
mock.method(console, 'error', (...args: unknown[]) => { errors.push(args); });

const express = (await import('express')).default;
const app = express();
app.use(express.json());
app.use('/triggers', triggerRoute);
const server = app.listen(0, '127.0.0.1');
await new Promise((resolve) => server.once('listening', resolve));
const base = `http://127.0.0.1:${(server.address() as AddressInfo).port}/triggers`;
after(() => { server.close(); });

beforeEach(() => {
    harnessState.user = { id: CHANNEL, login: 'chan', display_name: 'Chan' };
    state.probeCalls = []; state.classifyCalls = []; state.uploads = []; state.deletedKeys = []; state.failingKeys = []; state.createdAssets = [];
    state.thumbnailsScheduled = []; state.failUploadFor = null;
    state.probe = async () => ({ formatName: 'mov,mp4,m4a,3gp,3g2,mj2', container: 'mp4', vcodec: 'h264', width: 1920, height: 1080, fps: 60, probedAt: new Date() });
    state.classify = () => ({ status: 'pending', reasons: ['fps'], copies: [{ kind: 'h264', remux: false }] });
    warnings.length = 0; errors.length = 0;
});

async function upload(fileName: string, type: string, bytes = 2048, name = 'Moon_clip') {
    const form = new FormData();
    form.append('name', name);
    form.append('trigger', new Blob([new Uint8Array(bytes)], { type }), fileName);
    const response = await fetch(`${base}/library/${CHANNEL}/upload`, { method: 'POST', body: form });
    return { status: response.status, body: await response.json() as any };
}

test('upload: probe ok → probe + optimize stored, response carries the summary only', async () => {
    const res = await upload('clip.mp4', 'video/mp4', 4096);
    assert.equal(res.status, 201);
    assert.equal(state.probeCalls.length, 1);
    assert.deepEqual(state.probeCalls[0].options, { timeoutMs: 10_000, mimeType: 'video/mp4', fileName: 'clip.mp4' });
    assert.deepEqual(state.classifyCalls, [{ mimeType: 'video/mp4', mediaType: 'video' }]);
    const asset = state.createdAssets[0] as any;
    assert.equal(asset.probe.container, 'mp4');
    assert.deepEqual({ ...asset.optimize, updatedAt: undefined },
        { status: 'pending', version: 1, reasons: ['fps'], attempts: 0, pendingKeys: [], failedKinds: [], updatedAt: undefined });
    assert(asset.optimize.updatedAt instanceof Date);
    assert.deepEqual(res.body.data.asset.optimize, { status: 'pending', reasons: ['fps'], originalBytes: 4096 });
    assert.equal(res.body.data.asset.probe, undefined);
    assert.equal(res.body.data.asset.variants, undefined);
    assert.deepEqual(state.uploads.map((upload) => upload.mimeType), ['video/mp4']);
});

test('upload: a probe timeout, error or classification failure never fails the upload (pending without probe)', async () => {
    for (const failure of ['timeout', 'unsupported', 'invalid', 'classify'] as const) {
        state.createdAssets = [];
        if (failure === 'classify') {
            state.classify = () => { throw new Error('classifyMedia not implemented yet'); };
        } else {
            state.probe = async () => { throw new FakeMediaProbeError(failure, `probe ${failure}`); };
        }
        const res = await upload('clip.mp4', 'video/mp4');
        assert.equal(res.status, 201, failure);
        const asset = state.createdAssets[0] as any;
        assert.equal('probe' in asset, false, failure);
        assert.equal(asset.optimize.status, 'pending', failure);
        assert.deepEqual(asset.optimize.reasons, [], failure);
        assert.deepEqual(res.body.data.asset.optimize, { status: 'pending', reasons: [], originalBytes: 2048 }, failure);
    }
    assert(warnings.some((line) => line[0] === 'media: upload probe failed' && line[1] === 'timeout'));
});

test('upload: audio is skipped without probing; skipped classification is stored as skipped', async () => {
    let res = await upload('ding.mp3', 'audio/mpeg');
    assert.equal(res.status, 201);
    assert.equal(state.probeCalls.length, 0);
    assert.deepEqual([(state.createdAssets[0] as any).optimize.status, (state.createdAssets[0] as any).optimize.reasons], ['skipped', ['audio']]);
    assert.deepEqual(res.body.data.asset.optimize, { status: 'skipped', reasons: ['audio'], originalBytes: 2048 });

    state.classify = () => ({ status: 'skipped', reasons: [], copies: [] });
    res = await upload('small.webm', 'video/webm');
    assert.deepEqual(res.body.data.asset.optimize.status, 'skipped');
    assert.equal((state.createdAssets[1] as any).probe.container, 'mp4');
});

test('upload: iPhone MOV (video/quicktime) is accepted and probed', async () => {
    state.probe = async () => ({ formatName: 'mov,mp4,m4a,3gp,3g2,mj2', container: 'mov', vcodec: 'hevc', probedAt: new Date() });
    const res = await upload('IMG_0001.MOV', 'video/quicktime');
    assert.equal(res.status, 201);
    assert.deepEqual(state.uploads.map((upload) => upload.mimeType), ['video/quicktime']);
    assert.equal(res.body.data.asset.mediaType, 'video');
    assert.equal(res.body.data.asset.extension, 'mov');
});

test('upload: an octet-stream .mov is kept only when the probe recognizes a video, stored as video/quicktime', async () => {
    state.probe = async () => ({ formatName: 'mov,mp4,m4a,3gp,3g2,mj2', container: 'mov', vcodec: 'hevc', probedAt: new Date() });
    let res = await upload('IMG_0002.MOV', 'application/octet-stream');
    assert.equal(res.status, 201);
    assert.deepEqual(state.probeCalls[0].options, { timeoutMs: 10_000, mimeType: 'application/octet-stream', fileName: 'IMG_0002.MOV' });
    assert.equal(state.probeCalls.length, 1, 'the identification probe is reused, not run twice');
    assert.deepEqual(state.uploads.map((upload) => upload.mimeType), ['video/quicktime']);
    assert.deepEqual([res.body.data.asset.mimeType, res.body.data.asset.mediaType], ['video/quicktime', 'video']);
    assert.deepEqual(state.classifyCalls, [{ mimeType: 'video/quicktime', mediaType: 'video' }]);

    // Recognized, but classification failed: still kept (pending without probe), not refused.
    state.uploads = []; state.createdAssets = [];
    state.classify = () => { throw new Error('classifyMedia not implemented yet'); };
    res = await upload('IMG_0003.MOV', 'application/octet-stream');
    assert.equal(res.status, 201);
    assert.deepEqual([(state.createdAssets[0] as any).optimize.status, 'probe' in state.createdAssets[0]], ['pending', false]);

    // Not a video after all, or not readable: refused before anything is stored.
    for (const probe of [
        async () => ({ formatName: 'png_pipe', container: 'image', vcodec: 'png', probedAt: new Date() }),
        async () => ({ formatName: 'mov,mp4,m4a,3gp,3g2,mj2', container: 'mp4', acodec: 'aac', probedAt: new Date() }),
        async () => { throw new FakeMediaProbeError('unsupported', 'Unsupported media container'); },
        async () => { throw new FakeMediaProbeError('timeout', 'slow'); }
    ]) {
        state.uploads = []; state.createdAssets = [];
        state.probe = probe;
        res = await upload('fake.mov', 'application/octet-stream');
        assert.deepEqual([res.status, res.body.message], [400, 'Unsupported media type']);
        assert.equal(state.uploads.length, 0);
        assert.equal(state.createdAssets.length, 0);
    }
});

test('upload: HEIC/HEIF stay refused and are never probed', async () => {
    for (const [fileName, type] of [['IMG_0003.HEIC', 'image/heic'], ['IMG_0004.heif', 'image/heif'], ['IMG_0005.HEIC', 'application/octet-stream']]) {
        const res = await upload(fileName, type);
        assert.deepEqual([res.status, res.body.message], [400, 'No file uploaded or file type not allowed'], fileName);
    }
    assert.equal(state.probeCalls.length, 0);
    assert.equal(state.uploads.length, 0);
});

test('upload: at most two probes run at once in the process', async () => {
    let active = 0, peak = 0;
    state.probe = async () => {
        active += 1; peak = Math.max(peak, active);
        await new Promise((resolve) => setTimeout(resolve, 40));
        active -= 1;
        return { formatName: 'mov,mp4,m4a,3gp,3g2,mj2', container: 'mp4', vcodec: 'h264', probedAt: new Date() };
    };
    const results = await Promise.all([1, 2, 3, 4, 5].map((n) => upload(`clip${n}.mp4`, 'video/mp4', 1024, `Clip_${n}`)));
    assert.deepEqual(results.map((res) => res.status), [201, 201, 201, 201, 201]);
    assert.equal(state.probeCalls.length, 5);
    assert.equal(peak, 2);
});

test('public catalog rows are explicitly projected: no probe, optimize, copies, keys or errors', async () => {
    let selected: unknown;
    const row = {
        _id: new Types.ObjectId(), ownerUserID: 'u', ownerChannelID: '9', ownerChannelName: 'Other', uploadedByUserID: 'u', originalName: 'x.mp4',
        displayName: 'Moon', fileName: 'f.mp4', extension: 'mp4', mimeType: 'video/mp4', mediaType: 'video', bytes: 10, bucket: 'b', s3Key: 'library/video/f.mp4',
        storageUrl: 'https://s3.invalid/library/video/f.mp4', proxyPath: null, scope: 'public', marketplaceStatus: 'published', thumbnailLastError: 'boom',
        probe: { container: 'mp4' }, optimize: { status: 'failed', lastError: 'ffmpeg exploded', pendingKeys: ['library/video/opt/zz-h264.mp4'] },
        variants: [{ kind: 'h264', s3Key: 'library/video/opt/aa-h264.mp4' }], createdAt: new Date(), updatedAt: new Date()
    };
    const findMock = mock.method(MediaAssetSchema, 'find', () => {
        const chain = { select: (fields: unknown) => { selected = fields; return chain; }, sort: () => chain, skip: () => chain, limit: () => chain, lean: async () => [row] };
        return chain;
    });
    const countMock = mock.method(MediaAssetSchema, 'countDocuments', async () => 1);
    try {
        const response = await fetch(`${base}/assets/public`);
        const body = await response.json() as any;
        assert.equal(response.status, 200);
        assert.deepEqual(Object.keys(body.data[0]).sort(), ['_id', 'bytes', 'createdAt', 'displayName', 'extension', 'fileName', 'marketplaceStatus', 'mediaType',
            'mimeType', 'ownerChannelID', 'ownerChannelName', 'playbackUrl', 'proxyPath', 'scope', 'storageUrl', 'updatedAt']);
        assert.match(body.data[0].playbackUrl, /^https:\/\/api\.domdimabot\.com\/media\/[0-9a-f]{24}\?k=/);
        for (const secret of ['opt/', 'ffmpeg', 'boom', 'ownerUserID', 'bucket']) assert(!JSON.stringify(body).includes(secret), secret);
        assert.equal(typeof selected, 'string');
        for (const field of ['probe', 'optimize', 'variants', 's3Key']) assert(!String(selected).split(' ').includes(field), field);
    } finally {
        findMock.mock.restore(); countMock.mock.restore();
    }
});

test('library list: asset.optimize is the summary (done with savings)', async () => {
    const assetID = new Types.ObjectId();
    const item = { _id: new Types.ObjectId(), assetID, relationType: 'owner_upload', localAlias: null, quotaBytesCharged: 29_000_000, assetScope: 'private',
        mediaType: 'video', isActive: true, createdAt: new Date(), updatedAt: new Date() };
    const asset = { _id: assetID, ownerChannelID: CHANNEL, ownerChannelName: 'Chan', displayName: 'Moon', fileName: 'f.mp4', extension: 'mp4', mimeType: 'video/mp4',
        mediaType: 'video', bytes: 29_000_000, storageUrl: 'https://s3.invalid/1001/triggers/f.mp4', proxyPath: null, scope: 'private', marketplaceStatus: 'not_listed',
        optimize: { status: 'done', reasons: ['bitrate'], lastError: 'x', pendingKeys: [] },
        variants: [{ kind: 'h264', remux: false, s3Key: '1001/triggers/opt/aa-h264.mp4', mimeType: 'video/mp4', bytes: 11_800_000, version: 1, createdAt: new Date() }],
        createdAt: new Date(), updatedAt: new Date() };
    const itemsMock = mock.method(UserMediaLibraryItemSchema, 'find', () => ({ sort: () => ({ lean: async () => [item] }) }));
    const assetsMock = mock.method(MediaAssetSchema, 'find', () => ({ lean: async () => [asset] }));
    try {
        const response = await fetch(`${base}/library/${CHANNEL}`);
        const body = await response.json() as any;
        assert.equal(response.status, 200);
        assert.deepEqual(body.data[0].asset.optimize, { status: 'done', reasons: ['bitrate'], originalBytes: 29_000_000, optimizedBytes: 11_800_000 });
        assert(!JSON.stringify(body).includes('opt/aa-h264'));
    } finally {
        itemsMock.mock.restore(); assetsMock.mock.restore();
    }
});

function deleteFixtures(options: {
    scope: 'private' | 'public'; dimafxInUse?: boolean; triggerInUse?: boolean; deletedRow?: Record<string, unknown> | null;
    /** The asset was already tombstoned by an earlier attempt (no longer found live). */
    assetGone?: boolean;
    /** The asset tombstone write fails (e.g. the database is unreachable). */
    tombstoneFails?: boolean;
    /** Other active library items of the asset before this one is hidden (default 0). */
    othersBefore?: number;
    /** Active library items of the asset once this one is hidden (default 0); a concurrent delete can drop it to 0. */
    activeAfter?: number;
    /** Another live parent still links the same thumbnail. */
    thumbnailShared?: boolean;
}) {
    const assetID = new Types.ObjectId(), thumbID = new Types.ObjectId(), itemID = new Types.ObjectId();
    const calls = { saves: 0, tombstones: [] as Array<Record<string, unknown>>, tombstoneUpdates: [] as unknown[], updateOne: [] as unknown[], dimafxFilter: null as unknown,
        order: [] as string[], countFilters: [] as Array<Record<string, unknown>>, thumbnailChecks: [] as Array<Record<string, unknown>> };
    const asset = { _id: assetID, ownerChannelID: CHANNEL, ownerChannelName: 'Chan', displayName: 'Moon', fileName: 'f.mp4', extension: 'mp4', mimeType: 'video/mp4',
        mediaType: 'video', bytes: 10, s3Key: `${CHANNEL}/triggers/f.mp4`, storageUrl: '', proxyPath: null, scope: options.scope, marketplaceStatus: 'not_listed',
        thumbnailAssetID: thumbID, createdAt: new Date(), updatedAt: new Date() };
    // What the database holds by delete time: a copy and pending key published after the route first read the asset.
    const deletedRow = options.deletedRow === undefined ? { ...asset,
        variants: [{ kind: 'h264', s3Key: `${CHANNEL}/triggers/opt/aa-h264.mp4` }, { kind: 'vp9', s3Key: `${CHANNEL}/triggers/opt/bb-vp9.webm` }],
        optimize: { status: 'running', pendingKeys: [`${CHANNEL}/triggers/opt/cc-hevc.mp4`] } } : options.deletedRow;
    const item = { _id: itemID, assetID, relationType: 'owner_upload', localAlias: null, quotaBytesCharged: 10, assetScope: options.scope, mediaType: 'video',
        isActive: true, deletedAt: null as Date | null, createdAt: new Date(), updatedAt: new Date(),
        async save() { calls.saves += 1; calls.order.push('item hidden'); }, toObject() { const { save: _s, toObject: _t, ...rest } = this; return rest; } };
    const mocks = [
        mock.method(UserMediaLibraryItemSchema, 'findOne', async () => item),
        mock.method(MediaAssetSchema, 'findOne', async () => (options.assetGone ? null : { ...asset, toObject: () => ({ ...asset }) })),
        mock.method(TriggerSchema, 'exists', async () => options.triggerInUse ? { _id: 'trigger' } : null),
        mock.method(ChannelExtensionItemSchema, 'exists', async (filter: unknown) => { calls.dimafxFilter = filter; return options.dimafxInUse ? { _id: 'fx' } : null; }),
        mock.method(UserMediaLibraryItemSchema, 'countDocuments', async (filter: Record<string, unknown>) => {
            calls.countFilters.push(filter);
            return '_id' in filter ? options.othersBefore ?? 0 : options.activeAfter ?? 0;
        }),
        mock.method(MediaAssetSchema, 'exists', async (filter: Record<string, unknown>) => {
            calls.thumbnailChecks.push(filter);
            return options.thumbnailShared ? { _id: new Types.ObjectId() } : null;
        }),
        mock.method(MediaAssetSchema, 'updateOne', async (...args: unknown[]) => { calls.updateOne.push(args); return { matchedCount: 1 }; }),
        // Rows as Mongo's tombstone pipeline returns them: deletion.keys computed from the row at delete time.
        mock.method(MediaAssetSchema, 'findOneAndUpdate', (filter: Record<string, unknown>, update: unknown) => {
            calls.tombstones.push(filter);
            calls.tombstoneUpdates.push(update);
            const isThumb = String(filter._id) === String(thumbID);
            if (!isThumb) calls.order.push('asset tombstoned');
            const row = isThumb ? { _id: thumbID, scope: 'system', s3Key: 'library/thumbnails/0123abcd.jpg' } : deletedRow;
            return { lean: async () => {
                if (!isThumb && options.tombstoneFails) throw new Error('database unreachable');
                return row ? { ...row, deletedAt: new Date(), deletion: { requestedAt: new Date(), keys: mediaAssetStorageKeys(row) } } : null;
            } };
        })
    ];
    return { assetID, thumbID, itemID, calls, restore: () => mocks.forEach((m) => m.mock.restore()) };
}

async function deleteItem(itemID: Types.ObjectId) {
    const response = await fetch(`${base}/library/${CHANNEL}/${itemID}`, { method: 'DELETE' });
    return { status: response.status, body: await response.json() as any };
}

test('delete: refused while a DimaFX item (not deleted) uses the asset; nothing is removed', async () => {
    const fixture = deleteFixtures({ scope: 'private', dimafxInUse: true });
    try {
        const res = await deleteItem(fixture.itemID);
        assert.deepEqual(res, { status: 400, body: { error: true, message: 'Media is in use by one or more DimaFX items', status: 400 } });
        assert.deepEqual(fixture.calls.dimafxFilter, { channelID: CHANNEL, assetID: fixture.assetID, deletedAt: null });
        assert.equal(fixture.calls.saves, 0);
        assert.equal(fixture.calls.tombstones.length, 0);
        assert.equal(state.deletedKeys.length, 0);
    } finally { fixture.restore(); }
});

test('delete: a trigger in use is still refused first', async () => {
    const fixture = deleteFixtures({ scope: 'private', triggerInUse: true });
    try {
        const res = await deleteItem(fixture.itemID);
        assert.deepEqual([res.status, res.body.message], [400, 'Media is in use by one or more triggers']);
        assert.equal(fixture.calls.tombstones.length, 0);
    } finally { fixture.restore(); }
});

test('delete: last private reference → atomic tombstone, then original + copies + pending keys + thumbnail (object and row) deleted at once', async () => {
    const fixture = deleteFixtures({ scope: 'private' });
    state.failingKeys = [`${CHANNEL}/triggers/opt/bb-vp9.webm`];
    try {
        const res = await deleteItem(fixture.itemID);
        assert.equal(res.status, 200);
        assert.equal(fixture.calls.saves, 1);
        assert.deepEqual(fixture.calls.order, ['asset tombstoned', 'item hidden'], 'the tombstone exists before the library item is hidden');
        assert.deepEqual(fixture.calls.countFilters, [{ assetID: fixture.assetID, _id: { $ne: fixture.itemID }, isActive: true, deletedAt: null }],
            'other active library items of the asset (this one is hidden afterwards)');
        assert.deepEqual(fixture.calls.tombstones.map((filter) => ({ ...filter, _id: String(filter._id) })), [
            { _id: String(fixture.assetID), scope: 'private', deletedAt: null },
            { _id: String(fixture.thumbID), scope: 'system', deletedAt: null }
        ]);
        assert.deepEqual(fixture.calls.thumbnailChecks, [{ _id: { $ne: fixture.assetID }, thumbnailAssetID: fixture.thumbID, deletedAt: null }],
            'the thumbnail goes only when no other live parent links it');
        assert(fixture.calls.tombstoneUpdates.every((update) => Array.isArray(update)), 'tombstones are update pipelines, never a hard delete');
        // The thumbnail key joins the parent's deletion.keys for the sweeper.
        const merged = fixture.calls.updateOne.find((args) => JSON.stringify(args).includes('$addToSet')) as [Record<string, unknown>, unknown];
        assert.deepEqual(merged[1], { $addToSet: { 'deletion.keys': { $each: ['library/thumbnails/0123abcd.jpg'] } } });
        assert.deepEqual(state.deletedKeys, [[
            `${CHANNEL}/triggers/f.mp4`, `${CHANNEL}/triggers/opt/aa-h264.mp4`, `${CHANNEL}/triggers/opt/bb-vp9.webm`,
            `${CHANNEL}/triggers/opt/cc-hevc.mp4`, 'library/thumbnails/0123abcd.jpg'
        ]]);
        assert(errors.some((line) => line[0] === 'media: storage delete failed' && JSON.stringify(line[2]) === JSON.stringify([`${CHANNEL}/triggers/opt/bb-vp9.webm`])),
            'failed keys are logged');
    } finally { fixture.restore(); }
});

test('delete: a row already gone (or promoted meanwhile) deletes no storage; the live-only count update is harmless', async () => {
    const fixture = deleteFixtures({ scope: 'private', deletedRow: null });
    try {
        assert.equal((await deleteItem(fixture.itemID)).status, 200);
        assert.equal(fixture.calls.tombstones.length, 2, 'tried before the hide and again after it (nothing matched either time)');
        assert.equal(state.deletedKeys.length, 0);
        assert.deepEqual(fixture.calls.countFilters.at(-1), { assetID: fixture.assetID, isActive: true, deletedAt: null }, 'counted after the hide');
        assert.deepEqual(fixture.calls.updateOne, [[{ _id: fixture.assetID, deletedAt: null }, { $set: { libraryCount: 0 } }]]);
    } finally { fixture.restore(); }
});

test('delete: libraryCount is counted after the hide; a concurrent delete that left no reference tombstones the asset then', async () => {
    // Another active reference when this delete started, still there afterwards: count only.
    const kept = deleteFixtures({ scope: 'private', othersBefore: 1, activeAfter: 1 });
    try {
        assert.equal((await deleteItem(kept.itemID)).status, 200);
        assert.deepEqual(kept.calls.order, ['item hidden']);
        assert.deepEqual(kept.calls.countFilters, [
            { assetID: kept.assetID, _id: { $ne: kept.itemID }, isActive: true, deletedAt: null },
            { assetID: kept.assetID, isActive: true, deletedAt: null }
        ]);
        assert.deepEqual(kept.calls.updateOne, [[{ _id: kept.assetID, deletedAt: null }, { $set: { libraryCount: 1 } }]]);
        assert.equal(state.deletedKeys.length, 0);
    } finally { kept.restore(); }

    // The other reference was deleted at the same time (another channel, another lock): the last one tombstones.
    const raced = deleteFixtures({ scope: 'private', othersBefore: 1, activeAfter: 0 });
    try {
        assert.equal((await deleteItem(raced.itemID)).status, 200);
        assert.deepEqual(raced.calls.order, ['item hidden', 'asset tombstoned']);
        assert.equal(raced.calls.updateOne.filter((args) => JSON.stringify(args).includes('libraryCount')).length, 0, 'no count on a tombstoned row');
        assert.equal(state.deletedKeys.length, 1);
        assert(state.deletedKeys[0].includes(`${CHANNEL}/triggers/f.mp4`));
    } finally { raced.restore(); }
});

test('delete: a thumbnail another live parent still links is kept (only the parent is tombstoned)', async () => {
    const fixture = deleteFixtures({ scope: 'private', thumbnailShared: true });
    try {
        assert.equal((await deleteItem(fixture.itemID)).status, 200);
        assert.deepEqual(fixture.calls.tombstones.map((filter) => String(filter._id)), [String(fixture.assetID)]);
        assert(!state.deletedKeys[0].includes('library/thumbnails/0123abcd.jpg'));
        assert(!fixture.calls.updateOne.some((args) => JSON.stringify(args).includes('$addToSet')));
    } finally { fixture.restore(); }
});

test('delete: a failed tombstone leaves the library item listed; the retry (asset already tombstoned) finishes the removal', async () => {
    const failing = deleteFixtures({ scope: 'private', tombstoneFails: true });
    try {
        const res = await deleteItem(failing.itemID);
        assert.equal(res.status, 500);
        assert.deepEqual(failing.calls.order, ['asset tombstoned'], 'the library item was not hidden');
        assert.equal(failing.calls.saves, 0);
    } finally { failing.restore(); }

    // Retried after the tombstone committed (lost reply, or the API stopped before hiding the item).
    const retry = deleteFixtures({ scope: 'private', assetGone: true });
    try {
        const res = await deleteItem(retry.itemID);
        assert.deepEqual([res.status, res.body.message], [200, 'Library item removed successfully']);
        assert.deepEqual(retry.calls.order, ['item hidden']);
        assert.equal(retry.calls.tombstones.length, 0);
        assert.equal(retry.calls.updateOne.length, 0);
        assert.equal(state.deletedKeys.length, 0, 'the tombstone already owns the storage keys (sweeper)');
    } finally { retry.restore(); }
});

test('delete: a public asset is never deleted, only its library count changes', async () => {
    const fixture = deleteFixtures({ scope: 'public', activeAfter: 0 });
    try {
        assert.equal((await deleteItem(fixture.itemID)).status, 200);
        assert.equal(fixture.calls.tombstones.length, 0);
        assert.equal(state.deletedKeys.length, 0);
        assert.deepEqual(fixture.calls.countFilters, [{ assetID: fixture.assetID, isActive: true, deletedAt: null }]);
        assert.deepEqual(fixture.calls.updateOne, [[{ _id: fixture.assetID, deletedAt: null }, { $set: { libraryCount: 0 } }]]);
    } finally { fixture.restore(); }
});

test('upload: a thumbnail is scheduled only for decodable inputs; audio, refused and too-large ones are stored as skipped', async () => {
    let res = await upload('clip.mp4', 'video/mp4');
    assert.equal(res.status, 201);
    assert.deepEqual(state.thumbnailsScheduled, [String((state.createdAssets[0] as any)._id)]);
    assert.equal((state.createdAssets[0] as any).thumbnailStatus, 'pending');

    for (const [fileName, type, reasons] of [
        ['huge.mp4', 'video/mp4', ['too_large']],
        ['odd.webm', 'video/webm', ['unsupported']],
        ['ding.mp3', 'audio/mpeg', null]
    ] as const) {
        state.thumbnailsScheduled = []; state.createdAssets = [];
        if (reasons) state.classify = () => ({ status: 'skipped', reasons, copies: [] });
        res = await upload(fileName, type);
        assert.equal(res.status, 201, fileName);
        assert.deepEqual(state.thumbnailsScheduled, [], fileName);
        assert.equal((state.createdAssets[0] as any).thumbnailStatus, 'skipped', fileName);
    }
});

test('upload: when S3 fails, a running probe finishes before the temp file is removed', async () => {
    const { access } = await import('node:fs/promises');
    const seen: boolean[] = [];
    state.failUploadFor = 'Broken_clip';
    state.probe = async (path) => {
        await new Promise((resolve) => setTimeout(resolve, 60));
        seen.push(await access(path).then(() => true, () => false));
        return { formatName: 'mov,mp4,m4a,3gp,3g2,mj2', container: 'mp4', vcodec: 'h264', probedAt: new Date() };
    };
    const res = await upload('clip.mp4', 'video/mp4', 2048, 'Broken_clip');
    assert.deepEqual([res.status, res.body.message], [500, 'Internal server error']);
    for (let i = 0; i < 200 && seen.length === 0; i += 1) await new Promise((resolve) => setTimeout(resolve, 5));
    assert.deepEqual(seen, [true], 'the probe still read its file when it finished');
    assert.equal(state.createdAssets.length, 0);
});

test('upload: when S3 fails, a probe still waiting in the queue is cancelled and never runs', async () => {
    let release!: () => void;
    const gate = new Promise<void>((resolve) => { release = resolve; });
    let running = 0;
    state.probe = async () => {
        running += 1;
        await gate;
        return { formatName: 'mov,mp4,m4a,3gp,3g2,mj2', container: 'mp4', vcodec: 'h264', probedAt: new Date() };
    };
    // Two uploads hold both probe slots.
    const busy = [upload('a.mp4', 'video/mp4', 1024, 'Busy_a'), upload('b.mp4', 'video/mp4', 1024, 'Busy_b')];
    try {
        for (let i = 0; i < 200 && running < 2; i += 1) await new Promise((resolve) => setTimeout(resolve, 5));
        assert.equal(running, 2);

        state.failUploadFor = 'Broken_clip';
        const failed = await upload('c.mp4', 'video/mp4', 1024, 'Broken_clip');
        assert.equal(failed.status, 500);
    } finally {
        release();
    }
    assert.deepEqual((await Promise.all(busy)).map((res) => res.status), [201, 201]);
    await new Promise((resolve) => setTimeout(resolve, 20));
    assert.equal(state.probeCalls.length, 2, 'the cancelled probe never started');
});

test('promote to public is one atomic update on a live private asset (a concurrent delete wins or loses cleanly)', async () => {
    const assetID = new Types.ObjectId(), itemID = new Types.ObjectId();
    const item = { _id: itemID, assetID, relationType: 'owner_upload', localAlias: null, quotaBytesCharged: 10, assetScope: 'private', mediaType: 'video',
        isActive: true, deletedAt: null, createdAt: new Date(), updatedAt: new Date(),
        async save() { /* stored */ }, toObject() { const { save: _s, toObject: _t, ...rest } = this; return rest; } };
    const asset = { _id: assetID, ownerChannelID: CHANNEL, ownerChannelName: 'Chan', displayName: 'Moon', fileName: 'f.mp4', extension: 'mp4', mimeType: 'video/mp4',
        mediaType: 'video', bytes: 10, storageUrl: '', proxyPath: null, scope: 'public', marketplaceStatus: 'published', createdAt: new Date(), updatedAt: new Date() };
    let row: typeof asset | null = asset;
    let live = true;
    const filters: unknown[] = [];
    const mocks = [
        mock.method(UserMediaLibraryItemSchema, 'findOne', async () => item),
        mock.method(MediaAssetSchema, 'findOneAndUpdate', async (filter: unknown, update: unknown, options: unknown) => {
            filters.push([filter, update, options]);
            return row ? { ...row, toObject: () => ({ ...row }) } : null;
        }),
        mock.method(MediaAssetSchema, 'exists', async () => (live ? { _id: assetID } : null))
    ];
    const promote = async () => {
        item.assetScope = 'private';
        const response = await fetch(`${base}/library/${CHANNEL}/${itemID}/scope`, {
            method: 'PATCH', headers: { 'content-type': 'application/json' }, body: JSON.stringify({ scope: 'public' })
        });
        return { status: response.status, body: await response.json() as any };
    };
    try {
        assert.equal((await promote()).status, 200);
        assert.deepEqual(filters[0], [{ _id: assetID, scope: 'private', deletedAt: null }, { $set: { scope: 'public', marketplaceStatus: 'published' } }, { new: true }]);

        row = null;
        assert.deepEqual([(await promote()).status], [400], 'live but no longer private');
        live = false;
        assert.deepEqual([(await promote()).status], [404], 'deleted meanwhile');

        // Runs under the channel media lock: nothing is read or written while a library delete holds it.
        row = asset; live = true; filters.length = 0;
        let release!: () => void;
        const held = withTriggerMediaLock(CHANNEL, () => new Promise<void>((resolve) => { release = resolve; }));
        try {
            const waiting = promote();
            await new Promise((resolve) => setTimeout(resolve, 100));
            assert.equal(filters.length, 0, 'no promotion while the lock is held');
            release();
            await held;
            assert.equal((await waiting).status, 200);
            assert.equal(filters.length, 1);
        } finally { release(); }
    } finally {
        mocks.forEach((m) => m.mock.restore());
    }
});

test('upload probe: a queued probe whose wait gave up never starts, even when its slot opens at the deadline instant', async (t) => {
    let release!: () => void;
    const gate = new Promise<void>((resolve) => { release = resolve; });
    state.probe = async () => { await gate; return { formatName: 'mov,mp4,m4a,3gp,3g2,mj2', container: 'mp4', vcodec: 'h264', probedAt: new Date() }; };
    t.mock.timers.enable({ apis: ['setTimeout', 'Date'], now: 1_000_000 });
    const flush = async () => { for (let i = 0; i < 50; i += 1) await Promise.resolve(); };
    const options = { mimeType: 'video/mp4', fileName: 'clip.mp4' };
    const signal = new AbortController().signal;
    const busy = [probeUploadFile('/tmp/a', options, signal), probeUploadFile('/tmp/b', options, signal)];
    await flush();
    assert.equal(state.probeCalls.length, 2, 'both slots taken');
    const outcome = probeUploadFile('/tmp/c', options, signal).then(() => 'probed', (err: Error) => err.message);
    await flush();
    // The queue wait ends exactly at startBy: Date.now() is not yet past it, only the gaveUp flag stops the probe.
    t.mock.timers.tick(10_000);
    assert.equal(await outcome, 'Upload probe queue is busy');
    release();
    await Promise.all(busy);
    await flush();
    assert.deepEqual(state.probeCalls.map((call) => call.path), ['/tmp/a', '/tmp/b'], 'the given-up probe never started');
});
