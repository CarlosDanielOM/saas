// The independent maintenance receiver: one small Node HTTP server with no dependencies, no database and
// no Valkey. It answers every DomDimaBot hostname while the bot, API and cron are paused or replaced.
import http from 'node:http';
import { maintenancePage } from './page.mjs';
import { createTwitchHandler } from './twitch.mjs';
import { createPolarHandler } from './polar.mjs';
import { createDimafxHandler, isDimafxInternalPath } from './dimafx.mjs';

export const BODY_LIMITS = Object.freeze({ twitch: 1024 * 1024, polar: 1024 * 1024, dimafx: 64 * 1024, other: 16 * 1024 });

class BodyTooLarge extends Error {}
class IncompleteBody extends Error {}

function readBody(req, limit) {
    return new Promise((resolve, reject) => {
        const declared = Number(req.headers['content-length']);
        if (Number.isFinite(declared) && declared > limit) { reject(new BodyTooLarge()); return; }
        const chunks = []; let size = 0; let failed = false;
        req.on('data', (chunk) => {
            if (failed) return;
            size += chunk.length;
            if (size > limit) { failed = true; reject(new BodyTooLarge()); return; }
            chunks.push(chunk);
        });
        req.on('end', () => { if (!failed) resolve(Buffer.concat(chunks)); });
        const incomplete = () => { if (!failed) { failed = true; reject(new IncompleteBody()); } };
        req.on('error', incomplete);
        req.on('close', () => { if (!req.complete) incomplete(); });
    });
}

function hostOf(req) {
    return String(req.headers.host || '').toLowerCase().replace(/:\d+$/, '');
}

export function createMaintenanceServer({
    twitchSecret, polarSecret, dimafxServiceToken, spool, latch, counters,
    retryAfterSeconds = 120, mcpHosts = ['mcp.domdimabot.com'], corsOrigins = [], now
}) {
    const twitch = createTwitchHandler({ secret: twitchSecret, spool, latch, counters, now });
    const polar = createPolarHandler({ secret: polarSecret, spool, latch, counters, now });
    const dimafx = createDimafxHandler({ serviceToken: dimafxServiceToken, spool, latch, counters, retryAfterSeconds });
    const page = maintenancePage();
    const retry = String(retryAfterSeconds);
    const mcp = new Set(mcpHosts.map((h) => h.toLowerCase()));
    const origins = new Set(corsOrigins);

    function cors(req) {
        const origin = req.headers.origin;
        return origin && origins.has(origin) ? { 'access-control-allow-origin': origin, vary: 'Origin' } : {};
    }

    function maintenance(req) {
        const accept = String(req.headers.accept || '');
        if (mcp.has(hostOf(req)) || req.url.startsWith('/mcp')) {
            // Streamable HTTP clients read JSON-RPC errors; id null because the request was not parsed.
            return { status: 503, headers: { 'content-type': 'application/json', 'retry-after': retry, 'cache-control': 'no-store' },
                body: JSON.stringify({ jsonrpc: '2.0', id: null, error: { code: -32000, message: 'DomDimaBot is under planned maintenance. Please retry later.', data: { retryable: true, retryAfterSeconds } } }) };
        }
        if ((req.method === 'GET' || req.method === 'HEAD') && /text\/html/i.test(accept)) {
            return { status: 503, headers: { 'content-type': 'text/html; charset=utf-8', 'retry-after': retry, 'cache-control': 'no-store', 'x-robots-tag': 'noindex', 'content-security-policy': "default-src 'none'; style-src 'unsafe-inline'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'" }, body: page };
        }
        return { status: 503, headers: { 'content-type': 'application/json; charset=utf-8', 'retry-after': retry, 'cache-control': 'no-store', ...cors(req) },
            body: JSON.stringify({ error: true, status: 503, code: 'MAINTENANCE', retryable: true, retryAfterSeconds, message: 'DomDimaBot is under planned maintenance. Please retry later.' }) };
    }

    function send(res, req, response) {
        if (res.headersSent) return;
        const headers = { 'x-dima-maintenance': '1', ...response.headers };
        res.writeHead(response.status, headers);
        res.end(req.method === 'HEAD' ? undefined : response.body);
    }

    async function route(req) {
        const pathname = (req.url || '/').split('?')[0];
        if (pathname === '/__maintenance/health' && req.method === 'GET') {
            if (!spool.healthy) await latch.latch('spool unhealthy');
            const ok = !latch.latched;
            return { status: ok ? 200 : 503, headers: { 'content-type': 'application/json', 'cache-control': 'no-store' }, body: JSON.stringify({ ok, abort: latch.latched }) };
        }
        if (req.method === 'OPTIONS') {
            const allowed = cors(req);
            return { status: 204, headers: { ...allowed, ...(allowed['access-control-allow-origin'] ? { 'access-control-allow-methods': 'GET, POST, PATCH, PUT, DELETE', 'access-control-allow-headers': 'authorization, content-type', 'access-control-max-age': '60' } : {}) }, body: '' };
        }
        const contentType = String(req.headers['content-type'] || '');
        if (req.method === 'POST' && pathname === '/eventsub') {
            return twitch({ headers: req.headers, body: await readBody(req, BODY_LIMITS.twitch), contentType });
        }
        if (req.method === 'POST' && (pathname === '/polar/webhook' || pathname === '/polar/webhook/')) {
            return polar({ headers: req.headers, body: await readBody(req, BODY_LIMITS.polar), contentType });
        }
        if (isDimafxInternalPath(pathname)) {
            const body = ['POST', 'PATCH', 'PUT'].includes(req.method) ? await readBody(req, BODY_LIMITS.dimafx) : Buffer.alloc(0);
            return dimafx({ method: req.method, pathname, headers: req.headers, body });
        }
        // Read and discard any other body, bounded (413 past the limit).
        await readBody(req, BODY_LIMITS.other);
        counters.bump(['http', 'maintenance']);
        return maintenance(req);
    }

    const server = http.createServer((req, res) => {
        route(req).then((response) => send(res, req, response), async (error) => {
            if (error instanceof IncompleteBody) {
                if (!res.destroyed) send(res, req, { status: 400, headers: { connection: 'close' }, body: '' });
                return;
            }
            if (error instanceof BodyTooLarge) {
                counters.bump(['http', 'tooLarge']);
                send(res, req, { status: 413, headers: { connection: 'close' }, body: '' });
                req.destroy();
                return;
            }
            // An unexpected failure on a protected route means a delivery may not be stored: abort the migration.
            const pathname = (req.url || '/').split('?')[0];
            if (pathname === '/eventsub' || pathname === '/polar/webhook' || pathname === '/polar/webhook/' || isDimafxInternalPath(pathname)) {
                counters.bump(['storageFailures']);
                await latch.latch('unexpected receiver error');
            }
            send(res, req, { status: 503, headers: { 'retry-after': retry }, body: '' });
        });
    });
    // No WebSockets during maintenance: overlays, OBS pages and the dashboard reconnect after it.
    server.on('upgrade', (req, socket) => {
        counters.bump(['http', 'websocketRefused']);
        socket.end(`HTTP/1.1 503 Service Unavailable\r\nRetry-After: ${retry}\r\nConnection: close\r\nContent-Length: 0\r\n\r\n`);
    });
    server.headersTimeout = 10_000;
    server.requestTimeout = 15_000;
    server.keepAliveTimeout = 5_000;
    server.maxHeadersCount = 100;
    return server;
}
