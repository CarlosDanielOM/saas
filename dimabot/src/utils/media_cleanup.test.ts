/** Channel media cleanup (account deletion / logout cleanup) deletes private assets with every copy (MEDIA_OPTIMIZE.md → Delete). */
import assert from 'node:assert/strict';
import { Types } from 'mongoose';
import test, { mock } from 'node:test';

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
const { UserMediaLibraryItemSchema } = await import('../schemas/user_media_library_item.schema.js');
const { TriggerSchema } = await import('../schemas/trigger.schema.js');
const { cleanupChannelMediaOwnership, deleteMediaAssetWithCopies, mediaAssetStorageKeys } = await import('./media_cleanup.js');

test('mediaAssetStorageKeys: original, every copy and every pending key; junk ignored', () => {
    assert.deepEqual(mediaAssetStorageKeys({
        s3Key: 'c/triggers/a.mov',
        variants: [{ kind: 'h264', s3Key: 'c/triggers/opt/1-h264.mp4' }, null, { kind: 'vp9' }, { kind: 'hevc', s3Key: 'c/triggers/opt/2-hevc.mp4' }],
        optimize: { pendingKeys: ['c/triggers/opt/3-vp9.webm', 7, ''] }
    }), ['c/triggers/a.mov', 'c/triggers/opt/1-h264.mp4', 'c/triggers/opt/2-hevc.mp4', 'c/triggers/opt/3-vp9.webm']);
    assert.deepEqual(mediaAssetStorageKeys({}), []);
});

test('cleanupChannelMediaOwnership: an unreferenced private asset goes atomically with copies, pending keys and thumbnail', async () => {
    const privateID = new Types.ObjectId(), publicID = new Types.ObjectId(), thumbID = new Types.ObjectId();
    const saves: string[] = [];
    const item = (assetID: Types.ObjectId) => ({ assetID, isActive: true, deletedAt: null as Date | null, async save() { saves.push(String(assetID)); } });
    const privateAsset = { _id: privateID, scope: 'private', ownerUserID: 'u', ownerChannelID: '42', s3Key: '42/triggers/a.mov', thumbnailAssetID: thumbID };
    const publicAsset = { _id: publicID, scope: 'public', ownerUserID: 'u', ownerChannelID: '42', ownerChannelName: 'Chan', s3Key: 'library/video/b.mp4' };
    const filters: Array<Record<string, unknown>> = [];
    const updates: unknown[] = [];
    const mocks = [
        mock.method(UserMediaLibraryItemSchema, 'find', async () => [item(privateID), item(publicID)]),
        mock.method(MediaAssetSchema, 'find', async () => [privateAsset, publicAsset]),
        mock.method(UserMediaLibraryItemSchema, 'countDocuments', async () => 0),
        mock.method(TriggerSchema, 'countDocuments', async () => 0),
        mock.method(MediaAssetSchema, 'updateOne', async (...args: unknown[]) => { updates.push(args); return { matchedCount: 1 }; }),
        mock.method(MediaAssetSchema, 'findOneAndDelete', (filter: Record<string, unknown>) => {
            filters.push(filter);
            return { lean: async () => String(filter._id) === String(thumbID)
                ? { _id: thumbID, scope: 'system', s3Key: 'library/thumbnails/aa.jpg' }
                // The row as deleted: a copy published after the cleanup first read the asset.
                : { ...privateAsset, variants: [{ kind: 'h264', s3Key: '42/triggers/opt/1-h264.mp4' }], optimize: { pendingKeys: ['42/triggers/opt/2-hevc.mp4'] } } };
        })
    ];
    try {
        const result = await cleanupChannelMediaOwnership({ channelID: '42', userID: 'u' });
        assert.deepEqual(result, { libraryItemsRemoved: 2, privateAssetsDeleted: 1, publicAssetsTransferred: 1, assetCountsUpdated: 1 });
        assert.equal(saves.length, 2);
        assert.deepEqual(filters.map((filter) => ({ ...filter, _id: String(filter._id) })),
            [{ _id: String(privateID), scope: 'private' }, { _id: String(thumbID), scope: 'system' }]);
        assert.deepEqual(deletedKeys.at(-1), ['42/triggers/a.mov', '42/triggers/opt/1-h264.mp4', '42/triggers/opt/2-hevc.mp4', 'library/thumbnails/aa.jpg']);
        assert.equal(updates.length, 1, 'only the public asset is updated (ownership transfer)');
    } finally {
        mocks.forEach((m) => m.mock.restore());
    }
});

test('deleteMediaAssetWithCopies: nothing matched = no storage delete; a failing thumbnail row delete still deletes the rest', async () => {
    const nothing = mock.method(MediaAssetSchema, 'findOneAndDelete', () => ({ lean: async () => null }));
    deletedKeys.length = 0;
    assert.equal(await deleteMediaAssetWithCopies({ _id: new Types.ObjectId(), scope: 'private' }), null);
    assert.equal(deletedKeys.length, 0);
    nothing.mock.restore();

    const errors: unknown[][] = [];
    const errorMock = mock.method(console, 'error', (...args: unknown[]) => { errors.push(args); });
    const thumbID = new Types.ObjectId();
    const findOneAndDelete = mock.method(MediaAssetSchema, 'findOneAndDelete', (filter: Record<string, unknown>) => ({
        lean: async () => {
            if (String(filter._id) === String(thumbID)) throw new Error('db down');
            return { _id: filter._id, s3Key: '42/triggers/a.mp4', thumbnailAssetID: thumbID };
        }
    }));
    try {
        const result = await deleteMediaAssetWithCopies({ _id: new Types.ObjectId(), scope: 'private' });
        assert.deepEqual(result?.failedKeys, []);
        assert.deepEqual(deletedKeys, [['42/triggers/a.mp4']]);
        assert(errors.some((line) => line[0] === 'media: thumbnail row delete failed'));
    } finally {
        findOneAndDelete.mock.restore(); errorMock.mock.restore();
    }
});
