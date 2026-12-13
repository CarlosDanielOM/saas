import { studioHasSource, publishStudioTrigger, publishWidgetEvent, widgetsUse } from '../../overlays/bridge.js';
import { randomUUID } from 'node:crypto';
import { recordChannel } from '../../utils/growth/enrollment.js';
import express, { type Request, type Response } from 'express';
import fs from 'fs';
import { promises as fsPromises } from 'fs';
import multer from 'multer';
import pLimit from 'p-limit';
import os from 'os';
import path from 'path';
import UsersSchema from '../../schemas/users.schema.js';
import { TriggerSchema, type ITrigger } from '../../schemas/trigger.schema.js';
import { RedemptionRewardSchema } from '../../schemas/redemption_reward.schema.js';
import { MediaAssetSchema, type IMediaAsset } from '../../schemas/media_asset.schema.js';
import { UserMediaLibraryItemSchema, type IUserMediaLibraryItem } from '../../schemas/user_media_library_item.schema.js';
import TwitchStreamers from '../../classes/twitch_streamers.class.js';
import { uploadTriggerFileToS3 } from '../../utils/s3.js';
import { scheduleThumbnailGeneration } from '../../utils/thumbnail_generator.js';
import { thumbnailSkipReason } from '../../utils/thumbnail_policy.js';
import { getUrl } from '../../utils/dev.js';
import { authMiddleware } from '../../middleware/auth.middleware.js';
import { getIO } from '../../server/websocket.js';
import { error } from '../../utils/logger.js';
import { cleanupRewardArtifacts, createRewardWithEventsub, patchTwitchReward } from '../services/reward_creation.service.js';
import {
    buildMediaS3Key,
    buildMediaAssetSearchPattern,
    buildMediaPlaybackUrl,
    buildStoredMediaFileName,
    getChannelQuotaUsageBytes,
    getDefaultMediaScope,
    getFileExtension,
    getInitialMarketplaceStatus,
    getMediaQuotaChargeBytes,
    getPlanStorageQuotaBytes,
    getPlanUploadLimitBytes,
    hasTriggerPermission,
    inferMediaTypeFromMimeType,
    isValidMediaDisplayName,
    normalizePlanTier
} from '../services/media_library.service.js';
import { OverlayError } from '../../overlays/store.js';
import { renderTemplate } from '../../overlays/ast.js';
import { LookError, MAX_LOOK_BYTES, checkLookMedia, editorLook, firedByEvent, lookBytes, lookRevisionFilter, lookRevisionOf, lookSummary, sampleViewer, validateLookLayout, withTriggerMediaLock, type ValidatedLook } from '../../overlays/trigger-look.js';
import { resolveTriggerPlaybackAsset } from '../../functions/triggers/resolve_trigger_file.trigger.js';
import { ChannelExtensionItemSchema } from '../../schemas/channel_extension_item.schema.js';
import { classifyMedia } from '../../media_optimize/classify.js';
import { MediaProbeError, probeMediaFile } from '../../media_optimize/probe.js';
import { optimizeSummary } from '../../media_optimize/select.js';
import { MEDIA_OPTIMIZE_VERSION, type MediaOptimizeReason, type MediaOptimizeState, type MediaProbe } from '../../media_optimize/types.js';
import { tombstoneMediaAsset } from '../../utils/media_cleanup.js';
import { grantCopyReports } from '../../media_optimize/copy_reports.js';

interface TriggerRequest extends Request {
    user?: {
        id?: string;
        login?: string;
        display_name?: string;
        profile_image_url?: string;
    };
}

interface MulterRequest extends TriggerRequest {
    file?: Express.Multer.File;
    body: {
        name?: string;
        scope?: 'public' | 'private';
        localAlias?: string;
        libraryItemID?: string;
        triggerName?: string;
        [key: string]: unknown;
    };
}

interface TriggerRewardInput {
    create?: boolean;
    title?: string;
    prompt?: string;
    cost?: number;
    message?: string;
    cooldown?: number;
    userInput?: boolean;
    skipQueue?: boolean;
    isEnabled?: boolean;
    costChange?: number;
    returnToOriginalCost?: boolean;
    duration?: number;
    backgroundColor?: string;
    type?: string;
    createdFrom?: string;
    createdFor?: string;
}

const TRIGGER_NAME_REGEX = /^[A-Za-z0-9_]+$/;

const router = express.Router();
const uploadTempDir = path.join(os.tmpdir(), 'dimabot-trigger-uploads');

fs.mkdirSync(uploadTempDir, { recursive: true });

// HEIC/HEIF photos stay refused (OBS can't show them); iPhone MOV videos are accepted and get an OBS copy.
const acceptableMimeTypes = [
    'video/mp4', 'video/mov', 'video/quicktime', 'video/avi', 'video/flv', 'video/wmv', 'video/webm', 'video/mkv',
    'image/gif', 'image/jpg', 'image/jpeg', 'image/png', 'image/bmp', 'image/tiff', 'image/svg', 'image/webp',
    'audio/mp3', 'audio/mpeg', 'audio/flac', 'audio/wav', 'audio/ogg', 'audio/aac', 'audio/wma', 'audio/m4a'
];

// Browsers send an empty or generic MIME for some files (an iPhone .mov on Windows). Those are let through by
// extension only and kept only when the upload probe confirms the type (MEDIA_OPTIMIZE.md → API surface).
// Audio, SVG and HEIC/HEIF have no entry: the probe can't confirm them, so they stay refused without a real MIME.
const genericUploadMimeTypes = ['', 'application/octet-stream'];
const uploadMimeTypeByExtension: Record<string, string> = {
    mp4: 'video/mp4', m4v: 'video/mp4', mov: 'video/quicktime', webm: 'video/webm', mkv: 'video/x-matroska',
    avi: 'video/x-msvideo', flv: 'video/x-flv', wmv: 'video/x-ms-wmv',
    gif: 'image/gif', jpg: 'image/jpeg', jpeg: 'image/jpeg', png: 'image/png', bmp: 'image/bmp', tif: 'image/tiff', tiff: 'image/tiff',
    webp: 'image/webp'
};

function uploadFileExtension(fileName: string | undefined): string {
    const match = /\.([A-Za-z0-9]{1,8})$/.exec(fileName || '');
    return match ? match[1].toLowerCase() : '';
}

/** The MIME an upload is stored with: its own when allowed, else (generic MIME only) the one its extension implies. */
function resolveUploadMimeType(file: { mimetype?: string; originalname?: string }): string | null {
    const mimetype = file.mimetype ?? '';
    if (acceptableMimeTypes.includes(mimetype)) {
        return mimetype;
    }
    if (!genericUploadMimeTypes.includes(mimetype)) {
        return null;
    }
    const extension = uploadFileExtension(file.originalname);
    return Object.hasOwn(uploadMimeTypeByExtension, extension) ? uploadMimeTypeByExtension[extension] : null;
}

// Upload probe (MEDIA_OPTIMIZE.md → Data model): bounded ffprobe of the multer temp file, at most two at once in this
// process. A probe that can't start within 10 s of queueing counts as a timeout, so a burst never holds uploads long.
const UPLOAD_PROBE_TIMEOUT_MS = 10_000;
const UPLOAD_PROBE_QUEUE_WAIT_MS = 10_000;
const uploadProbeLimit = pLimit(2);
const VIDEO_PROBE_CONTAINERS: ReadonlyArray<MediaProbe['container']> = ['mp4', 'mov', 'webm', 'matroska', 'avi', 'flv', 'asf'];

interface UploadInspection {
    /** Stored on the asset: only with a successful classification. */
    probe?: MediaProbe;
    optimize: MediaOptimizeState;
    /** What ffprobe saw, even if classification failed (identifies generic-MIME uploads). */
    probed: MediaProbe | null;
}

/** Exported for tests only. */
export function probeUploadFile(filePath: string, options: { mimeType: string; fileName: string }, signal: AbortSignal): Promise<MediaProbe> {
    const startBy = Date.now() + UPLOAD_PROBE_QUEUE_WAIT_MS;
    let started = false;
    // Set once the caller stopped waiting for a queued probe: from then on the probe must never start.
    let gaveUp = false;
    const job = uploadProbeLimit(() => {
        if (gaveUp || signal.aborted || Date.now() > startBy) {
            return Promise.reject(new MediaProbeError('timeout', signal.aborted ? 'Upload probe cancelled' : 'Upload probe queue is busy'));
        }
        started = true;
        return probeMediaFile(filePath, { timeoutMs: UPLOAD_PROBE_TIMEOUT_MS, ...options });
    });
    // A queued probe gives up at the queue deadline or on cancel and then never starts. A started probe is waited for
    // (ffprobe has its own timeout), so the caller never deletes the temp file under it; the hard deadline is a backstop.
    let queueTimer: NodeJS.Timeout | undefined;
    let hardTimer: NodeJS.Timeout | undefined;
    let onAbort: (() => void) | undefined;
    const deadline = new Promise<never>((_resolve, reject) => {
        const giveUpWhileQueued = (message: string) => () => {
            if (started) return;
            gaveUp = true;
            reject(new MediaProbeError('timeout', message));
        };
        queueTimer = setTimeout(giveUpWhileQueued('Upload probe queue is busy'), UPLOAD_PROBE_QUEUE_WAIT_MS);
        queueTimer.unref();
        onAbort = giveUpWhileQueued('Upload probe cancelled');
        signal.addEventListener('abort', onAbort, { once: true });
        hardTimer = setTimeout(() => {
            if (!started) gaveUp = true;
            reject(new MediaProbeError('timeout', 'Upload probe took too long'));
        }, UPLOAD_PROBE_QUEUE_WAIT_MS + UPLOAD_PROBE_TIMEOUT_MS + 1000);
        hardTimer.unref();
    });
    return Promise.race([job, deadline]).finally(() => {
        clearTimeout(queueTimer);
        clearTimeout(hardTimer);
        if (onAbort) signal.removeEventListener('abort', onAbort);
    });
}

/**
 * Probe + classification for a new upload. Never rejects: audio and SVG are skipped without probing; a probe or
 * classification failure leaves `pending` without `probe`, and the media-optimize worker probes again.
 */
async function inspectUpload(
    file: Express.Multer.File,
    asset: { mimeType: string; mediaType: IMediaAsset['mediaType'] },
    signal: AbortSignal
): Promise<UploadInspection> {
    const optimize = (status: 'pending' | 'skipped', reasons: MediaOptimizeReason[]): MediaOptimizeState => ({
        status,
        version: MEDIA_OPTIMIZE_VERSION,
        reasons,
        attempts: 0,
        pendingKeys: [],
        failedKinds: [],
        updatedAt: new Date()
    });

    if (asset.mediaType === 'audio') {
        return { optimize: optimize('skipped', ['audio']), probed: null };
    }
    if (asset.mimeType === 'image/svg' || asset.mimeType === 'image/svg+xml') {
        return { optimize: optimize('skipped', ['unsupported']), probed: null };
    }

    let probe: MediaProbe;
    try {
        probe = await probeUploadFile(file.path, { mimeType: file.mimetype ?? '', fileName: file.originalname || '' }, signal);
    } catch (err) {
        if (signal.aborted) {
            return { optimize: optimize('pending', []), probed: null };
        }
        console.warn('media: upload probe failed', err instanceof MediaProbeError ? err.code : 'error',
            err instanceof Error ? err.message.slice(0, 200) : String(err).slice(0, 200));
        return { optimize: optimize('pending', []), probed: null };
    }

    try {
        const plan = classifyMedia(probe, asset);
        return { probe, optimize: optimize(plan.status, plan.reasons), probed: probe };
    } catch (err) {
        console.warn('media: upload classification failed', err instanceof Error ? err.message.slice(0, 200) : String(err).slice(0, 200));
        return { optimize: optimize('pending', []), probed: probe };
    }
}

/** Whether the probe confirms what a generic-MIME upload's extension claims. */
function probeMatchesMediaType(probe: MediaProbe, mediaType: IMediaAsset['mediaType']): boolean {
    if (mediaType === 'video') return VIDEO_PROBE_CONTAINERS.includes(probe.container) && Boolean(probe.vcodec);
    if (mediaType === 'gif') return probe.container === 'gif';
    if (mediaType === 'image') return probe.container === 'image' || probe.container === 'apng';
    return false;
}

function mapLibraryItemResponse(libraryItem: IUserMediaLibraryItem, asset: IMediaAsset | null): Record<string, unknown> {
    return {
        _id: libraryItem._id,
        assetID: libraryItem.assetID,
        relationType: libraryItem.relationType,
        localAlias: libraryItem.localAlias,
        quotaBytesCharged: libraryItem.quotaBytesCharged,
        assetScope: libraryItem.assetScope,
        mediaType: libraryItem.mediaType,
        isActive: libraryItem.isActive,
        createdAt: libraryItem.createdAt,
        updatedAt: libraryItem.updatedAt,
        asset: asset ? {
            _id: asset._id,
            ownerChannelID: asset.ownerChannelID,
            ownerChannelName: asset.ownerChannelName,
            displayName: asset.displayName,
            fileName: asset.fileName,
            extension: asset.extension,
            mimeType: asset.mimeType,
            mediaType: asset.mediaType,
            bytes: asset.bytes,
            storageUrl: asset.storageUrl,
            playbackUrl: buildMediaPlaybackUrl(asset._id),
            proxyPath: asset.proxyPath,
            scope: asset.scope,
            marketplaceStatus: asset.marketplaceStatus,
            // OBS copy status and sizes only (MEDIA_OPTIMIZE.md → API surface); never keys, probe data or errors.
            optimize: optimizeSummary(asset),
            createdAt: asset.createdAt,
            updatedAt: asset.updatedAt
        } : null
    };
}

/** Public catalog rows: an explicit field list, so internal fields (probe, optimize, copies, keys) never leak. */
const PUBLIC_ASSET_FIELDS = '_id ownerChannelID ownerChannelName displayName fileName extension mimeType mediaType bytes storageUrl proxyPath scope marketplaceStatus createdAt updatedAt';

function mapPublicAssetResponse(asset: IMediaAsset): Record<string, unknown> {
    return {
        _id: asset._id,
        ownerChannelID: asset.ownerChannelID,
        ownerChannelName: asset.ownerChannelName,
        displayName: asset.displayName,
        fileName: asset.fileName,
        extension: asset.extension,
        mimeType: asset.mimeType,
        mediaType: asset.mediaType,
        bytes: asset.bytes,
        storageUrl: asset.storageUrl,
        playbackUrl: buildMediaPlaybackUrl(asset._id),
        proxyPath: asset.proxyPath,
        scope: asset.scope,
        marketplaceStatus: asset.marketplaceStatus,
        createdAt: asset.createdAt,
        updatedAt: asset.updatedAt
    };
}

/**
 * Run under withTriggerMediaLock right before a trigger's media reference is written: null when the library item is
 * still this channel's, active and on the same asset, and that asset is live; else the error message. A delete that
 * ran meanwhile (e.g. during Twitch reward creation) makes it fail; the delete takes the same lock and refuses media
 * a trigger references, so one of the two always sees the other.
 */
async function triggerMediaGone(channelID: string, libraryItemID: unknown, assetID: unknown): Promise<string | null> {
    if (!await UserMediaLibraryItemSchema.exists({ _id: libraryItemID, channelID, assetID, isActive: true, deletedAt: null })) {
        return 'Library item not found';
    }
    return await MediaAssetSchema.exists({ _id: assetID, deletedAt: null }) ? null : 'Media asset not found';
}

/** Reward fields the stored row keeps (RedemptionRewardSchema): an applied edit of these can be put back. */
const REVERTIBLE_REWARD_FIELDS = ['title', 'prompt', 'cost', 'cooldown', 'isEnabled', 'message', 'costChange', 'returnToOriginalCost', 'duration', 'backgroundColor'] as const;
/** The ones Twitch itself keeps (the others live only on our row, so their revert needs no Twitch call). */
const TWITCH_REWARD_FIELDS = new Set<string>(['title', 'prompt', 'cost', 'cooldown', 'isEnabled', 'backgroundColor']);

/**
 * The Twitch body and the row update that put an applied reward edit back; `applied` = the row values this request wrote
 * (the revert only touches a row that still holds them, so a newer edit from elsewhere is never undone).
 */
interface RewardEditRevert { twitch: Record<string, unknown>; db: Record<string, unknown>; applied?: Record<string, unknown>; }

/**
 * Snapshot, taken from the stored row before the edit is applied, of the old values of the fields `patch` changes.
 * Fields the row doesn't keep (userInput, skipQueue) have no stored value and are not reverted.
 */
function rewardEditRevert(patch: Record<string, unknown>, stored: Record<string, unknown>): RewardEditRevert {
    const twitch: Record<string, unknown> = {};
    const db: Record<string, unknown> = {};
    for (const field of REVERTIBLE_REWARD_FIELDS) {
        const changed = field in patch || (field === 'backgroundColor' && 'background_color' in patch);
        const old = stored[field];
        if (!changed || old === undefined || old === null) continue;
        db[field] = old;
        // Never send Twitch an empty colour: it would refuse the whole revert.
        if (!TWITCH_REWARD_FIELDS.has(field) || (field === 'backgroundColor' && (typeof old !== 'string' || old === ''))) continue;
        twitch[field] = old;
        if (field === 'backgroundColor') twitch.background_color = old;
    }
    return { twitch, db };
}

/**
 * Best effort: puts an applied reward edit back on the stored row, then on Twitch (the row's message is what the bot
 * runs, so it goes back even when Twitch refuses). Only while the row still holds what this request wrote (or the row
 * edit never landed): if another edit changed the reward meanwhile, neither side is touched. Failures are logged, never thrown.
 */
async function revertRewardEdit(channelID: string, rewardID: string, revert: RewardEditRevert): Promise<void> {
    const logFailure = async (where: string, err: unknown) => {
        try {
            await error({
                error: 'Reward edit not reverted',
                message: `The trigger update failed but its reward edit stays on ${where}`,
                rewardID,
                revert: revert.db,
                reason: err instanceof Error ? err.message : String(err)
            }, { channelId: channelID, destination: 'both' });
        } catch { /* logging must not fail the request */ }
    };
    let ours = true;
    if (Object.keys(revert.db).length > 0) {
        try {
            const reverted = await RedemptionRewardSchema.findOneAndUpdate({ channelID, rewardID, ...(revert.applied ?? {}) }, revert.db);
            // Not matched: either the row edit never landed (the row still holds the old values) or another edit won.
            ours = !!reverted || !!await RedemptionRewardSchema.exists({ channelID, rewardID, ...revert.db });
        } catch (err) {
            await logFailure('the stored reward', err);
        }
    }
    if (!ours) {
        await logFailure('the reward (changed again meanwhile; the newer edit is kept)', new Error('reward changed meanwhile'));
        return;
    }
    if (Object.keys(revert.twitch).length > 0) {
        try {
            const result = await patchTwitchReward(channelID, revert.twitch, rewardID);
            if (!result || result.error) throw new Error(String(result?.message || result?.error || 'no reward returned'));
        } catch (err) {
            await logFailure('Twitch', err);
        }
    }
}

async function ensureTriggerPermission(
    req: TriggerRequest,
    res: Response,
    channelID: string,
    requiredPermissions: string[]
): Promise<boolean> {
    const requesterID = req.user?.id;
    if (!requesterID) {
        res.status(401).json({
            error: true,
            message: 'Unauthorized',
            status: 401
        });
        return false;
    }

    const allowed = await hasTriggerPermission(requesterID, channelID, requiredPermissions);
    if (!allowed) {
        res.status(403).json({
            error: true,
            message: 'You do not have permission to access triggers for this channel',
            status: 403
        });
        return false;
    }

    return true;
}

async function getMediaAssetMap(assetIds: Array<string>): Promise<Map<string, IMediaAsset>> {
    const uniqueAssetIds = Array.from(new Set(assetIds.filter(Boolean)));
    if (uniqueAssetIds.length === 0) {
        return new Map();
    }

    const assets = await MediaAssetSchema.find({
        _id: { $in: uniqueAssetIds },
        deletedAt: null
    }).lean();

    return new Map(assets.map((asset) => [String(asset._id), asset]));
}

async function getAppUserIdByTwitchAccountID(twitchAccountID: string): Promise<string | null> {
    const user = await UsersSchema.findOne({
        'accounts.id': twitchAccountID,
        'accounts.type': 'twitch'
    }).select('_id').lean();

    return user?._id ? String(user._id) : null;
}

function legacyTriggerFileResponse(res: Response): Response {
    return res.status(410).json({
        error: true,
        message: 'Legacy trigger file endpoints are disabled. Use the media library endpoints instead.',
        status: 410
    });
}

function buildTriggerSendCommand(triggerName: string, queueFlag?: boolean): string {
    const normalizedName = triggerName.trim();
    return `$(trigger.send ${normalizedName}${queueFlag ? ' true' : ''})`;
}

function isValidTriggerName(name: string): boolean {
    return TRIGGER_NAME_REGEX.test(name);
}

function escapeRegExp(value: string): string {
    return value.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
}

function updateLinkedRewardMessage(message: string, oldName: string, newName: string): string {
    if (!message?.trim() || !oldName.trim() || !newName.trim() || oldName === newName) {
        return message;
    }

    const pattern = new RegExp(`\\$\\(\\s*trigger\\.send\\s+${escapeRegExp(oldName.trim())}(?:\\s+(true|false))?\\s*\\)`, 'g');
    return message.replace(pattern, (_match, queueFlag) => buildTriggerSendCommand(newName.trim(), queueFlag === 'true'));
}

function normalizeTriggerRewardInput(rawReward: unknown, legacyBody: Record<string, any>, triggerName: string): TriggerRewardInput | null {
    const reward = rawReward && typeof rawReward === 'object' ? { ...(rawReward as Record<string, any>) } : null;

    if (reward) {
        return {
            create: reward.create !== false,
            title: typeof reward.title === 'string' && reward.title.trim() ? reward.title.trim() : triggerName,
            prompt: typeof reward.prompt === 'string' ? reward.prompt : '',
            cost: Number.isFinite(Number(reward.cost)) ? Number(reward.cost) : 0,
            message: typeof reward.message === 'string' && reward.message.trim() ? reward.message.trim() : buildTriggerSendCommand(triggerName),
            cooldown: Number.isFinite(Number(reward.cooldown)) ? Number(reward.cooldown) : 0,
            userInput: Boolean(reward.userInput),
            skipQueue: Boolean(reward.skipQueue),
            isEnabled: typeof reward.isEnabled === 'boolean' ? reward.isEnabled : true,
            costChange: Number.isFinite(Number(reward.costChange)) ? Number(reward.costChange) : 0,
            returnToOriginalCost: Boolean(reward.returnToOriginalCost),
            duration: Number.isFinite(Number(reward.duration)) ? Number(reward.duration) : 0,
            backgroundColor: typeof reward.backgroundColor === 'string' ? reward.backgroundColor : undefined,
            type: typeof reward.type === 'string' && reward.type.trim() ? reward.type.trim() : 'custom',
            createdFrom: typeof reward.createdFrom === 'string' && reward.createdFrom.trim() ? reward.createdFrom.trim() : 'domdimabot',
            createdFor: typeof reward.createdFor === 'string' && reward.createdFor.trim() ? reward.createdFor.trim() : 'twitch'
        };
    }

    if (legacyBody.createRedemption === true || legacyBody.createRedemption === undefined) {
        const hasLegacyRewardFields = legacyBody.cost !== undefined || legacyBody.prompt !== undefined || legacyBody.cooldown !== undefined;
        if (hasLegacyRewardFields) {
            return {
                create: true,
                title: triggerName,
                prompt: typeof legacyBody.prompt === 'string' ? legacyBody.prompt : '',
                cost: Number.isFinite(Number(legacyBody.cost)) ? Number(legacyBody.cost) : 0,
                message: buildTriggerSendCommand(triggerName),
                cooldown: Number.isFinite(Number(legacyBody.cooldown)) ? Number(legacyBody.cooldown) : 0,
                userInput: Boolean(legacyBody.userInput),
                skipQueue: Boolean(legacyBody.skipQueue),
                isEnabled: typeof legacyBody.isEnabled === 'boolean' ? legacyBody.isEnabled : true,
                costChange: Number.isFinite(Number(legacyBody.costChange)) ? Number(legacyBody.costChange) : 0,
                returnToOriginalCost: Boolean(legacyBody.returnToOriginalCost),
                duration: Number.isFinite(Number(legacyBody.duration)) ? Number(legacyBody.duration) : 0,
                backgroundColor: typeof legacyBody.backgroundColor === 'string' ? legacyBody.backgroundColor : undefined,
                type: 'custom',
                createdFrom: 'domdimabot',
                createdFor: 'twitch'
            };
        }
    }

    return null;
}

function buildRewardPayloadForPersistence(reward: TriggerRewardInput): Record<string, any> {
    return {
        title: reward.title,
        prompt: reward.prompt || '',
        cost: reward.cost || 0,
        message: reward.message || '',
        cooldown: reward.cooldown || 0,
        userInput: reward.userInput || false,
        skipQueue: reward.skipQueue || false,
        isEnabled: reward.isEnabled !== false,
        costChange: reward.costChange || 0,
        returnToOriginalCost: reward.returnToOriginalCost || false,
        duration: reward.duration || 0,
        backgroundColor: reward.backgroundColor,
        type: reward.type || 'custom',
        createdFrom: reward.createdFrom || 'domdimabot',
        createdFor: reward.createdFor || 'twitch'
    };
}

const TRIGGER_ID_REGEX = /^[a-f0-9]{24}$/;

/**
 * Object/sound counts for looks loaded without their layout (the list route leaves layouts out).
 */
async function lookCounts(triggers: Array<Record<string, any>>): Promise<Map<string, { objectCount: number; soundCount: number }>> {
    const ids = triggers.filter((trigger) => trigger.look && !trigger.look.layout).map((trigger) => trigger._id);
    if (ids.length === 0) {
        return new Map();
    }

    const size = (path: string) => ({ $cond: [{ $isArray: path }, { $size: path }, 0] });
    const rows = await TriggerSchema.aggregate([
        { $match: { _id: { $in: ids } } },
        { $project: { objectCount: size('$look.layout.widgets'), soundCount: size('$look.layout.sounds') } }
    ]);
    return new Map(rows.map((row) => [String(row._id), { objectCount: row.objectCount, soundCount: row.soundCount }]));
}

/** Trigger responses carry a look only as a summary, never its layout. */
async function withLookSummaries(triggerObjects: Array<Record<string, any>>): Promise<Array<Record<string, any>>> {
    const counts = await lookCounts(triggerObjects);
    return triggerObjects.map((triggerObject) => {
        const { look, ...rest } = triggerObject;
        return look ? { ...rest, look: lookSummary(look, counts.get(String(triggerObject._id))) } : rest;
    });
}

function lookErrorResponse(res: Response, err: unknown): Response | null {
    if (!(err instanceof OverlayError)) {
        return null;
    }

    return res.status(err.status).json({
        error: true,
        message: err.message,
        status: err.status,
        code: err instanceof LookError ? err.code : 'invalid_look'
    });
}

async function enrichTriggers(triggers: ITrigger[]): Promise<Array<ITrigger & { reward?: any | null }>> {
    const triggerObjects = await withLookSummaries(triggers.map((trigger) => {
        const triggerDocument = trigger as any;
        return typeof triggerDocument.toObject === 'function' ? triggerDocument.toObject() : triggerDocument;
    }));
    const rewardIds = Array.from(new Set(triggers.map((trigger) => trigger.rewardID).filter((rewardID) => typeof rewardID === 'string' && rewardID.trim() !== '')));
    if (rewardIds.length === 0) {
        return triggerObjects.map((triggerObject) => ({ ...triggerObject, reward: null }) as any);
    }

    const rewards = await RedemptionRewardSchema.find({
        rewardID: { $in: rewardIds }
    }).lean();
    const rewardMap = new Map(rewards.map((reward) => [reward.rewardID, reward]));

    return triggerObjects.map((triggerObject) => ({
        ...triggerObject,
        reward: triggerObject.rewardID ? rewardMap.get(triggerObject.rewardID) || null : null
    }) as any);
}

router.get('/assets/public', authMiddleware as any, async (req: TriggerRequest, res: Response) => {
    try {
        if (!req.user?.id) {
            return res.status(401).json({
                error: true,
                message: 'Unauthorized',
                status: 401
            });
        }

        const { id, q, mediaType, limit, skip } = req.query;
        const query: Record<string, unknown> = {
            scope: 'public',
            // Older private-to-public promotions remained not_listed. Public
            // visibility promises catalog access, while moderation states do not.
            marketplaceStatus: { $in: ['published', 'not_listed'] },
            deletedAt: null
        };

        if (id) {
            query._id = id;
        }

        if (typeof mediaType === 'string' && ['video', 'audio', 'image', 'gif'].includes(mediaType)) {
            query.mediaType = mediaType;
        }

        if (typeof q === 'string' && q.trim().length > 0) {
            const searchPattern = buildMediaAssetSearchPattern(q);
            query.$or = [
                { displayName: { $regex: searchPattern, $options: 'i' } },
                { ownerChannelName: { $regex: searchPattern, $options: 'i' } }
            ];
        }

        const safeLimit = Math.min(Math.max(Number.parseInt(String(limit || '24'), 10) || 24, 1), 100);
        const safeSkip = Math.max(Number.parseInt(String(skip || '0'), 10) || 0, 0);

        const [assets, total] = await Promise.all([
            MediaAssetSchema.find(query)
                .select(PUBLIC_ASSET_FIELDS)
                .sort({ createdAt: -1, _id: -1 })
                .skip(safeSkip)
                .limit(safeLimit)
                .lean(),
            MediaAssetSchema.countDocuments(query)
        ]);

        return res.status(200).json({
            error: false,
            message: 'Public assets fetched successfully',
            status: 200,
            data: assets.map((asset) => mapPublicAssetResponse(asset)),
            total
        });
    } catch (err) {
        await error({
            error: err instanceof Error ? err.message : String(err),
            stack: err instanceof Error ? err.stack : undefined,
            query: req.query,
            timestamp: new Date().toISOString()
        }, { destination: 'both' });

        return res.status(500).json({
            error: true,
            message: 'Internal server error',
            status: 500
        });
    }
});

router.get('/library/:channelID', authMiddleware as any, async (req: TriggerRequest, res: Response) => {
    try {
        const { channelID } = req.params;
        const channelIdStr = Array.isArray(channelID) ? channelID[0] : channelID;

        if (!await ensureTriggerPermission(req, res, channelIdStr, ['triggers:view'])) {
            return;
        }

        const streamer = await TwitchStreamers.getTwitchAccountById(channelIdStr);
        if (!streamer) {
            return res.status(404).json({
                error: true,
                message: 'Streamer not found',
                status: 404
            });
        }

        const { id, assetID, scope, mediaType } = req.query;
        const query: Record<string, unknown> = {
            channelID: channelIdStr,
            isActive: true,
            deletedAt: null
        };

        if (id) {
            query._id = id;
        }

        if (assetID) {
            query.assetID = assetID;
        }

        if (typeof scope === 'string' && (scope === 'public' || scope === 'private')) {
            query.assetScope = scope;
        }

        if (typeof mediaType === 'string' && ['video', 'audio', 'image', 'gif'].includes(mediaType)) {
            query.mediaType = mediaType;
        }

        const libraryItems = await UserMediaLibraryItemSchema.find(query)
            .sort({ createdAt: -1 })
            .lean();
        const assetMap = await getMediaAssetMap(libraryItems.map((item) => String(item.assetID)));
        const planTier = normalizePlanTier(streamer.plan_tier);
        const quotaBytesUsed = await getChannelQuotaUsageBytes(channelIdStr);

        return res.status(200).json({
            error: false,
            message: 'Media library fetched successfully',
            status: 200,
            data: libraryItems.map((item) => mapLibraryItemResponse(item, assetMap.get(String(item.assetID)) || null)),
            total: libraryItems.length,
            meta: {
                planTier,
                quotaBytesUsed,
                quotaBytesLimit: getPlanStorageQuotaBytes(planTier)
            }
        });
    } catch (err) {
        await error({
            error: err instanceof Error ? err.message : String(err),
            stack: err instanceof Error ? err.stack : undefined,
            channelID: req.params.channelID,
            query: req.query,
            timestamp: new Date().toISOString()
        }, { destination: 'both' });

        return res.status(500).json({
            error: true,
            message: 'Internal server error',
            status: 500
        });
    }
});

router.post('/library/:channelID/upload', authMiddleware as any, async (req: MulterRequest, res: Response) => {
    const { channelID } = req.params;
    const channelIdStr = Array.isArray(channelID) ? channelID[0] : channelID;

    if (!await ensureTriggerPermission(req, res, channelIdStr, ['triggers:upload'])) {
        return;
    }

    const streamer = await TwitchStreamers.getTwitchAccountById(channelIdStr);
    if (!streamer) {
        return res.status(404).json({
            error: true,
            message: 'Streamer not found',
            status: 404
        });
    }

    const ownerUserID = await getAppUserIdByTwitchAccountID(channelIdStr);
    const actorUserID = req.user?.id ? await getAppUserIdByTwitchAccountID(req.user.id) : null;
    if (!ownerUserID) {
        return res.status(404).json({
            error: true,
            message: 'Owner user not found',
            status: 404
        });
    }

    const planTier = normalizePlanTier(streamer.plan_tier);
    const upload = multer({
        storage: multer.diskStorage({
            destination: (_request, _file, callback) => callback(null, uploadTempDir),
            filename: (_request, file, callback) => {
                const extension = path.extname(file.originalname || '').toLowerCase();
                callback(null, `${Date.now()}-${Math.random().toString(36).slice(2, 8)}${extension}`);
            }
        }),
        fileFilter: (_request, file, callback) => {
            callback(null, resolveUploadMimeType(file) !== null);
        },
        limits: {
            fileSize: getPlanUploadLimitBytes(planTier)
        }
    }).single('trigger');

    upload(req as any, res as any, async (uploadError: unknown) => {
        const tempFilePath = req.file?.path;
        // The upload probe reads the temp file: it is cancelled (if still queued) or awaited before the file is removed.
        const probeCancel = new AbortController();
        let inspection: Promise<UploadInspection> | null = null;

        try {
            if (uploadError) {
                await error({
                    error: 'Bad Request',
                    message: 'Error uploading file',
                    status: 400,
                    channelID: channelIdStr,
                    multerError: uploadError instanceof Error ? uploadError.message : String(uploadError)
                }, { channelId: channelIdStr, destination: 'both' });

                return res.status(400).json({
                    error: true,
                    message: 'Error uploading file',
                    status: 400
                });
            }

            if (!req.file) {
                return res.status(400).json({
                    error: true,
                    message: 'No file uploaded or file type not allowed',
                    status: 400
                });
            }

            const displayName = typeof req.body.name === 'string'
                ? req.body.name.trim()
                : typeof req.body.triggerName === 'string'
                    ? req.body.triggerName.trim()
                    : '';

            if (!displayName || !isValidMediaDisplayName(displayName)) {
                return res.status(400).json({
                    error: true,
                    message: 'Filename can only contain letters, numbers, and underscores',
                    status: 400
                });
            }

            const mimeType = resolveUploadMimeType(req.file);
            const mediaType = mimeType ? inferMediaTypeFromMimeType(mimeType) : null;
            if (!mimeType || !mediaType) {
                return res.status(400).json({
                    error: true,
                    message: 'Unsupported media type',
                    status: 400
                });
            }

            // A generic MIME is only a claim by extension: the probe must recognize the file before anything is stored.
            if (genericUploadMimeTypes.includes(req.file.mimetype ?? '')) {
                const identified = await inspectUpload(req.file, { mimeType, mediaType }, probeCancel.signal);
                if (!identified.probed || !probeMatchesMediaType(identified.probed, mediaType)) {
                    return res.status(400).json({
                        error: true,
                        message: 'Unsupported media type',
                        status: 400
                    });
                }
                inspection = Promise.resolve(identified);
            }

            const scope = getDefaultMediaScope(planTier, req.body.scope);
            const quotaBytesCharged = getMediaQuotaChargeBytes(scope, req.file.size);
            const quotaBytesUsed = await getChannelQuotaUsageBytes(channelIdStr);
            const quotaBytesLimit = getPlanStorageQuotaBytes(planTier);
            if (quotaBytesUsed + quotaBytesCharged > quotaBytesLimit) {
                return res.status(400).json({
                    error: true,
                    message: 'Storage quota exceeded',
                    status: 400,
                    data: {
                        quotaBytesUsed,
                        quotaBytesLimit,
                        attemptedBytes: req.file.size
                    }
                });
            }

            const extension = getFileExtension(req.file.originalname || req.file.filename, mimeType);
            const storedFileName = buildStoredMediaFileName(displayName, extension);
            const s3Key = buildMediaS3Key(scope, mediaType, channelIdStr, storedFileName);
            // The probe reads the temp file while it uploads; it never rejects and never fails the upload.
            inspection ??= inspectUpload(req.file, { mimeType, mediaType }, probeCancel.signal);
            const storageUrl = await uploadTriggerFileToS3(channelIdStr, fs.createReadStream(req.file.path), mimeType, s3Key);
            const { probe, optimize } = await inspection;
            // Audio, refused and too-large inputs never get a generated thumbnail (MEDIA_OPTIMIZE.md → Untrusted input safety).
            const thumbnailSkip = thumbnailSkipReason({ mediaType, optimize });

            const asset = await MediaAssetSchema.create({
                legacyTriggerFileID: null,
                ownerUserID,
                ownerChannelID: channelIdStr,
                ownerChannelName: streamer.name,
                uploadedByUserID: actorUserID || ownerUserID,
                originalName: req.file.originalname || storedFileName,
                displayName,
                fileName: storedFileName,
                extension,
                mimeType,
                mediaType,
                bytes: req.file.size,
                bucket: process.env.S3_BUCKET || '',
                s3Key,
                storageUrl,
                proxyPath: null,
                scope,
                marketplaceStatus: getInitialMarketplaceStatus(scope),
                checksumSha256: null,
                thumbnailAssetID: null,
                thumbnailStatus: thumbnailSkip ? 'skipped' : 'pending',
                thumbnailAttempts: 0,
                thumbnailLastError: null,
                libraryCount: 1,
                triggerReferenceCount: 0,
                ...(probe ? { probe } : {}),
                optimize,
                deletedAt: null
            });

            // Background: extract a 480px thumbnail for the DimaFX extension.
            if (!thumbnailSkip) {
                scheduleThumbnailGeneration(asset._id);
            }

            const libraryItem = await UserMediaLibraryItemSchema.create({
                channelID: channelIdStr,
                channelName: streamer.name,
                addedByUserID: actorUserID || ownerUserID,
                assetID: asset._id,
                relationType: 'owner_upload',
                localAlias: null,
                quotaBytesCharged,
                assetScope: scope,
                mediaType,
                isActive: true,
                deletedAt: null
            });

            const updatedQuotaBytesUsed = quotaBytesUsed + quotaBytesCharged;

            return res.status(201).json({
                error: false,
                message: 'Media uploaded successfully',
                status: 201,
                data: mapLibraryItemResponse(libraryItem.toObject(), asset.toObject()),
                meta: {
                    planTier,
                    quotaBytesUsed: updatedQuotaBytesUsed,
                    quotaBytesLimit
                }
            });
        } catch (err) {
            await error({
                error: err instanceof Error ? err.message : String(err),
                stack: err instanceof Error ? err.stack : undefined,
                channelID: channelIdStr,
                body: req.body,
                timestamp: new Date().toISOString()
            }, { channelId: channelIdStr, destination: 'both' });

            return res.status(500).json({
                error: true,
                message: 'Internal server error',
                status: 500
            });
        } finally {
            if (inspection) {
                probeCancel.abort();
                await inspection;
            }
            if (tempFilePath) {
                await fsPromises.unlink(tempFilePath).catch(() => undefined);
            }
        }
    });
});

router.post('/library/:channelID/add-public/:assetID', authMiddleware as any, async (req: TriggerRequest, res: Response) => {
    try {
        const { channelID, assetID } = req.params;
        const channelIdStr = Array.isArray(channelID) ? channelID[0] : channelID;
        const assetIdStr = Array.isArray(assetID) ? assetID[0] : assetID;

        if (!await ensureTriggerPermission(req, res, channelIdStr, ['triggers:attach'])) {
            return;
        }

        const streamer = await TwitchStreamers.getTwitchAccountById(channelIdStr);
        if (!streamer) {
            return res.status(404).json({
                error: true,
                message: 'Streamer not found',
                status: 404
            });
        }

        const ownerUserID = await getAppUserIdByTwitchAccountID(channelIdStr);
        const actorUserID = req.user?.id ? await getAppUserIdByTwitchAccountID(req.user.id) : null;
        if (!ownerUserID) {
            return res.status(404).json({
                error: true,
                message: 'Owner user not found',
                status: 404
            });
        }

        const asset = await MediaAssetSchema.findOne({
            _id: assetIdStr,
            scope: 'public',
            marketplaceStatus: { $in: ['published', 'not_listed'] },
            deletedAt: null
        });
        if (!asset) {
            return res.status(404).json({
                error: true,
                message: 'Public asset not found',
                status: 404
            });
        }

        const existingLibraryItem = await UserMediaLibraryItemSchema.findOne({
            channelID: channelIdStr,
            assetID: asset._id,
            isActive: true,
            deletedAt: null
        });

        if (existingLibraryItem) {
            return res.status(200).json({
                error: false,
                message: 'Asset already exists in library',
                status: 200,
                data: mapLibraryItemResponse(existingLibraryItem.toObject(), asset.toObject())
            });
        }

        const planTier = normalizePlanTier(streamer.plan_tier);
        const quotaBytesUsed = await getChannelQuotaUsageBytes(channelIdStr);
        const quotaBytesLimit = getPlanStorageQuotaBytes(planTier);

        const libraryItem = await UserMediaLibraryItemSchema.create({
            channelID: channelIdStr,
            channelName: streamer.name,
            addedByUserID: actorUserID || ownerUserID,
            assetID: asset._id,
            relationType: 'public_library_add',
            localAlias: null,
            quotaBytesCharged: 0,
            assetScope: 'public',
            mediaType: asset.mediaType,
            isActive: true,
            deletedAt: null
        });

        await MediaAssetSchema.updateOne({ _id: asset._id, deletedAt: null }, { $inc: { libraryCount: 1 } });

        return res.status(201).json({
            error: false,
            message: 'Public asset added to library',
            status: 201,
            data: mapLibraryItemResponse(libraryItem.toObject(), asset.toObject()),
            meta: {
                planTier,
                quotaBytesUsed,
                quotaBytesLimit
            }
        });
    } catch (err) {
        await error({
            error: err instanceof Error ? err.message : String(err),
            stack: err instanceof Error ? err.stack : undefined,
            channelID: req.params.channelID,
            assetID: req.params.assetID,
            timestamp: new Date().toISOString()
        }, { destination: 'both' });

        return res.status(500).json({
            error: true,
            message: 'Internal server error',
            status: 500
        });
    }
});

router.patch('/library/:channelID/:libraryItemID', authMiddleware as any, async (req: TriggerRequest, res: Response) => {
    try {
        const { channelID, libraryItemID } = req.params;
        const channelIdStr = Array.isArray(channelID) ? channelID[0] : channelID;
        const libraryItemIdStr = Array.isArray(libraryItemID) ? libraryItemID[0] : libraryItemID;

        if (!await ensureTriggerPermission(req, res, channelIdStr, ['triggers:edit'])) {
            return;
        }

        const libraryItem = await UserMediaLibraryItemSchema.findOne({
            _id: libraryItemIdStr,
            channelID: channelIdStr,
            isActive: true,
            deletedAt: null
        });
        if (!libraryItem) {
            return res.status(404).json({
                error: true,
                message: 'Library item not found',
                status: 404
            });
        }

        const nextAlias = typeof req.body.localAlias === 'string' ? req.body.localAlias.trim() : '';
        if (nextAlias && !isValidMediaDisplayName(nextAlias)) {
            return res.status(400).json({
                error: true,
                message: 'Alias can only contain letters, numbers, and underscores',
                status: 400
            });
        }

        libraryItem.localAlias = nextAlias || null;
        await libraryItem.save();

        const asset = await MediaAssetSchema.findOne({ _id: libraryItem.assetID, deletedAt: null }).lean();

        return res.status(200).json({
            error: false,
            message: 'Library item updated successfully',
            status: 200,
            data: mapLibraryItemResponse(libraryItem.toObject(), asset)
        });
    } catch (err) {
        await error({
            error: err instanceof Error ? err.message : String(err),
            stack: err instanceof Error ? err.stack : undefined,
            channelID: req.params.channelID,
            libraryItemID: req.params.libraryItemID,
            body: req.body,
            timestamp: new Date().toISOString()
        }, { destination: 'both' });

        return res.status(500).json({
            error: true,
            message: 'Internal server error',
            status: 500
        });
    }
});

router.patch('/library/:channelID/:libraryItemID/scope', authMiddleware as any, async (req: TriggerRequest, res: Response) => {
    try {
        const { channelID, libraryItemID } = req.params;
        const channelIdStr = Array.isArray(channelID) ? channelID[0] : channelID;
        const libraryItemIdStr = Array.isArray(libraryItemID) ? libraryItemID[0] : libraryItemID;

        if (!await ensureTriggerPermission(req, res, channelIdStr, ['triggers:edit'])) {
            return;
        }

        const requestedScope = typeof req.body?.scope === 'string' ? req.body.scope : '';
        if (requestedScope !== 'public') {
            return res.status(400).json({
                error: true,
                message: 'Scope change is one-way: assets can only be promoted from private to public.',
                status: 400
            });
        }

        // Under the media lock: a library delete of this channel can't run between the item check and the promotion,
        // and sees the new scope afterwards.
        return await withTriggerMediaLock(channelIdStr, async () => {
            const libraryItem = await UserMediaLibraryItemSchema.findOne({
                _id: libraryItemIdStr,
                channelID: channelIdStr,
                isActive: true,
                deletedAt: null
            });
            if (!libraryItem) {
                return res.status(404).json({
                    error: true,
                    message: 'Library item not found',
                    status: 404
                });
            }

            if (libraryItem.assetScope !== 'private') {
                return res.status(400).json({
                    error: true,
                    message: 'Only private assets can be promoted to public.',
                    status: 400
                });
            }

            // Promote asset to public; user no longer owns it exclusively. Atomic, so a concurrent delete either wins
            // (the promotion finds nothing) or loses (the private-only tombstone filter no longer matches).
            const asset = await MediaAssetSchema.findOneAndUpdate(
                { _id: libraryItem.assetID, scope: 'private', deletedAt: null },
                { $set: { scope: 'public', marketplaceStatus: 'published' } },
                { new: true }
            );
            if (!asset) {
                const current = await MediaAssetSchema.exists({ _id: libraryItem.assetID, deletedAt: null });
                return current
                    ? res.status(400).json({
                        error: true,
                        message: 'Only private assets can be promoted to public.',
                        status: 400
                    })
                    : res.status(404).json({
                        error: true,
                        message: 'Associated media asset not found',
                        status: 404
                    });
            }

            // Update library item to reflect new scope and release quota charge.
            libraryItem.assetScope = 'public';
            libraryItem.quotaBytesCharged = 0;
            await libraryItem.save();

            // Recalculate channel quota to reflect the release.
            const planTier = normalizePlanTier(req.body?.planTier);
            const quotaBytesUsed = await getChannelQuotaUsageBytes(channelIdStr);
            const quotaBytesLimit = getPlanStorageQuotaBytes(planTier);

            return res.status(200).json({
                error: false,
                message: 'Asset promoted to public. Quota released. This change is irreversible.',
                status: 200,
                data: {
                    item: mapLibraryItemResponse(libraryItem.toObject(), asset.toObject()),
                    meta: {
                        planTier,
                        quotaBytesUsed,
                        quotaBytesLimit
                    }
                }
            });
        });
    } catch (err) {
        await error({
            error: err instanceof Error ? err.message : String(err),
            stack: err instanceof Error ? err.stack : undefined,
            channelID: req.params.channelID,
            libraryItemID: req.params.libraryItemID,
            body: req.body,
            timestamp: new Date().toISOString()
        }, { destination: 'both' });

        return res.status(500).json({
            error: true,
            message: 'Internal server error',
            status: 500
        });
    }
});

router.delete('/library/:channelID/:libraryItemID', authMiddleware as any, async (req: TriggerRequest, res: Response) => {
    try {
        const { channelID, libraryItemID } = req.params;
        const channelIdStr = Array.isArray(channelID) ? channelID[0] : channelID;
        const libraryItemIdStr = Array.isArray(libraryItemID) ? libraryItemID[0] : libraryItemID;

        if (!await ensureTriggerPermission(req, res, channelIdStr, ['triggers:delete'])) {
            return;
        }

        // Same lock as look saves: a save cannot validate this item while the delete runs.
        return await withTriggerMediaLock(channelIdStr, async () => {
            const libraryItem = await UserMediaLibraryItemSchema.findOne({
                _id: libraryItemIdStr,
                channelID: channelIdStr,
                isActive: true,
                deletedAt: null
            });
            if (!libraryItem) {
                return res.status(404).json({
                    error: true,
                    message: 'Library item not found',
                    status: 404
                });
            }

            const asset = await MediaAssetSchema.findOne({
                _id: libraryItem.assetID,
                deletedAt: null
            });

            const isInUse = await TriggerSchema.exists({
                channelID: channelIdStr,
                $or: [
                    { libraryItemID: libraryItem._id },
                    { assetID: libraryItem.assetID },
                    { 'look.mediaIds': String(libraryItem._id) }
                ]
            });

            if (isInUse) {
                return res.status(400).json({
                    error: true,
                    message: 'Media is in use by one or more triggers',
                    status: 400
                });
            }

            // A DimaFX item (enabled or not, until it is deleted) would lose its media; it has to go first.
            const isInUseByDimafx = await ChannelExtensionItemSchema.exists({
                channelID: channelIdStr,
                assetID: libraryItem.assetID,
                deletedAt: null
            });

            if (isInUseByDimafx) {
                return res.status(400).json({
                    error: true,
                    message: 'Media is in use by one or more DimaFX items',
                    status: 400
                });
            }

            // The asset's tombstone (with its storage keys) is written before the library item is hidden: if the API
            // stops in between, the item is still listed, and a retried delete finds the asset already tombstoned
            // (asset = null above) and only finishes the library removal.
            let tombstoned = false;
            if (asset && asset.scope === 'private') {
                const otherReferences = await UserMediaLibraryItemSchema.countDocuments({
                    assetID: asset._id,
                    _id: { $ne: libraryItem._id },
                    isActive: true,
                    deletedAt: null
                });
                // Atomic tombstone: deletion.keys lists every copy and pending key as the row is when the delete applies.
                // Null = already tombstoned or promoted meanwhile.
                if (otherReferences === 0) {
                    tombstoned = Boolean(await tombstoneMediaAsset({ _id: asset._id, scope: 'private' }));
                }
            }

            libraryItem.isActive = false;
            libraryItem.deletedAt = new Date();
            await libraryItem.save();

            if (asset && !tombstoned) {
                // Counted after the hide, so a concurrent delete of another reference (another channel, other lock) is
                // seen; the one that finds no reference left tombstones the private asset.
                const libraryCount = await UserMediaLibraryItemSchema.countDocuments({ assetID: asset._id, isActive: true, deletedAt: null });
                if (libraryCount === 0 && asset.scope === 'private') {
                    tombstoned = Boolean(await tombstoneMediaAsset({ _id: asset._id, scope: 'private' }));
                }
                if (!tombstoned) {
                    await MediaAssetSchema.updateOne({ _id: asset._id, deletedAt: null }, { $set: { libraryCount } });
                }
            }

            return res.status(200).json({
                error: false,
                message: 'Library item removed successfully',
                status: 200,
                data: mapLibraryItemResponse(libraryItem.toObject(), asset ? asset.toObject() : null)
            });
        });
    } catch (err) {
        await error({
            error: err instanceof Error ? err.message : String(err),
            stack: err instanceof Error ? err.stack : undefined,
            channelID: req.params.channelID,
            libraryItemID: req.params.libraryItemID,
            timestamp: new Date().toISOString()
        }, { destination: 'both' });

        return res.status(500).json({
            error: true,
            message: 'Internal server error',
            status: 500
        });
    }
});

router.get('/:channelID', authMiddleware as any, async (req: TriggerRequest, res: Response) => {
    try {
        const { channelID } = req.params;
        const channelIdStr = Array.isArray(channelID) ? channelID[0] : channelID;
        const { id, name } = req.query;

        if (!await ensureTriggerPermission(req, res, channelIdStr, ['triggers:view'])) {
            return;
        }

        let query: any = { channelID: channelIdStr };
        if (id) {
            query._id = id;
        } else if (name) {
            query.name = name;
        }

        const triggers = await TriggerSchema.find(query).select('-look.layout');
        const enrichedTriggers = await enrichTriggers(triggers);

        return res.status(200).json({
            data: enrichedTriggers,
            total: enrichedTriggers.length
        });
    } catch (err) {
        await error({
            error: err instanceof Error ? err.message : String(err),
            stack: err instanceof Error ? err.stack : undefined,
            channelID: req.params.channelID,
            query: req.query,
            timestamp: new Date().toISOString()
        }, { destination: 'both' });

        res.status(500).json({
            error: true,
            message: 'Internal server error',
            status: 500
        });
    }
});

router.post('/:channelID', authMiddleware as any, async (req: TriggerRequest, res: Response) => {
    try {
        const { channelID } = req.params;
        const channelIdStr = Array.isArray(channelID) ? channelID[0] : channelID;
        const { name, volume, libraryItemID, reward } = req.body;
        const body = { ...req.body };

        if (!await ensureTriggerPermission(req, res, channelIdStr, ['triggers:attach'])) {
            return;
        }

        const streamer = await TwitchStreamers.getTwitchAccountById(channelIdStr);
        if (!streamer) {
            return res.status(404).json({
                error: 'Not Found',
                message: 'Streamer not found',
                status: 404
            });
        }

        let libraryItem: IUserMediaLibraryItem | null = null;
        let asset: IMediaAsset | null = null;
        if (typeof libraryItemID !== 'string' || libraryItemID.trim().length === 0) {
            return res.status(400).json({
                error: 'Bad Request',
                message: 'libraryItemID is required for triggers',
                status: 400
            });
        }

        libraryItem = await UserMediaLibraryItemSchema.findOne({
            _id: libraryItemID,
            channelID: channelIdStr,
            isActive: true,
            deletedAt: null
        });

        if (!libraryItem) {
            return res.status(400).json({
                error: 'Bad Request',
                message: 'Library item not found',
                status: 400
            });
        }

        asset = await MediaAssetSchema.findOne({
            _id: libraryItem.assetID,
            deletedAt: null
        });

        if (!asset) {
            return res.status(400).json({
                error: 'Bad Request',
                message: 'Media asset not found',
                status: 400
            });
        }

        const triggerName = typeof name === 'string' ? name.trim() : '';
        if (!triggerName) {
            return res.status(400).json({
                error: true,
                message: 'Trigger name is required',
                status: 400
            });
        }

        if (!isValidTriggerName(triggerName)) {
            return res.status(400).json({
                error: true,
                message: 'Trigger name can only contain letters, numbers, and underscores',
                status: 400
            });
        }

        const existingTrigger = await TriggerSchema.findOne({ channelID: channelIdStr, name: triggerName }).lean();
        if (existingTrigger) {
            return res.status(409).json({
                error: true,
                message: 'A trigger with that name already exists',
                status: 409
            });
        }

        const resolvedFileName = libraryItem.localAlias?.trim() || asset.displayName;
        const resolvedMediaType = asset.mimeType;
        const triggerVolume = Number.isFinite(Number(volume)) ? Number(volume) : 100;
        const rewardInput = normalizeTriggerRewardInput(reward, body, triggerName);
        const shouldCreateReward = Boolean(rewardInput?.create);

        let rewardData: any = null;

        if (shouldCreateReward && rewardInput) {
            const correlationId = `trigger-route-${Date.now()}-${Math.random().toString(36).slice(2, 8)}`;
            const result = await createRewardWithEventsub({
                channelID: channelIdStr,
                body: buildRewardPayloadForPersistence(rewardInput),
                correlationId
            });

            if (result.error || !result.data) {
                await error({
                    error: 'Bad Request',
                    message: 'Error creating trigger',
                    status: result.status,
                    response: result
                }, { channelId: channelIdStr, destination: 'both' });
                return res.status(result.status).json({
                    error: true,
                    message: result.message,
                    status: result.status
                });
            }

            rewardData = result.data;

            if (!rewardData.rewardID || !rewardData.eventsubID) {
                if (rewardData.rewardID) {
                    await cleanupRewardArtifacts(channelIdStr, rewardData.rewardID, rewardData.eventsubID, correlationId);
                }

                await error({
                    error: 'Internal Server Error',
                    message: 'Reward created with invalid state',
                    status: 500,
                    rewardData: {
                        rewardID: rewardData.rewardID,
                        eventsubID: rewardData.eventsubID
                    }
                }, { channelId: channelIdStr, destination: 'both' });

                return res.status(500).json({
                    error: true,
                    message: 'Failed to create trigger reward state',
                    status: 500
                });
            }
        }

        const newTrigger = new TriggerSchema({
            name: triggerName,
            channel: streamer.name,
            channelID: channelIdStr,
            rewardID: rewardData?.rewardID || '',
            file: resolvedFileName,
            type: 'trigger',
            mediaType: resolvedMediaType,
            isEnabled: typeof rewardData?.isEnabled === 'boolean' ? rewardData.isEnabled : true,
            cost: rewardInput?.cost || 0,
            cooldown: rewardInput?.cooldown || 0,
            prompt: rewardInput?.prompt || '',
            volume: triggerVolume,
            fileID: null,
            assetID: asset?._id || null,
            libraryItemID: libraryItem?._id || null
        });

        // Re-checked under the media lock right before the reference is written (the reward creation above is slow).
        const lockedItemID = libraryItem._id;
        const lockedAssetID = asset._id;
        let mediaGone: string | null;
        try {
            mediaGone = await withTriggerMediaLock(channelIdStr, async () => {
                const gone = await triggerMediaGone(channelIdStr, lockedItemID, lockedAssetID);
                if (!gone) await newTrigger.save();
                return gone;
            });
        } catch (saveError) {
            if (shouldCreateReward && rewardData?.rewardID) {
                await cleanupRewardArtifacts(channelIdStr, rewardData.rewardID, rewardData.eventsubID, `trigger-route-cleanup-${Date.now()}`);
            }

            await error({
                error: 'Internal Server Error',
                message: 'Error saving trigger',
                status: 500,
                saveError: saveError instanceof Error ? saveError.message : String(saveError)
            }, { channelId: channelIdStr, destination: 'both' });
            return res.status(500).json({
                error: 'Internal Server Error',
                message: 'Error saving trigger',
                status: 500
            });
        }

        if (mediaGone) {
            // Same undo as a failed save: the reward made for this trigger goes too.
            if (shouldCreateReward && rewardData?.rewardID) {
                await cleanupRewardArtifacts(channelIdStr, rewardData.rewardID, rewardData.eventsubID, `trigger-route-cleanup-${Date.now()}`);
            }
            return res.status(400).json({
                error: 'Bad Request',
                message: mediaGone,
                status: 400
            });
        }

        if (asset) {
            const triggerReferenceCount = await TriggerSchema.countDocuments({ assetID: asset._id });
            await MediaAssetSchema.updateOne({ _id: asset._id, deletedAt: null }, { $set: { triggerReferenceCount } });
        }

        // Growth: a trigger was saved (a later failure only affects the response).
        recordChannel(channelIdStr, { type: 'feature_configured', module: 'triggers', ownerAction: req.user?.id === channelIdStr });

        const createdTrigger = await TriggerSchema.findById(newTrigger._id);
        const enriched = createdTrigger ? await enrichTriggers([createdTrigger]) : [];

        return res.status(201).json({
            data: enriched[0] || newTrigger,
            status: 201
        });
    } catch (err) {
        await error({
            error: err instanceof Error ? err.message : String(err),
            stack: err instanceof Error ? err.stack : undefined,
            channelID: req.params.channelID,
            body: req.body,
            timestamp: new Date().toISOString()
        }, { destination: 'both' });

        res.status(500).json({
            error: true,
            message: 'Internal server error',
            status: 500
        });
    }
});

router.patch('/:channelID/:triggerID', authMiddleware as any, async (req: TriggerRequest, res: Response) => {
    try {
        const { channelID, triggerID } = req.params;
        const channelIdStr = Array.isArray(channelID) ? channelID[0] : channelID;
        const triggerIdStr = Array.isArray(triggerID) ? triggerID[0] : triggerID;
        const { name, libraryItemID, volume, isEnabled, reward } = req.body;
        const body = { ...req.body };

        if (!await ensureTriggerPermission(req, res, channelIdStr, ['triggers:edit'])) {
            return;
        }

        const trigger = await TriggerSchema.findOne({ channelID: channelIdStr, _id: triggerIdStr });
        if (!trigger) {
            return res.status(404).json({
                error: 'Not Found',
                message: 'Trigger not found',
                status: 404
            });
        }

        const nextName = typeof name === 'string' && name.trim().length > 0 ? name.trim() : trigger.name;

        if (!isValidTriggerName(nextName)) {
            return res.status(400).json({
                error: true,
                message: 'Trigger name can only contain letters, numbers, and underscores',
                status: 400
            });
        }

        if (nextName !== trigger.name) {
            const duplicate = await TriggerSchema.findOne({
                channelID: channelIdStr,
                name: nextName,
                _id: { $ne: trigger._id }
            }).lean();

            if (duplicate) {
                return res.status(409).json({
                    error: true,
                    message: 'A trigger with that name already exists',
                    status: 409
                });
            }
        }

        let nextLibraryItemID = trigger.libraryItemID;
        let nextAssetID = trigger.assetID;
        let nextFile = trigger.file;
        let nextMediaType = trigger.mediaType;
        let mediaChanged = false;

        if (typeof libraryItemID === 'string' && libraryItemID.trim().length > 0 && String(trigger.libraryItemID || '') !== libraryItemID) {
            const nextLibraryItem = await UserMediaLibraryItemSchema.findOne({
                _id: libraryItemID,
                channelID: channelIdStr,
                isActive: true,
                deletedAt: null
            });

            if (!nextLibraryItem) {
                return res.status(400).json({
                    error: true,
                    message: 'Library item not found',
                    status: 400
                });
            }

            const nextAsset = await MediaAssetSchema.findOne({
                _id: nextLibraryItem.assetID,
                deletedAt: null
            });

            if (!nextAsset) {
                return res.status(400).json({
                    error: true,
                    message: 'Media asset not found',
                    status: 400
                });
            }

            nextLibraryItemID = nextLibraryItem._id;
            nextAssetID = nextAsset._id;
            nextFile = nextLibraryItem.localAlias?.trim() || nextAsset.displayName;
            nextMediaType = nextAsset.mimeType;
            mediaChanged = true;
        }
        // A reward created by this request (removed again if the trigger isn't saved), or the old values of an existing
        // reward's applied edit (put back if the new media is gone at save time).
        let createdReward: { rewardID: string; eventsubID?: string } | null = null;
        let appliedRewardEdit: RewardEditRevert | null = null;

        // Cheap early check (no lock) before any Twitch call: media deleted since the lookup above → nothing touched.
        if (mediaChanged) {
            const gone = await triggerMediaGone(channelIdStr, nextLibraryItemID, nextAssetID);
            if (gone) {
                return res.status(400).json({
                    error: true,
                    message: gone,
                    status: 400
                });
            }
        }

        const rewardDoc = trigger.rewardID ? await RedemptionRewardSchema.findOne({ channelID: channelIdStr, rewardID: trigger.rewardID }) : null;
        const rewardInput = reward && typeof reward === 'object' ? reward as TriggerRewardInput : null;

        if (rewardInput?.create && !trigger.rewardID) {
            const createdRewardInput = normalizeTriggerRewardInput(rewardInput, body, nextName);
            if (createdRewardInput) {
                const createResult = await createRewardWithEventsub({
                    channelID: channelIdStr,
                    body: buildRewardPayloadForPersistence(createdRewardInput),
                    correlationId: `trigger-route-update-create-${Date.now()}-${Math.random().toString(36).slice(2, 8)}`
                });

                if (createResult.error || !createResult.data) {
                    return res.status(createResult.status).json({
                        error: true,
                        message: createResult.message,
                        status: createResult.status
                    });
                }

                trigger.rewardID = createResult.data.rewardID;
                createdReward = { rewardID: createResult.data.rewardID, eventsubID: createResult.data.eventsubID };
            }
        } else if (trigger.rewardID && rewardDoc) {
            const rewardPatchBody: Record<string, any> = {};
            if (rewardInput) {
                if (typeof rewardInput.title === 'string' && rewardInput.title.trim()) {
                    rewardPatchBody.title = rewardInput.title.trim();
                }
                if (typeof rewardInput.prompt === 'string') {
                    rewardPatchBody.prompt = rewardInput.prompt;
                }
                if (Number.isFinite(Number(rewardInput.cost))) {
                    rewardPatchBody.cost = Number(rewardInput.cost);
                }
                if (Number.isFinite(Number(rewardInput.cooldown))) {
                    rewardPatchBody.cooldown = Number(rewardInput.cooldown);
                }
                if (typeof rewardInput.userInput === 'boolean') {
                    rewardPatchBody.userInput = rewardInput.userInput;
                }
                if (typeof rewardInput.skipQueue === 'boolean') {
                    rewardPatchBody.skipQueue = rewardInput.skipQueue;
                }
                if (typeof rewardInput.isEnabled === 'boolean') {
                    rewardPatchBody.isEnabled = rewardInput.isEnabled;
                }
                if (Number.isFinite(Number(rewardInput.costChange))) {
                    rewardPatchBody.costChange = Number(rewardInput.costChange);
                }
                if (typeof rewardInput.returnToOriginalCost === 'boolean') {
                    rewardPatchBody.returnToOriginalCost = rewardInput.returnToOriginalCost;
                }
                if (Number.isFinite(Number(rewardInput.duration))) {
                    rewardPatchBody.duration = Number(rewardInput.duration);
                }
                if (typeof rewardInput.backgroundColor === 'string') {
                    rewardPatchBody.background_color = rewardInput.backgroundColor;
                    rewardPatchBody.backgroundColor = rewardInput.backgroundColor;
                }
                if (typeof rewardInput.message === 'string') {
                    rewardPatchBody.message = rewardInput.message;
                }
            }

            if (typeof isEnabled === 'boolean' && rewardPatchBody.isEnabled === undefined) {
                rewardPatchBody.isEnabled = isEnabled;
            }

            if (nextName !== trigger.name && rewardPatchBody.message === undefined) {
                rewardPatchBody.message = updateLinkedRewardMessage(rewardDoc.message || '', trigger.name, nextName);
            }

            if (Object.keys(rewardPatchBody).length > 0) {
                const storedReward = typeof (rewardDoc as any).toObject === 'function' ? (rewardDoc as any).toObject() : rewardDoc;
                const revert = rewardEditRevert(rewardPatchBody, storedReward as Record<string, unknown>);
                const result = await patchTwitchReward(channelIdStr, rewardPatchBody, trigger.rewardID);
                if (result.error) {
                    await error({
                        error: 'Bad Request',
                        message: 'Error updating trigger',
                        status: 400,
                        response: result
                    }, { channelId: channelIdStr, destination: 'both' });
                    return res.status(400).json({
                        error: true,
                        message: result.message || result.error || 'Error updating trigger reward',
                        status: 400
                    });
                }

                const rewardDbUpdate: Record<string, any> = {};
                if (rewardPatchBody.title !== undefined) rewardDbUpdate.title = rewardPatchBody.title;
                if (rewardPatchBody.prompt !== undefined) rewardDbUpdate.prompt = rewardPatchBody.prompt;
                if (rewardPatchBody.cost !== undefined) rewardDbUpdate.cost = rewardPatchBody.cost;
                if (rewardPatchBody.cooldown !== undefined) rewardDbUpdate.cooldown = rewardPatchBody.cooldown;
                if (rewardPatchBody.message !== undefined) rewardDbUpdate.message = rewardPatchBody.message;
                if (rewardPatchBody.costChange !== undefined) rewardDbUpdate.costChange = rewardPatchBody.costChange;
                if (rewardPatchBody.returnToOriginalCost !== undefined) rewardDbUpdate.returnToOriginalCost = rewardPatchBody.returnToOriginalCost;
                if (rewardPatchBody.duration !== undefined) rewardDbUpdate.duration = rewardPatchBody.duration;
                if (rewardPatchBody.isEnabled !== undefined) rewardDbUpdate.isEnabled = rewardPatchBody.isEnabled;
                if (rewardPatchBody.backgroundColor !== undefined) rewardDbUpdate.backgroundColor = rewardPatchBody.backgroundColor;

                // Applied on Twitch from here on: if the media turns out gone at the locked re-check, the revert puts it back.
                appliedRewardEdit = { ...revert, applied: rewardDbUpdate };
                if (Object.keys(rewardDbUpdate).length > 0) {
                    await RedemptionRewardSchema.findOneAndUpdate(
                        { channelID: channelIdStr, rewardID: trigger.rewardID },
                        rewardDbUpdate,
                        { new: true }
                    );
                }
            }
        }

        // Set once the trigger update ran: a later throw (e.g. while building the response) must not remove a reward the
        // saved trigger now uses.
        const progress = { triggerWritten: false };

        try {
            const updateDoc: Partial<ITrigger> = {};
            updateDoc.name = nextName;
            // Media fields are written only when this request changes the media (under the lock below): an unrelated
            // edit must never write back its earlier snapshot over a concurrent media change or delete.
            if (mediaChanged) {
                updateDoc.file = nextFile;
                updateDoc.mediaType = nextMediaType;
                updateDoc.assetID = nextAssetID || null;
                updateDoc.libraryItemID = nextLibraryItemID || null;
            }
            updateDoc.rewardID = trigger.rewardID || '';
            if (typeof volume === 'number') {
                updateDoc.volume = volume;
            }
            if (typeof isEnabled === 'boolean') {
                updateDoc.isEnabled = isEnabled;
            }

            const linkedReward = trigger.rewardID
                ? await RedemptionRewardSchema.findOne({ channelID: channelIdStr, rewardID: trigger.rewardID }).lean()
                : null;

            updateDoc.cost = linkedReward?.cost || 0;
            updateDoc.cooldown = linkedReward?.cooldown || 0;
            updateDoc.prompt = linkedReward?.prompt || '';

            // A media change is re-checked under the media lock right before it is written (the Twitch steps above are slow).
            const update = async () => {
                const result = await TriggerSchema.findByIdAndUpdate(triggerIdStr, updateDoc, { new: true });
                // Null = the trigger was deleted meanwhile (nothing written): handled below like a refused update.
                progress.triggerWritten = !!result;
                return result;
            };
            const written = mediaChanged
                ? await withTriggerMediaLock(channelIdStr, async () => {
                    const gone = await triggerMediaGone(channelIdStr, nextLibraryItemID, nextAssetID);
                    return { mediaGone: gone, updateResult: gone ? null : await update() };
                })
                : { mediaGone: null, updateResult: await update() };
            const { mediaGone, updateResult } = written;

            if (mediaGone) {
                // Nothing of the trigger changed: a reward created for it by this request is removed again, an edit of its
                // existing reward is put back (best effort).
                if (createdReward) {
                    // Consumed first, so the catch below can never clean it up a second time.
                    const created = createdReward; createdReward = null;
                    await cleanupRewardArtifacts(channelIdStr, created.rewardID, created.eventsubID, `trigger-route-update-cleanup-${Date.now()}`);
                }
                if (appliedRewardEdit && trigger.rewardID) {
                    await revertRewardEdit(channelIdStr, trigger.rewardID, appliedRewardEdit);
                }
                return res.status(400).json({
                    error: true,
                    message: mediaGone,
                    status: 400
                });
            }

            if (!updateResult) {
                // The trigger was deleted while this request ran: a reward created for it is removed again (once).
                if (createdReward) {
                    const created = createdReward; createdReward = null;
                    await cleanupRewardArtifacts(channelIdStr, created.rewardID, created.eventsubID, `trigger-route-update-cleanup-${Date.now()}`);
                }
                return res.status(404).json({ error: true, message: 'Trigger not found', status: 404 });
            }

            // Growth: the edit was saved.
            recordChannel(channelIdStr, { type: 'feature_configured', module: 'triggers', ownerAction: req.user?.id === channelIdStr });
            const enriched = await enrichTriggers([updateResult]);

            return res.status(200).json({
                data: enriched[0] || updateResult,
                status: 200
            });
        } catch (updateError) {
            // The trigger was not updated: a reward created for it by this request is removed again.
            if (createdReward && !progress.triggerWritten) {
                await cleanupRewardArtifacts(channelIdStr, createdReward.rewardID, createdReward.eventsubID, `trigger-route-update-cleanup-${Date.now()}`);
            }
            await error({
                error: 'Internal Server Error',
                message: 'Error updating trigger',
                status: 500,
                updateError: updateError instanceof Error ? updateError.message : String(updateError)
            }, { channelId: channelIdStr, destination: 'both' });
            return res.status(500).json({
                error: 'Internal Server Error',
                message: 'Error updating trigger',
                status: 500
            });
        }
    } catch (err) {
        await error({
            error: err instanceof Error ? err.message : String(err),
            stack: err instanceof Error ? err.stack : undefined,
            channelID: req.params.channelID,
            triggerID: req.params.triggerID,
            body: req.body,
            timestamp: new Date().toISOString()
        }, { destination: 'both' });

        res.status(500).json({
            error: true,
            message: 'Internal server error',
            status: 500
        });
    }
});

router.delete('/:channelID/:triggerID', authMiddleware as any, async (req: TriggerRequest, res: Response) => {
    try {
        const { channelID, triggerID } = req.params;
        const channelIdStr = Array.isArray(channelID) ? channelID[0] : channelID;
        const triggerIdStr = Array.isArray(triggerID) ? triggerID[0] : triggerID;

        if (!await ensureTriggerPermission(req, res, channelIdStr, ['triggers:delete'])) {
            return;
        }

        const trigger = await TriggerSchema.findOne({ channelID: channelIdStr, _id: triggerIdStr });
        if (!trigger) {
            return res.status(404).json({
                error: 'Not Found',
                message: 'Trigger not found',
                status: 404
            });
        }

        if (trigger.rewardID && trigger.rewardID.trim() !== '') {
            try {
                await cleanupRewardArtifacts(channelIdStr, trigger.rewardID, undefined, `trigger-route-delete-${Date.now()}`);
            } catch (cleanupError) {
                await error({
                    error: 'Bad Request',
                    message: 'Error deleting trigger',
                    status: 400,
                    cleanupError: cleanupError instanceof Error ? cleanupError.message : String(cleanupError)
                }, { channelId: channelIdStr, destination: 'both' });
                return res.status(400).json({
                    error: true,
                    message: 'Error deleting trigger reward',
                    status: 400
                });
            }
        }

        try {
            await TriggerSchema.deleteOne({ channelID: channelIdStr, _id: triggerIdStr });
        } catch (deleteError) {
            await error({
                error: 'Internal Server Error',
                message: 'Error deleting trigger',
                status: 500,
                deleteError: deleteError instanceof Error ? deleteError.message : String(deleteError)
            }, { channelId: channelIdStr, destination: 'both' });
            return res.status(500).json({
                error: 'Internal Server Error',
                message: 'Error deleting trigger',
                status: 500
            });
        }

        if (trigger.assetID) {
            const triggerReferenceCount = await TriggerSchema.countDocuments({ assetID: trigger.assetID });
            await MediaAssetSchema.updateOne({ _id: trigger.assetID, deletedAt: null }, { $set: { triggerReferenceCount } });
        }

        return res.status(200).json({
            data: trigger,
            status: 200
        });
    } catch (err) {
        await error({
            error: err instanceof Error ? err.message : String(err),
            stack: err instanceof Error ? err.stack : undefined,
            channelID: req.params.channelID,
            triggerID: req.params.triggerID,
            timestamp: new Date().toISOString()
        }, { destination: 'both' });

        res.status(500).json({
            error: true,
            message: 'Internal server error',
            status: 500
        });
    }
});

router.get('/:channelID/:triggerID/look', authMiddleware as any, async (req: TriggerRequest, res: Response) => {
    try {
        const { channelID, triggerID } = req.params;
        const channelIdStr = Array.isArray(channelID) ? channelID[0] : channelID;
        const triggerIdStr = Array.isArray(triggerID) ? triggerID[0] : triggerID;

        if (!await ensureTriggerPermission(req, res, channelIdStr, ['triggers:view'])) {
            return;
        }

        const trigger = TRIGGER_ID_REGEX.test(triggerIdStr)
            ? await TriggerSchema.findOne({ _id: triggerIdStr, channelID: channelIdStr }).select('channelID volume look lookRevision').lean()
            : null;
        if (!trigger) {
            return res.status(404).json({ error: true, message: 'Trigger not found', status: 404 });
        }

        return res.status(200).json({
            error: false,
            message: 'OK',
            status: 200,
            data: { look: await editorLook(trigger), volume: trigger.volume, revision: lookRevisionOf(trigger) }
        });
    } catch (err) {
        await error({
            error: err instanceof Error ? err.message : String(err),
            stack: err instanceof Error ? err.stack : undefined,
            channelID: req.params.channelID,
            triggerID: req.params.triggerID,
            timestamp: new Date().toISOString()
        }, { destination: 'both' });

        return res.status(500).json({ error: true, message: 'Internal server error', status: 500 });
    }
});

/**
 * Saves a look. `revision` is the trigger's look counter the editor loaded (`lookRevision`, 0 when never saved): a
 * different stored counter means another tab or device saved or deleted it, so the save is refused (409, `look_conflict`).
 * The counter only goes up (also on delete), so a tab from before a delete + recreate is still stale.
 */
router.put('/:channelID/:triggerID/look', authMiddleware as any, async (req: TriggerRequest, res: Response) => {
    try {
        const { channelID, triggerID } = req.params;
        const channelIdStr = Array.isArray(channelID) ? channelID[0] : channelID;
        const triggerIdStr = Array.isArray(triggerID) ? triggerID[0] : triggerID;

        if (!await ensureTriggerPermission(req, res, channelIdStr, ['triggers:edit'])) {
            return;
        }

        if (!TRIGGER_ID_REGEX.test(triggerIdStr)) {
            return res.status(404).json({ error: true, message: 'Trigger not found', status: 404 });
        }

        const body = req.body && typeof req.body === 'object' && !Array.isArray(req.body) ? req.body : {};
        const revision = body.revision;
        if (!Number.isSafeInteger(revision) || revision < 0) {
            return res.status(400).json({ error: true, message: 'Invalid look revision', status: 400, code: 'invalid_look' });
        }

        let validated: ValidatedLook;
        try {
            validated = validateLookLayout(body);
        } catch (validationError) {
            const sent = lookErrorResponse(res, validationError);
            if (sent) return sent;
            throw validationError;
        }

        const look = { ...validated, revision: revision + 1, updatedAt: new Date() };
        if (lookBytes(look) > MAX_LOOK_BYTES) {
            return res.status(400).json({ error: true, message: 'This look is too large. Remove some objects or shorten its texts.', status: 400, code: 'look_too_large' });
        }

        let saved;
        try {
            saved = await withTriggerMediaLock(channelIdStr, async () => {
                // Existence, then the revision, then media: a stale editor gets the conflict, not a media error.
                const current = await TriggerSchema.findOne({ _id: triggerIdStr, channelID: channelIdStr }).select('lookRevision').lean();
                if (!current) {
                    throw new LookError('Trigger not found', 404, 'not_found');
                }
                if (lookRevisionOf(current) !== revision) {
                    throw new LookError('This look was changed somewhere else. Reload it before saving.', 409, 'look_conflict');
                }
                await checkLookMedia(channelIdStr, validated);
                // The conditional update stays the final guard (a DELETE does not take the lock).
                const updated = await TriggerSchema.findOneAndUpdate(lookRevisionFilter(triggerIdStr, channelIdStr, revision),
                    { $set: { look }, $inc: { lookRevision: 1 } }, { new: true }).select('channelID volume look lookRevision').lean();
                if (!updated) {
                    if (!await TriggerSchema.exists({ _id: triggerIdStr, channelID: channelIdStr })) {
                        throw new LookError('Trigger not found', 404, 'not_found');
                    }
                    throw new LookError('This look was changed somewhere else. Reload it before saving.', 409, 'look_conflict');
                }
                return updated;
            });
        } catch (saveError) {
            const sent = lookErrorResponse(res, saveError);
            if (sent) return sent;
            throw saveError;
        }

        // Growth: the look was saved.
        recordChannel(channelIdStr, { type: 'feature_configured', module: 'triggers', ownerAction: req.user?.id === channelIdStr });
        return res.status(200).json({
            error: false,
            message: 'Look saved',
            status: 200,
            data: { look: await editorLook(saved), volume: saved.volume, revision: lookRevisionOf(saved) }
        });
    } catch (err) {
        await error({
            error: err instanceof Error ? err.message : String(err),
            stack: err instanceof Error ? err.stack : undefined,
            channelID: req.params.channelID,
            triggerID: req.params.triggerID,
            timestamp: new Date().toISOString()
        }, { destination: 'both' });

        return res.status(500).json({ error: true, message: 'Internal server error', status: 500 });
    }
});

router.delete('/:channelID/:triggerID/look', authMiddleware as any, async (req: TriggerRequest, res: Response) => {
    try {
        const { channelID, triggerID } = req.params;
        const channelIdStr = Array.isArray(channelID) ? channelID[0] : channelID;
        const triggerIdStr = Array.isArray(triggerID) ? triggerID[0] : triggerID;

        if (!await ensureTriggerPermission(req, res, channelIdStr, ['triggers:edit'])) {
            return;
        }

        if (!TRIGGER_ID_REGEX.test(triggerIdStr)) {
            return res.status(404).json({ error: true, message: 'Trigger not found', status: 404 });
        }

        const rawRevision = Array.isArray(req.query.revision) ? req.query.revision[0] : req.query.revision;
        const revision = typeof rawRevision === 'string' && /^\d{1,15}$/.test(rawRevision) ? Number(rawRevision) : NaN;
        if (!Number.isSafeInteger(revision)) {
            return res.status(400).json({ error: true, message: 'Invalid look revision', status: 400, code: 'invalid_look' });
        }

        const conflict = () => res.status(409).json({ error: true, message: 'This look was changed somewhere else. Reload it first.', status: 409, code: 'look_conflict' });
        const filter = { _id: triggerIdStr, channelID: channelIdStr };
        const updated = await TriggerSchema.findOneAndUpdate(lookRevisionFilter(triggerIdStr, channelIdStr, revision),
            { $unset: { look: '' }, $inc: { lookRevision: 1 } }, { new: true }).select('volume lookRevision').lean();
        if (!updated) {
            return await TriggerSchema.exists(filter) ? conflict() : res.status(404).json({ error: true, message: 'Trigger not found', status: 404 });
        }

        return res.status(200).json({
            error: false,
            message: 'Look removed',
            status: 200,
            data: { look: null, volume: updated.volume, revision: lookRevisionOf(updated) }
        });
    } catch (err) {
        await error({
            error: err instanceof Error ? err.message : String(err),
            stack: err instanceof Error ? err.stack : undefined,
            channelID: req.params.channelID,
            triggerID: req.params.triggerID,
            timestamp: new Date().toISOString()
        }, { destination: 'both' });

        return res.status(500).json({ error: true, message: 'Internal server error', status: 500 });
    }
});

/** Editor preview of a look's text objects: rendered like the Studio's own preview, with a sample viewer (`user`, default Luna). */
router.post('/:channelID/look/render', authMiddleware as any, async (req: TriggerRequest, res: Response) => {
    try {
        const { channelID } = req.params;
        const channelIdStr = Array.isArray(channelID) ? channelID[0] : channelID;

        if (!await ensureTriggerPermission(req, res, channelIdStr, ['triggers:view'])) {
            return;
        }

        const texts = req.body?.texts;
        if (!Array.isArray(texts) || texts.length > 100) {
            return res.status(400).json({ error: true, message: 'Invalid templates', status: 400, code: 'invalid_look' });
        }

        const viewer = sampleViewer(req.body?.user);
        let rendered: string[];
        try {
            rendered = await Promise.all(texts.map((text: unknown) => renderTemplate(typeof text === 'string' ? text : '', channelIdStr, viewer)));
        } catch (renderError) {
            return res.status(400).json({ error: true, message: renderError instanceof Error ? renderError.message : 'Invalid template', status: 400, code: 'invalid_look' });
        }

        return res.status(200).json({ error: false, message: 'OK', status: 200, data: rendered });
    } catch (err) {
        await error({
            error: err instanceof Error ? err.message : String(err),
            stack: err instanceof Error ? err.stack : undefined,
            channelID: req.params.channelID,
            timestamp: new Date().toISOString()
        }, { destination: 'both' });

        return res.status(500).json({ error: true, message: 'Internal server error', status: 500 });
    }
});

router.post('/:channelID/send', authMiddleware as any, async (req: TriggerRequest, res: Response) => {
    try {
        const io = getIO();
        const { channelID } = req.params;
        const channelIdStr = Array.isArray(channelID) ? channelID[0] : channelID;
        const body = req.body;

        if (!await ensureTriggerPermission(req, res, channelIdStr, ['triggers:attach', 'triggers:edit'])) {
            return;
        }

        // Stable channel-scoped identity keeps Studio filters valid after a rename.
        let pageBody = body;
        let studioBody = body;
        let hasLook = false;
        if (body.triggerId !== undefined) {
            if (typeof body.triggerId !== 'string' || !/^[a-f0-9]{24}$/.test(body.triggerId)) {
                return res.status(400).json({ error: true, message: 'Invalid trigger ID', status: 400 });
            }
            const trigger = await TriggerSchema.findOne({ _id: body.triggerId, channelID: channelIdStr }).select('_id name channelID assetID libraryItemID look.revision').lean();
            if (!trigger) return res.status(404).json({ error: true, message: 'Trigger not found', status: 404 });
            // The caller's url/mediaType are not trusted for a known trigger: play the trigger's own file through a
            // server-built signed link (the same resolver as the bot's trigger.send). Legacy triggers without an asset
            // keep the caller's values.
            const file = await resolveTriggerPlaybackAsset(trigger);
            if (file) {
                pageBody = { ...body, url: file.fileUrl, mediaType: file.fileType };
            }
            studioBody = { ...pageBody, triggerId: String(trigger._id), name: trigger.name };
            // Only the stored trigger decides; the look itself is resolved when a source asks for the event.
            hasLook = !!trigger.look;
        }
        // Who fired it: display text for the look's $(user) only, sanitised and never an error.
        const firedBy = hasLook ? firedByEvent(body.firedBy) : undefined;

        if (!io) {
            return res.status(500).json({
                error: true,
                message: 'Websocket not initialized',
                status: 500
            });
        }

        const namespacePath = `/overlays/triggers/${channelIdStr}`;
        const namespace = io.of(namespacePath);
        const sockets = await namespace.fetchSockets();

        // Custom widgets that use triggers observe sends too (they don't play or acknowledge the media).
        if (sockets.length === 0 && !studioHasSource(channelIdStr, 'trigger') && !widgetsUse(channelIdStr, 'triggers')) {
            await error({
                error: 'No Connected Trigger Clients',
                message: 'No trigger overlay clients connected',
                status: 409,
                channelID: channelIdStr,
                namespacePath
            }, { channelId: channelIdStr, destination: 'both' });

            return res.status(409).json({
                error: true,
                message: 'No trigger overlay clients connected',
                status: 409,
                data: {
                    activeConnections: 0,
                    namespace: namespacePath
                }
            });
        }

        try {
            namespace.emit('trigger', pageBody);
            // Each page that got this file may report once how it played (media_optimize/copy_reports.ts).
            grantCopyReports('trigger', channelIdStr, pageBody?.url, pageBody?.triggerID, sockets.map(socket => socket.id));
            await publishStudioTrigger(channelIdStr, studioBody, undefined, { hasLook, ...(firedBy ? { raw: firedBy } : {}) });
            // Custom widgets: which trigger was sent (never its media URL or other request fields).
            const mime = String(studioBody.mediaType || '');
            publishWidgetEvent(channelIdStr, 'triggers', 'trigger', { id: randomUUID(), triggerId: typeof studioBody.triggerId === 'string' ? studioBody.triggerId : '',
                name: String(studioBody.name ?? '').slice(0, 100), mediaType: mime.startsWith('video') ? 'video' : mime.startsWith('audio') ? 'audio' : mime.startsWith('image') ? 'image' : 'unknown',
                at: Date.now(), test: false });
        } catch (emitError) {
            await error({
                error: 'Internal Server Error',
                message: 'Error emitting trigger',
                status: 500,
                emitError: emitError instanceof Error ? emitError.message : String(emitError)
            }, { channelId: channelIdStr, destination: 'both' });
            return res.status(500).json({
                error: true,
                message: 'Error emitting trigger',
                status: 500
            });
        }

        return res.status(200).json({
            error: false,
            message: 'Trigger sent',
            status: 200,
            data: {
                activeConnections: sockets.length,
                namespace: namespacePath
            }
        });
    } catch (err) {
        await error({
            error: err instanceof Error ? err.message : String(err),
            stack: err instanceof Error ? err.stack : undefined,
            channelID: req.params.channelID,
            body: req.body,
            timestamp: new Date().toISOString()
        }, { destination: 'both' });

        res.status(500).json({
            error: true,
            message: 'Internal server error',
            status: 500
        });
    }
});

router.post('/:channelID/upload', authMiddleware as any, async (req: MulterRequest, res: Response) => {
    return legacyTriggerFileResponse(res);
});

router.get('/files/:channelID', authMiddleware as any, async (req: TriggerRequest, res: Response) => {
    return legacyTriggerFileResponse(res);
});

router.delete('/files/:channelID/:fileID', authMiddleware as any, async (req: TriggerRequest, res: Response) => {
    return legacyTriggerFileResponse(res);
});

export const triggerRoute = router;
