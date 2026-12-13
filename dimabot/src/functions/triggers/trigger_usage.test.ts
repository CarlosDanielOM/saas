import assert from 'node:assert/strict';
import { test } from 'node:test';
import { createTriggerUsage, triggerRunSource } from './trigger_usage.js';

type Call = { channel: string; milestone: Record<string, unknown> };
function harness() {
    const calls: Call[] = [];
    const record = ((channel: string, milestone: Record<string, unknown>) => { calls.push({ channel, milestone }); }) as never;
    return { calls, sent: createTriggerUsage(record) };
}
const kinds = (calls: Call[]) => calls.map(c => c.milestone.type === 'module_used' ? 'used' : String(c.milestone.metric));

test('the run source is the chat message or redemption ID, and nothing else from the event', () => {
    assert.equal(triggerRunSource({ message_id: 'a1b2c3d4-0000-4000-8000-000000000001', chatter_user_login: 'ada', message: { text: 'hi' } }), 'chat:a1b2c3d4-0000-4000-8000-000000000001');
    assert.equal(triggerRunSource({ id: 'r-1', redeemed_at: '2026-12-13T10:00:00Z', user_input: 'secret' }), 'redemption:r-1');
    assert.equal(triggerRunSource({ id: 'r-1' }), undefined, 'an id alone (another event) is not a redemption');
    assert.equal(triggerRunSource({ message_id: 'has spaces' }), undefined);
    assert.equal(triggerRunSource({ message_id: 'x'.repeat(101) }), undefined);
    assert.equal(triggerRunSource(undefined), undefined);
    assert.equal(triggerRunSource('text'), undefined);
});

test('the first accepted send of a run counts the run once; every accepted send is one action', () => {
    const { calls, sent } = harness();
    sent('1234', 'chat:m1');
    sent('1234', 'chat:m1');
    sent('1234', 'redemption:r1');
    assert.deepEqual(kinds(calls), ['used', 'activated', 'actions', 'actions', 'used', 'activated', 'actions']);
    assert.ok(calls.every(c => c.channel === '1234'));
    const [used, activated] = calls.map(c => c.milestone);
    assert.deepEqual(used, { type: 'module_used', module: 'triggers', receipt: 'trigger-run:chat:m1' });
    assert.deepEqual(activated, { type: 'module_metric', module: 'triggers', metric: 'activated', value: 1, receipt: 'trigger-run:chat:m1' });
    const actions = calls.filter(c => c.milestone.metric === 'actions').map(c => c.milestone);
    assert.ok(actions.every(a => a.value === 1 && /^trigger-action:[0-9a-f-]{36}$/.test(String(a.receipt))));
    assert.equal(new Set(actions.map(a => a.receipt)).size, actions.length, 'actions never share a receipt');
});

test('sends without a run ID (timers, events) are each their own run', () => {
    const { calls, sent } = harness();
    sent('1234', undefined);
    sent('1234', undefined);
    const runs = calls.filter(c => c.milestone.type === 'module_used').map(c => String(c.milestone.receipt));
    assert.equal(runs.length, 2);
    assert.notEqual(runs[0], runs[1]);
    assert.ok(runs.every(r => /^trigger-run:[0-9a-f-]{36}$/.test(r)));
});

test('no channel records nothing, and a failing recorder never throws', () => {
    const { calls, sent } = harness();
    sent('', 'chat:m1');
    assert.equal(calls.length, 0);
    const failing = createTriggerUsage((() => { throw new Error('growth down'); }) as never);
    assert.doesNotThrow(() => failing('1234', 'chat:m2'));
});
