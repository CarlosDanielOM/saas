import {
    exceedsBox, MAX_ANIMATION_FRAMES, MAX_ANIMATION_PIXELS, MAX_INPUT_IMAGE_SIDE, MAX_INPUT_VIDEO_LONG_SIDE,
    MAX_INPUT_VIDEO_SECONDS, MAX_INPUT_VIDEO_SHORT_SIDE, MAX_VIDEO_FPS, MAX_VIDEO_KBPS, VIDEO_LONG_SIDE, VIDEO_SHORT_SIDE,
} from './geometry.js';
import type { MediaOptimizeReason, MediaOptimizeStatus, MediaProbe, MediaVariantKind } from './types.js';

export interface MediaOptimizePlan {
    /** 'pending' when at least one copy should be made, else 'skipped'. */
    status: Extract<MediaOptimizeStatus, 'pending' | 'skipped'>;
    reasons: MediaOptimizeReason[];
    copies: Array<{ kind: MediaVariantKind; remux: boolean }>;
}

export function canCopyMp4Audio(probe: MediaProbe): boolean {
    return probe.acodec === 'aac' && probe.aprofile === 'LC' && (probe.achannels === 1 || probe.achannels === 2);
}

function copy(kind: MediaVariantKind, remux = false): MediaOptimizePlan['copies'][number] {
    return { kind, remux };
}

function plan(reasons: MediaOptimizeReason[], ...copies: MediaOptimizePlan['copies']): MediaOptimizePlan {
    return { status: copies.length ? 'pending' : 'skipped', reasons, copies };
}

/** Pure decision from a probe (+ the asset's MIME and media type). No I/O. */
export function classifyMedia(probe: MediaProbe, asset: { mimeType: string; mediaType: 'video' | 'audio' | 'image' | 'gif' }): MediaOptimizePlan {
    const { width, height, codedWidth, codedHeight, vcodec, container, fps, bitrateKbps, durationSec, frames, animated, alpha } = probe;
    if (asset.mediaType === 'audio' || (!vcodec && probe.acodec)) return plan(['audio']);
    if (asset.mimeType.toLowerCase() === 'image/svg+xml' || !width || !height || !vcodec) return plan(['unsupported']);
    if (container === 'image' || container === 'gif' || container === 'apng') {
        if (vcodec === 'webp' && animated) return plan(['image']);
        if (width > MAX_INPUT_IMAGE_SIDE || height > MAX_INPUT_IMAGE_SIDE || (frames ?? 0) > MAX_ANIMATION_FRAMES ||
            (animated && width * height * (frames ?? 0) > MAX_ANIMATION_PIXELS)) return plan(['too_large']);
        if (animated && !probe.frameDurationsMs?.length) return plan(['unsupported']);
        return plan(['image'], copy('webp'));
    }
    if (exceedsBox(width, height, MAX_INPUT_VIDEO_LONG_SIDE, MAX_INPUT_VIDEO_SHORT_SIDE) ||
        exceedsBox(codedWidth ?? width, codedHeight ?? height, MAX_INPUT_VIDEO_LONG_SIDE, MAX_INPUT_VIDEO_SHORT_SIDE) ||
        (durationSec ?? 0) > MAX_INPUT_VIDEO_SECONDS) return plan(['too_large']);

    const limits: MediaOptimizeReason[] = [];
    if (exceedsBox(width, height, VIDEO_LONG_SIDE, VIDEO_SHORT_SIDE)) limits.push('resolution');
    if ((fps ?? 0) > MAX_VIDEO_FPS) limits.push('fps');
    if ((bitrateKbps ?? 0) > MAX_VIDEO_KBPS) limits.push('bitrate');
    const modernWebm = container === 'webm' && (vcodec === 'vp8' || vcodec === 'vp9');
    const hdr = probe.hdr || probe.hasDolbyVision;
    if (alpha) {
        if (!limits.length && modernWebm && !hdr) return plan([]);
        return plan([...limits, 'alpha'], copy('vp9'));
    }
    if (limits.length) return plan(limits, copy('vp9'), copy('hevc'), copy('h264'));

    const browserPixels = probe.pixFmt === 'yuv420p' || probe.pixFmt === 'yuvj420p';
    if (vcodec === 'hevc') {
        if (hdr || !browserPixels) return plan([hdr ? 'hdr' : 'pixel_format'], copy('hevc'), copy('h264'));
        if (container !== 'mp4' || probe.moovAtEnd !== false) {
            return plan(['codec', container === 'mp4' ? 'index' : 'container'], copy('hevc', true), copy('h264'));
        }
        return plan(['codec'], copy('h264'));
    }
    if (modernWebm && browserPixels && !hdr) return plan([]);
    if (vcodec !== 'h264') return plan([hdr ? 'hdr' : 'codec'], copy('h264'));
    if (hdr) return plan(['hdr'], copy('h264'));
    if (probe.pixFmt !== 'yuv420p' || !/^(constrained baseline|baseline|main|high)$/i.test(probe.vprofile ?? '')) {
        return plan(['pixel_format'], copy('h264'));
    }
    if (probe.acodec && !canCopyMp4Audio(probe)) return plan(['audio_codec'], copy('h264'));
    if (container !== 'mp4' && container !== 'mov') return plan(['container'], copy('h264'));
    if (container === 'mov') return plan(['container'], copy('h264', true));
    return probe.moovAtEnd === false ? plan([]) : plan(['index'], copy('h264', true));
}
