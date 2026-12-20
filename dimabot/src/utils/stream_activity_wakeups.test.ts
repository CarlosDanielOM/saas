import assert from 'node:assert/strict';
import { EventEmitter } from 'node:events';
import test, { type TestContext } from 'node:test';
import type { RedisClientOptions } from 'redis';
import { STREAM_ACTIVITY_WAKE, StreamActivityWakeups } from './stream_activity_wakeups.js';

const turn = () => new Promise<void>((resolve) => setImmediate(resolve));

class FakeClient extends EventEmitter {
    publications: [string, string][] = [];
    destroys = 0;
    publishing: () => Promise<unknown> = async () => undefined;
    async connect() { return undefined; }
    publish(channel: string, message: string) {
        this.publications.push([channel, message]);
        return this.publishing();
    }
    destroy() { this.destroys++; }
}

function harness(context: TestContext, env: Record<string, string | undefined>, configure = (_client: FakeClient) => {}) {
    context.mock.timers.enable({ apis: ['setTimeout'] });
    const names = ['DRAGONFLY_HOST', 'DRAGONFLY_PORT', 'DRAGONFLY_PASSWORD', 'DRAGONFLY_USERNAME', 'DOMAIN_EVENTS_WAKEUPS_ENABLED'] as const;
    const previous = Object.fromEntries(names.map(name => [name, process.env[name]]));
    for (const name of names) {
        if (env[name] === undefined) delete process.env[name];
        else process.env[name] = env[name];
    }
    const clients: FakeClient[] = [];
    const policies: RedisClientOptions[] = [];
    const wakeups = new StreamActivityWakeups((options) => {
        policies.push(options);
        const client = new FakeClient();
        configure(client);
        clients.push(client);
        return client;
    });
    context.after(() => {
        wakeups.stop();
        for (const name of names) {
            if (previous[name] === undefined) delete process.env[name];
            else process.env[name] = previous[name];
        }
    });
    return { wakeups, clients, policies };
}

test('a capture hint is deferred, coalesced and published as the fixed payload', async (context) => {
    const publish = Promise.withResolvers<void>();
    const h = harness(context, { DRAGONFLY_HOST: 'cache.test', DRAGONFLY_PORT: '6380' }, (client) => { client.publishing = () => publish.promise; });
    for (let i = 0; i < 1000; i++) h.wakeups.notify();
    assert.equal(h.clients.length, 0, 'no client work on the capture call stack');
    await turn();
    await turn();
    assert.equal(h.clients.length, 1);
    assert.equal(h.policies[0].url, 'redis://cache.test:6380');
    assert.deepEqual(h.policies[0].socket, { connectTimeout: 500, reconnectStrategy: false });
    assert.equal(h.policies[0].disableOfflineQueue, true);
    assert.deepEqual(h.clients[0].publications, [[STREAM_ACTIVITY_WAKE, '1']]);
    for (let i = 0; i < 1000; i++) h.wakeups.notify();
    await turn();
    assert.equal(h.clients[0].publications.length, 1, 'one command in flight');
    publish.resolve();
    await turn();
    await turn();
    assert.deepEqual(h.clients[0].publications, [[STREAM_ACTIVITY_WAKE, '1'], [STREAM_ACTIVITY_WAKE, '1']], 'one coalesced follow-up');
});

test('a failed publish drops the hint and cools down', async (context) => {
    const h = harness(context, { DRAGONFLY_HOST: 'cache.test' }, (client) => { client.publishing = async () => { throw new Error('cache down'); }; });
    h.wakeups.notify();
    await turn();
    await turn();
    await turn();
    assert.equal(h.clients[0].destroys, 1);
    for (let i = 0; i < 100; i++) h.wakeups.notify();
    await turn();
    assert.equal(h.clients.length, 1, 'no reconnect during the cooldown');
    context.mock.timers.tick(1000);
    await turn();
    assert.equal(h.clients.length, 1, 'dropped hints are not retried');
});

for (const [name, env] of [['no cache', {}], ['the shared switch off', { DRAGONFLY_HOST: 'cache.test', DOMAIN_EVENTS_WAKEUPS_ENABLED: 'false' }]] as const) {
    test(`${name} sends nothing`, async (context) => {
        const h = harness(context, env);
        h.wakeups.notify();
        await turn();
        await turn();
        assert.equal(h.clients.length, 0);
    });
}
