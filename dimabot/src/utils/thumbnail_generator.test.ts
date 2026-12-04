/**
 * Thumbnail generator (MEDIA_OPTIMIZE.md → Untrusted input safety): skips refused/too-large/audio inputs, downloads by
 * key with a byte cap, probes the bytes before decoding, restricts ffmpeg's input, and publishes race-safely.
 */
import assert from 'node:assert/strict';
import { writeFile } from 'node:fs/promises';
import { Types } from 'mongoose';
import test, { beforeEach, mock } from 'node:test';

process.env.SECRET_KEY ??= 'a'.repeat(32);
const puts: string[] = [];
const deletedKeys: string[][] = [];
class S3DownloadTooLargeError extends Error {}
mock.module('./s3.js', { namedExports: {
    s3Client: { send: async (command: { input: { Key: string } }) => { puts.push(command.input.Key); return {}; } },
    BUCKET: 'bucket',
    getS3PublicObjectUrl: (key: string) => `https://s3.invalid/${key}`,
    uploadTriggerFileToS3: async () => '',
    deleteTriggerFileFromS3: async () => true,
    deleteS3Keys: async (keys: string[]) => { deletedKeys.push([...keys]); return []; },
    downloadS3ObjectToFile: async () => { throw new Error('replaced through thumbnailRuntime'); },
    uploadMediaVariantToS3: async () => undefined,
    S3DownloadTooLargeError
} });

const { MediaAssetSchema } = await import('../schemas/media_asset.schema.js');
const { MediaProbeError, MOV_FORMAT } = await import('../media_optimize/probe.js');
const { generateAndStoreThumbnail, thumbnailFfmpegArgs, thumbnailRuntime, thumbnailSkipReason, MAX_THUMBNAIL_INPUT_BYTES, MAX_THUMBNAIL_OUTPUT_BYTES,
    THUMBNAIL_SCALE_FILTER } = await import('./thumbnail_generator.js');
type Probe = Awaited<ReturnType<typeof thumbnailRuntime.probe>>;

const MP4_PROBE: Probe = { formatName: MOV_FORMAT, container: 'mp4', vcodec: 'h264', pixFmt: 'yuv420p', vprofile: 'High', width: 1280, height: 720,
    durationSec: 12, fps: 30, probedAt: new Date() };

interface ParentRow { deletedAt: Date | null; thumbnailAssetID: Types.ObjectId | null; thumbnailStatus: string }
const state = {
    parent: {} as Record<string, any>,
    row: { deletedAt: null, thumbnailAssetID: null, thumbnailStatus: 'pending' } as ParentRow,
    probe: MP4_PROBE as Probe | Error,
    download: null as Error | null,
    createFails: false,
    /** 'lost': the publish applies but its reply is lost (throws). 'error': it throws without applying. */
    publish: 'ok' as 'ok' | 'lost' | 'error',
    rereadFails: false,
    /** Hook between the parent's start and its publish (to race a second generation). */
    beforePublish: null as null | (() => Promise<void>),
    outputBytes: 512
};
const steps: string[] = [];
const created: Array<Record<string, any>> = [];
const updates: Array<{ filter: Record<string, unknown>; update: Record<string, any> }> = [];
const tombstoned: string[] = [];
const ffmpegCalls: string[][] = [];
const downloads: Array<{ key: string; destination: string; maxBytes: number }> = [];
const probes: string[] = [];

mock.method(thumbnailRuntime, 'download', async (key: string, destination: string, options: { maxBytes: number }) => {
    steps.push('download');
    downloads.push({ key, destination, maxBytes: options.maxBytes });
    if (state.download) throw state.download;
    await writeFile(destination, new Uint8Array(1024));
});
mock.method(thumbnailRuntime, 'probe', async (path: string) => {
    steps.push('probe');
    probes.push(path);
    if (state.probe instanceof Error) throw state.probe;
    return state.probe;
});
mock.method(thumbnailRuntime, 'runFfmpeg', async (args: string[]) => {
    steps.push('ffmpeg');
    ffmpegCalls.push(args);
    await writeFile(args.at(-1)!, new Uint8Array(state.outputBytes));
    return { stdout: '', stderr: '' };
});
mock.method(MediaAssetSchema, 'findOne', () => ({ lean: () => ({ exec: async () => (state.row.deletedAt ? null : { ...state.parent, ...state.row }) }) }));
mock.method(MediaAssetSchema, 'findById', () => ({ select: () => ({ lean: () => ({ exec: async () => {
    if (state.rereadFails) throw new Error('db down');
    return { thumbnailAssetID: state.row.thumbnailAssetID };
} }) }) }));
/** Mongo-like conditional update of the parent: `thumbnailAssetID: null` and `deletedAt: null` must still hold. */
function applyParentUpdate(filter: Record<string, unknown>, update: Record<string, any>): { matchedCount: number } {
    if ('deletedAt' in filter && state.row.deletedAt) return { matchedCount: 0 };
    if ('thumbnailAssetID' in filter && state.row.thumbnailAssetID) return { matchedCount: 0 };
    Object.assign(state.row, update.$set ?? {});
    return { matchedCount: 1 };
}
mock.method(MediaAssetSchema, 'updateOne', async (filter: Record<string, unknown>, update: Record<string, any>) => {
    updates.push({ filter, update });
    if (update.$set?.thumbnailStatus === 'ready') {
        if (state.beforePublish) { const hook = state.beforePublish; state.beforePublish = null; await hook(); }
        if (state.publish === 'error') throw new Error('write failed');
        const result = applyParentUpdate(filter, update);
        if (state.publish === 'lost') throw new Error('connection reset after the write');
        return result;
    }
    return applyParentUpdate(filter, update);
});
mock.method(MediaAssetSchema, 'create', async (doc: Record<string, unknown>) => {
    if (state.createFails) throw new Error('insert failed');
    const row = { _id: new Types.ObjectId(), ...doc };
    created.push(row);
    return row;
});
mock.method(MediaAssetSchema, 'findOneAndUpdate', (filter: Record<string, unknown>) => ({
    lean: async () => {
        tombstoned.push(String(filter._id));
        const row = created.find((entry) => String(entry._id) === String(filter._id));
        return row ? { ...row, deletion: { requestedAt: new Date(), keys: [row.s3Key] } } : null;
    }
}));
const errors: unknown[][] = [];
mock.method(console, 'error', (...args: unknown[]) => { errors.push(args); });

const parentID = () => state.parent._id as Types.ObjectId;
const statusUpdates = () => updates.map((entry) => entry.update.$set?.thumbnailStatus).filter(Boolean);

beforeEach(() => {
    state.parent = { _id: new Types.ObjectId(), mediaType: 'video', mimeType: 'video/mp4', extension: 'mp4', s3Key: '42/triggers/a.mp4',
        storageUrl: 'https://s3.invalid/42/triggers/a.mp4', originalName: 'a.mp4', displayName: 'A', fileName: 'a.mp4', ownerUserID: 'u',
        ownerChannelID: '42', ownerChannelName: 'Chan', uploadedByUserID: 'u', optimize: { status: 'pending', reasons: ['codec'] } };
    state.row = { deletedAt: null, thumbnailAssetID: null, thumbnailStatus: 'pending' };
    state.probe = MP4_PROBE; state.download = null; state.createFails = false; state.publish = 'ok'; state.rereadFails = false; state.beforePublish = null;
    state.outputBytes = 512;
    for (const list of [puts, deletedKeys, created, updates, tombstoned, ffmpegCalls, downloads, probes, steps, errors] as unknown[][]) list.length = 0;
});

test('skip reasons from stored state: audio, too large, refused; everything else is tried', () => {
    assert.equal(thumbnailSkipReason({ mediaType: 'audio' }), 'audio');
    assert.equal(thumbnailSkipReason({ mediaType: 'video', optimize: { reasons: ['too_large'] } }), 'too_large');
    assert.equal(thumbnailSkipReason({ mediaType: 'image', optimize: { reasons: ['unsupported'] } }), 'unsupported');
    assert.equal(thumbnailSkipReason({ mediaType: 'video', optimize: { reasons: ['codec', 'index'] } }), null);
    assert.equal(thumbnailSkipReason({ mediaType: 'gif' }), null);
    assert.equal(thumbnailSkipReason({ mediaType: 'video', optimize: null }), null);
});

test('ffmpeg input: no stdin, local files, the probed demuxer only, drefs off by the probed format (not the MIME), 2 threads, pixel cap', () => {
    const args = thumbnailFfmpegArgs(MP4_PROBE, true, '/w/input', '/w/thumb.jpg');
    const input = args.indexOf('-i');
    assert.deepEqual(args.slice(0, input + 2), ['-y', '-filter_threads', '1', '-ss', '00:00:01', '-nostdin', '-protocol_whitelist', 'file,pipe',
        '-format_whitelist', MOV_FORMAT, '-enable_drefs', '0', '-threads', '2', '-max_pixels', String(3840 * 2160), '-i', '/w/input']);
    // Output: one frame inside a 480×480 box (never upscaled), two encoder threads.
    assert.deepEqual(args.slice(input + 2), ['-frames:v', '1', '-vf', THUMBNAIL_SCALE_FILTER, '-threads', '2', '-q:v', '5', '/w/thumb.jpg']);

    // A file named and typed MP4 that probes as Matroska gets the Matroska demuxer and no MOV option.
    const webm = thumbnailFfmpegArgs({ formatName: 'matroska,webm', container: 'webm', durationSec: 1.5 }, true, '/w/input', '/w/out.jpg');
    assert(!webm.includes('-enable_drefs'));
    assert(!webm.includes('-ss'), 'a clip shorter than 2 s is captured from its first frame');
    assert.equal(webm[webm.indexOf('-format_whitelist') + 1], 'matroska,webm');

    const gif = thumbnailFfmpegArgs({ formatName: 'gif', container: 'gif' }, false, '/w/input', '/w/out.jpg');
    assert.equal(gif[gif.indexOf('-max_pixels') + 1], String(8192 ** 2));
    assert(!gif.includes('-ss') && !gif.includes('-enable_drefs'));
});

test('a live parent: download by key with the byte cap, probe of those bytes, then ffmpeg; published only on a parent without a thumbnail', async () => {
    await generateAndStoreThumbnail(parentID());
    assert.deepEqual(steps, ['download', 'probe', 'ffmpeg']);
    assert.deepEqual(downloads.map(({ key, maxBytes }) => [key, maxBytes]), [['42/triggers/a.mp4', MAX_THUMBNAIL_INPUT_BYTES]]);
    assert.equal(probes[0], downloads[0].destination);
    assert.equal(ffmpegCalls[0][ffmpegCalls[0].indexOf('-i') + 1], downloads[0].destination);
    assert.equal(created.length, 1);
    assert.equal(created[0].scope, 'system');
    assert.equal(created[0].thumbnailStatus, 'skipped', 'a thumbnail never gets a thumbnail');
    assert.deepEqual({ ...created[0].optimize, updatedAt: undefined },
        { status: 'skipped', version: 1, reasons: ['unsupported'], attempts: 0, pendingKeys: [], failedKinds: [], updatedAt: undefined });
    const publish = updates.find((entry) => entry.update.$set?.thumbnailStatus === 'ready')!;
    assert.deepEqual({ ...publish.filter, _id: String(publish.filter._id) }, { _id: String(parentID()), deletedAt: null, thumbnailAssetID: null });
    assert.equal(String(state.row.thumbnailAssetID), String(created[0]._id));
    assert.deepEqual([tombstoned, deletedKeys], [[], []]);
});

for (const [name, parent] of [
    ['audio', { mediaType: 'audio', mimeType: 'audio/mpeg' }],
    ['too large at upload', { optimize: { status: 'skipped', reasons: ['too_large'] } }],
    ['refused at upload', { optimize: { status: 'skipped', reasons: ['unsupported'] } }]
] as const) {
    test(`skipped without downloading or decoding: ${name}`, async () => {
        Object.assign(state.parent, parent);
        await generateAndStoreThumbnail(parentID());
        assert.deepEqual(steps, []);
        assert.deepEqual(statusUpdates(), ['skipped']);
        assert.deepEqual({ ...updates[0].filter, _id: String(updates[0].filter._id) }, { _id: String(parentID()), deletedAt: null, thumbnailAssetID: null });
    });
}

test('over the byte cap while downloading (with or without Content-Length): skipped, never decoded', async () => {
    state.download = new S3DownloadTooLargeError('S3 object exceeds its byte limit');
    await generateAndStoreThumbnail(parentID());
    assert.deepEqual(steps, ['download']);
    assert.deepEqual(statusUpdates(), ['pending', 'skipped']);
});

test('the fresh probe decides: refused, too large or undecodable bytes are skipped; a probe timeout is a failure to retry', async () => {
    state.probe = new MediaProbeError('unsupported', 'Unsupported media container');
    await generateAndStoreThumbnail(parentID());
    assert.deepEqual([steps, statusUpdates()], [['download', 'probe'], ['pending', 'skipped']]);

    for (const probe of [
        { ...MP4_PROBE, width: 7680, height: 4320 },
        { formatName: 'webp_pipe', container: 'image' as const, vcodec: 'webp', width: 400, height: 400, animated: true, probedAt: new Date() },
        { formatName: MOV_FORMAT, container: 'mp4' as const, acodec: 'aac', probedAt: new Date() }
    ]) {
        steps.length = 0; updates.length = 0; state.row.thumbnailStatus = 'pending';
        state.probe = probe;
        await generateAndStoreThumbnail(parentID());
        assert.deepEqual([steps, statusUpdates()], [['download', 'probe'], ['pending', 'skipped']], JSON.stringify(probe));
    }

    steps.length = 0; updates.length = 0;
    state.probe = new MediaProbeError('timeout', 'ffprobe timed out');
    await generateAndStoreThumbnail(parentID());
    assert.deepEqual([steps, statusUpdates()], [['download', 'probe'], ['pending', 'failed']]);
});

test('two concurrent generations: one publishes, the other removes only its own object and row', async () => {
    const first = generateAndStoreThumbnail(parentID());
    const second = generateAndStoreThumbnail(parentID());
    await Promise.all([first, second]);
    assert.equal(created.length, 2);
    const winner = String(state.row.thumbnailAssetID);
    const loser = created.find((row) => String(row._id) !== winner)!;
    assert(created.some((row) => String(row._id) === winner));
    assert.deepEqual(tombstoned, [String(loser._id)]);
    assert.deepEqual(deletedKeys, [[loser.s3Key]]);
    assert.equal(state.row.thumbnailStatus, 'ready');
});

test('a lost publish reply keeps the committed thumbnail', async () => {
    state.publish = 'lost';
    await generateAndStoreThumbnail(parentID());
    assert.equal(String(state.row.thumbnailAssetID), String(created[0]._id));
    assert.deepEqual([tombstoned, deletedKeys], [[], []]);
    assert.equal(state.row.thumbnailStatus, 'ready');
});

test('a failed publish whose re-read also fails keeps the thumbnail (unknown is never deleted)', async () => {
    state.publish = 'error';
    state.rereadFails = true;
    await generateAndStoreThumbnail(parentID());
    assert.deepEqual([tombstoned, deletedKeys], [[], []]);
    assert(errors.some((line) => String(line[0]).includes('keeping the thumbnail')));
});

test('a failed publish on a parent without this thumbnail removes it', async () => {
    state.publish = 'error';
    await generateAndStoreThumbnail(parentID());
    assert.deepEqual(tombstoned, [String(created[0]._id)]);
    assert.deepEqual(deletedKeys, [[created[0].s3Key]]);
});

test('a parent deleted while the thumbnail was made: the new row and object are removed, nothing is marked', async () => {
    state.beforePublish = async () => { state.row.deletedAt = new Date(); };
    await generateAndStoreThumbnail(parentID());
    assert.equal(puts.length, 1);
    assert.deepEqual(tombstoned, [String(created[0]._id)]);
    assert.deepEqual(deletedKeys, [[puts[0]]]);
    assert.deepEqual(statusUpdates(), ['pending', 'ready'], 'only the refused publish; no failed mark');
});

test('a failure after the upload removes the uploaded object and marks the parent failed (only while it has no thumbnail)', async () => {
    state.createFails = true;
    await generateAndStoreThumbnail(parentID());
    assert.deepEqual(deletedKeys, [[puts[0]]]);
    assert.deepEqual(tombstoned, []);
    const failed = updates.find((entry) => entry.update.$set?.thumbnailStatus === 'failed')!;
    assert.deepEqual({ ...failed.filter, _id: String(failed.filter._id) }, { _id: String(parentID()), deletedAt: null, thumbnailAssetID: null });
});

test('a parent that already has a thumbnail, or is gone, is left alone', async () => {
    state.row.thumbnailAssetID = new Types.ObjectId();
    await generateAndStoreThumbnail(parentID());
    state.row = { deletedAt: new Date(), thumbnailAssetID: null, thumbnailStatus: 'pending' };
    await generateAndStoreThumbnail(parentID());
    assert.deepEqual([steps, updates.length], [[], 0]);
});

/** What ffmpeg's scale filter computes for THUMBNAIL_SCALE_FILTER (force_original_aspect_ratio=decrease, rounded). */
function boxedSize(iw: number, ih: number): [number, number] {
    const w = Math.min(480, iw), h = Math.min(480, ih);
    const byHeight = Math.round(h * iw / ih), byWidth = Math.round(w * ih / iw);
    return [Math.min(byHeight, w), Math.min(byWidth, h)];
}

test('the scale filter fits a 480×480 box and never upscales (tall, wide, small and square inputs)', () => {
    assert.equal(THUMBNAIL_SCALE_FILTER, "scale='min(480,iw)':'min(480,ih)':force_original_aspect_ratio=decrease");
    assert.deepEqual(boxedSize(64, 8192), [4, 480], 'a 64×8192 strip no longer asks for 480×61440');
    assert.deepEqual(boxedSize(8192, 64), [480, 4]);
    assert.deepEqual(boxedSize(1920, 1080), [480, 270]);
    assert.deepEqual(boxedSize(1080, 1920), [270, 480]);
    assert.deepEqual(boxedSize(200, 100), [200, 100], 'small inputs keep their size');
    assert.deepEqual(boxedSize(4000, 4000), [480, 480]);
});

test('an output over 1 MB is refused before it is read: skipped, nothing uploaded or stored', async () => {
    assert.equal(MAX_THUMBNAIL_OUTPUT_BYTES, 1024 * 1024);
    state.outputBytes = MAX_THUMBNAIL_OUTPUT_BYTES + 1;
    await generateAndStoreThumbnail(parentID());
    assert.deepEqual(steps, ['download', 'probe', 'ffmpeg']);
    assert.deepEqual([puts, created, deletedKeys], [[], [], []]);
    assert.deepEqual(statusUpdates(), ['pending', 'skipped']);
    assert.equal(updates.at(-1)!.update.$set.thumbnailLastError, 'output_too_large');

    state.outputBytes = MAX_THUMBNAIL_OUTPUT_BYTES;
    state.row = { deletedAt: null, thumbnailAssetID: null, thumbnailStatus: 'pending' };
    await generateAndStoreThumbnail(parentID());
    assert.equal(created.length, 1, 'exactly 1 MB is still accepted');
});
