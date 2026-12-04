import { Schema, model, type HydratedDocument, Types } from 'mongoose';
import type { MediaProbe, MediaOptimizeState, MediaVariant } from '../media_optimize/types.js';

export type MediaAssetScope = 'public' | 'private' | 'system';
export type MediaAssetType = 'video' | 'audio' | 'image' | 'gif';
export type MediaAssetMarketplaceStatus = 'not_listed' | 'published' | 'pending_review' | 'hidden' | 'removed';

export interface IMediaAsset {
    _id: Types.ObjectId;
    legacyTriggerFileID?: Types.ObjectId | null;
    ownerUserID: string;
    ownerChannelID: string;
    ownerChannelName: string;
    uploadedByUserID: string;
    originalName: string;
    displayName: string;
    fileName: string;
    extension: string;
    mimeType: string;
    mediaType: MediaAssetType;
    bytes: number;
    bucket: string;
    s3Key: string;
    storageUrl: string;
    proxyPath: string | null;
    scope: MediaAssetScope;
    marketplaceStatus: MediaAssetMarketplaceStatus;
    checksumSha256?: string | null;
    thumbnailAssetID?: Types.ObjectId | null;
    thumbnailStatus: 'pending' | 'ready' | 'failed' | 'skipped';
    thumbnailAttempts: number;
    thumbnailLastError?: string | null;
    libraryCount: number;
    triggerReferenceCount: number;
    alertReferenceCount: number;
    extensionReferenceCount: number;
    /** Optimized copies for OBS (see MEDIA_OPTIMIZE.md). Missing = not looked at yet. */
    probe?: MediaProbe | null;
    optimize?: MediaOptimizeState | null;
    variants?: MediaVariant[];
    /** Set with deletedAt by the delete protocol; the media-optimize sweeper deletes `keys` again after 10 min, then the row. */
    deletion?: { requestedAt: Date; keys: string[] } | null;
    deletedAt: Date | null;
    createdAt: Date;
    updatedAt: Date;
}

const mediaAssetSchema = new Schema<IMediaAsset>({
    legacyTriggerFileID: { type: Schema.Types.ObjectId, default: null, index: true },
    ownerUserID: { type: String, required: true, index: true },
    ownerChannelID: { type: String, required: true, index: true },
    ownerChannelName: { type: String, required: true },
    uploadedByUserID: { type: String, required: true },
    originalName: { type: String, required: true },
    displayName: { type: String, required: true },
    fileName: { type: String, required: true },
    extension: { type: String, required: true },
    mimeType: { type: String, required: true },
    mediaType: { type: String, required: true, enum: ['video', 'audio', 'image', 'gif'], index: true },
    bytes: { type: Number, required: true },
    bucket: { type: String, required: true },
    s3Key: { type: String, required: true, unique: true },
    storageUrl: { type: String, required: true },
    proxyPath: { type: String, default: null },
    scope: { type: String, required: true, enum: ['public', 'private', 'system'], index: true },
    marketplaceStatus: {
        type: String,
        required: true,
        enum: ['not_listed', 'published', 'pending_review', 'hidden', 'removed'],
        default: 'not_listed',
        index: true
    },
    checksumSha256: { type: String, default: null },
    thumbnailAssetID: { type: Schema.Types.ObjectId, default: null, index: true, ref: 'MediaAsset' },
    thumbnailStatus: {
        type: String,
        required: true,
        enum: ['pending', 'ready', 'failed', 'skipped'],
        default: 'pending',
        index: true
    },
    thumbnailAttempts: { type: Number, default: 0 },
    thumbnailLastError: { type: String, default: null },
    libraryCount: { type: Number, default: 0 },
    triggerReferenceCount: { type: Number, default: 0 },
    alertReferenceCount: { type: Number, default: 0 },
    extensionReferenceCount: { type: Number, default: 0 },
    // Optimized copies (MEDIA_OPTIMIZE.md). Mixed sub-documents: shape is owned by src/media_optimize/types.ts.
    probe: { type: Schema.Types.Mixed, default: undefined },
    optimize: { type: Schema.Types.Mixed, default: undefined },
    variants: { type: [Schema.Types.Mixed], default: undefined },
    deletion: { type: Schema.Types.Mixed, default: undefined },
    deletedAt: { type: Date, default: null, index: true }
}, {
    timestamps: { createdAt: 'createdAt', updatedAt: 'updatedAt' }
});

mediaAssetSchema.index({ scope: 1, marketplaceStatus: 1, mediaType: 1, createdAt: -1 });
// media-optimize claim query (MEDIA_OPTIMIZE.md → Worker).
mediaAssetSchema.index({ 'optimize.status': 1, 'optimize.nextAttemptAt': 1, createdAt: -1 });
// Delete sweeper (MEDIA_OPTIMIZE.md → Delete).
mediaAssetSchema.index({ 'deletion.requestedAt': 1 }, { sparse: true });

export type MediaAssetDocument = HydratedDocument<IMediaAsset>;

export const MediaAssetSchema = model<IMediaAsset>('MediaAsset', mediaAssetSchema);
