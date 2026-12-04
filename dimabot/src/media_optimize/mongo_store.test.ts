import assert from 'node:assert/strict';
import { test } from 'node:test';
import mongoose, { type mongo } from 'mongoose';
import { mongoOptimizeStore } from './mongo_store.js';

const now = new Date('2026-12-04T02:00:00Z');
const requestedAt = new Date(now.getTime() - 11 * 60_000);

interface Row {
    _id: mongo.ObjectId;
    scope: 'private' | 'system';
    s3Key: string;
    deletedAt: Date | null;
    thumbnailAssetID?: mongo.ObjectId;
    deletion?: { requestedAt: Date; keys?: unknown; attempts?: number; nextAttemptAt?: Date | null };
    optimize?: { pendingKeys?: unknown };
    variants?: unknown;
}

function tombstone(s3Key: string): Row {
    return { _id: new mongoose.mongo.ObjectId(), scope: 'private', s3Key, deletedAt: requestedAt, deletion: { requestedAt, keys: [] } };
}

async function fixture(rows: Row[], backoffErrorKey?: string) {
    const removed: string[] = [];
    const batches: string[][] = [];
    const logs: Array<{ message: string; details?: unknown }> = [];
    const deletionDate = (row: Row): Date | undefined => {
        // A Mongo dotted query also matches a date through either of these array paths.
        const deletion = Array.isArray(row.deletion) ? row.deletion[0] : row.deletion;
        const date = deletion?.requestedAt;
        return Array.isArray(date) ? date[0] : date;
    };
    const collection = {
        find(filter: { 'deletion.requestedAt': { $lte: Date }; $or?: Array<{ 'deletion.nextAttemptAt': null | { $lte: Date } }>; $nor?: unknown[] },
            options: { limit: number }) {
            const cutoff = filter['deletion.requestedAt'].$lte;
            const due = filter.$or?.find(clause => clause['deletion.nextAttemptAt'] !== null)?.['deletion.nextAttemptAt']?.$lte;
            // `$nor` on the array shapes (as the store sends it) keeps array-shaped tombstones out before the limit.
            const shaped = (row: Row) => !filter.$nor || (!Array.isArray(row.deletion) && !Array.isArray(row.deletion?.requestedAt));
            return { toArray: async () => rows.filter(row => row.deletedAt && shaped(row) && deletionDate(row)! <= cutoff &&
                (!due || !row.deletion?.nextAttemptAt || row.deletion.nextAttemptAt <= due))
                .sort((a, b) => deletionDate(a)!.getTime() - deletionDate(b)!.getTime()).slice(0, options.limit) };
        },
        async findOne(filter: { _id: mongo.ObjectId; scope: Row['scope'] } |
            { _id: { $ne: mongo.ObjectId }; thumbnailAssetID: mongo.ObjectId; deletedAt: null }) {
            if ('thumbnailAssetID' in filter) {
                return rows.find(row => !row._id.equals(filter._id.$ne) && row.deletedAt === filter.deletedAt &&
                    row.thumbnailAssetID?.equals(filter.thumbnailAssetID)) ?? null;
            }
            return rows.find(row => row._id.equals(filter._id) && row.scope === filter.scope) ?? null;
        },
        async deleteOne(filter: { _id: mongo.ObjectId }) {
            const index = rows.findIndex(row => row._id.equals(filter._id));
            if (index >= 0) removed.push(rows.splice(index, 1)[0].s3Key);
        },
        async updateOne(filter: { _id: mongo.ObjectId }, update: { $set: { 'deletion.attempts': number; 'deletion.nextAttemptAt': Date } }) {
            const row = rows.find(candidate => candidate._id.equals(filter._id));
            assert(row?.deletion);
            if (row.s3Key === backoffErrorKey) throw new Error('simulated Mongo timeout');
            row.deletion.attempts = update.$set['deletion.attempts'];
            row.deletion.nextAttemptAt = update.$set['deletion.nextAttemptAt'];
        },
    };
    const store = await mongoOptimizeStore({ collection: () => collection } as unknown as mongo.Db, 'mediaassets');
    return { removed, batches, logs, sweep: (time = now, fail: boolean | string = false) => store.sweepDeletions(time, {
        async deleteKeys(keys) { batches.push(keys); return fail === true || (typeof fail === 'string' && keys.includes(fail)) ? keys : []; },
        log: (message, details) => logs.push({ message, details }), stopping: new AbortController().signal,
    }) };
}

test('parent sweep removes the linked system thumbnail after the whole S3 batch succeeds', async () => {
    const parent = tombstone('original.mp4');
    const thumb: Row = { _id: new mongoose.mongo.ObjectId(), scope: 'system', s3Key: 'thumbnail.jpg', deletedAt: null };
    parent.thumbnailAssetID = thumb._id;
    const rows = [parent, thumb];
    const { sweep, removed, batches } = await fixture(rows);
    assert.deepEqual(await sweep(now, true), { events: 1, failed: true });
    assert.deepEqual(batches, [['original.mp4', 'thumbnail.jpg']]);
    assert.deepEqual(removed, []);
    assert.deepEqual(rows, [parent, thumb]);
    assert.deepEqual(await sweep(new Date(now.getTime() + 5 * 60_000)), { events: 1, failed: false });
    assert.deepEqual(removed, ['thumbnail.jpg', 'original.mp4']);
});

test('malformed key containers and entries do not stop the sweep or produce unintended S3 keys', async () => {
    const nonArrays = tombstone('original.mp4');
    nonArrays.deletion!.keys = 'not-an-array';
    nonArrays.variants = { s3Key: 'not-an-array' };
    nonArrays.optimize = { pendingKeys: 'not-an-array' };
    nonArrays.thumbnailAssetID = new mongoose.mongo.ObjectId();
    const badEntries = tombstone('second.mp4');
    badEntries.deletion!.keys = [null, 44, '', 'recorded'];
    badEntries.variants = [null, false, { s3Key: '' }, { s3Key: ['wrong-type'] }, { s3Key: 'copy' }];
    badEntries.optimize = { pendingKeys: ['copy', '', {}, 'pending'] };
    const { sweep, batches } = await fixture([nonArrays, badEntries]);
    assert.deepEqual(await sweep(), { events: 2, failed: false });
    assert.deepEqual(batches, [['original.mp4'], ['second.mp4', 'recorded', 'copy', 'pending']]);
});

test('failed tombstones back off, allowing later rows through the 20-row batch', async () => {
    const blocked = Array.from({ length: 20 }, (_, index) => tombstone(`blocked-${index}`));
    const later = tombstone('later');
    later.deletion!.requestedAt = new Date(requestedAt.getTime() + 1);
    const { sweep, removed, logs } = await fixture([...blocked, later]);
    assert.deepEqual(await sweep(now, true), { events: 20, failed: true });
    assert.equal(logs.length, 20);
    const retry = new Date(now.getTime() + 5 * 60_000);
    assert(blocked.every(row => row.deletion?.attempts === 1 && row.deletion.nextAttemptAt?.getTime() === retry.getTime()));
    assert.deepEqual(await sweep(now), { events: 1, failed: false });
    assert.deepEqual(removed, ['later']);
    assert.deepEqual(await sweep(retry, true), { events: 20, failed: true });
    assert(blocked.every(row => row.deletion?.attempts === 2 && row.deletion.nextAttemptAt?.getTime() === retry.getTime() + 10 * 60_000));
});

test('deletion retries are capped at six hours', async () => {
    const row = tombstone('persistently-failing');
    row.deletion!.attempts = 12;
    const { sweep } = await fixture([row]);
    assert.deepEqual(await sweep(now, true), { events: 1, failed: true });
    assert.equal(row.deletion!.attempts, 13);
    assert.equal(row.deletion!.nextAttemptAt?.getTime(), now.getTime() + 6 * 60 * 60_000);
});

test('a failed backoff write does not stop cleanup of the next row', async () => {
    const failing = tombstone('failed-storage');
    const later = tombstone('later');
    const { sweep, removed, logs } = await fixture([failing, later], failing.s3Key);
    assert.deepEqual(await sweep(now, failing.s3Key), { events: 2, failed: true });
    assert.deepEqual(removed, [later.s3Key]);
    assert.equal(failing.deletion!.nextAttemptAt, undefined);
    assert.deepEqual(logs.map(entry => entry.message), [
        'Could not delete tombstoned media keys', 'Could not schedule tombstoned media retry',
    ]);
});

test('array-shaped deletion records are filtered out by the query (before the batch limit) and never swept', async () => {
    const array = tombstone('array-tombstone');
    Object.assign(array, { deletion: [array.deletion] });
    const arrayDate = tombstone('array-requested-at');
    Object.assign(arrayDate.deletion!, { requestedAt: [requestedAt] });
    const valid = tombstone('valid');
    const { sweep, removed, batches, logs } = await fixture([array, arrayDate, valid]);
    assert.deepEqual(await sweep(), { events: 1, failed: false });
    assert.deepEqual(removed, [valid.s3Key]);
    assert.deepEqual(batches, [[valid.s3Key]]);
    assert.deepEqual(logs, []);
});

test('another live parent protects the thumbnail row and its stored snapshot keys', async () => {
    const thumb: Row = { ...tombstone('shared.jpg'), scope: 'system' };
    const thumbnailVariant = 'shared-variant.webp';
    thumb.variants = [{ s3Key: thumbnailVariant }];
    const parent = tombstone('deleted-parent');
    parent.thumbnailAssetID = thumb._id;
    parent.deletion!.keys = [thumb.s3Key, thumbnailVariant];
    const liveParent: Row = { ...tombstone('live-parent'), thumbnailAssetID: thumb._id, deletedAt: null, deletion: undefined };
    const rows = [parent, thumb, liveParent];
    const { sweep, removed, batches } = await fixture(rows);

    assert.deepEqual(await sweep(), { events: 2, failed: false });
    assert.deepEqual(batches, [[parent.s3Key]]);
    assert.deepEqual(removed, [parent.s3Key]);
    assert.deepEqual(rows, [thumb, liveParent]);
    assert.equal(thumb.deletion?.nextAttemptAt?.getTime(), now.getTime() + 5 * 60_000);

    liveParent.deletedAt = now;
    assert.deepEqual(await sweep(new Date(now.getTime() + 5 * 60_000)), { events: 1, failed: false });
    assert.deepEqual(batches, [[parent.s3Key], [thumb.s3Key, thumbnailVariant]]);
    assert.deepEqual(removed, [parent.s3Key, thumb.s3Key]);
});

test('twenty older array-shaped tombstones never fill the batch ahead of a valid one', async () => {
    const malformed = Array.from({ length: 20 }, (_, index) => {
        const row = tombstone(`array-${index}`);
        Object.assign(row, { deletion: [row.deletion] });
        return row;
    });
    const valid = tombstone('valid-after-malformed');
    valid.deletion!.requestedAt = new Date(requestedAt.getTime() + 1000);
    const { sweep, removed } = await fixture([...malformed, valid]);
    assert.deepEqual(await sweep(), { events: 1, failed: false });
    assert.deepEqual(removed, [valid.s3Key]);
});
