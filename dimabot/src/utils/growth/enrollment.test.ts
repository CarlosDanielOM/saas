import { test } from 'node:test';
import assert from 'node:assert/strict';
import { acquisition, broadcaster } from './enrollment.js';
import { createGrowthIds, serializeEvent, type GrowthEvent } from './events.js';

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
