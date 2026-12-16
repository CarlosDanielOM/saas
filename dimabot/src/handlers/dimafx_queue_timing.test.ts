/**
 * DimaFX server deadlines include the OBS player's startup (capability check + /media/:id/sources lookup), so a slow
 * start doesn't make the server move on while the item is still showing. A missed deadline is uncertain delivery: the
 * dispatch rejects (the queue makes the purchase good) and the players are told to stop.
 */
import assert from 'node:assert/strict';
import test, { mock } from 'node:test';

process.env.SECRET_KEY ??= 'a'.repeat(32);
mock.module('../functions/users/get_user_by_id.users.js', { namedExports: { getTwitchUserById: async () => ({ error: true, message: '', data: null }) } });
mock.module('../schemas/dimafx_playback.schema.js', { namedExports: { DimafxQueueGateSchema: {}, DimafxFreePaceSchema: {}, DimafxModerationCacheSchema: {}, DimafxRequestLimitSchema: {}, DimafxPlaybackSchema: {
    updateOne: async () => ({ matchedCount: 1, modifiedCount: 1 }),
    // The job is still playing (not removed by the broadcaster) whenever the dispatch looks.
    findOne: () => ({ lean: async () => ({ state: 'playing' }) }),
} } });
const { DimafxQueueHandler, SOURCES_PLAYER_STARTUP_MS, PLAIN_PLAYER_STARTUP_MS, playerStartupMs } = await import('./dimafx_queue.handler.js');
const { START_BUDGET_MS } = await import('../media_optimize/player_budget.js');

interface Internals {
    dispatch(channelID: string, item: Record<string, unknown>): Promise<void>;
    readySockets(channelID: string, requireCaptions?: boolean): Array<{ id: string; emit(event: string, body: Record<string, unknown>): void }>;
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
    const stops: Array<{ at: number; triggerID: string }> = [];
    internals.readySockets = () => [{ id: 'fixture-socket', emit: (event, body) => {
        (event === 'dimafx-play' ? plays : stops).push({ at: clock.now, triggerID: String(body.triggerID) });
    } }];
    internals.publishWidget = () => {};
    return { handler, internals, plays, stops, clock };
}

const flush = async () => { for (let i = 0; i < 5; i += 1) await new Promise((resolve) => setImmediate(resolve)); };
const TIMED_OUT = /acknowledgement timed out/;

test('the startup allowance covers the player\'s whole start budget (shared constant) plus a margin', () => {
    assert.equal(START_BUDGET_MS, 8_000);
    assert.equal(SOURCES_PLAYER_STARTUP_MS, START_BUDGET_MS + 500);
    assert.equal(PLAIN_PLAYER_STARTUP_MS, 2_500);
});

test('only /media/:id images and videos (the links the player looks up at /sources) get the start-budget allowance', () => {
    const media = 'https://api.domdimabot.com/media/0123456789abcdef01234567?k=x';
    assert.equal(playerStartupMs(media, 'video/mp4'), SOURCES_PLAYER_STARTUP_MS);
    assert.equal(playerStartupMs(media, 'image/gif'), SOURCES_PLAYER_STARTUP_MS);
    assert.equal(playerStartupMs(media, 'audio/mpeg'), PLAIN_PLAYER_STARTUP_MS, 'audio is never looked up');
    assert.equal(playerStartupMs('https://api.domdimabot.com/speech/audio/42/fx-1', 'audio/mpeg'), PLAIN_PLAYER_STARTUP_MS, 'TTS');
    assert.equal(playerStartupMs('https://s3.invalid/c/clip.mp4', 'video/mp4'), PLAIN_PLAYER_STARTUP_MS, 'other links');
    assert.equal(playerStartupMs(undefined, 'video/mp4'), PLAIN_PLAYER_STARTUP_MS);
});

test('a plain item (audio or another link) keeps the 2.5 s allowance', async (t) => {
    t.mock.timers.enable({ apis: ['setTimeout', 'setInterval'] });
    mock.method(console, 'log', () => {});
    for (const extra of [{ category: 'audio', mediaType: 'audio/mpeg', durationMs: 3_000 },
        { category: 'video', mediaType: 'video/mp4', durationMs: 3_000, mediaUrl: 'https://s3.invalid/c/clip.mp4' }]) {
        const { internals, stops } = harness();
        let failure: Error | null = null;
        void internals.dispatch('42', item('fx-7', extra)).then(() => assert.fail('a missing ack is never a success'), (error: Error) => { failure = error; });
        await flush();
        t.mock.timers.tick(3_000 + 750 + PLAIN_PLAYER_STARTUP_MS - 1);
        await flush();
        assert.equal(failure, null, `${extra.mediaType}: still waiting`);
        assert.equal(stops.length, 0);
        t.mock.timers.tick(1);
        await flush();
        assert.match(String(failure), TIMED_OUT, `${extra.mediaType}: 3 s + 0.75 s grace + 2.5 s`);
        assert.deepEqual(stops.map(stop => stop.triggerID), ['fx-7'], 'the players are told to stop the uncertain item');
    }
});

test('two purchases in a row with a slow player start: the second plays only after the first really ended', async (t) => {
    t.mock.timers.enable({ apis: ['setTimeout', 'setInterval'] });
    mock.method(console, 'log', () => {});
    const { handler, internals, plays, clock } = harness();
    const ended: Array<{ at: number; triggerID: string; timedOut: boolean }> = [];
    const advance = async (ms: number) => {
        for (let step = 0; step < ms; step += 100) { clock.now += 100; t.mock.timers.tick(100); await flush(); }
    };

    // Like processNext: one job at a time, each until its ack or deadline.
    const run = (async () => {
        for (const triggerID of ['fx-1', 'fx-2']) {
            internals.dispatchedTriggerIds.set('42', triggerID);
            const timedOut = await internals.dispatch('42', item(triggerID)).then(() => false, (error: Error) => TIMED_OUT.test(error.message));
            ended.push({ at: clock.now, triggerID, timedOut });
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
    assert.deepEqual(ended, [{ at: 12_900, triggerID: 'fx-1', timedOut: false }], 'the ack releases the queue early');
    assert.deepEqual(plays.filter((play) => play.triggerID === 'fx-2'), [{ at: 12_900, triggerID: 'fx-2' }]);

    // The second player never acks: the server moves on 14.25 s after its dispatch.
    await advance(14_200);
    assert.equal(ended.length, 1);
    await advance(100);
    await run;
    assert.deepEqual(ended[1], { at: 12_900 + 14_300, triggerID: 'fx-2', timedOut: true });
});

test('video deadlines keep the allowance after clamping (durations over 120 s)', async (t) => {
    t.mock.timers.enable({ apis: ['setTimeout', 'setInterval'] });
    mock.method(console, 'log', () => {});
    const { internals } = harness();
    let settled = false;
    void internals.dispatch('42', item('fx-9', { category: 'video', mediaType: 'video/mp4', durationMs: 600_000 })).catch(() => {}).finally(() => { settled = true; });
    await flush();
    t.mock.timers.tick(120_000 + SOURCES_PLAYER_STARTUP_MS - 1);
    await flush();
    assert.equal(settled, false);
    t.mock.timers.tick(1);
    await flush();
    assert.equal(settled, true);
});
