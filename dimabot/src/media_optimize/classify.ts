// CONTRACT STUB: implemented by the media-optimize worker task. Signatures are fixed; see MEDIA_OPTIMIZE.md → "What gets made".
import type { MediaOptimizeReason, MediaOptimizeStatus, MediaProbe, MediaVariantKind } from './types.js';

export interface MediaOptimizePlan {
    /** 'pending' when at least one copy should be made, else 'skipped'. */
    status: Extract<MediaOptimizeStatus, 'pending' | 'skipped'>;
    reasons: MediaOptimizeReason[];
    copies: Array<{ kind: MediaVariantKind; remux: boolean }>;
}

/** Pure decision from a probe (+ the asset's MIME and media type). No I/O. */
export function classifyMedia(_probe: MediaProbe, _asset: { mimeType: string; mediaType: 'video' | 'audio' | 'image' | 'gif' }): MediaOptimizePlan {
    throw new Error('classifyMedia not implemented yet');
}
