import fs from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';
import { spawn } from 'node:child_process';
import { randomUUID } from 'node:crypto';
import { PutObjectCommand } from '@aws-sdk/client-s3';
import UsersSchema, { type IUsers } from '../../../schemas/users.schema.js';
import { ClipRecommendationSchema, type IClipRecommendation } from '../../../schemas/clip_recommendation.schema.js';
import { ClipRecommendationConfigSchema } from '../../../schemas/clip_recommendation_config.schema.js';
import { getAiCredits } from '../../billing.js';
import { ingestPolarSHEvent } from '../../polarsh.js';
import { brandBannerDiscountedCredits } from '../../brand_banner_discount.js';
import { getTwitchHelixUrl } from '../../links.js';
import { error as logError, info as logInfo, warn as logWarn } from '../../logger.js';
import { sendClipCompletionNotification } from './clip_recommendation_notifications.js';
import { deleteClipRecommendationPreviews } from './clip_recommendation_previews.js';
import {
    analyzeVodAudioForClipMoments,
    type AudioCandidate,
    verifyCandidateVideo,
    PermanentRequestError
} from './openrouter_clip_recommendations.client.js';
import { CLIP_RECOMMENDATION_MODEL_ID, normalizeClipRecommendationLanguage } from './clip_recommendations_prompts.js';
import { audioWindows, duplicateCut, reviewWindow, shiftCandidate, shortlist } from './clip_windows.js';
import { decideClipRecommendationRecovery } from './clip_recommendation_recovery.js';
import type { HydratedDocument } from 'mongoose';

const BASE_CREDITS = 2750;
const BASE_MINUTES = 60;
const EXTRA_CREDITS_PER_MINUTE = 50;

const DOWNLOAD_TIMEOUT_MS = Math.max(60_000, Number(process.env.CLIP_RECOMMENDATION_DOWNLOAD_TIMEOUT_MS || 3 * 60 * 60 * 1000));
const COMMAND_TIMEOUT_MS = Math.max(60_000, Number(process.env.CLIP_RECOMMENDATION_FFMPEG_TIMEOUT_MS || 30 * 60 * 1000));
const BILLING_RETRY_DELAY_MS = Math.max(60_000, Number(process.env.CLIP_RECOMMENDATION_BILLING_RETRY_DELAY_MS) || 6 * 60 * 60 * 1000);
const NOTIFICATION_RETRY_DELAY_MS = Math.max(60_000, Number(process.env.CLIP_RECOMMENDATION_NOTIFICATION_RETRY_DELAY_MS) || 60 * 60 * 1000);

export interface TwitchVodInfo {
    id: string;
    url: string;
    duration: string;
    durationMinutes: number;
    createdAt?: string;
}

export interface TwitchVodSummary {
    id: string;
    title: string;
    url: string;
    duration: string;
    durationMinutes: number;
    createdAt: string;
    thumbnailUrl: string;
}

interface TwitchVideoApiItem {
    id: string;
    user_id?: string;
    title?: string;
    url: string;
    duration?: string;
    created_at?: string;
    thumbnail_url?: string;
}

export interface RunVodClipRecommendationInput {
    channelID: string;
    channel?: string;
    sessionID?: string;
    streamID?: string;
    vodID?: string;
    vodUrl: string;
    source: 'stream_offline' | 'manual';
    requestedBy?: string;
    queueJobID?: string;
    vodDurationMinutes?: number;
    /**
     * The logo banner discount, snapshotted when the streamer queued the analysis (`POST
     * /clip-recommendations/:channelID/queue`); never for analyses queued when a stream ended.
     */
    brandBannerEligible?: boolean;
    recoveryOnly?: boolean;
    cleanupOnly?: boolean;
    assertActive?: () => Promise<void>;
}

export interface RunVodClipRecommendationResult {
    error: boolean;
    status: 'completed' | 'failed';
    message: string;
    recommendationID?: string;
    approvedCount?: number;
    candidateCount?: number;
    retryable?: boolean;
    phase?: 'analysis' | 'billing' | 'notification';
}

function normalizeValue(value: unknown): string {
    return typeof value === 'string' ? value.trim() : '';
}

export function calculateClipRecommendationCredits(durationMinutes: number): number {
    const minutes = Math.max(1, Math.ceil(Number(durationMinutes || 0)));
    return BASE_CREDITS + Math.max(0, minutes - BASE_MINUTES) * EXTRA_CREDITS_PER_MINUTE;
}

export function parseTwitchDurationMinutes(duration: string): number {
    const normalized = String(duration || '').trim();
    if (!normalized) return 0;
    const hours = Number(normalized.match(/(\d+)h/)?.[1] || 0);
    const minutes = Number(normalized.match(/(\d+)m/)?.[1] || 0);
    const seconds = Number(normalized.match(/(\d+)s/)?.[1] || 0);
    return Math.max(1, Math.ceil(hours * 60 + minutes + seconds / 60));
}

function runCommand(command: string, args: string[], timeoutMs: number): Promise<string> {
    return new Promise((resolve, reject) => {
        const child = spawn(command, args, { stdio: ['ignore', 'pipe', 'pipe'] });
        let stderr = '';
        let stdout = '';
        const timer = setTimeout(() => {
            child.kill('SIGKILL');
            reject(new Error(`${command} timed out after ${timeoutMs}ms`));
        }, timeoutMs);

        child.stdout?.on('data', (chunk) => { stdout = (stdout + String(chunk)).slice(-4000); });
        child.stderr?.on('data', (chunk) => { stderr = (stderr + String(chunk)).slice(-4000); });
        child.on('error', (error) => {
            clearTimeout(timer);
            reject(error);
        });
        child.on('close', (code) => {
            clearTimeout(timer);
            if (code === 0) {
                resolve(stdout);
            } else {
                reject(new Error(command === 'yt-dlp' ? 'Unable to download the Twitch VOD. Check that it is publicly accessible.' : `${command} exited with code ${code}. ${stderr.slice(-500)}`));
            }
        });
    });
}

async function downloadVod(vodUrl: string, outputPath: string): Promise<void> {
    await runCommand('yt-dlp', ['--no-progress', '-S', 'res:720', '-o', outputPath, vodUrl], DOWNLOAD_TIMEOUT_MS);
}

async function mediaDuration(file: string): Promise<number> {
    const raw = await runCommand('ffprobe', [
        '-v', 'error', '-show_entries', 'format=duration', '-of', 'default=nw=1:nk=1', file
    ], COMMAND_TIMEOUT_MS);
    const seconds = Number(raw.trim());
    if (!Number.isFinite(seconds) || seconds <= 0) throw new Error('Could not measure the downloaded VOD');
    return seconds;
}

function sourceRange(videoPath: string, startSeconds: number, durationSeconds: number): string[] {
    return [
        '-nostdin', '-loglevel', 'error', '-y', '-threads', '2',
        '-ss', String(startSeconds), '-i', videoPath, '-t', String(durationSeconds)
    ];
}

async function extractAudioSegment(videoPath: string, audioPath: string, start: number, duration: number) {
    await runCommand('ffmpeg', [
        ...sourceRange(videoPath, start, duration), '-vn', '-ac', '1', '-ar', '16000',
        '-c:a', 'libmp3lame', '-b:a', '40k', audioPath
    ], COMMAND_TIMEOUT_MS);
}

async function renderReviewWindow(videoPath: string, outputPath: string, start: number, duration: number) {
    // At most 78 seconds. Cap the bitrate to leave headroom for base64 expansion.
    const clock = "drawtext=fontfile=/app/clip-clock.ttf:fontsize=31:fontcolor=white:x=4:y=4:box=1:boxcolor=black@0.85:text='%{eif\\:t\\:d}s'";
    await runCommand('ffmpeg', [
        ...sourceRange(videoPath, start, duration), '-map', '0:v:0', '-map', '0:a:0',
        '-vf', "fps=3,scale=-2:'min(480,trunc(ih/2)*2)'," + clock,
        '-c:v', 'libx264', '-threads', '2', '-preset', 'veryfast', '-crf', '29',
        '-maxrate', '500k', '-bufsize', '750k', '-pix_fmt', 'yuv420p',
        '-ac', '1', '-ar', '16000', '-c:a', 'aac', '-b:a', '40k', '-movflags', '+faststart', outputPath
    ], COMMAND_TIMEOUT_MS);
}

async function cutVideoSegment(videoPath: string, outputPath: string, start: number, end: number) {
    await runCommand('ffmpeg', [
        ...sourceRange(videoPath, start, end - start), '-map', '0:v:0', '-map', '0:a:0',
        '-c:v', 'libx264', '-threads', '2', '-preset', 'veryfast', '-pix_fmt', 'yuv420p',
        '-c:a', 'aac', '-movflags', '+faststart', outputPath
    ], COMMAND_TIMEOUT_MS);
    if (Math.abs(await mediaDuration(outputPath) - (end - start)) > 0.5) {
        throw new Error('Clip preview duration does not match the verified range');
    }
}

async function uploadPreviewClip(channelID: string, recommendationID: string, candidateID: string, filePath: string): Promise<{ key: string; url: string }> {
    const { BUCKET, getS3PublicObjectUrl, s3Client } = await import('../../s3.js');
    const key = `clip-recommendations/${channelID}/${recommendationID}/${candidateID}.mp4`;
    const body = await fs.readFile(filePath);
    await s3Client.send(new PutObjectCommand({
        Bucket: BUCKET,
        Key: key,
        Body: body,
        ContentType: 'video/mp4',
        ACL: 'public-read',
        CacheControl: 'private, max-age=86400'
    }));
    return { key, url: getS3PublicObjectUrl(key) };
}

async function findUserByChannelID(channelID: string): Promise<IUsers | null> {
    return UsersSchema.findOne({ accounts: { $elemMatch: { id: channelID, type: 'twitch' } } }).lean().exec();
}

async function ensureCreditsAvailable(user: IUsers, channelID: string, credits: number): Promise<void> {
    const currentCredits = await getAiCredits(user, channelID);
    if (currentCredits.balance < credits) {
        throw new Error(`Not enough AI credits. Required ${credits}, available ${currentCredits.balance}.`);
    }

    if (!user.polar_sh_customer_id) {
        throw new Error('A billing customer is required to charge clip recommendation credits.');
    }
}

/** What an analysis will charge: the list price, or the logo banner price when it was queued with the banner live. */
export function clipRecommendationChargeCredits(recommendation: Pick<IClipRecommendation, 'costCredits' | 'brandBannerEligible'>): number {
    return recommendation.brandBannerEligible === true
        ? brandBannerDiscountedCredits(recommendation.costCredits)
        : recommendation.costCredits;
}

async function chargeCredits(
    user: IUsers,
    channelID: string,
    credits: number,
    brandBannerEligible: boolean,
    reason: string,
    externalId: string,
    verifyBalance = true
): Promise<void> {
    if (verifyBalance) {
        await ensureCreditsAvailable(user, channelID, clipRecommendationChargeCredits({ costCredits: credits, brandBannerEligible }));
    }
    const ingestResult = await ingestPolarSHEvent({
        customerId: user.polar_sh_customer_id,
        channelID,
        externalId,
        // The list price in cents; billing applies the discount the snapshot decided.
        cost: credits / 1000,
        reason,
        mode: 'immediate',
        discount: { mode: 'apply', eligible: brandBannerEligible },
        usage: {
            requestId: externalId,
            category: 'clip_recommendation',
            operation: 'analyze_vod',
            source: 'clip_recommendation',
            provider: 'openrouter',
            resourceType: 'vod_analysis',
            resourceId: externalId
        }
    });
    if (ingestResult.error) {
        throw new Error(ingestResult.message || 'Failed to charge AI credits');
    }
}

async function chargeCompletedRecommendation(
    recommendation: HydratedDocument<IClipRecommendation>,
    user: IUsers,
    channelID: string,
    verifyBalance = true
): Promise<string | null> {
    const attemptedAt = new Date();
    recommendation.billingAttemptCount = Math.max(0, Number(recommendation.billingAttemptCount) || 0) + 1;
    recommendation.billingLastAttemptAt = attemptedAt;
    try {
        await chargeCredits(
            user,
            channelID,
            recommendation.costCredits,
            recommendation.brandBannerEligible === true,
            'vod_clip_recommendation',
            `clip-recommendation-charge:${recommendation.queueJobID || recommendation._id}`,
            verifyBalance
        );
        recommendation.billingStatus = 'charged';
        recommendation.chargeError = '';
        recommendation.chargedAt = new Date();
        recommendation.billingNextRetryAt = null;
        await recommendation.save();
        return null;
    } catch (error) {
        const message = error instanceof Error ? error.message : String(error);
        recommendation.billingStatus = 'failed';
        recommendation.chargeError = message.slice(0, 2000);
        recommendation.billingNextRetryAt = new Date(attemptedAt.getTime() + BILLING_RETRY_DELAY_MS);
        await recommendation.save();
        return message;
    }
}

function buildCandidateDocument(candidate: AudioCandidate) {
    return {
        startSeconds: candidate.startSeconds,
        endSeconds: candidate.endSeconds,
        reason: candidate.reason,
        audioConfidence: candidate.confidence,
        videoApproved: false,
        videoWhy: '',
        s3Key: '',
        previewUrl: '',
        status: 'pending' as const,
        twitchClipID: '',
        created_at: new Date()
    };
}

async function updateLastAnalyzedAt(channelID: string): Promise<void> {
    try {
        await ClipRecommendationConfigSchema.updateOne(
            { channelID },
            { $set: { lastAnalyzedAt: new Date() }, $setOnInsert: { autoAnalyzeEnabled: false } },
            { upsert: true }
        );
    } catch (error) {
        await logWarn({
            worker: 'clip_recommendations',
            message: 'Failed to update clip recommendation completion timestamp',
            channelID,
            error: error instanceof Error ? error.message : String(error)
        }, { channelId: channelID, destination: 'console' });
    }
}

async function fetchTwitchVideos(params: URLSearchParams): Promise<TwitchVideoApiItem[]> {
    const { getTwitchAppHeader } = await import('../../header.js');
    const header = await getTwitchAppHeader();
    const response = await fetch(getTwitchHelixUrl('videos', params.toString()), {
        headers: {
            'Client-Id': header['Client-Id'],
            'Authorization': header.Authorization,
            'Content-Type': header['Content-Type']
        }
    });
    if (!response.ok) {
        throw new Error(`Failed to fetch Twitch VODs: HTTP ${response.status}`);
    }
    const payload = await response.json() as { data?: TwitchVideoApiItem[] };
    return payload.data ?? [];
}

function toTwitchVodSummary(item: TwitchVideoApiItem): TwitchVodSummary {
    return {
        id: item.id,
        title: String(item.title || '').trim(),
        url: item.url,
        duration: item.duration || '',
        durationMinutes: parseTwitchDurationMinutes(item.duration || ''),
        createdAt: item.created_at || '',
        thumbnailUrl: item.thumbnail_url || ''
    };
}

export async function fetchLatestVodForChannel(channelID: string): Promise<TwitchVodInfo | null> {
    const params = new URLSearchParams({ user_id: channelID, type: 'archive', first: '1' });
    const items = await fetchTwitchVideos(params);
    const vod = items[0];
    if (!vod?.url) return null;
    return {
        id: vod.id,
        url: vod.url,
        duration: vod.duration || '',
        durationMinutes: parseTwitchDurationMinutes(vod.duration || ''),
        createdAt: vod.created_at
    };
}

export async function fetchVodById(vodID: string, expectedChannelID?: string): Promise<TwitchVodInfo | null> {
    if (!vodID) return null;
    const params = new URLSearchParams({ id: vodID });
    const items = await fetchTwitchVideos(params);
    const vod = items[0];
    if (!vod?.url) return null;
    if (expectedChannelID && vod.user_id !== expectedChannelID) return null;
    return {
        id: vod.id,
        url: vod.url,
        duration: vod.duration || '',
        durationMinutes: parseTwitchDurationMinutes(vod.duration || ''),
        createdAt: vod.created_at
    };
}

export async function fetchRecentVodsForChannel(channelID: string, days = 7): Promise<TwitchVodSummary[]> {
    const params = new URLSearchParams({ user_id: channelID, type: 'archive', first: '100' });
    const items = await fetchTwitchVideos(params);
    const summaries = items.map(toTwitchVodSummary);
    if (!summaries.length) return [];

    const cutoffSeconds = Math.max(0, Math.floor((Date.now() - Math.max(1, days) * 24 * 60 * 60 * 1000) / 1000));
    return summaries.filter((vod) => {
        if (!vod.createdAt) return true;
        const createdSeconds = Math.floor(Date.parse(vod.createdAt) / 1000);
        return Number.isFinite(createdSeconds) ? createdSeconds >= cutoffSeconds : true;
    });
}

export async function runVodClipRecommendationWorkflow(input: RunVodClipRecommendationInput, {
    charge = chargeCompletedRecommendation,
    notify = sendClipCompletionNotification,
    deletePreviews = deleteClipRecommendationPreviews,
    reportError = logError
}: {
    charge?: typeof chargeCompletedRecommendation;
    notify?: typeof sendClipCompletionNotification;
    deletePreviews?: typeof deleteClipRecommendationPreviews;
    reportError?: typeof logError;
} = {}): Promise<RunVodClipRecommendationResult> {
    const channelID = normalizeValue(input.channelID);
    const vodUrl = normalizeValue(input.vodUrl);
    const modelID = CLIP_RECOMMENDATION_MODEL_ID;
    const queueJobID = normalizeValue(input.queueJobID);
    const recommendationID = randomUUID();
    const workDir = path.join(os.tmpdir(), `clip-recommendations-${recommendationID}`);
    let recommendationObjectID = '';
    let recommendation: HydratedDocument<IClipRecommendation> | null = null;
    let analysisPersisted = false;
    let workDirCreated = false;

    if (!channelID || !vodUrl) {
        return { error: true, status: 'failed', message: 'channelID and vodUrl are required' };
    }

    try {
        await input.assertActive?.();
        if (queueJobID) {
            recommendation = await ClipRecommendationSchema.findOne({ queueJobID }).select('+notificationPayload').exec();
            if (recommendation && recommendation.channelID !== channelID) {
                return { error: true, status: 'failed', message: 'Recommendation belongs to another channel', retryable: false };
            }
            if (input.recoveryOnly && !recommendation) {
                return { error: true, status: 'failed', message: 'Recovery recommendation no longer exists', retryable: false };
            }
            if (recommendation) {
                analysisPersisted = Boolean(recommendation.analysisCompletedAt);
                const recoveryAction = decideClipRecommendationRecovery(recommendation);
                recommendationObjectID = String(recommendation._id);
                if (input.cleanupOnly) {
                    if (recommendation.status !== 'failed' || analysisPersisted || recommendation.billingStatus === 'charged') {
                        return { error: false, status: 'completed', message: 'Preview cleanup is no longer required' };
                    }
                    await input.assertActive?.();
                    await deletePreviews(recommendation);
                    recommendation.previewCleanupPending = false;
                    recommendation.previewCleanupError = '';
                    recommendation.previewCleanupNextRetryAt = null;
                    await recommendation.save();
                    return { error: false, status: 'failed', message: 'Failed analysis previews cleaned', recommendationID: recommendationObjectID };
                }
                if (input.recoveryOnly && !analysisPersisted) {
                    return { error: true, status: 'failed', message: 'Recovery cannot restart an incomplete analysis', retryable: false };
                }
                if (recoveryAction === 'return-completed') {
                    return {
                        error: false,
                        status: 'completed',
                        message: 'Clip recommendation job was already completed',
                        recommendationID: recommendationObjectID,
                        candidateCount: recommendation.candidateCount,
                        approvedCount: recommendation.approvedCount
                    };
                }
                if (recoveryAction === 'refuse-charged') {
                    return {
                        error: true,
                        status: 'failed',
                        message: 'Recommendation is charged without a completed analysis; refusing to repeat the charge',
                        recommendationID: recommendationObjectID,
                        candidateCount: recommendation.candidateCount,
                        approvedCount: recommendation.approvedCount,
                        retryable: false,
                        phase: 'billing'
                    };
                }
                if (recoveryAction === 'retry-notification') {
                    const user = await findUserByChannelID(channelID);
                    if (!user) throw new Error('User not found for channel');
                    await input.assertActive?.();
                    await notify(recommendation, user, channelID, normalizeValue(input.channel));
                    return {
                        error: false,
                        status: 'completed',
                        message: 'Clip recommendation completion notification reconciled',
                        recommendationID: recommendationObjectID,
                        candidateCount: recommendation.candidateCount,
                        approvedCount: recommendation.approvedCount
                    };
                }
                if (recoveryAction === 'retry-billing') {
                    const user = await findUserByChannelID(channelID);
                    if (!user) throw new Error('User not found for channel');
                    await input.assertActive?.();
                    const chargeError = await charge(recommendation, user, channelID, false);
                    if (chargeError) {
                        return {
                            error: true,
                            status: 'completed',
                            message: `Clip analysis completed but billing failed: ${chargeError}`,
                            recommendationID: recommendationObjectID,
                            candidateCount: recommendation.candidateCount,
                            approvedCount: recommendation.approvedCount,
                            retryable: true,
                            phase: 'billing'
                        };
                    }
                    await updateLastAnalyzedAt(channelID);
                    await input.assertActive?.();
                    await notify(recommendation, user, channelID, normalizeValue(input.channel));
                    return {
                        error: false,
                        status: 'completed',
                        message: 'Clip recommendation billing recovered',
                        recommendationID: recommendationObjectID,
                        candidateCount: recommendation.candidateCount,
                        approvedCount: recommendation.approvedCount
                    };
                }

                await input.assertActive?.();
                await deletePreviews(recommendation);
                recommendation.status = 'pending';
                recommendation.errorMessage = '';
                recommendation.billingStatus = 'pending';
                recommendation.chargeError = '';
                recommendation.chargedAt = null;
                recommendation.analysisCompletedAt = null;
                recommendation.billingAttemptCount = 0;
                recommendation.billingLastAttemptAt = null;
                recommendation.billingNextRetryAt = null;
                recommendation.completedAt = null;
                recommendation.startedAt = null;
                recommendation.candidates = [] as any;
                recommendation.candidateCount = 0;
                recommendation.approvedCount = 0;
                recommendation.notificationStatus = 'pending';
                recommendation.notificationError = '';
                recommendation.notificationLastAttemptAt = null;
                recommendation.notificationNextRetryAt = null;
                recommendation.notifiedAt = null;
                recommendation.notificationPayload = undefined;
                recommendation.previewCleanupPending = false;
                recommendation.previewCleanupError = '';
                recommendation.previewCleanupNextRetryAt = null;
            }
        }

        if (input.recoveryOnly) {
            return { error: true, status: 'failed', message: 'Recovery requires a completed keyed recommendation', retryable: false };
        }

        const durationMinutes = Math.max(1, Math.ceil(Number(input.vodDurationMinutes || 0)));
        const costCredits = calculateClipRecommendationCredits(durationMinutes);
        const brandBannerEligible = input.brandBannerEligible === true && input.source === 'manual';
        await input.assertActive?.();
        if (!recommendation) {
            recommendation = await ClipRecommendationSchema.create({
                channelID,
                channel: normalizeValue(input.channel),
                sessionID: normalizeValue(input.sessionID),
                streamID: normalizeValue(input.streamID),
                vodID: normalizeValue(input.vodID),
                vodUrl,
                source: input.source,
                status: 'pending',
                requestedBy: normalizeValue(input.requestedBy),
                queueJobID: queueJobID || undefined,
                modelID,
                vodDurationMinutes: durationMinutes,
                costCredits,
                brandBannerEligible,
                billingStatus: 'pending',
                notificationStatus: 'pending',
                candidates: []
            });
            recommendationObjectID = String(recommendation._id);
        } else {
            recommendation.channel = normalizeValue(input.channel);
            recommendation.sessionID = normalizeValue(input.sessionID);
            recommendation.streamID = normalizeValue(input.streamID);
            recommendation.vodID = normalizeValue(input.vodID);
            recommendation.vodUrl = vodUrl;
            recommendation.source = input.source;
            recommendation.requestedBy = normalizeValue(input.requestedBy);
            recommendation.modelID = modelID;
            recommendation.vodDurationMinutes = durationMinutes;
            recommendation.costCredits = costCredits;
            recommendation.brandBannerEligible = brandBannerEligible;
            await recommendation.save();
        }

        const user = await findUserByChannelID(channelID);
        if (!user) {
            throw new Error('User not found for channel');
        }

        const outputLanguage = normalizeClipRecommendationLanguage(user.language);

        // The balance must cover what the analysis will really charge.
        await ensureCreditsAvailable(user, channelID, clipRecommendationChargeCredits({ costCredits, brandBannerEligible }));
        await input.assertActive?.();
        recommendation.status = 'processing';
        recommendation.startedAt = new Date();
        await recommendation.save();

        const vodPath = path.join(workDir, 'vod.mp4');
        await fs.mkdir(workDir, { recursive: true });
        workDirCreated = true;
        await downloadVod(vodUrl, vodPath);

        const totalSeconds = await mediaDuration(vodPath);
        if (totalSeconds < 5) throw new PermanentRequestError('The VOD is too short for a clip.');
        const windows = audioWindows(totalSeconds);
        const discovered: AudioCandidate[] = [];
        const request = { channelID, recommendationID: recommendationObjectID, language: outputLanguage, assertActive: input.assertActive };
        const audioPath = path.join(workDir, 'audio.mp3');
        for (const { start, ...window } of windows) {
            await input.assertActive?.();
            await extractAudioSegment(vodPath, audioPath, start, window.durationSeconds);
            const local = await analyzeVodAudioForClipMoments({ ...request, ...window, audioPath });
            discovered.push(...local.map(candidate => shiftCandidate(candidate, start)));
            await fs.unlink(audioPath);
        }

        const audioCandidates = shortlist(discovered, totalSeconds);
        // Persist IDs before uploading so recovery can reconstruct every preview key.
        const candidateDocs = audioCandidates.map(buildCandidateDocument);
        recommendation.candidates = candidateDocs as any;
        recommendation.candidateCount = candidateDocs.length;
        await input.assertActive?.();
        await recommendation.save();

        // Preserve the uncharged outcome when discovery returns no candidates.
        if (audioCandidates.length === 0) {
            // The dashboard recognizes "zero candidates" and localizes the empty result.
            const message = 'Audio analysis returned zero candidates. No credits were charged.';
            await ClipRecommendationSchema.findByIdAndUpdate(recommendationObjectID, {
                $set: {
                    status: 'failed',
                    errorMessage: message,
                    completedAt: new Date()
                }
            }).exec();
            await logWarn({
                worker: 'clip_recommendations',
                message: 'Audio analysis returned zero candidates',
                channelID,
                recommendationID: recommendationObjectID,
                segmentCount: windows.length
            }, { channelId: channelID, destination: 'both' });
            return {
                error: true,
                status: 'failed',
                message,
                recommendationID: recommendationObjectID,
                candidateCount: 0,
                approvedCount: 0,
                retryable: false,
                phase: 'analysis'
            };
        }

        const reviewPath = path.join(workDir, 'review.mp4');
        const previewPath = path.join(workDir, 'preview.mp4');
        let approvedCount = 0;
        for (const [index, candidate] of audioCandidates.entries()) {
            await input.assertActive?.();
            const { start, durationSeconds, candidate: relative } = reviewWindow(candidate, totalSeconds);
            await renderReviewWindow(vodPath, reviewPath, start, durationSeconds);
            const result = await verifyCandidateVideo({
                ...request, videoPath: reviewPath, durationSeconds, candidate: relative
            });
            await fs.unlink(reviewPath);
            const doc = recommendation.candidates[index];
            const range = {
                startSeconds: start + result.startSeconds,
                endSeconds: Math.min(totalSeconds, start + result.endSeconds)
            };
            // The verifier can move two distinct audio proposals onto the same event.
            const duplicate = result.approved && recommendation.candidates.some(
                other => other.videoApproved && duplicateCut(other, range)
            );
            doc.videoApproved = result.approved && !duplicate;
            doc.videoWhy = duplicate
                ? (outputLanguage === 'es' ? 'Este momento ya está incluido en otro clip.' : 'This moment is already in another clip.')
                : result.why;
            doc.status = doc.videoApproved ? 'approved' : 'rejected';
            if (doc.videoApproved) {
                if (result.title) doc.reason = result.title;
                doc.startSeconds = range.startSeconds;
                doc.endSeconds = range.endSeconds;
                await input.assertActive?.();
                await cutVideoSegment(vodPath, previewPath, doc.startSeconds, doc.endSeconds);
                await input.assertActive?.();
                const upload = await uploadPreviewClip(channelID, recommendationObjectID, String(doc._id), previewPath);
                doc.s3Key = upload.key;
                doc.previewUrl = upload.url;
                approvedCount++;
                await fs.unlink(previewPath);
            }
            recommendation.approvedCount = approvedCount;
            await input.assertActive?.();
            await recommendation.save();
        }

        recommendation.status = 'completed';
        recommendation.analysisCompletedAt = new Date();
        recommendation.completedAt = recommendation.analysisCompletedAt;
        recommendation.approvedCount = approvedCount;
        await input.assertActive?.();
        await recommendation.save();
        analysisPersisted = true;

        await input.assertActive?.();
        const chargeError = await charge(recommendation, user, channelID);
        if (chargeError) {
            await reportError({
                worker: 'clip_recommendations',
                message: 'VOD clip recommendation analysis completed but billing failed',
                channelID,
                recommendationID: recommendationObjectID,
                error: chargeError
            }, { channelId: channelID, destination: 'both' });
            return {
                error: true,
                status: 'completed',
                message: `Clip analysis completed but billing failed: ${chargeError}`,
                recommendationID: recommendationObjectID,
                candidateCount: audioCandidates.length,
                approvedCount,
                retryable: true,
                phase: 'billing'
            };
        }

        await updateLastAnalyzedAt(channelID);

        await input.assertActive?.();
        await notify(recommendation, user, channelID, normalizeValue(input.channel));

        await logInfo({
            worker: 'clip_recommendations',
            message: 'VOD clip recommendation workflow completed',
            channelID,
            recommendationID: recommendationObjectID,
            candidateCount: audioCandidates.length,
            approvedCount,
            costCredits
        }, { channelId: channelID, destination: 'console' });

        return {
            error: false,
            status: 'completed',
            message: 'Clip recommendation workflow completed',
            recommendationID: recommendationObjectID,
            candidateCount: audioCandidates.length,
            approvedCount
        };
    } catch (error) {
        const message = error instanceof Error ? error.message : String(error);
        // A lost lease must not rewrite or delete another worker's current work.
        await input.assertActive?.();
        const analysisCompleted = analysisPersisted;
        const billingCompleted = recommendation?.billingStatus === 'charged';
        if (recommendationObjectID && analysisCompleted && billingCompleted) {
            await ClipRecommendationSchema.findOneAndUpdate({
                _id: recommendationObjectID,
                notificationStatus: { $nin: ['sent', 'not_required'] }
            }, {
                $set: {
                    notificationStatus: 'failed',
                    notificationError: message.slice(0, 2000),
                    notificationNextRetryAt: new Date(Date.now() + NOTIFICATION_RETRY_DELAY_MS)
                }
            }).exec().catch(() => null);
        } else if (recommendationObjectID && analysisCompleted) {
            await ClipRecommendationSchema.findByIdAndUpdate(recommendationObjectID, {
                $set: {
                    billingStatus: 'failed',
                    chargeError: message.slice(0, 2000),
                    billingNextRetryAt: new Date(Date.now() + BILLING_RETRY_DELAY_MS)
                }
            }).exec().catch(() => null);
        } else if (recommendationObjectID) {
            // A final save may have committed despite response loss. Never mark
            // that completed analysis failed or remove its previews.
            const failed = await ClipRecommendationSchema.findOneAndUpdate({
                _id: recommendationObjectID, analysisCompletedAt: null, billingStatus: { $ne: 'charged' }
            }, {
                $set: {
                    status: 'failed',
                    errorMessage: message,
                    completedAt: new Date(),
                    previewCleanupPending: true,
                    previewCleanupNextRetryAt: new Date(Date.now() + NOTIFICATION_RETRY_DELAY_MS)
                }
            }, { new: true }).exec();
            if (failed) {
                try {
                    await input.assertActive?.();
                    await deletePreviews(failed);
                    failed.previewCleanupPending = false;
                    failed.previewCleanupError = '';
                    failed.previewCleanupNextRetryAt = null;
                    await input.assertActive?.();
                    await failed.save();
                } catch (cleanupError) {
                    await input.assertActive?.();
                    failed.previewCleanupError = (cleanupError instanceof Error ? cleanupError.message : String(cleanupError)).slice(0, 2000);
                    await failed.save();
                }
            }
        } else {
            await ClipRecommendationSchema.create({
                channelID,
                channel: normalizeValue(input.channel),
                sessionID: normalizeValue(input.sessionID),
                streamID: normalizeValue(input.streamID),
                vodID: normalizeValue(input.vodID),
                vodUrl,
                source: input.source,
                status: 'failed',
                requestedBy: normalizeValue(input.requestedBy),
                queueJobID: queueJobID || undefined,
                modelID,
                vodDurationMinutes: Number(input.vodDurationMinutes || 0),
                errorMessage: message,
                completedAt: new Date()
            }).catch(() => null);
        }

        await reportError({
            worker: 'clip_recommendations',
            message: 'VOD clip recommendation workflow failed',
            channelID,
            error: message,
            stack: error instanceof Error ? error.stack : undefined
        }, { channelId: channelID, destination: 'both' });

        if (analysisCompleted) {
            return {
                error: true,
                status: 'completed',
                message: `Clip analysis completed but ${billingCompleted ? 'notification' : 'billing'} recovery failed: ${message}`,
                recommendationID: recommendationObjectID,
                candidateCount: recommendation?.candidateCount,
                approvedCount: recommendation?.approvedCount,
                retryable: true,
                phase: billingCompleted ? 'notification' : 'billing'
            };
        }
        return { error: true, status: 'failed', message, retryable: !(error instanceof PermanentRequestError), phase: 'analysis' };
    } finally {
        if (workDirCreated) await fs.rm(workDir, { recursive: true, force: true }).catch(() => undefined);
    }
}
