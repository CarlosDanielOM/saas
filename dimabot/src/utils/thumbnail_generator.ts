import { execFile } from 'child_process';
import crypto from 'crypto';
import fs from 'fs/promises';
import os from 'os';
import path from 'path';
import pLimit from 'p-limit';
import { PutObjectCommand } from '@aws-sdk/client-s3';
import { Types } from 'mongoose';
import { MediaAssetSchema, type IMediaAsset } from '../schemas/media_asset.schema.js';
import { classifyMedia } from '../media_optimize/classify.js';
import { MAX_INPUT_IMAGE_SIDE, MAX_INPUT_VIDEO_LONG_SIDE, MAX_INPUT_VIDEO_SHORT_SIDE } from '../media_optimize/geometry.js';
import { MediaProbeError, MOV_FORMAT, probeMediaFile } from '../media_optimize/probe.js';
import { MEDIA_OPTIMIZE_VERSION, type MediaProbe } from '../media_optimize/types.js';
import { tombstoneMediaAsset } from './media_cleanup.js';
import { thumbnailSkipReason, type ThumbnailSkipReason } from './thumbnail_policy.js';

export { thumbnailSkipReason, type ThumbnailSkipReason };
import { BUCKET, deleteS3Keys, downloadS3ObjectToFile, getS3PublicObjectUrl, s3Client, S3DownloadTooLargeError } from './s3.js';

const FFMPEG_TIMEOUT_MS = 30_000;

const execFileP = (command: string, args: string[]): Promise<{ stdout: string; stderr: string }> =>
    new Promise((resolve, reject) => {
        execFile(command, args, { timeout: FFMPEG_TIMEOUT_MS, killSignal: 'SIGKILL', maxBuffer: 8 * 1024 * 1024 }, (error, stdout, stderr) => {
            if (error) {
                const wrapped = error instanceof Error ? error : new Error(String(error));
                (wrapped as Error & { stderr?: string }).stderr = stderr;
                reject(wrapped);
                return;
            }
            resolve({ stdout, stderr });
        });
    });

/** I/O the generator does outside Mongo (replaced in tests). ffmpeg always runs through `execFile`: no shell. */
export const thumbnailRuntime = {
    runFfmpeg: (args: string[]): Promise<{ stdout: string; stderr: string }> => execFileP('ffmpeg', args),
    probe: probeMediaFile,
    download: downloadS3ObjectToFile
};

// Cap concurrent ffmpeg jobs per process so a burst of uploads does not saturate CPU.
const limit = pLimit(2);

/** The thumbnail fits inside a THUMB_BOX × THUMB_BOX square and is never upscaled. */
const THUMB_BOX = 480;
const THUMB_JPEG_QUALITY = 5; // ffmpeg -q:v scale (2=best, 31=worst; 5 ≈ q82)
/** Same cap as the media-optimize worker (optimize_job.ts MAX_INPUT_BYTES); enforced while streaming, Content-Length or not. */
export const MAX_THUMBNAIL_INPUT_BYTES = 210_000_000;
/** A 480 px JPEG is far below this; anything larger is refused before it is read into memory. */
export const MAX_THUMBNAIL_OUTPUT_BYTES = 1024 * 1024;
const DOWNLOAD_TIMEOUT_MS = 60_000;
const PROBE_TIMEOUT_MS = 10_000;
const VIDEO_MAX_PIXELS = MAX_INPUT_VIDEO_LONG_SIDE * MAX_INPUT_VIDEO_SHORT_SIDE;
const IMAGE_MAX_PIXELS = MAX_INPUT_IMAGE_SIDE ** 2;

/** Skip reason from a fresh probe of the downloaded bytes (the same limits as the worker, plus what ffmpeg cannot decode). */
function probeSkipReason(probe: MediaProbe, parent: Pick<IMediaAsset, 'mimeType' | 'mediaType'>): ThumbnailSkipReason | null {
    if (!probe.vcodec) return probe.acodec ? 'audio' : 'unsupported';
    // ffmpeg has no animated WebP decoder; the probe only read its headers.
    if (probe.vcodec === 'webp' && probe.animated) return 'unsupported';
    const reasons = classifyMedia(probe, { mimeType: parent.mimeType, mediaType: parent.mediaType }).reasons;
    if (reasons.includes('too_large')) return 'too_large';
    if (reasons.includes('unsupported') || reasons.includes('audio')) return 'unsupported';
    return null;
}

/**
 * ffmpeg input options for an untrusted file (MEDIA_OPTIMIZE.md → Untrusted input safety): no stdin, local files only,
 * only the demuxer the probe identified, no MOV/MP4 external data references (decided by the probed demuxer, never the
 * MIME type), two decoder threads and a decoder pixel cap.
 */
export function safeThumbnailInputArgs(probe: Pick<MediaProbe, 'formatName' | 'container'>, inputPath: string): string[] {
    const image = probe.container === 'image' || probe.container === 'gif' || probe.container === 'apng';
    return [
        '-nostdin',
        '-protocol_whitelist', 'file,pipe',
        '-format_whitelist', probe.formatName,
        ...(probe.formatName === MOV_FORMAT ? ['-enable_drefs', '0'] : []),
        '-threads', '2',
        '-max_pixels', String(image ? IMAGE_MAX_PIXELS : VIDEO_MAX_PIXELS),
        '-i', inputPath
    ];
}

/** The scale filter: fit inside the THUMB_BOX square keeping the aspect ratio, never larger than the input. */
export const THUMBNAIL_SCALE_FILTER = `scale='min(${THUMB_BOX},iw)':'min(${THUMB_BOX},ih)':force_original_aspect_ratio=decrease`;

/**
 * Full ffmpeg argument list: one JPEG frame inside a 480×480 box (videos from +1 s when they are long enough), one
 * filter thread, two decoder and two encoder threads.
 */
export function thumbnailFfmpegArgs(probe: Pick<MediaProbe, 'formatName' | 'container' | 'durationSec'>, isVideo: boolean, inputPath: string, outputPath: string): string[] {
    const seek = isVideo && (probe.durationSec ?? 0) >= 2 ? ['-ss', '00:00:01'] : [];
    return ['-y', '-filter_threads', '1', ...seek, ...safeThumbnailInputArgs(probe, inputPath),
        '-frames:v', '1', '-vf', THUMBNAIL_SCALE_FILTER, '-threads', '2', '-q:v', String(THUMB_JPEG_QUALITY), outputPath];
}

/** Only an asset that is live and has no thumbnail yet may change its thumbnail state. */
function openParentFilter(parentID: Types.ObjectId): Record<string, unknown> {
    return { _id: parentID, deletedAt: null, thumbnailAssetID: null };
}

async function markSkipped(parentID: Types.ObjectId, reason: string): Promise<void> {
    await MediaAssetSchema.updateOne(openParentFilter(parentID), { $set: { thumbnailStatus: 'skipped', thumbnailLastError: reason } });
}

/**
 * Generates and persists a JPEG thumbnail (inside a 480×480 box, never upscaled) for a media asset.
 *
 * - Skipped (status 'skipped', never retried): audio, inputs the upload refused or found too large, and files whose fresh
 *   probe is refused, too large or not decodable.
 * - The original is downloaded by its s3Key with a byte cap, probed with the allowlisted ffprobe, then decoded with
 *   `safeThumbnailInputArgs`.
 *
 * The result is stored as a new MediaAsset (mediaType 'image', scope 'system') and published on the parent only while
 * the parent is live and has no thumbnail (`thumbnailAssetID: null`), so of two concurrent generations exactly one wins;
 * the other removes its own object and row. A failed or unanswered publish re-reads the parent first: a thumbnail the
 * parent already points to is never removed.
 */
export async function generateAndStoreThumbnail(parentAssetID: Types.ObjectId | string): Promise<void> {
    return limit(async () => {
        const parent = await MediaAssetSchema.findOne({ _id: parentAssetID, deletedAt: null }).lean<IMediaAsset>().exec();
        if (!parent || parent.thumbnailAssetID) return;

        const storedSkip = thumbnailSkipReason(parent);
        if (storedSkip) {
            await markSkipped(parent._id, storedSkip);
            return;
        }

        const started = await MediaAssetSchema.updateOne(openParentFilter(parent._id),
            { $inc: { thumbnailAttempts: 1 }, $set: { thumbnailStatus: 'pending' } });
        if (started.matchedCount === 0) return;

        let uploadedThumbKey: string | null = null;
        let createdThumbID: Types.ObjectId | null = null;
        let workDir: string | null = null;

        try {
            workDir = await fs.mkdtemp(path.join(os.tmpdir(), 'dima-thumb-'));
            const tmpIn = path.join(workDir, 'input');
            const tmpOut = path.join(workDir, 'thumb.jpg');

            // 1. The original from S3, by key, with a byte cap enforced while streaming.
            try {
                const deadline = AbortSignal.timeout(DOWNLOAD_TIMEOUT_MS);
                await thumbnailRuntime.download(parent.s3Key, tmpIn,
                    { maxBytes: MAX_THUMBNAIL_INPUT_BYTES, timeoutMs: DOWNLOAD_TIMEOUT_MS, signal: deadline });
            } catch (err) {
                if (err instanceof S3DownloadTooLargeError) {
                    await markSkipped(parent._id, 'too_large');
                    return;
                }
                throw err;
            }

            // 2. Always probe the downloaded bytes before decoding them. The stored probe may be missing (legacy or a
            //    timed-out upload probe) and only a probe of these exact bytes names the demuxer ffmpeg may use.
            let probe: MediaProbe;
            try {
                probe = await thumbnailRuntime.probe(tmpIn, {
                    timeoutMs: PROBE_TIMEOUT_MS, mimeType: parent.mimeType, fileName: parent.originalName || parent.fileName
                });
            } catch (err) {
                if (err instanceof MediaProbeError && err.code !== 'timeout') {
                    await markSkipped(parent._id, 'unsupported');
                    return;
                }
                throw err;
            }
            const probeSkip = probeSkipReason(probe, parent);
            if (probeSkip) {
                await markSkipped(parent._id, probeSkip);
                return;
            }

            // 3. One JPEG frame inside the 480×480 box; its size is checked before it is read.
            await thumbnailRuntime.runFfmpeg(thumbnailFfmpegArgs(probe, parent.mediaType === 'video', tmpIn, tmpOut));
            const stat = await fs.stat(tmpOut);
            if (stat.size < 256) {
                throw new Error('ffmpeg produced an empty/invalid output');
            }
            if (stat.size > MAX_THUMBNAIL_OUTPUT_BYTES) {
                // Deterministic for this input: refused and never retried.
                await markSkipped(parent._id, 'output_too_large');
                return;
            }
            const thumbBuffer = await fs.readFile(tmpOut);

            // 4. Upload to S3 and create a sibling MediaAsset row.
            const thumbKey = `library/thumbnails/${crypto.randomBytes(8).toString('hex')}.jpg`;
            uploadedThumbKey = thumbKey;
            await s3Client.send(new PutObjectCommand({
                Bucket: BUCKET,
                Key: thumbKey,
                Body: thumbBuffer,
                ContentType: 'image/jpeg',
                ACL: 'public-read',
                CacheControl: 'public, max-age=31536000, immutable'
            }));

            const thumbAsset = await MediaAssetSchema.create({
                ownerUserID: parent.ownerUserID,
                ownerChannelID: parent.ownerChannelID,
                ownerChannelName: parent.ownerChannelName,
                uploadedByUserID: parent.uploadedByUserID,
                originalName: `${parent.originalName}.thumb.jpg`,
                displayName: `${parent.displayName} (thumbnail)`,
                fileName: `${parent.fileName}.thumb.jpg`,
                extension: 'jpg',
                mimeType: 'image/jpeg',
                mediaType: 'image',
                bytes: thumbBuffer.length,
                bucket: process.env.S3_BUCKET || '',
                s3Key: thumbKey,
                storageUrl: getS3PublicObjectUrl(thumbKey),
                proxyPath: null,
                scope: 'system',
                marketplaceStatus: 'not_listed',
                checksumSha256: null,
                thumbnailStatus: 'skipped',
                libraryCount: 0,
                triggerReferenceCount: 0,
                alertReferenceCount: 0,
                extensionReferenceCount: 0,
                // Thumbnails never get optimized copies, so they never enter the media-optimize queue.
                optimize: {
                    status: 'skipped',
                    version: MEDIA_OPTIMIZE_VERSION,
                    reasons: ['unsupported'],
                    attempts: 0,
                    pendingKeys: [],
                    failedKinds: [],
                    updatedAt: new Date()
                },
                deletedAt: null
            });
            createdThumbID = thumbAsset._id;

            // 5. Publish only on a live parent without a thumbnail: one winner among concurrent generations.
            let published = false;
            try {
                const result = await MediaAssetSchema.updateOne(openParentFilter(parent._id), {
                    $set: { thumbnailAssetID: thumbAsset._id, thumbnailStatus: 'ready', thumbnailLastError: null }
                });
                published = result.matchedCount === 1;
            } catch (err) {
                console.error('[thumbnail_generator] publish failed, re-reading the parent', String(parent._id),
                    err instanceof Error ? err.message : String(err));
            }
            if (!published) {
                const owner = await parentThumbnailOwner(parent._id);
                // Committed (lost reply) or unknown: keep it. A known other state: this thumbnail is never referenced.
                if (owner.unknown || owner.thumbnailAssetID === String(thumbAsset._id)) {
                    createdThumbID = null;
                    uploadedThumbKey = null;
                    return;
                }
                await discardThumbnail(String(parent._id), createdThumbID, uploadedThumbKey);
                createdThumbID = null;
                uploadedThumbKey = null;
                return;
            }
            createdThumbID = null;
            uploadedThumbKey = null;
        } catch (err) {
            const message = err instanceof Error ? err.message : String(err);
            console.error('[thumbnail_generator] failed for asset', String(parent._id), {
                mediaType: parent.mediaType,
                error: message,
                timestamp: new Date().toISOString()
            });
            // An object or row written before the failure is never referenced: remove it.
            if (createdThumbID || uploadedThumbKey) {
                await discardThumbnail(String(parent._id), createdThumbID, uploadedThumbKey);
            }
            await MediaAssetSchema.updateOne(openParentFilter(parent._id),
                { $set: { thumbnailStatus: 'failed', thumbnailLastError: message } }).catch(() => undefined);
        } finally {
            if (workDir) {
                await fs.rm(workDir, { recursive: true, force: true }).catch(() => undefined);
            }
        }
    });
}

/** The parent's current thumbnail id after an uncertain publish; `unknown` when even the re-read fails. */
async function parentThumbnailOwner(parentID: Types.ObjectId): Promise<{ unknown: boolean; thumbnailAssetID: string | null }> {
    try {
        const current = await MediaAssetSchema.findById(parentID).select('thumbnailAssetID').lean<Pick<IMediaAsset, 'thumbnailAssetID'>>().exec();
        return { unknown: false, thumbnailAssetID: current?.thumbnailAssetID ? String(current.thumbnailAssetID) : null };
    } catch (err) {
        console.error('[thumbnail_generator] parent re-read failed; keeping the thumbnail', String(parentID),
            err instanceof Error ? err.message : String(err));
        return { unknown: true, thumbnailAssetID: null };
    }
}

/**
 * Removes a thumbnail that will never be referenced. A created row goes through the delete protocol (tombstone with
 * its key, immediate storage delete, sweeper retry); an object without a row is deleted directly. Never throws.
 */
async function discardThumbnail(parentID: string, thumbID: Types.ObjectId | null, key: string | null): Promise<void> {
    if (thumbID) {
        try {
            const removed = await tombstoneMediaAsset({ _id: thumbID, scope: 'system' });
            if (removed) return;
        } catch (err) {
            console.error('[thumbnail_generator] could not remove unused thumbnail row', parentID, String(thumbID),
                err instanceof Error ? err.message : String(err));
        }
    }
    if (key) {
        const failed = await deleteS3Keys([key]);
        if (failed.length > 0) {
            console.error('[thumbnail_generator] could not remove unused thumbnail object', parentID, failed);
        }
    }
}

/**
 * Schedules thumbnail generation for a parent asset without awaiting it.
 * Safe to call from request handlers — failures are logged inside the generator.
 */
export function scheduleThumbnailGeneration(parentAssetID: Types.ObjectId | string): void {
    generateAndStoreThumbnail(parentAssetID).catch((err) => {
        console.error('[thumbnail_generator] unhandled error:', err);
    });
}
