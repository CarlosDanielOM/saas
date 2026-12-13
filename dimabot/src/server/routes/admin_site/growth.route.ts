import express from 'express';
import { CREATOR_TWITCH_USER_ID } from '../../../middleware/admin.middleware.js';
import { AdminRequestError, ownerGet } from './shared.js';

export const adminGrowthRouter = express.Router();
const origin = 'http://dima-growth:3212';
const reports = ['ecosystem', 'summary', 'commercial', 'insights', 'experiments', 'health'] as const;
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
async function read(path: string) {
    if (path === 'local:health') {
        const { growthHealth } = await import('../../../utils/growth/health.js');
        return growthHealth();
    }
    const key = process.env.GROWTH_ADMIN_READ_KEY;
    if (!key || process.env.GROWTH_URL !== origin) throw new Error('Growth reporting unavailable');
    const response = await fetch(origin + path, {
        headers: { authorization: 'Bearer ' + key },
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
            const result = pending.get(path) ?? read(path).finally(() => pending.delete(path));
            pending.set(path, result);
            return await result;
        } catch {
            res.status(503).json({ error: true, status: 503, message: 'Growth reporting is temporarily unavailable.' });
        }
    });
}
