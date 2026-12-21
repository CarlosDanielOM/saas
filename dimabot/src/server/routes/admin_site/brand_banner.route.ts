import express from 'express';
import { brandBannerStatus, BrandBannerSessions } from '../../../overlays/live/index.js';
import { AdminRequestError, ownerGet, queryTwitchId } from './shared.js';

/**
 * Owner-only: a channel's logo banner (LOGO_BANNER_DISCOUNT.md) as the API sees it now, and the last times it was
 * verified, for spot checks. Mounted under `/admin-site` by `admin_site.route.ts`. Read-only; never the overlay link.
 */
const router = express.Router();
const SESSIONS = 10;

ownerGet(router, '/users/:channelID/brand-banner', async (req) => {
    const channelID = queryTwitchId(req.params.channelID, 'channel');
    if (!channelID) throw new AdminRequestError('Invalid channel');
    // Only what OBS has open counts here. Loading the Studio would create one for a channel that never opened it.
    const [status, sessions] = await Promise.all([
        brandBannerStatus(channelID, []),
        BrandBannerSessions.find({ channelId: channelID }).sort({ startedAt: -1 }).limit(SESSIONS).select('-_id design startedAt endedAt endReason').maxTimeMS(5000).lean()
    ]);
    return {
        verified: status.verified, since: status.since, design: status.design, reason: status.reason, live: status.live,
        sessions: sessions.map(row => ({ design: row.design, startedAt: row.startedAt, endedAt: row.endedAt ?? null, endReason: row.endReason ?? null }))
    };
});

export const adminBrandBannerRouter = router;
