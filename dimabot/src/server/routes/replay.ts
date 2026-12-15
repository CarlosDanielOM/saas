import express, { type Request, type Response } from 'express';
import { authMiddleware } from '../../middleware/auth.middleware.js';
import type { AuthRequest } from '../../middleware/types.js';
import { hitRateLimit } from '../../utils/rate_limit.js';
import { resolveBroadcaster } from '../../utils/growth/enrollment.js';
import { createGrowthIds } from '../../utils/growth/events.js';

const origin = 'http://dima-growth:3212';
export const replayID = /^[a-f0-9]{8}-[a-f0-9]{4}-4[a-f0-9]{3}-[89ab][a-f0-9]{3}-[a-f0-9]{12}$/;
const pages = new Set(('dashboard commands modules widgets chat-sound roulette clips chat-events triggers dimafx pet ' +
    'analytics timeline follows referrals redemptions tts follow-defense moderation library').split(' '));
const kinds = new Set('open click move scroll change submit invalid error'.split(' '));
const roles = new Set(('nav heading panel button link toggle tab field select dialog save add edit delete cancel back ' +
    'help search filter play menu next').split(' '));
function keys(value: unknown, names: string[]): value is Record<string, unknown> {
    return !!value && typeof value === 'object' && !Array.isArray(value) &&
        Object.keys(value).length === names.length && names.every(k => Object.hasOwn(value, k));
}
function integer(v: unknown, max: number, min = 0): v is number {
    return typeof v === 'number' && Number.isSafeInteger(v) && v >= min && v <= max;
}
export function replayChoice(value: unknown): value is { enabled: boolean; version: number } {
    return keys(value, ['version','enabled']) && integer(value.version, Number.MAX_SAFE_INTEGER) && typeof value.enabled === 'boolean';
}

// Enforce the wire vocabulary before crossing the API boundary, even for
// hand-written requests. No HTML, field contents, labels or arbitrary URLs.
export function validFrame(f: unknown) {
    return keys(f, ['seq','ms','page','kind','width','height','x','y','scroll','boxes']) &&
        integer(f.seq,599) && integer(f.ms,1_800_000) && typeof f.page === 'string' && pages.has(f.page) &&
        typeof f.kind === 'string' && kinds.has(f.kind) && integer(f.width,10000,1) && integer(f.height,10000,1) &&
        integer(f.x,1000) && integer(f.y,1000) && integer(f.scroll,100) && Array.isArray(f.boxes) &&
        f.boxes.length <= 32 && f.boxes.every(b => keys(b, ['role','x','y','w','h']) &&
            typeof b.role === 'string' && roles.has(b.role) && integer(b.x,999) && integer(b.y,999) &&
            integer(b.w,1000-b.x,1) && integer(b.h,1000-b.y,1));
}
export function replayBatch(value: unknown) {
    return keys(value, ['session','version','frames']) && typeof value.session === 'string' && replayID.test(value.session) &&
        integer(value.version, Number.MAX_SAFE_INTEGER, 1) && Array.isArray(value.frames) && value.frames.length >= 1 &&
        value.frames.length <= 12 && value.frames.every(validFrame) &&
        value.frames.every((f,i,frames) => !i || (f.seq > frames[i-1].seq && f.ms >= frames[i-1].ms));
}

export function mountReplay(router: express.Router, origins: Set<string>) {
    const guard = (req: Request, res: Response, next: express.NextFunction) => {
        if (!origins.has(req.get('origin') ?? '')) return res.sendStatus(403);
        if (Object.keys(req.query).length || (req.method !== 'GET' && !req.is('application/json'))) return res.sendStatus(400);
        next();
    };
    async function handle(req: AuthRequest, res: Response) {
        const recording = req.method === 'POST';
        const write = recording || req.method === 'PUT';
        if (!req.user?.id) return res.sendStatus(401);
        if (recording ? !replayBatch(req.body) : write && !replayChoice(req.body)) return res.sendStatus(400);
        if ((recording || (write && req.body.enabled)) && (req.get('sec-gpc') === '1' || req.get('dnt') === '1')) {
            return res.sendStatus(403);
        }
        try {
            const key = process.env.GROWTH_PREFERENCES_KEY;
            if (process.env.GROWTH_URL !== origin || !key) return res.sendStatus(503);
            const owner = await resolveBroadcaster('twitch', req.user.id);
            if (!owner) return res.sendStatus(403);
            const ref = createGrowthIds(process.env.GROWTH_HMAC_KEY ?? '').creatorRef(String(owner._id));
            if (!(await hitRateLimit(recording ? 'growth:frames' : 'growth:choice', ref, 40, 60)).allowed) {
                return res.sendStatus(429);
            }
            const result = await fetch(origin + (recording ? '/v1/replay' : '/v1/replay/preference'), {
                method: req.method, redirect:'error', signal: AbortSignal.timeout(4000),
                headers: {authorization: 'Bearer '+key, 'X-Creator-Ref': ref, 'Content-Type':'application/json'},
                body: write ? JSON.stringify(req.body) : undefined,
            });
            if (!result.ok || recording) {
                await result.body?.cancel();
                if (recording && result.ok) return res.sendStatus(204);
                return res.sendStatus([400,403,409,413,429].includes(result.status) ? result.status : 503);
            }
            const data: unknown = await result.json();
            if (!replayChoice(data)) return res.sendStatus(503);
            return res.json(data);
        } catch { return res.sendStatus(503); }
    }
    router.post('/replay', guard, authMiddleware, express.json({limit: 48*1024, inflate:false}), handle);
    router.get('/replay/preference', guard, authMiddleware, handle);
    router.put('/replay/preference', guard, authMiddleware, express.json({limit: 256, inflate:false}), handle);
}
