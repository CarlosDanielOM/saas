/**
 * Behavior check: plan AI credit ceilings and Polar meter snapshots in the
 * compiled billing module. Runs in any api/bot/cron candidate with no
 * dependencies (pure functions only, no cache, database or Polar calls).
 *
 * Verifies the source-of-truth limits (free/premium/pro), that credit
 * snapshots built from Polar meters use the plan ceilings and reach the
 * exhausted state exactly at the limit, and how purchased credits combine
 * with each plan:
 * - Free has an implicit 25000 that Polar does not carry in credited_units,
 *   so purchased packs (credited_units) add on top of it.
 * - Paid plans grant their monthly credits through Polar, so a credited_units
 *   that already contains the plan grant is not added a second time.
 * - Credit grants are negative usage, so consumed_units can be negative.
 * - The Free monthly reset refills at most the Free allowance and keeps the
 *   purchased remainder.
 */
import assert from 'node:assert/strict';

const billing = await import('/app/dist/utils/billing.js');
const { decideFreeCreditReset } = await import('/app/dist/utils/free_credit_reset.js');

const UPDATED_AT = '2026-12-16T00:00:00.000Z';

assert.deepEqual(
  billing.AI_CREDIT_LIMITS,
  { free: 25000, premium: 200000, pro: 800000 },
  'plan credit ceilings must match the updated benefits',
);

assert.equal(billing.getAiCreditLimitForPlan('free'), 25000);
assert.equal(billing.getAiCreditLimitForPlan('premium'), 200000);
assert.equal(billing.getAiCreditLimitForPlan('pro'), 800000);
assert.equal(billing.getAiCreditLimitForPlan(null), 25000);
assert.equal(billing.getAiCreditLimitForPlan('unknown'), 25000);

for (const [tier, limit] of [['premium', 200000], ['pro', 800000]]) {
  const meter = { meter_id: billing.AI_CREDITS_METER_ID, consumed_units: limit, balance: -limit };
  const snapshot = billing.buildAiCreditsDataFromMeter(meter, tier);
  assert.equal(snapshot.limit, limit, `${tier} snapshot limit`);
  assert.equal(snapshot.balance, 0, `${tier} snapshot balance`);
  assert.equal(snapshot.status, 'exhausted', `${tier} snapshot status`);

  const partial = billing.buildAiCreditsDataFromMeter(
    { meter_id: billing.AI_CREDITS_METER_ID, consumed_units: limit - 1, balance: -(limit - 1) },
    tier,
  );
  assert.equal(partial.limit, limit, `${tier} partial limit`);
  assert.equal(partial.balance, 1, `${tier} partial balance`);
  assert.equal(partial.status, 'available', `${tier} partial status`);
}

// A complete Polar customer-state active meter, as GET /v1/customers/{id}/state
// returns it. Polar keeps balance = credited_units - consumed_units.
function polarMeter({ consumed, credited }) {
  return {
    id: '0b7f6c1e-4d8a-4a51-9f0e-2c3d4e5f6a7b',
    created_at: '2026-11-01T00:00:00Z',
    modified_at: '2026-12-15T12:00:00Z',
    meter_id: billing.AI_CREDITS_METER_ID,
    consumed_units: consumed,
    credited_units: credited,
    balance: credited - consumed,
  };
}

function snapshotOf(label, meterFields, tier) {
  const meter = polarMeter(meterFields);
  const snapshot = billing.buildAiCreditsDataFromMeter(meter, tier, UPDATED_AT);
  assert.equal(snapshot.version, billing.AI_CREDITS_CACHE_SCHEMA_VERSION, `${label}: version`);
  assert.equal(snapshot.meterId, billing.AI_CREDITS_METER_ID, `${label}: meterId`);
  assert.equal(snapshot.updatedAt, UPDATED_AT, `${label}: updatedAt`);
  assert.equal(snapshot.available, true, `${label}: available`);
  for (const field of ['used', 'limit', 'balance']) {
    assert.ok(Number.isFinite(snapshot[field]), `${label}: ${field} must be finite, got ${snapshot[field]}`);
  }
  assert.ok(snapshot.used >= 0, `${label}: used must not be negative, got ${snapshot.used}`);
  assert.equal(snapshot.status, snapshot.balance <= 0 ? 'exhausted' : 'available', `${label}: status follows balance`);
  return snapshot;
}

function expectSnapshot(label, meterFields, tier, expected) {
  const snapshot = snapshotOf(label, meterFields, tier);
  assert.deepEqual(
    { used: snapshot.used, limit: snapshot.limit, balance: snapshot.balance, status: snapshot.status },
    expected,
    `${label}: ${JSON.stringify(meterFields)} on ${tier}`,
  );
  return snapshot;
}

// Free, untouched meter: only the implicit allowance.
expectSnapshot('free baseline', { consumed: 0, credited: 0 }, 'free',
  { used: 0, limit: 25000, balance: 25000, status: 'available' });

const freePlan = { product_id: 'fccf0669-adab-447d-89c8-d77d8b83bea5' };
for (const credited of [25000, 65000]) {
  const native = billing.buildAiCreditsDataFromMeter({
    ...polarMeter({ consumed: 160, credited }),
    includesPlanCredits: billing.includesPolarPlanCredits([freePlan]),
  }, 'free');
  assert.equal(native.balance, credited - 160);
  assert.equal(native.hasCreditPack, credited > 25000 ? true : undefined);
}

// Free implicit 25000 + permanent purchased 40000; Polar balance 13688.
expectSnapshot('free + pack', { consumed: 26312, credited: 40000 }, 'free',
  { used: 26312, limit: 65000, balance: 38688, status: 'available' });

// Prior overage on Free with no pack stays negative and exhausted.
expectSnapshot('free overage, no pack', { consumed: 30000, credited: 0 }, 'free',
  { used: 30000, limit: 25000, balance: -5000, status: 'exhausted' });

// A pack bought after that overage absorbs it: 65000 - 30000.
expectSnapshot('free overage, then pack', { consumed: 30000, credited: 40000 }, 'free',
  { used: 30000, limit: 65000, balance: 35000, status: 'available' });

// Grants (negative usage) exceed consumption: Polar balance 76121.
{
  const label = 'free net negative consumption + pack';
  const snapshot = snapshotOf(label, { consumed: -36121, credited: 40000 }, 'free');
  assert.equal(snapshot.balance, 76121, `${label}: existing 36121 plus exactly 40000`);
  assert.equal(snapshot.used, 0, `${label}: negative consumption is no usage`);
  assert.equal(snapshot.status, 'available', `${label}: status`);
  assert.ok(snapshot.limit >= 65000, `${label}: limit covers the allowance and the pack, got ${snapshot.limit}`);
}

// Exact exhaustion of Free + pack, then overage.
{
  const exact = expectSnapshot('free + pack exact exhaustion', { consumed: 65000, credited: 40000 }, 'free',
    { used: 65000, limit: 65000, balance: 0, status: 'exhausted' });
  expectSnapshot('free + pack one short', { consumed: 64999, credited: 40000 }, 'free',
    { used: 64999, limit: 65000, balance: 1, status: 'available' });
  expectSnapshot('free + pack overage', { consumed: 65002, credited: 40000 }, 'free',
    { used: 65002, limit: 65000, balance: -2, status: 'exhausted' });
  const charged = billing.applyAiCreditUsageToSnapshot(exact, 2, UPDATED_AT);
  assert.equal(charged.balance, -2, 'local charge past exhaustion goes negative');
  assert.equal(charged.status, 'exhausted', 'local charge past exhaustion stays exhausted');
}

// Stacked packs (40000 + 100000) on Free.
expectSnapshot('free + stacked packs', { consumed: 26312, credited: 140000 }, 'free',
  { used: 26312, limit: 165000, balance: 138688, status: 'available' });

// Paid plans: credited_units already holds the plan grant, so it is not added twice.
for (const [tier, grant] of [['premium', 200000], ['pro', 800000]]) {
  expectSnapshot(`${tier} grant in credited_units`, { consumed: 50000, credited: grant }, tier,
    { used: 50000, limit: grant, balance: grant - 50000, status: 'available' });
  expectSnapshot(`${tier} grant exact exhaustion`, { consumed: grant, credited: grant }, tier,
    { used: grant, limit: grant, balance: 0, status: 'exhausted' });
  expectSnapshot(`${tier} grant + pack`, { consumed: 50000, credited: grant + 40000 }, tier,
    { used: 50000, limit: grant + 40000, balance: grant - 10000, status: 'available' });
  expectSnapshot(`${tier} grant + stacked packs`, { consumed: 26312, credited: grant + 140000 }, tier,
    { used: 26312, limit: grant + 140000, balance: grant + 113688, status: 'available' });
}

// Free monthly reset keeps the purchased remainder: it refills at most 25000
// of the usage, sent to Polar as negative usage.
{
  const period = { source: 'free_monthly', startsAt: '2026-12-07T10:30:00.000Z' };
  const previous = {
    periodStart: '2026-11-07T10:30:00.000Z',
    periodEnd: '2026-12-07T10:30:00.000Z',
    status: 'completed',
    credits: 0,
    externalId: 'free-credit-reset-user-2026-11-07',
  };
  const resetFor = (usedCredits) => decideFreeCreditReset({
    userId: 'user', period, previous, usedCredits, maximumResetCredits: billing.AI_CREDIT_LIMITS.free,
  });

  // 26312 used: 25000 from the Free allowance, 1312 from the pack (38688 left).
  const before = expectSnapshot('reset: before', { consumed: 26312, credited: 40000 }, 'free',
    { used: 26312, limit: 65000, balance: 38688, status: 'available' });
  const decision = resetFor(before.used);
  assert.deepEqual(decision, { action: 'grant', credits: 25000, externalId: 'free-credit-reset-user-2026-12-07' },
    'reset grants at most the Free allowance');
  expectSnapshot('reset: after', { consumed: 26312 - decision.credits, credited: 40000 }, 'free',
    { used: 1312, limit: 65000, balance: 25000 + 38688, status: 'available' });

  // Used less than the allowance: refill exactly what was used, pack untouched.
  const light = expectSnapshot('reset light: before', { consumed: 5000, credited: 40000 }, 'free',
    { used: 5000, limit: 65000, balance: 60000, status: 'available' });
  const lightDecision = resetFor(light.used);
  assert.deepEqual(lightDecision, { action: 'grant', credits: 5000, externalId: 'free-credit-reset-user-2026-12-07' });
  expectSnapshot('reset light: after', { consumed: 0, credited: 40000 }, 'free',
    { used: 0, limit: 65000, balance: 65000, status: 'available' });

  // Usage past the allowance and the pack: still only 25000 back.
  const overage = expectSnapshot('reset overage: before', { consumed: 70000, credited: 40000 }, 'free',
    { used: 70000, limit: 65000, balance: -5000, status: 'exhausted' });
  const overageDecision = resetFor(overage.used);
  assert.deepEqual(overageDecision, { action: 'grant', credits: 25000, externalId: 'free-credit-reset-user-2026-12-07' });
  expectSnapshot('reset overage: after', { consumed: 45000, credited: 40000 }, 'free',
    { used: 45000, limit: 65000, balance: 20000, status: 'available' });
}

console.log('PASS plan AI credit limits: free=25000 premium=200000 pro=800000; '
  + 'Free packs add to the implicit allowance, paid grants counted once, reset keeps purchased remainder');
