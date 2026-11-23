import assert from 'node:assert/strict';
import { createServer, type AddressInfo, type Socket } from 'node:net';
import test, { type TestContext } from 'node:test';
import { createClient } from 'redis';
import { cacheConfigured, cacheConnectionOptions } from './redis_connection.js';

test('no credentials: host and port only, exactly like before credentials were honored', () => {
    assert.deepEqual(cacheConnectionOptions({ DRAGONFLY_HOST: 'dragonfly', DRAGONFLY_PORT: '6379' }), { url: 'redis://dragonfly:6379' });
    assert.deepEqual(cacheConnectionOptions({ DRAGONFLY_HOST: '10.10.0.23', DRAGONFLY_PORT: '6379', DRAGONFLY_USERNAME: '', DRAGONFLY_PASSWORD: '' }),
        { url: 'redis://10.10.0.23:6379' });
    assert.deepEqual(cacheConnectionOptions({ DRAGONFLY_HOST: ' redis ', DRAGONFLY_PORT: ' ' }), { url: 'redis://redis:6379' }, 'blank port means 6379');
    assert.deepEqual(cacheConnectionOptions({ DRAGONFLY_HOST: 'fd00::23' }), { url: 'redis://[fd00::23]:6379' });
});

test('credentials stay out of the URL; a password alone authenticates the default user', () => {
    assert.deepEqual(cacheConnectionOptions({ DRAGONFLY_HOST: 'h', DRAGONFLY_PORT: '6379', DRAGONFLY_PASSWORD: 'p@ss:w/rd%' }),
        { url: 'redis://h:6379', username: 'default', password: 'p@ss:w/rd%' });
    assert.deepEqual(cacheConnectionOptions({ DRAGONFLY_HOST: 'h', DRAGONFLY_USERNAME: 'dimabot', DRAGONFLY_PASSWORD: 'secret' }),
        { url: 'redis://h:6379', username: 'dimabot', password: 'secret' });
    assert.deepEqual(cacheConnectionOptions({ DRAGONFLY_HOST: 'h', DRAGONFLY_USERNAME: 'nopass-user' }),
        { url: 'redis://h:6379', username: 'nopass-user' });
});

test('missing host or a bad port fails loudly instead of connecting somewhere unexpected', () => {
    assert.throws(() => cacheConnectionOptions({}), /DRAGONFLY_HOST is not set/);
    assert.throws(() => cacheConnectionOptions({ DRAGONFLY_HOST: '  ' }), /DRAGONFLY_HOST is not set/);
    for (const port of ['0', '65536', '63a', '-1', '6379.5', 'undefined']) {
        assert.throws(() => cacheConnectionOptions({ DRAGONFLY_HOST: 'h', DRAGONFLY_PORT: port }), /DRAGONFLY_PORT/, port);
    }
    for (const host of ['redis://10.10.0.23', '10.10.0.23:6379', 'user@10.10.0.23', 'cache host', '10.10.0.23/0']) {
        assert.throws(() => cacheConnectionOptions({ DRAGONFLY_HOST: host }), /bare host name/, host);
    }
    assert.equal(cacheConfigured({}), false);
    assert.equal(cacheConfigured({ DRAGONFLY_HOST: 'redis' }), true);
});

/** Minimal RESP2 server that records each command and answers +OK / +PONG. */
async function recordingServer(context: TestContext) {
    const commands: string[][] = [];
    const sockets = new Set<Socket>();
    const server = createServer((socket) => {
        sockets.add(socket);
        let buffer = Buffer.alloc(0);
        socket.on('data', (chunk: Buffer) => {
            buffer = Buffer.concat([buffer, chunk]);
            for (;;) {
                const parsed = parseCommand(buffer);
                if (!parsed) break;
                buffer = buffer.subarray(parsed.used);
                commands.push(parsed.args);
                socket.write(parsed.args[0]?.toUpperCase() === 'PING' ? '+PONG\r\n' : '+OK\r\n');
            }
        });
        socket.on('close', () => sockets.delete(socket));
    });
    await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve));
    context.after(() => { for (const socket of sockets) socket.destroy(); server.close(); });
    return { port: (server.address() as AddressInfo).port, commands };
}

function parseCommand(buffer: Buffer): { args: string[]; used: number } | null {
    const line = (from: number) => {
        const end = buffer.indexOf('\r\n', from);
        return end < 0 ? null : { text: buffer.toString('utf8', from, end), next: end + 2 };
    };
    const head = line(0);
    if (!head) return null;
    assert.equal(head.text[0], '*', 'clients send RESP arrays');
    let offset = head.next;
    const args: string[] = [];
    for (let i = 0; i < Number(head.text.slice(1)); i++) {
        const size = line(offset);
        if (!size) return null;
        const length = Number(size.text.slice(1));
        if (buffer.length < size.next + length + 2) return null;
        args.push(buffer.toString('utf8', size.next, size.next + length));
        offset = size.next + length + 2;
    }
    return { args, used: offset };
}

async function handshake(context: TestContext, env: Record<string, string>) {
    const server = await recordingServer(context);
    const client = createClient({ ...cacheConnectionOptions({ DRAGONFLY_HOST: '127.0.0.1', DRAGONFLY_PORT: String(server.port), ...env }),
        socket: { reconnectStrategy: false } });
    client.on('error', () => {});
    await client.connect();
    assert.equal(await client.ping(), 'PONG');
    client.destroy();
    return server.commands.filter((command) => command[0].toUpperCase() !== 'CLIENT');
}

test('node-redis sends no AUTH when credentials are empty', async (context) => {
    assert.deepEqual(await handshake(context, { DRAGONFLY_USERNAME: '', DRAGONFLY_PASSWORD: '' }), [['PING']]);
});

test('node-redis sends AUTH default <password> (never the bare two-argument form) for a password alone', async (context) => {
    // Valkey rejects `AUTH <password>` while its default user has no password; the three-argument form is accepted.
    assert.deepEqual(await handshake(context, { DRAGONFLY_PASSWORD: 'p@ss:w/rd%' }), [['AUTH', 'default', 'p@ss:w/rd%'], ['PING']]);
});

test('node-redis sends AUTH <user> <password> for an ACL user', async (context) => {
    assert.deepEqual(await handshake(context, { DRAGONFLY_USERNAME: 'dimabot', DRAGONFLY_PASSWORD: 'secret' }),
        [['AUTH', 'dimabot', 'secret'], ['PING']]);
});

test('node-redis sends AUTH <user> "" for a named user without a password', async (context) => {
    assert.deepEqual(await handshake(context, { DRAGONFLY_USERNAME: 'nopass-user' }), [['AUTH', 'nopass-user', ''], ['PING']]);
});

test('getDragonflyClient retries after a settings error, and duplicates (pub/sub) authenticate the same way', async (context) => {
    const names = ['DRAGONFLY_HOST', 'DRAGONFLY_PORT', 'DRAGONFLY_USERNAME', 'DRAGONFLY_PASSWORD', 'OBSERVABILITY_DISABLED'] as const;
    const saved = Object.fromEntries(names.map((name) => [name, process.env[name]]));
    context.after(() => { for (const name of names) { if (saved[name] === undefined) delete process.env[name]; else process.env[name] = saved[name]; } });
    for (const name of names) delete process.env[name];
    process.env.OBSERVABILITY_DISABLED = 'true';
    const { getDragonflyClient } = await import('./dragonfly.database.js');
    const quiet = context.mock.method(console, 'error', () => {});
    await assert.rejects(getDragonflyClient('test'), /DRAGONFLY_HOST is not set/);
    await assert.rejects(getDragonflyClient('test'), /DRAGONFLY_HOST is not set/, 'the failed attempt is not cached');
    quiet.mock.restore();
    const server = await recordingServer(context);
    Object.assign(process.env, { DRAGONFLY_HOST: '127.0.0.1', DRAGONFLY_PORT: String(server.port), DRAGONFLY_PASSWORD: 'pw' });
    const client = await getDragonflyClient('test');
    const copy = client.duplicate();
    copy.on('error', () => {});
    await copy.connect();
    assert.equal(await copy.ping(), 'PONG');
    copy.destroy();
    client.destroy();
    assert.deepEqual(server.commands.filter((command) => command[0] === 'AUTH'), [['AUTH', 'default', 'pw'], ['AUTH', 'default', 'pw']]);
});

// Opt-in check against a real, disposable cache server (never production):
//   CACHE_TEST_HOST=127.0.0.1 CACHE_TEST_PORT=<nopass port> [CACHE_TEST_AUTH_PORT=<port> CACHE_TEST_PASSWORD=<pw>]
const live = process.env.CACHE_TEST_HOST && process.env.CACHE_TEST_PORT;
test('real server: a stale password still connects while the default user has no password', { skip: !live }, async () => {
    const env = { DRAGONFLY_HOST: process.env.CACHE_TEST_HOST, DRAGONFLY_PORT: process.env.CACHE_TEST_PORT };
    for (const credentials of [{}, { DRAGONFLY_PASSWORD: 'left-over-password' }]) {
        const client = createClient({ ...cacheConnectionOptions({ ...env, ...credentials }), socket: { reconnectStrategy: false } });
        client.on('error', () => {});
        await client.connect();
        assert.equal(await client.ping(), 'PONG');
        client.destroy();
    }
});
test('real server: password-protected default user accepts the right password only', { skip: !(live && process.env.CACHE_TEST_AUTH_PORT) }, async () => {
    const env = { DRAGONFLY_HOST: process.env.CACHE_TEST_HOST, DRAGONFLY_PORT: process.env.CACHE_TEST_AUTH_PORT };
    const right = createClient({ ...cacheConnectionOptions({ ...env, DRAGONFLY_PASSWORD: process.env.CACHE_TEST_PASSWORD }), socket: { reconnectStrategy: false } });
    right.on('error', () => {});
    await right.connect();
    assert.equal(await right.ping(), 'PONG');
    right.destroy();
    for (const credentials of [{}, { DRAGONFLY_PASSWORD: 'wrong' }]) {
        const wrong = createClient({ ...cacheConnectionOptions({ ...env, ...credentials }), socket: { reconnectStrategy: false } });
        wrong.on('error', () => {});
        await assert.rejects(async () => { await wrong.connect(); await wrong.ping(); }, /NOAUTH|WRONGPASS|Authentication/i);
        if (wrong.isOpen) wrong.destroy();
    }
});
