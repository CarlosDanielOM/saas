import assert from 'node:assert/strict';
import { test } from 'node:test';
import { createGrowthIds } from './events.js';
import {
    CommercialValidationError, createCommercialIds, serializeCommercialEvent, type CommercialEvent,
} from './commercial_events.js';

const KEY = 'k'.repeat(32);
const ids = createCommercialIds(KEY);
const REF = 'a'.repeat(64);
const SUB = 'b'.repeat(64);
const EID = 'c'.repeat(32);
const AT = '2026-12-13T12:00:00Z';
const base = { event_id: EID, occurred_at: AT, creator_ref: REF };

const invalid = (event: unknown, field: string) => assert.throws(
    () => serializeCommercialEvent(event as CommercialEvent),
    (err: unknown) => err instanceof CommercialValidationError && err.field === field,
);

test('every closed variant serializes with only its whitelisted fields', () => {
    const cases: CommercialEvent[] = [
        { ...base, type: 'subscription_paid', plan: 'premium', subscription_ref: SUB, cadence: 'monthly', amount_cents: 999, period_end: new Date(AT) },
        { ...base, type: 'subscription_state', plan: 'pro', subscription_ref: SUB, status: 'canceling', cadence: 'yearly', amount_cents: 9_900 },
        { ...base, type: 'pack_paid', plan: 'free', amount_cents: 500 },
        { ...base, type: 'pack_paid', plan: 'unknown' },
        { ...base, type: 'usage', plan: 'free', feature: 'tts', credits: 0, cost_nanos: 0 },
        { ...base, type: 'grant', plan: 'premium', credits: 40_000, kind: 'pack' },
        { ...base, type: 'debit', plan: 'pro', credits: 1 },
    ];
    for (const event of cases) {
        const out = serializeCommercialEvent(event);
        assert.ok(Object.isFrozen(out));
        assert.equal(out.type, event.type);
        assert.equal(out.creator_ref, REF);
        assert.deepEqual(Object.keys(out).slice(0, 5), ['event_id', 'occurred_at', 'type', 'creator_ref', 'plan']);
    }
    assert.equal(serializeCommercialEvent(cases[0]).period_end, '2026-12-13T12:00:00.000Z');
    // Optional fields left undefined are omitted, not sent as null.
    const pack = serializeCommercialEvent({ ...base, type: 'pack_paid', plan: 'free', amount_cents: undefined });
    assert.equal('amount_cents' in pack, false);
});

test('the serializer refuses anything outside the contract', () => {
    invalid({ ...base, type: 'refund', plan: 'free' }, 'type');
    invalid({ ...base, type: 'pack_paid', plan: 'free', event_id: 'C'.repeat(32) }, 'event_id');
    invalid({ ...base, type: 'pack_paid', plan: 'free', creator_ref: 'a'.repeat(63) }, 'creator_ref');
    invalid({ ...base, type: 'pack_paid', plan: 'gold' }, 'plan');
    // Subscriptions are paid plans only.
    invalid({ ...base, type: 'subscription_paid', plan: 'free', subscription_ref: SUB, cadence: 'monthly' }, 'plan');
    invalid({ ...base, type: 'subscription_state', plan: 'pro', subscription_ref: SUB, cadence: 'monthly' }, 'status');
    invalid({ ...base, type: 'subscription_state', plan: 'pro', subscription_ref: SUB, cadence: 'weekly', status: 'active' }, 'cadence');
    invalid({ ...base, type: 'subscription_paid', plan: 'pro', subscription_ref: SUB, cadence: 'monthly', amount_cents: 0 }, 'amount_cents');
    invalid({ ...base, type: 'subscription_paid', plan: 'pro', subscription_ref: SUB, cadence: 'monthly', amount_cents: 1_000_000_001 }, 'amount_cents');
    invalid({ ...base, type: 'pack_paid', plan: 'free', amount_cents: 1.5 }, 'amount_cents');
    invalid({ ...base, type: 'usage', plan: 'free', feature: 'tts', credits: -1 }, 'credits');
    invalid({ ...base, type: 'usage', plan: 'free', feature: 'chat', credits: 1 }, 'feature');
    invalid({ ...base, type: 'usage', plan: 'free', feature: 'ai', credits: 1, cost_nanos: 1e14 + 1 }, 'cost_nanos');
    invalid({ ...base, type: 'grant', plan: 'free', credits: 0, kind: 'plan' }, 'credits');
    invalid({ ...base, type: 'grant', plan: 'free', credits: 5, kind: 'gift' }, 'kind');
    invalid({ ...base, type: 'debit', plan: 'free', credits: 1e12 + 1 }, 'credits');
    // Fields of another variant, and unknown fields, are refused without echoing them.
    invalid({ ...base, type: 'debit', plan: 'free', credits: 1, kind: 'pack' }, 'kind');
    invalid({ ...base, type: 'debit', plan: 'free', credits: 1, channel_id: '123' }, 'event');
    invalid({ ...base, type: 'debit', plan: 'free', credits: 1, occurred_at: '2026-12-13 12:00' }, 'occurred_at');
    assert.throws(() => serializeCommercialEvent({ ...base, type: 'debit', plan: 'free', credits: 1, secret: 'value-xyz' } as unknown as CommercialEvent),
        (err: unknown) => err instanceof Error && !err.message.includes('value-xyz'));
});

test('creator refs join the runtime stream; other refs and event IDs stay stable and separate', () => {
    const owner = '64b7f0c2a1b2c3d4e5f60718';
    assert.equal(ids.creatorRef(owner), createGrowthIds(KEY).creatorRef(owner));
    const sub = ids.subscriptionRef('sub_1');
    assert.match(sub, /^[0-9a-f]{64}$/);
    assert.equal(sub, createCommercialIds(KEY).subscriptionRef('sub_1'));
    assert.notEqual(sub, ids.creatorRef('sub_1'));
    assert.notEqual(sub, createCommercialIds('z'.repeat(32)).subscriptionRef('sub_1'));

    const id = ids.eventId('usage', 'usage', ['receipt', '123', 'cus', 'aiu_1']);
    assert.match(id, /^[0-9a-f]{32}$/);
    assert.equal(id, ids.eventId('usage', 'usage', ['receipt', '123', 'cus', 'aiu_1']));
    assert.notEqual(id, ids.eventId('grant', 'usage', ['receipt', '123', 'cus', 'aiu_1']));
    assert.notEqual(id, ids.eventId('usage', 'polar', ['receipt', '123', 'cus', 'aiu_1']));
    // Length-prefixed framing: moving a boundary changes the ID.
    assert.notEqual(ids.eventId('debit', 'usage', ['ab', 'c']), ids.eventId('debit', 'usage', ['a', 'bc']));
    assert.notEqual(id, createGrowthIds(KEY).eventId({ type: 'module_used', receipt: 'aiu_1' }));

    assert.throws(() => ids.eventId('usage', 'usage', []), CommercialValidationError);
    assert.throws(() => ids.eventId('usage', 'usage', ['']), CommercialValidationError);
    assert.throws(() => ids.eventId('refund' as never, 'usage', ['x']), CommercialValidationError);
    assert.throws(() => createCommercialIds('short'), CommercialValidationError);
});
