import test from 'node:test';
import assert from 'node:assert/strict';
import { canSaveAstVariable } from './ast_variable_limits.js';

test('Free counts distinct active names, independently for channel and viewer storage', () => {
    assert.ok(canSaveAstVariable(['a', 'b', 'b'], 'c', false));
    assert.ok(canSaveAstVariable(['a', 'b', 'c'], 'a', false));
    assert.ok(!canSaveAstVariable(['a', 'b', 'c'], 'd', false));
    assert.ok(canSaveAstVariable(['checkin', 'checkin'], 'checkin', true));
    assert.ok(!canSaveAstVariable(['checkin'], 'score', true));
    assert.ok(!canSaveAstVariable(['a', 'b'], 'a', true));
    assert.ok(!canSaveAstVariable(['a', 'b', 'c', 'd'], 'b', false));
});
