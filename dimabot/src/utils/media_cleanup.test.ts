/** Media delete protocol (MEDIA_OPTIMIZE.md → Delete): atomic tombstones with every key, immediate storage delete. */
import assert from 'node:assert/strict';
import { Types } from 'mongoose';
import test, { mock } from 'node:test';

process.env.SECRET_KEY ??= 'a'.repeat(32);
const deletedKeys: string[][] = [];
/** The options of every immediate storage delete (they run under the media lock, so each must carry a deadline). */
const deleteSignals: Array<AbortSignal | undefined> = [];
mock.module('./s3.js', { namedExports: {
    s3Client: { send: async () => ({}) },
    BUCKET: 'bucket',
    getS3PublicObjectUrl: (key: string) => `https://s3.invalid/${key}`,
    uploadTriggerFileToS3: async () => '',
    deleteTriggerFileFromS3: async () => true,
    deleteS3Keys: async (keys: string[], options?: { signal?: AbortSignal }) => { deletedKeys.push([...keys]); deleteSignals.push(options?.signal); return []; }
} });

const { MediaAssetSchema } = await import('../schemas/media_asset.schema.js');
const { UserMediaLibraryItemSchema } = await import('../schemas/user_media_library_item.schema.js');
const { TriggerSchema } = await import('../schemas/trigger.schema.js');
const { cleanupChannelMediaOwnership, tombstoneMediaAsset, mediaAssetStorageKeys, mediaAssetTombstoneUpdate } = await import('./media_cleanup.js');
const { withTriggerMediaLock } = await import('../overlays/trigger_media_lock.js');

/** tombstoneMediaAsset's shared-thumbnail check: whether another live parent links the thumbnail (default: none). */
const thumbnailLinks = { shared: false, filters: [] as Array<Record<string, unknown>> };
mock.method(MediaAssetSchema, 'exists', async (filter: Record<string, unknown>) => {
    thumbnailLinks.filters.push(filter);
    return thumbnailLinks.shared ? { _id: new Types.ObjectId() } : null;
});

const idOf = (filter: Record<string, unknown>) => ({ ...filter, _id: String(filter._id) });

test('mediaAssetStorageKeys: original, every copy and every pending key, once each; junk ignored', () => {
    assert.deepEqual(mediaAssetStorageKeys({
        s3Key: 'c/triggers/a.mov',
        variants: [{ kind: 'h264', s3Key: 'c/triggers/opt/1-h264.mp4' }, null, { kind: 'vp9' }, { kind: 'hevc', s3Key: 'c/triggers/opt/2-hevc.mp4' }],
        optimize: { pendingKeys: ['c/triggers/opt/3-vp9.webm', 7, '', 'c/triggers/opt/1-h264.mp4'] }
    }), ['c/triggers/a.mov', 'c/triggers/opt/1-h264.mp4', 'c/triggers/opt/2-hevc.mp4', 'c/triggers/opt/3-vp9.webm']);
    assert.deepEqual(mediaAssetStorageKeys({}), []);
});

test('the tombstone is one pipeline $set: deletedAt + deletion { requestedAt, keys from the row itself }, claim and lease cleared', () => {
    const now = new Date('2026-12-04T12:00:00Z');
    const stages = mediaAssetTombstoneUpdate(now);
    assert.equal(stages.length, 1);
    const set = stages[0].$set as Record<string, any>;
    assert.deepEqual(Object.keys(set).sort(), ['deletedAt', 'deletion', 'optimize']);
    assert.equal(set.deletedAt, now);
    assert.equal(set.deletion.requestedAt, now);
    // The keys are computed by Mongo from the row as it is when the update applies.
    const keys = JSON.stringify(set.deletion.keys);
    for (const path of ['"$s3Key"', '"$variants"', '"$$variant.s3Key"', '"$optimize.pendingKeys"']) assert(keys.includes(path), path);
    assert.deepEqual(Object.keys(set.deletion.keys), ['$setUnion']);
    // optimize keeps every field but claim/lease; a row without an optimize object keeps what it had.
    assert.deepEqual(set.optimize.$cond[1], { $mergeObjects: ['$optimize', { claim: null, leaseUntil: null }] });
    assert.equal(set.optimize.$cond[2], '$optimize');
});

interface Tombstoner {
    filters: Array<Record<string, unknown>>;
    updates: unknown[];
    rows: Map<string, Record<string, unknown>>;
    thumbnailFails?: boolean;
}
/** findOneAndUpdate that returns rows as Mongo's pipeline would leave them (deletion.keys = the row's own keys). */
function mockTombstones(state: Tombstoner, order: string[] = []) {
    return mock.method(MediaAssetSchema, 'findOneAndUpdate', (filter: Record<string, unknown>, update: unknown, options: unknown) => {
        order.push(`tombstone ${String(filter._id)}`);
        state.filters.push(filter);
        state.updates.push([update, options]);
        return {
            lean: async () => {
                const row = state.rows.get(String(filter._id));
                if (!row) return null;
                if (row.scope === 'system' && state.thumbnailFails) throw new Error('db down');
                state.rows.delete(String(filter._id));
                return { ...row, deletedAt: new Date(), deletion: { requestedAt: new Date(), keys: mediaAssetStorageKeys(row) } };
            }
        };
    });
}

test('cleanupChannelMediaOwnership: an unreferenced private asset is tombstoned with copies, pending keys and its thumbnail', async () => {
    const privateID = new Types.ObjectId(), publicID = new Types.ObjectId(), thumbID = new Types.ObjectId();
    const saves: string[] = [];
    const order: string[] = [];
    const counted: Array<Record<string, unknown>> = [];
    const item = (assetID: Types.ObjectId) => ({ _id: new Types.ObjectId(), assetID, isActive: true, deletedAt: null as Date | null,
        async save() { saves.push(String(assetID)); order.push(`hide item ${String(assetID)}`); } });
    const items = [item(privateID), item(publicID)];
    const privateAsset = { _id: privateID, scope: 'private', ownerUserID: 'u', ownerChannelID: '42', s3Key: '42/triggers/a.mov', thumbnailAssetID: thumbID };
    const publicAsset = { _id: publicID, scope: 'public', ownerUserID: 'u', ownerChannelID: '42', ownerChannelName: 'Chan', s3Key: 'library/video/b.mp4' };
    const state: Tombstoner = { filters: [], updates: [], rows: new Map<string, Record<string, unknown>>([
        // The row as the tombstone sees it: a copy published after the cleanup first read the asset.
        [String(privateID), { ...privateAsset, variants: [{ kind: 'h264', s3Key: '42/triggers/opt/1-h264.mp4' }], optimize: { claim: 'c1', pendingKeys: ['42/triggers/opt/2-hevc.mp4'] } }],
        [String(thumbID), { _id: thumbID, scope: 'system', s3Key: 'library/thumbnails/aa.jpg' }]
    ]) };
    const updates: Array<[Record<string, unknown>, Record<string, any>]> = [];
    const mocks = [
        mock.method(UserMediaLibraryItemSchema, 'find', async () => items),
        mock.method(MediaAssetSchema, 'find', async () => [privateAsset, publicAsset]),
        mock.method(UserMediaLibraryItemSchema, 'countDocuments', async (filter: Record<string, unknown>) => { counted.push(filter); return 0; }),
        mock.method(TriggerSchema, 'countDocuments', async () => 0),
        mock.method(MediaAssetSchema, 'updateOne', async (filter: Record<string, unknown>, update: Record<string, any>) => { updates.push([filter, update]); return { matchedCount: 1 }; }),
        mockTombstones(state, order)
    ];
    deletedKeys.length = 0;
    try {
        const result = await cleanupChannelMediaOwnership({ channelID: '42', userID: 'u' });
        assert.deepEqual(result, { libraryItemsRemoved: 2, privateAssetsDeleted: 1, publicAssetsTransferred: 1, assetCountsUpdated: 1 });
        assert.equal(saves.length, 2);
        // Tombstones (parent, then its thumbnail) exist before any library item is hidden.
        assert.deepEqual(order, [`tombstone ${privateID}`, `tombstone ${thumbID}`, `hide item ${privateID}`, `hide item ${publicID}`]);
        // Remaining references exclude this channel's items, which are hidden only afterwards.
        assert.deepEqual(counted.map((filter) => filter._id), [{ $nin: items.map((entry) => entry._id) }, { $nin: items.map((entry) => entry._id) }]);
        assert.deepEqual(state.filters.map(idOf), [
            { _id: String(privateID), scope: 'private', deletedAt: null },
            { _id: String(thumbID), scope: 'system', deletedAt: null }
        ]);
        for (const [update, options] of state.updates as Array<[unknown, unknown]>) {
            assert(Array.isArray(update), 'an update pipeline');
            assert.deepEqual(options, { new: true });
        }
        assert.deepEqual(deletedKeys, [['42/triggers/a.mov', '42/triggers/opt/1-h264.mp4', '42/triggers/opt/2-hevc.mp4', 'library/thumbnails/aa.jpg']]);
        // The thumbnail key also joins the parent's deletion.keys; the public asset only changes owner (while live).
        const addThumbKey = updates.find(([, update]) => update.$addToSet)!;
        assert.deepEqual(idOf(addThumbKey[0]), { _id: String(privateID), deletedAt: { $ne: null } });
        assert.deepEqual(addThumbKey[1], { $addToSet: { 'deletion.keys': { $each: ['library/thumbnails/aa.jpg'] } } });
        const ownership = updates.filter(([, update]) => update.$set);
        assert.deepEqual(ownership.map(([filter]) => idOf(filter)), [{ _id: String(publicID), deletedAt: null }]);
    } finally {
        mocks.forEach((m) => m.mock.restore());
    }
});

test('tombstoneMediaAsset: nothing matched = no storage delete', async () => {
    const tombstones = mockTombstones({ filters: [], updates: [], rows: new Map() });
    deletedKeys.length = 0;
    try {
        assert.equal(await tombstoneMediaAsset({ _id: new Types.ObjectId(), scope: 'private' }), null);
        assert.equal(deletedKeys.length, 0);
    } finally {
        tombstones.mock.restore();
    }
});

test('tombstoneMediaAsset: a failing thumbnail tombstone or key merge is logged and the parent keys are still deleted', async () => {
    const errors: unknown[][] = [];
    const errorMock = mock.method(console, 'error', (...args: unknown[]) => { errors.push(args); });
    const parentID = new Types.ObjectId(), thumbID = new Types.ObjectId();
    const rows = () => new Map<string, Record<string, unknown>>([
        [String(parentID), { _id: parentID, scope: 'private', s3Key: '42/triggers/a.mp4', thumbnailAssetID: thumbID }],
        [String(thumbID), { _id: thumbID, scope: 'system', s3Key: 'library/thumbnails/bb.jpg' }]
    ]);
    const tombstones = mockTombstones({ filters: [], updates: [], rows: rows(), thumbnailFails: true });
    const addToSet = mock.method(MediaAssetSchema, 'updateOne', async () => { throw new Error('db down'); });
    deletedKeys.length = 0;
    try {
        const result = await tombstoneMediaAsset({ _id: parentID, scope: 'private' });
        assert.deepEqual(result, { assetID: String(parentID), keys: ['42/triggers/a.mp4'], failedKeys: [] });
        assert.deepEqual(deletedKeys, [['42/triggers/a.mp4']]);
        assert(errors.some((line) => line[0] === 'media: thumbnail tombstone failed'));
        tombstones.mock.restore();

        // Thumbnail tombstoned, but its key cannot be merged into the parent: both keys are still deleted now.
        const second = mockTombstones({ filters: [], updates: [], rows: rows() });
        deletedKeys.length = 0;
        const merged = await tombstoneMediaAsset({ _id: parentID, scope: 'private' });
        assert.deepEqual(merged?.keys, ['42/triggers/a.mp4', 'library/thumbnails/bb.jpg']);
        assert.deepEqual(deletedKeys, [['42/triggers/a.mp4', 'library/thumbnails/bb.jpg']]);
        assert(errors.some((line) => line[0] === 'media: thumbnail key not added to the tombstone'));
        second.mock.restore();
    } finally {
        addToSet.mock.restore(); errorMock.mock.restore();
    }
});

test('cleanupChannelMediaOwnership retried after a stop between tombstone and library items: only the items are hidden', async () => {
    const assetID = new Types.ObjectId();
    const saves: string[] = [];
    const mocks = [
        mock.method(UserMediaLibraryItemSchema, 'find', async () => [{ _id: new Types.ObjectId(), assetID, isActive: true, deletedAt: null,
            async save() { saves.push(String(assetID)); } }]),
        // The asset is already tombstoned, so the live-only lookup no longer returns it.
        mock.method(MediaAssetSchema, 'find', async () => []),
        mockTombstones({ filters: [], updates: [], rows: new Map() })
    ];
    deletedKeys.length = 0;
    try {
        const result = await cleanupChannelMediaOwnership({ channelID: '42', userID: 'u' });
        assert.deepEqual(result, { libraryItemsRemoved: 1, privateAssetsDeleted: 0, publicAssetsTransferred: 0, assetCountsUpdated: 0 });
        assert.deepEqual(saves, [String(assetID)]);
        assert.equal((mocks[2] as ReturnType<typeof mockTombstones>).mock.callCount(), 0);
        assert.equal(deletedKeys.length, 0);
    } finally {
        mocks.forEach((m) => m.mock.restore());
    }
});

test('tombstoneMediaAsset: a thumbnail another live parent still links is left alone (same rule as the sweeper)', async () => {
    const parentID = new Types.ObjectId(), thumbID = new Types.ObjectId();
    const state: Tombstoner = { filters: [], updates: [], rows: new Map<string, Record<string, unknown>>([
        [String(parentID), { _id: parentID, scope: 'private', s3Key: '42/triggers/a.mp4', thumbnailAssetID: thumbID }],
        [String(thumbID), { _id: thumbID, scope: 'system', s3Key: 'library/thumbnails/cc.jpg' }]
    ]) };
    const tombstones = mockTombstones(state);
    const updateOne = mock.method(MediaAssetSchema, 'updateOne', async () => ({ matchedCount: 1 }));
    thumbnailLinks.shared = true; thumbnailLinks.filters = [];
    deletedKeys.length = 0;
    try {
        const result = await tombstoneMediaAsset({ _id: parentID, scope: 'private' });
        assert.deepEqual(result, { assetID: String(parentID), keys: ['42/triggers/a.mp4'], failedKeys: [] });
        assert.deepEqual(thumbnailLinks.filters, [{ _id: { $ne: parentID }, thumbnailAssetID: thumbID, deletedAt: null }]);
        assert.deepEqual(state.filters.map(idOf), [{ _id: String(parentID), scope: 'private', deletedAt: null }], 'thumbnail row not tombstoned');
        assert(state.rows.has(String(thumbID)));
        assert.equal(updateOne.mock.callCount(), 0, 'no thumbnail key merged into the parent');
        assert.deepEqual(deletedKeys, [['42/triggers/a.mp4']]);
    } finally {
        thumbnailLinks.shared = false;
        tombstones.mock.restore(); updateOne.mock.restore();
    }
});

test('cleanupChannelMediaOwnership runs under the channel media lock (waits for a running delete; other channels do not)', async () => {
    const reads: string[] = [];
    const find = mock.method(UserMediaLibraryItemSchema, 'find', async (filter: Record<string, unknown>) => { reads.push(String(filter.channelID)); return []; });
    let release!: () => void;
    const held = withTriggerMediaLock('42', () => new Promise<void>((resolve) => { release = resolve; }));
    try {
        const waiting = cleanupChannelMediaOwnership({ channelID: '42', userID: 'u' });
        assert.deepEqual(await cleanupChannelMediaOwnership({ channelID: '77', userID: 'v' }),
            { libraryItemsRemoved: 0, privateAssetsDeleted: 0, publicAssetsTransferred: 0, assetCountsUpdated: 0 });
        await new Promise((resolve) => setTimeout(resolve, 20));
        assert.deepEqual(reads, ['77'], 'channel 42 waits for the lock');
        release();
        await held;
        await waiting;
        assert.deepEqual(reads, ['77', '42']);
    } finally {
        release();
        find.mock.restore();
    }
});

test('every immediate storage delete carries an abort deadline (it runs under the channel media lock)', () => {
    assert.ok(deleteSignals.length > 0);
    for (const signal of deleteSignals) assert.ok(signal instanceof AbortSignal);
});
