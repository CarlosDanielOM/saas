// Legacy writes invalidate Go summaries before changing receipts and reconcile the retention boundary under lock.
// verify: scripts/saas-ops verify api-<run> --dependency mongo --dependency redis --test-env ops/checks/ai-usage-ledger-fixtures/test-env.json --fixtures ops/checks/ai-usage-ledger-fixtures --check ops/checks/ai-usage-ledger-compat.mjs
import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { mock } from 'node:test';
import { getMongoDBConnection } from '/app/dist/utils/databases/mongodb.database.js';
import { getDragonflyClient } from '/app/dist/utils/databases/dragonfly.database.js';
import { adjustAiUsageRetention, backfillAiUsageLedger, persistAiUsageReceipt } from '/app/dist/utils/ai_usage_ledger.js';
import Users from '/app/dist/schemas/users.schema.js';
import Daily from '/app/dist/schemas/ai_usage_daily.schema.js';
import Receipts from '/app/dist/schemas/ai_usage_receipt.schema.js';
import States from '/app/dist/schemas/ai_usage_ledger_state.schema.js';
import Dashboards from '/app/dist/schemas/ai_usage_dashboard.schema.js';

assert.equal(process.env.MONGO_URI, 'mongodb://mongo:27017/saas_ops_ai_usage_ledger_test');
assert.equal(process.env.DRAGONFLY_HOST, 'redis');
process.env.OBSERVABILITY_DISABLED = 'true';
const mongo = await getMongoDBConnection('ledger-compat');
const cache = await getDragonflyClient('ledger-compat');
const scope = { channelID: 'compat', customerId: 'current' };
const previous = { ...scope, customerId: 'previous' };
const other = { ...scope, channelID: 'unrelated' };
const day = 86_400_000;
// Tomorrow at noon keeps both halves of the cut-off day clear of Mongo's real TTL clock.
const now = new Date(Date.now() + day);
now.setUTCHours(12, 0, 0, 0);
const ago = days => new Date(now.getTime() - days * day);
const date = days => ago(days).toISOString().slice(0, 10);
const daily = (days, owner = scope) => Daily.collection.findOne({ ...owner, date: date(days) });
const markers = { aggVer: "running-worker", aggMinExpiresAt: ago(-1), aggRev: 17 };
const stamp = owner => Daily.collection.updateMany(owner, { $set: markers });
const transaction = (id, days, credits) => ({
  ...scope, id, occurredAt: ago(days).toISOString(), credits, entryKind: 'usage', category: 'tts',
  operation: 'synthesize', provider: 'fixture', itemized: true
});

function invalidated(row) {
  assert.equal(row.aggRev, markers.aggRev);
  assert.ok(!('aggVer' in row) && !('aggMinExpiresAt' in row));
}

async function interrupt(method, write) {
  const failure = new Error('simulated receipt write failure');
  const stop = mock.method(Receipts, method, async () => { throw failure; });
  try {
    await assert.rejects(write, error => error === failure);
  } finally {
    stop.mock.restore();
  }
}

try {
  await Promise.all([Daily.init(), Receipts.init(), States.init(), Dashboards.init()]);
  // Re-run the Mongoose index setup after Go has added its two private indexes.
  const indexes = [
    { name: 'channelID_1_customerId_1_aggDay_1_aggPending_1_partial',
      key: { channelID: 1, customerId: 1, aggDay: 1, aggPending: 1 },
      partialFilterExpression: { aggPending: { $type: 'string' } } },
    { name: 'channelID_1_customerId_1_occurredAt_1_expiresAt_1_rollup',
      key: { channelID: 1, customerId: 1, occurredAt: 1, expiresAt: 1, category: 1, entryKind: 1, credits: 1 } },
  ];
  await Receipts.collection.createIndexes(indexes);
  await Receipts.createIndexes();
  const names = (await Receipts.listIndexes()).map(index => index.name);
  for (const index of indexes) assert.ok(names.includes(index.name));
  mock.timers.enable({ apis: ['Date'], now });
  const initial = [
    transaction('today', 0, 5), transaction('untouched', 1, 7), transaction('older', 6, 9),
    transaction('expired', 31, 11), transaction('before', 30.25, 13),
    transaction('exact', 30, 17), transaction('after', 29.75, 19)
  ];
  await backfillAiUsageLedger({ ...scope, planTier: 'pro', coverageStart: ago(40), transactions: initial });
  await stamp(scope);
  const untouched = await daily(1);
  const single = () => persistAiUsageReceipt(transaction('single', 0, 3), 'pro');
  await interrupt('updateOne', single);
  invalidated(await daily(0));
  assert.deepEqual(await daily(1), untouched);
  assert.equal(await single(), 'inserted');
  assert.equal(await single(), 'duplicate');
  assert.equal((await daily(0)).spentCredits, 8);
  invalidated(await daily(0));

  await stamp(scope);
  const bulk = () => backfillAiUsageLedger({
    ...scope, planTier: 'pro', coverageStart: ago(40), rebuildStart: ago(2),
    transactions: [transaction('late', 6, 4), transaction('recent', 0, 2), transaction('too-old', 91, 100)]
  });
  await interrupt('bulkWrite', bulk);
  invalidated(await daily(6));
  invalidated(await daily(0));
  assert.deepEqual(await daily(1), untouched);
  await bulk();
  assert.equal((await daily(6)).spentCredits, 13);
  assert.equal((await daily(0)).spentCredits, 10);
  invalidated(await daily(1));
  assert.equal(await daily(91), null);
  invalidated(await daily(6));

  await persistAiUsageReceipt({ ...transaction('no-survivor', 30.25, 23), ...previous }, 'pro');
  await persistAiUsageReceipt({ ...transaction('isolated', 0, 29), ...other }, 'pro');
  await stamp(scope);
  await stamp(other);
  const isolated = await daily(0, other);
  const reconcile = () => adjustAiUsageRetention([scope.channelID], 'free');
  const { insertedId } = await Users.collection.insertOne({
    accounts: [{ type: 'twitch', id: scope.channelID }], plan_tier: 'pro', polar_sh_customer_id: scope.customerId
  });
  const generation = `twitch:${scope.channelID}:ai:usage-receipts:generation`;
  await assert.rejects(reconcile, /Retention tier changed/);
  assert.equal(await cache.get(generation), null);
  assert.equal(await Receipts.countDocuments({ ...scope, entryId: 'expired' }), 1);
  assert.equal((await daily(30)).aggVer, markers.aggVer);
  await Users.collection.updateOne({ _id: insertedId }, { $set: { plan_tier: 'free' } });
  // Observe the lock at the write itself, even when the write fails.
  const lock = 'locks:ai-usage-write:' + createHash('sha256')
    .update(JSON.stringify([scope.channelID, scope.customerId])).digest('hex');
  const update = Receipts.updateMany.bind(Receipts);
  const stop = mock.method(Receipts, 'updateMany', async (filter, ...args) => {
    if (filter.customerId !== scope.customerId) return update(filter, ...args);
    assert.ok(await cache.get(lock));
    invalidated(await daily(0));
    invalidated(await daily(30));
    throw new Error('interrupted retention');
  });
  try {
    await assert.rejects(reconcile, /interrupted retention/);
  } finally {
    stop.mock.restore();
  }
  assert.equal(await cache.get(lock), null);
  assert.equal((await Receipts.findOne(scope)).retentionTier, 'pro');
  await Dashboards.collection.insertOne({ ...scope, key: 'synthetic', expiresAt: ago(-1) });
  await reconcile();
  assert.equal(await cache.get(generation), '1');
  assert.equal(await Dashboards.countDocuments(scope), 0);
  assert.equal((await States.findOne(scope)).coverageStart.getTime(), ago(30).getTime());
  assert.equal(await Receipts.countDocuments({ ...scope, occurredAt: { $lte: ago(30) } }), 0);
  const survivor = await Receipts.findOne({ ...scope, entryId: 'after' });
  assert.equal(survivor.retentionTier, 'free');
  assert.equal(survivor.expiresAt.getTime(), ago(-0.25).getTime());
  const partial = await daily(30);
  invalidated(partial);
  assert.equal(partial.spentCredits, 19);
  assert.equal(partial.transactionCount, 1);
  assert.equal(partial.categories.tts.credits, 19);
  assert.equal(partial.expiresAt.getTime(), Date.parse(date(-1)));
  assert.equal(await daily(31), null);
  assert.equal(await daily(30, previous), null);
  assert.deepEqual(await daily(0, other), isolated);
  console.log('PASS legacy ledger invalidation, retry, backfill range, customer lock and partial-day retention');
} finally {
  mock.timers.reset();
  cache.destroy();
  await mongo.disconnect();
}
