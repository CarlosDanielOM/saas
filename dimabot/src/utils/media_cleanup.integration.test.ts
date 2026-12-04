/**
 * The delete protocol's update pipeline on a real, disposable Mongo (same isolation rules as
 * media_optimize/worker.integration.test.ts). Skipped unless MEDIA_OPTIMIZE_TEST_MONGO points at 127.0.0.1/media-optimize-fixtures.
 */
import assert from 'node:assert/strict';
import mongoose from 'mongoose';
import test, { mock } from 'node:test';

const mongoUri = process.env.MEDIA_OPTIMIZE_TEST_MONGO;
process.env.SECRET_KEY ??= 'a'.repeat(32);
const deletedKeys: string[][] = [];
mock.module('./s3.js', { namedExports: {
    s3Client: { send: async () => ({}) },
    BUCKET: 'bucket',
    getS3PublicObjectUrl: (key: string) => `https://s3.invalid/${key}`,
    uploadTriggerFileToS3: async () => '',
    deleteTriggerFileFromS3: async () => true,
    deleteS3Keys: async (keys: string[]) => { deletedKeys.push([...keys]); return []; }
} });

const { MediaAssetSchema } = await import('../schemas/media_asset.schema.js');
const { tombstoneMediaAsset } = await import('./media_cleanup.js');
const ObjectId = mongoose.mongo.ObjectId;

function row(s3Key: string, fields: Record<string, unknown> = {}): Record<string, unknown> {
    return { _id: new ObjectId(), s3Key, bucket: 'fixtures', bytes: 42, originalName: 'a.mp4', fileName: 'a.mp4', displayName: 'a', extension: 'mp4',
        mimeType: 'video/mp4', mediaType: 'video', scope: 'private', ownerUserID: 'u', ownerChannelID: '42', ownerChannelName: 'c', uploadedByUserID: 'u',
        storageUrl: `https://s3.invalid/${s3Key}`, marketplaceStatus: 'not_listed', thumbnailStatus: 'pending', createdAt: new Date(), deletedAt: null, ...fields };
}

test('tombstone pipeline on Mongo: keys from the row as it is, claim and lease cleared, thumbnail tombstoned and merged, worker locked out',
    { skip: !mongoUri }, async () => {
        const parsed = new URL(mongoUri!);
        assert.equal(parsed.hostname, '127.0.0.1');
        assert.equal(parsed.pathname, '/media-optimize-fixtures');
        await mongoose.connect(mongoUri!, { serverSelectionTimeoutMS: 4000, autoIndex: false });
        const collection = MediaAssetSchema.collection;
        try {
            await collection.deleteMany({});
            const thumb = row('library/thumbnails/aa.jpg', { scope: 'system', mediaType: 'image', mimeType: 'image/jpeg' });
            const parent = row('42/triggers/a.mov', {
                thumbnailAssetID: thumb._id,
                variants: [{ kind: 'h264', s3Key: '42/triggers/opt/1-h264.mp4' }, null, { kind: 'vp9' }, { kind: 'hevc', s3Key: '' }],
                optimize: { status: 'running', version: 1, reasons: ['codec'], attempts: 1, claim: 'c1', leaseUntil: new Date(Date.now() + 60_000),
                    pendingKeys: ['42/triggers/opt/2-vp9.webm', 7, '', '42/triggers/opt/1-h264.mp4'], failedKinds: [], updatedAt: new Date() }
            });
            const bare = row('42/triggers/b.png', { mediaType: 'image', mimeType: 'image/png' });
            const nullOptimize = row('42/triggers/c.gif', { mediaType: 'gif', mimeType: 'image/gif', optimize: null, variants: 'junk' });
            await collection.insertMany([thumb, parent, bare, nullOptimize] as never[]);

            // A key the worker tracks just before the delete is part of the tombstone.
            await collection.updateOne({ _id: parent._id, deletedAt: null, 'optimize.claim': 'c1' } as never,
                { $addToSet: { 'optimize.pendingKeys': '42/triggers/opt/3-hevc.mp4' } } as never);

            deletedKeys.length = 0;
            const result = await tombstoneMediaAsset({ _id: parent._id, scope: 'private' });
            assert(result);
            const expected = ['42/triggers/a.mov', '42/triggers/opt/1-h264.mp4', '42/triggers/opt/2-vp9.webm', '42/triggers/opt/3-hevc.mp4', 'library/thumbnails/aa.jpg'];
            assert.deepEqual([...result.keys].sort(), expected);
            assert.deepEqual([...deletedKeys[0]].sort(), expected);

            const stored = await collection.findOne({ _id: parent._id } as never) as Record<string, any>;
            assert(stored.deletedAt instanceof Date);
            assert.equal(stored.deletion.requestedAt.getTime(), stored.deletedAt.getTime());
            assert.deepEqual([...stored.deletion.keys].sort(), expected);
            assert.equal(stored.optimize.claim, null);
            assert.equal(stored.optimize.leaseUntil, null);
            assert.deepEqual([stored.optimize.status, stored.optimize.attempts], ['running', 1], 'other optimize fields kept');

            const storedThumb = await collection.findOne({ _id: thumb._id } as never) as Record<string, any>;
            assert(storedThumb.deletedAt instanceof Date);
            assert.deepEqual(storedThumb.deletion.keys, ['library/thumbnails/aa.jpg']);

            // After the tombstone the worker can neither track nor publish (its ownership filter needs deletedAt: null).
            const late = await collection.updateOne({ _id: parent._id, deletedAt: null } as never,
                { $addToSet: { 'optimize.pendingKeys': '42/triggers/opt/4.webp' } } as never);
            assert.equal(late.matchedCount, 0);
            assert.equal(await tombstoneMediaAsset({ _id: parent._id, scope: 'private' }), null, 'deleting twice is a no-op');

            const bareResult = await tombstoneMediaAsset({ _id: bare._id });
            assert.deepEqual(bareResult?.keys, ['42/triggers/b.png']);
            const storedBare = await collection.findOne({ _id: bare._id } as never) as Record<string, any>;
            assert(!('optimize' in storedBare), 'a row without optimize does not gain one');

            const nullResult = await tombstoneMediaAsset({ _id: nullOptimize._id });
            assert.deepEqual(nullResult?.keys, ['42/triggers/c.gif']);
            const storedNull = await collection.findOne({ _id: nullOptimize._id } as never) as Record<string, any>;
            assert.equal(storedNull.optimize, null);

            // Scope conditions hold: a public asset is not deleted by the private-only filter.
            const publicRow = row('library/video/p.mp4', { scope: 'public' });
            await collection.insertOne(publicRow as never);
            assert.equal(await tombstoneMediaAsset({ _id: publicRow._id, scope: 'private' }), null);
        } finally {
            await collection.deleteMany({});
            await mongoose.disconnect();
        }
    });
