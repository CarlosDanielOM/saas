import mongoose, { type mongo } from 'mongoose';
import type { IMediaAsset } from '../schemas/media_asset.schema.js';
import { JOB_LEASE_MS, MAX_ATTEMPTS, type ClaimedMedia, type OptimizeQueue, type OptimizeStore } from './optimize_job.js';
import { MEDIA_OPTIMIZE_VERSION } from './types.js';

const MONGO_TIMEOUT = { timeoutMS: 5_000 };
const DELETION_GRACE_MS = 10 * 60_000;
const DELETION_BATCH_SIZE = 20;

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
    const collection = database.collection<IMediaAsset>(collectionName);
    const budget = Number.isFinite(backfillLimit) && backfillLimit > 0
        ? database.collection<BackfillCounter>('media_optimize_worker_state') : undefined;
    if (budget) await budget.updateOne({ _id: BACKFILL_COUNTER_ID }, { $setOnInsert: { used: 0 } }, { ...MONGO_TIMEOUT, upsert: true });
    return {
        async sweepDeletions(now, { deleteKeys, log, stopping }) {
            const rows = await collection.find({ deletedAt: { $type: 'date' },
                'deletion.requestedAt': { $lte: new Date(now.getTime() - DELETION_GRACE_MS) } }, {
                ...MONGO_TIMEOUT, projection: { deletion: 1, 'optimize.pendingKeys': 1, 'variants.s3Key': 1, s3Key: 1 },
                sort: { 'deletion.requestedAt': 1 }, limit: DELETION_BATCH_SIZE,
            }).toArray();
            let events = 0;
            let failed = false;
            for (const { _id, deletion, optimize, variants, s3Key } of rows) {
                if (stopping.aborted) break;
                if (!deletion) continue;
                const keys = [...new Set([s3Key, ...deletion.keys, ...(optimize?.pendingKeys ?? []),
                    ...(variants ?? []).map(variant => variant.s3Key)])];
                const failedKeys = await deleteKeys(keys);
                events++;
                if (failedKeys.length) {
                    failed = true;
                    log('Could not delete tombstoned media keys', { id: _id.toHexString(), keys: failedKeys });
                    continue;
                }
                await collection.deleteOne({ _id, deletedAt: { $type: 'date' }, 'deletion.requestedAt': deletion.requestedAt }, MONGO_TIMEOUT);
            }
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
