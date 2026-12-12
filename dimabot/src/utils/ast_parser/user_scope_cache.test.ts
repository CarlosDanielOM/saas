import test, { mock } from 'node:test';
import assert from 'node:assert/strict';

import { parse } from './parser.js';

const stored = new Map<string, string>();
mock.module('../databases/dragonfly.database.js', {
    namedExports: {
        getDragonflyClient: async () => ({
            get: async (key: string) => stored.get(key) ?? null,
            set: async (key: string, value: string, options: unknown) => {
                assert.deepEqual(options, { EX: 86400 });
                stored.set(key, value);
            },
            exists: async (key: string) => Number(stored.has(key)),
            del: async (key: string) => stored.delete(key)
        })
    }
});
mock.module('../header.js', { namedExports: { getTwitchAppHeader: async () => ({}) } });

const { createExecutionContext, evaluate } = await import('./evaluator.js');

test('one fresh Helix lookup per execution resolves both stores, including after login reuse', async (t) => {
    const lookups: string[] = [];
    let owner = '101';
    t.mock.method(globalThis, 'fetch', async (url: string, options: RequestInit) => {
        const login = new URL(url).searchParams.get('login')!;
        lookups.push(login);
        assert.ok(options.signal instanceof AbortSignal);
        return Response.json({ data: [{ login, id: owner }] });
    });
    const run = async (source: string, userId = '100', userLogin = 'caller') => {
        const context = createExecutionContext({
            broadcasterId: 'channel', userId, userLogin, userPlan: 'premium',
            loadUserVariable: async (_name, id) => id
        });
        const { ast, error } = parse(source);
        assert.equal(error, undefined);
        return (await evaluate(ast, context)).value;
    };
    const prefix = 'twitch:channel:variable:score:';
    stored.set(prefix + 'login:alice', 'legacy');
    assert.equal(await run('%(##score 3) %(##score(@Alice)[] 7) %(##score(alice)[] 8) %(##score(caller)) %(**score(ALICE))'), '3 101');
    assert.deepEqual(lookups, ['alice']);
    assert.equal(stored.get(prefix + 'id:100'), '3');
    assert.equal(stored.get(prefix + 'id:101'), '["7","8"]');
    assert.equal(await run('%(##score[0]) ^(##score(@renamed)[1])', '101', 'renamed'), '7 true');
    assert.deepEqual(lookups, ['alice']);
    owner = '102';
    assert.equal(await run('^(##score(alice)) %(**score(alice))'), 'false 102');
    assert.deepEqual(lookups, ['alice', 'alice']);
    assert.equal(await run('%del(##score(renamed)[0]) %(##score[0]) %del(##score) ^(##score)', '101', 'renamed'), '8 false');
    assert.deepEqual([...stored], [[prefix + 'login:alice', 'legacy'], [prefix + 'id:100', '3']]);
});
