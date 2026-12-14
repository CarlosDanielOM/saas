import express from 'express';
import { CREATOR_TWITCH_USER_ID } from '../../../middleware/admin.middleware.js';
import { AdminRequestError, ownerGet } from './shared.js';

export const adminGrowthRouter = express.Router();
const origin = 'http://dima-growth:3212';
const reports = ['ecosystem', 'summary', 'commercial', 'insights', 'engagement', 'experiments', 'health'] as const;
type Report = typeof reports[number];

export function reportPath(report: Report, query: Record<string, unknown>): string {
    const fixed = report === 'ecosystem' || report === 'experiments' || report === 'health';
    if (!reports.includes(report) || Object.keys(query).some(k => k !== 'days' || fixed)) {
        throw new AdminRequestError('Unknown report option');
    }
    // Health comes from our local delivery queues, even during a growth outage.
    if (report === 'health') return 'local:health';
    if (fixed) return '/v1/' + report;
    const days = query.days === undefined ? '30' : query.days;
    if (typeof days !== 'string' || !['7','30','90','365'].includes(days)) {
        throw new AdminRequestError('Choose a 7, 30, 90 or 365 day window');
    }
    return '/v1/' + report + '?days=' + days;
}

// Coalesce simultaneous owner requests. Do not retain completed results across
// preference changes. Never forward a browser URL, header, token or body.
const pending = new Map<string, Promise<unknown>>();
async function read(path: string, creator?: string) {
    if (path === 'local:health') {
        const { growthHealth } = await import('../../../utils/growth/health.js');
        return growthHealth();
    }
    const key = process.env.GROWTH_ADMIN_READ_KEY;
    if (!key || process.env.GROWTH_URL !== origin) throw new Error('Growth reporting unavailable');
    const response = await fetch(origin + path, {
        headers: { authorization: 'Bearer ' + key, ...(creator ? {'X-Creator-Ref': creator} : {}) },
        redirect: 'error', signal: AbortSignal.timeout(22_000),
    });
    if (!response.ok) {
        await response.body?.cancel();
        throw new Error('Growth reporting unavailable');
    }
    const result = await response.json() as { window?: unknown };
    if (!result?.window) throw new Error('Invalid growth response');
    return result;
}
for (const report of reports) {
    ownerGet(adminGrowthRouter, '/growth/' + report, async (req, res) => {
        if (req.user?.id !== CREATOR_TWITCH_USER_ID) throw new AdminRequestError('Owner access required', 403);
        const path = reportPath(report, req.query);
        try {
            return await coalesced(path);
        } catch {
            res.status(503).json({ error: true, status: 503, message: 'Growth reporting is temporarily unavailable.' });
        }
    });
}

function coalesced(path: string, creator?: string) {
    // The creator is sent only in a header, never in the growth URL. Two
    // creators on the same window must never share an in-flight response.
    const key = path + '\0' + (creator ?? '');
    const result = pending.get(key) ?? read(path, creator).finally(() => pending.delete(key));
    pending.set(key, result);
    return result;
}

ownerGet(adminGrowthRouter, '/growth/engagement/:platform/:channelID', async (req, res) => {
    if (req.user?.id !== CREATOR_TWITCH_USER_ID) throw new AdminRequestError('Owner access required', 403);
    const path = reportPath('engagement', req.query);
    const { platform, channelID } = req.params;
    if ((platform !== 'twitch' && platform !== 'kick') || typeof channelID !== 'string' || !/^[1-9]\d{0,19}$/.test(channelID)) {
        throw new AdminRequestError('Invalid broadcaster');
    }
    try {
        const { resolveBroadcaster } = await import('../../../utils/growth/enrollment.js');
        const { createGrowthIds } = await import('../../../utils/growth/events.js');
        const owner = await resolveBroadcaster(platform, channelID);
        if (!owner) throw new AdminRequestError('Broadcaster unavailable', 404);
        const creator = createGrowthIds(process.env.GROWTH_HMAC_KEY ?? '').creatorRef(String(owner._id));
        return await coalesced(path, creator);
    } catch (error) {
        if (error instanceof AdminRequestError) throw error;
        res.status(503).json({ error: true, status: 503, message: 'Growth reporting is temporarily unavailable.' });
    }
});
