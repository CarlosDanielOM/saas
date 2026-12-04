/** Studio trigger tests play the same file as a real send: library item first, signed /media link, legacy fallback kept. */
import assert from 'node:assert/strict';
import { Types } from 'mongoose';
import test, { mock } from 'node:test';

process.env.SECRET_KEY ??= 'a'.repeat(32);
const { TriggerSchema } = await import('../schemas/trigger.schema.js');
const { MediaAssetSchema } = await import('../schemas/media_asset.schema.js');
const { UserMediaLibraryItemSchema } = await import('../schemas/user_media_library_item.schema.js');
const { mediaLinkSignature } = await import('../server/services/media_library.service.js');
const { prepareTest } = await import('./test-playback.js');

const libraryAssetID = new Types.ObjectId(), ownAssetID = new Types.ObjectId(), libraryItemID = new Types.ObjectId();
const assets = new Map<string, Record<string, unknown>>([
    [String(libraryAssetID), { _id: libraryAssetID, mimeType: 'video/quicktime', storageUrl: 'https://s3.invalid/42/triggers/lib.mov' }],
    [String(ownAssetID), { _id: ownAssetID, mimeType: 'image/gif', storageUrl: 'https://s3.invalid/42/triggers/own.gif' }]
]);
let trigger: Record<string, unknown> = {};
let libraryItem: Record<string, unknown> | null = null;
mock.method(TriggerSchema, 'findOne', () => ({ lean: async () => trigger }));
mock.method(UserMediaLibraryItemSchema, 'findOne', (filter: Record<string, unknown>) => ({
    lean: async () => libraryItem && filter.channelID === '42' ? libraryItem : null
}));
mock.method(MediaAssetSchema, 'findOne', (filter: Record<string, unknown>) => ({ lean: async () => assets.get(String(filter._id)) ?? null }));

const base = { _id: new Types.ObjectId(), channelID: '42', name: 'moon', volume: 50, file: 'https://legacy.invalid/old.mp3', mediaType: 'audio/mpeg' };

test('library item first: signed /media link and the library asset type', async () => {
    trigger = { ...base, libraryItemID, assetID: ownAssetID };
    libraryItem = { _id: libraryItemID, assetID: libraryAssetID, channelID: '42', isActive: true };
    const prepared = await prepareTest('42', 'trigger', {});
    assert.deepEqual(prepared.media, {
        type: 'video', url: `https://api.domdimabot.com/media/${libraryAssetID}?k=${mediaLinkSignature(libraryAssetID)}`, title: 'moon', volume: 0.5
    });
});

test("no active library item: the trigger's own asset", async () => {
    trigger = { ...base, libraryItemID, assetID: ownAssetID };
    libraryItem = null;
    const prepared = await prepareTest('42', 'trigger', {});
    assert.equal(prepared.media?.type, 'image');
    assert.equal(prepared.media?.url, `https://api.domdimabot.com/media/${ownAssetID}?k=${mediaLinkSignature(ownAssetID)}`);
});

test('legacy trigger without a resolvable asset keeps its stored file', async () => {
    trigger = { ...base, assetID: new Types.ObjectId() };
    libraryItem = null;
    const prepared = await prepareTest('42', 'trigger', {});
    assert.deepEqual([prepared.media?.type, prepared.media?.url], ['audio', 'https://legacy.invalid/old.mp3']);
});
