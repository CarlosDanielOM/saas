import test, { mock } from 'node:test';
import assert from 'node:assert/strict';

import { parse } from './parser.js';
import { createExecutionContext, evaluate } from './evaluator.js';

test('Free requires explicit acceptance before caching persistent variables', async () => {
    const { ast, error } = parse('%(*a 1) %(**a 2) ^(*a) ^(**a)');
    assert.equal(error, undefined);
    const identity = { broadcasterId: 'channel', userId: '101' };
    const defaults = createExecutionContext(identity);
    assert.equal((await evaluate(ast, defaults)).value, 'false false');
    const missing = createExecutionContext({ ...identity, saveChannelVariable: undefined, saveUserVariable: undefined });
    assert.equal((await evaluate(ast, missing)).value, 'false false');
    const accepted = createExecutionContext({ ...identity, saveChannelVariable: async () => true, saveUserVariable: async () => true });
    assert.equal((await evaluate(ast, accepted)).value, 'true true');
    const legacy = createExecutionContext({ ...identity, userPlan: 'premium' });
    assert.equal((await evaluate(ast, legacy)).value, 'true true');
});

test('refused writes and deletes preserve cached values on every plan', async () => {
    const { ast, error } = parse('%(*a) %(**a) %(*a 3) %(**a 4) %(*a) %(**a) %del(*a) %del(**a) %(*a) %(**a)');
    assert.equal(error, undefined);
    for (const userPlan of ['free', 'premium', 'pro'] as const) {
        let reads = 0;
        const context = createExecutionContext({
            broadcasterId: 'channel', userId: '101', userPlan,
            loadChannelVariable: async () => { reads++; return '1'; },
            loadUserVariable: async () => { reads++; return '2'; },
            saveChannelVariable: async () => false,
            saveUserVariable: async () => false,
            deleteChannelVariable: async () => false,
            deleteUserVariable: async () => false,
        });
        assert.equal((await evaluate(ast, context)).value, '1 2 1 2 1 2', userPlan);
        assert.equal(reads, 2, userPlan);
    }
});

test('deleting a persistent channel variable removes the stored value', async () => {
    const stored = new Map([['score', '42']]);
    const makeContext = () => createExecutionContext({
        userPlan: 'premium',
        loadChannelVariable: async name => stored.get(name) ?? '',
        saveChannelVariable: async (name, value) => { stored.set(name, value); },
        deleteChannelVariable: async name => { stored.delete(name); }
    });

    await evaluate(parse('%del(*score)').ast, makeContext());
    const result = await evaluate(parse('^(*score)').ast, makeContext());

    assert.equal(stored.has('score'), false);
    assert.equal(result.value, 'false');
});

mock.module('../../functions/users/get_user_by_login.users.js', { namedExports: {
    getTwitchUserByLogin: async (login: string) => ({ error: false, data: { id: login === 'alice' ? '101' : '102', login } })
} });

test('deleting and editing a selected user array affects only that user', async () => {
    const stored = new Map([
        ['items:101', '["a","b"]'],
        ['items:102', '["x","y"]']
    ]);
    const makeContext = () => createExecutionContext({
        userPlan: 'premium',
        broadcasterId: 'channel',
        userId: 'caller-id',
        userLogin: 'caller',
        loadUserVariable: async (name, userId) => stored.get(`${name}:${userId}`) ?? '',
        saveUserVariable: async (name, value, userId) => { stored.set(`${name}:${userId}`, value); },
        deleteUserVariable: async (name, userId) => { stored.delete(`${name}:${userId}`); }
    });

    await evaluate(parse('%del(**items(bob)[0])').ast, makeContext());
    assert.equal(stored.get('items:102'), '["y"]');
    assert.equal(stored.get('items:101'), '["a","b"]');

    await evaluate(parse('%del(**items(alice))').ast, makeContext());
    assert.equal(stored.has('items:101'), false);
    assert.equal(stored.get('items:102'), '["y"]');
});
