/** Thumbnail generator: safe ffmpeg input, never queued for optimization, published only while the parent lives. */
import assert from 'node:assert/strict';
import { writeFile } from 'node:fs/promises';
import { Types } from 'mongoose';
import test, { beforeEach, mock } from 'node:test';

process.env.SECRET_KEY ??= 'a'.repeat(32);
const puts: string[] = [];
const deletedKeys: string[][] = [];
mock.module('./s3.js', { namedExports: {
    s3Client: { send: async (command: { input: { Key: string } }) => { puts.push(command.input.Key); return {}; } },
    BUCKET: 'bucket',
    getS3PublicObjectUrl: (key: string) => `https://s3.invalid/${key}`,
    uploadTriggerFileToS3: async () => '',
    deleteTriggerFileFromS3: async () => true,
    deleteS3Keys: async (keys: string[]) => { deletedKeys.push([...keys]); return []; }
} });

const { MediaAssetSchema } = await import('../schemas/media_asset.schema.js');
const { generateAndStoreThumbnail, safeThumbnailInputArgs, thumbnailRuntime } = await import('./thumbnail_generator.js');

const state: { parent: Record<string, unknown>; parentLive: boolean; createFails: boolean } = { parent: {}, parentLive: true, createFails: false };
const created: Array<Record<string, unknown>> = [];
const updates: Array<{ filter: Record<string, unknown>; update: Record<string, any> }> = [];
const deletedRows: unknown[] = [];
const ffmpegCalls: string[][] = [];

mock.method(globalThis, 'fetch', async () => new Response(new Uint8Array(1024), { status: 200 }));
mock.method(thumbnailRuntime, 'runFfmpeg', async (args: string[]) => {
    ffmpegCalls.push(args);
    await writeFile(args.at(-1)!, new Uint8Array(512));
    return { stdout: '', stderr: '' };
});
mock.method(MediaAssetSchema, 'findById', () => ({ lean: () => ({ exec: async () => state.parent }) }));
mock.method(MediaAssetSchema, 'updateOne', async (filter: Record<string, unknown>, update: Record<string, any>) => {
    updates.push({ filter, update });
    const publishing = update.$set?.thumbnailStatus === 'ready';
    return { matchedCount: publishing && !state.parentLive ? 0 : 1 };
});
mock.method(MediaAssetSchema, 'create', async (doc: Record<string, unknown>) => {
    if (state.createFails) throw new Error('insert failed');
    const row = { _id: new Types.ObjectId(), ...doc };
    created.push(row);
    return row;
});
mock.method(MediaAssetSchema, 'deleteOne', async (filter: unknown) => { deletedRows.push(filter); return { deletedCount: 1 }; });
mock.method(console, 'error', () => {});

beforeEach(() => {
    state.parent = { _id: new Types.ObjectId(), mediaType: 'video', mimeType: 'video/mp4', extension: 'mp4', storageUrl: 'https://s3.invalid/42/triggers/a.mp4',
        originalName: 'a.mp4', displayName: 'A', fileName: 'a.mp4', ownerUserID: 'u', ownerChannelID: '42', ownerChannelName: 'Chan', uploadedByUserID: 'u',
        thumbnailStatus: 'pending', thumbnailAssetID: null };
    state.parentLive = true; state.createFails = false;
    puts.length = 0; deletedKeys.length = 0; created.length = 0; updates.length = 0; deletedRows.length = 0; ffmpegCalls.length = 0;
});

test('safe input: local files only; -enable_drefs 0 only for MOV/MP4 (by probe, MIME or extension)', () => {
    const safe = ['-protocol_whitelist', 'file,pipe'];
    assert.deepEqual(safeThumbnailInputArgs({ mimeType: 'video/mp4', extension: 'mp4' }), [...safe, '-enable_drefs', '0']);
    assert.deepEqual(safeThumbnailInputArgs({ mimeType: 'video/quicktime', extension: 'mov' }), [...safe, '-enable_drefs', '0']);
    assert.deepEqual(safeThumbnailInputArgs({ mimeType: 'application/octet-stream', extension: 'bin', probe: { container: 'mov' } }), [...safe, '-enable_drefs', '0']);
    assert.deepEqual(safeThumbnailInputArgs({ mimeType: 'video/webm', extension: 'webm' }), safe);
    assert.deepEqual(safeThumbnailInputArgs({ mimeType: 'image/gif', extension: 'gif' }), safe);
});

test('a live parent gets its thumbnail; the thumbnail row is skipped for optimization and the ffmpeg input is restricted', async () => {
    await generateAndStoreThumbnail(state.parent._id as Types.ObjectId);
    const args = ffmpegCalls[0];
    const input = args.indexOf('-i');
    assert.deepEqual(args.slice(input - 4, input), ['-protocol_whitelist', 'file,pipe', '-enable_drefs', '0']);
    assert(args.includes('-nostdin'));
    assert.equal(created.length, 1);
    const optimize = created[0].optimize as Record<string, unknown>;
    assert.deepEqual({ ...optimize, updatedAt: undefined }, { status: 'skipped', version: 1, reasons: ['unsupported'], attempts: 0, pendingKeys: [], failedKinds: [], updatedAt: undefined });
    assert.equal(created[0].scope, 'system');
    const publish = updates.find((entry) => entry.update.$set?.thumbnailStatus === 'ready')!;
    assert.deepEqual({ ...publish.filter, _id: String(publish.filter._id) }, { _id: String(state.parent._id), deletedAt: null });
    assert.equal(deletedRows.length, 0);
    assert.equal(deletedKeys.length, 0);
});

test('a parent deleted while the thumbnail was made: the new row and object are removed', async () => {
    state.parentLive = false;
    await generateAndStoreThumbnail(state.parent._id as Types.ObjectId);
    assert.equal(puts.length, 1);
    assert.deepEqual(deletedRows, [{ _id: created[0]._id }]);
    assert.deepEqual(deletedKeys, [[puts[0]]]);
    assert(!updates.some((entry) => entry.update.$set?.thumbnailStatus === 'failed'), 'nothing to mark on a gone parent');
});

test('a failure after the upload removes the uploaded object and marks the parent failed', async () => {
    state.createFails = true;
    await generateAndStoreThumbnail(state.parent._id as Types.ObjectId);
    assert.deepEqual(deletedKeys, [[puts[0]]]);
    assert.equal(deletedRows.length, 0);
    assert(updates.some((entry) => entry.update.$set?.thumbnailStatus === 'failed'));
});

test('images are rescaled without -enable_drefs', async () => {
    state.parent = { ...state.parent, mediaType: 'image', mimeType: 'image/png', extension: 'png' };
    await generateAndStoreThumbnail(state.parent._id as Types.ObjectId);
    assert(!ffmpegCalls[0].includes('-enable_drefs'));
    assert.deepEqual(ffmpegCalls[0].slice(ffmpegCalls[0].indexOf('-i') - 2, ffmpegCalls[0].indexOf('-i')), ['-protocol_whitelist', 'file,pipe']);
});
