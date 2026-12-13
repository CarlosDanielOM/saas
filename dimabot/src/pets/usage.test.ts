import assert from 'node:assert/strict';
import { test } from 'node:test';
import { PET_FLUSHES_PER_SWEEP, PET_SESSION_GRACE_MS, PET_USAGE_WINDOW_MS, createPetUsage, recordPetInteraction } from './usage.js';

type Call = { channel: string; milestone: Record<string, unknown> };
function harness() {
    const calls: Call[] = [];
    const clock = { now: 5_000_000 };
    const pending = new Map<number, { at: number; fn: () => void }>();
    let next = 0;
    const timers = { set: (fn: () => void, ms: number) => { pending.set(++next, { at: clock.now + ms, fn }); return next; }, clear: (id: unknown) => { pending.delete(id as number); } };
    const advance = (ms: number) => {
        clock.now += ms;
        for (const [id, timer] of [...pending]) if (timer.at <= clock.now) { pending.delete(id); timer.fn(); }
    };
    const record = ((channel: string, milestone: Record<string, unknown>) => { calls.push({ channel, milestone }); }) as never;
    return { calls, clock, advance, pending, usage: createPetUsage(record, () => clock.now, timers) };
}
const metric = (calls: Call[], name: string) => calls.filter(c => c.milestone.metric === name).map(c => c.milestone);

test('only a reply heard to its end is an interaction, keyed by the request', () => {
    const calls: Call[] = [];
    const record = ((channel: string, milestone: Record<string, unknown>) => { calls.push({ channel, milestone }); }) as never;
    recordPetInteraction({ _id: 'req-1', channelId: '1234', playbackStarted: true }, 'completed', record);
    recordPetInteraction({ _id: 'req-2', channelId: '1234', playbackStarted: false }, 'completed', record);
    recordPetInteraction({ _id: 'req-3', channelId: '1234', playbackStarted: true }, 'cancelled', record);
    recordPetInteraction({ _id: 'req-4', channelId: '1234', playbackStarted: true }, 'failed', record);
    recordPetInteraction({ _id: 'req-5', playbackStarted: true }, 'completed', record);
    assert.deepEqual(calls, [
        { channel: '1234', milestone: { type: 'module_used', module: 'pets', receipt: 'pet-request:req-1' } },
        { channel: '1234', milestone: { type: 'module_metric', module: 'pets', metric: 'interactions', value: 1, receipt: 'pet-request:req-1' } },
    ]);
    assert.doesNotThrow(() => recordPetInteraction({ _id: 'r', channelId: '1', playbackStarted: true }, 'completed', (() => { throw new Error('down'); }) as never));
});

test('players of one pet share a session; a short gap keeps it and is not counted', () => {
    const { calls, advance, usage } = harness();
    usage.connected('owner', '1234');
    usage.connected('owner', '1234');
    assert.equal(metric(calls, 'sessions').length, 1);
    advance(30_000); usage.disconnected('owner');
    advance(30_000); usage.disconnected('owner');
    advance(PET_SESSION_GRACE_MS - 1); usage.connected('owner', '1234');
    advance(10_000); usage.endAll();
    assert.equal(metric(calls, 'sessions').length, 1, 'the reconnect inside the grace period is the same session');
    assert.deepEqual(metric(calls, 'active_seconds').map(m => m.value), [70], '60 s + 10 s connected; the gap is left out');
    assert.equal(usage.size(), 0);
});

test('a session ends after the grace period; the next player starts a new one', () => {
    const { calls, advance, pending, usage } = harness();
    usage.connected('owner', '1234');
    advance(20_000); usage.disconnected('owner');
    advance(PET_SESSION_GRACE_MS);
    assert.equal(usage.size(), 0); assert.equal(pending.size, 0);
    assert.deepEqual(metric(calls, 'active_seconds').map(m => m.value), [20]);
    usage.connected('owner', '1234');
    const sessions = metric(calls, 'sessions');
    assert.equal(sessions.length, 2);
    assert.notEqual(sessions[0].receipt, sessions[1].receipt);
    assert.ok(sessions.every(s => s.value === 1 && /^pet-session:[0-9a-f-]{36}$/.test(String(s.receipt))));
    usage.disconnected('owner'); usage.disconnected('owner');
    assert.equal(pending.size, 1, 'extra disconnects never go below zero players');
});

test('connected time goes out per hour window, bounded per sweep', () => {
    const { calls, advance, usage } = harness();
    for (let i = 0; i < PET_FLUSHES_PER_SWEEP + 3; i++) usage.connected(`owner${i}`, `${1000 + i}`);
    advance(PET_USAGE_WINDOW_MS); usage.sweep();
    assert.equal(metric(calls, 'active_seconds').length, PET_FLUSHES_PER_SWEEP);
    advance(15_000); usage.sweep();
    const seconds = metric(calls, 'active_seconds');
    assert.equal(seconds.length, PET_FLUSHES_PER_SWEEP + 3);
    assert.equal(new Set(seconds.map(s => s.receipt)).size, seconds.length);
    assert.ok(seconds.every(s => s.value === 3600 || s.value === 3615));
});
