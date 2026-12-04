/**
 * Trigger create and media reassignment re-check their media under the channel's media lock right before the reference
 * is written (after the slow Twitch reward step), so a library delete that ran meanwhile can't leave a trigger on a
 * deleted asset; a reward created by the failed request is removed again. Schemas and the reward service are mocked.
 */
import assert from 'node:assert/strict';
import { Types } from 'mongoose';
import { after, beforeEach, mock, test } from 'node:test';
import { fakeAuthMiddleware, harnessState, startRouter } from '../services/route_harness.test_util.js';

process.env.SECRET_KEY ??= 'a'.repeat(32);
const CHANNEL = '1001';

const state = {
    /** The library item and its asset still exist (a delete flips these). */
    itemLive: true,
    assetLive: true,
    /** Runs inside the slow Twitch reward step. */
    onRewardCreate: () => {},
    rewardsCreated: 0,
    cleanups: [] as unknown[][],
    events: [] as string[],
    itemChecks: [] as Array<Record<string, unknown>>,
    assetChecks: [] as Array<Record<string, unknown>>,
    updates: [] as Array<Record<string, unknown>>
};

mock.module('../../middleware/auth.middleware.js', { namedExports: { authMiddleware: fakeAuthMiddleware } });
mock.module('../services/reward_creation.service.js', { namedExports: {
    createRewardWithEventsub: async () => {
        state.rewardsCreated += 1;
        state.onRewardCreate();
        return { error: false, message: 'ok', status: 201, data: { rewardID: 'reward-1', eventsubID: 'sub-1', isEnabled: true } };
    },
    cleanupRewardArtifacts: async (...args: unknown[]) => { state.cleanups.push(args); },
    patchTwitchReward: async () => ({ error: false })
} });
const realLogger = await import('../../utils/logger.js');
mock.module('../../utils/logger.js', { namedExports: { ...realLogger, error: async () => ({ success: true }) } });

const { default: TwitchStreamers } = await import('../../classes/twitch_streamers.class.js');
const { MediaAssetSchema } = await import('../../schemas/media_asset.schema.js');
const { UserMediaLibraryItemSchema } = await import('../../schemas/user_media_library_item.schema.js');
const { TriggerSchema } = await import('../../schemas/trigger.schema.js');
const { RedemptionRewardSchema } = await import('../../schemas/redemption_reward.schema.js');
const { triggerRoute } = await import('./trigger.route.js');
const { withTriggerMediaLock } = await import('../../overlays/trigger_media_lock.js');

const assetID = new Types.ObjectId(), itemID = new Types.ObjectId();
const oldAssetID = new Types.ObjectId(), oldItemID = new Types.ObjectId(), triggerID = new Types.ObjectId();
const asset = { _id: assetID, displayName: 'Moon', mimeType: 'video/mp4', scope: 'private' };
const item = { _id: itemID, assetID, channelID: CHANNEL, localAlias: null, isActive: true, deletedAt: null };

mock.method(TwitchStreamers, 'getTwitchAccountById', async (id: string) => ({ id, name: 'Chan', plan_tier: 'pro' }));
mock.method(UserMediaLibraryItemSchema, 'findOne', async () => (state.itemLive ? item : null));
mock.method(MediaAssetSchema, 'findOne', async () => (state.assetLive ? asset : null));
mock.method(UserMediaLibraryItemSchema, 'exists', async (filter: Record<string, unknown>) => {
    state.events.push('recheck');
    state.itemChecks.push(filter);
    return state.itemLive ? { _id: itemID } : null;
});
mock.method(MediaAssetSchema, 'exists', async (filter: Record<string, unknown>) => {
    state.assetChecks.push(filter);
    return state.assetLive ? { _id: assetID } : null;
});
mock.method(TriggerSchema, 'findOne', (filter: Record<string, unknown>) => (filter._id
    ? Promise.resolve({ _id: triggerID, channelID: CHANNEL, name: 'Moon_fx', libraryItemID: oldItemID, assetID: oldAssetID, file: 'Old',
        mediaType: 'video/mp4', rewardID: '' })
    : { lean: async () => null }));
mock.method(TriggerSchema.prototype, 'save', async function (this: unknown) { state.events.push('save'); return this; });
mock.method(TriggerSchema, 'countDocuments', async () => 1);
mock.method(TriggerSchema, 'findById', async () => null);
mock.method(TriggerSchema, 'findByIdAndUpdate', async (_id: unknown, doc: Record<string, unknown>) => {
    state.events.push('update');
    state.updates.push(doc);
    return null;
});
mock.method(MediaAssetSchema, 'updateOne', async () => ({ matchedCount: 1 }));
mock.method(RedemptionRewardSchema, 'findOne', () => ({ lean: async () => null }));

const harness = await startRouter('/triggers', triggerRoute);
after(() => harness.close());

beforeEach(() => {
    harnessState.user = { id: CHANNEL, login: 'chan', display_name: 'Chan' };
    state.itemLive = true; state.assetLive = true; state.onRewardCreate = () => {}; state.rewardsCreated = 0;
    state.cleanups = []; state.events = []; state.itemChecks = []; state.assetChecks = []; state.updates = [];
});

const wait = (ms: number) => new Promise((resolve) => setTimeout(resolve, ms));
const createBody = (reward = true) => ({ name: 'Moon_fx', libraryItemID: String(itemID), volume: 80, ...(reward ? { reward: { create: true, title: 'Moon' } } : {}) });

/** Holds the channel's media lock (like a running library delete) until `release()`. */
function holdLock(channel = CHANNEL) {
    let release!: () => void;
    const held = withTriggerMediaLock(channel, () => new Promise<void>((resolve) => { release = resolve; }));
    return { held, release: () => release() };
}

test('create: the media re-check and the save run under the channel media lock, after the (unlocked) reward step', async () => {
    const lock = holdLock();
    try {
        const response = harness.request('POST', `/${CHANNEL}`, createBody());
        await wait(100);
        assert.equal(state.rewardsCreated, 1, 'the slow Twitch step does not wait for the lock');
        assert.deepEqual(state.events, [], 'nothing re-checked or saved while a delete holds the lock');
        lock.release();
        await lock.held;
        const res = await response;
        assert.equal(res.status, 201);
        assert.deepEqual(state.events, ['recheck', 'save']);
        assert.deepEqual(state.itemChecks, [{ _id: itemID, channelID: CHANNEL, assetID, isActive: true, deletedAt: null }]);
        assert.deepEqual(state.assetChecks, [{ _id: assetID, deletedAt: null }]);
        assert.deepEqual(state.cleanups, []);
    } finally { lock.release(); }
});

test('create: media deleted during the reward step → 400, no trigger saved, the new reward removed again', async () => {
    state.onRewardCreate = () => { state.itemLive = false; state.assetLive = false; };
    const res = await harness.request('POST', `/${CHANNEL}`, createBody());
    assert.deepEqual([res.status, res.body.message], [400, 'Library item not found']);
    assert.deepEqual(state.events, ['recheck']);
    assert.equal(state.cleanups.length, 1);
    assert.deepEqual(state.cleanups[0].slice(0, 3), [CHANNEL, 'reward-1', 'sub-1']);
});

test('create: an asset tombstoned while the request waited for the lock (no reward) → 400, nothing saved', async () => {
    const lock = holdLock();
    try {
        const response = harness.request('POST', `/${CHANNEL}`, createBody(false));
        await wait(100);
        state.assetLive = false; // the delete holding the lock tombstoned the asset (the item row is still found)
        lock.release();
        const res = await response;
        assert.deepEqual([res.status, res.body.message], [400, 'Media asset not found']);
        assert.deepEqual(state.events, ['recheck']);
        assert.deepEqual(state.cleanups, []);
    } finally { lock.release(); }
});

test('reassign: new media deleted during the reward step → 400, trigger unchanged, the new reward removed again', async () => {
    state.onRewardCreate = () => { state.itemLive = false; state.assetLive = false; };
    const res = await harness.request('PATCH', `/${CHANNEL}/${triggerID}`, { libraryItemID: String(itemID), reward: { create: true, title: 'Moon' } });
    assert.deepEqual([res.status, res.body.message], [400, 'Library item not found']);
    assert.deepEqual(state.events, ['recheck'], 'no trigger update');
    assert.equal(state.cleanups.length, 1);
    assert.deepEqual(state.cleanups[0].slice(0, 3), [CHANNEL, 'reward-1', 'sub-1']);
});

test('reassign: the new media is re-checked and written under the lock; edits without a media change skip it', async () => {
    const lock = holdLock();
    try {
        const response = harness.request('PATCH', `/${CHANNEL}/${triggerID}`, { libraryItemID: String(itemID) });
        await wait(100);
        assert.deepEqual(state.events, []);
        lock.release();
        assert.equal((await response).status, 200);
        assert.deepEqual(state.events, ['recheck', 'update']);
        assert.deepEqual(state.itemChecks, [{ _id: itemID, channelID: CHANNEL, assetID, isActive: true, deletedAt: null }]);
        assert.deepEqual([state.updates[0].assetID, state.updates[0].libraryItemID], [assetID, itemID]);
    } finally { lock.release(); }

    // Volume only: no media check, no wait for a held lock.
    state.events = [];
    const other = holdLock();
    try {
        const res = await harness.request('PATCH', `/${CHANNEL}/${triggerID}`, { volume: 40 });
        assert.equal(res.status, 200);
        assert.deepEqual(state.events, ['update']);
        // An unrelated edit never writes back its snapshot of the media over a concurrent media change or delete.
        const written = state.updates.at(-1)!;
        for (const field of ['file', 'mediaType', 'assetID', 'libraryItemID']) assert.equal(field in written, false, field);
        assert.equal(written.volume, 40);
    } finally { other.release(); await other.held; }
});
