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

async function fixture(rows: Row[]) {
    const removed: string[] = [];
    const batches: string[][] = [];
    const logs: unknown[] = [];
    const collection = {
        find(filter: { 'deletion.requestedAt': { $lte: Date }; $or?: Array<{ 'deletion.nextAttemptAt': null | { $lte: Date } }> },
            options: { limit: number }) {
            const cutoff = filter['deletion.requestedAt'].$lte;
            const due = filter.$or?.find(clause => clause['deletion.nextAttemptAt'] !== null)?.['deletion.nextAttemptAt']?.$lte;
            return { toArray: async () => rows.filter(row => row.deletedAt && row.deletion && row.deletion.requestedAt <= cutoff &&
                (!due || !row.deletion.nextAttemptAt || row.deletion.nextAttemptAt <= due))
                .sort((a, b) => a.deletion!.requestedAt.getTime() - b.deletion!.requestedAt.getTime()).slice(0, options.limit) };
        },
        async findOne(filter: { _id: mongo.ObjectId; scope: Row['scope'] }) {
            return rows.find(row => row._id.equals(filter._id) && row.scope === filter.scope) ?? null;
        },
        async deleteOne(filter: { _id: mongo.ObjectId }) {
            const index = rows.findIndex(row => row._id.equals(filter._id));
            if (index >= 0) removed.push(rows.splice(index, 1)[0].s3Key);
        },
        async updateOne(filter: { _id: mongo.ObjectId }, update: { $set: { 'deletion.attempts': number; 'deletion.nextAttemptAt': Date } }) {
            const row = rows.find(candidate => candidate._id.equals(filter._id));
            assert(row?.deletion);
            row.deletion.attempts = update.$set['deletion.attempts'];
            row.deletion.nextAttemptAt = update.$set['deletion.nextAttemptAt'];
        },
    };
    const store = await mongoOptimizeStore({ collection: () => collection } as unknown as mongo.Db, 'mediaassets');
    return { removed, batches, logs, sweep: (time = now, fail = false) => store.sweepDeletions(time, {
        async deleteKeys(keys) { batches.push(keys); return fail ? keys : []; },
        log: (_message, details) => logs.push(details), stopping: new AbortController().signal,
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
