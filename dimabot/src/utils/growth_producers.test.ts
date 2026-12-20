import assert from 'node:assert/strict';
import test, { mock } from 'node:test';
import { createGrowthIds, serializeEvent, STREAM_OBSERVED_MAX_AGE_MS, STREAM_OBSERVED_MAX_SKEW_MS, type GrowthEvent } from './growth/events.js';
import type { OnlineEnvelope } from './growth_producers.js';

type Milestone = Record<string, unknown>;
const calls: Array<[string, Milestone]> = [];
const platforms: unknown[] = [];
let mode: 'ok' | 'throw' | 'reject' = 'ok';
mock.module('./growth/enrollment.js', { namedExports: { recordChannel: (channel: string, milestone: Milestone, platform?: unknown) => {
    if (mode === 'throw') throw new Error('growth unavailable');
    if (mode === 'reject') return Promise.reject(new Error('growth unavailable'));
    calls.push([channel, milestone]);
    platforms.push(platform);
    return Promise.resolve();
} } });
const growth = await import('./growth_producers.js');
const take = () => calls.splice(0);

// The parent's attribution step, reduced to what it adds: refs, scope and the prefixed event ID.
const ids = createGrowthIds('fixture-hmac-'.repeat(3));
function wire(channel: string, milestone: Milestone) {
    const { receipt, streamId, occurredAt, ...details } = milestone;
    const base = { event_id: 'a'.repeat(32), occurred_at: (occurredAt as Date | undefined) ?? new Date(), platform: 'twitch',
        channel_ref: ids.channelRef('twitch', channel), scope: 'authorized' };
    if (details.type === 'stream_ended') {
        ids.streamEndedEventId('twitch', channel, streamId as string);
        return serializeEvent({ ...base, type: 'stream_ended', stream_seconds: details.stream_seconds,
            stream_ref: ids.streamRef('twitch', channel, streamId as string) } as unknown as GrowthEvent);
    }
    const prefix = details.type === 'module_metric' ? `${details.module}/${details.metric}` : String(details.module);
    ids.eventId({ type: details.type as 'module_used', platform: 'twitch', channelId: channel, receipt: `${prefix}/${receipt}` });
    return serializeEvent({ ...base, ...details } as unknown as GrowthEvent);
}

test('receipts are clean, bounded identifiers', () => {
    assert.equal(growth.growthReceipt('abc', 12), 'abc/12');
    for (const bad of [[''], [null], ['a\nb'], [' a'], ['x'.repeat(401)], ['ok', undefined]]) assert.equal(growth.growthReceipt(...bad), null);
});

test('command kind separates shipped commands from the channel\'s own', () => {
    assert.equal(growth.commandKind({ reserved: true, func: 'anything' }), 'built_in');
    assert.equal(growth.commandKind({ reserved: false, func: 'shoutout' }), 'built_in');
    assert.equal(growth.commandKind({ reserved: false, func: 'game' }), 'built_in');
    assert.equal(growth.commandKind({ reserved: false, func: 'custom' }), 'custom');
    assert.equal(growth.commandKind({ reserved: false, func: 'discord' }), 'custom');
    assert.equal(growth.commandKind(null), 'custom');
    const event = wire('55', { type: 'module_used', module: 'commands', receipt: 'msg-1', command_kind: growth.commandKind({ func: 'discord' }) });
    assert.equal(event.command_kind, 'custom');
});

test('creation is unique per object and activations have independent receipts', () => {
    growth.recordCommandCreated('55', { toString: () => '65f000000000000000000001' });
    growth.recordCommandEnabled('55', '65f000000000000000000001');
    growth.recordTimerActive('55', '65f000000000000000000002');
    growth.recordCommandCreated('55', undefined);
    growth.recordTimerActive('', 'id');
    const sent = take();
    assert.deepEqual(sent.map(([, m]) => [m.module, m.metric, m.value, String(m.receipt).split('/')[0]]), [
        ['commands', 'created', 1, '65f000000000000000000001'],
        ['commands', 'enabled', 1, '65f000000000000000000001'],
        ['timers', 'active', 1, '65f000000000000000000002'],
    ]);
    for (const [channel, milestone] of sent) assert.equal(wire(channel, milestone).value, 1);
    growth.recordCommandEnabled('55', '65f000000000000000000001');
    growth.recordTimerActive('55', '65f000000000000000000002');
    const again = take();
    assert.notEqual(again[0][1].receipt, sent[1][1].receipt);
    assert.notEqual(again[1][1].receipt, sent[2][1].receipt);
});

test('distinct timer deliveries in the same minute have distinct stable receipts', () => {
    const firedAt = Date.UTC(2026, 11, 13, 20, 15, 42);
    growth.recordTimerDelivered('55', 'timer-1', firedAt);
    growth.recordTimerDelivered('55', 'timer-1', firedAt + 5_000);
    growth.recordTimerDelivered('55', 'timer-1', Number.NaN);
    const sent = take();
    assert.equal(sent.length, 2);
    assert.notEqual(sent[0][1].receipt, sent[1][1].receipt);
    growth.recordTimerDelivered('55', 'timer-1', firedAt);
    assert.deepEqual(take()[0], sent[0]);
    assert.equal((sent[0][1].occurredAt as Date).getTime(), firedAt);
    assert.equal(wire(...sent[0]).module, 'timers');
});

test('moderation is classified and only applied actions are sent', () => {
    assert.equal(growth.spamProtectionReason({ spam: 0.2, ads: 0.93, self_promotion: 0.4, safe: 0.05, violation: 0.93 }), 'ads');
    assert.equal(growth.spamProtectionReason({ ads: 0.99, standard_safe: 0.96, sexual_solicitation: 0.9, solicitation_safe: 0.1, violation: 0.9, safe: 0.1 }), 'other');
    assert.equal(growth.spamProtectionReason({ ads: 0.9, standard_safe: 0.1, sexual_solicitation: 0.9, solicitation_safe: 0.1, violation: 0.9, safe: 0.1 }), 'ads');
    assert.equal(growth.spamProtectionReason({ violation: 0.9 }), 'spam');
    assert.equal(growth.spamProtectionReason(null), 'spam');
    assert.equal(growth.moderationRuleReason('emote_spam'), 'spam');
    for (const type of ['caps', 'links', 'blacklist']) assert.equal(growth.moderationRuleReason(type), 'rule');
    assert.equal(growth.moderationApplied('timeout', 60), 'timeout');
    assert.equal(growth.moderationApplied('timeout', 0), 'ban');
    assert.equal(growth.moderationApplied('ban'), 'ban');
    assert.equal(growth.moderationApplied('delete'), 'message_deleted');
    assert.equal(growth.moderationApplied('warn'), null);
    assert.equal(growth.moderationApplied('off'), null);

    growth.recordModerationApplied('55', { action: 'ban', reason: 'follow_bot', initiator: 'automatic', receipt: 'f'.repeat(64), occurredAt: new Date() });
    growth.recordModerationApplied('55', { action: 'message_deleted', reason: 'rule', initiator: 'automatic', receipt: growth.growthReceipt('msg-1', 'rule-1') });
    growth.recordModerationApplied('55', { action: 'timeout', reason: 'spam', initiator: 'automatic', receipt: null });
    const sent = take();
    assert.equal(sent.length, 2);
    for (const [channel, milestone] of sent) {
        const event = wire(channel, milestone);
        assert.equal(event.outcome, 'applied');
        assert.equal(event.module, 'moderation');
    }
});

test('AI credits follow the billing rounding and are reported once per answer', () => {
    assert.equal(growth.llmCreditsForCost(0.00041), 41);
    assert.equal(growth.llmCreditsForCost(0.000123456789), 13);
    assert.equal(growth.llmCreditsForCost(0), 0);
    assert.equal(growth.llmCreditsForCost(Number.NaN), 0);

    const tally = growth.newAiGrowthTally();
    const usage = { total_tokens: 120, cost_details: { upstream_inference_prompt_cost: 0.0001, upstream_inference_completions_cost: 0.00031 } };
    growth.tallyAiUsage(tally, usage, true);
    growth.tallyAiUsage(tally, { ...usage, total_tokens: 30 }, false);
    growth.tallyAiUsage(undefined, usage, true);
    assert.deepEqual(tally, { calls: 2, tokens: 150, credits: 41 });

    growth.recordAiRequested('55', 'failed');
    growth.recordAiRequested('55', 'trace-1');
    growth.recordAiAnswered('55', 'trace-1', tally);
    growth.recordAiAnswered('55', 'trace-2', growth.newAiGrowthTally());
    growth.recordAiAnswered('55', 'trace-3', { calls: 1, tokens: 0, credits: 0 });
    const sent = take();
    assert.deepEqual(sent.map(([, m]) => [m.type, m.metric ?? null, m.value ?? null, m.receipt]), [
        ['module_metric', 'requests', 1, 'failed'],
        ['module_metric', 'requests', 1, 'trace-1'],
        ['module_used', null, null, 'trace-1'],
        ['module_metric', 'tokens', 150, 'trace-1'],
        ['module_metric', 'credits', 41, 'trace-1'],
        ['module_used', null, null, 'trace-2'],
        ['module_used', null, null, 'trace-3'],
    ]);
    for (const [channel, milestone] of sent) wire(channel, milestone);
});

test('TTS completions carry code points, the tier that spoke and charged credits only', () => {
    const fish = growth.ttsGrowthDetails({ provider: 'fish', text: 'hola 👋🏽', source: 'chat-command', credits: 12 });
    assert.deepEqual(fish, { tts_characters: 7, measured_by: 'cdom', voice_tier: 'ai', input_origin: 'twitch', credits_spent: 12 });
    const quality = growth.ttsGrowthDetails({ provider: 'minimax', text: 'hola 👋🏽', source: 'chat-command', credits: 2 });
    assert.deepEqual(quality, { tts_characters: 7, measured_by: 'cdom', voice_tier: 'quality', input_origin: 'twitch', credits_spent: 2 });
    const standard = growth.ttsGrowthDetails({ provider: 'kokoro', text: 'hi', source: 'ast', credits: 0 });
    assert.deepEqual(standard, { tts_characters: 2, measured_by: 'cdom', voice_tier: 'standard', input_origin: 'creator_template' });
    const broken = growth.ttsGrowthDetails({ provider: 'kokoro', text: 'a\uD800', source: 'other' });
    assert.deepEqual(broken, { voice_tier: 'standard', input_origin: 'unknown' });
    assert.equal(growth.ttsGrowthDetails({ provider: 'kokoro', text: 'redeemed', source: 'redemption' }).input_origin, 'twitch');

    growth.recordTtsCompleted('55', 'speech-1', fish);
    growth.recordTtsCompleted('55', 'speech-2', broken);
    growth.recordTtsCompleted('55', 'speech-3');
    growth.recordTtsCompleted('55', 'speech-4', quality);
    const sent = take();
    assert.equal(sent.length, 4);
    const event = wire(...sent[0]);
    assert.equal(event.tts_characters, 7);
    assert.equal(event.credits_spent, 12);
    assert.equal(wire(...sent[1]).tts_characters, undefined);
    assert.equal(wire(...sent[2]).voice_tier, undefined);
    assert.equal(wire(...sent[3]).voice_tier, 'quality');
});

test('only recent, real closures become stream_ended', () => {
    const now = Date.UTC(2026, 11, 13, 22, 0, 0);
    const session = { stream_id: '315000000001', started_at: new Date(now - 3 * 3600_000) };
    const ended = growth.streamEndedMilestone(session, new Date(now - 60_000), now) as unknown as Milestone;
    assert.equal(ended.stream_seconds, 3 * 3600 - 60);
    assert.equal(ended.streamId, '315000000001');
    assert.equal(wire('55', ended).stream_seconds, 3 * 3600 - 60);
    assert.equal(growth.streamEndedMilestone(session, session.started_at, now), null);
    assert.equal(growth.streamEndedMilestone({ ...session, started_at: new Date(now - 8 * 86400_000) }, new Date(now), now), null);
    assert.equal(growth.streamEndedMilestone(session, new Date(now - growth.STREAM_ENDED_MAX_AGE_MS - 1), now), null);
    assert.equal(growth.streamEndedMilestone({ started_at: session.started_at }, new Date(now), now), null);
    assert.equal(growth.streamEndedMilestone({ ...session, stream_id: 'stream-55-1764000000000' }, new Date(now), now), null);
    growth.recordStreamEnded('55', { stream_id: '315000000001', started_at: new Date(Date.now() - 600_000) }, new Date());
    assert.equal(take()[0][1].stream_seconds, 600);
});

test('a failing growth call never reaches the caller', async () => {
    mode = 'throw';
    assert.doesNotThrow(() => growth.recordCommandCreated('55', 'a'));
    mode = 'reject';
    assert.doesNotThrow(() => growth.recordTtsCompleted('55', 'speech-1'));
    await new Promise((resolve) => setImmediate(resolve));
    mode = 'ok';
    assert.equal(take().length, 0);
});

// ---------------------------------------------------------------------------
// stream_observed producers (Step 4.6)

const takePlatforms = () => platforms.splice(0);

function onlineEnvelope(now: number, overrides: Record<string, unknown> = {}) {
    return {
        eventKey: 'twitch-eventsub:msg-1', source: 'twitch-eventsub', type: 'stream.started', streamID: '315000000009',
        journaledAt: new Date(now - 2_000), payload: { event: { id: '315000000009', started_at: new Date(now - 60_000).toISOString() } },
        metadata: { messageTimestamp: new Date(now - 3_000).toISOString(), staleRetry: false }, ...overrides,
    } as OnlineEnvelope;
}

test('a fresh EventSub online is one sighting stamped when Twitch sent it, the same on every retry', () => {
    const now = Date.UTC(2026, 11, 14, 20, 0, 0);
    const first = growth.onlineObservation(onlineEnvelope(now), now)!;
    assert.deepEqual(first, { streamId: '315000000009', observedAt: new Date(now - 3_000), receipt: 'online/twitch-eventsub:msg-1' });
    // A retry of the same envelope a minute later names the same sighting at the same time.
    assert.deepEqual(growth.onlineObservation(onlineEnvelope(now), now + 60_000), first);
    // Without a message timestamp, the journal time stands in (still fixed per envelope).
    assert.deepEqual(growth.onlineObservation(onlineEnvelope(now, { metadata: { messageTimestamp: '' } }), now)?.observedAt, new Date(now - 2_000));
    // The stream ID falls back to the payload's provider ID.
    assert.equal(growth.onlineObservation(onlineEnvelope(now, { streamID: undefined }), now)?.streamId, '315000000009');
});

test('tests, stale retries, synthetic streams, late deliveries and replays are never sightings', () => {
    const now = Date.UTC(2026, 11, 14, 20, 0, 0);
    const old = now - STREAM_OBSERVED_MAX_AGE_MS - 1;
    for (const overrides of [
        { source: 'twitch-eventsub-test' }, { source: 'other' }, { type: 'stream.ended' },
        { metadata: { messageTimestamp: new Date(now).toISOString(), staleRetry: true } },
        { streamID: undefined, payload: { event: {} } },
        { streamID: 'stream-55-1764000000000', payload: { event: { id: 'stream-55-1764000000000' } } },
        { eventKey: '' }, { eventKey: undefined },
        // Consumer backlog or an admin replay of a retained event: journaled long ago.
        { journaledAt: new Date(old), metadata: { messageTimestamp: new Date(old).toISOString() } },
        // A fresh journal of an old Twitch message (late Twitch retry).
        { metadata: { messageTimestamp: new Date(old).toISOString() } },
        // Stamped well ahead of this host's clock.
        { metadata: { messageTimestamp: new Date(now + STREAM_OBSERVED_MAX_SKEW_MS + 1).toISOString() } },
        { journaledAt: 'yesterday' },
    ]) assert.equal(growth.onlineObservation(onlineEnvelope(now, overrides), now), null, JSON.stringify(overrides));
});

test('sightings reach growth with their platform and only when fresh', () => {
    take(); takePlatforms();
    const at = new Date(Date.now() - 1_000);
    growth.recordStreamConfirmed('55', '315000000009', at);
    growth.recordStreamObserved('kick-77', { streamId: 'k-900', observedAt: at, receipt: 'kick-live/k-900/1' }, 'kick');
    growth.recordOnlineObserved('55', onlineEnvelope(Date.now()));
    // Dropped: stale, synthetic, no receipt, no stream, invalid time.
    growth.recordStreamConfirmed('55', '315000000009', new Date(Date.now() - STREAM_OBSERVED_MAX_AGE_MS - 1));
    growth.recordStreamConfirmed('55', 'stream-55-1', at);
    growth.recordStreamConfirmed('55', '', at);
    growth.recordStreamConfirmed('55', '315000000009', new Date(NaN));
    growth.recordStreamObserved('55', { streamId: '315000000009', observedAt: at, receipt: null });
    growth.recordOnlineObserved('55', onlineEnvelope(Date.now(), { source: 'twitch-eventsub-test' }));
    const sent = take();
    assert.deepEqual(sent.map(([channel, m]) => [channel, m.type, m.streamId, m.receipt]), [
        ['55', 'stream_observed', '315000000009', `helix/${at.getTime()}`],
        ['kick-77', 'stream_observed', 'k-900', 'kick-live/k-900/1'],
        ['55', 'stream_observed', '315000000009', 'online/twitch-eventsub:msg-1'],
    ]);
    assert.deepEqual((sent[0][1].occurredAt as Date).getTime(), at.getTime());
    assert.deepEqual(takePlatforms(), ['twitch', 'kick', 'twitch']);
    // A Kick closure reports on its own platform; Twitch stays the default.
    growth.recordStreamEnded('kick-77', { stream_id: 'k-900', started_at: new Date(Date.now() - 600_000) }, new Date(), 'kick');
    assert.equal(take()[0][1].type, 'stream_ended');
    assert.deepEqual(takePlatforms(), ['kick']);
});

test('a failing growth call never reaches a stream observation', async () => {
    mode = 'throw';
    assert.doesNotThrow(() => growth.recordStreamConfirmed('55', '315000000009', new Date()));
    mode = 'reject';
    assert.doesNotThrow(() => growth.recordOnlineObserved('55', onlineEnvelope(Date.now())));
    assert.doesNotThrow(() => growth.recordOnlineObserved('55', null as never));
    await new Promise((resolve) => setImmediate(resolve));
    mode = 'ok';
    assert.equal(take().length, 0);
    takePlatforms();
});
