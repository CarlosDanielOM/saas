import { test } from 'node:test';
import assert from 'node:assert/strict';
import { acquisition, broadcaster, botState, streamObservedEvent, createObservationThrottle, sessionCovers, LIVE_ATTRIBUTION_STALE_MS } from './enrollment.js';
import { createGrowthIds, serializeEvent, STREAM_OBSERVED_MAX_AGE_MS, STREAM_OBSERVED_MAX_SKEW_MS, STREAM_OBSERVED_REPEAT_MS, type GrowthEvent } from './events.js';

const visitor = 'b'.repeat(32);
const ids = createGrowthIds('fixture-hmac-'.repeat(3));

test('public enrollment accepts only a visitor ID and the closed acquisition schema', () => {
    const visit = { event: 'visit', visitor, source: 'referral' };
    assert.deepEqual(acquisition(visit), visit);
    assert.ok(acquisition({ event: 'registration_started', visitor }));
    for (const bad of [null, [], { ...visit, event: 'signup' }, { ...visit, source: 'https://example.test/' },
        { ...visit, creator_ref: 'a'.repeat(64) }, { ...visit, visitor: visitor.toUpperCase() },
        { ...visit, event: 'registration_started' }]) assert.equal(acquisition(bad), null);
});

test('one creator may own multiple broadcasters and a separate bot on either platform', () => {
    const user = { _id: 'owner', accounts: ['twitch', 'kick'].flatMap(type => [
        { type, id: '1', account_role: 'bot' }, { type, id: '2' }, { type, id: '3', account_role: 'broadcaster' },
    ]) };
    const seen = new Set<string>();
    for (const platform of ['twitch', 'kick'] as const) {
        assert.equal(broadcaster(user, platform, '1'), undefined);
        for (const id of ['2', '3']) {
            const account = broadcaster(user, platform, id)!;
            assert.equal(account.id, id);
            assert.equal(account.type, platform);
            seen.add(ids.channelRef(platform, id));
        }
    }
    assert.equal(seen.size, 4);
});

test('enrollment wire contract excludes extra identifiers and unrecognized roles', () => {
    const common = { event_id: visitor, occurred_at: new Date(), creator_ref: ids.creatorRef('owner') };
    const auth = { ...common, type: 'account_authorized', platform: 'kick', channel_ref: ids.channelRef('kick', '2'), account_role: 'bot' } as const;
    assert.equal(serializeEvent(auth).account_role, 'bot');
    assert.equal(serializeEvent({ ...common, type: 'dashboard_return' }).type, 'dashboard_return');
    for (const event of [{ ...auth, account_role: 'owner' }, { ...auth, type: 'feature_configured', module: 'commands' },
        { ...common, type: 'registration_started', anon_ref: ids.anonRef('browser') }]) {
        assert.throws(() => serializeEvent(event as GrowthEvent));
    }
});

test('secondary quantities are closed, module-specific, positive integers and never activity counts', () => {
    const event = { type: 'module_metric', event_id: visitor, occurred_at: new Date(), channel_ref: ids.channelRef('twitch','55'),
        platform: 'twitch', scope: 'ecosystem', module: 'ai', metric: 'tokens', value: 160 } as const;
    assert.equal(serializeEvent(event).value, 160);
    for (const bad of [{value:0}, {value:1.2}, {value:1_000_000_001}, {module:'commands'}, {metric:'freeform'},
        {count:1}, {creator:'raw'}, {input_origin:'dashboard'}]) {
        assert.throws(() => serializeEvent({...event, ...bad} as GrowthEvent));
    }
});

// ---------------------------------------------------------------------------
// stream_observed (Step 4.6)

test('bot state is enabled when configured on the broadcaster, disabled only when the flags prove it', () => {
    assert.equal(botState({ actived: true, has_permissions: true, chat_enabled: false }), 'enabled');
    assert.equal(botState({ actived: false, has_permissions: false, chat_enabled: true }), 'enabled');
    assert.equal(botState({ actived: true, has_permissions: false, chat_enabled: false }), 'disabled');
    assert.equal(botState({ actived: false, has_permissions: true, chat_enabled: false }), 'disabled');
    // Inconclusive: a flag that could still make it enabled is missing or malformed.
    assert.equal(botState({ actived: true, has_permissions: undefined, chat_enabled: false }), 'unknown');
    assert.equal(botState({ actived: false, has_permissions: false }), 'unknown');
    assert.equal(botState({ actived: 'true' as never, has_permissions: true, chat_enabled: false }), 'unknown');
    assert.equal(botState(null), 'unknown');
});

const NOW = Date.UTC(2026, 11, 14, 20, 0, 0);
const sighting = (overrides: Record<string, unknown> = {}) => ({
    platform: 'twitch' as const, channel: '55', streamId: '315000000009', owner: '65f000000000000000000001', plan: 'premium',
    account: { actived: true, has_permissions: true, chat_enabled: true }, receipt: 'helix/1', observedAt: new Date(NOW - 5_000), now: NOW,
    ...overrides,
}) as Parameters<typeof streamObservedEvent>[1];

test('stream_observed carries exactly the contract fields at the sighting time', () => {
    const event = streamObservedEvent(ids, sighting())!;
    const wire = serializeEvent(event);
    assert.deepEqual(Object.keys(wire).sort(), ['bot_state', 'channel_ref', 'creator_ref', 'event_id', 'occurred_at', 'plan_at_use', 'platform', 'stream_ref', 'type']);
    assert.equal(wire.occurred_at, new Date(NOW - 5_000).toISOString());
    assert.equal(wire.creator_ref, ids.creatorRef('65f000000000000000000001'));
    assert.equal(wire.channel_ref, ids.channelRef('twitch', '55'));
    assert.equal(wire.stream_ref, ids.streamRef('twitch', '55', '315000000009'));
    assert.equal(wire.bot_state, 'enabled');
    assert.equal(wire.plan_at_use, 'premium');
    // An unknown plan is left out, never guessed.
    assert.equal('plan_at_use' in serializeEvent(streamObservedEvent(ids, sighting({ plan: 'gold' }))!), false);
    // No scope, count, module or duration, and every required field.
    for (const extra of [{ scope: 'authorized' }, { count: 1 }, { module: 'commands' }, { stream_seconds: 60 }, { anon_ref: 'a'.repeat(64) }]) {
        assert.throws(() => serializeEvent({ ...event, ...extra } as unknown as GrowthEvent));
    }
    for (const field of ['creator_ref', 'channel_ref', 'stream_ref', 'bot_state', 'platform'] as const) {
        const { [field]: _, ...rest } = event;
        assert.throws(() => serializeEvent(rest as unknown as GrowthEvent));
    }
    assert.throws(() => serializeEvent({ ...event, bot_state: 'connected' } as never));
    assert.throws(() => serializeEvent({ ...event, platform: 'youtube' } as never));
});

test('stream_observed IDs are deterministic per sighting and never collide across content', () => {
    const base = streamObservedEvent(ids, sighting())!;
    // A retry (later attempt, same sighting) is byte-identical: the outbox and engine deduplicate it.
    assert.deepEqual(streamObservedEvent(ids, sighting({ now: NOW + 60_000 })), base);
    const variants = [
        sighting({ receipt: 'helix/2' }), sighting({ observedAt: new Date(NOW - 4_000) }), sighting({ plan: 'pro' }),
        sighting({ account: { actived: false, has_permissions: false, chat_enabled: false } }),
        sighting({ owner: '65f000000000000000000002' }), sighting({ streamId: '315000000010' }), sighting({ channel: '56' }),
        sighting({ platform: 'kick' }),
    ].map(input => streamObservedEvent(ids, input)!);
    const idSet = new Set([base, ...variants].map(event => event.event_id));
    assert.equal(idSet.size, variants.length + 1);
    // Kick refs are platform-qualified: the same raw IDs never meet a Twitch ref.
    const kick = variants.at(-1)!;
    assert.equal(kick.platform, 'kick');
    assert.notEqual(kick.channel_ref, base.channel_ref);
    assert.notEqual(kick.stream_ref, base.stream_ref);
    assert.equal(serializeEvent(kick).platform, 'kick');
});

test('stale, future and malformed sightings never become stream_observed', () => {
    for (const overrides of [
        { observedAt: new Date(NOW - STREAM_OBSERVED_MAX_AGE_MS - 1) }, { observedAt: new Date(NOW + STREAM_OBSERVED_MAX_SKEW_MS + 1) },
        { observedAt: new Date(NaN) }, { observedAt: 'now' }, { streamId: '' }, { channel: '' }, { owner: '' },
        { receipt: '' }, { receipt: 'x'.repeat(401) }, { platform: 'youtube' },
    ]) assert.equal(streamObservedEvent(ids, sighting(overrides) as never), null, JSON.stringify(overrides));
    assert.ok(streamObservedEvent(ids, sighting({ observedAt: new Date(NOW - STREAM_OBSERVED_MAX_AGE_MS) })));
});

test('repeat sightings of a stream are throttled unless the bot state or plan changes', () => {
    const throttle = createObservationThrottle();
    const minute = 60_000;
    assert.equal(throttle.claim('twitch:55/s1', NOW, 'enabled/free'), true);
    // The next 5-minute snapshot is a repeat; the one after is due (even a tick a few seconds early).
    assert.equal(throttle.claim('twitch:55/s1', NOW + 5 * minute, 'enabled/free'), false);
    assert.equal(throttle.claim('twitch:55/s1', NOW + STREAM_OBSERVED_REPEAT_MS - 10_000, 'enabled/free'), true);
    // A change is reported at once; an older, out-of-order sighting is not.
    assert.equal(throttle.claim('twitch:55/s1', NOW + 11 * minute, 'disabled/free'), true);
    assert.equal(throttle.claim('twitch:55/s1', NOW + 10 * minute, 'disabled/free'), false);
    // Streams, channels and platforms are tracked apart.
    assert.equal(throttle.claim('twitch:55/s2', NOW + 11 * minute, 'disabled/free'), true);
    assert.equal(throttle.claim('kick:55/s1', NOW + 11 * minute, 'disabled/free'), true);
    // A sighting that was not stored frees its slot, unless a newer one took it.
    assert.equal(throttle.claim('twitch:66/s1', NOW, 'enabled/pro'), true);
    throttle.release('twitch:66/s1', NOW);
    assert.equal(throttle.claim('twitch:66/s1', NOW + minute, 'enabled/pro'), true);
    throttle.release('twitch:66/s1', NOW);
    assert.equal(throttle.claim('twitch:66/s1', NOW + 2 * minute, 'enabled/pro'), false);
});

test('the throttle stays bounded', () => {
    const throttle = createObservationThrottle(STREAM_OBSERVED_REPEAT_MS, 100);
    for (let i = 0; i < 1000; i++) throttle.claim(`twitch:${i}/s`, NOW + i, 'enabled/-');
    assert.ok(throttle.size() <= 100);
    // The newest streams are still tracked.
    assert.equal(throttle.claim('twitch:999/s', NOW + 1000, 'enabled/-'), false);
});

test('actions are attributed to a stream only while it is verifiably live', () => {
    const seen = new Date(NOW - 60 * 60_000);
    const live = { status: 'live', ended_at: null, last_seen_live_at: seen };
    assert.equal(sessionCovers(live, new Date(seen.getTime() + 4 * 60_000)), true);
    assert.equal(sessionCovers(live, new Date(seen.getTime() - 30 * 60_000)), true);
    assert.equal(sessionCovers(live, new Date(seen.getTime() + LIVE_ATTRIBUTION_STALE_MS)), true);
    // No sighting for longer than the snapshot worker would allow: the stream may well be over.
    assert.equal(sessionCovers(live, new Date(seen.getTime() + LIVE_ATTRIBUTION_STALE_MS + 1)), false);
    // A snapshot closure noticed the end minutes late: only up to the last verified sighting.
    const snapshot = { status: 'orphaned', closure_source: 'snapshot', ended_at: new Date(seen.getTime() + 10 * 60_000), last_seen_live_at: seen };
    assert.equal(sessionCovers(snapshot, seen), true);
    assert.equal(sessionCovers(snapshot, new Date(seen.getTime() + 1)), false);
    // EventSub and superseded closures carry exact bounds; older rows without sightings keep theirs.
    assert.equal(sessionCovers({ status: 'offline', closure_source: 'eventsub', ended_at: new Date(NOW), last_seen_live_at: seen }, new Date(NOW - 1)), true);
    assert.equal(sessionCovers({ status: 'orphaned', closure_source: 'superseded', ended_at: new Date(NOW), last_seen_live_at: seen }, new Date(NOW - 1)), true);
    assert.equal(sessionCovers({ status: 'live', ended_at: null }, new Date(NOW)), true);
    assert.equal(sessionCovers(live, new Date(NaN)), false);
});
