export type ThumbnailSkipReason = 'audio' | 'too_large' | 'unsupported';

/**
 * Why an asset never gets a generated thumbnail, from what is already stored: audio (the UI draws a waveform), and
 * inputs the upload probe refused or found too large (MEDIA_OPTIMIZE.md → Untrusted input safety). Null = try.
 * Kept apart from the generator so routes can decide without loading ffmpeg/S3 code.
 */
export function thumbnailSkipReason(asset: { mediaType?: unknown; optimize?: unknown }): ThumbnailSkipReason | null {
    if (asset.mediaType === 'audio') return 'audio';
    const reasons = asset.optimize && typeof asset.optimize === 'object' ? (asset.optimize as { reasons?: unknown }).reasons : undefined;
    if (Array.isArray(reasons)) {
        if (reasons.includes('too_large')) return 'too_large';
        if (reasons.includes('unsupported')) return 'unsupported';
    }
    return null;
}
