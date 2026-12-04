/**
 * DimaFX server deadlines include the OBS player's startup (capability check + /media/:id/sources lookup), so a slow
 * start doesn't make the server move on while the item is still showing.
 */
import assert from 'node:assert/strict';
import test, { mock } from 'node:test';

process.env.SECRET_KEY ??= 'a'.repeat(32);
mock.module('../functions/users/get_user_by_id.users.js', { namedExports: { getTwitchUserById: async () => ({ error: true, message: '', data: null }) } });
mock.module('../schemas/dimafx_playback.schema.js', { namedExports: { DimafxPlaybackSchema: {
    updateOne: async () => ({ matchedCount: 1, modifiedCount: 1 })
} } });
const { DimafxQueueHandler, PLAYER_STARTUP_MS } = await import('./dimafx_queue.handler.js');
const { START_BUDGET_MS } = await import('../media_optimize/player_budget.js');

interface Internals {
    dispatch(channelID: string, item: Record<string, unknown>): Promise<void>;
    readySockets(channelID: string): Array<{ emit(event: string, body: Record<string, unknown>): void }>;
    publishWidget(channelID: string, item: unknown): void;
    dispatchedTriggerIds: Map<string, string>;
}

const item = (triggerID: string, extra: Record<string, unknown> = {}) => ({ triggerID, channelID: '42', itemID: 'i1', name: 'Sparkle', category: 'gif',
    mediaType: 'image/gif', mediaUrl: `https://api.domdimabot.com/media/0123456789abcdef0123456${triggerID.slice(-1)}?k=x`, volume: 100, durationMs: 0,
    source: 'bits_purchase', enqueuedAt: 0, ...extra });

function harness() {
    const handler = new DimafxQueueHandler();
    const internals = handler as unknown as Internals;
    const plays: Array<{ at: number; triggerID: string }> = [];
    const clock = { now: 0 };
    internals.readySockets = () => [{ emit: (_event, body) => { plays.push({ at: clock.now, triggerID: String(body.triggerID) }); } }];
    internals.publishWidget = () => {};
    return { handler, internals, plays, clock };
}

const flush = async () => { for (let i = 0; i < 5; i += 1) await new Promise((resolve) => setImmediate(resolve)); };

test('the startup allowance covers the player\'s whole start budget (shared constant) plus a margin', () => {
    assert.equal(START_BUDGET_MS, 8_000);
    assert.equal(PLAYER_STARTUP_MS, START_BUDGET_MS + 500);
});

test('two purchases in a row with a slow player start: the second plays only after the first really ended', async (t) => {
    t.mock.timers.enable({ apis: ['setTimeout', 'setInterval'] });
    mock.method(console, 'log', () => {});
    const { handler, internals, plays, clock } = harness();
    const ended: Array<{ at: number; triggerID: string }> = [];
    const advance = async (ms: number) => {
        for (let step = 0; step < ms; step += 100) { clock.now += 100; t.mock.timers.tick(100); await flush(); }
    };

    // Like processNext: one job at a time, each until its ack or deadline.
    const run = (async () => {
        for (const triggerID of ['fx-1', 'fx-2']) {
            internals.dispatchedTriggerIds.set('42', triggerID);
            await internals.dispatch('42', item(triggerID));
            ended.push({ at: clock.now, triggerID });
        }
    })();
    await flush();
    assert.deepEqual(plays, [{ at: 0, triggerID: 'fx-1' }]);

    // Worst case: the player uses nearly its whole 8 s start budget (two stalled copies, then the original starts at
    // 7.9 s), shows the image for 5 s and acks at 12.9 s. The server waits: 5 s + 0.75 s grace + 8.5 s startup.
    await advance(12_800);
    assert.deepEqual(ended, [], 'still showing: the server waits');
    assert(!plays.some((play) => play.triggerID === 'fx-2'));
    await advance(100);
    await handler.handleTriggerEnded('42', 'fx-1');
    await flush();
    assert.deepEqual(ended, [{ at: 12_900, triggerID: 'fx-1' }], 'the ack releases the queue early');
    assert.deepEqual(plays.filter((play) => play.triggerID === 'fx-2'), [{ at: 12_900, triggerID: 'fx-2' }]);

    // The second player never acks: the server moves on 14.25 s after its dispatch.
    await advance(14_200);
    assert.equal(ended.length, 1);
    await advance(100);
    await run;
    assert.deepEqual(ended[1], { at: 12_900 + 14_300, triggerID: 'fx-2' });
});

test('video deadlines keep the allowance after clamping (durations over 120 s)', async (t) => {
    t.mock.timers.enable({ apis: ['setTimeout', 'setInterval'] });
    mock.method(console, 'log', () => {});
    const { internals } = harness();
    let done = false;
    void internals.dispatch('42', item('fx-9', { category: 'video', mediaType: 'video/mp4', durationMs: 600_000 })).then(() => { done = true; });
    await flush();
    t.mock.timers.tick(120_000 + PLAYER_STARTUP_MS - 1);
    await flush();
    assert.equal(done, false);
    t.mock.timers.tick(1);
    await flush();
    assert.equal(done, true);
});
