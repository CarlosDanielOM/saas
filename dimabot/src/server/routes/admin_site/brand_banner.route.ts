import express from 'express';
import { brandBannersNow, brandBannerStatus, BrandBannerSessions } from '../../../overlays/live/index.js';
import { getLiveChannelsByChannelIdMap } from '../../../utils/siteanalytics.js';
import { AdminRequestError, channelLogins, ownerGet, queryTwitchId } from './shared.js';

/**
 * Owner-only: logo banners (LOGO_BANNER_DISCOUNT.md) as the API sees them now, for spot checks: every channel showing
 * one, and one channel's status with the last times it was verified. Mounted under `/admin-site` by `admin_site.route.ts`. Read-only; never the overlay link.
 */
const router = express.Router();
const SESSIONS = 10;

/** Every channel getting the discount now, most viewers first. */
ownerGet(router, '/brand-banners', async () => {
    const showing = brandBannersNow();
    if (!showing.length) return { channels: [] };
    // Names and viewers are details of a row: the list still loads without them.
    const [live, logins] = await Promise.all([
        getLiveChannelsByChannelIdMap().catch(() => new Map<string, never>()),
        channelLogins(showing.map(row => row.channelId)).catch(() => new Map<string, string>())
    ]);
    return {
        channels: showing.map(row => ({
            channelID: row.channelId, login: logins.get(row.channelId) || live.get(row.channelId)?.channel || null,
            design: row.design, since: row.since, viewers: live.get(row.channelId)?.viewers ?? null
        })).sort((a, b) => (b.viewers ?? -1) - (a.viewers ?? -1) || a.since - b.since)
    };
});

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
