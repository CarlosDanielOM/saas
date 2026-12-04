import { MediaAssetSchema } from '../schemas/media_asset.schema.js';
import { UserMediaLibraryItemSchema } from '../schemas/user_media_library_item.schema.js';
import { TriggerSchema } from '../schemas/trigger.schema.js';
import { deleteS3Keys } from './s3.js';
import {
    DOMDIMABOT_SITE_OWNER_CHANNEL_ID,
    DOMDIMABOT_SITE_OWNER_CHANNEL_NAME,
    DOMDIMABOT_SITE_OWNER_USER_ID
} from '../server/services/media_library.service.js';

export interface DeletedMediaAsset {
    assetID: string;
    /** Storage keys that could not be deleted (already logged). */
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
    return keys.filter((key) => key.length > 0);
}

/**
 * Deletes one MediaAsset row atomically (`findOneAndDelete`), then, from the row as it was deleted, the original,
 * every optimized copy, every pending key of a media-optimize claim, and the thumbnail object + row
 * (MEDIA_OPTIMIZE.md → Delete). Storage failures are logged with their keys and never thrown.
 * Null when nothing matched the filter (already deleted, or changed meanwhile, e.g. promoted to public).
 */
export async function deleteMediaAssetWithCopies(filter: Record<string, unknown>): Promise<DeletedMediaAsset | null> {
    const deleted = await MediaAssetSchema.findOneAndDelete(filter).lean();
    if (!deleted) {
        return null;
    }

    const assetID = String(deleted._id);
    const keys = mediaAssetStorageKeys(deleted);
    if (deleted.thumbnailAssetID) {
        try {
            const thumbnail = await MediaAssetSchema.findOneAndDelete({ _id: deleted.thumbnailAssetID, scope: 'system' }).lean();
            if (thumbnail) {
                keys.push(...mediaAssetStorageKeys(thumbnail));
            }
        } catch (err) {
            console.error('media: thumbnail row delete failed', assetID, String(deleted.thumbnailAssetID),
                err instanceof Error ? err.message : String(err));
        }
    }

    const failedKeys = await deleteS3Keys(keys);
    if (failedKeys.length > 0) {
        console.error('media: storage delete failed', assetID, failedKeys);
    }
    return { assetID, failedKeys };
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

export async function cleanupChannelMediaOwnership(options: CleanupChannelMediaOptions): Promise<CleanupChannelMediaResult> {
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

    for (const libraryItem of libraryItems) {
        libraryItem.isActive = false;
        libraryItem.deletedAt = now;
        await libraryItem.save();
        libraryItemsRemoved += 1;
    }

    for (const assetId of assetIds) {
        const asset = assetMap.get(assetId);
        if (!asset) {
            continue;
        }

        const remainingLibraryCount = await UserMediaLibraryItemSchema.countDocuments({
            assetID: asset._id,
            isActive: true,
            deletedAt: null
        });
        const triggerReferenceCount = await TriggerSchema.countDocuments({
            assetID: asset._id
        });

        if (asset.scope === 'private') {
            if (remainingLibraryCount === 0 && triggerReferenceCount === 0) {
                if (await deleteMediaAssetWithCopies({ _id: asset._id, scope: 'private' })) {
                    privateAssetsDeleted += 1;
                }
                continue;
            }

            await MediaAssetSchema.updateOne({ _id: asset._id }, {
                $set: {
                    libraryCount: remainingLibraryCount,
                    triggerReferenceCount
                }
            });
            assetCountsUpdated += 1;
            continue;
        }

        const shouldTransferOwnership = asset.ownerUserID === userID || asset.ownerChannelID === channelID;
        await MediaAssetSchema.updateOne({ _id: asset._id }, {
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
