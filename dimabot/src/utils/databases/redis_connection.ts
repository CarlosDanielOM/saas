/**
 * Connection settings for the shared cache server (Valkey since 2026-11; Dragonfly before).
 *
 * The environment names keep their historical `DRAGONFLY_` prefix on purpose: every service's
 * `.env`, test fixture and operator note uses them. Every client in this package builds its
 * options here so a host, port or credential change reaches all of them at once.
 */
export interface CacheConnectionEnv {
    DRAGONFLY_HOST?: string;
    DRAGONFLY_PORT?: string;
    DRAGONFLY_USERNAME?: string;
    DRAGONFLY_PASSWORD?: string;
}

export interface CacheConnectionOptions {
    url: string;
    username?: string;
    password?: string;
}

export const DEFAULT_CACHE_PORT = 6379;

/**
 * Builds `{ url, username?, password? }` for node-redis `createClient`.
 *
 * - Host is required; port defaults to 6379 when unset or blank.
 * - Credentials stay out of the URL (no percent-encoding pitfalls, nothing secret in a URL string).
 * - Empty username/password mean "no credentials", exactly like before credentials were honored.
 * - A password without a username authenticates the `default` ACL user. node-redis would otherwise
 *   send the legacy `AUTH <password>`, which Valkey/Redis reject while the default user has no
 *   password ("AUTH <password> called without any password configured"), whereas
 *   `AUTH default <password>` is accepted there and means the same thing once a password is set.
 */
export function cacheConnectionOptions(env: CacheConnectionEnv = process.env): CacheConnectionOptions {
    const host = (env.DRAGONFLY_HOST ?? '').trim();
    if (!host) throw new Error('DRAGONFLY_HOST is not set; point it at the cache server (Valkey) host');
    // A bare host name or IP only: a scheme, user, path or `host:port` here would build a wrong URL.
    if (/[/@\s]/.test(host) || (host.split(':').length === 2 && !host.startsWith('['))) {
        throw new Error('DRAGONFLY_HOST must be a bare host name or IP address; put the port in DRAGONFLY_PORT');
    }
    const rawPort = (env.DRAGONFLY_PORT ?? '').trim() || String(DEFAULT_CACHE_PORT);
    const port = Number(rawPort);
    if (!/^\d{1,5}$/.test(rawPort) || port < 1 || port > 65535) {
        throw new Error('DRAGONFLY_PORT must be a TCP port from 1 to 65535');
    }
    // Bare IPv6 addresses need brackets inside a URL.
    const urlHost = host.includes(':') && !host.startsWith('[') ? `[${host}]` : host;
    const options: CacheConnectionOptions = { url: `redis://${urlHost}:${port}` };
    const username = (env.DRAGONFLY_USERNAME ?? '').trim();
    const password = env.DRAGONFLY_PASSWORD ?? '';
    if (password) {
        options.username = username || 'default';
        options.password = password;
    } else if (username) {
        // A named ACL user without a password (`nopass`); node-redis sends `AUTH <user> ""`.
        options.username = username;
    }
    return options;
}

/** True when the environment names a cache host at all (telemetry stays off without one). */
export function cacheConfigured(env: CacheConnectionEnv = process.env): boolean {
    return Boolean((env.DRAGONFLY_HOST ?? '').trim());
}

