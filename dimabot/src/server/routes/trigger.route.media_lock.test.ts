/**
 * Trigger create and media reassignment re-check their media under the channel's media lock right before the reference
 * is written (after the slow Twitch reward step), so a library delete that ran meanwhile can't leave a trigger on a
 * deleted asset; a reward created by the failed request is removed again, and an edit of the trigger's existing reward
 * is put back. Schemas and the reward service are mocked.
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
    /** The library item is deleted right after the route's first lookup of it. */
    deleteAfterLookup: false,
    /** Runs inside the slow Twitch reward step. */
    onRewardCreate: () => {},
    /** Runs inside each reward patch (n = 0 for the first); a returned value replaces the Twitch reply. */
    onTwitchPatch: (_n: number): Record<string, unknown> | void => {},
    rewardsCreated: 0,
    cleanups: [] as unknown[][],
    twitchPatches: [] as Array<[Record<string, unknown>, string]>,
    rewardDbUpdates: [] as Array<[Record<string, unknown>, Record<string, unknown>]>,
    logged: [] as Array<Record<string, unknown>>,
    events: [] as string[],
    itemChecks: [] as Array<Record<string, unknown>>,
    assetChecks: [] as Array<Record<string, unknown>>,
    updates: [] as Array<Record<string, unknown>>,
    /** The trigger's linked reward (empty = none) and its stored row. */
    triggerRewardID: '',
    storedReward: null as Record<string, unknown> | null,
    /** The trigger update throws, or returns this row. */
    updateThrows: false,
    updateReturns: null as unknown,
    /** The stored reward row still holds what this request wrote (the conditional revert matches), or not. */
    rewardRowOurs: true,
    /** When the revert doesn't match: whether the row still holds the old values (the edit never landed there). */
    rewardRowOld: false
};

mock.module('../../middleware/auth.middleware.js', { namedExports: { authMiddleware: fakeAuthMiddleware } });
mock.module('../services/reward_creation.service.js', { namedExports: {
    createRewardWithEventsub: async () => {
        state.rewardsCreated += 1;
        state.onRewardCreate();
        return { error: false, message: 'ok', status: 201, data: { rewardID: 'reward-1', eventsubID: 'sub-1', isEnabled: true } };
    },
    cleanupRewardArtifacts: async (...args: unknown[]) => { state.cleanups.push(args); },
    patchTwitchReward: async (_channel: string, body: Record<string, unknown>, rewardID: string) => {
        const n = state.twitchPatches.length;
        state.twitchPatches.push([{ ...body }, rewardID]);
        return state.onTwitchPatch(n) ?? { id: rewardID };
    }
} });
const realLogger = await import('../../utils/logger.js');
mock.module('../../utils/logger.js', { namedExports: { ...realLogger,
    error: async (payload: Record<string, unknown>) => { state.logged.push(payload); return { success: true }; } } });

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
mock.method(UserMediaLibraryItemSchema, 'findOne', async () => {
    const found = state.itemLive ? item : null;
    if (state.deleteAfterLookup) state.itemLive = false;
    return found;
});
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
mock.method(TriggerSchema, 'findOne', (filter: Record<string, unknown>) => ('name' in filter
    ? { lean: async () => null } // name taken?
    : Promise.resolve({ _id: triggerID, channelID: CHANNEL, name: 'Moon_fx', libraryItemID: oldItemID, assetID: oldAssetID, file: 'Old',
        mediaType: 'video/mp4', rewardID: state.triggerRewardID })));
mock.method(TriggerSchema.prototype, 'save', async function (this: unknown) { state.events.push('save'); return this; });
mock.method(TriggerSchema, 'countDocuments', async () => 1);
mock.method(TriggerSchema, 'findById', async () => null);
mock.method(TriggerSchema, 'findByIdAndUpdate', async (_id: unknown, doc: Record<string, unknown>) => {
    state.events.push('update');
    if (state.updateThrows) throw new Error('database unreachable');
    state.updates.push(doc);
    return state.updateReturns;
});
mock.method(MediaAssetSchema, 'updateOne', async () => ({ matchedCount: 1 }));
// Awaited directly (the reward edit) or with .lean() (the linked reward read before the trigger update).
mock.method(RedemptionRewardSchema, 'findOne', () => Object.assign(Promise.resolve(state.storedReward), { lean: async () => state.storedReward }));
mock.method(RedemptionRewardSchema, 'findOneAndUpdate', async (filter: Record<string, unknown>, update: Record<string, unknown>) => {
    state.rewardDbUpdates.push([filter, { ...update }]);
    return state.rewardRowOurs ? { ...update } : null;
});
mock.method(RedemptionRewardSchema, 'exists', async () => (state.rewardRowOld ? { _id: 'row' } : null));

const harness = await startRouter('/triggers', triggerRoute);
after(() => harness.close());

beforeEach(() => {
    harnessState.user = { id: CHANNEL, login: 'chan', display_name: 'Chan' };
    state.itemLive = true; state.assetLive = true; state.deleteAfterLookup = false; state.onRewardCreate = () => {}; state.onTwitchPatch = () => {};
    state.rewardsCreated = 0; state.cleanups = []; state.twitchPatches = []; state.rewardDbUpdates = []; state.logged = [];
    state.events = []; state.itemChecks = []; state.assetChecks = []; state.updates = [];
    state.triggerRewardID = ''; state.storedReward = null; state.updateThrows = false;
    state.updateReturns = { _id: triggerID, channelID: CHANNEL, name: 'Moon_fx', rewardID: '' };
    state.rewardRowOurs = true; state.rewardRowOld = false;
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
    assert.deepEqual(state.events, ['recheck', 'recheck'], 'early check passed, locked re-check failed: no trigger update');
    assert.equal(state.cleanups.length, 1);
    assert.deepEqual(state.cleanups[0].slice(0, 3), [CHANNEL, 'reward-1', 'sub-1']);
});

test('reassign: the new media is re-checked and written under the lock; edits without a media change skip it', async () => {
    const lock = holdLock();
    try {
        const response = harness.request('PATCH', `/${CHANNEL}/${triggerID}`, { libraryItemID: String(itemID) });
        await wait(100);
        assert.deepEqual(state.events, ['recheck'], 'only the early, unlocked check while a delete holds the lock');
        lock.release();
        assert.equal((await response).status, 200);
        assert.deepEqual(state.events, ['recheck', 'recheck', 'update']);
        const check = { _id: itemID, channelID: CHANNEL, assetID, isActive: true, deletedAt: null };
        assert.deepEqual(state.itemChecks, [check, check]);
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

const storedReward = () => ({ channelID: CHANNEL, rewardID: 'reward-9', eventsubID: 'sub-9', title: 'Moon', prompt: 'old prompt', cost: 100,
    cooldown: 0, isEnabled: true, message: '$(trigger.send Moon_fx)', backgroundColor: '#112233' });
const editBody = () => ({ libraryItemID: String(itemID), name: 'Sun_fx', reward: { title: 'Sun', cost: 500, backgroundColor: '#ffffff' } });

test('reassign: media already gone at the early check → 400 before any Twitch call (no reward created or edited)', async () => {
    state.triggerRewardID = 'reward-9'; state.storedReward = storedReward(); state.deleteAfterLookup = true;
    let res = await harness.request('PATCH', `/${CHANNEL}/${triggerID}`, editBody());
    assert.deepEqual([res.status, res.body.message], [400, 'Library item not found']);
    assert.deepEqual([state.twitchPatches, state.rewardDbUpdates, state.events], [[], [], ['recheck']]);

    // No linked reward yet, one requested: never created.
    state.triggerRewardID = ''; state.storedReward = null; state.itemLive = true; state.events = [];
    res = await harness.request('PATCH', `/${CHANNEL}/${triggerID}`, { libraryItemID: String(itemID), reward: { create: true, title: 'Moon' } });
    assert.deepEqual([res.status, state.rewardsCreated, state.cleanups, state.events], [400, 0, [], ['recheck']]);
});

test('reassign: media gone at the locked re-check after the existing reward was edited → the old values go back to Twitch and the row', async () => {
    state.triggerRewardID = 'reward-9'; state.storedReward = storedReward();
    state.onTwitchPatch = (n) => { if (n === 0) { state.itemLive = false; } }; // deleted while Twitch applied the edit
    const res = await harness.request('PATCH', `/${CHANNEL}/${triggerID}`, editBody());
    assert.deepEqual([res.status, res.body.message], [400, 'Library item not found']);
    assert.deepEqual(state.twitchPatches, [
        [{ title: 'Sun', cost: 500, background_color: '#ffffff', backgroundColor: '#ffffff', message: '$(trigger.send Sun_fx)' }, 'reward-9'],
        [{ title: 'Moon', cost: 100, background_color: '#112233', backgroundColor: '#112233' }, 'reward-9']
    ], 'the edit (renamed message included), then its revert with the stored values (Twitch gets only the fields Twitch keeps)');
    const where = { channelID: CHANNEL, rewardID: 'reward-9' };
    const applied = { title: 'Sun', cost: 500, message: '$(trigger.send Sun_fx)', backgroundColor: '#ffffff' };
    assert.deepEqual(state.rewardDbUpdates, [
        [where, applied],
        // Only a row that still holds what this request wrote is put back.
        [{ ...where, ...applied }, { title: 'Moon', cost: 100, message: '$(trigger.send Moon_fx)', backgroundColor: '#112233' }]
    ]);
    assert.deepEqual(state.events, ['recheck', 'recheck'], 'no trigger update');
    assert.deepEqual(state.cleanups, [], 'an existing reward is never removed');
});

test('reassign: a revert Twitch refuses is logged, not thrown; the stored row still goes back', async () => {
    state.triggerRewardID = 'reward-9'; state.storedReward = storedReward();
    state.onTwitchPatch = (n) => {
        if (n === 0) { state.itemLive = false; return; }
        return { error: 'Unauthorized', message: 'token expired' };
    };
    const res = await harness.request('PATCH', `/${CHANNEL}/${triggerID}`, editBody());
    assert.deepEqual([res.status, res.body.message], [400, 'Library item not found']);
    assert.equal(state.twitchPatches.length, 2);
    assert.equal(state.rewardDbUpdates.length, 2);
    assert.deepEqual(state.rewardDbUpdates[1][1].message, '$(trigger.send Moon_fx)', 'the bot keeps running the saved trigger name');
    const logged = state.logged.find((entry) => entry.error === 'Reward edit not reverted');
    assert(logged, 'the failure is logged');
    assert.match(String(logged.message), /Twitch/);
    assert.equal(logged.reason, 'token expired');
});

test('update: a trigger update that throws removes the reward this request created; a throw after the update keeps it', async () => {
    state.updateThrows = true;
    let res = await harness.request('PATCH', `/${CHANNEL}/${triggerID}`, { volume: 40, reward: { create: true, title: 'Moon' } });
    assert.equal(res.status, 500);
    assert.equal(state.rewardsCreated, 1);
    assert.equal(state.cleanups.length, 1);
    assert.deepEqual(state.cleanups[0].slice(0, 3), [CHANNEL, 'reward-1', 'sub-1']);

    // The trigger row was written (it now links the new reward); building the response fails afterwards: the reward stays.
    state.updateThrows = false; state.cleanups = [];
    state.updateReturns = { rewardID: 'reward-1', toObject() { throw new Error('response failed'); } };
    res = await harness.request('PATCH', `/${CHANNEL}/${triggerID}`, { volume: 40, reward: { create: true, title: 'Moon' } });
    assert.equal(res.status, 500);
    assert.deepEqual(state.cleanups, []);
});

test('reassign: a reward edited again elsewhere meanwhile is not reverted (neither the row nor Twitch); the skip is logged', async () => {
    state.triggerRewardID = 'reward-9'; state.storedReward = storedReward();
    state.onTwitchPatch = (n) => { if (n === 0) { state.itemLive = false; state.rewardRowOurs = false; } };
    const res = await harness.request('PATCH', `/${CHANNEL}/${triggerID}`, editBody());
    assert.deepEqual([res.status, res.body.message], [400, 'Library item not found']);
    assert.equal(state.twitchPatches.length, 1, 'only the edit itself: the newer values on Twitch are kept');
    assert.equal(state.rewardDbUpdates.length, 2, 'the edit, then the conditional revert that matched nothing');
    assert(state.logged.some((entry) => entry.error === 'Reward edit not reverted' && /changed again/.test(String(entry.message))));
});

test('reassign: a row edit that never landed still gets its Twitch edit reverted', async () => {
    state.triggerRewardID = 'reward-9'; state.storedReward = storedReward();
    state.onTwitchPatch = (n) => { if (n === 0) { state.itemLive = false; state.rewardRowOurs = false; state.rewardRowOld = true; } };
    const res = await harness.request('PATCH', `/${CHANNEL}/${triggerID}`, editBody());
    assert.equal(res.status, 400);
    assert.equal(state.twitchPatches.length, 2, 'the edit, then its revert on Twitch');
    assert.equal(state.twitchPatches[1][0].title, 'Moon');
});

test('update: a trigger deleted while the request ran → 404 and the reward this request created is removed again', async () => {
    state.updateReturns = null;
    const res = await harness.request('PATCH', `/${CHANNEL}/${triggerID}`, { volume: 40, reward: { create: true, title: 'Moon' } });
    assert.deepEqual([res.status, res.body.message], [404, 'Trigger not found']);
    assert.equal(state.rewardsCreated, 1);
    assert.equal(state.cleanups.length, 1);
    assert.deepEqual(state.cleanups[0].slice(0, 3), [CHANNEL, 'reward-1', 'sub-1']);
});

test('reassign: a rename-only reward edit is reverted on the row without a Twitch call; an empty stored colour is never sent', async () => {
    state.triggerRewardID = 'reward-9'; state.storedReward = storedReward();
    state.onTwitchPatch = (n) => { if (n === 0) { state.itemLive = false; } };
    let res = await harness.request('PATCH', `/${CHANNEL}/${triggerID}`, { libraryItemID: String(itemID), name: 'Sun_fx' });
    assert.equal(res.status, 400);
    assert.equal(state.twitchPatches.length, 1, 'the rename reached Twitch with the edit; its revert (message only) needs no Twitch call');
    assert.deepEqual(state.rewardDbUpdates[1][1], { message: '$(trigger.send Moon_fx)' });

    state.twitchPatches = []; state.rewardDbUpdates = []; state.itemLive = true; state.events = [];
    state.storedReward = { ...storedReward(), backgroundColor: '' };
    state.onTwitchPatch = (n) => { if (n === 0) { state.itemLive = false; } };
    res = await harness.request('PATCH', `/${CHANNEL}/${triggerID}`, editBody());
    assert.equal(res.status, 400);
    const revert = state.twitchPatches[1][0];
    assert.equal('background_color' in revert || 'backgroundColor' in revert, false, 'no empty colour to Twitch');
    assert.deepEqual([revert.title, revert.cost], ['Moon', 100]);
    assert.equal(state.rewardDbUpdates[1][1].backgroundColor, '', 'the row still gets its old (empty) colour back');
});
