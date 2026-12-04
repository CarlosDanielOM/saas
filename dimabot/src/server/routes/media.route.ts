import express, { type Request, type Response } from 'express';
import { Types } from 'mongoose';
import { MediaAssetSchema } from '../../schemas/media_asset.schema.js';
import { hasAlpha, legacyTarget, orderedSources, type SelectableMediaAsset } from '../../media_optimize/select.js';
import { isValidMediaLinkSignature, mediaLinkSignature } from '../services/media_library.service.js';

const router = express.Router();

// Grace period: links stored or cached before signing existed still play. Set to true once the warning line
// (`media: unsigned private link`) has gone quiet, to refuse private assets requested without `k`.
const REFUSE_UNSIGNED_PRIVATE_MEDIA = false;
const UNSIGNED_WARNING_INTERVAL_MS = 10 * 60 * 1000;
const unsignedWarnings = new Map<string, number>();

function userAgentClass(userAgent: string | undefined): string {
    const ua = (userAgent || '').toLowerCase();
    if (!ua) return 'none';
    if (ua.includes('obs/') || ua.includes('obs-browser')) return 'obs';
    if (/bot|crawl|spider|curl|wget|python|node|axios|undici|go-http|java\//.test(ua)) return 'tool';
    if (/android|iphone|ipad|mobile/.test(ua)) return 'mobile';
    if (ua.includes('mozilla/')) return 'browser';
    return 'other';
}

function refererHost(referer: string | undefined): string {
    if (!referer) return '-';
    try {
        return new URL(referer).host.slice(0, 100) || '-';
    } catch {
        return 'invalid';
    }
}

/** At most one line per asset per 10 minutes per process; no IPs or full URLs. */
function warnUnsignedPrivateLink(assetID: string, req: Request): void {
    const now = Date.now();
    const last = unsignedWarnings.get(assetID);
    if (last !== undefined && now - last < UNSIGNED_WARNING_INTERVAL_MS) return;
    if (unsignedWarnings.size >= 5000) {
        for (const [id, at] of unsignedWarnings) {
            if (now - at >= UNSIGNED_WARNING_INTERVAL_MS) unsignedWarnings.delete(id);
        }
        // Still full of entries inside their 10 minutes: stay quiet for new assets instead of forgetting which ones
        // were already reported (clearing would let a scan log the same asset again and again).
        if (unsignedWarnings.size >= 5000) return;
    }
    unsignedWarnings.set(assetID, now);
    console.warn('media: unsigned private link', assetID, userAgentClass(req.get('user-agent')), refererHost(req.get('referer')));
}

const NO_STORE = 'private, no-store';
// Fields the redirect and the copy list need (of the probe, only its alpha flag).
const ASSET_FIELDS = 's3Key storageUrl scope mimeType mediaType variants probe.alpha';

type MediaLookup = { asset: SelectableMediaAsset & { _id: unknown } } | { status: number; message: string };

/**
 * One asset for `GET /media/:id` and `/media/:id/sources`: same id, deletion and signature rules for both.
 * Public and system assets are served with or without a signature; private ones need a valid `k` (grace period below).
 */
async function findServableAsset(req: Request): Promise<MediaLookup> {
    const { mediaID } = req.params;
    const mediaIdStr = Array.isArray(mediaID) ? mediaID[0] : mediaID;

    if (!mediaIdStr) {
        return { status: 400, message: 'mediaID is required' };
    }

    if (!Types.ObjectId.isValid(mediaIdStr)) {
        return { status: 404, message: 'Media not found' };
    }

    const asset = await MediaAssetSchema.findOne({
        _id: mediaIdStr,
        deletedAt: null
    }).select(ASSET_FIELDS).lean();

    if (!asset) {
        return { status: 404, message: 'Media not found' };
    }

    if (asset.scope !== 'public' && asset.scope !== 'system') {
        const assetID = String(asset._id);
        const k = req.query.k;
        // A process without SECRET_KEY cannot check signatures: every request counts as unsigned.
        const canVerify = mediaLinkSignature(assetID) !== null;
        if (k !== undefined && canVerify && !isValidMediaLinkSignature(assetID, k)) {
            return { status: 404, message: 'Media not found' };
        }
        if (k === undefined || !canVerify) {
            if (REFUSE_UNSIGNED_PRIVATE_MEDIA) {
                return { status: 404, message: 'Media not found' };
            }
            warnUnsignedPrivateLink(assetID, req);
        }
    }

    return { asset };
}

function sendError(res: Response, status: number, message: string): Response {
    return res.status(status).json({ error: true, message, status });
}

function logRouteError(route: string, req: Request, error: unknown): void {
    console.error(`Error in ${route}:`, {
        mediaID: req.params.mediaID,
        error: error instanceof Error ? error.message : String(error),
        stack: error instanceof Error ? error.stack : undefined,
        timestamp: new Date().toISOString()
    });
}

// Copies for players that choose (MEDIA_OPTIMIZE.md → Players): best first, the original always last.
router.get('/:mediaID/sources', async (req: Request, res: Response) => {
    // Never cached anywhere (errors included), so a deleted or rolled-back copy disappears at once.
    res.setHeader('Cache-Control', NO_STORE);
    try {
        const lookup = await findServableAsset(req);
        if (!('asset' in lookup)) {
            return sendError(res, lookup.status, lookup.message);
        }

        const sources = orderedSources(lookup.asset);
        if (sources.length === 0) {
            return sendError(res, 404, 'Media URL not found');
        }

        return res.status(200).json({
            error: false,
            status: 200,
            data: {
                alpha: hasAlpha(lookup.asset),
                sources
            }
        });
    } catch (error) {
        logRouteError('GET /media/:mediaID/sources', req, error);
        return sendError(res, 500, 'Internal server error');
    }
});

// Plain link for every existing caller: the H.264 / WebP copy when one exists, else the original. Never VP9/HEVC.
router.get('/:mediaID', async (req: Request, res: Response) => {
    res.setHeader('Cache-Control', NO_STORE);
    try {
        const lookup = await findServableAsset(req);
        if (!('asset' in lookup)) {
            return sendError(res, lookup.status, lookup.message);
        }

        const destinationUrl = legacyTarget(lookup.asset);
        if (!destinationUrl) {
            return sendError(res, 404, 'Media URL not found');
        }

        return res.redirect(307, destinationUrl);
    } catch (error) {
        logRouteError('GET /media/:mediaID', req, error);
        return sendError(res, 500, 'Internal server error');
    }
});

export const mediaRoute = router;
