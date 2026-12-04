/**
 * DimaFX item create runs its asset lookup and insert under the media library delete lock (withTriggerMediaLock), so a
 * delete cannot remove the asset between the check and the insert, and a delete after the insert sees the new item.
 */
import assert from 'node:assert/strict';
import { Types } from 'mongoose';
import { after, mock, test } from 'node:test';
import { fakeAuthMiddleware, harnessState, startRouter } from '../services/route_harness.test_util.js';

process.env.SECRET_KEY ??= 'a'.repeat(32);
const CHANNEL = '42';

mock.module('../../middleware/auth.middleware.js', { namedExports: { authMiddleware: fakeAuthMiddleware } });
const realService = await import('../services/dimafx.service.js');
mock.module('../services/dimafx.service.js', { namedExports: { ...realService, hasDimafxPermission: async () => true } });
mock.module('../../utils/thumbnail_generator.js', { namedExports: { scheduleThumbnailGeneration: () => {}, generateAndStoreThumbnail: async () => {} } });

const { MediaAssetSchema } = await import('../../schemas/media_asset.schema.js');
const { ChannelExtensionItemSchema } = await import('../../schemas/channel_extension_item.schema.js');
const { withTriggerMediaLock } = await import('../../overlays/trigger-look.js');
const { dimafxRoute } = await import('./dimafx.route.js');

const assetID = new Types.ObjectId();
const asset = { _id: assetID, scope: 'private', ownerChannelID: CHANNEL, displayName: 'Moon', mediaType: 'video', mimeType: 'video/mp4', thumbnailAssetID: null,
    thumbnailStatus: 'ready', deletedAt: null };
const events: string[] = [];
let assetLive = true;
let insertGate: Promise<void> = Promise.resolve();
mock.method(MediaAssetSchema, 'findOne', () => ({ lean: async () => { events.push('asset lookup'); return assetLive ? asset : null; } }));
mock.method(ChannelExtensionItemSchema, 'create', async (doc: Record<string, unknown>) => {
    await insertGate;
    events.push('item insert');
    const row = { _id: new Types.ObjectId(), createdAt: new Date(), updatedAt: new Date(), ...doc };
    return { ...row, toObject: () => ({ ...row }) };
});
mock.method(console, 'error', () => {});

harnessState.user = { id: CHANNEL, login: 'chan', display_name: 'Chan' };
const harness = await startRouter('/dimafx', dimafxRoute);
after(() => harness.close());
const bitsPrice = realService.getAllowedDimafxBitPrices()[0];
const create = () => harness.request('POST', `/${CHANNEL}/items`, { assetID: String(assetID), bitsPrice, category: 'video' });

test('a library delete holding the lock finishes first: the create then finds no asset and inserts nothing', async () => {
    events.length = 0; assetLive = true;
    let release!: () => void;
    const deleting = withTriggerMediaLock(CHANNEL, async () => {
        events.push('delete start');
        await new Promise<void>((resolve) => { release = resolve; });
        assetLive = false;
        events.push('delete tombstoned');
    });
    const pending = create();
    try {
        await new Promise((resolve) => setTimeout(resolve, 50));
        assert.deepEqual(events, ['delete start'], 'the create waits for the lock before looking up the asset');
    } finally {
        release();
    }
    await deleting;
    const res = await pending;
    assert.deepEqual([res.status, res.body.message], [404, 'Media asset not found']);
    assert.deepEqual(events, ['delete start', 'delete tombstoned', 'asset lookup']);
});

test('a create holding the lock inserts before a later delete runs its checks', async () => {
    events.length = 0; assetLive = true;
    let release!: () => void;
    insertGate = new Promise<void>((resolve) => { release = resolve; });
    const pending = create();
    let deleting: Promise<void> = Promise.resolve();
    try {
        await new Promise((resolve) => setTimeout(resolve, 50));
        deleting = withTriggerMediaLock(CHANNEL, async () => { events.push('delete checks references'); });
        await new Promise((resolve) => setTimeout(resolve, 20));
        assert.deepEqual(events, ['asset lookup']);
    } finally {
        release();
        insertGate = Promise.resolve();
    }
    const res = await pending;
    await deleting;
    assert.equal(res.status, 201);
    assert.deepEqual(events, ['asset lookup', 'item insert', 'delete checks references']);
});

test('another channel is not blocked by the lock', async () => {
    events.length = 0; assetLive = true;
    let release!: () => void;
    const otherChannel = withTriggerMediaLock('77', () => new Promise<void>((resolve) => { release = resolve; }));
    const res = await create();
    assert.equal(res.status, 201);
    release();
    await otherChannel;
});
