// Shared contract for trigger media optimization. Design: dimabot/MEDIA_OPTIMIZE.md.

/** Settings version of the encode recipe. Raising it does not re-queue old assets on its own. */
export const MEDIA_OPTIMIZE_VERSION = 1;

export type MediaVariantKind = 'h264' | 'hevc' | 'vp9' | 'webp';

export type MediaOptimizeStatus = 'pending' | 'running' | 'done' | 'failed' | 'skipped';

export type MediaOptimizeReason =
    | 'resolution' | 'fps' | 'bitrate' | 'codec' | 'container' | 'index' | 'pixel_format' | 'hdr' | 'audio_codec' | 'alpha'
    | 'image' | 'too_large' | 'unsupported' | 'audio';

/** ffprobe facts in display terms (after rotation and SAR). Written at upload and/or by the worker. */
export interface MediaProbe {
    formatName: string;           // ffprobe format_name, checked against the allowlist
    container: 'mp4' | 'mov' | 'webm' | 'matroska' | 'avi' | 'flv' | 'asf' | 'gif' | 'apng' | 'image' | 'other';
    vcodec?: string;
    vprofile?: string;
    pixFmt?: string;
    acodec?: string;
    aprofile?: string;
    achannels?: number;
    audioBitrateKbps?: number;
    width?: number;               // display width
    height?: number;              // display height
    codedWidth?: number;
    codedHeight?: number;
    rotation?: number;            // 0, 90, 180, 270
    fps?: number;                 // average frame rate used for the limit check
    bitrateKbps?: number;         // overall
    durationSec?: number;
    moovAtEnd?: boolean;          // MP4/MOV only, from the box reader
    alpha?: boolean;
    hdr?: boolean;
    colorTransfer?: string;
    colorPrimaries?: string;
    colorSpace?: string;
    hasDolbyVision?: boolean;
    frameDurationsMs?: number[];
    frames?: number;
    animated?: boolean;
    probedAt: Date;
}

export interface MediaOptimizeState {
    status: MediaOptimizeStatus;
    version: number;
    reasons: MediaOptimizeReason[];
    attempts: number;
    nextAttemptAt?: Date | null;
    claim?: string | null;
    leaseUntil?: Date | null;
    pendingKeys: string[];
    failedKinds: MediaVariantKind[];
    lastError?: string | null;    // internal only, never returned by any API
    updatedAt: Date;
}

export interface MediaVariant {
    kind: MediaVariantKind;
    remux: boolean;
    s3Key: string;
    mimeType: string;
    bytes: number;
    width?: number;
    height?: number;
    alpha?: boolean;
    version: number;
    createdAt: Date;
}

/** What streamer-facing library responses get (never error text, keys or probe internals). */
export interface MediaOptimizeSummary {
    status: MediaOptimizeStatus | 'unknown';
    reasons: MediaOptimizeReason[];
    originalBytes: number;
    optimizedBytes?: number;
}

/** `GET /media/:id/sources` item. */
export interface MediaSource {
    kind: MediaVariantKind | 'original';
    url: string;
    mimeType: string;
}
