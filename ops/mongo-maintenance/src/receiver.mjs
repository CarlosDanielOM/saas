// Receiver lifecycle: open and fully verify the spool (key check, decrypt every entry), load the latch and
// counters, and only then listen. Configuration comes from files, never from command arguments.
import path from 'node:path';
import { Spool } from './spool.mjs';
import { AbortLatch, Counters } from './state.mjs';
import { createMaintenanceServer } from './server.mjs';
import { parseMasterKey } from './crypto-box.mjs';
import { readSecretFile } from './fs-atomic.mjs';

const RAM_BACKED = ['/tmp', '/dev/shm', '/run'];

export function configFromEnv(env = process.env) {
    const list = (value) => String(value || '').split(',').map((v) => v.trim()).filter(Boolean);
    const number = (value, fallback) => (value === undefined || value === '' ? fallback : Number(value));
    const [host, port] = String(env.MM_LISTEN || '127.0.0.1:8099').split(/:(?=\d+$)/);
    return {
        host, port: Number(port),
        spoolDir: env.MM_SPOOL_DIR,
        spoolKeyFile: env.MM_SPOOL_KEY_FILE,
        twitchSecretFile: env.MM_TWITCH_SECRET_FILE,
        polarSecretFile: env.MM_POLAR_SECRET_FILE,
        dimafxTokenFile: env.MM_DIMAFX_TOKEN_FILE,
        retryAfterSeconds: number(env.MM_RETRY_AFTER_SECONDS, 120),
        mcpHosts: list(env.MM_MCP_HOSTS || 'mcp.domdimabot.com'),
        corsOrigins: list(env.MM_CORS_ORIGINS || 'https://domdimabot.com,https://www.domdimabot.com'),
        allowRamSpool: env.MM_ALLOW_RAM_SPOOL === '1',
        limits: {
            maxEntries: number(env.MM_MAX_ENTRIES, undefined),
            maxBytes: number(env.MM_MAX_BYTES, undefined),
            minFreeBytes: number(env.MM_MIN_FREE_BYTES, undefined)
        }
    };
}

export async function startReceiver(config, { io, now } = {}) {
    if (!config.spoolDir || !path.isAbsolute(config.spoolDir)) throw new Error('MM_SPOOL_DIR must be an absolute path');
    if (!config.allowRamSpool && RAM_BACKED.some((root) => config.spoolDir === root || config.spoolDir.startsWith(`${root}/`))) {
        throw new Error('The spool must be on disk, not RAM-backed /tmp, /dev/shm or /run');
    }
    if (!Number.isInteger(config.port) || config.port < 0 || config.port > 65535) throw new Error('MM_LISTEN needs host:port');
    if (!Number.isInteger(config.retryAfterSeconds) || config.retryAfterSeconds < 1 || config.retryAfterSeconds > 3600) throw new Error('MM_RETRY_AFTER_SECONDS must be 1 to 3600');
    const ioOpt = io ? { io } : {};
    const [masterKey, twitchSecret, polarSecret, dimafxServiceToken] = await Promise.all([
        readSecretFile(config.spoolKeyFile, 'spool key', ioOpt).then(parseMasterKey),
        readSecretFile(config.twitchSecretFile, 'Twitch EventSub secret', ioOpt),
        readSecretFile(config.polarSecretFile, 'Polar webhook secret', ioOpt),
        readSecretFile(config.dimafxTokenFile, 'DimaFX service token', ioOpt)
    ]);
    const limits = Object.fromEntries(Object.entries(config.limits || {}).filter(([, v]) => v !== undefined));
    const spool = await Spool.open({ dir: config.spoolDir, masterKey, limits, role: 'receiver', ...ioOpt });
    let latch; let counters; let server;
    try {
        latch = await AbortLatch.open(config.spoolDir, ioOpt);
        counters = await Counters.open(config.spoolDir, ioOpt);
        server = createMaintenanceServer({ twitchSecret, polarSecret, dimafxServiceToken, spool, latch, counters,
            retryAfterSeconds: config.retryAfterSeconds, mcpHosts: config.mcpHosts, corsOrigins: config.corsOrigins, now });
        await new Promise((resolve, reject) => {
            server.once('error', reject);
            server.listen(config.port, config.host, () => { server.off('error', reject); resolve(); });
        });
    } catch (error) {
        await counters?.close();
        await spool.close();
        throw error;
    }
    return {
        server, spool, latch, counters,
        address: server.address(),
        async close() {
            await new Promise((resolve) => { server.close(() => resolve()); server.closeAllConnections?.(); });
            await counters.close();
            await spool.close();
        }
    };
}
