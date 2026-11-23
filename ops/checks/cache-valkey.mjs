// Read-only cache check for api, bot, cron, analytics and dimadb containers. It connects with the service's
// own settings, sends PING, INFO server and CLIENT INFO, and requires the server to be Valkey and the session
// to run as the expected ACL user. It prints host:port, the user name and the server version, never
// credentials; error messages are scrubbed of URL credentials.
//
//   scripts/saas-ops config-apply RUN --check ops/checks/cache-valkey.mjs     (piped into the new container)
//   scripts/saas-ops verify RUN --check ops/checks/cache-valkey.mjs --dependency redis --test-env FILE
//
// Paths are relative to the image's working directory (/app in every image listed above).
import assert from 'node:assert/strict';
import { existsSync } from 'node:fs';
import { createRequire } from 'node:module';
import { join } from 'node:path';
import { pathToFileURL } from 'node:url';

const scrub = (text) => String(text).replace(/([a-z][a-z0-9+.-]*:\/\/)[^\s/@]*@/gi, '$1***@');
const cwd = process.cwd();
const load = async (file) => (existsSync(join(cwd, file)) ? import(pathToFileURL(join(cwd, file)).href) : null);

async function settings() {
    const env = process.env;
    if (env.DRAGONFLY_HOST) { // dimabot: api, bot, cron
        const builder = await load('dist/utils/databases/redis_connection.js');
        // Images from before the shared builder ignore credentials. With an ACL user configured they could not
        // authenticate as intended, so refuse; a lone password is ignored the same way the app ignores it.
        assert(builder || !(env.DRAGONFLY_USERNAME || '').trim(),
            'DRAGONFLY_USERNAME is set but this image predates credential support; deploy credential-aware code first');
        if (!builder && env.DRAGONFLY_PASSWORD) console.log('note: this image ignores DRAGONFLY_PASSWORD and connects without credentials');
        const options = builder ? builder.cacheConnectionOptions() : { url: `redis://${env.DRAGONFLY_HOST}:${env.DRAGONFLY_PORT || 6379}` };
        return [{ name: 'DRAGONFLY_HOST', options, user: options.username || 'default' }];
    }
    const fromUrl = (name, url, normalize) => {
        try { new URL(url); } catch { throw new Error(`${name} is not a valid URL`); }
        const options = { url: normalize ? normalize(url) : url };
        return { name, options, user: decodeURIComponent(new URL(options.url).username) || 'default' };
    };
    if (env.REDIS_URL) { // dima-analytics
        const helper = await load('src/redis-options.mjs');
        return [fromUrl('REDIS_URL', env.REDIS_URL, helper && ((url) => helper.redisOptions(url).url))];
    }
    if (env.DIMADB_REDIS_DRAGONFLY) { // dimadb
        const helper = await load('server/redis-url.mjs');
        return [fromUrl('DIMADB_REDIS_DRAGONFLY', env.DIMADB_REDIS_DRAGONFLY, helper && helper.clientUrl)];
    }
    throw new Error('No cache settings found (DRAGONFLY_HOST, REDIS_URL or DIMADB_REDIS_DRAGONFLY)');
}

async function check({ name, options, user }, createClient) {
    const { hostname, port } = new URL(options.url);
    const where = `${process.env.SAAS_TARGET || 'service'} ${name}=${hostname}:${port || 6379}`;
    const client = createClient({ ...options, socket: { connectTimeout: 3000, reconnectStrategy: false } });
    client.on('error', () => {});
    try {
        await client.connect();
        assert.equal(await client.ping(), 'PONG', `${where}: PING failed`);
        const info = Object.fromEntries((await client.info('server')).split(/\r?\n/)
            .map((line) => line.match(/^([a-z_]+):(.*)$/)).filter(Boolean).map((match) => [match[1], match[2].trim()]));
        const session = String(await client.sendCommand(['CLIENT', 'INFO'])).match(/(?:^| )user=(\S+)/)?.[1] || '?';
        const server = info.server_name || (info.dragonfly_version ? 'dragonfly' : 'redis');
        console.log(`${where} user=${session}: ${server} ${info.valkey_version || info.dragonfly_version || info.redis_version || ''}`.trim());
        assert.equal(server, 'valkey', `${where}: expected the Valkey cache server`);
        assert.equal(session, user, `${where}: authenticated as ${session}, expected ${user}`);
    } finally {
        if (client.isOpen) client.destroy();
    }
}

try {
    const pkg = ['package.json', 'server/package.json'].map((file) => join(cwd, file))
        .find((file) => existsSync(join(file, '..', 'node_modules', 'redis')));
    assert(pkg, 'No redis package found under the working directory');
    const { createClient } = createRequire(pkg)('redis');
    for (const target of await settings()) await check(target, createClient);
} catch (error) {
    // Never print error objects: URL parse errors carry the input, which may hold credentials.
    console.error(`cache-valkey check failed: ${scrub(error?.message ?? error)}`);
    process.exitCode = 1;
}
