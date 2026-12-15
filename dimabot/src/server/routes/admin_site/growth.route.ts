import express from 'express';
import cors from 'cors';
import { CREATOR_TWITCH_USER_ID } from '../../../middleware/admin.middleware.js';
import { healthEvidence, reportMetadata, timelineEvents } from './creator_reports.js';
import { accountKey, directory, oneBroadcaster } from './creator_directory.js';
import { replayID, validFrame } from '../replay.js';
import { AdminRequestError, ownerGet, type AuthRequest } from './shared.js';

export const adminGrowthRouter = express.Router();
const origin = 'http://dima-growth:3212';
const reports = ['ecosystem', 'summary', 'commercial', 'insights', 'engagement', 'experiments', 'health'] as const;
const namedReports = ['creators', 'creator-health', 'creator-timeline'] as const;
type Report = typeof reports[number] | typeof namedReports[number];

export function reportPath(report: Report, query: Record<string, unknown>): string {
    const fixed = report === 'ecosystem' || report === 'experiments' || report === 'health';
    if (![...reports, ...namedReports].includes(report) || Object.keys(query).some(k => k !== 'days' || fixed)) {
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
        if (path.startsWith('/v1/replays/') && response.status === 404) throw new AdminRequestError('Session unavailable',404);
        throw new Error('Growth reporting unavailable');
    }
    const result = await response.json() as { window?: unknown };
    if (!path.startsWith('/v1/replays') && !result?.window) throw new Error('Invalid growth response');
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


// These are the only private responses containing pseudonyms. Join them here
// and project explicit fields, never proxy a raw creator list to the browser.
type InternalRow = Record<string, unknown> & { creator_ref: string };
function rows(value: unknown, limit: number): InternalRow[] {
    if (!Array.isArray(value) || value.length > limit ||
        !value.every(r=>r && typeof r.creator_ref === 'string' && /^[0-9a-f]{64}$/.test(r.creator_ref))) {
        throw new Error('Invalid growth response');
    }
    return value;
}

function publicReport(row: InternalRow) {
    const {active,previous,enabled_only,last_active_at,streams,used,quiet_enabled,disabled,unknown,seconds,
        longest_streak,uses,modules,live_modules,credits,cost_usd,missing_costs} = row;
    return {active,previous,enabled_only,last_active_at,streams,used,quiet_enabled,disabled,unknown,seconds,
        longest_streak,uses,modules,live_modules,credits,cost_usd,missing_costs};
}

function sessionSummary(row: InternalRow) {
    const {id,started_at,duration_ms,frame_count,clicks,errors,repeats,pages} = row;
    return {id,started_at,duration_ms,frame_count,clicks,errors,repeats,pages};
}

// Register only the named routes ahead of legacy wildcard CORS. Even an
// OPTIONS request or an error response gets this origin policy.
export const adminNamedRouter = express.Router();
const adminOrigin = 'https://admin.domdimabot.com';
function namedGet(route: string, handler: (req: AuthRequest) => Promise<unknown>) {
    adminNamedRouter.use(route,(req,res,next)=>{
        res.set('Cache-Control','no-store').vary('Origin');
        if (req.get('origin') && req.get('origin') !== adminOrigin) return res.sendStatus(403);
        if (!['OPTIONS','GET','HEAD'].includes(req.method)) return res.sendStatus(405);
        next();
    },cors({origin:(from,done)=>done(null,from === adminOrigin),methods:['GET'],allowedHeaders:['Content-Type','Authorization']}));
    ownerGet(adminNamedRouter,route,async (req,res)=>{
        if (req.user?.id !== CREATOR_TWITCH_USER_ID) throw new AdminRequestError('Owner access required',403);
        try { return await handler(req); }
        catch (error) {
            if (error instanceof AdminRequestError) throw error;
            res.status(503).json({error:true,status:503,message:'Growth reporting is temporarily unavailable.'});
        }
    });
}

for (const report of ['creators', 'creator-health'] as const) {
    namedGet('/growth/' + report, async req => {
        const path = reportPath(report, req.query);
        const [result, index] = await Promise.all([coalesced(path), directory()]);
        const {window, truncated, creators} = result as Record<string, unknown>;
        const input = rows(creators, 2000);
        const named = input.flatMap(row => {
            const person = index.people.get(row.creator_ref);
            if (!person) return [];
            const evidence = report === 'creator-health' ? healthEvidence(row) : publicReport(row);
            return [{ ...evidence, ...person }];
        });
        const meta = report === 'creator-health' ? reportMetadata(result) : { window, truncated };
        return { ...meta, unresolved: input.length - named.length, creators: named };
    });
}

namedGet('/growth/creator-timeline/:platform/:channelID', async req => {
    const path = reportPath('creator-timeline', req.query);
    const { ref, name } = await oneBroadcaster(req.params.platform, req.params.channelID);
    const report = await coalesced(path, ref) as Record<string, unknown>;
    return { ...reportMetadata(report), name, events: timelineEvents(report.events) };
});

namedGet('/replays',async req=>{
    const keys = Object.keys(req.query);
    if (keys.some(k=>k!=='platform' && k!=='channelID')) throw new AdminRequestError('Invalid session filter');
    if (keys.length) accountKey(req.query.platform,req.query.channelID);
    const index = await directory();
    const ref = keys.length ? index.resolve(req.query.platform,req.query.channelID).ref : undefined;
    const result = await read('/v1/replays',ref) as Record<string,unknown>;
    const sessions = rows(result.sessions,100).flatMap(row=>{
        if (ref && row.creator_ref !== ref) throw new Error('Unexpected account');
        const person = index.people.get(row.creator_ref);
        if (!person) return [];
        const {name,platform,channelID,accounts} = person;
        return [{name,platform,channelID,accounts,...sessionSummary(row)}];
    });
    return {sessions,truncated:result.truncated};
});

namedGet('/replays/:id',async req=>{
    const id = req.params.id;
    if (typeof id !== 'string' || !replayID.test(id) || Object.keys(req.query).length) throw new AdminRequestError('Invalid session');
    const [row] = rows([await read('/v1/replays/'+id)],1);
    const index = await directory();
    const person = index.people.get(row.creator_ref);
    if (!person) throw new AdminRequestError('Session unavailable',404);
    if (row.id !== id || !Array.isArray(row.frames) || row.frames.length > 600 || !row.frames.every(validFrame)) {
        throw new Error('Invalid replay');
    }
    const {name,platform,channelID,accounts} = person;
    return {name,platform,channelID,accounts,...sessionSummary(row),frames:row.frames};
});

namedGet('/growth/engagement/:platform/:channelID', async req => {
    const path = reportPath('engagement', req.query);
    const { ref, name } = await oneBroadcaster(req.params.platform, req.params.channelID);
    const report = await coalesced(path,ref);
    return { ...report as object, name };
});
