import test, { mock } from 'node:test';
import assert from 'node:assert/strict';

import { parse } from './parser.js';
import { createExecutionContext, evaluate } from './evaluator.js';

const lookups: string[] = [];
mock.module('../../functions/users/get_user_by_login.users.js', { namedExports: {
    getTwitchUserByLogin: async (login: string, fresh: boolean, signal: AbortSignal) => {
        lookups.push(login);
        assert.equal(fresh, true);
        assert.ok(signal instanceof AbortSignal);
        if (login === 'mismatch') return { error: false, data: { id: '101', login: 'alice' } };
        if (login === 'missing') return { error: true };
        if (login === 'offline') throw new Error('offline');
        return { error: false, data: { id: login === 'alice' ? '101' : '102', login } };
    }
} });

test('persistent user variables keep selected users separate in one evaluation', async () => {
    const values = new Map([
        ['score:101', 'AliceValue'],
        ['score:102', 'BobValue']
    ]);
    const reads: string[] = [];
    const context = createExecutionContext({
        broadcasterId: 'channel',
        userId: 'caller-id',
        userLogin: 'caller',
        userPlan: 'premium',
        loadUserVariable: async (name, userId) => {
            const key = `${name}:${userId}`;
            reads.push(key);
            return values.get(key) ?? '';
        },
        saveUserVariable: async (name, value, userId) => {
            values.set(`${name}:${userId}`, value);
        }
    });

    const source = '%(**score(alice)) %(**score(bob)) %(**score(alice) 7) %(**score(alice)) %(**score(bob))';
    const { ast, error } = parse(source);
    assert.equal(error, undefined);
    const result = await evaluate(ast, context);

    assert.equal(result.value, 'AliceValue BobValue 7 BobValue');
    assert.equal(values.get('score:101'), '7');
    assert.equal(values.get('score:102'), 'BobValue');
    assert.deepEqual(lookups, ['alice', 'bob']);
    assert.deepEqual(reads, ['score:101', 'score:102']);
});

test('invalid selectors and failed lookups never reach either store or fall back to self', async () => {
    lookups.length = 0;
    const context = createExecutionContext({
        broadcasterId: 'channel', userId: '101', userLogin: 'alice', userPlan: 'premium',
        loadUserVariable: async () => assert.fail('unexpected read'),
        saveUserVariable: async () => assert.fail('unexpected write'),
        deleteUserVariable: async () => assert.fail('unexpected delete')
    });
    for (const login of ['@', '@@alice', 'alice-bob', 'alice.bob', 'alice bob', '%(unset)', 'mismatch', 'missing', 'offline']) {
        const source = `%(**x(${login}) 1) %(##x(${login})[] 2) %del(**x(${login})) %del(##x(${login}))`
            + ` %(**x(${login})) %(##x(${login})[0]) ^(**x(${login})) ^(##x(${login})[])`;
        const { ast, error } = parse(source);
        assert.equal(error, undefined);
        assert.equal((await evaluate(ast, context)).value, 'false false', login);
    }
    assert.equal(context.userCommandVariables.size, 0);
    assert.deepEqual(lookups, ['mismatch', 'missing', 'offline']);
});
