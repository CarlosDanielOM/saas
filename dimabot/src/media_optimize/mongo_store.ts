import mongoose, { type mongo } from 'mongoose';
import type { IMediaAsset } from '../schemas/media_asset.schema.js';
import { JOB_LEASE_MS, MAX_ATTEMPTS, type ClaimedMedia, type OptimizeQueue, type OptimizeStore } from './optimize_job.js';
import { MEDIA_OPTIMIZE_VERSION } from './types.js';

const MONGO_TIMEOUT = { timeoutMS: 5_000 };
const DELETION_GRACE_MS = 10 * 60_000;
const DELETION_BATCH_SIZE = 20;
const DELETION_RETRY_MS = 5 * 60_000;
const MAX_DELETION_RETRY_MS = 6 * 60 * 60_000;
const DELETION_PROJECTION = { deletion: 1, 'optimize.pendingKeys': 1, 'variants.s3Key': 1, s3Key: 1, scope: 1, thumbnailAssetID: 1 } as const;

type StoredMediaAsset = IMediaAsset & { deletion?: { attempts?: number; nextAttemptAt?: Date | null } | null };

function isDeletionRecord(value: unknown): value is NonNullable<StoredMediaAsset['deletion']> {
    if (!value || typeof value !== 'object') return false;
    const prototype = Object.getPrototypeOf(value);
    const { requestedAt } = value as { requestedAt?: unknown };
    return (prototype === Object.prototype || prototype === null) &&
        requestedAt instanceof Date && Number.isFinite(requestedAt.getTime());
}

function deletionKeys(asset: Pick<StoredMediaAsset, 's3Key' | 'deletion' | 'optimize' | 'variants'>): string[] {
    const stored = asset.deletion?.keys;
    const pending = asset.optimize?.pendingKeys;
    const variants = Array.isArray(asset.variants) ? asset.variants.map(variant => variant?.s3Key) : [];
    return [asset.s3Key, ...(Array.isArray(stored) ? stored : []), ...(Array.isArray(pending) ? pending : []), ...variants]
        .filter((key): key is string => typeof key === 'string' && key.length > 0);
}

interface DeletionSweep {
    sweepDeletions(now: Date, options: {
        deleteKeys(keys: string[]): Promise<string[]>;
        log(message: string, details?: unknown): void;
        stopping: AbortSignal;
    }): Promise<{ events: number; failed: boolean }>;
}

interface BackfillCounter { _id: string; used: number }
const BACKFILL_COUNTER_ID = 'backfill';

function queueFilter(queue: OptimizeQueue, now: Date): mongo.Filter<IMediaAsset> {
    if (queue === 'backfill') return { optimize: null };
    if (queue === 'exhausted') return {
        'optimize.status': 'running', 'optimize.leaseUntil': { $lte: now }, 'optimize.attempts': { $gte: MAX_ATTEMPTS },
    };
    return { $or: [
        { 'optimize.status': 'pending', $or: [{ 'optimize.nextAttemptAt': null }, { 'optimize.nextAttemptAt': { $lte: now } }] },
        { 'optimize.status': 'running', 'optimize.leaseUntil': { $lte: now }, 'optimize.attempts': { $lt: MAX_ATTEMPTS } },
    ] };
}

function ownership(job: ClaimedMedia, now: Date): mongo.Filter<IMediaAsset> {
    return { _id: new mongoose.mongo.ObjectId(job.id), s3Key: job.s3Key, deletedAt: null, 'optimize.status': 'running',
        'optimize.claim': job.claim, 'optimize.leaseUntil': { $gt: now } };
}

export async function mongoOptimizeStore(database: mongo.Db, collectionName: string, backfillLimit = Infinity): Promise<OptimizeStore & DeletionSweep> {
    const collection = database.collection<StoredMediaAsset>(collectionName);
    const hasOtherLiveThumbnailParent = async (thumbnailAssetID: mongo.ObjectId, parentID: mongo.ObjectId): Promise<boolean> =>
        Boolean(await collection.findOne({ _id: { $ne: parentID }, thumbnailAssetID, deletedAt: null },
            { ...MONGO_TIMEOUT, projection: { _id: 1 } }));
    const budget = Number.isFinite(backfillLimit) && backfillLimit > 0
        ? database.collection<BackfillCounter>('media_optimize_worker_state') : undefined;
    if (budget) await budget.updateOne({ _id: BACKFILL_COUNTER_ID }, { $setOnInsert: { used: 0 } }, { ...MONGO_TIMEOUT, upsert: true });
    return {
        async sweepDeletions(now, { deleteKeys, log, stopping }) {
            const rows = await collection.find({ deletedAt: { $type: 'date' },
                'deletion.requestedAt': { $type: 'date', $lte: new Date(now.getTime() - DELETION_GRACE_MS) },
                // Exact shapes before the limit: arrays would match the dotted paths and could fill every batch.
                $nor: [{ deletion: { $type: 'array' } }, { 'deletion.requestedAt': { $type: 'array' } }],
                $or: [{ 'deletion.nextAttemptAt': null }, { 'deletion.nextAttemptAt': { $lte: now } }],
            }, {
                ...MONGO_TIMEOUT, projection: DELETION_PROJECTION,
                sort: { 'deletion.requestedAt': 1 }, limit: DELETION_BATCH_SIZE,
            }).toArray();
            let events = 0;
            let failed = false;
            let malformed = 0;
            for (const row of rows) {
                if (stopping.aborted) break;
                const { _id, deletion, scope, thumbnailAssetID } = row;
                if (!isDeletionRecord(deletion)) {
                    malformed++;
                    continue;
                }
                const tombstone: mongo.Filter<StoredMediaAsset> = { _id, deletedAt: { $type: 'date' }, 'deletion.requestedAt': deletion.requestedAt };
                events++;
                let sharedSystemAsset = false;
                try {
                    // A thumbnail can also appear in the batch under its own tombstone.
                    sharedSystemAsset = scope === 'system' && await hasOtherLiveThumbnailParent(_id, _id);
                    if (!sharedSystemAsset) {
                        const linked = thumbnailAssetID instanceof mongoose.mongo.ObjectId;
                        const shared = linked && await hasOtherLiveThumbnailParent(thumbnailAssetID, _id);
                        const thumbnail = linked && await collection.findOne({ _id: thumbnailAssetID, scope: 'system' },
                            { ...MONGO_TIMEOUT, projection: DELETION_PROJECTION });
                        const keys = new Set(deletionKeys(row));
                        if (thumbnail) for (const key of deletionKeys(thumbnail)) {
                            // Older parent tombstones can already include the thumbnail keys.
                            if (shared) keys.delete(key);
                            else keys.add(key);
                        }
                        const failedKeys = await deleteKeys([...keys]);
                        if (!failedKeys.length) {
                            // Keep the parent as a retry record until any unshared thumbnail row is gone.
                            if (thumbnail && !shared) await collection.deleteOne({ _id: thumbnail._id, scope: 'system' }, MONGO_TIMEOUT);
                            await collection.deleteOne(tombstone, MONGO_TIMEOUT);
                            continue;
                        }
                        log('Could not delete tombstoned media keys', { id: _id.toHexString(), keys: failedKeys });
                    }
                } catch (error) {
                    log('Could not complete tombstoned media cleanup', { id: _id.toHexString(), error });
                }
                failed ||= !sharedSystemAsset;
                const previous = deletion.attempts ?? 0;
                const attempts = Number.isSafeInteger(previous) && previous > 0 ? previous : 0;
                const delay = Math.min(DELETION_RETRY_MS * 2 ** attempts, MAX_DELETION_RETRY_MS);
                try {
                    await collection.updateOne(tombstone, { $set: {
                        'deletion.attempts': attempts + 1, 'deletion.nextAttemptAt': new Date(now.getTime() + delay),
                    } }, MONGO_TIMEOUT);
                } catch (error) {
                    failed = true;
                    log('Could not schedule tombstoned media retry', { id: _id.toHexString(), error });
                }
            }
            if (malformed) log('Skipping malformed media deletion records', { count: malformed });
            return { events, failed };
        },
        async claim(queue, token, now) {
            const filter: mongo.Filter<IMediaAsset> = { ...queueFilter(queue, now), deletedAt: null,
                scope: { $ne: 'system' }, s3Key: { $not: /^library\/thumbnails\// } };
            const limited = queue === 'backfill' ? budget : undefined;
            if (queue === 'backfill' && backfillLimit === 0) return null;
            if (limited) {
                if (!await collection.findOne(filter, { ...MONGO_TIMEOUT, projection: { _id: 1 } })) return null;
                // Reserve before claiming so a restart or a deleted asset cannot reset the cap.
                const reserved = await limited.updateOne({ _id: BACKFILL_COUNTER_ID, used: { $lt: backfillLimit } },
                    { $inc: { used: 1 } }, MONGO_TIMEOUT);
                if (!reserved.matchedCount) return null;
            }
            // Merge rather than replacing the old state so a reclaimed lease still owns crash-left keys.
            const row = await collection.findOneAndUpdate(filter, [{ $set: {
                optimize: { $mergeObjects: [
                    { version: MEDIA_OPTIMIZE_VERSION, reasons: [], pendingKeys: [], failedKinds: [] }, '$optimize', {
                        status: 'running', claim: token, leaseUntil: new Date(now.getTime() + JOB_LEASE_MS), updatedAt: now,
                        attempts: { $add: [{ $ifNull: ['$optimize.attempts', 0] }, queue === 'exhausted' ? 0 : 1] },
                    },
                ] },
            } }], { ...MONGO_TIMEOUT, sort: { createdAt: -1 }, returnDocument: 'after' });
            if (!row?.optimize) {
                // A definite miss can return its reservation. An uncertain claim keeps it for safety.
                if (!row && limited) await limited.updateOne({ _id: BACKFILL_COUNTER_ID }, { $inc: { used: -1 } }, MONGO_TIMEOUT);
                return null;
            }
            return { id: row._id.toHexString(), s3Key: row.s3Key, fileName: row.originalName || row.fileName,
                mimeType: row.mimeType, mediaType: row.mediaType, bytes: row.bytes, claim: token, optimize: row.optimize };
        },
        async heartbeat(job, now) {
            const result = await collection.updateOne(ownership(job, now), { $set: {
                'optimize.leaseUntil': new Date(now.getTime() + JOB_LEASE_MS), 'optimize.updatedAt': now,
            } }, MONGO_TIMEOUT);
            return result.matchedCount === 1;
        },
        async trackUpload(job, key, now) {
            const result = await collection.updateOne(ownership(job, now), { $addToSet: { 'optimize.pendingKeys': key } }, MONGO_TIMEOUT);
            return result.matchedCount === 1;
        },
        async finish(job, state, probe, variants) {
            const result = await collection.updateOne(ownership(job, state.updatedAt), { $set: {
                optimize: { ...state, claim: null, leaseUntil: null },
                ...(probe ? { probe } : {}), ...(variants ? { variants } : {}),
            } }, MONGO_TIMEOUT);
            return result.matchedCount === 1;
        },
    };
}
