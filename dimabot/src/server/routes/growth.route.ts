import { mountReplay } from './replay.js';
import express, { type Request, type Response } from 'express';
import cors from 'cors';
import { authMiddleware } from '../../middleware/auth.middleware.js';
import type { AuthRequest } from '../../middleware/types.js';
import { hitRateLimit } from '../../utils/rate_limit.js';
import { acquisition, collectAcquisition, preferencesFor, resolveBroadcaster } from '../../utils/growth/enrollment.js';

export const growthRoute = express.Router();
const allowed = new Set(['https://domdimabot.com', 'https://www.domdimabot.com']);

// Mounted before the general JSON parser and wildcard CORS middleware. No
// credentials or caller-chosen timestamps or identity on the public endpoint.
growthRoute.use((_req, res, next) => { res.set('Cache-Control', 'no-store'); next(); });
growthRoute.use(cors({ origin: (origin, done) => done(null, !!origin && allowed.has(origin)),
    methods: ['GET', 'POST', 'PUT'], allowedHeaders: ['Content-Type', 'Authorization'], maxAge: 86400 }));
mountReplay(growthRoute, allowed);
growthRoute.use(express.json({ limit: 1024, inflate: false }));
growthRoute.post('/acquisition', async (req: Request, res: Response) => {
    if (!allowed.has(req.get('origin') ?? '') || req.get('authorization')) return res.sendStatus(403);
    const input = acquisition(req.body);
    if (!input || Object.keys(req.query).length) return res.sendStatus(400);
    if (req.get('sec-gpc') === '1' || req.get('dnt') === '1') return res.sendStatus(204);
    const ip = req.get('cf-connecting-ip') || req.get('x-forwarded-for')?.split(',')[0].trim() || req.socket.remoteAddress || 'unknown';
    try {
        if (!(await hitRateLimit('growth:landing', ip, 60, 60)).allowed ||
            !(await hitRateLimit('growth:total', 'site', 1000, 60)).allowed) return res.sendStatus(429);
        return res.sendStatus(await collectAcquisition(input) ? 202 : 503);
    } catch { return res.sendStatus(503); }
});

async function preferences(req: AuthRequest, res: Response) {
    if (!req.user?.id) return res.sendStatus(401);
    if (Object.keys(req.query).length || (req.method === 'PUT' && (!req.is('application/json') || !req.body))) return res.sendStatus(400);
    try {
        const owner = await resolveBroadcaster('twitch', req.user.id);
        if (!owner) return res.sendStatus(403);
        const result = await preferencesFor(String(owner._id), req.method === 'PUT' ? req.body : undefined);
        return res.status(result.status).json(result.body);
    } catch { return res.sendStatus(503); }
}
growthRoute.get('/preferences', authMiddleware, preferences);
growthRoute.put('/preferences', authMiddleware, preferences);
growthRoute.use((_req, res) => res.status(404).json({ error: true }));
growthRoute.use((err: { status?: number }, _req: Request, res: Response, _next: express.NextFunction) => {
    const status = err.status === 413 || err.status === 415 ? err.status : 400;
    res.status(status).json({ error: true });
});
