// Which stored file a player gets for a media asset. Design: dimabot/MEDIA_OPTIMIZE.md → "Choosing a copy".
// Pure functions (no database or network); URLs come from the stored S3 keys.
import { getS3PublicObjectUrl } from '../utils/s3.js';
import type { MediaOptimizeReason, MediaOptimizeState, MediaOptimizeSummary, MediaProbe, MediaSource, MediaVariant, MediaVariantKind } from './types.js';

/** The asset fields these functions read. `IMediaAsset` (lean or document) fits. */
export interface SelectableMediaAsset {
    mediaType?: string | null;
    mimeType?: string | null;
    bytes?: number | null;
    s3Key?: string | null;
    storageUrl?: string | null;
    probe?: Partial<MediaProbe> | null;
    optimize?: Partial<MediaOptimizeState> | null;
    variants?: readonly unknown[] | null;
}

const VIDEO_KIND_ORDER: readonly MediaVariantKind[] = ['vp9', 'hevc', 'h264'];
const IMAGE_KIND_ORDER: readonly MediaVariantKind[] = ['webp'];
const KNOWN_STATUSES = new Set(['pending', 'running', 'done', 'failed', 'skipped']);

function isImageType(mediaType: string | null | undefined): boolean {
    return mediaType === 'image' || mediaType === 'gif';
}

/** Kinds a player may be offered for this media type, best first. Audio has none. */
function kindOrder(asset: SelectableMediaAsset): readonly MediaVariantKind[] {
    if (asset.mediaType === 'video') {
        // Alpha video only ever gets a VP9 copy with alpha; H.264/HEVC would turn transparency black.
        return hasAlpha(asset) ? ['vp9'] : VIDEO_KIND_ORDER;
    }
    return isImageType(asset.mediaType) ? IMAGE_KIND_ORDER : [];
}

/** A variant entry is a published copy; anything malformed is ignored rather than served. */
function isUsableVariant(value: unknown): value is MediaVariant {
    if (!value || typeof value !== 'object') return false;
    const variant = value as Partial<MediaVariant>;
    return typeof variant.kind === 'string'
        && typeof variant.s3Key === 'string' && variant.s3Key.length > 0
        && typeof variant.mimeType === 'string' && variant.mimeType.length > 0;
}

/** Published copies by kind (first of each kind), limited to kinds that fit the asset's media type. */
function readyVariants(asset: SelectableMediaAsset): Map<MediaVariantKind, MediaVariant> {
    const allowed = kindOrder(asset);
    const byKind = new Map<MediaVariantKind, MediaVariant>();
    for (const value of Array.isArray(asset.variants) ? asset.variants : []) {
        if (!isUsableVariant(value) || !allowed.includes(value.kind) || byKind.has(value.kind)) continue;
        byKind.set(value.kind, value);
    }
    return byKind;
}

export function hasAlpha(asset: SelectableMediaAsset): boolean {
    if (asset.probe?.alpha === true) return true;
    return Array.isArray(asset.variants) && asset.variants.some(value => isUsableVariant(value) && value.alpha === true);
}

/** The original upload's URL, exactly as `GET /media/:id` served it before copies existed. */
export function originalUrl(asset: SelectableMediaAsset): string | null {
    if (asset.s3Key) return getS3PublicObjectUrl(asset.s3Key);
    return asset.storageUrl || null;
}

/**
 * `GET /media/:id/sources` list: videos `vp9`, `hevc`, `h264`; images `webp`; then the original, always once and last.
 * Only published copies are listed. Empty only when the asset has no original URL at all.
 */
export function orderedSources(asset: SelectableMediaAsset): MediaSource[] {
    const original = originalUrl(asset);
    if (!original) return [];
    const variants = readyVariants(asset);
    const sources: MediaSource[] = [];
    const seen = new Set<string>([original]);
    for (const kind of kindOrder(asset)) {
        const variant = variants.get(kind);
        if (!variant) continue;
        const url = getS3PublicObjectUrl(variant.s3Key);
        if (seen.has(url)) continue;
        seen.add(url);
        sources.push({ kind, url, mimeType: variant.mimeType });
    }
    sources.push({ kind: 'original', url: original, mimeType: asset.mimeType || '' });
    return sources;
}

/**
 * Where plain `GET /media/:id` redirects: videos to the `h264` copy, images to the `webp` copy, else the original.
 * Never VP9/HEVC, so players that don't know about copies keep working.
 */
export function legacyTarget(asset: SelectableMediaAsset): string | null {
    const variants = readyVariants(asset);
    const copy = asset.mediaType === 'video' ? variants.get('h264') : isImageType(asset.mediaType) ? variants.get('webp') : undefined;
    return copy ? getS3PublicObjectUrl(copy.s3Key) : originalUrl(asset);
}

/**
 * What streamer-facing library responses show: status, reasons and sizes only (never error text, keys or probe data).
 * `optimizedBytes` is the copy most players get (`h264`, `vp9` for alpha video, `webp` for images), only when smaller.
 */
export function optimizeSummary(asset: SelectableMediaAsset): MediaOptimizeSummary {
    const originalBytes = Number.isFinite(asset.bytes) && Number(asset.bytes) > 0 ? Number(asset.bytes) : 0;
    const status = asset.optimize?.status;
    const summary: MediaOptimizeSummary = {
        status: status && KNOWN_STATUSES.has(status) ? status : 'unknown',
        reasons: Array.isArray(asset.optimize?.reasons)
            ? asset.optimize.reasons.filter((reason): reason is MediaOptimizeReason => typeof reason === 'string')
            : [],
        originalBytes
    };
    const variants = readyVariants(asset);
    const copy = asset.mediaType === 'video'
        ? variants.get(hasAlpha(asset) ? 'vp9' : 'h264')
        : isImageType(asset.mediaType) ? variants.get('webp') : undefined;
    const copyBytes = Number(copy?.bytes);
    if (copy && Number.isFinite(copyBytes) && copyBytes > 0 && copyBytes < originalBytes) {
        summary.optimizedBytes = copyBytes;
    }
    return summary;
}
