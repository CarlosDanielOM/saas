import { createHash, randomBytes, timingSafeEqual } from 'node:crypto';
import { fileURLToPath } from 'node:url';
import express, { type Request, type Response } from 'express';

const root = fileURLToPath(new URL('../review/', import.meta.url));
const cookie = '__Secure-dimafx-review';
const sessionTTL = 2 * 60 * 60 * 1000;
const origin = 'https://dimafx.domdimabot.com';
const policy = [
  "default-src 'none'", "script-src 'self'", "style-src 'self'", "img-src 'self' data:",
  "media-src 'self' blob:", "connect-src 'self'", "frame-ancestors 'none'", "base-uri 'none'", "form-action 'none'"
].join('; ');

// No Twitch or dashboard credentials. This router never proxies API requests.
// Invitations can be reused by a review team. Sessions are independent and
// short-lived. Restarting the process (including invite rotation) revokes all.
export function installReview(app: express.Express) {
  const digest = process.env.DIMAFX_REVIEW_SHA256 || '';
  const expires = Number(process.env.DIMAFX_REVIEW_UNTIL_MS);
  const configured = /^[0-9a-f]{64}$/.test(digest) && Number.isSafeInteger(expires) && expires <= Date.now() + 31 * 86400_000;
  const sessions = new Map<string, number>();
  const router = express.Router({ strict: true });
  app.use('/review', router);
  const options = { httpOnly: true, secure: true, sameSite: 'strict' as const, path: '/review/' };
  function sessionID(req: Request) {
    return req.headers.cookie?.match(/(?:^|;\s*)__Secure-dimafx-review=([a-f0-9]{64})(?:;|$)/)?.[1] || '';
  }
  router.use((req, res, next) => {
    res.set({
      'Cache-Control': 'private, no-store', 'Content-Security-Policy': policy,
      'Referrer-Policy': 'no-referrer', 'X-Content-Type-Options': 'nosniff',
      'X-Frame-Options': 'DENY', 'Cross-Origin-Resource-Policy': 'same-origin',
      'X-Robots-Tag': 'noindex, nofollow, noarchive',
    });
    if (!configured || Date.now() >= expires) return res.sendStatus(404);
    if (req.method === 'POST' && req.headers.origin !== origin) return res.sendStatus(403);
    next();
  });
  const file = (name: string) => (_req: Request, res: Response) => res.sendFile(name, { root, cacheControl: false });
  router.get('/', file('entry.html'));
  router.get('/entry-style', file('entry.css'));
  router.get('/entry-script', file('entry.js'));

  // Reject large or compressed inputs. Never forward a parser error containing
  // request material to Express's default logger.
  const read = express.text({ type: 'text/plain', limit: 64, inflate: false });
  let resetAt = 0, requests = 0;
  router.post('/exchange', (req, res) => {
    const now = Date.now();
    if (now >= resetAt) { resetAt = now + 60_000; requests = 0; }

    read(req, res, error => {
      if (error || typeof req.body !== 'string' || !/^[a-f0-9]{64}$/.test(req.body) ||
          !timingSafeEqual(createHash('sha256').update(req.body).digest(), Buffer.from(digest, 'hex'))) {
        return res.sendStatus(++requests > 120 ? 429 : 403);
      }
      const start = Date.now();
      if (start >= expires) return res.sendStatus(403);
      for (const [id, until] of sessions) if (until <= start) sessions.delete(id);
      sessions.delete(sessionID(req));
      if (sessions.size >= 128) return res.sendStatus(429);
      const id = randomBytes(32).toString('hex');
      const maxAge = Math.min(sessionTTL, expires - start);
      sessions.set(id, start + maxAge);
      res.cookie(cookie, id, { ...options, maxAge }).sendStatus(204);
    });
  });
  router.post('/logout', (req, res) => {
    sessions.delete(sessionID(req));
    res.clearCookie(cookie, options).sendStatus(204);
  });
  router.use((req,res,next) => {
    const id = sessionID(req);
    if ((sessions.get(id) || 0) <= Date.now()) {
      sessions.delete(id);
      return res.sendStatus(401);
    }
    next();
  });
  router.get('/session', (_req,res) => res.sendStatus(204));
  router.get('/portal', file('portal.html'));
  router.get('/script', file('portal.js'));
  router.get('/style', file('portal.css'));
  router.use((_req,res) => res.sendStatus(404));
}
