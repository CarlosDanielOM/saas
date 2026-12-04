import type { PipelineStage } from 'mongoose';
import { MediaAssetSchema } from '../schemas/media_asset.schema.js';
import { UserMediaLibraryItemSchema } from '../schemas/user_media_library_item.schema.js';
import { TriggerSchema } from '../schemas/trigger.schema.js';
import { deleteS3Keys } from './s3.js';
import { withTriggerMediaLock } from '../overlays/trigger_media_lock.js';
import {
    DOMDIMABOT_SITE_OWNER_CHANNEL_ID,
    DOMDIMABOT_SITE_OWNER_CHANNEL_NAME,
    DOMDIMABOT_SITE_OWNER_USER_ID
} from '../server/services/media_library.service.js';

/** The immediate storage delete runs under the channel's media lock, so it is bounded; the sweeper retries the rest. */
const IMMEDIATE_DELETE_TIMEOUT_MS = 10_000;

export interface TombstonedMediaAsset {
    assetID: string;
    /** Every storage key the delete covered (the row's own keys plus its thumbnail's). */
    keys: string[];
    /** Storage keys the immediate delete could not remove (already logged; the sweeper retries them). */
    failedKeys: string[];
}

/** Every storage key a MediaAsset row owns: the original, its optimized copies and keys a worker claim may have uploaded. */
export function mediaAssetStorageKeys(asset: { s3Key?: unknown; variants?: unknown; optimize?: unknown }): string[] {
    const keys: string[] = [];
    if (typeof asset.s3Key === 'string') keys.push(asset.s3Key);
    for (const variant of Array.isArray(asset.variants) ? asset.variants : []) {
        if (variant && typeof variant === 'object' && typeof (variant as { s3Key?: unknown }).s3Key === 'string') {
            keys.push((variant as { s3Key: string }).s3Key);
        }
    }
    const pendingKeys = asset.optimize && typeof asset.optimize === 'object' ? (asset.optimize as { pendingKeys?: unknown }).pendingKeys : undefined;
    for (const key of Array.isArray(pendingKeys) ? pendingKeys : []) {
        if (typeof key === 'string') keys.push(key);
    }
    return [...new Set(keys.filter((key) => key.length > 0))];
}

/** Aggregation test: `value` is a non-empty string. */
function nonEmptyString(value: string): Record<string, unknown> {
    return { $and: [{ $eq: [{ $type: value }, 'string'] }, { $ne: [value, ''] }] };
}

/** The same key set as `mediaAssetStorageKeys`, evaluated by Mongo on the row as the update applies. */
const OWNED_KEYS_EXPRESSION = {
    $setUnion: [
        { $cond: [nonEmptyString('$s3Key'), ['$s3Key'], []] },
        {
            $map: {
                input: {
                    $filter: {
                        input: { $cond: [{ $isArray: ['$variants'] }, '$variants', []] },
                        as: 'variant',
                        cond: nonEmptyString('$$variant.s3Key')
                    }
                },
                as: 'variant',
                in: '$$variant.s3Key'
            }
        },
        {
            $filter: {
                input: { $cond: [{ $isArray: ['$optimize.pendingKeys'] }, '$optimize.pendingKeys', []] },
                as: 'key',
                cond: nonEmptyString('$$key')
            }
        }
    ]
};

/**
 * The tombstone update (MEDIA_OPTIMIZE.md → Delete). An update pipeline, so `deletion.keys` is computed from the row
 * exactly as it is when the delete applies: a copy the worker tracked or published a moment before is included, and
 * once `deletedAt` is set the worker can neither track nor publish another (its ownership filter needs
 * `deletedAt: null`). The claim and lease are cleared so no worker keeps the row.
 */
export function mediaAssetTombstoneUpdate(now: Date): PipelineStage.Set[] {
    return [{
        $set: {
            deletedAt: now,
            deletion: { requestedAt: now, keys: OWNED_KEYS_EXPRESSION },
            optimize: {
                $cond: [
                    { $eq: [{ $type: '$optimize' }, 'object'] },
                    { $mergeObjects: ['$optimize', { claim: null, leaseUntil: null }] },
                    '$optimize'
                ]
            }
        }
    }];
}

function tombstoneKeys(row: { deletion?: unknown; s3Key?: unknown; variants?: unknown; optimize?: unknown }): string[] {
    const stored = row.deletion && typeof row.deletion === 'object' ? (row.deletion as { keys?: unknown }).keys : undefined;
    return Array.isArray(stored)
        ? [...new Set(stored.filter((key): key is string => typeof key === 'string' && key.length > 0))]
        : mediaAssetStorageKeys(row);
}

/**
 * Deletes one live MediaAsset row by the delete protocol (MEDIA_OPTIMIZE.md → Delete): one atomic
 * `findOneAndUpdate({ ...filter, deletedAt: null })` sets `deletedAt` and `deletion: { requestedAt, keys }` (original,
 * every copy, every pending key) and clears the optimize claim; its thumbnail row, unless another live parent still
 * links the same thumbnail, is tombstoned the same way and its key added to the parent's `deletion.keys`; then every key
 * is deleted from storage at once. The media-optimize sweeper
 * deletes the keys again 10 minutes later and removes the rows. Storage failures are logged with their keys, never thrown.
 * Null when nothing matched (already deleted, or changed meanwhile, e.g. promoted to public).
 */
export async function tombstoneMediaAsset(filter: Record<string, unknown>): Promise<TombstonedMediaAsset | null> {
    const now = new Date();
    const asset = await MediaAssetSchema.findOneAndUpdate({ ...filter, deletedAt: null }, mediaAssetTombstoneUpdate(now), { new: true }).lean();
    if (!asset) {
        return null;
    }

    const assetID = String(asset._id);
    const keys = tombstoneKeys(asset);
    if (asset.thumbnailAssetID) {
        let thumbnailKeys: string[] = [];
        try {
            // A thumbnail another live parent still links stays (same rule as the sweeper).
            const shared = await MediaAssetSchema.exists({ _id: { $ne: asset._id }, thumbnailAssetID: asset.thumbnailAssetID, deletedAt: null });
            const thumbnail = shared ? null : await MediaAssetSchema.findOneAndUpdate(
                { _id: asset.thumbnailAssetID, scope: 'system', deletedAt: null }, mediaAssetTombstoneUpdate(now), { new: true }).lean();
            thumbnailKeys = thumbnail ? tombstoneKeys(thumbnail).filter((key) => !keys.includes(key)) : [];
        } catch (err) {
            console.error('media: thumbnail tombstone failed', assetID, String(asset.thumbnailAssetID),
                err instanceof Error ? err.message : String(err));
        }
        if (thumbnailKeys.length > 0) {
            keys.push(...thumbnailKeys);
            try {
                await MediaAssetSchema.updateOne({ _id: asset._id, deletedAt: { $ne: null } },
                    { $addToSet: { 'deletion.keys': { $each: thumbnailKeys } } });
            } catch (err) {
                // The thumbnail row still carries its own deletion.keys for the sweeper.
                console.error('media: thumbnail key not added to the tombstone', assetID,
                    err instanceof Error ? err.message : String(err));
            }
        }
    }

    // Bounded: callers hold the channel's media lock. Keys not deleted in time stay in the tombstone for the sweeper.
    const failedKeys = await deleteS3Keys(keys, { signal: AbortSignal.timeout(IMMEDIATE_DELETE_TIMEOUT_MS) });
    if (failedKeys.length > 0) {
        console.error('media: storage delete failed', assetID, failedKeys);
    }
    return { assetID, keys, failedKeys };
}

export interface CleanupChannelMediaOptions {
    channelID: string;
    userID: string;
}

export interface CleanupChannelMediaResult {
    libraryItemsRemoved: number;
    privateAssetsDeleted: number;
    publicAssetsTransferred: number;
    assetCountsUpdated: number;
}

/**
 * Removes a channel's media library (account or channel deletion): unreferenced private assets are tombstoned, public
 * ones handed to the site owner, other assets' counts updated. Runs under the channel's media lock (never call it while
 * holding that lock).
 */
export async function cleanupChannelMediaOwnership(options: CleanupChannelMediaOptions): Promise<CleanupChannelMediaResult> {
    return withTriggerMediaLock(options.channelID, () => cleanupChannelMediaOwnershipLocked(options));
}

async function cleanupChannelMediaOwnershipLocked(options: CleanupChannelMediaOptions): Promise<CleanupChannelMediaResult> {
    const { channelID, userID } = options;

    const libraryItems = await UserMediaLibraryItemSchema.find({
        channelID,
        isActive: true,
        deletedAt: null
    });

    if (libraryItems.length === 0) {
        return {
            libraryItemsRemoved: 0,
            privateAssetsDeleted: 0,
            publicAssetsTransferred: 0,
            assetCountsUpdated: 0
        };
    }

    const now = new Date();
    const assetIds = Array.from(new Set(libraryItems.map((item) => String(item.assetID))));
    const assets = await MediaAssetSchema.find({
        _id: { $in: assetIds },
        deletedAt: null
    });
    const assetMap = new Map(assets.map((asset) => [String(asset._id), asset]));

    let libraryItemsRemoved = 0;
    let privateAssetsDeleted = 0;
    let publicAssetsTransferred = 0;
    let assetCountsUpdated = 0;

    // References that remain once this channel's library items are gone (they are hidden only after the tombstones).
    const removedItemIDs = libraryItems.map((item) => item._id);
    const plans: Array<{ asset: (typeof assets)[number]; remainingLibraryCount: number; triggerReferenceCount: number }> = [];
    for (const assetId of assetIds) {
        const asset = assetMap.get(assetId);
        if (!asset) {
            continue;
        }
        const remainingLibraryCount = await UserMediaLibraryItemSchema.countDocuments({
            assetID: asset._id,
            _id: { $nin: removedItemIDs },
            isActive: true,
            deletedAt: null
        });
        const triggerReferenceCount = await TriggerSchema.countDocuments({
            assetID: asset._id
        });
        plans.push({ asset, remainingLibraryCount, triggerReferenceCount });
    }

    // 1. Tombstones (with their storage keys) before any library item is hidden: if this stops halfway, the items are
    //    still active and a retry finishes the job (tombstoned assets are no longer found, so they are not deleted twice).
    const settled = new Set<string>();
    for (const { asset, remainingLibraryCount, triggerReferenceCount } of plans) {
        if (asset.scope === 'private' && remainingLibraryCount === 0 && triggerReferenceCount === 0) {
            if (await tombstoneMediaAsset({ _id: asset._id, scope: 'private' })) {
                privateAssetsDeleted += 1;
            }
            settled.add(String(asset._id));
        }
    }

    // 2. The library items.
    for (const libraryItem of libraryItems) {
        libraryItem.isActive = false;
        libraryItem.deletedAt = now;
        await libraryItem.save();
        libraryItemsRemoved += 1;
    }

    // 3. Counts and ownership of the assets that stay.
    for (const { asset, remainingLibraryCount, triggerReferenceCount } of plans) {
        if (settled.has(String(asset._id))) {
            continue;
        }

        if (asset.scope === 'private') {
            await MediaAssetSchema.updateOne({ _id: asset._id, deletedAt: null }, {
                $set: {
                    libraryCount: remainingLibraryCount,
                    triggerReferenceCount
                }
            });
            assetCountsUpdated += 1;
            continue;
        }

        const shouldTransferOwnership = asset.ownerUserID === userID || asset.ownerChannelID === channelID;
        await MediaAssetSchema.updateOne({ _id: asset._id, deletedAt: null }, {
            $set: {
                ownerUserID: shouldTransferOwnership ? DOMDIMABOT_SITE_OWNER_USER_ID : asset.ownerUserID,
                ownerChannelID: shouldTransferOwnership ? DOMDIMABOT_SITE_OWNER_CHANNEL_ID : asset.ownerChannelID,
                ownerChannelName: shouldTransferOwnership ? DOMDIMABOT_SITE_OWNER_CHANNEL_NAME : asset.ownerChannelName,
                libraryCount: remainingLibraryCount,
                triggerReferenceCount
            }
        });

        if (shouldTransferOwnership) {
            publicAssetsTransferred += 1;
        }

        assetCountsUpdated += 1;
    }

    return {
        libraryItemsRemoved,
        privateAssetsDeleted,
        publicAssetsTransferred,
        assetCountsUpdated
    };
}
