import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';
import { PRODUCT_IDS } from '../referral.js';
import { CREDIT_PACK_DEFINITIONS } from '../credit_packs.js';
import { GIFT_PACK_PAIRS } from '../credit_gift_provider.js';
import { createCommercialIds } from './commercial_events.js';
import {
    BOT_CHANNEL_ID, classifyProduct, costNanos, finalizeEvent, grantKind, lifecycleStatus, projectPolarRow, projectUsageReceipt,
    usageFeature, type PolarJournalRow, type Projection, type UsageReceiptRow,
} from './commercial_projection.js';
import { vetoKey } from './commercial_store.js';

const ids = createCommercialIds('k'.repeat(32));
const CUTOFF = new Date('2026-12-13T12:00:00Z');
const AT = new Date('2026-12-13T12:30:00Z');
const OWNER = '64b7f0c2a1b2c3d4e5f60718';
const CUSTOMER = '3f0e2c1a-0000-4000-8000-000000000001';
const SUB = 'sub_premium_1';

const polar = (type: string, payload: Record<string, unknown>, over: Partial<PolarJournalRow> = {}): PolarJournalRow => ({
    id: '675c2a000000000000000001', type, eventKey: `polar-webhook:${type}:wh_1`, occurredAt: AT, ownerUserId: OWNER,
    subject: { provider: 'polar', kind: 'customer', id: CUSTOMER }, payload, ...over,
});
const paid = (over: Record<string, unknown> = {}) => polar('billing.order.paid', {
    customerId: CUSTOMER, orderId: 'ord_1', status: 'paid', paid: true, productId: PRODUCT_IDS.PREMIUM, subscriptionId: SUB,
    cadence: 'monthly', periodEnd: '2027-01-13T12:30:00.000Z', totalAmount: 900, currency: 'usd', ...over,
});
const updated = (over: Record<string, unknown> = {}) => polar('billing.subscription.updated', {
    customerId: CUSTOMER, subscriptionId: SUB, productId: PRODUCT_IDS.PRO, status: 'active', cadence: 'yearly',
    periodEnd: '2027-12-13T12:30:00.000Z', amount: 9_000, currency: 'usd', ...over,
});
const receipt = (over: Partial<UsageReceiptRow> = {}): UsageReceiptRow => ({
    id: '675c2a000000000000000002', channelID: '533538623', customerId: CUSTOMER, entryId: 'aiu_1', occurredAt: AT,
    entryKind: 'usage', category: 'ai_chat', operation: 'message', source: 'chat', adjustmentType: null,
    provider: 'openrouter', model: 'openai/gpt', credits: 1234, costUsd: 0.00041, ...over,
});
type Done = Extract<Projection, { draft: unknown }>;
const drafted = (p: Projection): Done => { assert.ok('draft' in p, `expected a draft, got ${JSON.stringify(p)}`); return p as Done; };
const skipped = (p: Projection) => ('skip' in p ? p.skip : null);

test('products are classified only by our fixed IDs', () => {
    assert.deepEqual(classifyProduct(PRODUCT_IDS.PREMIUM), { kind: 'plan', plan: 'premium' });
    assert.deepEqual(classifyProduct(PRODUCT_IDS.PRO), { kind: 'plan', plan: 'pro' });
    assert.deepEqual(classifyProduct(PRODUCT_IDS.FREE), { kind: 'free_plan' });
    for (const pack of CREDIT_PACK_DEFINITIONS) assert.deepEqual(classifyProduct(pack.id), { kind: 'pack' });
    for (const pair of GIFT_PACK_PAIRS) {
        assert.deepEqual(classifyProduct(pair.productId), { kind: 'gift_purchase' });
        assert.deepEqual(classifyProduct(pair.fulfillmentProductId), { kind: 'gift_fulfillment' });
    }
    assert.equal(classifyProduct('00000000-0000-4000-8000-000000000000'), null);
    assert.equal(classifyProduct(undefined), null);
});

test('paid plan orders become subscription payments; zero orders never count as paid', () => {
    const p = drafted(projectPolarRow(paid(), CUTOFF));
    assert.deepEqual(p.draft, { type: 'subscription_paid', plan: 'premium', subscriptionId: SUB, cadence: 'monthly',
        amount_cents: 900, period_end: '2027-01-13T12:30:00.000Z' });
    assert.deepEqual(p.owner, { kind: 'customer', customerId: CUSTOMER, ownerUserId: OWNER });
    assert.equal(p.source, 'polar');

    assert.equal(skipped(projectPolarRow(paid({ totalAmount: 0 }), CUTOFF)), 'zero_amount'); // trial or 100% discount
    assert.equal(skipped(projectPolarRow(paid({ totalAmount: undefined }), CUTOFF)), 'unpriced');
    assert.equal(skipped(projectPolarRow(paid({ totalAmount: -5 }), CUTOFF)), 'invalid');
    // Non-USD or unknown currency: still a payment, but no fake USD amount.
    for (const currency of ['eur', undefined]) {
        const draft = drafted(projectPolarRow(paid({ currency }), CUTOFF)).draft;
        assert.equal(draft.type, 'subscription_paid');
        assert.equal('amount_cents' in draft, false);
    }
    assert.equal(skipped(projectPolarRow(paid({ subscriptionId: undefined }), CUTOFF)), 'invalid');
    assert.equal(skipped(projectPolarRow(paid({ productId: PRODUCT_IDS.FREE }), CUTOFF)), 'ignored');
    assert.equal(skipped(projectPolarRow(paid({ productId: 'unknown-product' }), CUTOFF)), 'ignored');
    assert.equal(skipped(projectPolarRow(paid({ customerId: 'someone-else' }), CUTOFF)), 'invalid');
    assert.equal(skipped(projectPolarRow(paid(), new Date('2026-12-14T00:00:00Z'))), 'pre_cutoff');
});

test('packs and gift purchases are pack payments; gift fulfillments are not', () => {
    const pack = drafted(projectPolarRow(paid({ productId: CREDIT_PACK_DEFINITIONS[0].id, subscriptionId: undefined, cadence: undefined,
        totalAmount: 500 }), CUTOFF));
    assert.deepEqual(pack.draft, { type: 'pack_paid', amount_cents: 500 });
    const gift = drafted(projectPolarRow(paid({ productId: GIFT_PACK_PAIRS[0].productId, subscriptionId: undefined, totalAmount: 400 }), CUTOFF));
    assert.deepEqual(gift.draft, { type: 'pack_paid', amount_cents: 400 });
    assert.equal(skipped(projectPolarRow(paid({ productId: GIFT_PACK_PAIRS[0].fulfillmentProductId, subscriptionId: undefined,
        totalAmount: 0 }), CUTOFF)), 'ignored');
    assert.equal(skipped(projectPolarRow(paid({ productId: CREDIT_PACK_DEFINITIONS[1].id, totalAmount: 0 }), CUTOFF)), 'zero_amount');
});

test('subscription lifecycle separates canceling from ended', () => {
    const at = AT;
    const later = '2027-01-01T00:00:00.000Z', earlier = '2026-12-01T00:00:00.000Z';
    const table: Array<[Parameters<typeof lifecycleStatus>[0], string | null]> = [
        [{ status: 'trialing', occurredAt: at }, 'trialing'],
        [{ status: 'trialing', cancelAtPeriodEnd: true, occurredAt: at }, 'trialing'],
        [{ status: 'active', occurredAt: at }, 'active'],
        [{ status: 'active', cancelAtPeriodEnd: true, periodEnd: later, occurredAt: at }, 'canceling'],
        [{ status: 'past_due', occurredAt: at }, 'past_due'],
        [{ status: 'unpaid', occurredAt: at }, 'past_due'],
        [{ status: 'unpaid', endedAt: earlier, occurredAt: at }, 'ended'],
        [{ status: 'canceled', endedAt: earlier, occurredAt: at }, 'ended'],
        [{ status: 'canceled', endedAt: at.toISOString(), occurredAt: at }, 'ended'],
        [{ status: 'canceled', periodEnd: later, occurredAt: at }, 'canceling'],
        [{ status: 'canceled', endedAt: later, occurredAt: at }, 'canceling'],
        [{ status: 'canceled', occurredAt: at }, 'ended'],
        [{ status: 'canceled', periodEnd: earlier, occurredAt: at }, 'ended'],
        [{ status: 'incomplete', occurredAt: at }, null],
        [{ status: 'incomplete_expired', occurredAt: at }, null],
        [{ status: 'mystery', occurredAt: at }, null],
    ];
    for (const [input, expected] of table) assert.equal(lifecycleStatus(input), expected, JSON.stringify(input));
});

test('subscription.updated and unmapped lifecycle webhooks become subscription states', () => {
    assert.deepEqual(drafted(projectPolarRow(updated(), CUTOFF)).draft, { type: 'subscription_state', plan: 'pro', subscriptionId: SUB,
        status: 'active', cadence: 'yearly', amount_cents: 9_000, period_end: '2027-12-13T12:30:00.000Z' });
    assert.equal((drafted(projectPolarRow(updated({ cancelAtPeriodEnd: true }), CUTOFF)).draft as { status: string }).status, 'canceling');
    assert.equal((drafted(projectPolarRow(updated({ status: 'canceled', endedAt: '2026-12-13T12:29:00.000Z' }), CUTOFF)).draft as { status: string }).status, 'ended');
    assert.equal((drafted(projectPolarRow(updated({ status: 'trialing', amount: 0 }), CUTOFF)).draft as { status: string }).status, 'trialing');
    assert.equal('amount_cents' in drafted(projectPolarRow(updated({ amount: 0 }), CUTOFF)).draft, false);
    assert.equal('amount_cents' in drafted(projectPolarRow(updated({ currency: 'mxn' }), CUTOFF)).draft, false);
    assert.equal(skipped(projectPolarRow(updated({ status: 'incomplete' }), CUTOFF)), 'ignored');
    assert.equal(skipped(projectPolarRow(updated({ productId: PRODUCT_IDS.FREE }), CUTOFF)), 'ignored');

    const provider = (status: string, over: Record<string, unknown> = {}) => polar(`provider.polar.subscription.${status === 'canceled' ? 'revoked' : 'active'}`, {
        providerData: { id: 'sub_2', customerId: CUSTOMER, productId: PRODUCT_IDS.PREMIUM, status, recurringInterval: 'month',
            recurringIntervalCount: 1, amount: 900, currency: 'usd', cancelAtPeriodEnd: false, currentPeriodEnd: '2027-01-13T00:00:00.000Z',
            endsAt: null, endedAt: status === 'canceled' ? '2026-12-13T12:30:00.000Z' : null, ...over },
    }, { ownerUserId: null });
    const revoked = drafted(projectPolarRow(provider('canceled'), CUTOFF));
    assert.deepEqual(revoked.draft, { type: 'subscription_state', plan: 'premium', subscriptionId: 'sub_2', status: 'ended',
        cadence: 'monthly', amount_cents: 900, period_end: '2026-12-13T12:30:00.000Z' });
    assert.deepEqual(revoked.owner, { kind: 'customer', customerId: CUSTOMER });
    assert.equal((drafted(projectPolarRow(provider('trialing'), CUTOFF)).draft as { status: string }).status, 'trialing');
    assert.equal(skipped(projectPolarRow(provider('active', { recurringIntervalCount: 3 }), CUTOFF)), 'ignored');
    assert.equal(skipped(projectPolarRow(provider('active', { customerId: 'other' }), CUTOFF)), 'invalid');
    // Other unmapped Polar rows and customer snapshots carry no commercial event.
    assert.equal(skipped(projectPolarRow(polar('provider.polar.order.refunded', { providerData: { id: 'x' } }), CUTOFF)), 'ignored');
    assert.equal(skipped(projectPolarRow(polar('billing.customer.state.changed', { customerId: CUSTOMER, meters: [] }), CUTOFF)), 'ignored');
});

test('fresh receipts map to usage, grants and debits with real costs only', () => {
    const usage = drafted(projectUsageReceipt(receipt(), CUTOFF));
    assert.deepEqual(usage.draft, { type: 'usage', feature: 'ai', credits: 1234, cost_nanos: 410_000 });
    assert.deepEqual(usage.owner, { kind: 'channel', channelID: '533538623', customerId: CUSTOMER });
    assert.deepEqual(usage.receipt, ['receipt', '533538623', CUSTOMER, 'aiu_1']);
    // Unknown cost stays unknown; our self-hosted voice is a known zero; included use has 0 credits.
    assert.equal('cost_nanos' in drafted(projectUsageReceipt(receipt({ costUsd: null }), CUTOFF)).draft, false);
    assert.deepEqual(drafted(projectUsageReceipt(receipt({ category: 'tts', model: 'kokoro-82m/self-hosted', costUsd: null, credits: 0 }), CUTOFF)).draft,
        { type: 'usage', feature: 'tts', credits: 0, cost_nanos: 0 });
    assert.equal(skipped(projectUsageReceipt(receipt({ occurredAt: new Date('2026-12-01T00:00:00Z') }), CUTOFF)), 'pre_cutoff'); // backfill
    assert.equal(skipped(projectUsageReceipt(receipt({ channelID: BOT_CHANNEL_ID }), CUTOFF)), 'bot');
    assert.equal(skipped(projectUsageReceipt(receipt({ credits: Number.NaN }), CUTOFF)), 'invalid');

    const grant = (adjustmentType: string | null, credits = -40_000) => drafted(projectUsageReceipt(receipt({ entryKind: 'adjustment',
        category: 'credit_adjustment', adjustmentType, credits, costUsd: null }), CUTOFF)).draft;
    assert.deepEqual(grant('purchased_pack'), { type: 'grant', credits: 40_000, kind: 'pack' });
    assert.deepEqual(grant('subscription_credits'), { type: 'grant', credits: 40_000, kind: 'plan' });
    assert.deepEqual(grant('monthly_reset'), { type: 'grant', credits: 40_000, kind: 'plan' });
    assert.deepEqual(grant('gifted_credits'), { type: 'grant', credits: 40_000, kind: 'other' });
    assert.deepEqual(grant('native_grant'), { type: 'grant', credits: 40_000, kind: 'other' });
    assert.deepEqual(grant('correction', 250), { type: 'debit', credits: 250 });
    assert.equal(skipped(projectUsageReceipt(receipt({ entryKind: 'adjustment', credits: 0 }), CUTOFF)), 'ignored');
    // A negative "usage" is an adjustment, as in the receipt pipeline.
    assert.deepEqual(drafted(projectUsageReceipt(receipt({ credits: -10, adjustmentType: null }), CUTOFF)).draft, { type: 'grant', credits: 10, kind: 'other' });
});

test('feature, cost and grant helpers', () => {
    assert.equal(usageFeature({ category: 'other', source: 'moderation', operation: 'contextual_moderation' }), 'moderation');
    assert.equal(usageFeature({ category: 'clip_recommendation' }), 'clips');
    assert.equal(usageFeature({ category: 'memory' }), 'ai');
    assert.equal(usageFeature({ category: 'ai_agent' }), 'ai');
    assert.equal(usageFeature({ category: 'tts' }), 'tts');
    assert.equal(usageFeature({ category: 'uncategorized' }), 'other');
    assert.equal(costNanos({ costUsd: 0, model: null }), 0);
    assert.equal(costNanos({ costUsd: 1e6, model: null }), undefined); // past the contract's range: unknown, not clamped
    assert.equal(costNanos({ costUsd: -1, model: null }), undefined);
    assert.equal(grantKind('activation'), 'plan');
    assert.equal(grantKind(undefined), 'other');
});

test('finalized events take the plan from the product for subscriptions and from the owner otherwise', () => {
    const owner = { id: OWNER, plan: 'free' as const };
    const sub = finalizeEvent(drafted(projectPolarRow(paid(), CUTOFF)), owner, ids);
    assert.equal(sub.plan, 'premium');
    assert.equal(sub.subscription_ref, ids.subscriptionRef(SUB));
    assert.equal(sub.creator_ref, ids.creatorRef(OWNER));
    assert.equal(sub.event_id, ids.eventId('subscription_paid', 'polar', ['order', 'ord_1']));
    assert.equal(sub.occurred_at, AT.toISOString());
    const replay = {...paid(),eventKey:'polar-webhook:billing.order.paid:wh_replay'};
    assert.deepEqual(finalizeEvent(drafted(projectPolarRow(replay,CUTOFF)),owner,ids),sub);
    const use = finalizeEvent(drafted(projectUsageReceipt(receipt(), CUTOFF)), owner, ids);
    assert.equal(use.plan, 'free');
    assert.deepEqual(Object.keys(use).sort(), ['cost_nanos', 'creator_ref', 'credits', 'event_id', 'feature', 'occurred_at', 'plan', 'type']);
    // No raw identifiers or text reach the wire.
    const wire = JSON.stringify([sub, use]);
    for (const raw of [OWNER, CUSTOMER, SUB, '533538623', 'aiu_1', 'ord_1', 'openai/gpt']) assert.equal(wire.includes(raw), false, raw);
});

test('local constants match their sources', () => {
    const header = readFileSync(new URL('../header.ts', import.meta.url), 'utf8');
    assert.match(header, new RegExp(`export const TWITCH_BOT_ACCOUNT_ID = '${BOT_CHANNEL_ID}'`));
    const kokoro = readFileSync(new URL('../../server/services/tts/kokoro_tts.service.ts', import.meta.url), 'utf8');
    assert.match(kokoro, /export const KOKORO_SELF_HOSTED_BACKEND = 'kokoro-82m\/self-hosted'/);
    const delivery = readFileSync(new URL('./delivery.ts', import.meta.url), 'utf8');
    assert.match(delivery, /createHash\('sha256'\)\.update\('growth-queue\/v1\/' \+ ref\)\.digest\('hex'\)/);
    assert.match(vetoKey('a'.repeat(64)), /^[0-9a-f]{64}$/);
});
