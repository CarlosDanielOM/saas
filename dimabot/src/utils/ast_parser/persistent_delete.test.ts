import test, { mock } from 'node:test';
import assert from 'node:assert/strict';

import { parse } from './parser.js';
import { createExecutionContext, evaluate } from './evaluator.js';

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
